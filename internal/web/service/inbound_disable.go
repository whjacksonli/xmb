package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"

	"gorm.io/gorm"
)

type agentClientDropAction struct {
	nodeID         int
	configRev      int64
	tag            string
	inboundEnabled bool
	emails         []string
}

func (s *InboundService) disableInvalidInboundsWithActions(tx *gorm.DB) (bool, int64, []int, error) {
	return s.disableInvalidInboundsScopedWithActions(tx, 0, nil, false)
}

func (s *InboundService) disableInvalidInboundsScopedWithActions(tx *gorm.DB, scopeNodeID int, scopeTags []string, scoped bool) (bool, int64, []int, error) {
	if scoped && len(scopeTags) == 0 {
		return false, 0, nil, nil
	}
	now := time.Now().Unix() * 1000
	needRestart := false

	if !scoped || scopeNodeID <= 0 || scopeNodeID == database.LocalNodeID() {
		if p != nil {
			var tags []string
			lq := whereLocalInbound(tx.Table("inbounds").Select("inbounds.tag"), "node_id").
				Where("((total > 0 and up + down >= total) or (expiry_time > 0 and expiry_time <= ?)) and enable = ?", now, true)
			if scoped {
				lq = lq.Where("tag IN ?", scopeTags)
			}
			err := lq.Scan(&tags).Error
			if err != nil {
				return false, 0, nil, err
			}
			_ = s.xrayApi.Init(p.GetAPIPort())
			for _, tag := range tags {
				err1 := s.xrayApi.DelInbound(tag)
				if err1 == nil {
					logger.Debug("Inbound disabled by api:", tag)
				} else {
					logger.Debug("Error in disabling inbound by api:", err1)
					needRestart = true
				}
			}
			s.xrayApi.Close()
		}
	}

	var count int64
	if !scoped || scopeNodeID <= 0 || scopeNodeID == database.LocalNodeID() {
		luq := whereLocalInbound(tx.Model(model.Inbound{}), "node_id").
			Where("((total > 0 and up + down >= total) or (expiry_time > 0 and expiry_time <= ?)) and enable = ?", now, true)
		if scoped {
			luq = luq.Where("tag IN ?", scopeTags)
		}
		result := luq.Update("enable", false)
		if result.Error != nil {
			return needRestart, 0, nil, result.Error
		}
		count = result.RowsAffected
	}

	type agentInboundRow struct {
		ID     int `gorm:"column:id"`
		NodeID int `gorm:"column:node_id"`
	}
	var agentRows []agentInboundRow
	aq := tx.Table("inbounds").
		Select("inbounds.id AS id, inbounds.node_id AS node_id").
		Joins("JOIN nodes ON nodes.id = inbounds.node_id").
		Where("((inbounds.total > 0 and inbounds.up + inbounds.down >= inbounds.total) or (inbounds.expiry_time > 0 and inbounds.expiry_time <= ?)) and inbounds.enable = ? and nodes.mode <> ? and (nodes.mode = ? or nodes.agent_token_hash <> '')", now, true, "local", "agent")
	if scoped {
		if scopeNodeID > 0 {
			aq = aq.Where("inbounds.node_id = ?", scopeNodeID)
		}
		aq = aq.Where("inbounds.tag IN ?", scopeTags)
	}
	err := aq.Scan(&agentRows).Error
	if err != nil {
		return needRestart, count, nil, err
	}
	if len(agentRows) == 0 {
		return needRestart, count, nil, nil
	}

	agentInboundIDs := make([]int, 0, len(agentRows))
	dirtyNodeSet := make(map[int]struct{}, len(agentRows))
	for _, r := range agentRows {
		agentInboundIDs = append(agentInboundIDs, r.ID)
		dirtyNodeSet[r.NodeID] = struct{}{}
	}
	slices.Sort(agentInboundIDs)
	agentRes := tx.Model(model.Inbound{}).
		Where("id IN ? AND enable = ?", agentInboundIDs, true).
		Update("enable", false)
	if agentRes.Error != nil {
		return needRestart, count, nil, agentRes.Error
	}
	count += agentRes.RowsAffected

	disabledNodes := slices.Sorted(maps.Keys(dirtyNodeSet))
	nodeSvc := NodeService{}
	for _, nodeID := range disabledNodes {
		if err := nodeSvc.MarkNodeDirtyTx(tx, nodeID); err != nil {
			return needRestart, count, nil, err
		}
	}
	return needRestart, count, disabledNodes, nil
}

const quotaDisabledInboundCond = `enable = ? AND total > 0 AND up + down >= total AND (expiry_time <= 0 OR expiry_time > ?)`

func quotaDisabledInboundIDs(db *gorm.DB, nowMs int64) ([]int, error) {
	var ids []int
	err := whereLocalInbound(db.Model(&model.Inbound{}).Where("user_id > ?", 0), "node_id").
		Where(quotaDisabledInboundCond, false, nowMs).Pluck("id", &ids).Error
	return ids, err
}

func quotaDisabledInbound(db *gorm.DB, id int, nowMs int64) (bool, error) {
	var count int64
	err := whereLocalInbound(db.Model(&model.Inbound{}).Where("id = ?", id), "node_id").
		Where(quotaDisabledInboundCond, false, nowMs).Count(&count).Error
	return count > 0, err
}

// The lifecycle job stamps a disabled record at/after its deadline; a manual
// disable of a live client predates it. Judge copies before renew zeroes usage.
func lifecycleDisabledEmails(tx *gorm.DB, rows []xray.ClientTraffic) (map[string]struct{}, error) {
	emails := make([]string, 0, len(rows))
	for _, row := range rows {
		emails = append(emails, row.Email)
	}
	records := map[string]*model.ClientRecord{}
	for _, batch := range chunkStrings(emails, sqlInChunk) {
		var page []model.ClientRecord
		if err := tx.Where("email IN ?", batch).Find(&page).Error; err != nil {
			return nil, err
		}
		for i := range page {
			records[page[i].Email] = &page[i]
		}
	}
	overlayGlobalTrafficValues(tx, rows)
	disabled := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		record := records[row.Email]
		if record != nil && record.ManualDisabled {
			continue
		}
		depleted := row.Total > 0 && row.Up+row.Down >= row.Total
		expired := record != nil && row.ExpiryTime > 0 && record.UpdatedAt >= row.ExpiryTime/1000*1000
		if depleted || expired {
			disabled[row.Email] = struct{}{}
		}
	}
	return disabled, nil
}

// depletedClientsCond matches clients that exhausted their quota or expired.
// Besides the local counters it also trips on the cross-panel usage a master
// pushed into client_global_traffics — that's what lets a node cut a client
// whose combined usage exceeds the quota even though the local share doesn't
// (placeholders: now).
const depletedClientsCond = `((total > 0 AND up + down >= total)
	OR (expiry_time > 0 AND expiry_time <= ?)
	OR (total > 0 AND EXISTS (
		SELECT 1 FROM client_global_traffics g
		WHERE g.email = client_traffics.email AND g.up + g.down >= client_traffics.total
	)))`

// depletedClientsCondLocal is depletedClientsCond without the cross-panel
// client_global_traffics check. The EXISTS branch is a correlated subquery that
// turns every traffic poll into a full client_traffics scan; on a panel no
// master pushes to (the common case) client_global_traffics is empty, so the
// branch can never match and is pure CPU cost (#5392).
const depletedClientsCondLocal = `((total > 0 AND up + down >= total)
	OR (expiry_time > 0 AND expiry_time <= ?))`

// depletedCond returns the local-only predicate unless this panel actually
// holds global-traffic rows, in which case the cross-panel EXISTS check is
// needed to enforce combined quota. Both variants take the same single
// expiry_time placeholder, so callers pass identical args either way.
func depletedCond(tx *gorm.DB) string {
	if hasGlobalTraffic(tx) {
		return depletedClientsCond
	}
	return depletedClientsCondLocal
}

func (s *InboundService) disableInvalidClients(tx *gorm.DB) (bool, int64, error) {
	needRestart, count, drops, err := s.disableInvalidClientsWithActions(tx)
	if err == nil && len(drops) > 0 {
		s.enqueueAgentClientDrops(drops)
	}
	return needRestart, count, err
}

func (s *InboundService) disableInvalidClientsWithActions(tx *gorm.DB) (bool, int64, []agentClientDropAction, error) {
	return s.disableInvalidClientsScopedWithActions(tx, nil, false)
}

func (s *InboundService) disableInvalidClientsScopedWithActions(tx *gorm.DB, scopeEmails []string, scoped bool) (bool, int64, []agentClientDropAction, error) {
	if scoped && len(scopeEmails) == 0 {
		return false, 0, nil, nil
	}
	now := time.Now().Unix() * 1000
	needRestart := false
	cond := depletedCond(tx)

	var depletedRows []xray.ClientTraffic
	var err error
	if scoped {
		for _, batch := range chunkStrings(scopeEmails, sqlInChunk) {
			var page []xray.ClientTraffic
			if err := tx.Model(xray.ClientTraffic{}).
				Where("email IN ? AND "+cond+" AND enable = ?", batch, now, true).
				Find(&page).Error; err != nil {
				return false, 0, nil, err
			}
			depletedRows = append(depletedRows, page...)
		}
	} else {
		err := tx.Model(xray.ClientTraffic{}).
			Where(cond+" AND enable = ?", now, true).
			Find(&depletedRows).Error
		if err != nil {
			return false, 0, nil, err
		}
	}
	if len(depletedRows) == 0 {
		return false, 0, nil, nil
	}

	depletedEmails := make([]string, 0, len(depletedRows))
	for i := range depletedRows {
		if depletedRows[i].Email == "" {
			continue
		}
		depletedEmails = append(depletedEmails, depletedRows[i].Email)
	}

	type target struct {
		InboundID int  `gorm:"column:inbound_id"`
		NodeID    *int `gorm:"column:node_id"`
		Tag       string
		Email     string
	}
	var targets []target
	if len(depletedEmails) > 0 {
		err = tx.Raw(`
			SELECT inbounds.id AS inbound_id, inbounds.node_id AS node_id,
			       inbounds.tag AS tag, clients.email AS email
			FROM clients
			JOIN client_inbounds ON client_inbounds.client_id = clients.id
			JOIN inbounds        ON inbounds.id = client_inbounds.inbound_id
			WHERE clients.email IN ?
		`, depletedEmails).Scan(&targets).Error
		if err != nil {
			return false, 0, nil, err
		}
	}

	var localTargets []target
	localByInbound := make(map[int]map[string]struct{})
	remoteByInbound := make(map[int][]target)
	remoteNodeIDSet := make(map[int]struct{})
	for _, t := range targets {
		if isLocalInboundNode(t.NodeID) {
			localTargets = append(localTargets, t)
			if localByInbound[t.InboundID] == nil {
				localByInbound[t.InboundID] = make(map[string]struct{})
			}
			localByInbound[t.InboundID][t.Email] = struct{}{}
		} else {
			remoteByInbound[t.InboundID] = append(remoteByInbound[t.InboundID], t)
			remoteNodeIDSet[*t.NodeID] = struct{}{}
		}
	}

	if p != nil && len(localTargets) > 0 {
		_ = s.xrayApi.Init(p.GetAPIPort())
		for _, t := range localTargets {
			err1 := s.xrayApi.RemoveUser(t.Tag, t.Email)
			if err1 == nil {
				logger.Debug("Client disabled by api:", t.Email)
			} else if strings.Contains(err1.Error(), fmt.Sprintf("User %s not found.", t.Email)) {
				logger.Debug("User is already disabled. Nothing to do more...")
			} else {
				logger.Debug("Error in disabling client by api:", err1)
				needRestart = true
			}
		}
		s.xrayApi.Close()
	}

	for inboundID, emails := range localByInbound {
		if _, _, mErr := s.markClientsDisabledInSettings(tx, inboundID, emails); mErr != nil {
			logger.Warning("disableInvalidClients: settings.JSON sync failed for inbound", inboundID, ":", mErr)
		}
	}

	ids := make([]int, 0, len(depletedRows))
	for i := range depletedRows {
		ids = append(ids, depletedRows[i].Id)
	}
	slices.Sort(ids)
	var count int64
	for _, batch := range chunkInts(ids, sqlInChunk) {
		result := tx.Model(xray.ClientTraffic{}).
			Where("id IN ? AND enable = ?", batch, true).
			Update("enable", false)
		if result.Error != nil {
			return needRestart, count, nil, result.Error
		}
		count += result.RowsAffected
	}

	if len(depletedEmails) > 0 {
		if err := tx.Model(&model.ClientRecord{}).
			Where("email IN ?", depletedEmails).
			Updates(map[string]any{"enable": false, "updated_at": now}).Error; err != nil {
			logger.Warning("disableInvalidClients update clients.enable:", err)
		}
	}

	agentNodeMap := make(map[int]bool, len(remoteNodeIDSet))
	if len(remoteNodeIDSet) > 0 {
		nodeIDs := slices.Sorted(maps.Keys(remoteNodeIDSet))
		var nodes []model.Node
		if nErr := tx.Select("id", "mode", "agent_token_hash").Where("id IN ?", nodeIDs).Find(&nodes).Error; nErr == nil {
			for i := range nodes {
				if nodes[i].IsAgent() {
					agentNodeMap[nodes[i].Id] = true
				}
			}
		}
	}

	var agentDrops []agentClientDropAction
	dirtyAgentNodes := make(map[int]struct{})
	for _, inboundID := range slices.Sorted(maps.Keys(remoteByInbound)) {
		group := remoteByInbound[inboundID]
		emails := make(map[string]struct{}, len(group))
		var nodeID int
		for _, t := range group {
			emails[t.Email] = struct{}{}
			if t.NodeID != nil {
				nodeID = *t.NodeID
			}
		}
		if nodeID > 0 && agentNodeMap[nodeID] {
			_, updatedIb, mErr := s.markClientsDisabledInSettings(tx, inboundID, emails)
			if mErr != nil {
				logger.Warning("disableInvalidClients: settings.JSON sync failed for agent inbound", inboundID, ":", mErr)
				continue
			}
			dirtyAgentNodes[nodeID] = struct{}{}
			if updatedIb != nil {
				agentDrops = append(agentDrops, agentClientDropAction{
					nodeID:         nodeID,
					tag:            updatedIb.Tag,
					inboundEnabled: updatedIb.Enable,
					emails:         slices.Sorted(maps.Keys(emails)),
				})
			}
			continue
		}
		if pushErr := s.disableRemoteClients(tx, inboundID, emails); pushErr != nil {
			logger.Warning("disableInvalidClients: push to remote failed for inbound", inboundID, ":", pushErr)
			needRestart = true
		}
	}

	nodeSvc := NodeService{}
	dirtyIDs := slices.Sorted(maps.Keys(dirtyAgentNodes))
	for _, nodeID := range dirtyIDs {
		if mErr := nodeSvc.MarkNodeDirtyTx(tx, nodeID); mErr != nil {
			return needRestart, count, nil, mErr
		}
	}
	if len(dirtyIDs) > 0 && len(agentDrops) > 0 {
		var revRows []model.Node
		if rErr := tx.Select("id", "config_rev").Where("id IN ?", dirtyIDs).Find(&revRows).Error; rErr == nil {
			revMap := make(map[int]int64, len(revRows))
			for _, r := range revRows {
				revMap[r.Id] = r.ConfigRev
			}
			for i := range agentDrops {
				agentDrops[i].configRev = revMap[agentDrops[i].nodeID]
			}
		}
	}

	return needRestart, count, agentDrops, nil
}

func (s *InboundService) markClientEnabledInSettings(tx *gorm.DB, inboundID int, email string) error {
	var inbound model.Inbound
	if err := tx.First(&inbound, inboundID).Error; err != nil {
		return err
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(inbound.Settings), &settings); err != nil {
		return err
	}
	clients, _ := settings["clients"].([]any)
	changed := false
	for _, raw := range clients {
		client, ok := raw.(map[string]any)
		if !ok || client["email"] != email || client["enable"] == true {
			continue
		}
		client["enable"] = true
		client["updated_at"] = time.Now().UnixMilli()
		changed = true
	}
	if !changed {
		return nil
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return tx.Model(&model.Inbound{}).Where("id = ?", inboundID).Update("settings", string(data)).Error
}

// markClientsDisabledInSettings flips client.enable=false in the inbound's
// stored settings JSON for the given emails and returns both the pre and
// post snapshots so a caller pushing to a remote node has the diff to hand.
func (s *InboundService) markClientsDisabledInSettings(tx *gorm.DB, inboundID int, emails map[string]struct{}) (oldIb, newIb *model.Inbound, err error) {
	var ib model.Inbound
	if err := tx.Model(&model.Inbound{}).Where("id = ?", inboundID).First(&ib).Error; err != nil {
		return nil, nil, err
	}
	snapshot := ib

	settings := map[string]any{}
	if err := json.Unmarshal([]byte(ib.Settings), &settings); err != nil {
		return nil, nil, err
	}
	clients, _ := settings["clients"].([]any)
	now := time.Now().Unix() * 1000
	mutated := false
	for i := range clients {
		entry, ok := clients[i].(map[string]any)
		if !ok {
			continue
		}
		email, _ := entry["email"].(string)
		if _, hit := emails[email]; !hit {
			continue
		}
		if cur, _ := entry["enable"].(bool); !cur {
			continue
		}
		entry["enable"] = false
		entry["updated_at"] = now
		clients[i] = entry
		mutated = true
	}
	if !mutated {
		return &snapshot, &ib, nil
	}
	settings["clients"] = clients
	bs, marshalErr := json.MarshalIndent(settings, "", "  ")
	if marshalErr != nil {
		return nil, nil, marshalErr
	}
	ib.Settings = string(bs)
	if err := tx.Model(&model.Inbound{}).Where("id = ?", inboundID).
		Update("settings", ib.Settings).Error; err != nil {
		return nil, nil, err
	}
	return &snapshot, &ib, nil
}

// disableRemoteClients flips the clients off in the inbound's stored settings
// and pushes the updated inbound to its node, which applies it to its own
// running Xray. That push is the whole reconcile — restarting the node's Xray
// afterwards would drop every live connection on the node for nothing (#5740).
func (s *InboundService) disableRemoteClients(tx *gorm.DB, inboundID int, emails map[string]struct{}) error {
	oldSnapshot, ib, err := s.markClientsDisabledInSettings(tx, inboundID, emails)
	if err != nil {
		return err
	}

	rt, err := s.runtimeFor(ib)
	if err != nil {
		return err
	}
	if err := rt.UpdateInbound(context.Background(), oldSnapshot, ib); err != nil {
		return err
	}
	return nil
}
