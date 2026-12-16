package service

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
)

func ShouldSuspendNodeByQuota(n *model.Node) bool {
	if n == nil || !n.Enable || n.IsExternal() {
		return false
	}
	if normalizeQuotaAction(n.QuotaAction) != "disable" {
		return false
	}
	if n.QuotaBytes <= 0 {
		return false
	}
	return n.PeriodTrafficUsed() >= n.QuotaBytes
}

func IsNodeQuotaSuspended(nodeID int) bool {
	db := database.GetDB()
	if db == nil {
		return false
	}
	if nodeID <= 0 {
		nodeID = database.LocalNodeID()
	}
	if nodeID <= 0 {
		return false
	}
	var row model.Node
	if err := db.Select("quota_exceeded").Where("id = ?", nodeID).First(&row).Error; err != nil {
		return false
	}
	return row.QuotaExceeded
}

func currentQuotaCycleStart(now time.Time, resetDay int) time.Time {
	day := normalizeQuotaResetDay(resetDay)
	if now.Day() >= day {
		return time.Date(now.Year(), now.Month(), day, 0, 0, 0, 0, now.Location())
	}
	return time.Date(now.Year(), now.Month()-1, day, 0, 0, 0, 0, now.Location())
}

func shouldResetNodePeriod(n *model.Node, now time.Time) bool {
	if n == nil || n.IsExternal() {
		return false
	}
	day := normalizeQuotaResetDay(n.QuotaResetDay)
	cycleStartSec := currentQuotaCycleStart(now, day).Unix()
	if n.PeriodStart > 0 {
		return n.PeriodStart < cycleStartSec
	}
	return now.Day() == day
}

func (s *NodeService) applyNodeQuotaStateChange(ctx context.Context, n model.Node) {
	if n.IsLocal() {
		xraySvc := &XrayService{}
		if xraySvc.IsXrayRunning() {
			if err := xraySvc.RestartXray(false); err != nil {
				logger.Warning("restart local xray on quota state change failed:", err)
				xraySvc.SetToNeedRestart()
			}
		} else {
			xraySvc.SetToNeedRestart()
		}
		go (&ForwardService{}).ProbeLocalRelayForwards(context.Background())
		return
	}
	if !n.Enable {
		return
	}
	hub := agenthub.GetGlobal()
	if hub != nil && hub.IsOnline(n.Id) {
		if err := s.SyncAgentNode(ctx, n.Id); err != nil {
			logger.Warningf("sync agent node %d on quota state change failed: %v", n.Id, err)
		}
	}
}

func (s *NodeService) ReconcileNodeQuotas(ctx context.Context) (int, int, error) {
	db := database.GetDB()
	if db == nil {
		return 0, 0, nil
	}
	var nodes []model.Node
	if err := db.Order("id asc").Find(&nodes).Error; err != nil {
		return 0, 0, err
	}

	var toSuspend []model.Node
	var toRestore []model.Node
	for i := range nodes {
		n := nodes[i]
		wantSuspended := ShouldSuspendNodeByQuota(&n)
		if wantSuspended && !n.QuotaExceeded {
			toSuspend = append(toSuspend, n)
		} else if !wantSuspended && n.QuotaExceeded {
			toRestore = append(toRestore, n)
		}
	}

	if len(toSuspend) == 0 && len(toRestore) == 0 {
		BroadcastAlertsIfConnected()
		return 0, 0, nil
	}

	if err := db.Transaction(func(tx *gorm.DB) error {
		for _, n := range toSuspend {
			if err := tx.Model(&model.Node{}).Where("id = ?", n.Id).Update("quota_exceeded", true).Error; err != nil {
				return err
			}
			if !n.IsLocal() {
				if err := s.MarkNodeDirtyTx(tx, n.Id); err != nil {
					return err
				}
			}
		}
		for _, n := range toRestore {
			if err := tx.Model(&model.Node{}).Where("id = ?", n.Id).Update("quota_exceeded", false).Error; err != nil {
				return err
			}
			if !n.IsLocal() {
				if err := s.MarkNodeDirtyTx(tx, n.Id); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return 0, 0, err
	}

	for _, n := range toSuspend {
		s.applyNodeQuotaStateChange(ctx, n)
	}
	for _, n := range toRestore {
		s.applyNodeQuotaStateChange(ctx, n)
	}

	s.BroadcastNodesIfConnected()
	(&ForwardService{}).BroadcastForwardsIfConnected()
	return len(toSuspend), len(toRestore), nil
}

func (s *NodeService) ResetDueNodePeriods(ctx context.Context, now time.Time) (int, int, error) {
	db := database.GetDB()
	if db == nil {
		return 0, 0, nil
	}
	var nodes []model.Node
	if err := db.Order("id asc").Find(&nodes).Error; err != nil {
		return 0, 0, err
	}

	var due []model.Node
	var toRestore []model.Node
	for i := range nodes {
		n := nodes[i]
		if shouldResetNodePeriod(&n, now) {
			due = append(due, n)
			if n.QuotaExceeded {
				toRestore = append(toRestore, n)
			}
		}
	}
	if len(due) == 0 {
		return 0, 0, nil
	}

	nowSec := now.Unix()
	if err := db.Transaction(func(tx *gorm.DB) error {
		ids := make([]int, 0, len(due))
		for _, n := range due {
			ids = append(ids, n.Id)
		}
		if err := tx.Model(&model.Node{}).Where("id IN ?", ids).Updates(map[string]any{
			"period_up":      0,
			"period_down":    0,
			"period_start":   nowSec,
			"quota_exceeded": false,
		}).Error; err != nil {
			return err
		}
		for _, n := range toRestore {
			if !n.IsLocal() {
				if err := s.MarkNodeDirtyTx(tx, n.Id); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return 0, 0, err
	}

	for _, n := range toRestore {
		s.applyNodeQuotaStateChange(ctx, n)
	}

	s.BroadcastNodesIfConnected()
	if len(toRestore) > 0 {
		(&ForwardService{}).BroadcastForwardsIfConnected()
	}
	return len(due), len(toRestore), nil
}

func (s *NodeService) ResetNodePeriodTraffic(ctx context.Context, nodeID int) (*model.Node, error) {
	db := database.GetDB()
	var existing model.Node
	if err := db.Where("id = ?", nodeID).First(&existing).Error; err != nil {
		return nil, err
	}
	if existing.IsExternal() {
		return nil, common.NewError("自定义前置机不统计周期流量")
	}
	wasExceeded := existing.QuotaExceeded
	nowSec := time.Now().Unix()
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
			"period_up":      0,
			"period_down":    0,
			"period_start":   nowSec,
			"quota_exceeded": false,
		}).Error; err != nil {
			return err
		}
		if wasExceeded && !existing.IsLocal() {
			return s.MarkNodeDirtyTx(tx, nodeID)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if wasExceeded {
		s.applyNodeQuotaStateChange(ctx, existing)
		(&ForwardService{}).BroadcastForwardsIfConnected()
	}

	updated, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if updated.InboundTags == nil {
		updated.InboundTags = []string{}
	}
	s.BroadcastNodesIfConnected()
	return updated, nil
}
