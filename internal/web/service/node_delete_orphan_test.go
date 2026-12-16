package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
)

// TestNodeDelete_BlocksWhenInboundsAttached guards DB-002: a node that still
// owns inbounds must not be deletable (which would orphan those inbounds with a
// dangling node_id), while a node with none deletes cleanly together with its
// traffic baselines.
func TestNodeDelete_BlocksWhenInboundsAttached(t *testing.T) {
	db := initTrafficTestDB(t)
	svc := &NodeService{}

	node := &model.Node{Name: "n1"}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	createNodeInbound(t, db, node.Id, "n1-in-443", 443)

	// With an inbound attached, Delete must fail and leave node + inbound intact.
	if err := svc.Delete(node.Id); err == nil {
		t.Fatal("Delete should fail while an inbound is still attached")
	}
	var nodeCnt, ibCnt int64
	db.Model(&model.Node{}).Where("id = ?", node.Id).Count(&nodeCnt)
	db.Model(&model.Inbound{}).Where("node_id = ?", node.Id).Count(&ibCnt)
	if nodeCnt != 1 || ibCnt != 1 {
		t.Fatalf("after blocked delete: node=%d inbound=%d, want 1/1", nodeCnt, ibCnt)
	}

	// Detach the inbound and seed a traffic baseline; Delete now succeeds and
	// cleans the baseline.
	if err := db.Where("node_id = ?", node.Id).Delete(&model.Inbound{}).Error; err != nil {
		t.Fatalf("detach inbound: %v", err)
	}
	if err := db.Create(&model.NodeClientTraffic{NodeId: node.Id, Email: "gone"}).Error; err != nil {
		t.Fatalf("seed baseline: %v", err)
	}
	if err := svc.Delete(node.Id); err != nil {
		t.Fatalf("Delete (no inbounds attached): %v", err)
	}
	var baseCnt int64
	db.Model(&model.Node{}).Where("id = ?", node.Id).Count(&nodeCnt)
	db.Model(&model.NodeClientTraffic{}).Where("node_id = ?", node.Id).Count(&baseCnt)
	if nodeCnt != 0 || baseCnt != 0 {
		t.Fatalf("after delete: node=%d baseline=%d, want 0/0", nodeCnt, baseCnt)
	}
}

func TestNodeDeleteWithOptionsCascadeCleansInboundsForwardsAndSyncsUpstream(t *testing.T) {
	db := initTrafficTestDB(t)
	svc := &NodeService{}
	fwdSvc := &ForwardService{}

	upstreamProv, err := svc.CreateAgentNode(NodeFormInput{
		Name:       "upstream-relay",
		Address:    "upstream.example.com",
		PublicHost: "upstream.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create upstream node: %v", err)
	}
	midProv, err := svc.CreateAgentNode(NodeFormInput{
		Name:       "mid-node",
		Address:    "mid.example.com",
		PublicHost: "mid.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create mid node: %v", err)
	}
	landingProv, err := svc.CreateAgentNode(NodeFormInput{
		Name:       "landing-node",
		Address:    "landing.example.com",
		PublicHost: "landing.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create landing node: %v", err)
	}

	createNodeInbound(t, db, midProv.Node.Id, "mid-in-443", 443)
	createNodeInbound(t, db, landingProv.Node.Id, "land-in-8443", 8443)
	var midIB, landingIB model.Inbound
	if err := db.Where("tag = ?", "mid-in-443").First(&midIB).Error; err != nil {
		t.Fatalf("load midIB: %v", err)
	}
	if err := db.Where("tag = ?", "land-in-8443").First(&landingIB).Error; err != nil {
		t.Fatalf("load landingIB: %v", err)
	}

	clientRec := &model.ClientRecord{
		Email:  "keepme@example.com",
		Enable: true,
		SubID:  "subkeepme",
		UUID:   "22222222-3333-4444-5555-666666666666",
	}
	if err := db.Create(clientRec).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}
	if err := db.Create(&model.ClientInbound{ClientId: clientRec.Id, InboundId: midIB.Id}).Error; err != nil {
		t.Fatalf("attach client to midIB: %v", err)
	}
	if err := db.Create(&model.InboundFallback{MasterId: midIB.Id, Dest: "8080"}).Error; err != nil {
		t.Fatalf("create fallback: %v", err)
	}
	if err := db.Create(&model.NodeXraySetting{NodeID: midProv.Node.Id, Outbounds: `[]`, Routing: `{}`}).Error; err != nil {
		t.Fatalf("create node xray setting: %v", err)
	}
	if err := db.Create(&model.FirewallRule{NodeID: midProv.Node.Id, Action: "accept", Proto: "tcp", PortFrom: 443, PortTo: 443}).Error; err != nil {
		t.Fatalf("create firewall rule: %v", err)
	}
	if err := db.Create(&model.NodeClientTraffic{NodeId: midProv.Node.Id, Email: clientRec.Email}).Error; err != nil {
		t.Fatalf("create node client traffic: %v", err)
	}

	midIBID := midIB.Id
	landingIBID := landingIB.Id
	fwdOnMid, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     midProv.Node.Id,
		ListenPort:      21100,
		Network:         "tcp,udp",
		TargetInboundID: &landingIBID,
		Remark:          "mid-to-landing",
	})
	if err != nil {
		t.Fatalf("create fwdOnMid: %v", err)
	}
	fwdOnMidID := fwdOnMid.Id
	fwdChainUpstream, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     upstreamProv.Node.Id,
		ListenPort:      21101,
		Network:         "tcp,udp",
		TargetForwardID: &fwdOnMidID,
		Remark:          "upstream-to-mid-fwd",
	})
	if err != nil {
		t.Fatalf("create fwdChainUpstream: %v", err)
	}
	fwdDirectToMidIB, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     upstreamProv.Node.Id,
		ListenPort:      21102,
		Network:         "tcp,udp",
		TargetInboundID: &midIBID,
		Remark:          "upstream-to-mid-ib",
	})
	if err != nil {
		t.Fatalf("create fwdDirectToMidIB: %v", err)
	}

	hub := agenthub.NewHub(agenthub.Hooks{
		Authenticate: svc.AuthenticateAgentToken,
		SyncNode:     svc.SyncAgentNode,
		OnHello:      svc.HandleAgentHello,
		OnHeartbeat:  svc.HandleAgentHeartbeat,
	})
	agenthub.SetGlobal(hub)
	t.Cleanup(func() {
		agenthub.SetGlobal(nil)
		hub.Stop()
	})
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		n, authErr := hub.Authenticate(tok)
		if authErr != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, upErr := upgrader.Upgrade(w, r, nil)
		if upErr != nil {
			return
		}
		hub.ServeSession(n, conn, "203.0.113.20")
	}))
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	var (
		syncMu       sync.Mutex
		syncPayloads []json.RawMessage
	)
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+upstreamProv.NodeToken)
	conn, _, dialErr := websocket.DefaultDialer.Dial(wsURL, hdr)
	if dialErr != nil {
		t.Fatalf("dial upstream agent: %v", dialErr)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		for {
			var env agentproto.Envelope
			if rErr := conn.ReadJSON(&env); rErr != nil {
				return
			}
			if env.Kind == agentproto.KindRequest && env.Method == agentproto.MethodSyncConfig {
				var req agentproto.SyncConfigRequest
				_ = json.Unmarshal(env.Payload, &req)
				syncMu.Lock()
				syncPayloads = append(syncPayloads, append(json.RawMessage(nil), env.Payload...))
				syncMu.Unlock()
				resBytes, _ := json.Marshal(agentproto.SyncConfigResult{AppliedRev: req.ConfigRev, XrayState: "running"})
				_ = conn.WriteJSON(agentproto.Envelope{
					Version: agentproto.ProtocolVersion,
					Kind:    agentproto.KindResponse,
					ID:      env.ID,
					OK:      true,
					Payload: resBytes,
				})
			}
		}
	}()

	deadline := time.Now().Add(3 * time.Second)
	for !hub.IsOnline(upstreamProv.Node.Id) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !hub.IsOnline(upstreamProv.Node.Id) {
		t.Fatal("upstream agent failed to come online")
	}
	if err := svc.SyncAgentNode(context.Background(), upstreamProv.Node.Id); err != nil {
		t.Fatalf("initial sync upstream: %v", err)
	}
	syncMu.Lock()
	syncPayloads = nil
	syncMu.Unlock()

	if err := svc.DeleteWithOptions(context.Background(), midProv.Node.Id, false); err == nil {
		t.Fatal("expected non-cascade delete to fail when inbounds/forwards exist")
	}

	if err := svc.DeleteWithOptions(context.Background(), midProv.Node.Id, true); err != nil {
		t.Fatalf("DeleteWithOptions(cascade=true): %v", err)
	}

	assertZero := func(name string, cnt int64) {
		t.Helper()
		if cnt != 0 {
			t.Fatalf("expected 0 %s rows after cascade delete, got %d", name, cnt)
		}
	}
	var cnt int64
	db.Model(&model.Node{}).Where("id = ?", midProv.Node.Id).Count(&cnt)
	assertZero("node", cnt)
	db.Model(&model.Inbound{}).Where("node_id = ?", midProv.Node.Id).Count(&cnt)
	assertZero("inbounds", cnt)
	db.Model(&model.ClientInbound{}).Where("inbound_id = ?", midIB.Id).Count(&cnt)
	assertZero("client_inbounds", cnt)
	db.Model(&model.InboundFallback{}).Where("master_id = ?", midIB.Id).Count(&cnt)
	assertZero("inbound_fallbacks", cnt)
	db.Model(&model.Forward{}).Where("id IN ?", []int{fwdOnMid.Id, fwdChainUpstream.Id, fwdDirectToMidIB.Id}).Count(&cnt)
	assertZero("forwards", cnt)
	db.Model(&model.NodeXraySetting{}).Where("node_id = ?", midProv.Node.Id).Count(&cnt)
	assertZero("node_xray_settings", cnt)
	db.Model(&model.FirewallRule{}).Where("node_id = ?", midProv.Node.Id).Count(&cnt)
	assertZero("firewall_rules", cnt)
	db.Model(&model.NodeClientTraffic{}).Where("node_id = ?", midProv.Node.Id).Count(&cnt)
	assertZero("node_client_traffics", cnt)

	db.Model(&model.ClientRecord{}).Where("id = ?", clientRec.Id).Count(&cnt)
	if cnt != 1 {
		t.Fatalf("global client record must not be deleted, count=%d", cnt)
	}

	syncMu.Lock()
	gotSyncs := append([]json.RawMessage(nil), syncPayloads...)
	syncMu.Unlock()
	if len(gotSyncs) != 1 {
		t.Fatalf("expected 1 merged sync_config pushed to online upstream relay, got %d", len(gotSyncs))
	}
	var syncedReq agentproto.SyncConfigRequest
	if err := json.Unmarshal(gotSyncs[0], &syncedReq); err != nil || syncedReq.Config == nil {
		t.Fatalf("unmarshal sync_config request: %v", err)
	}
	for _, ib := range syncedReq.Config.InboundConfigs {
		if strings.HasPrefix(ib.Tag, "fwd-") {
			t.Fatalf("expected deleted upstream forwards removed from upstream xray config, found tag %q", ib.Tag)
		}
	}
}
