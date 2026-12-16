package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func TestPanelBroadcastCoalescesHeartbeatsAndSharesSnapshots(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	nodeSvc := &NodeService{}
	prov, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:    "HB-Node-1",
		Address: "hb1.example.com",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode: %v", err)
	}
	nodeID := prov.Node.Id

	prevWin := panelBroadcastCoalesceWindow
	panelBroadcastCoalesceWindow = 60 * time.Millisecond
	t.Cleanup(func() {
		cancelPendingPanelBroadcast()
		WaitPanelBroadcastIdleForTest()
		panelBroadcastCoalesceWindow = prevWin
		panelBroadcastHasClientsOverride = nil
	})

	t.Run("skips DB queries completely when no browser websocket is connected", func(t *testing.T) {
		panelBroadcastHasClientsOverride = func() bool { return false }
		panelBroadcastPassCount.Store(0)
		panelBroadcastNodesQueryCount.Store(0)
		panelBroadcastForwardsQueryCount.Store(0)

		for range 20 {
			nodeSvc.HandleAgentHeartbeat(context.Background(), nodeID, "203.0.113.1", 12, agentproto.HeartbeatPayload{
				AgentVersion: "2.0.9",
				XrayState:    "running",
				AppliedRev:   prov.Node.ConfigRev,
			})
		}
		time.Sleep(100 * time.Millisecond)
		WaitPanelBroadcastIdleForTest()

		if got := panelBroadcastNodesQueryCount.Load(); got != 0 {
			t.Fatalf("expected 0 node summary queries when no WS client connected, got %d", got)
		}
		if got := panelBroadcastForwardsQueryCount.Load(); got != 0 {
			t.Fatalf("expected 0 forward list queries when no WS client connected, got %d", got)
		}
	})

	t.Run("coalesces 50 heartbeats within window into 1 shared nodes and forwards query pass", func(t *testing.T) {
		panelBroadcastHasClientsOverride = func() bool { return true }
		panelBroadcastCoalesceWindow = 350 * time.Millisecond
		cancelPendingPanelBroadcast()
		WaitPanelBroadcastIdleForTest()
		panelBroadcastPassCount.Store(0)
		panelBroadcastNodesQueryCount.Store(0)
		panelBroadcastForwardsQueryCount.Store(0)

		for range 50 {
			nodeSvc.HandleAgentHeartbeat(context.Background(), nodeID, "203.0.113.1", 15, agentproto.HeartbeatPayload{
				AgentVersion: "2.0.9",
				XrayState:    "running",
				AppliedRev:   prov.Node.ConfigRev,
			})
			ScheduleForwardsBroadcastCoalesced()
		}
		WaitPanelBroadcastIdleForTest()

		passes := panelBroadcastPassCount.Load()
		nodeQueries := panelBroadcastNodesQueryCount.Load()
		fwdQueries := panelBroadcastForwardsQueryCount.Load()
		if passes != 1 || nodeQueries != 1 || fwdQueries != 1 {
			t.Fatalf("expected 1 coalesced shared pass (1 nodes + 1 forwards), got passes=%d nodes=%d forwards=%d", passes, nodeQueries, fwdQueries)
		}
	})

	t.Run("offline transition flushes immediately without waiting for coalesce window", func(t *testing.T) {
		panelBroadcastHasClientsOverride = func() bool { return true }
		panelBroadcastCoalesceWindow = 5 * time.Second
		cancelPendingPanelBroadcast()
		WaitPanelBroadcastIdleForTest()
		panelBroadcastPassCount.Store(0)

		ScheduleNodesBroadcastCoalesced()
		start := time.Now()
		nodeSvc.HandleAgentOffline(nodeID, "connection closed")
		WaitPanelBroadcastIdleForTest()
		elapsed := time.Since(start)

		if elapsed >= 2*time.Second {
			t.Fatalf("expected immediate offline flush, took %s", elapsed)
		}
		if got := panelBroadcastPassCount.Load(); got != 1 {
			t.Fatalf("expected 1 immediate merged pass on offline event, got %d", got)
		}

		var row model.Node
		if err := database.GetDB().First(&row, nodeID).Error; err != nil {
			t.Fatalf("reload node: %v", err)
		}
		if row.Status != "offline" {
			t.Fatalf("expected offline status, got %q", row.Status)
		}
	})
}
