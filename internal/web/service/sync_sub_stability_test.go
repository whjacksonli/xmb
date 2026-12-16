package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

type fakeSyncAgentRig struct {
	hub        *agenthub.Hub
	wsURL      string
	mu         sync.Mutex
	rpcsByNode map[int][]recordedAgentRPC
}

func newFakeSyncAgentRig(t *testing.T, nodeSvc *NodeService) *fakeSyncAgentRig {
	t.Helper()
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
		hub.ServeSession(n, conn, "203.0.113.55")
	}))
	t.Cleanup(srv.Close)

	return &fakeSyncAgentRig{
		hub:        hub,
		wsURL:      "ws" + strings.TrimPrefix(srv.URL, "http"),
		rpcsByNode: make(map[int][]recordedAgentRPC),
	}
}

func (r *fakeSyncAgentRig) connect(
	t *testing.T,
	nodeID int,
	token string,
	onSync func(req agentproto.SyncConfigRequest) (agentproto.SyncConfigResult, bool, error),
) (closeFn func()) {
	t.Helper()
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+token)
	conn, _, err := websocket.DefaultDialer.Dial(r.wsURL, hdr)
	if err != nil {
		t.Fatalf("dial fake agent node %d: %v", nodeID, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			var env agentproto.Envelope
			if readErr := conn.ReadJSON(&env); readErr != nil {
				return
			}
			if env.Kind != agentproto.KindRequest {
				continue
			}
			r.mu.Lock()
			r.rpcsByNode[nodeID] = append(r.rpcsByNode[nodeID], recordedAgentRPC{
				method:  env.Method,
				payload: append(json.RawMessage(nil), env.Payload...),
			})
			r.mu.Unlock()

			if env.Method == agentproto.MethodSyncConfig {
				var req agentproto.SyncConfigRequest
				_ = json.Unmarshal(env.Payload, &req)
				res := agentproto.SyncConfigResult{
					AppliedRev: req.ConfigRev,
					XrayState:  "running",
				}
				drop := false
				var rpcErr error
				if onSync != nil {
					res, drop, rpcErr = onSync(req)
				}
				if drop {
					_ = conn.Close()
					return
				}
				resp := agentproto.Envelope{
					Version: agentproto.ProtocolVersion,
					ID:      env.ID,
					Kind:    agentproto.KindResponse,
					OK:      rpcErr == nil,
				}
				if rpcErr != nil {
					resp.Error = rpcErr.Error()
				} else {
					resBytes, _ := json.Marshal(res)
					resp.Payload = resBytes
				}
				_ = conn.WriteJSON(resp)
				continue
			}

			var mutReq struct {
				ConfigRev int64 `json:"configRev"`
			}
			_ = json.Unmarshal(env.Payload, &mutReq)
			resBytes, _ := json.Marshal(agentproto.MutationResult{AppliedRev: mutReq.ConfigRev})
			_ = conn.WriteJSON(agentproto.Envelope{
				Version: agentproto.ProtocolVersion,
				ID:      env.ID,
				Kind:    agentproto.KindResponse,
				OK:      true,
				Payload: resBytes,
			})
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !r.hub.IsOnline(nodeID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !r.hub.IsOnline(nodeID) {
		t.Fatalf("fake agent node %d did not come online", nodeID)
	}
	return func() {
		_ = conn.Close()
		<-done
	}
}

func (r *fakeSyncAgentRig) resetRPCs() {
	r.mu.Lock()
	clear(r.rpcsByNode)
	r.mu.Unlock()
}

func (r *fakeSyncAgentRig) rpcsFor(nodeID int) []recordedAgentRPC {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedAgentRPC(nil), r.rpcsByNode[nodeID]...)
}

func decodeSyncForwardTags(t *testing.T, raw json.RawMessage) map[string]int {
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
			t.Fatalf("unmarshal tunnel settings %s: %v", ib.Tag, err)
		}
		out[ib.Tag] = st.Port
	}
	return out
}

func TestForwardBulkMergeDisconnectReconnectAndConcurrentRev(t *testing.T) {
	setupForwardTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}
	fwdSvc := &ForwardService{}
	rig := newFakeSyncAgentRig(t, nodeSvc)

	relayAProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Relay-A",
		Address:    "relay-a.example.com",
		PublicHost: "relay-a.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create relay A: %v", err)
	}
	relayBProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Relay-B",
		Address:    "relay-b.example.com",
		PublicHost: "relay-b.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create relay B: %v", err)
	}
	entryProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Entry-C",
		Address:    "entry-c.example.com",
		PublicHost: "entry-c.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create entry C: %v", err)
	}
	landingProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Landing-D",
		Address:    "landing-d.example.com",
		PublicHost: "landing-d.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create landing D: %v", err)
	}

	landingNID := landingProv.Node.Id
	landingIb := &model.Inbound{
		UserId:         1,
		NodeID:         &landingNID,
		Tag:            "land-vless",
		Remark:         "Land-VLESS",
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

	f1, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relayAProv.Node.Id,
		ListenPort:      31101,
		TargetInboundID: &ibID,
		TotalBytes:      1000,
		Remark:          "f1",
	})
	if err != nil {
		t.Fatalf("create f1: %v", err)
	}
	f2, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relayAProv.Node.Id,
		ListenPort:      31102,
		TargetInboundID: &ibID,
		TotalBytes:      1000,
		Remark:          "f2",
	})
	if err != nil {
		t.Fatalf("create f2: %v", err)
	}
	f3, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relayAProv.Node.Id,
		ListenPort:      31103,
		TargetInboundID: &ibID,
		Remark:          "f3-conflict-target",
	})
	if err != nil {
		t.Fatalf("create f3: %v", err)
	}
	if _, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relayBProv.Node.Id,
		ListenPort:      31103,
		TargetInboundID: &ibID,
		Remark:          "existing-on-B-31103",
	}); err != nil {
		t.Fatalf("create blocker on B: %v", err)
	}
	f1ID := f1.Id
	upstreamHop, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     entryProv.Node.Id,
		ListenPort:      31201,
		TargetForwardID: &f1ID,
		Remark:          "entry-to-f1",
	})
	if err != nil {
		t.Fatalf("create upstreamHop: %v", err)
	}

	t.Run("bulk disable enable resetTraffic migrate and delete coalesce per relay node and preserve skips", func(t *testing.T) {
		closeA := rig.connect(t, relayAProv.Node.Id, relayAProv.NodeToken, nil)
		defer closeA()
		closeB := rig.connect(t, relayBProv.Node.Id, relayBProv.NodeToken, nil)
		defer closeB()
		closeC := rig.connect(t, entryProv.Node.Id, entryProv.NodeToken, nil)
		defer closeC()

		for _, nid := range []int{relayAProv.Node.Id, relayBProv.Node.Id, entryProv.Node.Id} {
			if err := nodeSvc.SyncAgentNode(context.Background(), nid); err != nil {
				t.Fatalf("initial sync %d: %v", nid, err)
			}
		}

		rig.resetRPCs()
		disRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:    []int{f1.Id, f2.Id, 999999},
			Action: "disable",
		})
		if err != nil {
			t.Fatalf("Bulk disable: %v", err)
		}
		if disRes.Updated != 2 || len(disRes.Skipped) != 1 || disRes.Skipped[0].Id != 999999 {
			t.Fatalf("unexpected disable result: %+v", disRes)
		}
		rpcsA := rig.rpcsFor(relayAProv.Node.Id)
		if len(rpcsA) != 1 || rpcsA[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 merged sync_config on Relay-A for bulk disable, got %d", len(rpcsA))
		}
		tagsAfterDis := decodeSyncForwardTags(t, rpcsA[0].payload)
		if _, ok1 := tagsAfterDis[f1.InboundTag()]; ok1 {
			t.Fatalf("f1 should be absent after disable: %+v", tagsAfterDis)
		}
		if _, ok2 := tagsAfterDis[f2.InboundTag()]; ok2 {
			t.Fatalf("f2 should be absent after disable: %+v", tagsAfterDis)
		}

		rig.resetRPCs()
		enRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:    []int{f1.Id, f2.Id},
			Action: "enable",
		})
		if err != nil || enRes.Updated != 2 {
			t.Fatalf("Bulk enable: res=%+v err=%v", enRes, err)
		}
		rpcsA = rig.rpcsFor(relayAProv.Node.Id)
		if len(rpcsA) != 1 || rpcsA[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 merged sync_config on Relay-A for bulk enable, got %d", len(rpcsA))
		}

		if err := db.Model(&model.Forward{}).Where("id IN ?", []int{f1.Id, f2.Id}).Updates(map[string]any{
			"up":            int64(1500),
			"auto_disabled": true,
		}).Error; err != nil {
			t.Fatal(err)
		}
		rig.resetRPCs()
		rstRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:    []int{f1.Id, f2.Id},
			Action: "resetTraffic",
		})
		if err != nil || rstRes.Updated != 2 {
			t.Fatalf("Bulk resetTraffic: res=%+v err=%v", rstRes, err)
		}
		rpcsA = rig.rpcsFor(relayAProv.Node.Id)
		if len(rpcsA) != 1 || rpcsA[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 merged sync_config on Relay-A for bulk resetTraffic, got %d", len(rpcsA))
		}

		rig.resetRPCs()
		migRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:               []int{f1.Id, f2.Id, f3.Id},
			Action:            "migrate",
			TargetRelayNodeID: relayBProv.Node.Id,
			AutoReassignPort:  false,
		})
		if err != nil {
			t.Fatalf("Bulk migrate: %v", err)
		}
		if migRes.Updated != 2 || len(migRes.Skipped) != 1 || migRes.Skipped[0].Id != f3.Id {
			t.Fatalf("expected f1,f2 migrated and f3 skipped for port conflict, got %+v", migRes)
		}
		if rpcs := rig.rpcsFor(relayAProv.Node.Id); len(rpcs) != 1 || rpcs[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 cleanup sync_config on old Relay-A, got %d", len(rpcs))
		} else {
			oldTags := decodeSyncForwardTags(t, rpcs[0].payload)
			if _, stillHasF1 := oldTags[f1.InboundTag()]; stillHasF1 {
				t.Fatalf("old Relay-A still has migrated f1: %+v", oldTags)
			}
			if _, stillHasF3 := oldTags[f3.InboundTag()]; !stillHasF3 {
				t.Fatalf("old Relay-A should still keep skipped f3: %+v", oldTags)
			}
		}
		if rpcs := rig.rpcsFor(relayBProv.Node.Id); len(rpcs) != 1 || rpcs[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 merged sync_config on target Relay-B, got %d", len(rpcs))
		} else {
			newTags := decodeSyncForwardTags(t, rpcs[0].payload)
			if _, has1 := newTags[f1.InboundTag()]; !has1 {
				t.Fatalf("target Relay-B missing migrated f1: %+v", newTags)
			}
			if _, has2 := newTags[f2.InboundTag()]; !has2 {
				t.Fatalf("target Relay-B missing migrated f2: %+v", newTags)
			}
		}
		if rpcs := rig.rpcsFor(entryProv.Node.Id); len(rpcs) != 1 || rpcs[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 cascaded sync_config on upstream Entry-C, got %d", len(rpcs))
		}
		reloadedUp, err := fwdSvc.GetByID(upstreamHop.Id)
		if err != nil {
			t.Fatal(err)
		}
		if reloadedUp.TargetHost != "relay-b.example.com" || reloadedUp.TargetPort != 31101 {
			t.Fatalf("expected upstreamHop cascaded to relay-b.example.com:31101, got %s:%d", reloadedUp.TargetHost, reloadedUp.TargetPort)
		}

		rig.resetRPCs()
		delRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:    []int{f1.Id, f2.Id, 888888},
			Action: "delete",
		})
		if err != nil {
			t.Fatalf("Bulk delete: %v", err)
		}
		if delRes.Updated != 2 || len(delRes.Skipped) != 1 || delRes.Skipped[0].Id != 888888 {
			t.Fatalf("unexpected bulk delete result: %+v", delRes)
		}
		if rpcs := rig.rpcsFor(relayBProv.Node.Id); len(rpcs) != 1 || rpcs[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 merged sync_config on Relay-B for bulk delete, got %d", len(rpcs))
		}
	})

	t.Run("disconnect during bulk sync and concurrent config_rev bump keep node dirty until converged", func(t *testing.T) {
		r1, err := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID:     relayAProv.Node.Id,
			ListenPort:      31301,
			TargetInboundID: &ibID,
			Remark:          "r1",
		})
		if err != nil {
			t.Fatal(err)
		}
		r2, err := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID:     relayAProv.Node.Id,
			ListenPort:      31302,
			TargetInboundID: &ibID,
			Remark:          "r2",
		})
		if err != nil {
			t.Fatal(err)
		}

		var (
			dropOnce        atomic.Bool
			mutateOnce      atomic.Bool
			returnStaleOnce atomic.Bool
			lastApplied     atomic.Int64
		)
		close1 := rig.connect(t, relayAProv.Node.Id, relayAProv.NodeToken, func(req agentproto.SyncConfigRequest) (agentproto.SyncConfigResult, bool, error) {
			if dropOnce.CompareAndSwap(true, false) {
				return agentproto.SyncConfigResult{}, true, nil
			}
			if returnStaleOnce.CompareAndSwap(true, false) {
				return agentproto.SyncConfigResult{AppliedRev: req.ConfigRev - 1, XrayState: "running"}, false, nil
			}
			if mutateOnce.CompareAndSwap(true, false) {
				_ = nodeSvc.MarkNodeDirtyTx(db, relayAProv.Node.Id)
			}
			lastApplied.Store(req.ConfigRev)
			return agentproto.SyncConfigResult{AppliedRev: req.ConfigRev, XrayState: "running"}, false, nil
		})

		if err := nodeSvc.SyncAgentNode(context.Background(), relayAProv.Node.Id); err != nil {
			t.Fatalf("baseline sync: %v", err)
		}
		var beforeNode model.Node
		_ = db.First(&beforeNode, relayAProv.Node.Id).Error

		dropOnce.Store(true)
		if _, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:    []int{r1.Id, r2.Id},
			Action: "disable",
		}); err != nil {
			t.Fatalf("bulk disable with drop: %v", err)
		}
		close1()

		var afterDrop model.Node
		_ = db.First(&afterDrop, relayAProv.Node.Id).Error
		if !afterDrop.ConfigDirty || afterDrop.AppliedRev != beforeNode.ConfigRev {
			t.Fatalf("expected dirty=true and applied_rev unchanged (%d), got dirty=%v applied=%d rev=%d",
				beforeNode.ConfigRev, afterDrop.ConfigDirty, afterDrop.AppliedRev, afterDrop.ConfigRev)
		}

		rig.resetRPCs()
		mutateOnce.Store(true)
		close2 := rig.connect(t, relayAProv.Node.Id, relayAProv.NodeToken, func(req agentproto.SyncConfigRequest) (agentproto.SyncConfigResult, bool, error) {
			if mutateOnce.CompareAndSwap(true, false) {
				_ = nodeSvc.MarkNodeDirtyTx(db, relayAProv.Node.Id)
			}
			lastApplied.Store(req.ConfigRev)
			return agentproto.SyncConfigResult{AppliedRev: req.ConfigRev, XrayState: "running"}, false, nil
		})
		defer close2()

		nodeSvc.checkAndTriggerAgentConvergence(relayAProv.Node.Id, lastApplied.Load())

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			var cur model.Node
			_ = db.First(&cur, relayAProv.Node.Id).Error
			if !cur.ConfigDirty && cur.AppliedRev == cur.ConfigRev && cur.ConfigRev > afterDrop.ConfigRev {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		var converged model.Node
		_ = db.First(&converged, relayAProv.Node.Id).Error
		if converged.ConfigDirty || converged.AppliedRev != converged.ConfigRev || converged.ConfigRev <= afterDrop.ConfigRev {
			t.Fatalf("expected convergence after concurrent rev bump, got dirty=%v applied=%d rev=%d (afterDrop=%d)",
				converged.ConfigDirty, converged.AppliedRev, converged.ConfigRev, afterDrop.ConfigRev)
		}
		if gotRPCs := len(rig.rpcsFor(relayAProv.Node.Id)); gotRPCs < 2 {
			t.Fatalf("expected at least 2 sync_config RPCs (initial + concurrent rev follow-up), got %d", gotRPCs)
		}

		if err := nodeSvc.MarkNodeDirtyTx(db, relayAProv.Node.Id); err != nil {
			t.Fatal(err)
		}
		var staleBefore model.Node
		_ = db.First(&staleBefore, relayAProv.Node.Id).Error
		close2()

		returnStaleOnce.Store(true)
		close3 := rig.connect(t, relayAProv.Node.Id, relayAProv.NodeToken, func(req agentproto.SyncConfigRequest) (agentproto.SyncConfigResult, bool, error) {
			if returnStaleOnce.CompareAndSwap(true, false) {
				return agentproto.SyncConfigResult{AppliedRev: req.ConfigRev - 1, XrayState: "running"}, false, nil
			}
			return agentproto.SyncConfigResult{}, true, nil
		})
		defer close3()

		_ = nodeSvc.SyncAgentNode(context.Background(), relayAProv.Node.Id)
		var afterStale model.Node
		_ = db.First(&afterStale, relayAProv.Node.Id).Error
		if !afterStale.ConfigDirty || afterStale.AppliedRev >= staleBefore.ConfigRev {
			t.Fatalf("stale AppliedRev must not clear config_dirty, got dirty=%v applied=%d rev=%d",
				afterStale.ConfigDirty, afterStale.AppliedRev, afterStale.ConfigRev)
		}
	})

	t.Run("concurrent mid-batch migration cleans real relay node and skips optimistic conflict", func(t *testing.T) {
		closeA := rig.connect(t, relayAProv.Node.Id, relayAProv.NodeToken, nil)
		defer closeA()
		closeB := rig.connect(t, relayBProv.Node.Id, relayBProv.NodeToken, nil)
		defer closeB()

		m1, err := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID:     relayAProv.Node.Id,
			ListenPort:      31401,
			TargetInboundID: &ibID,
			Remark:          "m1",
		})
		if err != nil {
			t.Fatal(err)
		}
		m2, err := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID:     relayAProv.Node.Id,
			ListenPort:      31402,
			TargetInboundID: &ibID,
			Remark:          "m2",
		})
		if err != nil {
			t.Fatal(err)
		}
		m3, err := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID:     relayAProv.Node.Id,
			ListenPort:      31403,
			TargetInboundID: &ibID,
			Remark:          "m3",
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, nid := range []int{relayAProv.Node.Id, relayBProv.Node.Id} {
			if err := nodeSvc.SyncAgentNode(context.Background(), nid); err != nil {
				t.Fatalf("sync before mid-batch migration %d: %v", nid, err)
			}
		}

		rig.resetRPCs()
		var migratedM2 atomic.Bool
		const cbAfter = "test:migrate_m2_between_bulk_delete_items"
		_ = db.Callback().Delete().After("gorm:delete").Register(cbAfter, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "forwards" && migratedM2.CompareAndSwap(false, true) {
				_ = tx.Session(&gorm.Session{NewDB: true}).
					Model(&model.Forward{}).
					Where("id = ?", m2.Id).
					Update("relay_node_id", relayBProv.Node.Id).Error
			}
		})
		delRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:    []int{m1.Id, m2.Id},
			Action: "delete",
		})
		_ = db.Callback().Delete().Remove(cbAfter)
		if err != nil {
			t.Fatalf("Bulk delete with mid-batch migration: %v", err)
		}
		if delRes.Updated != 2 || len(delRes.Skipped) != 0 {
			t.Fatalf("expected both m1 and m2 deleted cleanly, got %+v", delRes)
		}
		rpcsA := rig.rpcsFor(relayAProv.Node.Id)
		rpcsB := rig.rpcsFor(relayBProv.Node.Id)
		if len(rpcsA) != 1 || rpcsA[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 cleanup sync_config on Relay-A, got %d", len(rpcsA))
		}
		if len(rpcsB) != 1 || rpcsB[0].method != agentproto.MethodSyncConfig {
			t.Fatalf("expected 1 cleanup sync_config on migrated real Relay-B, got %d", len(rpcsB))
		}
		tagsB := decodeSyncForwardTags(t, rpcsB[0].payload)
		if _, leaked := tagsB[m2.InboundTag()]; leaked {
			t.Fatalf("Relay-B still has deleted m2 listener after mid-batch migration: %+v", tagsB)
		}

		rig.resetRPCs()
		var racedM3 atomic.Bool
		const cbBefore = "test:race_m3_before_optimistic_delete"
		_ = db.Callback().Delete().Before("gorm:delete").Register(cbBefore, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "forwards" && racedM3.CompareAndSwap(false, true) {
				_ = tx.Model(&model.Forward{}).
					Where("id = ?", m3.Id).
					Update("relay_node_id", relayBProv.Node.Id).Error
			}
		})
		raceRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:    []int{m3.Id},
			Action: "delete",
		})
		_ = db.Callback().Delete().Remove(cbBefore)
		if err != nil {
			t.Fatalf("Bulk delete with optimistic conflict: %v", err)
		}
		if raceRes.Updated != 0 || len(raceRes.Skipped) != 1 || raceRes.Skipped[0].Id != m3.Id {
			t.Fatalf("expected m3 skipped on optimistic RowsAffected=0 conflict, got %+v", raceRes)
		}
		if len(rig.rpcsFor(relayAProv.Node.Id)) != 0 || len(rig.rpcsFor(relayBProv.Node.Id)) != 0 {
			t.Fatalf("optimistic conflict rollback must not push stale sync")
		}
		if _, getErr := fwdSvc.GetByID(m3.Id); getErr != nil {
			t.Fatalf("rolled-back m3 should still exist in DB: %v", getErr)
		}
	})
}

type stubLocalXrayHotAPI struct {
	routingErr error
	delErr     error
	addErr     error
	onAdd      func()
	addCount   int
	delCount   int
}

func (s *stubLocalXrayHotAPI) ops() *localForwardHotOps {
	return &localForwardHotOps{
		applyRouting: func([]byte) error { return s.routingErr },
		delInbound: func(string) error {
			s.delCount++
			return s.delErr
		},
		addInbound: func([]byte) error {
			s.addCount++
			if s.onAdd != nil {
				s.onAdd()
			}
			return s.addErr
		},
		close: func() {},
	}
}

func TestLocalMasterForwardHotApplyDoesNotClearDirtyEarlyOrIgnoreErrors(t *testing.T) {
	setupForwardTestDB(t)
	db := database.GetDB()
	localID := database.LocalNodeID()
	fwdSvc := &ForwardService{}
	nodeSvc := &NodeService{}

	origOpen := openLocalForwardHotAPI
	origLoad := loadLocalForwardXrayConfig
	t.Cleanup(func() {
		openLocalForwardHotAPI = origOpen
		loadLocalForwardXrayConfig = origLoad
		isNeedXrayRestart.Store(false)
	})

	loadLocalForwardXrayConfig = func() (*xray.Config, error) {
		return &xray.Config{RouterConfig: []byte(`{"rules":[]}`)}, nil
	}

	localFwd, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID: localID,
		ListenPort:  32101,
		TargetHost:  "198.51.100.10",
		TargetPort:  443,
		Remark:      "local-fwd",
	})
	if err != nil {
		t.Fatalf("create local forward: %v", err)
	}

	t.Run("xray not running keeps local node dirty and sets restart flag", func(t *testing.T) {
		isNeedXrayRestart.Store(false)
		openLocalForwardHotAPI = func() (*localForwardHotOps, bool, error) { return nil, false, nil }
		if err := nodeSvc.MarkNodeDirtyTx(db, localID); err != nil {
			t.Fatal(err)
		}
		var before model.Node
		_ = db.First(&before, localID).Error

		fwdSvc.applyLocalMasterForwardBatch(localID, []localRelayForwardOp{{upsert: localFwd}})

		var after model.Node
		_ = db.First(&after, localID).Error
		if !after.ConfigDirty || after.AppliedRev == before.ConfigRev {
			t.Fatalf("expected dirty kept when xray stopped, got dirty=%v applied=%d rev=%d", after.ConfigDirty, after.AppliedRev, after.ConfigRev)
		}
		if !isNeedXrayRestart.Load() {
			t.Fatalf("expected isNeedXrayRestart=true when xray stopped")
		}
	})

	t.Run("routing or inbound apply error keeps local node dirty", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			api  *stubLocalXrayHotAPI
		}{
			{name: "routing error", api: &stubLocalXrayHotAPI{routingErr: errors.New("routing failed")}},
			{name: "add inbound error", api: &stubLocalXrayHotAPI{addErr: errors.New("add failed")}},
			{name: "del inbound error", api: &stubLocalXrayHotAPI{delErr: errors.New("del failed")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				isNeedXrayRestart.Store(false)
				openLocalForwardHotAPI = func() (*localForwardHotOps, bool, error) { return tc.api.ops(), true, nil }
				if err := nodeSvc.MarkNodeDirtyTx(db, localID); err != nil {
					t.Fatal(err)
				}
				var before model.Node
				_ = db.First(&before, localID).Error

				fwdSvc.applyLocalMasterForwardBatch(localID, []localRelayForwardOp{{upsert: localFwd}})

				var after model.Node
				_ = db.First(&after, localID).Error
				if !after.ConfigDirty || after.AppliedRev == before.ConfigRev {
					t.Fatalf("expected dirty kept on %s, got dirty=%v applied=%d rev=%d", tc.name, after.ConfigDirty, after.AppliedRev, after.ConfigRev)
				}
				if !isNeedXrayRestart.Load() {
					t.Fatalf("expected restart scheduled on %s", tc.name)
				}
			})
		}
	})

	t.Run("concurrent rev bump during hot apply preserves dirty flag and clean batch confirms rev", func(t *testing.T) {
		isNeedXrayRestart.Store(false)
		if err := nodeSvc.MarkNodeDirtyTx(db, localID); err != nil {
			t.Fatal(err)
		}
		var snap model.Node
		_ = db.First(&snap, localID).Error
		if err := db.Model(&model.Node{}).Where("id = ?", localID).Update("applied_rev", snap.ConfigRev-1).Error; err != nil {
			t.Fatal(err)
		}

		api := &stubLocalXrayHotAPI{
			onAdd: func() {
				_ = nodeSvc.MarkNodeDirtyTx(db, localID)
			},
		}
		openLocalForwardHotAPI = func() (*localForwardHotOps, bool, error) { return api.ops(), true, nil }

		fwdSvc.applyLocalMasterForwardBatchWithMeta(localID, []localRelayForwardOp{{upsert: localFwd}}, localBatchSyncMeta{
			expectedRev: snap.ConfigRev,
			revBumps:    1,
		})

		var mid model.Node
		_ = db.First(&mid, localID).Error
		if !mid.ConfigDirty || mid.AppliedRev != snap.ConfigRev || mid.ConfigRev <= snap.ConfigRev {
			t.Fatalf("expected applied_rev=%d with dirty=true for newer rev, got dirty=%v applied=%d rev=%d",
				snap.ConfigRev, mid.ConfigDirty, mid.AppliedRev, mid.ConfigRev)
		}
		if !isNeedXrayRestart.Load() {
			t.Fatalf("expected isNeedXrayRestart=true when newer rev arrived during hot apply")
		}

		isNeedXrayRestart.Store(false)
		cleanAPI := &stubLocalXrayHotAPI{}
		openLocalForwardHotAPI = func() (*localForwardHotOps, bool, error) { return cleanAPI.ops(), true, nil }
		fwdSvc.applyLocalMasterForwardBatchWithMeta(localID, []localRelayForwardOp{{upsert: localFwd}}, localBatchSyncMeta{
			expectedRev: mid.ConfigRev,
			revBumps:    1,
		})

		var done model.Node
		_ = db.First(&done, localID).Error
		if done.ConfigDirty || done.AppliedRev != mid.ConfigRev {
			t.Fatalf("expected clean confirmation applied_rev=%d dirty=false, got dirty=%v applied=%d rev=%d",
				mid.ConfigRev, done.ConfigDirty, done.AppliedRev, done.ConfigRev)
		}
	})

	t.Run("stale batch enable ops after concurrent disable deletes listener and does not confirm newer rev", func(t *testing.T) {
		isNeedXrayRestart.Store(false)
		var base model.Node
		_ = db.First(&base, localID).Error
		if err := db.Model(&model.Node{}).Where("id = ?", localID).Updates(map[string]any{
			"applied_rev":  base.ConfigRev,
			"config_dirty": false,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := nodeSvc.MarkNodeDirtyTx(db, localID); err != nil {
			t.Fatal(err)
		}
		var staleSnap model.Node
		_ = db.First(&staleSnap, localID).Error

		if err := db.Model(&model.Forward{}).Where("id = ?", localFwd.Id).Update("enable", false).Error; err != nil {
			t.Fatal(err)
		}
		if err := nodeSvc.MarkNodeDirtyTx(db, localID); err != nil {
			t.Fatal(err)
		}
		var newerSnap model.Node
		_ = db.First(&newerSnap, localID).Error

		api := &stubLocalXrayHotAPI{}
		openLocalForwardHotAPI = func() (*localForwardHotOps, bool, error) { return api.ops(), true, nil }
		fwdSvc.applyLocalMasterForwardBatchWithMeta(localID, []localRelayForwardOp{{upsert: localFwd}}, localBatchSyncMeta{
			expectedRev: staleSnap.ConfigRev,
			revBumps:    1,
		})

		if api.addCount != 0 || api.delCount != 1 {
			t.Fatalf("stale enable ops must reconcile against current DB (del only, no add), got add=%d del=%d", api.addCount, api.delCount)
		}
		var after model.Node
		_ = db.First(&after, localID).Error
		if !after.ConfigDirty || after.AppliedRev >= newerSnap.ConfigRev {
			t.Fatalf("stale batch must not confirm newer rev=%d, got dirty=%v applied=%d", newerSnap.ConfigRev, after.ConfigDirty, after.AppliedRev)
		}
		if !isNeedXrayRestart.Load() {
			t.Fatalf("expected isNeedXrayRestart=true on version mismatch")
		}
		if err := db.Model(&model.Forward{}).Where("id = ?", localFwd.Id).Update("enable", true).Error; err != nil {
			t.Fatal(err)
		}
	})

	t.Run("local node QuotaExceeded skips addInbound keeps dirty and schedules restart", func(t *testing.T) {
		isNeedXrayRestart.Store(false)
		if err := db.Model(&model.Node{}).Where("id = ?", localID).Update("quota_exceeded", true).Error; err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = db.Model(&model.Node{}).Where("id = ?", localID).Update("quota_exceeded", false).Error
		}()
		if err := nodeSvc.MarkNodeDirtyTx(db, localID); err != nil {
			t.Fatal(err)
		}
		var snap model.Node
		_ = db.First(&snap, localID).Error
		if err := db.Model(&model.Node{}).Where("id = ?", localID).Update("applied_rev", snap.ConfigRev-1).Error; err != nil {
			t.Fatal(err)
		}

		api := &stubLocalXrayHotAPI{}
		openLocalForwardHotAPI = func() (*localForwardHotOps, bool, error) { return api.ops(), true, nil }
		fwdSvc.applyLocalMasterForwardBatchWithMeta(localID, []localRelayForwardOp{{upsert: localFwd}}, localBatchSyncMeta{
			expectedRev: snap.ConfigRev,
			revBumps:    1,
		})

		if api.addCount != 0 || api.delCount != 1 {
			t.Fatalf("QuotaExceeded local node must not add forward listener, got add=%d del=%d", api.addCount, api.delCount)
		}
		var after model.Node
		_ = db.First(&after, localID).Error
		if !after.ConfigDirty || after.AppliedRev >= snap.ConfigRev {
			t.Fatalf("QuotaExceeded local node must keep dirty=true, got dirty=%v applied=%d rev=%d", after.ConfigDirty, after.AppliedRev, snap.ConfigRev)
		}
		if !isNeedXrayRestart.Load() {
			t.Fatalf("expected isNeedXrayRestart=true when QuotaExceeded")
		}
	})

	t.Run("unknown version or unapplied backlog preserves dirty and schedules restart", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			revDelta int64
			metaFn   func(rev int64) localBatchSyncMeta
		}{
			{
				name:     "unknown meta",
				revDelta: 1,
				metaFn:   func(int64) localBatchSyncMeta { return localBatchSyncMeta{} },
			},
			{
				name:     "unapplied backlog",
				revDelta: 3,
				metaFn:   func(rev int64) localBatchSyncMeta { return localBatchSyncMeta{expectedRev: rev, revBumps: 1} },
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				isNeedXrayRestart.Store(false)
				if err := nodeSvc.MarkNodeDirtyTx(db, localID); err != nil {
					t.Fatal(err)
				}
				var snap model.Node
				_ = db.First(&snap, localID).Error
				applied := max(int64(0), snap.ConfigRev-tc.revDelta)
				if err := db.Model(&model.Node{}).Where("id = ?", localID).Update("applied_rev", applied).Error; err != nil {
					t.Fatal(err)
				}

				api := &stubLocalXrayHotAPI{}
				openLocalForwardHotAPI = func() (*localForwardHotOps, bool, error) { return api.ops(), true, nil }
				fwdSvc.applyLocalMasterForwardBatchWithMeta(localID, []localRelayForwardOp{{upsert: localFwd}}, tc.metaFn(snap.ConfigRev))

				var after model.Node
				_ = db.First(&after, localID).Error
				if !after.ConfigDirty || after.AppliedRev >= snap.ConfigRev {
					t.Fatalf("%s must not clear dirty, got dirty=%v applied=%d rev=%d", tc.name, after.ConfigDirty, after.AppliedRev, snap.ConfigRev)
				}
				if !isNeedXrayRestart.Load() {
					t.Fatalf("%s must schedule xray restart", tc.name)
				}
			})
		}
	})
}

func TestCascadeEndpointUpdatesAreTransactionalAcrossInboundNodeAndMultiHopForward(t *testing.T) {
	setupForwardTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}
	inboundSvc := &InboundService{}
	fwdSvc := &ForwardService{}
	rig := newFakeSyncAgentRig(t, nodeSvc)

	entryProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Entry-Node",
		Address:    "entry.example.com",
		PublicHost: "entry.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}
	midProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Mid-Node",
		Address:    "mid.example.com",
		PublicHost: "mid.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}
	landProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Land-Node",
		Address:    "land.example.com",
		PublicHost: "land.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}

	landNID := landProv.Node.Id
	ib := &model.Inbound{
		UserId:            1,
		NodeID:            &landNID,
		Tag:               "land-vless-443",
		Remark:            "Land-VLESS",
		Enable:            true,
		Port:              443,
		Protocol:          model.VLESS,
		ShareAddrStrategy: "node",
		Settings:          `{"clients":[],"decryption":"none"}`,
		StreamSettings:    `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(ib).Error; err != nil {
		t.Fatal(err)
	}
	ibID := ib.Id

	hop2, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     midProv.Node.Id,
		ListenPort:      33002,
		TargetInboundID: &ibID,
		Remark:          "hop2",
	})
	if err != nil {
		t.Fatal(err)
	}
	customHost := true
	hop2Custom, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:      midProv.Node.Id,
		ListenPort:       33003,
		TargetInboundID:  &ibID,
		TargetHost:       "10.10.0.99",
		TargetHostCustom: &customHost,
		Remark:           "hop2-custom",
	})
	if err != nil {
		t.Fatal(err)
	}
	hop2ID := hop2.Id
	hop1, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     entryProv.Node.Id,
		ListenPort:      33001,
		TargetForwardID: &hop2ID,
		Remark:          "hop1",
	})
	if err != nil {
		t.Fatal(err)
	}

	closeEntry := rig.connect(t, entryProv.Node.Id, entryProv.NodeToken, nil)
	defer closeEntry()
	closeMid := rig.connect(t, midProv.Node.Id, midProv.NodeToken, nil)
	defer closeMid()
	for _, nid := range []int{entryProv.Node.Id, midProv.Node.Id} {
		if err := nodeSvc.SyncAgentNode(context.Background(), nid); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("UpdateInbound rolls back completely when cascading forwards fails and updates host and port on success", func(t *testing.T) {
		rig.resetRPCs()
		injected := errors.New("cascade inbound forwards failed")
		const cbName = "test:fail_inbound_forward_cascade"
		_ = db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "forwards" {
				_ = tx.AddError(injected)
			}
		})

		failForm := *ib
		failForm.Port = 8443
		failForm.ShareAddrStrategy = "custom"
		failForm.ShareAddr = "origin-v2.example.com"
		if _, _, err := inboundSvc.UpdateInbound(&failForm); !errors.Is(err, injected) {
			t.Fatalf("expected injected cascade error, got %v", err)
		}
		_ = db.Callback().Update().Remove(cbName)

		reloadedIb, _ := inboundSvc.GetInbound(ib.Id)
		if reloadedIb.Port != 443 || reloadedIb.ShareAddrStrategy != "node" {
			t.Fatalf("inbound must roll back on cascade failure, got port=%d strategy=%q", reloadedIb.Port, reloadedIb.ShareAddrStrategy)
		}
		if len(rig.rpcsFor(midProv.Node.Id)) != 0 {
			t.Fatalf("expected 0 RPCs to Mid-Node on rolled-back UpdateInbound")
		}

		okForm := *reloadedIb
		okForm.Port = 8443
		okForm.ShareAddrStrategy = "custom"
		okForm.ShareAddr = "origin-v2.example.com"
		if _, _, err := inboundSvc.UpdateInbound(&okForm); err != nil {
			t.Fatalf("UpdateInbound success path: %v", err)
		}
		h2After, _ := fwdSvc.GetByID(hop2.Id)
		h2CustomAfter, _ := fwdSvc.GetByID(hop2Custom.Id)
		if h2After.TargetPort != 8443 || h2After.TargetHost != "origin-v2.example.com" {
			t.Fatalf("expected hop2 updated to origin-v2.example.com:8443, got %s:%d", h2After.TargetHost, h2After.TargetPort)
		}
		if h2CustomAfter.TargetPort != 8443 || h2CustomAfter.TargetHost != "10.10.0.99" {
			t.Fatalf("expected custom host preserved with updated port 8443, got %s:%d", h2CustomAfter.TargetHost, h2CustomAfter.TargetPort)
		}
		if len(rig.rpcsFor(midProv.Node.Id)) != 1 {
			t.Fatalf("expected 1 merged sync_config on Mid-Node, got %d", len(rig.rpcsFor(midProv.Node.Id)))
		}
	})

	t.Run("UpdateAgentNode rolls back host change when forward cascade fails", func(t *testing.T) {
		rig.resetRPCs()
		injected := errors.New("cascade node host failed")
		const cbName = "test:fail_node_host_cascade"
		_ = db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "forwards" {
				_ = tx.AddError(injected)
			}
		})
		_, err := nodeSvc.UpdateAgentNode(midProv.Node.Id, NodeFormInput{
			Name:       "Mid-Node",
			Address:    "mid-v2.example.com",
			PublicHost: "mid-v2.example.com",
		})
		_ = db.Callback().Update().Remove(cbName)
		if !errors.Is(err, injected) {
			t.Fatalf("expected injected error on UpdateAgentNode, got %v", err)
		}
		midAfter, _ := nodeSvc.GetById(midProv.Node.Id)
		if midAfter.PublicHost != "mid.example.com" {
			t.Fatalf("node publicHost must roll back on cascade failure, got %q", midAfter.PublicHost)
		}
		if len(rig.rpcsFor(entryProv.Node.Id)) != 0 {
			t.Fatalf("expected 0 RPCs on Entry-Node when node update rolled back")
		}
	})

	t.Run("ForwardService.Update rolls back downstream port change when upstream dependent cascade fails", func(t *testing.T) {
		rig.resetRPCs()
		injected := errors.New("cascade dependent forward failed")
		const cbName = "test:fail_dependent_forward_cascade"
		var updateCalls atomic.Int32
		_ = db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "forwards" {
				if updateCalls.Add(1) == 2 {
					_ = tx.AddError(injected)
				}
			}
		})
		en := true
		_, err := fwdSvc.Update(context.Background(), hop2.Id, ForwardFormInput{
			RelayNodeID:     midProv.Node.Id,
			ListenPort:      33099,
			Network:         "tcp,udp",
			TargetInboundID: &ibID,
			Remark:          "hop2",
			Enable:          &en,
		})
		_ = db.Callback().Update().Remove(cbName)
		if !errors.Is(err, injected) {
			t.Fatalf("expected injected error on dependent cascade, got %v", err)
		}
		h2After, _ := fwdSvc.GetByID(hop2.Id)
		h1After, _ := fwdSvc.GetByID(hop1.Id)
		if h2After.ListenPort != 33002 || h1After.TargetPort != 33002 {
			t.Fatalf("expected both hop2 and hop1 rolled back to 33002, got hop2=%d hop1.target=%d", h2After.ListenPort, h1After.TargetPort)
		}
		if len(rig.rpcsFor(midProv.Node.Id)) != 0 || len(rig.rpcsFor(entryProv.Node.Id)) != 0 {
			t.Fatalf("expected 0 RPCs when ForwardService.Update rolled back")
		}
	})

	t.Run("HandleAgentHello rolls back publicHost backfill on forward cascade failure and retries on next hello", func(t *testing.T) {
		blankProv, err := nodeSvc.CreateAgentNode(NodeFormInput{Name: "AutoIP-Land"}, "panel.example.com:2053", true)
		if err != nil {
			t.Fatal(err)
		}
		blankNID := blankProv.Node.Id
		blankIb := &model.Inbound{
			UserId:         1,
			NodeID:         &blankNID,
			Tag:            "blank-vless",
			Enable:         true,
			Port:           443,
			Protocol:       model.VLESS,
			Settings:       `{"clients":[],"decryption":"none"}`,
			StreamSettings: `{"network":"tcp","security":"none"}`,
		}
		if err := db.Create(blankIb).Error; err != nil {
			t.Fatal(err)
		}
		seedFwd := &model.Forward{
			RelayNodeID:     midProv.Node.Id,
			ListenPort:      33444,
			Network:         "tcp,udp",
			TargetInboundID: &blankIb.Id,
			TargetHost:      "old-placeholder.example.com",
			TargetPort:      443,
			Enable:          true,
		}
		if err := db.Create(seedFwd).Error; err != nil {
			t.Fatal(err)
		}

		const cbName = "test:fail_hello_cascade"
		_ = db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "forwards" {
				_ = tx.AddError(errors.New("hello cascade fail"))
			}
		})
		nodeSvc.HandleAgentHello(context.Background(), blankProv.Node.Id, "203.0.113.88", 10, agentproto.HelloPayload{AgentVersion: "2.0.10"})
		_ = db.Callback().Update().Remove(cbName)

		midCheck, _ := nodeSvc.GetById(blankProv.Node.Id)
		if midCheck.PublicHost != "" {
			t.Fatalf("expected public_host backfill rolled back on cascade failure, got %q", midCheck.PublicHost)
		}

		nodeSvc.HandleAgentHello(context.Background(), blankProv.Node.Id, "203.0.113.88", 10, agentproto.HelloPayload{AgentVersion: "2.0.10"})
		retryNode, _ := nodeSvc.GetById(blankProv.Node.Id)
		retryFwd, _ := fwdSvc.GetByID(seedFwd.Id)
		if retryNode.PublicHost != "203.0.113.88" || retryFwd.TargetHost != "203.0.113.88" {
			t.Fatalf("expected next hello retry to backfill node and forward host, got node=%q fwd=%q", retryNode.PublicHost, retryFwd.TargetHost)
		}
	})
}

func TestForwardAndInboundNoOpMetadataEditsZeroRebuildAndRecoveryApplies(t *testing.T) {
	setupForwardTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}
	inboundSvc := &InboundService{}
	fwdSvc := &ForwardService{}
	rig := newFakeSyncAgentRig(t, nodeSvc)

	relayProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Relay-NoOp",
		Address:    "relay-noop.example.com",
		PublicHost: "relay-noop.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}
	otherProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Relay-Other",
		Address:    "relay-other.example.com",
		PublicHost: "relay-other.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}
	extProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Front-Ext",
		Mode:       "external",
		PublicHost: "front-ext.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}

	relayNID := relayProv.Node.Id
	ib := &model.Inbound{
		UserId:         1,
		NodeID:         &relayNID,
		Tag:            "noop-vless",
		Remark:         "orig-ib",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		SubSortIndex:   1,
		Settings:       `{"clients":[],"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(ib).Error; err != nil {
		t.Fatal(err)
	}
	ibID := ib.Id

	futureMs := time.Now().Add(48 * time.Hour).UnixMilli()
	activeFwd, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID: relayProv.Node.Id,
		ListenPort:  34101,
		TargetHost:  "198.51.100.20",
		TargetPort:  443,
		ExpiryTime:  futureMs,
		Remark:      "orig-remark",
		SubRemark:   "orig-sub",
	})
	if err != nil {
		t.Fatal(err)
	}

	closeRelay := rig.connect(t, relayProv.Node.Id, relayProv.NodeToken, nil)
	defer closeRelay()
	closeOther := rig.connect(t, otherProv.Node.Id, otherProv.NodeToken, nil)
	defer closeOther()

	if err := nodeSvc.SyncAgentNode(context.Background(), relayProv.Node.Id); err != nil {
		t.Fatal(err)
	}
	if err := nodeSvc.SyncAgentNode(context.Background(), otherProv.Node.Id); err != nil {
		t.Fatal(err)
	}

	var baseRelay, baseOther model.Node
	_ = db.First(&baseRelay, relayProv.Node.Id).Error
	_ = db.First(&baseOther, otherProv.Node.Id).Error
	rig.resetRPCs()

	enTrue := true
	if _, err := fwdSvc.Update(context.Background(), activeFwd.Id, ForwardFormInput{
		RelayNodeID: relayProv.Node.Id,
		ListenPort:  34101,
		Network:     "tcp,udp",
		TargetHost:  "198.51.100.20",
		TargetPort:  443,
		ExpiryTime:  time.Now().Add(72 * time.Hour).UnixMilli(),
		Remark:      "new-remark",
		SubRemark:   "new-sub-remark",
		Enable:      &enTrue,
	}); err != nil {
		t.Fatalf("metadata-only forward update: %v", err)
	}

	enFalse := false
	disabledFwd, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID: relayProv.Node.Id,
		ListenPort:  34102,
		TargetHost:  "198.51.100.21",
		TargetPort:  443,
		Enable:      &enFalse,
		Remark:      "disabled-fwd",
	})
	if err != nil {
		t.Fatalf("create disabled forward: %v", err)
	}
	if disabledFwd.Enable {
		t.Fatalf("Create with explicit Enable=false returned Enable=true")
	}
	var rawDisabled model.Forward
	if err := db.Where("id = ?", disabledFwd.Id).First(&rawDisabled).Error; err != nil {
		t.Fatal(err)
	}
	if rawDisabled.Enable {
		t.Fatalf("Create with explicit Enable=false persisted enable=true in DB")
	}
	var afterDisabledCreate model.Node
	_ = db.First(&afterDisabledCreate, relayProv.Node.Id).Error
	if afterDisabledCreate.ConfigRev != baseRelay.ConfigRev || afterDisabledCreate.ConfigDirty || len(rig.rpcsFor(relayProv.Node.Id)) != 0 {
		t.Fatalf("creating disabled forward must not dirty node or push RPC, rev=%d->%d dirty=%v rpcs=%d",
			baseRelay.ConfigRev, afterDisabledCreate.ConfigRev, afterDisabledCreate.ConfigDirty, len(rig.rpcsFor(relayProv.Node.Id)))
	}
	if _, err := fwdSvc.Update(context.Background(), disabledFwd.Id, ForwardFormInput{
		RelayNodeID: otherProv.Node.Id,
		ListenPort:  34102,
		TargetHost:  "198.51.100.22",
		TargetPort:  8443,
		Enable:      &enFalse,
		Remark:      "moved-while-disabled",
	}); err != nil {
		t.Fatalf("move disabled forward: %v", err)
	}
	if err := fwdSvc.Delete(context.Background(), disabledFwd.Id); err != nil {
		t.Fatalf("delete disabled forward: %v", err)
	}
	if _, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     extProv.Node.Id,
		ListenPort:      21001,
		TargetInboundID: &ibID,
		Remark:          "ext-front-fwd",
	}); err != nil {
		t.Fatalf("create external front forward: %v", err)
	}

	ibEdit := *ib
	ibEdit.Remark = "renamed-ib"
	ibEdit.SubSortIndex = 4
	ibEdit.ExpiryTime = time.Now().Add(96 * time.Hour).UnixMilli()
	if _, needRestart, err := inboundSvc.UpdateInbound(&ibEdit); err != nil {
		t.Fatalf("metadata-only UpdateInbound: %v", err)
	} else if needRestart {
		t.Fatalf("expected needRestart=false on metadata-only UpdateInbound")
	}

	var afterNoOpRelay, afterNoOpOther model.Node
	_ = db.First(&afterNoOpRelay, relayProv.Node.Id).Error
	_ = db.First(&afterNoOpOther, otherProv.Node.Id).Error
	if afterNoOpRelay.ConfigRev != baseRelay.ConfigRev || afterNoOpRelay.ConfigDirty {
		t.Fatalf("expected 0 rev change on Relay-NoOp for no-op edits, before=%d after=%d dirty=%v",
			baseRelay.ConfigRev, afterNoOpRelay.ConfigRev, afterNoOpRelay.ConfigDirty)
	}
	if afterNoOpOther.ConfigRev != baseOther.ConfigRev || afterNoOpOther.ConfigDirty {
		t.Fatalf("expected 0 rev change on Relay-Other for disabled move, before=%d after=%d dirty=%v",
			baseOther.ConfigRev, afterNoOpOther.ConfigRev, afterNoOpOther.ConfigDirty)
	}
	if len(rig.rpcsFor(relayProv.Node.Id)) != 0 || len(rig.rpcsFor(otherProv.Node.Id)) != 0 {
		t.Fatalf("expected 0 Agent RPCs for no-op metadata edits, got relay=%d other=%d",
			len(rig.rpcsFor(relayProv.Node.Id)), len(rig.rpcsFor(otherProv.Node.Id)))
	}

	pastMs := time.Now().Add(-time.Hour).UnixMilli()
	if _, err := fwdSvc.Update(context.Background(), activeFwd.Id, ForwardFormInput{
		RelayNodeID: relayProv.Node.Id,
		ListenPort:  34101,
		Network:     "tcp,udp",
		TargetHost:  "198.51.100.20",
		TargetPort:  443,
		ExpiryTime:  pastMs,
		Enable:      &enTrue,
	}); err != nil {
		t.Fatalf("expire forward: %v", err)
	}
	expiredRow, _ := fwdSvc.GetByID(activeFwd.Id)
	if !expiredRow.AutoDisabled || expiredRow.IsActive() {
		t.Fatalf("expected forward auto-disabled when expiry moved to past")
	}

	rig.resetRPCs()
	if _, err := fwdSvc.Update(context.Background(), activeFwd.Id, ForwardFormInput{
		RelayNodeID: relayProv.Node.Id,
		ListenPort:  34101,
		Network:     "tcp,udp",
		TargetHost:  "198.51.100.20",
		TargetPort:  443,
		ExpiryTime:  time.Now().Add(72 * time.Hour).UnixMilli(),
		Enable:      &enTrue,
	}); err != nil {
		t.Fatalf("recover forward by extending expiry: %v", err)
	}
	recoveredRow, _ := fwdSvc.GetByID(activeFwd.Id)
	if recoveredRow.AutoDisabled || !recoveredRow.IsActive() {
		t.Fatalf("expected forward recovered and active after extending expiry")
	}
	if len(rig.rpcsFor(relayProv.Node.Id)) == 0 {
		t.Fatalf("expected Agent RPC dispatched when forward recovers to active")
	}
}

func TestSubPreviewShareResolveConsistencyAndFailClosedDBErrors(t *testing.T) {
	setupForwardTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}
	inboundSvc := &InboundService{}
	clientSvc := &ClientService{}
	fwdSvc := &ForwardService{}
	subSvc := &SubService{}

	frontProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "深圳前置",
		Mode:       "external",
		PublicHost: "sz-front.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}
	midProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "香港中继",
		Address:    "hk-mid.example.com",
		PublicHost: "hk-mid.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}
	landProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "东京落地",
		Address:    "jp-secret.example.com",
		PublicHost: "jp-secret.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}

	clients := []model.Client{
		{
			Email:   "consistent@xmb",
			ID:      "11111111-2222-3333-4444-555555555555",
			SubID:   "subconsistent001",
			Flow:    "xtls-rprx-vision",
			TotalGB: 1000,
			Enable:  true,
		},
	}
	landNID := landProv.Node.Id
	landIb := &model.Inbound{
		UserId:         1,
		NodeID:         &landNID,
		Tag:            "jp-vless",
		Remark:         "JP-Direct",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		SubSortIndex:   1,
		Settings:       `{"clients":` + extractClientsArrayJSON(t, clientsSettings(t, clients)) + `,"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(landIb).Error; err != nil {
		t.Fatal(err)
	}
	if err := inboundSvc.clientService.SyncInbound(nil, landIb.Id, clients); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&xray.ClientTraffic{
		InboundId: landIb.Id,
		Email:     "consistent@xmb",
		Enable:    true,
		Up:        100,
		Down:      100,
		Total:     1000,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ClientGlobalTraffic{
		MasterGuid: "master-1",
		Email:      "consistent@xmb",
		Up:         200,
		Down:       200,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := clientSvc.SetExternalLinksByEmail("consistent@xmb", []ExternalLinkInput{
		{Kind: "link", Value: "vless://11111111-2222-3333-4444-555555555555@ext-only.example.com:443?security=none#ExtOnly", Remark: "ExtOnly"},
	}); err != nil {
		t.Fatal(err)
	}

	ibID := landIb.Id
	hop2, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     midProv.Node.Id,
		ListenPort:      35002,
		TargetInboundID: &ibID,
	})
	if err != nil {
		t.Fatal(err)
	}
	hop2ID := hop2.Id
	hop1, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     frontProv.Node.Id,
		ListenPort:      25001,
		TargetForwardID: &hop2ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := subSvc.Resolve("subconsistent001", "panel.example.com:2053")
	if err != nil {
		t.Fatalf("baseline Resolve: %v", err)
	}
	if !strings.Contains(res.UserInfo, "upload=200; download=200;") {
		t.Fatalf("expected global traffic overlaid in UserInfo, got %q", res.UserInfo)
	}
	decoded, _ := base64.StdEncoding.DecodeString(res.Body)
	if strings.Contains(string(decoded), "jp-secret.example.com") || !strings.Contains(string(decoded), "sz-front.example.com:25001") {
		t.Fatalf("expected external front entry without direct leak, got:\n%s", string(decoded))
	}
	preview, err := subSvc.PreviewByEmail("consistent@xmb", "panel.example.com:2053")
	if err != nil || len(preview) != 2 {
		t.Fatalf("baseline PreviewByEmail: items=%+v err=%v", preview, err)
	}
	share, err := fwdSvc.GetShareLinks(hop1.Id, "panel.example.com:2053")
	if err != nil || len(share) != 1 || !strings.Contains(share[0].Link, "sz-front.example.com:25001") {
		t.Fatalf("baseline GetShareLinks: %+v (%v)", share, err)
	}

	for _, table := range []string{"client_global_traffics", "client_traffics", "forwards", "nodes", "inbounds", "client_inbounds", "client_external_links", "settings"} {
		t.Run("db query failure on "+table+" fails closed in Resolve PreviewByEmail and GetShareLinks", func(t *testing.T) {
			cbName := "test:fail_strict_sub_" + table
			injected := errors.New("injected db error on " + table)
			if err := db.Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == table {
					_ = tx.AddError(injected)
				}
			}); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Callback().Query().Remove(cbName) }()

			if got, rErr := subSvc.Resolve("subconsistent001", "panel.example.com:2053"); !errors.Is(rErr, injected) {
				t.Fatalf("Resolve(%s): expected injected error, got res=%+v err=%v", table, got, rErr)
			} else if IsSubNotFound(rErr) {
				t.Fatalf("Resolve(%s): DB error must not be treated as 404", table)
			}

			if got, pErr := subSvc.PreviewByEmail("consistent@xmb", "panel.example.com:2053"); !errors.Is(pErr, injected) {
				t.Fatalf("PreviewByEmail(%s): expected injected error, got items=%+v err=%v", table, got, pErr)
			}

			if table != "client_external_links" {
				if got, sErr := fwdSvc.GetShareLinks(hop1.Id, "panel.example.com:2053"); !errors.Is(sErr, injected) {
					t.Fatalf("GetShareLinks(%s): expected injected error, got links=%+v err=%v", table, got, sErr)
				}
			}
		})
	}

	t.Run("global traffic quota exhaustion suppresses Resolve PreviewByEmail and GetShareLinks consistently", func(t *testing.T) {
		if err := db.Model(&model.ClientGlobalTraffic{}).
			Where("email = ?", "consistent@xmb").
			Updates(map[string]any{"up": int64(700), "down": int64(400)}).Error; err != nil {
			t.Fatal(err)
		}
		subAfter, err := subSvc.Resolve("subconsistent001", "panel.example.com:2053")
		if err != nil || subAfter.Body != "" {
			t.Fatalf("expected empty Resolve body when global traffic exhausted, got %+v (%v)", subAfter, err)
		}
		prevAfter, err := subSvc.PreviewByEmail("consistent@xmb", "panel.example.com:2053")
		if err != nil || len(prevAfter) != 0 {
			t.Fatalf("expected empty PreviewByEmail when global traffic exhausted, got %+v (%v)", prevAfter, err)
		}
		shareAfter, err := fwdSvc.GetShareLinks(hop1.Id, "panel.example.com:2053")
		if err != nil || len(shareAfter) != 0 {
			t.Fatalf("expected empty GetShareLinks when global traffic exhausted, got %+v (%v)", shareAfter, err)
		}

		if err := db.Model(&model.ClientGlobalTraffic{}).
			Where("email = ?", "consistent@xmb").
			Updates(map[string]any{"up": int64(100), "down": int64(100)}).Error; err != nil {
			t.Fatal(err)
		}
	})

	t.Run("disabling middle hop suppresses Resolve PreviewByEmail and GetShareLinks consistently without leaking direct", func(t *testing.T) {
		if _, err := fwdSvc.SetEnable(context.Background(), hop2.Id, false); err != nil {
			t.Fatal(err)
		}
		subAfter, err := subSvc.Resolve("subconsistent001", "panel.example.com:2053")
		if err != nil {
			t.Fatalf("Resolve after hop2 disabled: %v", err)
		}
		rawSub, _ := base64.StdEncoding.DecodeString(subAfter.Body)
		if strings.Contains(string(rawSub), "jp-secret.example.com") || strings.Contains(string(rawSub), "sz-front.example.com") {
			t.Fatalf("disabled chain must not emit broken chain or direct landing, got:\n%s", string(rawSub))
		}
		shareAfter, err := fwdSvc.GetShareLinks(hop1.Id, "panel.example.com:2053")
		if err != nil || len(shareAfter) != 0 {
			t.Fatalf("expected empty GetShareLinks when middle hop disabled, got %+v (%v)", shareAfter, err)
		}
	})
}

func TestForwardGlobalSortBackwardCompatAndExplicitFirstForOtherUsers(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	db := database.GetDB()
	nodeSvc := &NodeService{}
	inboundSvc := &InboundService{}
	fwdSvc := &ForwardService{}
	subSvc := &SubService{}

	relay1Prov, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Relay-Sort-1",
		Address:    "relay-sort-1.example.com",
		PublicHost: "relay-sort-1.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}
	relay2Prov, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Relay-Sort-2",
		Address:    "relay-sort-2.example.com",
		PublicHost: "relay-sort-2.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}
	landProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "Land-Sort",
		Address:    "land-sort.example.com",
		PublicHost: "land-sort.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatal(err)
	}

	clients := []model.Client{
		{
			Email:  "alice@sort",
			ID:     "aaaaaaaa-1111-2222-3333-444444444444",
			SubID:  "subalicesort0001",
			Enable: true,
		},
		{
			Email:  "bob@sort",
			ID:     "bbbbbbbb-1111-2222-3333-444444444444",
			SubID:  "subbobsort000002",
			Enable: true,
		},
	}
	landNID := landProv.Node.Id

	makeIbFor := func(tag, remark string, port, sortIdx int, forceDirect bool, ibClients []model.Client) *model.Inbound {
		t.Helper()
		ib := &model.Inbound{
			UserId:         1,
			NodeID:         &landNID,
			Tag:            tag,
			Remark:         remark,
			Enable:         true,
			Port:           port,
			Protocol:       model.VLESS,
			SubSortIndex:   sortIdx,
			ForceDirectSub: forceDirect,
			Settings:       `{"clients":` + extractClientsArrayJSON(t, clientsSettings(t, ibClients)) + `,"decryption":"none"}`,
			StreamSettings: `{"network":"tcp","security":"none"}`,
		}
		if err := db.Create(ib).Error; err != nil {
			t.Fatalf("create inbound %s: %v", tag, err)
		}
		if err := inboundSvc.clientService.SyncInbound(nil, ib.Id, ibClients); err != nil {
			t.Fatalf("sync inbound %s: %v", tag, err)
		}
		return ib
	}

	ibEarly := makeIbFor("ib-early", "Early-Direct", 4001, 2, false, clients)
	ibMid := makeIbFor("ib-mid", "Mid-Land", 4002, 4, false, clients)
	ibLate := makeIbFor("ib-late", "Late-Land", 4003, 5, true, clients)
	ibTail := makeIbFor("ib-tail", "Tail-Land", 4004, 8, false, clients)
	ibBobOnlyDefault := makeIbFor("ib-bob-default", "Bob-Default-Direct", 4005, 1, false, []model.Client{clients[1]})

	legacyLateFwd := &model.Forward{
		RelayNodeID:     relay1Prov.Node.Id,
		ListenPort:      36001,
		Network:         "tcp,udp",
		TargetInboundID: &ibLate.Id,
		TargetHost:      "land-sort.example.com",
		TargetPort:      ibLate.Port,
		SubSortIndex:    1,
		SubRemark:       "LegacyLateFwd",
		Enable:          true,
	}
	if err := db.Create(legacyLateFwd).Error; err != nil {
		t.Fatal(err)
	}
	legacyTailFwd := &model.Forward{
		RelayNodeID:     relay1Prov.Node.Id,
		ListenPort:      36002,
		Network:         "tcp,udp",
		TargetInboundID: &ibTail.Id,
		TargetHost:      "land-sort.example.com",
		TargetPort:      ibTail.Port,
		SubSortIndex:    1,
		SubRemark:       "LegacyTailFwd",
		Enable:          true,
	}
	if err := db.Create(legacyTailFwd).Error; err != nil {
		t.Fatal(err)
	}
	explicitRank3Fwd := &model.Forward{
		RelayNodeID:     relay1Prov.Node.Id,
		ListenPort:      36003,
		Network:         "tcp,udp",
		TargetInboundID: &ibMid.Id,
		TargetHost:      "land-sort.example.com",
		TargetPort:      ibMid.Port,
		SubSortIndex:    3,
		SubRemark:       "ExplicitRank3Fwd",
		Enable:          true,
	}
	if err := db.Create(explicitRank3Fwd).Error; err != nil {
		t.Fatal(err)
	}

	previewKeys := func(email string) []string {
		t.Helper()
		items, err := subSvc.PreviewByEmail(email, "panel.example.com:2053")
		if err != nil {
			t.Fatalf("PreviewByEmail(%s): %v", email, err)
		}
		keys := make([]string, 0, len(items))
		for _, it := range items {
			keys = append(keys, it.Key)
		}
		return keys
	}
	subRemarks := func(subID string) []string {
		t.Helper()
		res, err := subSvc.Resolve(subID, "panel.example.com:2053")
		if err != nil {
			t.Fatalf("Resolve(%s): %v", subID, err)
		}
		raw, err := base64.StdEncoding.DecodeString(res.Body)
		if err != nil {
			t.Fatalf("decode sub: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		out := make([]string, 0, len(lines))
		for _, line := range lines {
			if idx := strings.LastIndex(line, "#"); idx >= 0 {
				out = append(out, line[idx+1:])
			}
		}
		return out
	}

	ibEarlyKey := "ib:" + itoaTest(ibEarly.Id)
	ibLateKey := "ib:" + itoaTest(ibLate.Id)
	ibBobOnlyKey := "ib:" + itoaTest(ibBobOnlyDefault.Id)
	legacyLateKey := "fwd:" + itoaTest(legacyLateFwd.Id)
	legacyTailKey := "fwd:" + itoaTest(legacyTailFwd.Id)
	explicitRank3Key := "fwd:" + itoaTest(explicitRank3Fwd.Id)

	wantLegacyOrder := []string{ibBobOnlyKey, ibEarlyKey, explicitRank3Key, ibLateKey, legacyLateKey, legacyTailKey}
	if got := previewKeys("bob@sort"); strings.Join(got, ",") != strings.Join(wantLegacyOrder, ",") {
		t.Fatalf("legacy default=1 forward must inherit terminal inbound sort:\ngot:  %v\nwant: %v", got, wantLegacyOrder)
	}

	if err := subSvc.SaveOrderByEmail("alice@sort", SubOrderSaveInput{
		Keys:        []string{legacyLateKey, ibEarlyKey, explicitRank3Key, ibLateKey},
		ApplyGlobal: true,
	}); err != nil {
		t.Fatalf("SaveOrderByEmail: %v", err)
	}

	var rawExplicitFirst model.Forward
	if err := db.Where("id = ?", legacyLateFwd.Id).First(&rawExplicitFirst).Error; err != nil {
		t.Fatal(err)
	}
	if rawExplicitFirst.SubSortIndex != model.ForwardExplicitFirstSortIndex {
		t.Fatalf("expected sentinel %d stored in DB for explicit first, got %d", model.ForwardExplicitFirstSortIndex, rawExplicitFirst.SubSortIndex)
	}
	apiView, err := fwdSvc.GetByID(legacyLateFwd.Id)
	if err != nil {
		t.Fatal(err)
	}
	if apiView.SubSortIndex != 1 {
		t.Fatalf("external API SubSortIndex must remain 1-based, got %d", apiView.SubSortIndex)
	}

	wantGlobalOrder := []string{legacyLateKey, ibBobOnlyKey, ibEarlyKey, explicitRank3Key, ibLateKey, legacyTailKey}
	if gotBob := previewKeys("bob@sort"); strings.Join(gotBob, ",") != strings.Join(wantGlobalOrder, ",") {
		t.Fatalf("bob without personal order must see explicit first forward before unseen default inbound J and untouched legacy forward last:\ngot:  %v\nwant: %v", gotBob, wantGlobalOrder)
	}
	if gotSubRemarks := subRemarks("subbobsort000002"); len(gotSubRemarks) != 6 || gotSubRemarks[0] != "LegacyLateFwd" || gotSubRemarks[1] != "Bob-Default-Direct" || gotSubRemarks[5] != "LegacyTailFwd" {
		t.Fatalf("bob Resolve subscription order mismatch: %v", gotSubRemarks)
	}

	if err := database.CloseDB(); err != nil {
		t.Fatal(err)
	}
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("second InitDB (repeated startup): %v", err)
	}
	db = database.GetDB()

	var afterRestartFirst, afterRestartLegacy, afterRestartRank3 model.Forward
	_ = db.Where("id = ?", legacyLateFwd.Id).First(&afterRestartFirst).Error
	_ = db.Where("id = ?", legacyTailFwd.Id).First(&afterRestartLegacy).Error
	_ = db.Where("id = ?", explicitRank3Fwd.Id).First(&afterRestartRank3).Error
	if afterRestartFirst.SubSortIndex != model.ForwardExplicitFirstSortIndex || afterRestartLegacy.SubSortIndex != 1 || afterRestartRank3.SubSortIndex != 3 {
		t.Fatalf("repeated startup corrupted forward sort values: first=%d legacy=%d rank3=%d",
			afterRestartFirst.SubSortIndex, afterRestartLegacy.SubSortIndex, afterRestartRank3.SubSortIndex)
	}
	if gotBob := previewKeys("bob@sort"); strings.Join(gotBob, ",") != strings.Join(wantGlobalOrder, ",") {
		t.Fatalf("bob order changed after repeated startup:\ngot:  %v\nwant: %v", gotBob, wantGlobalOrder)
	}

	echoOne := 1
	enTrue := true
	if _, err := fwdSvc.Update(context.Background(), legacyLateFwd.Id, ForwardFormInput{
		RelayNodeID:     relay1Prov.Node.Id,
		ListenPort:      36001,
		TargetInboundID: &ibLate.Id,
		SubRemark:       "LegacyLateFwd",
		SubSortIndex:    &echoOne,
		Remark:          "edited-explicit-first",
		Enable:          &enTrue,
	}); err != nil {
		t.Fatalf("update explicit first with echoed 1: %v", err)
	}
	if _, err := fwdSvc.Update(context.Background(), legacyTailFwd.Id, ForwardFormInput{
		RelayNodeID:     relay1Prov.Node.Id,
		ListenPort:      36002,
		TargetInboundID: &ibTail.Id,
		SubRemark:       "LegacyTailFwd",
		SubSortIndex:    &echoOne,
		Remark:          "edited-legacy-inherit",
		Enable:          &enTrue,
	}); err != nil {
		t.Fatalf("update legacy inherit with echoed 1: %v", err)
	}

	if migRes, err := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
		Ids:               []int{legacyLateFwd.Id, legacyTailFwd.Id, explicitRank3Fwd.Id},
		Action:            "migrate",
		TargetRelayNodeID: relay2Prov.Node.Id,
	}); err != nil || migRes.Updated != 3 {
		t.Fatalf("migrate sorted forwards: res=%+v err=%v", migRes, err)
	}

	var afterMigFirst, afterMigLegacy, afterMigRank3 model.Forward
	_ = db.Where("id = ?", legacyLateFwd.Id).First(&afterMigFirst).Error
	_ = db.Where("id = ?", legacyTailFwd.Id).First(&afterMigLegacy).Error
	_ = db.Where("id = ?", explicitRank3Fwd.Id).First(&afterMigRank3).Error
	if afterMigFirst.SubSortIndex != model.ForwardExplicitFirstSortIndex || afterMigLegacy.SubSortIndex != 1 || afterMigRank3.SubSortIndex != 3 {
		t.Fatalf("update or migrate corrupted forward sort values: first=%d legacy=%d rank3=%d",
			afterMigFirst.SubSortIndex, afterMigLegacy.SubSortIndex, afterMigRank3.SubSortIndex)
	}
	if gotBob := previewKeys("bob@sort"); strings.Join(gotBob, ",") != strings.Join(wantGlobalOrder, ",") {
		t.Fatalf("bob order changed after update and migrate:\ngot:  %v\nwant: %v", gotBob, wantGlobalOrder)
	}

	wantBobPersonal := []string{ibBobOnlyKey, legacyLateKey, ibEarlyKey, explicitRank3Key, ibLateKey, legacyTailKey}
	if err := subSvc.SaveOrderByEmail("bob@sort", SubOrderSaveInput{
		Keys:        wantBobPersonal,
		ApplyGlobal: false,
	}); err != nil {
		t.Fatalf("SaveOrderByEmail personal for bob: %v", err)
	}
	if gotBobPersonal := previewKeys("bob@sort"); strings.Join(gotBobPersonal, ",") != strings.Join(wantBobPersonal, ",") {
		t.Fatalf("bob personal order must override global explicit first:\ngot:  %v\nwant: %v", gotBobPersonal, wantBobPersonal)
	}
	wantAliceGlobal := []string{legacyLateKey, ibEarlyKey, explicitRank3Key, ibLateKey, legacyTailKey}
	if gotAlice := previewKeys("alice@sort"); strings.Join(gotAlice, ",") != strings.Join(wantAliceGlobal, ",") {
		t.Fatalf("alice order must stay unaffected by bob personal order:\ngot:  %v\nwant: %v", gotAlice, wantAliceGlobal)
	}
}
