package service

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
)

func (s *ForwardService) Bulk(ctx context.Context, in ForwardBulkInput) (*ForwardBulkResult, error) {
	res := &ForwardBulkResult{Skipped: []ForwardBulkSkip{}}
	if len(in.Ids) == 0 {
		return res, nil
	}
	db := database.GetDB()
	nodeSvc := &NodeService{}
	localID := database.LocalNodeID()
	action := strings.ToLower(strings.TrimSpace(in.Action))

	switch action {
	case "enable", "disable":
		enable := action == "enable"
		nowMs := time.Now().UnixMilli()
		dirtyNodes := make(map[int]struct{})
		var localOps []localRelayForwardOp
		var localMeta localBatchSyncMeta

		for _, id := range in.Ids {
			var committed model.Forward
			var stateChanged bool
			var isExternal bool
			var txLocalRev int64

			if txErr := db.Transaction(func(tx *gorm.DB) error {
				var f model.Forward
				if fErr := tx.Where("id = ?", id).First(&f).Error; fErr != nil {
					return fErr
				}
				if f.Enable == enable {
					committed = f
					return nil
				}
				extSet, extErr := loadExternalRelayNodeSet(tx, []int{f.RelayNodeID})
				if extErr != nil {
					return extErr
				}
				isExternal = extSet[f.RelayNodeID]
				wasActive := f.IsActive()
				f.Enable = enable
				if enable {
					if isExternal {
						f.AutoDisabled = false
					} else {
						f.AutoDisabled = shouldAutoDisableForward(f.TotalBytes, f.Up, f.Down, f.ExpiryTime, nowMs)
					}
				}
				nowActive := f.IsActive()
				stateChanged = wasActive != nowActive

				uRes := tx.Model(&model.Forward{}).
					Where("id = ? AND relay_node_id = ?", id, f.RelayNodeID).
					Updates(map[string]any{
						"enable":        f.Enable,
						"auto_disabled": f.AutoDisabled,
						"updated_at":    nowMs,
					})
				if uRes.Error != nil {
					return uRes.Error
				}
				if uRes.RowsAffected == 0 {
					return common.NewError("转发规则状态已并发变更，请重试")
				}
				if stateChanged {
					rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, f.RelayNodeID)
					if mErr != nil {
						return mErr
					}
					txLocalRev = rev
				}
				committed = f
				return nil
			}); txErr != nil {
				res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: txErr.Error()})
				continue
			}

			if stateChanged && !isExternal {
				dirtyNodes[committed.RelayNodeID] = struct{}{}
				localMeta.recordBump(txLocalRev)
				if localID > 0 && committed.RelayNodeID == localID {
					if committed.IsActive() {
						fCopy := committed
						localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{upsert: &fCopy})
					} else {
						localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{delTag: committed.InboundTag()})
					}
				}
			}
			res.Updated++
		}

		if len(dirtyNodes) > 0 {
			s.syncBatchRelayChangesWithMeta(ctx, dirtyNodes, localOps, localMeta)
			BroadcastNodesAndForwardsIfConnected()
		} else if res.Updated > 0 {
			s.BroadcastForwardsIfConnected()
		}
		return res, nil

	case "resettraffic", "reset_traffic":
		nowMs := time.Now().UnixMilli()
		dirtyNodes := make(map[int]struct{})
		var localOps []localRelayForwardOp
		var localMeta localBatchSyncMeta

		for _, id := range in.Ids {
			var committed model.Forward
			var stateChanged bool
			var isExternal bool
			var txLocalRev int64

			if txErr := db.Transaction(func(tx *gorm.DB) error {
				var f model.Forward
				if fErr := tx.Where("id = ?", id).First(&f).Error; fErr != nil {
					return fErr
				}
				extSet, extErr := loadExternalRelayNodeSet(tx, []int{f.RelayNodeID})
				if extErr != nil {
					return extErr
				}
				isExternal = extSet[f.RelayNodeID]
				wasActive := f.IsActive()
				f.Up = 0
				f.Down = 0
				if isExternal {
					f.AutoDisabled = false
				} else {
					f.AutoDisabled = shouldAutoDisableForward(f.TotalBytes, 0, 0, f.ExpiryTime, nowMs)
				}
				nowActive := f.IsActive()
				stateChanged = wasActive != nowActive

				uRes := tx.Model(&model.Forward{}).
					Where("id = ? AND relay_node_id = ?", id, f.RelayNodeID).
					Updates(map[string]any{
						"up":            int64(0),
						"down":          int64(0),
						"auto_disabled": f.AutoDisabled,
						"updated_at":    nowMs,
					})
				if uRes.Error != nil {
					return uRes.Error
				}
				if uRes.RowsAffected == 0 {
					return common.NewError("转发规则状态已并发变更，请重试")
				}
				if stateChanged {
					rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, f.RelayNodeID)
					if mErr != nil {
						return mErr
					}
					txLocalRev = rev
				}
				committed = f
				return nil
			}); txErr != nil {
				res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: txErr.Error()})
				continue
			}

			if stateChanged && !isExternal {
				dirtyNodes[committed.RelayNodeID] = struct{}{}
				localMeta.recordBump(txLocalRev)
				if localID > 0 && committed.RelayNodeID == localID {
					if committed.IsActive() {
						fCopy := committed
						localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{upsert: &fCopy})
					} else {
						localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{delTag: committed.InboundTag()})
					}
				}
			}
			res.Updated++
		}

		if len(dirtyNodes) > 0 {
			s.syncBatchRelayChangesWithMeta(ctx, dirtyNodes, localOps, localMeta)
			BroadcastNodesAndForwardsIfConnected()
		} else if res.Updated > 0 {
			s.BroadcastForwardsIfConnected()
		}
		return res, nil

	case "delete":
		dirtyNodes := make(map[int]struct{})
		var localOps []localRelayForwardOp
		var localMeta localBatchSyncMeta

		for _, id := range in.Ids {
			var deletedRow model.Forward
			var wasActive bool
			var isExternal bool
			var txLocalRev int64

			if txErr := db.Transaction(func(tx *gorm.DB) error {
				var f model.Forward
				if fErr := tx.Where("id = ?", id).First(&f).Error; fErr != nil {
					return fErr
				}
				extSet, extErr := loadExternalRelayNodeSet(tx, []int{f.RelayNodeID})
				if extErr != nil {
					return extErr
				}
				isExternal = extSet[f.RelayNodeID]
				wasActive = f.IsActive()
				dRes := tx.Where("id = ? AND relay_node_id = ?", id, f.RelayNodeID).Delete(&model.Forward{})
				if dRes.Error != nil {
					return dRes.Error
				}
				if dRes.RowsAffected == 0 {
					return common.NewError("转发规则状态已并发变更，请重试")
				}
				if wasActive {
					rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, f.RelayNodeID)
					if mErr != nil {
						return mErr
					}
					txLocalRev = rev
				}
				deletedRow = f
				return nil
			}); txErr != nil {
				res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: txErr.Error()})
				continue
			}

			ClearForwardProbeHistory(id)
			if wasActive && !isExternal {
				dirtyNodes[deletedRow.RelayNodeID] = struct{}{}
				localMeta.recordBump(txLocalRev)
				if localID > 0 && deletedRow.RelayNodeID == localID {
					localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{delTag: deletedRow.InboundTag()})
				}
			}
			res.Updated++
		}

		if len(dirtyNodes) > 0 {
			s.syncBatchRelayChangesWithMeta(ctx, dirtyNodes, localOps, localMeta)
			BroadcastNodesAndForwardsIfConnected()
		} else if res.Updated > 0 {
			s.BroadcastForwardsIfConnected()
		}
		return res, nil

	case "renew":
		if in.AddDays <= 0 && in.AddBytes <= 0 {
			return nil, common.NewError("续期天数或追加流量至少需要大于 0")
		}
		nowMs := time.Now().UnixMilli()
		dirtyNodes := make(map[int]struct{})
		var localOps []localRelayForwardOp
		var localMeta localBatchSyncMeta

		for _, id := range in.Ids {
			var committed model.Forward
			var stateChanged bool
			var txLocalRev int64

			if txErr := db.Transaction(func(tx *gorm.DB) error {
				var f model.Forward
				if fErr := tx.Where("id = ?", id).First(&f).Error; fErr != nil {
					return fErr
				}
				extSet, extErr := loadExternalRelayNodeSet(tx, []int{f.RelayNodeID})
				if extErr != nil {
					return extErr
				}
				if extSet[f.RelayNodeID] {
					return common.NewError("自定义前置机不支持流量额度与到期时间")
				}
				wasActive := f.IsActive()
				nextTotal := f.TotalBytes
				if in.AddBytes > 0 {
					if nextTotal > 0 {
						nextTotal += in.AddBytes
					} else {
						nextTotal = in.AddBytes
					}
				}
				nextExpiry := f.ExpiryTime
				if in.AddDays > 0 {
					base := max(nowMs, f.ExpiryTime)
					nextExpiry = base + int64(in.AddDays)*86400000
				}
				nextAutoDisabled := shouldAutoDisableForward(nextTotal, f.Up, f.Down, nextExpiry, nowMs)
				f.TotalBytes = nextTotal
				f.ExpiryTime = nextExpiry
				f.AutoDisabled = nextAutoDisabled
				nowActive := f.IsActive()
				stateChanged = wasActive != nowActive

				uRes := tx.Model(&model.Forward{}).
					Where("id = ? AND relay_node_id = ?", id, f.RelayNodeID).
					Updates(map[string]any{
						"total_bytes":   nextTotal,
						"expiry_time":   nextExpiry,
						"auto_disabled": nextAutoDisabled,
						"updated_at":    nowMs,
					})
				if uRes.Error != nil {
					return uRes.Error
				}
				if uRes.RowsAffected == 0 {
					return common.NewError("转发规则状态已并发变更，请重试")
				}
				if stateChanged {
					rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, f.RelayNodeID)
					if mErr != nil {
						return mErr
					}
					txLocalRev = rev
				}
				committed = f
				return nil
			}); txErr != nil {
				res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: txErr.Error()})
				continue
			}

			if stateChanged {
				dirtyNodes[committed.RelayNodeID] = struct{}{}
				localMeta.recordBump(txLocalRev)
				if localID > 0 && committed.RelayNodeID == localID {
					if committed.IsActive() {
						fCopy := committed
						localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{upsert: &fCopy})
					} else {
						localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{delTag: committed.InboundTag()})
					}
				}
			}
			res.Updated++
		}

		if len(dirtyNodes) > 0 {
			s.syncBatchRelayChangesWithMeta(ctx, dirtyNodes, localOps, localMeta)
			BroadcastNodesAndForwardsIfConnected()
		} else if res.Updated > 0 {
			s.BroadcastForwardsIfConnected()
		}
		return res, nil

	case "migrate":
		if in.TargetRelayNodeID <= 0 {
			return nil, common.NewError("请选择迁移目标中转节点")
		}
		var targetNode model.Node
		if err := db.Where("id = ?", in.TargetRelayNodeID).First(&targetNode).Error; err != nil {
			return nil, common.NewError("目标中转节点不存在")
		}
		dirtyNodes := make(map[int]struct{})
		var localOps []localRelayForwardOp
		var localMeta localBatchSyncMeta
		externalCache := map[int]bool{targetNode.Id: targetNode.IsExternal()}

		for _, id := range in.Ids {
			var f model.Forward
			if err := db.Where("id = ?", id).First(&f).Error; err != nil {
				res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: err.Error()})
				continue
			}
			if f.RelayNodeID == in.TargetRelayNodeID {
				res.Updated++
				continue
			}
			if _, known := externalCache[f.RelayNodeID]; !known {
				extSet, extErr := loadExternalRelayNodeSet(db, []int{f.RelayNodeID})
				if extErr != nil {
					res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: extErr.Error()})
					continue
				}
				externalCache[f.RelayNodeID] = extSet[f.RelayNodeID]
			}
			nextPort := f.ListenPort
			if conflict, cErr := checkForwardPortConflict(in.TargetRelayNodeID, nextPort, f.Network, 0); cErr != nil {
				res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: cErr.Error()})
				continue
			} else if conflict != nil {
				if !in.AutoReassignPort {
					res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: conflict.String()})
					continue
				}
				if targetNode.IsExternal() {
					allocated, allocErr := allocateForwardListenPort(in.TargetRelayNodeID, f.Network)
					if allocErr != nil {
						res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: allocErr.Error()})
						continue
					}
					nextPort = allocated
				} else {
					nextPort = 0
				}
			}
			en := f.Enable
			forceSub := f.ForceDirectSub
			hostCustom := f.TargetHostCustom
			prepared, prepErr := s.prepareForwardFields(ForwardFormInput{
				RelayNodeID:      in.TargetRelayNodeID,
				ListenPort:       nextPort,
				Network:          f.Network,
				TargetInboundID:  f.TargetInboundID,
				TargetForwardID:  f.TargetForwardID,
				TargetHost:       f.TargetHost,
				TargetPort:       f.TargetPort,
				TargetHostCustom: &hostCustom,
				ExternalLink:     f.ExternalLink,
				SubRemark:        f.SubRemark,
				Remark:           f.Remark,
				ClientID:         f.ClientID,
				TotalBytes:       f.TotalBytes,
				ExpiryTime:       f.ExpiryTime,
				Enable:           &en,
				ForceDirectSub:   &forceSub,
			}, &f, 0)
			if prepErr != nil {
				res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: prepErr.Error()})
				continue
			}

			oldRelayNodeID := f.RelayNodeID
			wasActive := f.IsActive()
			nowActive := prepared.IsActive()
			var depCascade *forwardCascadePlan
			var txLocalMeta localBatchSyncMeta

			if txErr := db.Transaction(func(tx *gorm.DB) error {
				var cur model.Forward
				if fErr := tx.Where("id = ?", id).First(&cur).Error; fErr != nil {
					return fErr
				}
				if cur.RelayNodeID != oldRelayNodeID || cur.ListenPort != f.ListenPort || cur.UpdatedAt != f.UpdatedAt {
					return common.NewError("转发规则状态已并发变更，请重试")
				}
				updates := map[string]any{
					"relay_node_id":      prepared.RelayNodeID,
					"listen_port":        prepared.ListenPort,
					"network":            prepared.Network,
					"target_inbound_id":  prepared.TargetInboundID,
					"target_forward_id":  prepared.TargetForwardID,
					"target_host":        prepared.TargetHost,
					"target_port":        prepared.TargetPort,
					"target_host_custom": prepared.TargetHostCustom,
					"external_link":      prepared.ExternalLink,
					"sub_remark":         prepared.SubRemark,
					"sub_sort_index":     prepared.SubSortIndex,
					"remark":             prepared.Remark,
					"client_id":          prepared.ClientID,
					"total_bytes":        prepared.TotalBytes,
					"expiry_time":        prepared.ExpiryTime,
					"enable":             prepared.Enable,
					"force_direct_sub":   prepared.ForceDirectSub,
					"auto_disabled":      prepared.AutoDisabled,
					"updated_at":         time.Now().UnixMilli(),
				}
				uRes := tx.Model(&model.Forward{}).
					Where("id = ? AND relay_node_id = ? AND listen_port = ?", id, oldRelayNodeID, f.ListenPort).
					Updates(updates)
				if uRes.Error != nil {
					return uRes.Error
				}
				if uRes.RowsAffected == 0 {
					return common.NewError("转发规则状态已并发变更，请重试")
				}
				if cur.IsActive() {
					rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, oldRelayNodeID)
					if mErr != nil {
						return mErr
					}
					txLocalMeta.recordBump(rev)
				}
				if nowActive {
					rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, prepared.RelayNodeID)
					if mErr != nil {
						return mErr
					}
					txLocalMeta.recordBump(rev)
				}
				plan, cErr := syncDependentForwardsEndpointTx(tx, id, prepared.RelayNodeID, prepared.ListenPort)
				if cErr != nil {
					return cErr
				}
				depCascade = plan
				wasActive = cur.IsActive()
				return nil
			}); txErr != nil {
				res.Skipped = append(res.Skipped, ForwardBulkSkip{Id: id, Reason: txErr.Error()})
				continue
			}

			ClearForwardProbeHistory(id)
			localMeta.merge(txLocalMeta)
			if wasActive && !externalCache[oldRelayNodeID] {
				dirtyNodes[oldRelayNodeID] = struct{}{}
				if localID > 0 && oldRelayNodeID == localID {
					localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{delTag: f.InboundTag()})
				}
			}
			if nowActive && !targetNode.IsExternal() {
				dirtyNodes[prepared.RelayNodeID] = struct{}{}
				if localID > 0 && prepared.RelayNodeID == localID {
					prepCopy := *prepared
					localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{upsert: &prepCopy})
				}
			}
			if depCascade != nil {
				for rid := range depCascade.dirtyRelays {
					dirtyNodes[rid] = struct{}{}
				}
				localOps = mergeLocalRelayOps(localOps, depCascade.localOps...)
				localMeta.merge(depCascade.localMeta)
			}
			res.Updated++
		}

		if len(dirtyNodes) > 0 {
			s.syncBatchRelayChangesWithMeta(ctx, dirtyNodes, localOps, localMeta)
			BroadcastNodesAndForwardsIfConnected()
		} else if res.Updated > 0 {
			s.BroadcastForwardsIfConnected()
		}
		return res, nil

	default:
		return nil, common.NewError("不支持的批量操作: ", in.Action)
	}
}

func (s *ForwardService) ReconcileQuotas(ctx context.Context) (int, int, error) {
	db := database.GetDB()
	if db == nil {
		return 0, 0, nil
	}
	nowMs := time.Now().UnixMilli()

	var toDisable []model.Forward
	if err := db.Where("auto_disabled = ? AND ((total_bytes > 0 AND up + down >= total_bytes) OR (expiry_time > 0 AND expiry_time <= ?))", false, nowMs).
		Find(&toDisable).Error; err != nil {
		return 0, 0, err
	}

	var toRestore []model.Forward
	if err := db.Where("auto_disabled = ? AND (total_bytes <= 0 OR up + down < total_bytes) AND (expiry_time <= 0 OR expiry_time > ?)", true, nowMs).
		Find(&toRestore).Error; err != nil {
		return 0, 0, err
	}

	if len(toDisable) == 0 && len(toRestore) == 0 {
		return 0, 0, nil
	}

	nodeSvc := &NodeService{}
	dirtyNodes := make(map[int]struct{})
	var localMeta localBatchSyncMeta

	if err := db.Transaction(func(tx *gorm.DB) error {
		if len(toDisable) > 0 {
			ids := make([]int, 0, len(toDisable))
			for _, f := range toDisable {
				ids = append(ids, f.Id)
				if f.Enable {
					dirtyNodes[f.RelayNodeID] = struct{}{}
				}
			}
			if uErr := tx.Model(&model.Forward{}).Where("id IN ?", ids).Updates(map[string]any{
				"auto_disabled": true,
				"updated_at":    nowMs,
			}).Error; uErr != nil {
				return uErr
			}
		}
		if len(toRestore) > 0 {
			ids := make([]int, 0, len(toRestore))
			for _, f := range toRestore {
				ids = append(ids, f.Id)
				if f.Enable {
					dirtyNodes[f.RelayNodeID] = struct{}{}
				}
			}
			if uErr := tx.Model(&model.Forward{}).Where("id IN ?", ids).Updates(map[string]any{
				"auto_disabled": false,
				"updated_at":    nowMs,
			}).Error; uErr != nil {
				return uErr
			}
		}
		for nid := range dirtyNodes {
			rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, nid)
			if mErr != nil {
				return mErr
			}
			localMeta.recordBump(rev)
		}
		return nil
	}); err != nil {
		return 0, 0, err
	}

	localID := database.LocalNodeID()
	localOps := make([]localRelayForwardOp, 0)
	for i := range toDisable {
		if toDisable[i].Enable && localID > 0 && toDisable[i].RelayNodeID == localID {
			localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{delTag: toDisable[i].InboundTag()})
		}
	}
	for i := range toRestore {
		toRestore[i].AutoDisabled = false
		if toRestore[i].Enable && localID > 0 && toRestore[i].RelayNodeID == localID {
			restoredCopy := toRestore[i]
			localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{upsert: &restoredCopy})
		}
	}
	s.syncBatchRelayChangesWithMeta(ctx, dirtyNodes, localOps, localMeta)

	BroadcastNodesAndForwardsIfConnected()
	return len(toDisable), len(toRestore), nil
}
