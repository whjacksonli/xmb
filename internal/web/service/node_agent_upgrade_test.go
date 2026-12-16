package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func stubMasterAgentTag(t *testing.T, tag string, ok bool) {
	t.Helper()
	prev := masterAgentTagFunc
	masterAgentTagFunc = func() (string, bool) { return tag, ok }
	t.Cleanup(func() { masterAgentTagFunc = prev })
}

func resetAgentUpgradeTestEnv(t *testing.T) {
	t.Helper()
	sharedAgentUpgradeCoord.reset()
	prevCall := agentUpgradeCallFunc
	prevOnline := agentUpgradeOnlineFunc
	prevAuto := agentUpgradeAutoEnabledFunc
	prevStable := agentUpgradeStableWindow
	prevConfirm := agentUpgradeConfirmTimeout
	prevStale := agentUpgradeStaleAfter
	t.Cleanup(func() {
		sharedAgentUpgradeCoord.reset()
		agentUpgradeCallFunc = prevCall
		agentUpgradeOnlineFunc = prevOnline
		agentUpgradeAutoEnabledFunc = prevAuto
		agentUpgradeStableWindow = prevStable
		agentUpgradeConfirmTimeout = prevConfirm
		agentUpgradeStaleAfter = prevStale
	})
}

func waitForCondition(t *testing.T, timeout time.Duration, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for condition: %s", msg)
}

func createTestAgentNode(t *testing.T, svc *NodeService, name, ver string, enable bool) int {
	t.Helper()
	prov, err := svc.CreateAgentNode(NodeFormInput{
		Name:    name,
		Address: name + ".example.com",
		Enable:  &enable,
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode(%s): %v", name, err)
	}
	if err := database.GetDB().Model(model.Node{}).Where("id = ?", prov.Node.Id).Updates(map[string]any{
		"agent_version": ver,
		"status":        "online",
	}).Error; err != nil {
		t.Fatalf("seed agent version: %v", err)
	}
	return prov.Node.Id
}

func TestCompareAgentSemver(t *testing.T) {
	cases := []struct {
		a, b   string
		want   int
		wantOK bool
	}{
		{"2.0.2", "v2.0.3", -1, true},
		{"2.0.10", "2.0.9", 1, true},
		{"v2.0.3", "2.0.3", 0, true},
		{"dev+abcd1234", "2.0.3", 0, false},
		{"", "2.0.3", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.a+"_vs_"+tc.b, func(t *testing.T) {
			got, ok := compareAgentSemver(tc.a, tc.b)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("compareAgentSemver(%q, %q) = %d, %v; want %d, %v", tc.a, tc.b, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestAgentAutoUpgradeTarget(t *testing.T) {
	t.Run("older agent on stable master", func(t *testing.T) {
		stubMasterAgentTag(t, "v2.0.3", true)
		tag, ok := agentAutoUpgradeTarget("2.0.2")
		if !ok || tag != "v2.0.3" {
			t.Fatalf("got %q, %v; want v2.0.3, true", tag, ok)
		}
	})
	t.Run("newer agent is never downgraded", func(t *testing.T) {
		stubMasterAgentTag(t, "v2.0.3", true)
		if tag, ok := agentAutoUpgradeTarget("2.1.0"); ok {
			t.Fatalf("expected no upgrade, got %q", tag)
		}
	})
	t.Run("dev master skips auto upgrade", func(t *testing.T) {
		stubMasterAgentTag(t, "", false)
		if tag, ok := agentAutoUpgradeTarget("2.0.2"); ok {
			t.Fatalf("expected no upgrade on dev master, got %q", tag)
		}
	})
}

func TestReconcileAgentUpgradeOnHello(t *testing.T) {
	resetAgentUpgradeTestEnv(t)
	stubMasterAgentTag(t, "v2.0.3", true)
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	nodeSvc := &NodeService{}
	prov, err := nodeSvc.CreateAgentNode(NodeFormInput{Name: "up-1", Address: "up1.example.com"}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode: %v", err)
	}
	id := prov.Node.Id

	cases := []struct {
		name       string
		startState string
		hello      agentproto.HelloPayload
		wantState  string
		wantError  string
	}{
		{"new version confirms upgrade", AgentUpgradeStateRestarting, agentproto.HelloPayload{AgentVersion: "2.0.3"}, "", ""},
		{"rollback reason is surfaced", AgentUpgradeStateRestarting, agentproto.HelloPayload{AgentVersion: "2.0.2", UpgradeError: "已自动回滚"}, AgentUpgradeStateFailed, "已自动回滚"},
		{"old version after restart fails", AgentUpgradeStateRestarting, agentproto.HelloPayload{AgentVersion: "2.0.2"}, AgentUpgradeStateFailed, "Agent 重启后仍为 2.0.2，升级未生效"},
		{"unsupported agent stays unsupported", AgentUpgradeStateUnsupported, agentproto.HelloPayload{AgentVersion: "2.0.2"}, AgentUpgradeStateUnsupported, agentUpgradeUnsupportedMsg},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			startErr := ""
			if tc.startState == AgentUpgradeStateUnsupported {
				startErr = agentUpgradeUnsupportedMsg
			}
			nodeSvc.setAgentUpgradeState(id, tc.startState, "2.0.3", startErr)
			nodeSvc.HandleAgentHello(context.Background(), id, "203.0.113.9", 5, tc.hello)
			got, err := nodeSvc.GetById(id)
			if err != nil {
				t.Fatalf("GetById: %v", err)
			}
			if got.AgentUpgradeState != tc.wantState || got.AgentUpgradeError != tc.wantError {
				t.Fatalf("state/error = %q / %q; want %q / %q", got.AgentUpgradeState, got.AgentUpgradeError, tc.wantState, tc.wantError)
			}
		})
	}
}

func TestAgentUpgradeSharedConcurrencyHoldsSlotUntilStableOrRollback(t *testing.T) {
	resetAgentUpgradeTestEnv(t)
	stubMasterAgentTag(t, "v2.1.0", true)
	agentUpgradeStableWindow = 80 * time.Millisecond
	agentUpgradeConfirmTimeout = 3 * time.Second
	agentUpgradeAutoEnabledFunc = func() bool { return false }

	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	svc := &NodeService{}
	ids := make([]int, 5)
	for i := range 5 {
		ids[i] = createTestAgentNode(t, svc, fmt.Sprintf("edge-%d", i+1), "2.0.10", true)
	}

	var onlineMu sync.Mutex
	onlineMap := make(map[int]bool, 5)
	for _, id := range ids {
		onlineMap[id] = true
	}
	agentUpgradeOnlineFunc = func(nodeID int) bool {
		onlineMu.Lock()
		defer onlineMu.Unlock()
		return onlineMap[nodeID]
	}

	var calledMu sync.Mutex
	calledNodes := make([]int, 0)
	var maxInflight atomic.Int32
	agentUpgradeCallFunc = func(_ context.Context, nodeID int, req agentproto.UpgradeAgentRequest, res *agentproto.UpgradeAgentResult) error {
		calledMu.Lock()
		calledNodes = append(calledNodes, nodeID)
		calledMu.Unlock()
		sharedAgentUpgradeCoord.mu.Lock()
		cur := int32(len(sharedAgentUpgradeCoord.active))
		sharedAgentUpgradeCoord.mu.Unlock()
		for {
			prev := maxInflight.Load()
			if cur <= prev || maxInflight.CompareAndSwap(prev, cur) {
				break
			}
		}
		res.FromVersion = "2.0.10"
		res.ToVersion = "2.1.0"
		res.Restarting = true
		return nil
	}

	batch, err := svc.StartAgentUpgradeBatch(AgentUpgradeBatchRequest{NodeIDs: ids})
	if err != nil {
		t.Fatalf("StartAgentUpgradeBatch: %v", err)
	}
	if batch.ConcurrencyLimit != defaultAgentUpgradeConcurrency {
		t.Fatalf("ConcurrencyLimit = %d, want %d", batch.ConcurrencyLimit, defaultAgentUpgradeConcurrency)
	}

	waitForCondition(t, 2*time.Second, func() bool {
		st, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && st.Restarting == 3 && st.Queued == 2
	}, "first 3 nodes reach restarting while 2 remain queued")

	time.Sleep(60 * time.Millisecond)
	st, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
	if err != nil {
		t.Fatalf("GetAgentUpgradeBatchStatus: %v", err)
	}
	if st.ActiveSlots != 3 || st.Queued != 2 || st.Succeeded != 0 {
		t.Fatalf("slots must stay held while restarting, got %+v", st)
	}
	if maxInflight.Load() > 3 {
		t.Fatalf("concurrency exceeded 3: max=%d", maxInflight.Load())
	}

	if _, dupErr := svc.UpgradeAgent(context.Background(), ids[0]); dupErr == nil {
		t.Fatal("duplicate manual upgrade for active node should fail")
	}
	if _, dupErr := svc.UpgradeAgent(context.Background(), ids[3]); dupErr == nil {
		t.Fatal("duplicate manual upgrade for queued node should fail")
	}

	svc.HandleAgentHello(context.Background(), ids[0], "198.51.100.1", 10, agentproto.HelloPayload{AgentVersion: "2.1.0"})
	waitForCondition(t, time.Second, func() bool {
		cur, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && cur.Verifying == 1
	}, "node 1 enters verifying")

	svc.HandleAgentOffline(ids[0], "transient disconnect")
	waitForCondition(t, time.Second, func() bool {
		cur, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && cur.Verifying == 0 && cur.Restarting == 3 && cur.Succeeded == 0
	}, "disconnect during 20s window cancels verifying and keeps slot held")

	svc.HandleAgentHello(context.Background(), ids[0], "198.51.100.1", 10, agentproto.HelloPayload{AgentVersion: "2.1.0"})
	waitForCondition(t, 2*time.Second, func() bool {
		cur, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && cur.Succeeded == 1 && cur.Queued == 1
	}, "node 1 stabilizes and dispatches node 4")

	svc.HandleAgentHello(context.Background(), ids[1], "198.51.100.2", 10, agentproto.HelloPayload{
		AgentVersion: "2.0.10",
		UpgradeError: "新版本 2.1.0 未能连回主控，已自动回滚到 2.0.10",
	})
	waitForCondition(t, 2*time.Second, func() bool {
		cur, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && cur.Failed == 1 && cur.Queued == 0
	}, "node 2 rollback releases slot and dispatches node 5")

	for _, id := range []int{ids[2], ids[3], ids[4]} {
		svc.HandleAgentHello(context.Background(), id, "198.51.100.9", 10, agentproto.HelloPayload{AgentVersion: "2.1.0"})
	}
	waitForCondition(t, 2*time.Second, func() bool {
		cur, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && cur.State == AgentUpgradeBatchStateCompleted
	}, "batch completes")

	finalSt, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
	if err != nil {
		t.Fatalf("final GetAgentUpgradeBatchStatus: %v", err)
	}
	if finalSt.Succeeded != 4 || finalSt.Failed != 1 || finalSt.ActiveSlots != 0 {
		t.Fatalf("unexpected final status: %+v", finalSt)
	}
	foundRollback := false
	for _, item := range finalSt.Items {
		if item.NodeID == ids[1] {
			if !item.RolledBack || item.Status != AgentUpgradeItemFailed || item.Reason == "" {
				t.Fatalf("expected rollback metadata on node 2, got %+v", item)
			}
			foundRollback = true
		}
	}
	if !foundRollback {
		t.Fatal("missing node 2 item in final batch status")
	}
}

func TestAgentUpgradeBatchSkipsAutoToggleAndRetryFailed(t *testing.T) {
	resetAgentUpgradeTestEnv(t)
	stubMasterAgentTag(t, "v2.1.0", true)
	agentUpgradeStableWindow = 20 * time.Millisecond
	agentUpgradeConfirmTimeout = 2 * time.Second

	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	svc := &NodeService{}
	offlineID := createTestAgentNode(t, svc, "offline-node", "2.0.10", true)
	disabledID := createTestAgentNode(t, svc, "disabled-node", "2.0.10", false)
	latestID := createTestAgentNode(t, svc, "latest-node", "2.1.0", true)
	unsupportedID := createTestAgentNode(t, svc, "old-node", "2.0.2", true)
	svc.setAgentUpgradeState(unsupportedID, AgentUpgradeStateUnsupported, "2.1.0", agentUpgradeUnsupportedMsg)
	failThenOkID := createTestAgentNode(t, svc, "flaky-node", "2.0.10", true)

	onlineSet := map[int]bool{
		offlineID:     false,
		disabledID:    true,
		latestID:      true,
		unsupportedID: true,
		failThenOkID:  true,
	}
	agentUpgradeOnlineFunc = func(nodeID int) bool { return onlineSet[nodeID] }
	agentUpgradeAutoEnabledFunc = func() bool { return false }

	var callCount atomic.Int32
	agentUpgradeCallFunc = func(_ context.Context, nodeID int, _ agentproto.UpgradeAgentRequest, res *agentproto.UpgradeAgentResult) error {
		n := callCount.Add(1)
		if n == 1 {
			return errors.New("temporary download timeout")
		}
		res.FromVersion = "2.0.10"
		res.ToVersion = "2.1.0"
		res.Restarting = false
		return nil
	}

	svc.HandleAgentHello(context.Background(), failThenOkID, "198.51.100.5", 10, agentproto.HelloPayload{AgentVersion: "2.0.10"})
	time.Sleep(40 * time.Millisecond)
	if callCount.Load() != 0 {
		t.Fatalf("auto upgrade ran even when agentAutoUpgrade=false: calls=%d", callCount.Load())
	}

	batch, err := svc.StartAgentUpgradeBatch(AgentUpgradeBatchRequest{
		NodeIDs: []int{offlineID, disabledID, latestID, unsupportedID, failThenOkID},
	})
	if err != nil {
		t.Fatalf("manual batch must succeed when auto-upgrade is disabled: %v", err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		cur, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && cur.State == AgentUpgradeBatchStateCompleted
	}, "initial batch completes")

	cur, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
	if err != nil {
		t.Fatalf("GetAgentUpgradeBatchStatus: %v", err)
	}
	if cur.Skipped != 3 || cur.Unsupported != 1 || cur.Failed != 1 || cur.Succeeded != 0 {
		t.Fatalf("unexpected skip/fail counts: %+v", cur)
	}

	retryBatch, err := svc.RetryAgentUpgradeBatch(AgentUpgradeBatchRetryRequest{BatchID: batch.BatchID})
	if err != nil {
		t.Fatalf("RetryAgentUpgradeBatch: %v", err)
	}
	if retryBatch.Total != 1 || retryBatch.Items[0].NodeID != failThenOkID {
		t.Fatalf("retry batch should only contain failed node %d, got %+v", failThenOkID, retryBatch)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		next, err := svc.GetAgentUpgradeBatchStatus(retryBatch.BatchID)
		return err == nil && next.State == AgentUpgradeBatchStateCompleted && next.Succeeded == 1
	}, "retry batch succeeds")
}

func TestAgentUpgradeReconcileMasterRestartAndBoundedHistory(t *testing.T) {
	resetAgentUpgradeTestEnv(t)
	stubMasterAgentTag(t, "v2.1.0", true)
	agentUpgradeStaleAfter = 5 * time.Minute

	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	svc := &NodeService{}
	staleID := createTestAgentNode(t, svc, "stale-node", "2.0.10", true)
	recentID := createTestAgentNode(t, svc, "recent-node", "2.0.10", true)

	staleTime := time.Now().Add(-15 * time.Minute).Unix()
	if err := database.GetDB().Model(model.Node{}).Where("id = ?", staleID).Updates(map[string]any{
		"agent_upgrade_state":  AgentUpgradeStateVerifying,
		"agent_upgrade_target": "2.1.0",
		"agent_upgrade_at":     staleTime,
	}).Error; err != nil {
		t.Fatal(err)
	}
	svc.setAgentUpgradeState(recentID, AgentUpgradeStateRestarting, "2.1.0", "")

	svc.ReconcileStaleAgentUpgrades()

	staleNode, err := svc.GetById(staleID)
	if err != nil {
		t.Fatal(err)
	}
	if staleNode.AgentUpgradeState != AgentUpgradeStateFailed || staleNode.AgentUpgradeError == "" {
		t.Fatalf("stale node after master restart should be marked failed, got %q / %q", staleNode.AgentUpgradeState, staleNode.AgentUpgradeError)
	}
	recentNode, err := svc.GetById(recentID)
	if err != nil {
		t.Fatal(err)
	}
	if recentNode.AgentUpgradeState != AgentUpgradeStateRestarting {
		t.Fatalf("recent restarting node should remain restarting until hello, got %q", recentNode.AgentUpgradeState)
	}

	agentUpgradeOnlineFunc = func(int) bool { return false }
	for range maxStoredUpgradeBatches + 6 {
		if _, err := svc.StartAgentUpgradeBatch(AgentUpgradeBatchRequest{NodeIDs: []int{staleID}}); err != nil {
			t.Fatalf("StartAgentUpgradeBatch: %v", err)
		}
	}
	sharedAgentUpgradeCoord.mu.Lock()
	stored := len(sharedAgentUpgradeCoord.batches)
	sharedAgentUpgradeCoord.mu.Unlock()
	if stored > maxStoredUpgradeBatches {
		t.Fatalf("stored batch count = %d, exceeds bound %d", stored, maxStoredUpgradeBatches)
	}
}

func TestManualSingleUpgradeDetachedFromHTTPContext(t *testing.T) {
	resetAgentUpgradeTestEnv(t)
	stubMasterAgentTag(t, "v2.1.0", true)
	agentUpgradeStableWindow = 40 * time.Millisecond
	agentUpgradeConfirmTimeout = 2 * time.Second
	agentUpgradeAutoEnabledFunc = func() bool { return false }

	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	svc := &NodeService{}
	nodeID := createTestAgentNode(t, svc, "manual-detached", "2.0.10", true)
	agentUpgradeOnlineFunc = func(id int) bool { return id == nodeID }

	rpcStarted := make(chan struct{})
	releaseRPC := make(chan struct{})
	rpcCtxWasCanceled := atomic.Bool{}
	agentUpgradeCallFunc = func(rpcCtx context.Context, _ int, _ agentproto.UpgradeAgentRequest, res *agentproto.UpgradeAgentResult) error {
		close(rpcStarted)
		<-releaseRPC
		if rpcCtx.Err() != nil {
			rpcCtxWasCanceled.Store(true)
			return rpcCtx.Err()
		}
		res.FromVersion = "2.0.10"
		res.ToVersion = "2.1.0"
		res.Restarting = true
		return nil
	}

	httpCtx, cancelHTTP := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := svc.UpgradeAgent(httpCtx, nodeID)
		errCh <- err
	}()

	<-rpcStarted
	cancelHTTP()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("HTTP caller error = %v, want context.Canceled", err)
	}

	sharedAgentUpgradeCoord.mu.Lock()
	activeBefore := len(sharedAgentUpgradeCoord.active)
	sharedAgentUpgradeCoord.mu.Unlock()
	if activeBefore != 1 {
		t.Fatalf("slot released prematurely on HTTP cancel: active=%d, want 1", activeBefore)
	}
	if _, dupErr := svc.UpgradeAgent(context.Background(), nodeID); dupErr == nil {
		t.Fatal("duplicate manual upgrade must still be blocked while detached RPC is in flight")
	}

	close(releaseRPC)
	waitForCondition(t, time.Second, func() bool {
		n, err := svc.GetById(nodeID)
		return err == nil && n.AgentUpgradeState == AgentUpgradeStateRestarting
	}, "detached RPC transitions node to restarting")
	if rpcCtxWasCanceled.Load() {
		t.Fatal("detached RPC context was cancelled when HTTP request context cancelled")
	}

	sharedAgentUpgradeCoord.mu.Lock()
	activeRestarting := len(sharedAgentUpgradeCoord.active)
	sharedAgentUpgradeCoord.mu.Unlock()
	if activeRestarting != 1 {
		t.Fatalf("slot must remain held while restarting, got active=%d", activeRestarting)
	}

	svc.HandleAgentHello(context.Background(), nodeID, "198.51.100.40", 10, agentproto.HelloPayload{AgentVersion: "2.1.0"})
	waitForCondition(t, 2*time.Second, func() bool {
		sharedAgentUpgradeCoord.mu.Lock()
		defer sharedAgentUpgradeCoord.mu.Unlock()
		return len(sharedAgentUpgradeCoord.active) == 0
	}, "slot releases after target version stabilizes")
}

func TestQueuedNodeUpgradedToHigherVersionSkipsDowngradeOnDequeue(t *testing.T) {
	resetAgentUpgradeTestEnv(t)
	stubMasterAgentTag(t, "v2.1.0", true)
	agentUpgradeStableWindow = 30 * time.Millisecond
	agentUpgradeConfirmTimeout = 2 * time.Second
	agentUpgradeAutoEnabledFunc = func() bool { return false }

	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	svc := &NodeService{}
	ids := make([]int, 5)
	for i := range 5 {
		ids[i] = createTestAgentNode(t, svc, fmt.Sprintf("dq-%d", i+1), "2.0.10", true)
	}
	agentUpgradeOnlineFunc = func(int) bool { return true }

	var mu sync.Mutex
	rpcCalled := make(map[int]int)
	agentUpgradeCallFunc = func(_ context.Context, nodeID int, _ agentproto.UpgradeAgentRequest, res *agentproto.UpgradeAgentResult) error {
		mu.Lock()
		rpcCalled[nodeID]++
		mu.Unlock()
		res.FromVersion = "2.0.10"
		res.ToVersion = "2.1.0"
		res.Restarting = true
		return nil
	}

	batch, err := svc.StartAgentUpgradeBatch(AgentUpgradeBatchRequest{NodeIDs: ids})
	if err != nil {
		t.Fatalf("StartAgentUpgradeBatch: %v", err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		st, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && st.Restarting == 3 && st.Queued == 2
	}, "first 3 active and last 2 queued")

	if err := database.GetDB().Model(model.Node{}).Where("id = ?", ids[3]).Update("agent_version", "2.2.0").Error; err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Model(model.Node{}).Where("id = ?", ids[4]).Update("agent_version", "2.1.0").Error; err != nil {
		t.Fatal(err)
	}

	for _, id := range ids[:3] {
		svc.HandleAgentHello(context.Background(), id, "198.51.100.50", 10, agentproto.HelloPayload{AgentVersion: "2.1.0"})
	}

	waitForCondition(t, 2*time.Second, func() bool {
		st, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && st.State == AgentUpgradeBatchStateCompleted
	}, "batch completes skipping higher and equal queued nodes")

	mu.Lock()
	calledHigher := rpcCalled[ids[3]]
	calledSame := rpcCalled[ids[4]]
	mu.Unlock()
	if calledHigher != 0 || calledSame != 0 {
		t.Fatalf("queued higher/same version nodes must not receive upgrade RPC: higher=%d same=%d", calledHigher, calledSame)
	}

	finalSt, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	if finalSt.Succeeded != 3 || finalSt.Skipped != 2 {
		t.Fatalf("expected 3 succeeded and 2 skipped, got %+v", finalSt)
	}
}

func TestAutoManualBatchShareConcurrencyThreeAndStrictRetryValidation(t *testing.T) {
	resetAgentUpgradeTestEnv(t)
	stubMasterAgentTag(t, "v2.1.0", true)
	agentUpgradeStableWindow = 30 * time.Millisecond
	agentUpgradeConfirmTimeout = 2 * time.Second
	agentUpgradeAutoEnabledFunc = func() bool { return true }

	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	svc := &NodeService{}
	autoID := createTestAgentNode(t, svc, "mix-auto", "2.0.10", true)
	manualID := createTestAgentNode(t, svc, "mix-manual", "2.0.10", true)
	batchA := createTestAgentNode(t, svc, "mix-batch-a", "2.0.10", true)
	batchB := createTestAgentNode(t, svc, "mix-batch-b", "2.0.10", true)
	agentUpgradeOnlineFunc = func(int) bool { return true }

	var maxActive atomic.Int32
	agentUpgradeCallFunc = func(_ context.Context, nodeID int, _ agentproto.UpgradeAgentRequest, res *agentproto.UpgradeAgentResult) error {
		sharedAgentUpgradeCoord.mu.Lock()
		cur := int32(len(sharedAgentUpgradeCoord.active))
		sharedAgentUpgradeCoord.mu.Unlock()
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		if nodeID == batchB {
			return errors.New("rpc fail for retry test")
		}
		res.FromVersion = "2.0.10"
		res.ToVersion = "2.1.0"
		res.Restarting = true
		return nil
	}

	svc.HandleAgentHello(context.Background(), autoID, "198.51.100.1", 10, agentproto.HelloPayload{AgentVersion: "2.0.10"})
	waitForCondition(t, time.Second, func() bool {
		n, err := svc.GetById(autoID)
		return err == nil && n.AgentUpgradeState == AgentUpgradeStateRestarting
	}, "auto node reaches restarting")

	if _, err := svc.UpgradeAgent(context.Background(), manualID); err != nil {
		t.Fatalf("manual UpgradeAgent: %v", err)
	}

	batch, err := svc.StartAgentUpgradeBatch(AgentUpgradeBatchRequest{NodeIDs: []int{autoID, manualID, batchA, batchB}})
	if err != nil {
		t.Fatalf("StartAgentUpgradeBatch: %v", err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		st, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && st.Skipped == 2 && st.Restarting == 1 && st.Queued == 1 && st.ActiveSlots == 3
	}, "auto+manual+batch share 3 slots and dedup active nodes")

	if maxActive.Load() > 3 {
		t.Fatalf("shared concurrency exceeded 3: maxActive=%d", maxActive.Load())
	}

	svc.HandleAgentHello(context.Background(), autoID, "198.51.100.1", 10, agentproto.HelloPayload{AgentVersion: "2.1.0"})
	svc.HandleAgentHello(context.Background(), manualID, "198.51.100.2", 10, agentproto.HelloPayload{AgentVersion: "2.1.0"})
	svc.HandleAgentHello(context.Background(), batchA, "198.51.100.3", 10, agentproto.HelloPayload{AgentVersion: "2.1.0"})

	waitForCondition(t, 2*time.Second, func() bool {
		st, err := svc.GetAgentUpgradeBatchStatus(batch.BatchID)
		return err == nil && st.State == AgentUpgradeBatchStateCompleted && st.Failed == 1 && st.Succeeded == 1
	}, "batch finishes with 1 succeeded and 1 failed")

	if _, err := svc.StartAgentUpgradeBatch(AgentUpgradeBatchRequest{}); err == nil {
		t.Fatal("empty StartAgentUpgradeBatch must be rejected")
	}
	if _, err := svc.RetryAgentUpgradeBatch(AgentUpgradeBatchRetryRequest{}); err == nil {
		t.Fatal("retry without batchId must be rejected")
	}
	if _, err := svc.RetryAgentUpgradeBatch(AgentUpgradeBatchRetryRequest{BatchID: batch.BatchID, NodeIDs: []int{batchA}}); err == nil {
		t.Fatal("retry targeting non-failed node from batch must be rejected")
	}
}
