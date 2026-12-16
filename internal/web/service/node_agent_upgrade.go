package service

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
)

const (
	AgentUpgradeStateUpgrading   = "upgrading"
	AgentUpgradeStateRestarting  = "restarting"
	AgentUpgradeStateVerifying   = "verifying"
	AgentUpgradeStateFailed      = "failed"
	AgentUpgradeStateUnsupported = "unsupported"

	AgentUpgradeBatchStateRunning   = "running"
	AgentUpgradeBatchStateCompleted = "completed"

	AgentUpgradeItemQueued      = "queued"
	AgentUpgradeItemUpgrading   = "upgrading"
	AgentUpgradeItemRestarting  = "restarting"
	AgentUpgradeItemVerifying   = "verifying"
	AgentUpgradeItemSucceeded   = "succeeded"
	AgentUpgradeItemFailed      = "failed"
	AgentUpgradeItemSkipped     = "skipped"
	AgentUpgradeItemUnsupported = "unsupported"

	defaultAgentUpgradeConcurrency = 3
	maxAgentUpgradeConcurrency     = 20
	maxStoredUpgradeBatches        = 20
	maxAgentUpgradeQueue           = 1024
	upgradeBatchRetention          = 2 * time.Hour

	agentUpgradeRPCTimeout     = 6 * time.Minute
	agentUpgradeUnsupportedMsg = "该 Agent 版本过旧，不支持远程升级，请在被控 VPS 上重跑一次安装命令"
)

var (
	agentSemverRegex            = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
	masterAgentTagFunc          = defaultMasterAgentReleaseTag
	agentUpgradeStableWindow    = 20 * time.Second
	agentUpgradeConfirmTimeout  = 4 * time.Minute
	agentUpgradeStaleAfter      = 10 * time.Minute
	agentUpgradeCallFunc        = defaultAgentUpgradeCall
	agentUpgradeOnlineFunc      = defaultAgentUpgradeOnline
	agentUpgradeAutoEnabledFunc = defaultAgentUpgradeAutoEnabled
	agentUpgradeSeq             atomic.Uint64
	sharedAgentUpgradeCoord     = newAgentUpgradeCoordinator()
)

type AgentUpgradeBatchRequest struct {
	NodeIDs     []int `json:"nodeIds"`
	Concurrency int   `json:"concurrency,omitempty"`
}

type AgentUpgradeBatchRetryRequest struct {
	BatchID string `json:"batchId"`
	NodeIDs []int  `json:"nodeIds,omitempty"`
}

type AgentUpgradeBatchItem struct {
	NodeID        int    `json:"nodeId"`
	NodeName      string `json:"nodeName"`
	FromVersion   string `json:"fromVersion,omitempty"`
	TargetVersion string `json:"targetVersion,omitempty"`
	Status        string `json:"status"`
	Reason        string `json:"reason,omitempty"`
	RolledBack    bool   `json:"rolledBack,omitempty"`
	UpdatedAt     int64  `json:"updatedAt,omitempty"`
}

type AgentUpgradeBatchStatus struct {
	BatchID          string                  `json:"batchId"`
	TargetVersion    string                  `json:"targetVersion"`
	State            string                  `json:"state"`
	ConcurrencyLimit int                     `json:"concurrencyLimit"`
	ActiveSlots      int                     `json:"activeSlots"`
	QueuedSlots      int                     `json:"queuedSlots"`
	Total            int                     `json:"total"`
	Queued           int                     `json:"queued"`
	Upgrading        int                     `json:"upgrading"`
	Restarting       int                     `json:"restarting"`
	Verifying        int                     `json:"verifying"`
	Succeeded        int                     `json:"succeeded"`
	Failed           int                     `json:"failed"`
	Skipped          int                     `json:"skipped"`
	Unsupported      int                     `json:"unsupported"`
	StartedAt        int64                   `json:"startedAt"`
	FinishedAt       int64                   `json:"finishedAt,omitempty"`
	Items            []AgentUpgradeBatchItem `json:"items"`
}

type agentUpgradeTrack struct {
	nodeID       int
	runSeq       uint64
	source       string
	batchID      string
	targetTag    string
	target       string
	phase        string
	verifyGen    uint64
	pendingHello *agentproto.HelloPayload
	confirmTimer *time.Timer
	stableTimer  *time.Timer
}

type agentUpgradeQueueEntry struct {
	nodeID    int
	source    string
	batchID   string
	targetTag string
	target    string
	readyCh   chan *agentUpgradeTrack
}

type agentUpgradeBatchRecord struct {
	batchID     string
	target      string
	concurrency int
	startedAt   int64
	finishedAt  int64
	items       []AgentUpgradeBatchItem
	itemIndex   map[int]int
}

type agentUpgradeCoordinator struct {
	mu           sync.Mutex
	limit        int
	active       map[int]*agentUpgradeTrack
	queue        []*agentUpgradeQueueEntry
	queuedByNode map[int]*agentUpgradeQueueEntry
	batches      map[string]*agentUpgradeBatchRecord
	batchOrder   []string
}

func newAgentUpgradeCoordinator() *agentUpgradeCoordinator {
	return &agentUpgradeCoordinator{
		limit:        resolveDefaultAgentUpgradeConcurrency(),
		active:       make(map[int]*agentUpgradeTrack),
		queue:        make([]*agentUpgradeQueueEntry, 0),
		queuedByNode: make(map[int]*agentUpgradeQueueEntry),
		batches:      make(map[string]*agentUpgradeBatchRecord),
		batchOrder:   make([]string, 0),
	}
}

func resolveDefaultAgentUpgradeConcurrency() int {
	limit := config.GetPositiveIntEnv("AGENT_UPGRADE_CONCURRENCY", defaultAgentUpgradeConcurrency)
	if limit < 1 {
		return defaultAgentUpgradeConcurrency
	}
	if limit > maxAgentUpgradeConcurrency {
		return maxAgentUpgradeConcurrency
	}
	return limit
}

func defaultAgentUpgradeCall(ctx context.Context, nodeID int, req agentproto.UpgradeAgentRequest, res *agentproto.UpgradeAgentResult) error {
	hub := agenthub.GetGlobal()
	if hub == nil {
		return common.NewError("node agent is offline")
	}
	return hub.Call(ctx, nodeID, agentproto.MethodUpgradeAgent, req, res)
}

func defaultAgentUpgradeOnline(nodeID int) bool {
	hub := agenthub.GetGlobal()
	return hub != nil && hub.IsOnline(nodeID)
}

func defaultAgentUpgradeAutoEnabled() bool {
	enabled, err := (&SettingService{}).GetAgentAutoUpgrade()
	return err == nil && enabled
}

func defaultMasterAgentReleaseTag() (string, bool) {
	if config.IsDevBuild() {
		return "", false
	}
	v := strings.TrimSpace(config.GetBaseVersion())
	if !agentSemverRegex.MatchString(v) {
		return "", false
	}
	return "v" + strings.TrimPrefix(v, "v"), true
}

func MasterAgentReleaseTag() (string, bool) {
	return masterAgentTagFunc()
}

func parseAgentSemver(v string) ([3]int, bool) {
	var out [3]int
	m := agentSemverRegex.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return out, false
	}
	for i := range 3 {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func compareAgentSemver(a, b string) (int, bool) {
	pa, okA := parseAgentSemver(a)
	pb, okB := parseAgentSemver(b)
	if !okA || !okB {
		return 0, false
	}
	for i := range 3 {
		if pa[i] < pb[i] {
			return -1, true
		}
		if pa[i] > pb[i] {
			return 1, true
		}
	}
	return 0, true
}

func agentAutoUpgradeTarget(agentVersion string) (string, bool) {
	tag, ok := MasterAgentReleaseTag()
	if !ok {
		return "", false
	}
	cmp, ok := compareAgentSemver(agentVersion, tag)
	if !ok || cmp >= 0 {
		return "", false
	}
	return tag, true
}

func agentVersionMatchesTag(agentVersion, tag string) bool {
	return tag != "" && strings.TrimPrefix(strings.TrimSpace(agentVersion), "v") == strings.TrimPrefix(tag, "v")
}

func agentVersionAtOrAboveTag(agentVersion, tag string) (atOrAbove bool, isHigher bool) {
	if agentVersionMatchesTag(agentVersion, tag) {
		return true, false
	}
	cmp, ok := compareAgentSemver(agentVersion, tag)
	if !ok {
		return false, false
	}
	if cmp > 0 {
		return true, true
	}
	return cmp == 0, false
}

func (s *NodeService) setAgentUpgradeState(nodeID int, state, target, errMsg string) {
	updates := map[string]any{
		"agent_upgrade_state":  state,
		"agent_upgrade_target": target,
		"agent_upgrade_error":  errMsg,
		"agent_upgrade_at":     time.Now().Unix(),
	}
	if err := database.GetDB().Model(model.Node{}).Where("id = ?", nodeID).Updates(updates).Error; err != nil {
		logger.Warningf("agent upgrade: failed to persist state for node %d: %v", nodeID, err)
	}
}

func buildUpgradeAgentRequest(tag string) agentproto.UpgradeAgentRequest {
	req := agentproto.UpgradeAgentRequest{Version: tag}
	if customRepo, ok := config.GetCustomRepository(); ok {
		req.Repo = customRepo
	}
	return req
}

func (c *agentUpgradeCoordinator) reset() {
	c.mu.Lock()
	for _, tr := range c.active {
		if tr.confirmTimer != nil {
			tr.confirmTimer.Stop()
		}
		if tr.stableTimer != nil {
			tr.stableTimer.Stop()
		}
	}
	for _, entry := range c.queue {
		if entry.readyCh != nil {
			close(entry.readyCh)
		}
	}
	c.limit = resolveDefaultAgentUpgradeConcurrency()
	c.active = make(map[int]*agentUpgradeTrack)
	c.queue = make([]*agentUpgradeQueueEntry, 0)
	c.queuedByNode = make(map[int]*agentUpgradeQueueEntry)
	c.batches = make(map[string]*agentUpgradeBatchRecord)
	c.batchOrder = make([]string, 0)
	c.mu.Unlock()
}

func (c *agentUpgradeCoordinator) isNodeTrackedLocked(nodeID int) bool {
	if _, ok := c.active[nodeID]; ok {
		return true
	}
	_, ok := c.queuedByNode[nodeID]
	return ok
}

func (c *agentUpgradeCoordinator) activeCountForBatchLocked(batchID string) int {
	if batchID == "" {
		return 0
	}
	count := 0
	for _, tr := range c.active {
		if tr.batchID == batchID {
			count++
		}
	}
	return count
}

func (c *agentUpgradeCoordinator) updateBatchItemLocked(batchID string, nodeID int, status, reason string, rolledBack bool) {
	if batchID == "" {
		return
	}
	rec, ok := c.batches[batchID]
	if !ok {
		return
	}
	idx, ok := rec.itemIndex[nodeID]
	if !ok || idx < 0 || idx >= len(rec.items) {
		return
	}
	now := time.Now().Unix()
	rec.items[idx].Status = status
	rec.items[idx].Reason = reason
	rec.items[idx].RolledBack = rolledBack
	rec.items[idx].UpdatedAt = now
	if c.batchFinishedLocked(rec) {
		if rec.finishedAt == 0 {
			rec.finishedAt = now
		}
	} else {
		rec.finishedAt = 0
	}
}

func (c *agentUpgradeCoordinator) batchFinishedLocked(rec *agentUpgradeBatchRecord) bool {
	for _, item := range rec.items {
		switch item.Status {
		case AgentUpgradeItemQueued, AgentUpgradeItemUpgrading, AgentUpgradeItemRestarting, AgentUpgradeItemVerifying:
			return false
		}
	}
	return true
}

func (c *agentUpgradeCoordinator) snapshotBatchLocked(rec *agentUpgradeBatchRecord) *AgentUpgradeBatchStatus {
	out := &AgentUpgradeBatchStatus{
		ConcurrencyLimit: c.limit,
		ActiveSlots:      len(c.active),
		QueuedSlots:      len(c.queue),
		Items:            make([]AgentUpgradeBatchItem, 0),
	}
	if rec == nil {
		out.State = AgentUpgradeBatchStateCompleted
		return out
	}
	out.BatchID = rec.batchID
	out.TargetVersion = rec.target
	out.StartedAt = rec.startedAt
	out.FinishedAt = rec.finishedAt
	out.Total = len(rec.items)
	out.Items = make([]AgentUpgradeBatchItem, len(rec.items))
	copy(out.Items, rec.items)
	running := false
	for _, item := range rec.items {
		switch item.Status {
		case AgentUpgradeItemQueued:
			out.Queued++
			running = true
		case AgentUpgradeItemUpgrading:
			out.Upgrading++
			running = true
		case AgentUpgradeItemRestarting:
			out.Restarting++
			running = true
		case AgentUpgradeItemVerifying:
			out.Verifying++
			running = true
		case AgentUpgradeItemSucceeded:
			out.Succeeded++
		case AgentUpgradeItemFailed:
			out.Failed++
		case AgentUpgradeItemSkipped:
			out.Skipped++
		case AgentUpgradeItemUnsupported:
			out.Unsupported++
		}
	}
	if running {
		out.State = AgentUpgradeBatchStateRunning
		out.FinishedAt = 0
	} else {
		out.State = AgentUpgradeBatchStateCompleted
		if out.FinishedAt == 0 {
			out.FinishedAt = time.Now().Unix()
		}
	}
	return out
}

func (c *agentUpgradeCoordinator) pruneBatchesLocked() {
	now := time.Now().Unix()
	cutoff := now - int64(upgradeBatchRetention.Seconds())
	kept := make([]string, 0, len(c.batchOrder))
	for _, id := range c.batchOrder {
		rec := c.batches[id]
		if rec == nil {
			continue
		}
		if c.batchFinishedLocked(rec) && rec.finishedAt > 0 && rec.finishedAt < cutoff {
			delete(c.batches, id)
			continue
		}
		kept = append(kept, id)
	}
	for len(kept) > maxStoredUpgradeBatches {
		evicted := false
		for i, id := range kept {
			rec := c.batches[id]
			if rec != nil && c.batchFinishedLocked(rec) {
				delete(c.batches, id)
				kept = append(kept[:i], kept[i+1:]...)
				evicted = true
				break
			}
		}
		if !evicted {
			break
		}
	}
	c.batchOrder = kept
}

func (c *agentUpgradeCoordinator) dispatchNextLocked(s *NodeService) {
	for len(c.active) < c.limit && len(c.queue) > 0 {
		pickIdx := -1
		for i, entry := range c.queue {
			if entry.batchID != "" {
				if rec := c.batches[entry.batchID]; rec != nil && rec.concurrency > 0 && c.activeCountForBatchLocked(entry.batchID) >= rec.concurrency {
					continue
				}
			}
			pickIdx = i
			break
		}
		if pickIdx < 0 {
			return
		}
		entry := c.queue[pickIdx]
		c.queue = append(c.queue[:pickIdx], c.queue[pickIdx+1:]...)
		delete(c.queuedByNode, entry.nodeID)

		tr := &agentUpgradeTrack{
			nodeID:    entry.nodeID,
			runSeq:    agentUpgradeSeq.Add(1),
			source:    entry.source,
			batchID:   entry.batchID,
			targetTag: entry.targetTag,
			target:    entry.target,
			phase:     AgentUpgradeStateUpgrading,
		}
		c.active[entry.nodeID] = tr
		if entry.readyCh != nil {
			entry.readyCh <- tr
			close(entry.readyCh)
			continue
		}
		go c.runAsyncTrack(s, tr)
	}
}

func (c *agentUpgradeCoordinator) acquireManual(ctx context.Context, nodeID int, targetTag, target string) (*agentUpgradeTrack, error) {
	c.mu.Lock()
	if c.isNodeTrackedLocked(nodeID) {
		c.mu.Unlock()
		return nil, common.NewError("Agent 正在升级或排队中，请稍候")
	}
	if len(c.active) < c.limit {
		tr := &agentUpgradeTrack{
			nodeID:    nodeID,
			runSeq:    agentUpgradeSeq.Add(1),
			source:    "manual",
			targetTag: targetTag,
			target:    target,
			phase:     AgentUpgradeStateUpgrading,
		}
		c.active[nodeID] = tr
		c.mu.Unlock()
		return tr, nil
	}
	if len(c.queue) >= maxAgentUpgradeQueue {
		c.mu.Unlock()
		return nil, common.NewError("Agent 升级队列已满，请稍候重试")
	}
	entry := &agentUpgradeQueueEntry{
		nodeID:    nodeID,
		source:    "manual",
		targetTag: targetTag,
		target:    target,
		readyCh:   make(chan *agentUpgradeTrack, 1),
	}
	c.queue = append(c.queue, entry)
	c.queuedByNode[nodeID] = entry
	c.mu.Unlock()

	select {
	case tr, ok := <-entry.readyCh:
		if !ok || tr == nil {
			return nil, common.NewError("Agent 升级任务已取消")
		}
		return tr, nil
	case <-ctx.Done():
		c.mu.Lock()
		for i, q := range c.queue {
			if q == entry {
				c.queue = append(c.queue[:i], c.queue[i+1:]...)
				delete(c.queuedByNode, nodeID)
				c.mu.Unlock()
				return nil, ctx.Err()
			}
		}
		c.mu.Unlock()
		select {
		case tr, ok := <-entry.readyCh:
			if ok && tr != nil {
				c.finishTrack(&NodeService{}, nodeID, tr.runSeq, AgentUpgradeItemSkipped, "请求已取消", false)
			}
		default:
		}
		return nil, ctx.Err()
	}
}

func (c *agentUpgradeCoordinator) enqueueAuto(s *NodeService, nodeID int, targetTag string) bool {
	target := strings.TrimPrefix(targetTag, "v")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isNodeTrackedLocked(nodeID) || len(c.queue) >= maxAgentUpgradeQueue {
		return false
	}
	entry := &agentUpgradeQueueEntry{
		nodeID:    nodeID,
		source:    "auto",
		targetTag: targetTag,
		target:    target,
	}
	c.queue = append(c.queue, entry)
	c.queuedByNode[nodeID] = entry
	c.dispatchNextLocked(s)
	return true
}

func (c *agentUpgradeCoordinator) applyPendingHelloLocked(s *NodeService, tr *agentUpgradeTrack, pending agentproto.HelloPayload) (string, string, string, bool) {
	nodeID := tr.nodeID
	runSeq := tr.runSeq
	target := tr.target
	if pending.UpgradeError != "" {
		if tr.confirmTimer != nil {
			tr.confirmTimer.Stop()
			tr.confirmTimer = nil
		}
		if tr.stableTimer != nil {
			tr.stableTimer.Stop()
			tr.stableTimer = nil
		}
		batchID := tr.batchID
		delete(c.active, nodeID)
		c.updateBatchItemLocked(batchID, nodeID, AgentUpgradeItemFailed, pending.UpgradeError, true)
		c.pruneBatchesLocked()
		c.dispatchNextLocked(s)
		return AgentUpgradeStateFailed, target, pending.UpgradeError, true
	}
	if agentVersionMatchesTag(pending.AgentVersion, target) {
		tr.phase = AgentUpgradeStateRestarting
		if tr.confirmTimer != nil {
			tr.confirmTimer.Stop()
		}
		timeout := agentUpgradeConfirmTimeout
		tr.confirmTimer = time.AfterFunc(timeout, func() {
			c.onConfirmTimeout(s, nodeID, runSeq)
		})
		if agentUpgradeOnlineFunc(nodeID) {
			if tr.stableTimer != nil {
				tr.stableTimer.Stop()
			}
			tr.phase = AgentUpgradeStateVerifying
			tr.verifyGen++
			gen := tr.verifyGen
			window := agentUpgradeStableWindow
			tr.stableTimer = time.AfterFunc(window, func() {
				c.onStableConfirmed(s, nodeID, runSeq, gen)
			})
			c.updateBatchItemLocked(tr.batchID, nodeID, AgentUpgradeItemVerifying, "", false)
			return AgentUpgradeStateVerifying, target, "", true
		}
		c.updateBatchItemLocked(tr.batchID, nodeID, AgentUpgradeItemRestarting, "", false)
		return AgentUpgradeStateRestarting, target, "", false
	}
	return "", "", "", false
}

func (c *agentUpgradeCoordinator) armRestarting(s *NodeService, nodeID int, runSeq uint64) {
	c.mu.Lock()
	tr, ok := c.active[nodeID]
	if !ok || tr.runSeq != runSeq {
		c.mu.Unlock()
		return
	}
	pending := tr.pendingHello
	tr.pendingHello = nil
	if pending != nil {
		dbState, dbTarget, dbErr, broadcast := c.applyPendingHelloLocked(s, tr, *pending)
		c.mu.Unlock()
		if dbState != "" {
			s.setAgentUpgradeState(nodeID, dbState, dbTarget, dbErr)
		}
		if broadcast {
			s.BroadcastNodesIfConnected()
		}
		return
	}
	tr.phase = AgentUpgradeStateRestarting
	if tr.confirmTimer != nil {
		tr.confirmTimer.Stop()
	}
	timeout := agentUpgradeConfirmTimeout
	tr.confirmTimer = time.AfterFunc(timeout, func() {
		c.onConfirmTimeout(s, nodeID, runSeq)
	})
	c.updateBatchItemLocked(tr.batchID, nodeID, AgentUpgradeItemRestarting, "", false)
	c.mu.Unlock()
}

func (c *agentUpgradeCoordinator) handlePendingHelloOnRPCError(s *NodeService, nodeID int, runSeq uint64) (bool, error) {
	c.mu.Lock()
	tr, ok := c.active[nodeID]
	if !ok || tr.runSeq != runSeq || tr.pendingHello == nil {
		c.mu.Unlock()
		return false, nil
	}
	pending := *tr.pendingHello
	tr.pendingHello = nil
	dbState, dbTarget, dbErr, broadcast := c.applyPendingHelloLocked(s, tr, pending)
	c.mu.Unlock()
	if dbState == "" {
		return false, nil
	}
	s.setAgentUpgradeState(nodeID, dbState, dbTarget, dbErr)
	if broadcast {
		s.BroadcastNodesIfConnected()
	}
	if pending.UpgradeError != "" {
		return true, common.NewError(pending.UpgradeError)
	}
	return true, nil
}

func (c *agentUpgradeCoordinator) finishTrack(s *NodeService, nodeID int, runSeq uint64, itemStatus, reason string, rolledBack bool) bool {
	c.mu.Lock()
	tr, ok := c.active[nodeID]
	if !ok || tr.runSeq != runSeq {
		c.mu.Unlock()
		return false
	}
	if tr.confirmTimer != nil {
		tr.confirmTimer.Stop()
		tr.confirmTimer = nil
	}
	if tr.stableTimer != nil {
		tr.stableTimer.Stop()
		tr.stableTimer = nil
	}
	batchID := tr.batchID
	delete(c.active, nodeID)
	c.updateBatchItemLocked(batchID, nodeID, itemStatus, reason, rolledBack)
	c.pruneBatchesLocked()
	c.dispatchNextLocked(s)
	c.mu.Unlock()
	return true
}

func (c *agentUpgradeCoordinator) onConfirmTimeout(s *NodeService, nodeID int, runSeq uint64) {
	c.mu.Lock()
	tr, ok := c.active[nodeID]
	if !ok || tr.runSeq != runSeq {
		c.mu.Unlock()
		return
	}
	target := tr.target
	c.mu.Unlock()

	const reason = "等待目标版本稳定重连超时"
	if c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemFailed, reason, false) {
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, target, reason)
		s.BroadcastNodesIfConnected()
	}
}

func (c *agentUpgradeCoordinator) onStableConfirmed(s *NodeService, nodeID int, runSeq, verifyGen uint64) {
	c.mu.Lock()
	tr, ok := c.active[nodeID]
	if !ok || tr.runSeq != runSeq || tr.phase != AgentUpgradeStateVerifying || tr.verifyGen != verifyGen {
		c.mu.Unlock()
		return
	}
	if !agentUpgradeOnlineFunc(nodeID) {
		tr.phase = AgentUpgradeStateRestarting
		tr.verifyGen++
		tr.stableTimer = nil
		target := tr.target
		c.updateBatchItemLocked(tr.batchID, nodeID, AgentUpgradeItemRestarting, "", false)
		c.mu.Unlock()
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateRestarting, target, "")
		s.BroadcastNodesIfConnected()
		return
	}
	if tr.confirmTimer != nil {
		tr.confirmTimer.Stop()
		tr.confirmTimer = nil
	}
	tr.stableTimer = nil
	batchID := tr.batchID
	delete(c.active, nodeID)
	c.updateBatchItemLocked(batchID, nodeID, AgentUpgradeItemSucceeded, "", false)
	c.pruneBatchesLocked()
	c.dispatchNextLocked(s)
	c.mu.Unlock()

	s.setAgentUpgradeState(nodeID, "", "", "")
	s.BroadcastNodesIfConnected()
}

func (c *agentUpgradeCoordinator) onAgentHello(s *NodeService, nodeID int, hello agentproto.HelloPayload) bool {
	c.mu.Lock()
	tr, ok := c.active[nodeID]
	if !ok {
		c.mu.Unlock()
		return false
	}
	if tr.phase == AgentUpgradeStateUpgrading {
		if hello.UpgradeError != "" || agentVersionMatchesTag(hello.AgentVersion, tr.target) {
			cp := hello
			tr.pendingHello = &cp
		}
		c.mu.Unlock()
		return true
	}
	if tr.phase != AgentUpgradeStateRestarting && tr.phase != AgentUpgradeStateVerifying {
		c.mu.Unlock()
		return false
	}
	runSeq := tr.runSeq
	target := tr.target

	if hello.UpgradeError != "" {
		c.mu.Unlock()
		if c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemFailed, hello.UpgradeError, true) {
			s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, target, hello.UpgradeError)
		}
		return true
	}

	if agentVersionMatchesTag(hello.AgentVersion, target) {
		if tr.stableTimer != nil {
			tr.stableTimer.Stop()
		}
		tr.phase = AgentUpgradeStateVerifying
		tr.verifyGen++
		gen := tr.verifyGen
		window := agentUpgradeStableWindow
		tr.stableTimer = time.AfterFunc(window, func() {
			c.onStableConfirmed(s, nodeID, runSeq, gen)
		})
		c.updateBatchItemLocked(tr.batchID, nodeID, AgentUpgradeItemVerifying, "", false)
		c.mu.Unlock()
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateVerifying, target, "")
		return true
	}

	c.mu.Unlock()
	reason := "Agent 重启后仍为 " + hello.AgentVersion + "，升级未生效"
	if c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemFailed, reason, false) {
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, target, reason)
	}
	return true
}

func (c *agentUpgradeCoordinator) onAgentOffline(s *NodeService, nodeID int) {
	c.mu.Lock()
	tr, ok := c.active[nodeID]
	if !ok {
		c.mu.Unlock()
		return
	}
	if tr.phase == AgentUpgradeStateUpgrading {
		if tr.pendingHello != nil && tr.pendingHello.UpgradeError == "" {
			tr.pendingHello = nil
		}
		c.mu.Unlock()
		return
	}
	if tr.phase != AgentUpgradeStateVerifying {
		c.mu.Unlock()
		return
	}
	if tr.stableTimer != nil {
		tr.stableTimer.Stop()
		tr.stableTimer = nil
	}
	tr.verifyGen++
	tr.phase = AgentUpgradeStateRestarting
	target := tr.target
	c.updateBatchItemLocked(tr.batchID, nodeID, AgentUpgradeItemRestarting, "", false)
	c.mu.Unlock()

	s.setAgentUpgradeState(nodeID, AgentUpgradeStateRestarting, target, "")
}

func (c *agentUpgradeCoordinator) runAsyncTrack(s *NodeService, tr *agentUpgradeTrack) {
	nodeID := tr.nodeID
	runSeq := tr.runSeq
	if tr.source == "auto" && !agentUpgradeAutoEnabledFunc() {
		c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemSkipped, "自动升级已关闭", false)
		return
	}
	node, err := s.GetById(nodeID)
	if err != nil || node == nil {
		c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemSkipped, "节点不存在", false)
		return
	}
	if node.IsLocal() {
		c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemSkipped, "主控本机节点随面板一起升级", false)
		return
	}
	if node.IsExternal() {
		c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemSkipped, "自定义前置机不安装 Agent", false)
		return
	}
	if !node.Enable {
		c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemSkipped, "节点已停用", false)
		return
	}
	if atOrAbove, isHigher := agentVersionAtOrAboveTag(node.AgentVersion, tr.targetTag); atOrAbove {
		reason := "Agent 已是目标版本，已跳过"
		if isHigher {
			reason = "Agent 版本已高于目标版本，已跳过避免降级"
		}
		c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemSkipped, reason, false)
		s.setAgentUpgradeState(nodeID, "", "", "")
		s.BroadcastNodesIfConnected()
		return
	}
	if !agentUpgradeOnlineFunc(nodeID) {
		c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemSkipped, "节点离线", false)
		return
	}

	c.mu.Lock()
	c.updateBatchItemLocked(tr.batchID, nodeID, AgentUpgradeItemUpgrading, "", false)
	c.mu.Unlock()

	s.setAgentUpgradeState(nodeID, AgentUpgradeStateUpgrading, tr.target, "")
	s.BroadcastNodesIfConnected()

	ctx, cancel := context.WithTimeout(context.Background(), agentUpgradeRPCTimeout)
	defer cancel()
	var res agentproto.UpgradeAgentResult
	callErr := agentUpgradeCallFunc(ctx, nodeID, buildUpgradeAgentRequest(tr.targetTag), &res)
	switch {
	case callErr != nil && strings.Contains(callErr.Error(), "unsupported method"):
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateUnsupported, tr.target, agentUpgradeUnsupportedMsg)
		c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemUnsupported, agentUpgradeUnsupportedMsg, false)
	case callErr != nil:
		if handled, _ := c.handlePendingHelloOnRPCError(s, nodeID, runSeq); !handled {
			s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, tr.target, callErr.Error())
			c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemFailed, callErr.Error(), false)
		}
	case res.Restarting:
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateRestarting, tr.target, "")
		c.armRestarting(s, nodeID, runSeq)
	default:
		s.setAgentUpgradeState(nodeID, "", "", "")
		c.finishTrack(s, nodeID, runSeq, AgentUpgradeItemSucceeded, "", false)
	}
	s.BroadcastNodesIfConnected()
}

func (s *NodeService) UpgradeAgent(ctx context.Context, nodeID int) (*model.Node, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsLocal() {
		return nil, common.NewError("主控本机节点随面板一起升级，请使用面板升级入口")
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不安装 Agent，不支持远程升级")
	}
	if !node.Enable {
		return nil, common.NewError("节点已停用，无法升级 Agent")
	}
	tag, ok := MasterAgentReleaseTag()
	if !ok {
		return nil, common.NewError("主控为开发版构建，无法确定被控端目标版本，请在被控 VPS 上使用安装命令加 --dev 手动更新")
	}
	if atOrAbove, isHigher := agentVersionAtOrAboveTag(node.AgentVersion, tag); atOrAbove {
		if isHigher {
			return nil, common.NewError("Agent 当前版本高于主控目标版本，已跳过避免降级")
		}
		return nil, common.NewError("Agent 已是最新版本", strings.TrimPrefix(tag, "v"))
	}
	if !agentUpgradeOnlineFunc(nodeID) {
		return nil, common.NewError("node agent is offline")
	}

	target := strings.TrimPrefix(tag, "v")
	tr, err := sharedAgentUpgradeCoord.acquireManual(ctx, nodeID, tag, target)
	if err != nil {
		return nil, err
	}

	latestNode, latestErr := s.GetById(nodeID)
	if latestErr != nil {
		sharedAgentUpgradeCoord.finishTrack(s, nodeID, tr.runSeq, AgentUpgradeItemFailed, latestErr.Error(), false)
		return nil, latestErr
	}
	if !latestNode.Enable {
		sharedAgentUpgradeCoord.finishTrack(s, nodeID, tr.runSeq, AgentUpgradeItemSkipped, "节点已停用", false)
		return nil, common.NewError("节点已停用，无法升级 Agent")
	}
	if atOrAbove, isHigher := agentVersionAtOrAboveTag(latestNode.AgentVersion, tag); atOrAbove {
		reason := "Agent 已是目标版本，已跳过"
		if isHigher {
			reason = "Agent 当前版本高于主控目标版本，已跳过避免降级"
		}
		sharedAgentUpgradeCoord.finishTrack(s, nodeID, tr.runSeq, AgentUpgradeItemSkipped, reason, false)
		if isHigher {
			return nil, common.NewError(reason)
		}
		return nil, common.NewError("Agent 已是最新版本", target)
	}
	if !agentUpgradeOnlineFunc(nodeID) {
		sharedAgentUpgradeCoord.finishTrack(s, nodeID, tr.runSeq, AgentUpgradeItemSkipped, "节点离线", false)
		return nil, common.NewError("node agent is offline")
	}

	type manualUpgradeOutcome struct {
		node *model.Node
		err  error
	}
	doneCh := make(chan manualUpgradeOutcome, 1)
	go func() {
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateUpgrading, target, "")
		s.BroadcastNodesIfConnected()

		rpcCtx, cancel := context.WithTimeout(context.Background(), agentUpgradeRPCTimeout)
		defer cancel()
		var res agentproto.UpgradeAgentResult
		callErr := agentUpgradeCallFunc(rpcCtx, nodeID, buildUpgradeAgentRequest(tag), &res)
		switch {
		case callErr != nil && strings.Contains(callErr.Error(), "unsupported method"):
			s.setAgentUpgradeState(nodeID, AgentUpgradeStateUnsupported, target, agentUpgradeUnsupportedMsg)
			sharedAgentUpgradeCoord.finishTrack(s, nodeID, tr.runSeq, AgentUpgradeItemUnsupported, agentUpgradeUnsupportedMsg, false)
			callErr = common.NewError(agentUpgradeUnsupportedMsg)
		case callErr != nil:
			if handled, rollbackErr := sharedAgentUpgradeCoord.handlePendingHelloOnRPCError(s, nodeID, tr.runSeq); handled {
				callErr = rollbackErr
			} else {
				s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, target, callErr.Error())
				sharedAgentUpgradeCoord.finishTrack(s, nodeID, tr.runSeq, AgentUpgradeItemFailed, callErr.Error(), false)
			}
		case res.Restarting:
			s.setAgentUpgradeState(nodeID, AgentUpgradeStateRestarting, target, "")
			sharedAgentUpgradeCoord.armRestarting(s, nodeID, tr.runSeq)
		default:
			s.setAgentUpgradeState(nodeID, "", "", "")
			sharedAgentUpgradeCoord.finishTrack(s, nodeID, tr.runSeq, AgentUpgradeItemSucceeded, "", false)
		}
		s.BroadcastNodesIfConnected()
		if callErr != nil {
			doneCh <- manualUpgradeOutcome{err: callErr}
			return
		}
		updated, getErr := s.GetById(nodeID)
		if getErr != nil {
			doneCh <- manualUpgradeOutcome{err: getErr}
			return
		}
		if updated.InboundTags == nil {
			updated.InboundTags = []string{}
		}
		doneCh <- manualUpgradeOutcome{node: updated}
	}()

	select {
	case outcome := <-doneCh:
		return outcome.node, outcome.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *NodeService) StartAgentUpgradeBatch(req AgentUpgradeBatchRequest) (*AgentUpgradeBatchStatus, error) {
	if len(req.NodeIDs) == 0 {
		return nil, common.NewError("请至少选择一个被控节点")
	}
	if req.Concurrency < 0 {
		return nil, common.NewError("并发数量参数非法")
	}
	tag, ok := MasterAgentReleaseTag()
	if !ok {
		return nil, common.NewError("主控为开发版构建，无法确定被控端目标版本，请在被控 VPS 上使用安装命令加 --dev 手动更新")
	}
	selectedIDs := make([]int, 0, len(req.NodeIDs))
	seen := make(map[int]struct{}, len(req.NodeIDs))
	for _, id := range req.NodeIDs {
		if id <= 0 {
			return nil, common.NewError("存在非法的节点 ID")
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		selectedIDs = append(selectedIDs, id)
	}
	target := strings.TrimPrefix(tag, "v")
	allNodes, err := s.GetAll()
	if err != nil {
		return nil, err
	}
	nodeByID := make(map[int]*model.Node, len(allNodes))
	for _, n := range allNodes {
		if n != nil {
			nodeByID[n.Id] = n
		}
	}

	now := time.Now().Unix()
	batchID := fmt.Sprintf("agb-%d-%d", time.Now().UnixNano(), agentUpgradeSeq.Add(1))
	coord := sharedAgentUpgradeCoord

	coord.mu.Lock()
	coord.pruneBatchesLocked()
	batchConcurrency := coord.limit
	if req.Concurrency > 0 && req.Concurrency < batchConcurrency {
		batchConcurrency = req.Concurrency
	}
	rec := &agentUpgradeBatchRecord{
		batchID:     batchID,
		target:      target,
		concurrency: batchConcurrency,
		startedAt:   now,
		items:       make([]AgentUpgradeBatchItem, 0, len(selectedIDs)),
		itemIndex:   make(map[int]int, len(selectedIDs)),
	}

	for _, id := range selectedIDs {
		node := nodeByID[id]
		if node == nil {
			rec.itemIndex[id] = len(rec.items)
			rec.items = append(rec.items, AgentUpgradeBatchItem{
				NodeID:        id,
				NodeName:      fmt.Sprintf("#%d", id),
				TargetVersion: target,
				Status:        AgentUpgradeItemSkipped,
				Reason:        "节点不存在",
				UpdatedAt:     now,
			})
			continue
		}

		item := AgentUpgradeBatchItem{
			NodeID:        node.Id,
			NodeName:      node.Name,
			FromVersion:   node.AgentVersion,
			TargetVersion: target,
			UpdatedAt:     now,
		}
		switch {
		case node.IsLocal():
			item.Status = AgentUpgradeItemSkipped
			item.Reason = "主控本机节点随面板一起升级"
		case node.IsExternal():
			item.Status = AgentUpgradeItemSkipped
			item.Reason = "自定义前置机不安装 Agent"
		case !node.Enable:
			item.Status = AgentUpgradeItemSkipped
			item.Reason = "节点已停用"
		case node.AgentUpgradeState == AgentUpgradeStateUnsupported:
			item.Status = AgentUpgradeItemUnsupported
			item.Reason = agentUpgradeUnsupportedMsg
		case agentVersionMatchesTag(node.AgentVersion, tag):
			item.Status = AgentUpgradeItemSkipped
			item.Reason = "Agent 已是最新版本"
		case func() bool {
			cmp, valid := compareAgentSemver(node.AgentVersion, tag)
			return valid && cmp > 0
		}():
			item.Status = AgentUpgradeItemSkipped
			item.Reason = "Agent 版本高于当前主控，已跳过"
		case !agentUpgradeOnlineFunc(node.Id):
			item.Status = AgentUpgradeItemSkipped
			item.Reason = "节点离线"
		case coord.isNodeTrackedLocked(node.Id):
			item.Status = AgentUpgradeItemSkipped
			item.Reason = "节点已在升级或排队中"
		case len(coord.queue) >= maxAgentUpgradeQueue:
			item.Status = AgentUpgradeItemSkipped
			item.Reason = "升级队列已满，请稍候重试"
		default:
			item.Status = AgentUpgradeItemQueued
			entry := &agentUpgradeQueueEntry{
				nodeID:    node.Id,
				source:    "batch",
				batchID:   batchID,
				targetTag: tag,
				target:    target,
			}
			coord.queue = append(coord.queue, entry)
			coord.queuedByNode[node.Id] = entry
		}
		rec.itemIndex[node.Id] = len(rec.items)
		rec.items = append(rec.items, item)
	}

	if coord.batchFinishedLocked(rec) {
		rec.finishedAt = now
	}
	coord.batches[batchID] = rec
	coord.batchOrder = append(coord.batchOrder, batchID)
	coord.pruneBatchesLocked()
	coord.dispatchNextLocked(s)
	status := coord.snapshotBatchLocked(rec)
	coord.mu.Unlock()
	return status, nil
}

func (s *NodeService) GetAgentUpgradeBatchStatus(batchID string) (*AgentUpgradeBatchStatus, error) {
	coord := sharedAgentUpgradeCoord
	coord.mu.Lock()
	defer coord.mu.Unlock()
	coord.pruneBatchesLocked()
	trimmed := strings.TrimSpace(batchID)
	if trimmed != "" {
		rec, ok := coord.batches[trimmed]
		if !ok {
			return nil, common.NewError("未找到对应的批量升级任务（可能已清理或主控已重启）")
		}
		return coord.snapshotBatchLocked(rec), nil
	}
	if len(coord.batchOrder) == 0 {
		return coord.snapshotBatchLocked(nil), nil
	}
	latestID := coord.batchOrder[len(coord.batchOrder)-1]
	return coord.snapshotBatchLocked(coord.batches[latestID]), nil
}

func (s *NodeService) RetryAgentUpgradeBatch(req AgentUpgradeBatchRetryRequest) (*AgentUpgradeBatchStatus, error) {
	batchID := strings.TrimSpace(req.BatchID)
	if batchID == "" {
		return nil, common.NewError("必须指定要重试的批次 ID（batchId）")
	}
	wantFilter := make(map[int]struct{}, len(req.NodeIDs))
	for _, id := range req.NodeIDs {
		if id <= 0 {
			return nil, common.NewError("存在非法的节点 ID")
		}
		wantFilter[id] = struct{}{}
	}

	coord := sharedAgentUpgradeCoord
	coord.mu.Lock()
	coord.pruneBatchesLocked()
	rec, ok := coord.batches[batchID]
	if !ok || rec == nil {
		coord.mu.Unlock()
		return nil, common.NewError("未找到可重试的批量升级任务")
	}
	failedSet := make(map[int]struct{})
	for _, item := range rec.items {
		if item.Status == AgentUpgradeItemFailed {
			failedSet[item.NodeID] = struct{}{}
		}
	}
	for id := range wantFilter {
		if _, ok := failedSet[id]; !ok {
			coord.mu.Unlock()
			return nil, common.NewError("指定的节点不属于该批次的失败项，拒绝重试")
		}
	}
	retryIDs := make([]int, 0)
	for _, item := range rec.items {
		if item.Status != AgentUpgradeItemFailed {
			continue
		}
		if len(wantFilter) > 0 {
			if _, ok := wantFilter[item.NodeID]; !ok {
				continue
			}
		}
		retryIDs = append(retryIDs, item.NodeID)
	}
	concurrency := rec.concurrency
	coord.mu.Unlock()

	if len(retryIDs) == 0 {
		return nil, common.NewError("当前批次没有可重试的失败节点")
	}
	return s.StartAgentUpgradeBatch(AgentUpgradeBatchRequest{
		NodeIDs:     retryIDs,
		Concurrency: concurrency,
	})
}

func (s *NodeService) notifyAgentUpgradeOffline(nodeID int) {
	sharedAgentUpgradeCoord.onAgentOffline(s, nodeID)
}

func (s *NodeService) ReconcileStaleAgentUpgrades() {
	coord := sharedAgentUpgradeCoord
	coord.mu.Lock()
	coord.pruneBatchesLocked()
	activeIDs := make(map[int]struct{}, len(coord.active))
	for id := range coord.active {
		activeIDs[id] = struct{}{}
	}
	coord.mu.Unlock()

	db := database.GetDB()
	if db == nil {
		return
	}
	var rows []model.Node
	if err := db.Model(model.Node{}).
		Select("id", "agent_upgrade_state", "agent_upgrade_target", "agent_upgrade_at").
		Where("agent_upgrade_state IN ?", []string{AgentUpgradeStateUpgrading, AgentUpgradeStateRestarting, AgentUpgradeStateVerifying}).
		Find(&rows).Error; err != nil {
		return
	}
	changed := false
	for _, row := range rows {
		if _, tracked := activeIDs[row.Id]; tracked {
			continue
		}
		if row.AgentUpgradeAt <= 0 || time.Since(time.Unix(row.AgentUpgradeAt, 0)) > agentUpgradeStaleAfter {
			s.setAgentUpgradeState(row.Id, AgentUpgradeStateFailed, row.AgentUpgradeTarget, "升级超时未完成（可能因主控重启或节点失联中断）")
			changed = true
		}
	}
	if changed {
		s.BroadcastNodesIfConnected()
	}
}

func (s *NodeService) reconcileAgentUpgradeOnHello(nodeID int, hello agentproto.HelloPayload) {
	if sharedAgentUpgradeCoord.onAgentHello(s, nodeID, hello) {
		return
	}

	var row model.Node
	err := database.GetDB().Model(model.Node{}).
		Select("id", "enable", "mode", "agent_token_hash", "agent_upgrade_state", "agent_upgrade_target", "agent_upgrade_at").
		Where("id = ?", nodeID).
		First(&row).Error
	if err != nil {
		return
	}

	sharedAgentUpgradeCoord.mu.Lock()
	tracked := sharedAgentUpgradeCoord.isNodeTrackedLocked(nodeID)
	sharedAgentUpgradeCoord.mu.Unlock()
	if tracked {
		return
	}

	state := row.AgentUpgradeState
	switch {
	case state != "" && agentVersionMatchesTag(hello.AgentVersion, row.AgentUpgradeTarget):
		s.setAgentUpgradeState(nodeID, "", "", "")
		state = ""
	case hello.UpgradeError != "" && state != AgentUpgradeStateFailed:
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, row.AgentUpgradeTarget, hello.UpgradeError)
		state = AgentUpgradeStateFailed
	case state == AgentUpgradeStateRestarting || state == AgentUpgradeStateVerifying:
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, row.AgentUpgradeTarget, "Agent 重启后仍为 "+hello.AgentVersion+"，升级未生效")
		state = AgentUpgradeStateFailed
	case state == AgentUpgradeStateUpgrading && time.Since(time.Unix(row.AgentUpgradeAt, 0)) > agentUpgradeStaleAfter:
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, row.AgentUpgradeTarget, "升级超时未完成")
		state = AgentUpgradeStateFailed
	}

	if !row.Enable || !row.IsAgent() {
		return
	}
	target, need := agentAutoUpgradeTarget(hello.AgentVersion)
	if !need {
		return
	}
	targetVersion := strings.TrimPrefix(target, "v")
	if state == AgentUpgradeStateUpgrading || state == AgentUpgradeStateRestarting || state == AgentUpgradeStateVerifying {
		return
	}
	if (state == AgentUpgradeStateFailed || state == AgentUpgradeStateUnsupported) && row.AgentUpgradeTarget == targetVersion {
		return
	}
	if !agentUpgradeAutoEnabledFunc() {
		return
	}
	if !agentUpgradeOnlineFunc(nodeID) {
		return
	}
	sharedAgentUpgradeCoord.enqueueAuto(s, nodeID, target)
}
