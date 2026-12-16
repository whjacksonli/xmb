package service

import (
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/web/service/outbound"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func (s *InboundService) AddXrayTrafficBatch(batchID string, traffics []*xray.Traffic, clients []*xray.ClientTraffic) (bool, bool, error) {
	if batchID == "" {
		return false, false, errors.New("Xray traffic batch has no ID")
	}
	return s.addTrafficWithMaintenance(func(tx *gorm.DB) (bool, error) {
		result := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.AssignmentColumns([]string{"batch_id"}),
			Where: clause.Where{Exprs: []clause.Expression{
				clause.Neq{Column: clause.Column{Table: clause.CurrentTable, Name: "batch_id"}, Value: batchID},
			}},
		}).Create(&model.XrayTrafficReceipt{ID: 1, BatchID: batchID})
		if result.Error != nil || result.RowsAffected == 0 {
			return false, result.Error
		}
		if err := s.accountInboundTraffic(tx, traffics, clients); err != nil {
			return false, err
		}
		return true, (&outbound.OutboundService{}).AddTrafficTx(tx, traffics)
	}, s.maintainTrafficLocked)
}

func (s *InboundService) AddAgentTrafficBatch(nodeID int, batchID string, traffics []*xray.Traffic, clients []*xray.ClientTraffic) (bool, bool, error) {
	if nodeID <= 0 {
		return false, false, errors.New("invalid agent node ID")
	}
	if batchID == "" {
		return false, false, errors.New("agent traffic batch has no ID")
	}
	movedTags := collectMovedInboundTags(traffics)
	movedEmails := collectMovedClientEmails(clients)
	receiptID := -nodeID
	return s.addTrafficWithMaintenance(func(tx *gorm.DB) (bool, error) {
		result := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.AssignmentColumns([]string{"batch_id"}),
			Where: clause.Where{Exprs: []clause.Expression{
				clause.Neq{Column: clause.Column{Table: clause.CurrentTable, Name: "batch_id"}, Value: batchID},
			}},
		}).Create(&model.XrayTrafficReceipt{ID: receiptID, BatchID: batchID})
		if result.Error != nil || result.RowsAffected == 0 {
			return false, result.Error
		}
		if err := s.addAgentInboundTraffic(tx, nodeID, traffics); err != nil {
			return false, err
		}
		return true, s.addClientTraffic(tx, clients)
	}, func() (bool, bool, error) {
		return s.maintainScopedAgentTrafficLocked(nodeID, movedTags, movedEmails)
	})
}

func collectMovedInboundTags(traffics []*xray.Traffic) []string {
	if len(traffics) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(traffics))
	out := make([]string, 0, len(traffics))
	for _, tr := range traffics {
		if tr == nil || !tr.IsInbound || tr.Tag == "" || (tr.Up <= 0 && tr.Down <= 0) {
			continue
		}
		if _, ok := seen[tr.Tag]; !ok {
			seen[tr.Tag] = struct{}{}
			out = append(out, tr.Tag)
		}
	}
	return out
}

func collectMovedClientEmails(clients []*xray.ClientTraffic) []string {
	if len(clients) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(clients))
	out := make([]string, 0, len(clients))
	for _, ct := range clients {
		if ct == nil || ct.Email == "" || (ct.Up <= 0 && ct.Down <= 0) {
			continue
		}
		if _, ok := seen[ct.Email]; !ok {
			seen[ct.Email] = struct{}{}
			out = append(out, ct.Email)
		}
	}
	return out
}
