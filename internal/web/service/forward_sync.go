package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func loadExternalRelayNodeSet(db *gorm.DB, relayNodeIDs []int) (map[int]bool, error) {
	out := make(map[int]bool)
	if len(relayNodeIDs) == 0 {
		return out, nil
	}
	uniq := make([]int, 0, len(relayNodeIDs))
	seen := make(map[int]struct{}, len(relayNodeIDs))
	for _, rid := range relayNodeIDs {
		if rid <= 0 {
			continue
		}
		if _, dup := seen[rid]; dup {
			continue
		}
		seen[rid] = struct{}{}
		uniq = append(uniq, rid)
	}
	if len(uniq) == 0 {
		return out, nil
	}
	var rNodes []model.Node
	if err := db.Select("id", "mode").Where("id IN ?", uniq).Find(&rNodes).Error; err != nil {
		return nil, err
	}
	for _, rn := range rNodes {
		if rn.IsExternal() {
			out[rn.Id] = true
		}
	}
	return out, nil
}

func mergeLocalRelayOps(dst []localRelayForwardOp, extra ...localRelayForwardOp) []localRelayForwardOp {
	if len(extra) == 0 {
		return dst
	}
	combined := append(dst, extra...)
	idxByTag := make(map[string]int, len(combined))
	out := make([]localRelayForwardOp, 0, len(combined))
	for _, op := range combined {
		tag := op.delTag
		if op.upsert != nil {
			tag = op.upsert.InboundTag()
		}
		if tag == "" {
			continue
		}
		if prevIdx, ok := idxByTag[tag]; ok {
			out[prevIdx] = op
			continue
		}
		idxByTag[tag] = len(out)
		out = append(out, op)
	}
	return out
}

func (s *ForwardService) BroadcastForwardsIfConnected() {
	FlushPanelBroadcastNow(panelBroadcastForwards | panelBroadcastAlerts)
}

func (s *ForwardService) applyRelayInboundUpsertWithMeta(ctx context.Context, relayNodeID int, fwd *model.Forward, localMeta localBatchSyncMeta) {
	node, err := (&NodeService{}).GetById(relayNodeID)
	if err != nil || node == nil || node.QuotaExceeded || node.IsExternal() {
		return
	}
	if node.IsLocal() {
		if fwd == nil {
			return
		}
		fCopy := *fwd
		s.applyLocalMasterForwardBatchWithMeta(node.Id, []localRelayForwardOp{{upsert: &fCopy}}, localMeta)
		return
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(relayNodeID) {
		return
	}
	if node.AppliedRev <= 0 || node.AppliedRev < node.ConfigRev-1 {
		_ = (&NodeService{}).SyncAgentNode(ctx, relayNodeID)
		return
	}
	probes := s.BuildNodeProbeTargets(relayNodeID)
	var mutRes agentproto.MutationResult
	callErr := hub.Call(ctx, relayNodeID, agentproto.MethodAddInbound, agentproto.InboundMutationRequest{
		ConfigRev: node.ConfigRev,
		Inbound:   fwd.GenXrayInboundConfig(),
		Probes:    &probes,
	}, &mutRes)
	if callErr == nil {
		s.markRelayNodeHotSynced(relayNodeID, node.ConfigRev, node.ConfigDirtyAt, mutRes.AppliedRev)
		return
	}
	logger.Warningf("forward: hot add_inbound %s on node %d failed, falling back to sync_config: %v", fwd.InboundTag(), relayNodeID, callErr)
	_ = (&NodeService{}).SyncAgentNode(ctx, relayNodeID)
}

func (s *ForwardService) applyRelayInboundUpdateWithMeta(ctx context.Context, relayNodeID int, oldTag string, fwd *model.Forward, localMeta localBatchSyncMeta) {
	node, err := (&NodeService{}).GetById(relayNodeID)
	if err != nil || node == nil || node.QuotaExceeded || node.IsExternal() {
		return
	}
	if node.IsLocal() {
		if fwd == nil {
			return
		}
		fCopy := *fwd
		s.applyLocalMasterForwardBatchWithMeta(node.Id, []localRelayForwardOp{{upsert: &fCopy}}, localMeta)
		return
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(relayNodeID) {
		return
	}
	if node.AppliedRev <= 0 || node.AppliedRev < node.ConfigRev-1 {
		_ = (&NodeService{}).SyncAgentNode(ctx, relayNodeID)
		return
	}
	probes := s.BuildNodeProbeTargets(relayNodeID)
	var mutRes agentproto.MutationResult
	callErr := hub.Call(ctx, relayNodeID, agentproto.MethodUpdateInbound, agentproto.UpdateInboundRequest{
		ConfigRev: node.ConfigRev,
		OldTag:    oldTag,
		Enable:    fwd.IsActive(),
		Inbound:   fwd.GenXrayInboundConfig(),
		Probes:    &probes,
	}, &mutRes)
	if callErr == nil {
		s.markRelayNodeHotSynced(relayNodeID, node.ConfigRev, node.ConfigDirtyAt, mutRes.AppliedRev)
		return
	}
	logger.Warningf("forward: hot update_inbound %s on node %d failed, falling back to sync_config: %v", fwd.InboundTag(), relayNodeID, callErr)
	_ = (&NodeService{}).SyncAgentNode(ctx, relayNodeID)
}

func (s *ForwardService) applyRelayInboundDeleteWithMeta(ctx context.Context, relayNodeID int, tag string, localMeta localBatchSyncMeta) {
	node, err := (&NodeService{}).GetById(relayNodeID)
	if err != nil || node == nil || node.IsExternal() {
		return
	}
	if node.IsLocal() {
		if tag == "" {
			return
		}
		s.applyLocalMasterForwardBatchWithMeta(node.Id, []localRelayForwardOp{{delTag: tag}}, localMeta)
		return
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(relayNodeID) {
		return
	}
	if node.AppliedRev <= 0 || node.AppliedRev < node.ConfigRev-1 {
		_ = (&NodeService{}).SyncAgentNode(ctx, relayNodeID)
		return
	}
	probes := s.BuildNodeProbeTargets(relayNodeID)
	var mutRes agentproto.MutationResult
	callErr := hub.Call(ctx, relayNodeID, agentproto.MethodDelInbound, agentproto.DelInboundRequest{
		ConfigRev: node.ConfigRev,
		Tag:       tag,
		Probes:    &probes,
	}, &mutRes)
	if callErr == nil {
		s.markRelayNodeHotSynced(relayNodeID, node.ConfigRev, node.ConfigDirtyAt, mutRes.AppliedRev)
		return
	}
	logger.Warningf("forward: hot del_inbound %s on node %d failed, falling back to sync_config: %v", tag, relayNodeID, callErr)
	_ = (&NodeService{}).SyncAgentNode(ctx, relayNodeID)
}

func (s *ForwardService) markRelayNodeHotSynced(nodeID int, rev int64, dirtyAt int64, appliedRev int64) {
	if appliedRev <= 0 {
		appliedRev = rev
	}
	db := database.GetDB()
	_ = db.Model(&model.Node{}).
		Where("id = ? AND COALESCE(applied_rev, 0) <= ?", nodeID, appliedRev).
		Updates(map[string]any{
			"applied_rev": appliedRev,
			"last_error":  "",
		}).Error
	if appliedRev == rev {
		_ = db.Model(&model.Node{}).
			Where("id = ? AND config_dirty_at = ? AND config_rev = ?", nodeID, dirtyAt, rev).
			Update("config_dirty", false).Error
	}
	var after model.Node
	if err := db.Model(&model.Node{}).Select("config_rev", "config_dirty").Where("id = ?", nodeID).First(&after).Error; err == nil {
		if after.ConfigDirty || after.ConfigRev != appliedRev {
			if hub := agenthub.GetGlobal(); hub != nil {
				hub.TriggerSync(nodeID)
			}
		}
	}
}

type localRelayForwardOp struct {
	upsert *model.Forward
	delTag string
}

type localBatchSyncMeta struct {
	expectedRev int64
	revBumps    int64
}

func (m *localBatchSyncMeta) recordBump(rev int64) {
	if rev <= 0 {
		return
	}
	if rev > m.expectedRev {
		m.expectedRev = rev
	}
	m.revBumps++
}

func (m *localBatchSyncMeta) merge(other localBatchSyncMeta) {
	if other.revBumps <= 0 {
		return
	}
	if other.expectedRev > m.expectedRev {
		m.expectedRev = other.expectedRev
	}
	m.revBumps += other.revBumps
}

func markNodeDirtyAndReadRevTx(tx *gorm.DB, nodeSvc *NodeService, nodeID int) (int64, error) {
	if err := nodeSvc.MarkNodeDirtyTx(tx, nodeID); err != nil {
		return 0, err
	}
	if localID := database.LocalNodeID(); localID <= 0 || nodeID != localID {
		return 0, nil
	}
	var row model.Node
	if err := tx.Select("config_rev").Where("id = ?", nodeID).First(&row).Error; err != nil {
		return 0, err
	}
	return row.ConfigRev, nil
}

type localForwardHotOps struct {
	applyRouting func(routing []byte) error
	delInbound   func(tag string) error
	addInbound   func(inbound []byte) error
	close        func()
}

var (
	localForwardApplyMu sync.Mutex

	openLocalForwardHotAPI = func() (*localForwardHotOps, bool, error) {
		proc := currentXrayProcess()
		if proc == nil || !proc.IsRunning() {
			return nil, false, nil
		}
		api := &xray.XrayAPI{}
		if err := api.Init(proc.GetAPIPort()); err != nil {
			return nil, true, err
		}
		return &localForwardHotOps{
			applyRouting: api.ApplyRoutingConfig,
			delInbound:   api.DelInbound,
			addInbound:   api.AddInbound,
			close:        api.Close,
		}, true, nil
	}
	loadLocalForwardXrayConfig = func() (*xray.Config, error) {
		return (&XrayService{}).GetXrayConfig()
	}
)

func (s *ForwardService) syncBatchRelayChanges(ctx context.Context, dirtyRelayNodeIDs map[int]struct{}, localOps []localRelayForwardOp) {
	s.syncBatchRelayChangesWithMeta(ctx, dirtyRelayNodeIDs, localOps, localBatchSyncMeta{})
}

func (s *ForwardService) syncBatchRelayChangesWithMeta(ctx context.Context, dirtyRelayNodeIDs map[int]struct{}, localOps []localRelayForwardOp, localMeta localBatchSyncMeta) {
	if len(dirtyRelayNodeIDs) == 0 {
		return
	}
	nodeSvc := &NodeService{}
	hub := agenthub.GetGlobal()
	for relayNodeID := range dirtyRelayNodeIDs {
		node, err := nodeSvc.GetById(relayNodeID)
		if err != nil || node == nil || node.IsExternal() {
			continue
		}
		if node.IsLocal() {
			s.applyLocalMasterForwardBatchWithMeta(node.Id, localOps, localMeta)
			continue
		}
		if hub != nil && hub.IsOnline(relayNodeID) {
			if syncErr := nodeSvc.SyncAgentNode(ctx, relayNodeID); syncErr != nil {
				logger.Warningf("forward: batch sync_config on node %d failed: %v", relayNodeID, syncErr)
			}
		}
	}
}

func (s *ForwardService) applyLocalMasterForwardBatch(localNodeID int, ops []localRelayForwardOp) {
	s.applyLocalMasterForwardBatchWithMeta(localNodeID, ops, localBatchSyncMeta{})
}

func (s *ForwardService) applyLocalMasterForwardBatchWithMeta(localNodeID int, ops []localRelayForwardOp, meta localBatchSyncMeta) {
	deduped := mergeLocalRelayOps(nil, ops...)
	if len(deduped) == 0 {
		return
	}

	localForwardApplyMu.Lock()
	defer localForwardApplyMu.Unlock()

	db := database.GetDB()
	var localNode model.Node
	if err := db.Select("id", "enable", "quota_exceeded", "config_rev", "applied_rev", "config_dirty", "config_dirty_at").
		Where("id = ?", localNodeID).
		First(&localNode).Error; err != nil {
		(&XrayService{}).SetToNeedRestart()
		return
	}

	quotaSuspended := !localNode.Enable || localNode.QuotaExceeded
	fwdIDs := make([]int, 0, len(deduped))
	for _, op := range deduped {
		tag := op.delTag
		if op.upsert != nil {
			tag = op.upsert.InboundTag()
		}
		if fid, ok := parseForwardIDFromTag(tag); ok {
			fwdIDs = append(fwdIDs, fid)
		}
	}
	liveByID := make(map[int]model.Forward, len(fwdIDs))
	if len(fwdIDs) > 0 && !quotaSuspended {
		var liveRows []model.Forward
		if err := db.Where("id IN ? AND relay_node_id = ?", fwdIDs, localNodeID).Find(&liveRows).Error; err != nil {
			logger.Warning("local forward hot apply reload forwards failed, scheduling xray restart:", err)
			(&XrayService{}).SetToNeedRestart()
			return
		}
		for _, r := range liveRows {
			liveByID[r.Id] = r
		}
	}

	effectiveOps := make([]localRelayForwardOp, 0, len(deduped))
	hasEffectiveUpsert := false
	for _, op := range deduped {
		tag := op.delTag
		if op.upsert != nil {
			tag = op.upsert.InboundTag()
		}
		if tag == "" {
			continue
		}
		if quotaSuspended {
			effectiveOps = append(effectiveOps, localRelayForwardOp{delTag: tag})
			continue
		}
		if fid, ok := parseForwardIDFromTag(tag); ok {
			if live, exists := liveByID[fid]; exists && live.IsActive() {
				liveCopy := live
				effectiveOps = append(effectiveOps, localRelayForwardOp{upsert: &liveCopy})
				hasEffectiveUpsert = true
			} else {
				effectiveOps = append(effectiveOps, localRelayForwardOp{delTag: tag})
			}
			continue
		}
		if op.delTag != "" {
			effectiveOps = append(effectiveOps, localRelayForwardOp{delTag: op.delTag})
		}
	}

	versionExact := meta.expectedRev > 0 &&
		meta.revBumps > 0 &&
		localNode.ConfigRev == meta.expectedRev &&
		localNode.AppliedRev+meta.revBumps >= localNode.ConfigRev
	canConfirm := !quotaSuspended && versionExact && !isNeedXrayRestart.Load()

	api, running, initErr := openLocalForwardHotAPI()
	if !running {
		(&XrayService{}).SetToNeedRestart()
		return
	}
	if initErr != nil || api == nil {
		logger.Warning("local forward hot apply API init failed, scheduling xray restart:", initErr)
		(&XrayService{}).SetToNeedRestart()
		return
	}
	if api.close != nil {
		defer api.close()
	}

	fullCfg, cfgErr := loadLocalForwardXrayConfig()
	if cfgErr != nil || fullCfg == nil {
		logger.Warning("local forward hot apply load xray config failed, scheduling xray restart:", cfgErr)
		(&XrayService{}).SetToNeedRestart()
		return
	}

	applyFailed := false
	if hasEffectiveUpsert && len(fullCfg.RouterConfig) > 0 {
		if rErr := api.applyRouting(fullCfg.RouterConfig); rErr != nil {
			logger.Warning("local forward batch ApplyRoutingConfig failed, scheduling xray restart:", rErr)
			applyFailed = true
		}
	}
	for _, op := range effectiveOps {
		if op.delTag != "" {
			if delErr := api.delInbound(op.delTag); delErr != nil && !xray.IsMissingHandlerErr(delErr) {
				logger.Warning("local forward batch DelInbound failed, scheduling xray restart:", delErr)
				applyFailed = true
			}
		}
		if op.upsert != nil {
			rawIb, mErr := json.Marshal(op.upsert.GenXrayInboundConfig())
			if mErr != nil {
				logger.Warning("local forward batch marshal inbound failed, scheduling xray restart:", mErr)
				applyFailed = true
				continue
			}
			if delErr := api.delInbound(op.upsert.InboundTag()); delErr != nil && !xray.IsMissingHandlerErr(delErr) {
				logger.Warning("local forward batch pre-upsert DelInbound failed, scheduling xray restart:", delErr)
				applyFailed = true
				continue
			}
			if addErr := api.addInbound(rawIb); addErr != nil {
				logger.Warning("local forward batch AddInbound failed, scheduling xray restart:", addErr)
				applyFailed = true
			}
		}
	}
	if !hasEffectiveUpsert && len(fullCfg.RouterConfig) > 0 {
		if rErr := api.applyRouting(fullCfg.RouterConfig); rErr != nil {
			logger.Warning("local forward batch post-delete ApplyRoutingConfig failed, scheduling xray restart:", rErr)
			applyFailed = true
		}
	}
	if applyFailed || !canConfirm {
		(&XrayService{}).SetToNeedRestart()
		return
	}

	confirmLocalNodeSyncState(localNodeID, localNode.ConfigRev, localNode.ConfigDirtyAt)
	var after model.Node
	if err := db.Select("config_rev", "config_dirty").Where("id = ?", localNodeID).First(&after).Error; err == nil {
		if after.ConfigDirty || after.ConfigRev != localNode.ConfigRev {
			(&XrayService{}).SetToNeedRestart()
		}
	}
	if hasEffectiveUpsert {
		go s.ProbeLocalRelayForwards(context.Background())
	}
}

type forwardCascadePlan struct {
	dirtyRelays  map[int]struct{}
	localOps     []localRelayForwardOp
	localMeta    localBatchSyncMeta
	updatedCount int
}

func (p *forwardCascadePlan) hasUpdates() bool {
	return p != nil && p.updatedCount > 0
}

func (p *forwardCascadePlan) hasDirty() bool {
	return p != nil && (len(p.dirtyRelays) > 0 || len(p.localOps) > 0)
}

func (p *forwardCascadePlan) dispatch(ctx context.Context) {
	if p == nil || p.updatedCount == 0 {
		return
	}
	fwdSvc := &ForwardService{}
	if len(p.dirtyRelays) > 0 || len(p.localOps) > 0 {
		fwdSvc.syncBatchRelayChangesWithMeta(ctx, p.dirtyRelays, p.localOps, p.localMeta)
		BroadcastNodesAndForwardsIfConnected()
		return
	}
	fwdSvc.BroadcastForwardsIfConnected()
}

func syncInboundForwardsEndpointTx(tx *gorm.DB, ib *model.Inbound) (*forwardCascadePlan, error) {
	plan := &forwardCascadePlan{dirtyRelays: make(map[int]struct{})}
	if tx == nil || ib == nil || ib.Id <= 0 || ib.Port < 1 || ib.Port > 65535 {
		return plan, nil
	}
	var forwards []model.Forward
	if err := tx.Where("target_inbound_id = ?", ib.Id).Find(&forwards).Error; err != nil {
		return nil, err
	}
	if len(forwards) == 0 {
		return plan, nil
	}
	var landingNode *model.Node
	landingID := database.LocalNodeID()
	if ib.NodeID != nil && *ib.NodeID > 0 {
		landingID = *ib.NodeID
	}
	if landingID > 0 {
		var ln model.Node
		if err := tx.Where("id = ?", landingID).First(&ln).Error; err == nil {
			landingNode = &ln
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}

	relayIDs := make([]int, 0, len(forwards))
	for _, f := range forwards {
		relayIDs = append(relayIDs, f.RelayNodeID)
	}
	externalNodes, err := loadExternalRelayNodeSet(tx, relayIDs)
	if err != nil {
		return nil, err
	}

	nowMs := time.Now().UnixMilli()
	localID := database.LocalNodeID()
	for i := range forwards {
		f := &forwards[i]
		nextHost := f.TargetHost
		nextPort := ib.Port
		if !f.TargetHostCustom {
			if autoHost, _, epErr := resolveInboundTargetEndpoint(ib, landingNode, f.RelayNodeID); epErr == nil && autoHost != "" {
				nextHost = autoHost
			}
		}
		if nextHost == f.TargetHost && nextPort == f.TargetPort {
			continue
		}
		if err := tx.Model(&model.Forward{}).Where("id = ?", f.Id).Updates(map[string]any{
			"target_host": nextHost,
			"target_port": nextPort,
			"updated_at":  nowMs,
		}).Error; err != nil {
			return nil, err
		}
		f.TargetHost = nextHost
		f.TargetPort = nextPort
		plan.updatedCount++
		if f.IsActive() && !externalNodes[f.RelayNodeID] {
			plan.dirtyRelays[f.RelayNodeID] = struct{}{}
			if localID > 0 && f.RelayNodeID == localID {
				fCopy := *f
				plan.localOps = mergeLocalRelayOps(plan.localOps, localRelayForwardOp{upsert: &fCopy})
			}
		}
	}

	nodeSvc := &NodeService{}
	for rid := range plan.dirtyRelays {
		rev, err := markNodeDirtyAndReadRevTx(tx, nodeSvc, rid)
		if err != nil {
			return nil, err
		}
		plan.localMeta.recordBump(rev)
	}
	return plan, nil
}

func syncLandingNodeForwardsTargetHostTx(tx *gorm.DB, landingNodeID int, newPublicHost string) (*forwardCascadePlan, error) {
	plan := &forwardCascadePlan{dirtyRelays: make(map[int]struct{})}
	if tx == nil || landingNodeID <= 0 || strings.TrimSpace(newPublicHost) == "" {
		return plan, nil
	}
	normHost, err := normalizeForwardTargetHost(newPublicHost)
	if err != nil {
		return plan, nil
	}

	var inboundIDs []int
	q := tx.Model(&model.Inbound{}).Select("id")
	if landingNodeID == database.LocalNodeID() {
		q = q.Where("node_id = ? OR node_id IS NULL OR node_id <= 0", landingNodeID)
	} else {
		q = q.Where("node_id = ?", landingNodeID)
	}
	if err := q.Where("share_addr_strategy <> 'custom' OR share_addr = ''").Pluck("id", &inboundIDs).Error; err != nil {
		return nil, err
	}

	var relayFwdIDs []int
	if err := tx.Model(&model.Forward{}).Select("id").Where("relay_node_id = ?", landingNodeID).Pluck("id", &relayFwdIDs).Error; err != nil {
		return nil, err
	}
	if len(inboundIDs) == 0 && len(relayFwdIDs) == 0 {
		return plan, nil
	}

	var forwards []model.Forward
	fq := tx.Where("target_host <> ? AND COALESCE(target_host_custom, ?) = ?", normHost, false, false)
	switch {
	case len(inboundIDs) > 0 && len(relayFwdIDs) > 0:
		fq = fq.Where("target_inbound_id IN ? OR target_forward_id IN ?", inboundIDs, relayFwdIDs)
	case len(inboundIDs) > 0:
		fq = fq.Where("target_inbound_id IN ?", inboundIDs)
	default:
		fq = fq.Where("target_forward_id IN ?", relayFwdIDs)
	}
	if err := fq.Find(&forwards).Error; err != nil {
		return nil, err
	}
	if len(forwards) == 0 {
		return plan, nil
	}

	fwdIDs := make([]int, 0, len(forwards))
	relayIDs := make([]int, 0, len(forwards))
	for _, f := range forwards {
		fwdIDs = append(fwdIDs, f.Id)
		relayIDs = append(relayIDs, f.RelayNodeID)
	}
	externalNodes, err := loadExternalRelayNodeSet(tx, relayIDs)
	if err != nil {
		return nil, err
	}
	if err := tx.Model(&model.Forward{}).Where("id IN ?", fwdIDs).Updates(map[string]any{
		"target_host": normHost,
		"updated_at":  time.Now().UnixMilli(),
	}).Error; err != nil {
		return nil, err
	}

	localID := database.LocalNodeID()
	for i := range forwards {
		forwards[i].TargetHost = normHost
		plan.updatedCount++
		if forwards[i].IsActive() && !externalNodes[forwards[i].RelayNodeID] {
			plan.dirtyRelays[forwards[i].RelayNodeID] = struct{}{}
			if localID > 0 && forwards[i].RelayNodeID == localID {
				fCopy := forwards[i]
				plan.localOps = mergeLocalRelayOps(plan.localOps, localRelayForwardOp{upsert: &fCopy})
			}
		}
	}
	nodeSvc := &NodeService{}
	for rid := range plan.dirtyRelays {
		rev, err := markNodeDirtyAndReadRevTx(tx, nodeSvc, rid)
		if err != nil {
			return nil, err
		}
		plan.localMeta.recordBump(rev)
	}
	return plan, nil
}

func syncDependentForwardsEndpointTx(tx *gorm.DB, targetForwardID int, newRelayNodeID int, newListenPort int) (*forwardCascadePlan, error) {
	plan := &forwardCascadePlan{dirtyRelays: make(map[int]struct{})}
	if tx == nil || targetForwardID <= 0 || newRelayNodeID <= 0 || newListenPort < 1 || newListenPort > 65535 {
		return plan, nil
	}
	var relayNode model.Node
	if err := tx.Where("id = ?", newRelayNodeID).First(&relayNode).Error; err != nil {
		return nil, err
	}
	rawHost := relayNode.EffectivePublicHost()
	normHost := ""
	if rawHost != "" {
		if h, err := normalizeForwardTargetHost(rawHost); err == nil {
			normHost = h
		}
	}

	var dependents []model.Forward
	if err := tx.Where("target_forward_id = ?", targetForwardID).Find(&dependents).Error; err != nil {
		return nil, err
	}
	if len(dependents) == 0 {
		return plan, nil
	}

	relayIDs := make([]int, 0, len(dependents))
	for _, dep := range dependents {
		relayIDs = append(relayIDs, dep.RelayNodeID)
	}
	externalNodes, err := loadExternalRelayNodeSet(tx, relayIDs)
	if err != nil {
		return nil, err
	}

	nowMs := time.Now().UnixMilli()
	localID := database.LocalNodeID()
	for i := range dependents {
		dep := &dependents[i]
		nextHost := dep.TargetHost
		if !dep.TargetHostCustom && normHost != "" {
			nextHost = normHost
		}
		if nextHost == dep.TargetHost && newListenPort == dep.TargetPort {
			continue
		}
		if err := tx.Model(&model.Forward{}).Where("id = ?", dep.Id).Updates(map[string]any{
			"target_host": nextHost,
			"target_port": newListenPort,
			"updated_at":  nowMs,
		}).Error; err != nil {
			return nil, err
		}
		dep.TargetHost = nextHost
		dep.TargetPort = newListenPort
		plan.updatedCount++
		if dep.IsActive() && !externalNodes[dep.RelayNodeID] {
			plan.dirtyRelays[dep.RelayNodeID] = struct{}{}
			if localID > 0 && dep.RelayNodeID == localID {
				fCopy := *dep
				plan.localOps = mergeLocalRelayOps(plan.localOps, localRelayForwardOp{upsert: &fCopy})
			}
		}
	}

	nodeSvc := &NodeService{}
	for rid := range plan.dirtyRelays {
		rev, err := markNodeDirtyAndReadRevTx(tx, nodeSvc, rid)
		if err != nil {
			return nil, err
		}
		plan.localMeta.recordBump(rev)
	}
	return plan, nil
}

func SyncLandingNodeForwardsTargetHost(ctx context.Context, landingNodeID int, newPublicHost string) error {
	db := database.GetDB()
	var plan *forwardCascadePlan
	if err := db.Transaction(func(tx *gorm.DB) error {
		p, err := syncLandingNodeForwardsTargetHostTx(tx, landingNodeID, newPublicHost)
		if err != nil {
			return err
		}
		plan = p
		return nil
	}); err != nil {
		return err
	}
	plan.dispatch(ctx)
	return nil
}

func SyncDependentForwardsEndpoint(ctx context.Context, targetForwardID int, newRelayNodeID int, newListenPort int) error {
	db := database.GetDB()
	var plan *forwardCascadePlan
	if err := db.Transaction(func(tx *gorm.DB) error {
		p, err := syncDependentForwardsEndpointTx(tx, targetForwardID, newRelayNodeID, newListenPort)
		if err != nil {
			return err
		}
		plan = p
		return nil
	}); err != nil {
		return err
	}
	plan.dispatch(ctx)
	return nil
}

func SyncInboundForwardsTargetPort(ctx context.Context, inboundID int, newPort int) error {
	if inboundID <= 0 || newPort < 1 || newPort > 65535 {
		return nil
	}
	db := database.GetDB()
	plan := &forwardCascadePlan{dirtyRelays: make(map[int]struct{})}
	if err := db.Transaction(func(tx *gorm.DB) error {
		var forwards []model.Forward
		if err := tx.Where("target_inbound_id = ? AND target_port <> ?", inboundID, newPort).Find(&forwards).Error; err != nil {
			return err
		}
		if len(forwards) == 0 {
			return nil
		}
		relayIDs := make([]int, 0, len(forwards))
		for _, f := range forwards {
			relayIDs = append(relayIDs, f.RelayNodeID)
		}
		externalNodes, err := loadExternalRelayNodeSet(tx, relayIDs)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.Forward{}).Where("target_inbound_id = ? AND target_port <> ?", inboundID, newPort).Updates(map[string]any{
			"target_port": newPort,
			"updated_at":  time.Now().UnixMilli(),
		}).Error; err != nil {
			return err
		}
		localID := database.LocalNodeID()
		for i := range forwards {
			forwards[i].TargetPort = newPort
			plan.updatedCount++
			if forwards[i].IsActive() && !externalNodes[forwards[i].RelayNodeID] {
				plan.dirtyRelays[forwards[i].RelayNodeID] = struct{}{}
				if localID > 0 && forwards[i].RelayNodeID == localID {
					fCopy := forwards[i]
					plan.localOps = mergeLocalRelayOps(plan.localOps, localRelayForwardOp{upsert: &fCopy})
				}
			}
		}
		nodeSvc := &NodeService{}
		for rid := range plan.dirtyRelays {
			rev, err := markNodeDirtyAndReadRevTx(tx, nodeSvc, rid)
			if err != nil {
				return err
			}
			plan.localMeta.recordBump(rev)
		}
		return nil
	}); err != nil {
		return err
	}
	plan.dispatch(ctx)
	return nil
}
