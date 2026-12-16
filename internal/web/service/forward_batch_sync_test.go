package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
)

type recordedAgentRPC struct {
	method  string
	payload json.RawMessage
}

func TestForwardBatchSyncCoalescesPerRelayNodeAndHandlesDisconnectAndTxFailure(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	db := database.GetDB()
	nodeSvc := &NodeService{}
	fwdSvc := &ForwardService{}

	relayProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "HK-Relay",
		Address:    "hk-relay.example.com",
		PublicHost: "hk-relay.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create relay node: %v", err)
	}
	relayNode := relayProv.Node
	relayToken := relayProv.NodeToken

	landingProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "JP-Landing",
		Address:    "jp-landing.example.com",
		PublicHost: "jp-landing.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create landing node: %v", err)
	}
	landingNode := landingProv.Node

	landingNodeID := landingNode.Id
	landingIb := &model.Inbound{
		UserId:         1,
		NodeID:         &landingNodeID,
		Tag:            "jp-vless-443",
		Remark:         "JP-VLESS",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		Settings:       `{"clients":[],"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(landingIb).Error; err != nil {
		t.Fatalf("create landing inbound: %v", err)
	}

	ibID := landingIb.Id
	fwd1, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relayNode.Id,
		ListenPort:      21001,
		Network:         "tcp,udp",
		TargetInboundID: &ibID,
		Remark:          "rule-1",
	})
	if err != nil {
		t.Fatalf("create fwd1: %v", err)
	}
	fwd2, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relayNode.Id,
		ListenPort:      21002,
		Network:         "tcp,udp",
		TargetInboundID: &ibID,
		Remark:          "rule-2",
	})
	if err != nil {
		t.Fatalf("create fwd2: %v", err)
	}

	hub := agenthub.NewHub(agenthub.Hooks{
		Authenticate: nodeSvc.AuthenticateAgentToken,
		SyncNode:     nodeSvc.SyncAgentNode,
		OnHello:      nodeSvc.HandleAgentHello,
		OnHeartbeat:  nodeSvc.HandleAgentHeartbeat,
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
		hub.ServeSession(n, conn, "203.0.113.10")
	}))
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	var (
		rpcMu          sync.Mutex
		recordedRPCs   []recordedAgentRPC
		dropNextSync   atomic.Bool
		lastAppliedRev atomic.Int64
	)

	connectFakeAgent := func() (closeFn func()) {
		t.Helper()
		hdr := http.Header{}
		hdr.Set("Authorization", "Bearer "+relayToken)
		conn, _, dErr := websocket.DefaultDialer.Dial(wsURL, hdr)
		if dErr != nil {
			t.Fatalf("dial fake agent: %v", dErr)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				var env agentproto.Envelope
				if rErr := conn.ReadJSON(&env); rErr != nil {
					return
				}
				if env.Kind != agentproto.KindRequest {
					continue
				}
				rpcMu.Lock()
				recordedRPCs = append(recordedRPCs, recordedAgentRPC{
					method:  env.Method,
					payload: append(json.RawMessage(nil), env.Payload...),
				})
				rpcMu.Unlock()

				if env.Method == agentproto.MethodSyncConfig {
					if dropNextSync.CompareAndSwap(true, false) {
						_ = conn.Close()
						return
					}
					var req agentproto.SyncConfigRequest
					_ = json.Unmarshal(env.Payload, &req)
					lastAppliedRev.Store(req.ConfigRev)
					resBytes, _ := json.Marshal(agentproto.SyncConfigResult{
						AppliedRev: req.ConfigRev,
						XrayState:  "running",
					})
					_ = conn.WriteJSON(agentproto.Envelope{
						Version: agentproto.ProtocolVersion,
						ID:      env.ID,
						Kind:    agentproto.KindResponse,
						OK:      true,
						Payload: resBytes,
					})
				} else {
					resBytes, _ := json.Marshal(agentproto.MutationResult{AppliedRev: lastAppliedRev.Load()})
					_ = conn.WriteJSON(agentproto.Envelope{
						Version: agentproto.ProtocolVersion,
						ID:      env.ID,
						Kind:    agentproto.KindResponse,
						OK:      true,
						Payload: resBytes,
					})
				}
			}
		}()
		deadline := time.Now().Add(2 * time.Second)
		for !hub.IsOnline(relayNode.Id) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !hub.IsOnline(relayNode.Id) {
			t.Fatalf("fake agent did not become online")
		}
		return func() {
			_ = conn.Close()
			<-done
		}
	}

	extractSyncedForwardPorts := func(raw json.RawMessage) map[string]int {
		t.Helper()
		var req agentproto.SyncConfigRequest
		if err := json.Unmarshal(raw, &req); err != nil || req.Config == nil {
			t.Fatalf("unmarshal SyncConfigRequest: %v", err)
		}
		out := make(map[string]int)
		for _, ib := range req.Config.InboundConfigs {
			if !strings.HasPrefix(ib.Tag, "fwd-") {
				continue
			}
			var st struct {
				Port int `json:"port"`
			}
			if err := json.Unmarshal(ib.Settings, &st); err != nil {
				t.Fatalf("unmarshal tunnel settings for %s: %v", ib.Tag, err)
			}
			out[ib.Tag] = st.Port
		}
		return out
	}

	t.Run("disconnect during port update keeps dirty flag and reconnect applies both rules in one sync", func(t *testing.T) {
		close1 := connectFakeAgent()
		if err := nodeSvc.SyncAgentNode(context.Background(), relayNode.Id); err != nil {
			t.Fatalf("initial sync: %v", err)
		}

		rpcMu.Lock()
		recordedRPCs = nil
		rpcMu.Unlock()
		dropNextSync.Store(true)

		if err := SyncInboundForwardsTargetPort(context.Background(), landingIb.Id, 9443); err != nil {
			t.Fatalf("SyncInboundForwardsTargetPort: %v", err)
		}
		close1()

		var midNode model.Node
		if err := db.Where("id = ?", relayNode.Id).First(&midNode).Error; err != nil {
			t.Fatalf("load relay node after disconnect: %v", err)
		}
		if !midNode.ConfigDirty {
			t.Fatalf("expected relay node to remain config_dirty after mid-sync disconnect")
		}
		if midNode.AppliedRev == midNode.ConfigRev {
			t.Fatalf("expected applied_rev (%d) != config_rev (%d) after disconnect", midNode.AppliedRev, midNode.ConfigRev)
		}

		rpcMu.Lock()
		recordedRPCs = nil
		rpcMu.Unlock()

		close2 := connectFakeAgent()
		defer close2()

		nodeSvc.checkAndTriggerAgentConvergence(relayNode.Id, lastAppliedRev.Load())

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			var check model.Node
			_ = db.Where("id = ?", relayNode.Id).First(&check).Error
			if !check.ConfigDirty && check.AppliedRev == check.ConfigRev {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		var converged model.Node
		if err := db.Where("id = ?", relayNode.Id).First(&converged).Error; err != nil {
			t.Fatalf("load converged relay node: %v", err)
		}
		if converged.ConfigDirty || converged.AppliedRev != converged.ConfigRev {
			t.Fatalf("expected relay node converged, got dirty=%v applied=%d rev=%d", converged.ConfigDirty, converged.AppliedRev, converged.ConfigRev)
		}

		rpcMu.Lock()
		rpcs := append([]recordedAgentRPC(nil), recordedRPCs...)
		rpcMu.Unlock()
		if len(rpcs) != 1 || rpcs[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected exactly 1 sync_config RPC after reconnect, got %d RPCs", len(rpcs))
		}
		ports := extractSyncedForwardPorts(rpcs[0].payload)
		if ports[fwd1.InboundTag()] != 9443 || ports[fwd2.InboundTag()] != 9443 {
			t.Fatalf("expected both forwards synced to port 9443, got %+v", ports)
		}
	})

	t.Run("database transaction failure aborts agent dispatch and returns error", func(t *testing.T) {
		closeAgent := connectFakeAgent()
		defer closeAgent()

		rpcMu.Lock()
		recordedRPCs = nil
		rpcMu.Unlock()

		const cbName = "test:fail_forward_batch_tx"
		injectedErr := errors.New("injected forward tx failure")
		if err := db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "forwards" {
				_ = tx.AddError(injectedErr)
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}
		defer func() {
			_ = db.Callback().Update().Remove(cbName)
		}()

		if err := SyncInboundForwardsTargetPort(context.Background(), landingIb.Id, 10443); !errors.Is(err, injectedErr) {
			t.Fatalf("expected injected tx error from SyncInboundForwardsTargetPort, got %v", err)
		}
		if err := SyncLandingNodeForwardsTargetHost(context.Background(), landingNode.Id, "jp-v2.example.com"); !errors.Is(err, injectedErr) {
			t.Fatalf("expected injected tx error from SyncLandingNodeForwardsTargetHost, got %v", err)
		}

		rpcMu.Lock()
		rpcCount := len(recordedRPCs)
		rpcMu.Unlock()
		if rpcCount != 0 {
			t.Fatalf("expected 0 RPCs sent to Agent when DB transaction fails, got %d", rpcCount)
		}
	})

	t.Run("simultaneous quota exhaustion of multiple forwards sends single merged sync", func(t *testing.T) {
		closeAgent := connectFakeAgent()
		defer closeAgent()

		pastMs := time.Now().Add(-time.Hour).UnixMilli()
		if err := db.Model(&model.Forward{}).Where("id IN ?", []int{fwd1.Id, fwd2.Id}).Updates(map[string]any{
			"expiry_time":   pastMs,
			"auto_disabled": false,
		}).Error; err != nil {
			t.Fatalf("seed expired forwards: %v", err)
		}

		rpcMu.Lock()
		recordedRPCs = nil
		rpcMu.Unlock()

		disabled, restored, err := fwdSvc.ReconcileQuotas(context.Background())
		if err != nil {
			t.Fatalf("ReconcileQuotas: %v", err)
		}
		if disabled != 2 || restored != 0 {
			t.Fatalf("expected disabled=2 restored=0, got disabled=%d restored=%d", disabled, restored)
		}

		rpcMu.Lock()
		rpcs := append([]recordedAgentRPC(nil), recordedRPCs...)
		rpcMu.Unlock()
		if len(rpcs) != 1 || rpcs[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 merged sync_config RPC for 2 quota-disabled forwards, got %d", len(rpcs))
		}
		ports := extractSyncedForwardPorts(rpcs[0].payload)
		if len(ports) != 0 {
			t.Fatalf("expected 0 active forward inbounds after quota disable, got %+v", ports)
		}
	})

	t.Run("bulk renew of 100 active forwards skips agent rebuilds and restores depleted rules in one sync", func(t *testing.T) {
		closeAgent := connectFakeAgent()
		defer closeAgent()

		activeIDs := make([]int, 0, 100)
		nowMs := time.Now().UnixMilli()
		for i := range 100 {
			row := &model.Forward{
				RelayNodeID:     relayNode.Id,
				ListenPort:      32000 + i,
				Network:         "tcp,udp",
				TargetInboundID: &ibID,
				TargetHost:      "jp-landing.example.com",
				TargetPort:      443,
				Remark:          fmt.Sprintf("bulk-active-%d", i),
				TotalBytes:      10 * 1024 * 1024,
				ExpiryTime:      nowMs + 5*86400000,
				Enable:          true,
				AutoDisabled:    false,
			}
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("seed bulk forward %d: %v", i, err)
			}
			activeIDs = append(activeIDs, row.Id)
		}
		if err := nodeSvc.SyncAgentNode(context.Background(), relayNode.Id); err != nil {
			t.Fatalf("sync before pure renew: %v", err)
		}

		var beforeNode model.Node
		if err := db.First(&beforeNode, relayNode.Id).Error; err != nil {
			t.Fatal(err)
		}
		rpcMu.Lock()
		recordedRPCs = nil
		rpcMu.Unlock()

		pureRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:     activeIDs,
			Action:  "renew",
			AddDays: 30,
		})
		if err != nil || pureRes.Updated != 100 {
			t.Fatalf("Bulk pure renew: res=%+v err=%v", pureRes, err)
		}

		var afterPureNode model.Node
		if err := db.First(&afterPureNode, relayNode.Id).Error; err != nil {
			t.Fatal(err)
		}
		if afterPureNode.ConfigRev != beforeNode.ConfigRev || afterPureNode.ConfigDirty {
			t.Fatalf("expected 0 config_rev change on pure renew, before=%d after=%d dirty=%v", beforeNode.ConfigRev, afterPureNode.ConfigRev, afterPureNode.ConfigDirty)
		}
		rpcMu.Lock()
		pureRPCs := len(recordedRPCs)
		rpcMu.Unlock()
		if pureRPCs != 0 {
			t.Fatalf("expected 0 agent RPCs on 100 pure active renewals, got %d", pureRPCs)
		}

		mixedIDs := append([]int{fwd1.Id, fwd2.Id}, activeIDs[:10]...)
		mixedRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:     mixedIDs,
			Action:  "renew",
			AddDays: 30,
		})
		if err != nil || mixedRes.Updated != len(mixedIDs) {
			t.Fatalf("Bulk mixed renew: res=%+v err=%v", mixedRes, err)
		}

		rpcMu.Lock()
		mixedRPCs := append([]recordedAgentRPC(nil), recordedRPCs...)
		rpcMu.Unlock()
		if len(mixedRPCs) != 1 || mixedRPCs[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 merged sync_config RPC when 2 depleted rules recover, got %d", len(mixedRPCs))
		}
		ports := extractSyncedForwardPorts(mixedRPCs[0].payload)
		if _, ok1 := ports[fwd1.InboundTag()]; !ok1 {
			t.Fatalf("expected fwd1 restored in synced config")
		}
		if _, ok2 := ports[fwd2.InboundTag()]; !ok2 {
			t.Fatalf("expected fwd2 restored in synced config")
		}
	})
}
