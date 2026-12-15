package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/web/agenthub"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *InboundService) AddTraffic(inboundTraffics []*xray.Traffic, clientTraffics []*xray.ClientTraffic) (bool, bool, error) {
	return s.addTrafficWithMaintenance(func(tx *gorm.DB) (bool, error) {
		return true, s.accountInboundTraffic(tx, inboundTraffics, clientTraffics)
	}, s.maintainTrafficLocked)
}

func (s *InboundService) MaintainTrafficLifecycle() (needRestart bool, clientsDisabled bool, err error) {
	err = submitTrafficWriteBackground(func() error {
		var inner error
		needRestart, clientsDisabled, inner = s.maintainTrafficLocked()
		return inner
	})
	return
}

func (s *InboundService) addTraffic(account func(*gorm.DB) error) (needRestart bool, clientsDisabled bool, err error) {
	return s.addTrafficWithMaintenance(func(tx *gorm.DB) (bool, error) {
		return true, account(tx)
	}, s.maintainTrafficLocked)
}

func (s *InboundService) addTrafficWithMaintenance(account func(*gorm.DB) (bool, error), maintain func() (bool, bool, error)) (needRestart bool, clientsDisabled bool, err error) {
	committed := false
	applied := false
	err = submitTrafficWriteBackground(func() error {
		if err := database.GetDB().Transaction(func(tx *gorm.DB) error {
			var txErr error
			applied, txErr = account(tx)
			return txErr
		}); err != nil {
			return err
		}
		committed = true
		if !applied || maintain == nil {
			return nil
		}
		var inner error
		needRestart, clientsDisabled, inner = maintain()
		return inner
	})
	if err != nil && committed {
		logger.Warning("traffic lifecycle maintenance failed after traffic commit:", err)
		err = nil
	}
	return
}

func (s *InboundService) accountInboundTraffic(tx *gorm.DB, inboundTraffics []*xray.Traffic, clientTraffics []*xray.ClientTraffic) error {
	if err := s.addInboundTraffic(tx, inboundTraffics); err != nil {
		return err
	}
	if err := s.addForwardAndNodePeriodTraffic(tx, database.LocalNodeID(), inboundTraffics); err != nil {
		return err
	}
	return s.addClientTraffic(tx, clientTraffics)
}

func (s *InboundService) maintainTrafficLocked() (bool, bool, error) {
	return s.maintainTrafficWithScopeLocked(0, nil, nil, false)
}

func (s *InboundService) maintainScopedAgentTrafficLocked(nodeID int, tags []string, emails []string) (bool, bool, error) {
	if len(tags) == 0 && len(emails) == 0 {
		return false, false, nil
	}
	return s.maintainTrafficWithScopeLocked(nodeID, tags, emails, true)
}

func (s *InboundService) maintainTrafficWithScopeLocked(scopeNodeID int, scopeTags []string, scopeEmails []string, scoped bool) (bool, bool, error) {
	var (
		needRestart          bool
		disabledClientsCount int64
		renewedAgentNodes    []int
		agentClientDrops     []agentClientDropAction
		disabledAgentNodes   []int
	)
	err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		var err error
		needRestart0, count, renewNodes, err := s.autoRenewClientsScopedWithActions(tx, scopeEmails, scoped)
		if err != nil {
			return fmt.Errorf("renew clients: %w", err)
		}
		renewedAgentNodes = renewNodes
		if count > 0 {
			logger.Debugf("%v clients renewed", count)
		}

		needRestart1, count, drops, err := s.disableInvalidClientsScopedWithActions(tx, scopeEmails, scoped)
		if err != nil {
			return fmt.Errorf("disable invalid clients: %w", err)
		}
		agentClientDrops = drops
		if count > 0 {
			logger.Debugf("%v clients disabled", count)
			disabledClientsCount = count
		}

		needRestart2, count, disabledNodes, err := s.disableInvalidInboundsScopedWithActions(tx, scopeNodeID, scopeTags, scoped)
		if err != nil {
			return fmt.Errorf("disable invalid inbounds: %w", err)
		}
		disabledAgentNodes = disabledNodes
		if count > 0 {
			logger.Debugf("%v inbounds disabled", count)
		}

		needRestart = needRestart0 || needRestart1 || needRestart2
		return nil
	})
	if err != nil {
		return false, false, err
	}
	if len(agentClientDrops) > 0 {
		s.enqueueAgentClientDrops(agentClientDrops)
	}
	if hub := agenthub.GetGlobal(); hub != nil {
		for _, nodeID := range renewedAgentNodes {
			if hub.IsOnline(nodeID) {
				hub.TriggerSync(nodeID)
			}
		}
		for _, nodeID := range disabledAgentNodes {
			if hub.IsOnline(nodeID) {
				hub.TriggerSync(nodeID)
			}
		}
	}
	return needRestart, disabledClientsCount > 0, nil
}

func (s *InboundService) addInboundTraffic(tx *gorm.DB, traffics []*xray.Traffic) error {
	if len(traffics) == 0 {
		return nil
	}

	var err error

	for _, traffic := range traffics {
		if traffic.IsInbound {
			err = whereLocalInbound(tx.Model(&model.Inbound{}), "node_id").Where("tag = ?", traffic.Tag).
				Updates(map[string]any{
					"up":   gorm.Expr(database.ClampedAddExpr("up"), traffic.Up),
					"down": gorm.Expr(database.ClampedAddExpr("down"), traffic.Down),
				}).Error
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *InboundService) addAgentInboundTraffic(tx *gorm.DB, nodeID int, traffics []*xray.Traffic) error {
	if len(traffics) == 0 || nodeID <= 0 {
		return nil
	}
	for _, traffic := range traffics {
		if traffic == nil || !traffic.IsInbound {
			continue
		}
		err := tx.Model(&model.Inbound{}).Where("tag = ? AND node_id = ?", traffic.Tag, nodeID).
			Updates(map[string]any{
				"up":   gorm.Expr(database.ClampedAddExpr("up"), traffic.Up),
				"down": gorm.Expr(database.ClampedAddExpr("down"), traffic.Down),
			}).Error
		if err != nil {
			return err
		}
	}
	return s.addForwardAndNodePeriodTraffic(tx, nodeID, traffics)
}

func (s *InboundService) addForwardAndNodePeriodTraffic(tx *gorm.DB, nodeID int, traffics []*xray.Traffic) error {
	if len(traffics) == 0 {
		return nil
	}
	var periodUp, periodDown int64
	for _, tr := range traffics {
		if tr == nil || (tr.Up <= 0 && tr.Down <= 0) {
			continue
		}
		if tr.IsInbound {
			if fwdID, ok := parseForwardIDFromTag(tr.Tag); ok {
				fq := tx.Model(&model.Forward{}).Where("id = ?", fwdID)
				if nodeID > 0 {
					fq = fq.Where("relay_node_id = ?", nodeID)
				}
				if err := fq.Updates(map[string]any{
					"up":   gorm.Expr(database.ClampedAddExpr("up"), max(int64(0), tr.Up)),
					"down": gorm.Expr(database.ClampedAddExpr("down"), max(int64(0), tr.Down)),
				}).Error; err != nil {
					return err
				}
			}
		}
		if tr.Tag == "api" || tr.Tag == "blocked" || tr.Tag == PanelEgressInboundTag {
			continue
		}
		if tr.IsInbound || tr.IsOutbound {
			if tr.Up > 0 {
				periodUp += tr.Up
			}
			if tr.Down > 0 {
				periodDown += tr.Down
			}
		}
	}
	if nodeID > 0 && (periodUp > 0 || periodDown > 0) {
		nowSec := time.Now().Unix()
		if err := tx.Model(&model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
			"period_up":    gorm.Expr(database.ClampedAddExpr("period_up"), periodUp),
			"period_down":  gorm.Expr(database.ClampedAddExpr("period_down"), periodDown),
			"period_start": gorm.Expr("CASE WHEN COALESCE(period_start, 0) <= 0 THEN ? ELSE period_start END", nowSec),
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *InboundService) addClientTraffic(tx *gorm.DB, traffics []*xray.ClientTraffic) (err error) {
	if len(traffics) == 0 {
		return nil
	}

	emails := make([]string, 0, len(traffics))
	for _, traffic := range traffics {
		emails = append(emails, traffic.Email)
	}
	dbClientTraffics := make([]*xray.ClientTraffic, 0, len(traffics))
	// Match purely by email. client_traffics is email-keyed (one shared row per
	// email regardless of how many inbounds the client is attached to), and these
	// emails come from the local xray's report, so they always belong to a client
	// attached to a local inbound. The old `inbound_id NOT IN (node inbounds)`
	// filter dropped the local traffic of a client attached to both a node and the
	// mother inbound whenever the node inbound happened to be attached first — its
	// shared row then carried the node inbound's id (AddClientStat uses OnConflict
	// DoNothing and never refreshes it), so the local poll skipped it entirely.
	for _, batch := range chunkStrings(emails, sqlInChunk) {
		var page []*xray.ClientTraffic
		if err = tx.Model(xray.ClientTraffic{}).Where("email IN ?", batch).Find(&page).Error; err != nil {
			return err
		}
		dbClientTraffics = append(dbClientTraffics, page...)
	}
	slices.SortFunc(dbClientTraffics, func(a, b *xray.ClientTraffic) int { return cmp.Compare(a.Id, b.Id) })

	// Avoid empty slice error
	if len(dbClientTraffics) == 0 {
		return nil
	}

	dbClientTraffics, convertedExpiryByEmail, err := s.adjustTraffics(tx, dbClientTraffics)
	if err != nil {
		return err
	}

	// Index by email for O(N) merge.
	trafficByEmail := make(map[string]*xray.ClientTraffic, len(traffics))
	for i := range traffics {
		if traffics[i] != nil {
			trafficByEmail[traffics[i].Email] = traffics[i]
		}
	}
	now := time.Now().UnixMilli()
	// Use atomic per-row UPDATE instead of read-modify-write Save. tx.Save
	// issues UPDATEs in slice order, which varies between concurrent callers;
	// on PostgreSQL two transactions locking the same rows in opposite order
	// deadlock. An atomic "SET up = up + ?" never holds a row lock across a
	// subsequent lock acquisition, so concurrent writers cannot deadlock.
	for _, ct := range dbClientTraffics {
		t, ok := trafficByEmail[ct.Email]
		if !ok || (t.Up == 0 && t.Down == 0) {
			continue
		}
		if err = tx.Exec(
			fmt.Sprintf(
				`UPDATE client_traffics SET up = %s, down = %s, last_online = %s WHERE email = ?`,
				database.ClampedAddExpr("up"),
				database.ClampedAddExpr("down"),
				database.GreatestExpr("last_online", "?"),
			),
			t.Up, t.Down, now, ct.Email,
		).Error; err != nil {
			logger.Warning("AddClientTraffic update data ", err)
			return err
		}
	}

	// adjustTraffics converts delayed-start rows (negative ExpiryTime → absolute
	// deadline) in-memory. Persist that conversion now since the traffic UPDATE
	// above only touches up/down/last_online. Only converted emails are written:
	// updating every polled row issued one no-op UPDATE per active client per
	// poll. Sorted order keeps concurrent writers lock-compatible on Postgres.
	for _, email := range slices.Sorted(maps.Keys(convertedExpiryByEmail)) {
		if err = tx.Exec(
			`UPDATE client_traffics SET expiry_time = ? WHERE email = ? AND expiry_time < 0`,
			convertedExpiryByEmail[email], email,
		).Error; err != nil {
			logger.Warning("AddClientTraffic update expiry_time ", err)
			return err
		}
	}

	return nil
}

func (s *InboundService) adjustTraffics(tx *gorm.DB, dbClientTraffics []*xray.ClientTraffic) ([]*xray.ClientTraffic, map[string]int64, error) {
	now := time.Now().UnixMilli()

	// "Start After First Use" stores a negative expiry (the duration). On the
	// first traffic tick it becomes an absolute deadline of now+duration. Compute
	// it once per email so every inbound the client is attached to lands on the
	// same value (recomputing per inbound would skip all but the first one).
	newExpiryByEmail := make(map[string]int64, len(dbClientTraffics))
	for traffic_index := range dbClientTraffics {
		if dbClientTraffics[traffic_index].ExpiryTime < 0 {
			newExpiryByEmail[dbClientTraffics[traffic_index].Email] = now - dbClientTraffics[traffic_index].ExpiryTime
		}
	}
	if len(newExpiryByEmail) == 0 {
		return dbClientTraffics, nil, nil
	}

	delayedEmails := make([]string, 0, len(newExpiryByEmail))
	for email := range newExpiryByEmail {
		delayedEmails = append(delayedEmails, email)
	}

	// Resolve the owning inbounds through the client_inbounds link, which is
	// authoritative. client_traffics.inbound_id goes stale when an inbound is
	// deleted and recreated, which would leave the negative expiry unconverted.
	var inboundIds []int
	err := tx.Table("client_inbounds").
		Joins("JOIN clients ON clients.id = client_inbounds.client_id").
		Where("clients.email IN (?)", delayedEmails).
		Distinct().
		Pluck("client_inbounds.inbound_id", &inboundIds).Error
	if err != nil {
		return nil, nil, err
	}
	if len(inboundIds) == 0 {
		return dbClientTraffics, nil, nil
	}

	var inbounds []*model.Inbound
	err = tx.Model(model.Inbound{}).Where("id IN (?)", inboundIds).Find(&inbounds).Error
	if err != nil {
		return nil, nil, err
	}
	for inbound_index := range inbounds {
		settings := map[string]any{}
		_ = json.Unmarshal([]byte(inbounds[inbound_index].Settings), &settings)
		clients, ok := settings["clients"].([]any)
		if ok {
			var newClients []any
			for client_index := range clients {
				c := clients[client_index].(map[string]any)
				email, _ := c["email"].(string)
				if newExpiry, ok := newExpiryByEmail[email]; ok {
					c["expiryTime"] = newExpiry
					c["updated_at"] = now
				}
				if _, ok := c["created_at"]; !ok {
					c["created_at"] = now
				}
				if _, ok := c["updated_at"]; !ok {
					c["updated_at"] = now
				}
				newClients = append(newClients, any(c))
			}
			settings["clients"] = newClients
			modifiedSettings, err := json.MarshalIndent(settings, "", "  ")
			if err != nil {
				return nil, nil, err
			}

			inbounds[inbound_index].Settings = string(modifiedSettings)
		}
	}

	for traffic_index := range dbClientTraffics {
		if newExpiry, ok := newExpiryByEmail[dbClientTraffics[traffic_index].Email]; ok {
			dbClientTraffics[traffic_index].ExpiryTime = newExpiry
		}
	}

	err = tx.Save(inbounds).Error
	if err != nil {
		logger.Warning("AddClientTraffic update inbounds ", err)
		logger.Error(inbounds)
		return nil, nil, err
	}
	dirtyNodes := make(map[int]struct{})
	for _, ib := range inbounds {
		if ib == nil {
			continue
		}
		if isRemoteInboundNode(ib.NodeID) {
			dirtyNodes[*ib.NodeID] = struct{}{}
		}
		cs, gcErr := s.GetClients(ib)
		if gcErr != nil {
			logger.Warning("AddClientTraffic sync clients: GetClients failed", gcErr)
			continue
		}
		if syncErr := s.clientService.SyncInbound(tx, ib.Id, cs); syncErr != nil {
			logger.Warning("AddClientTraffic sync clients: SyncInbound failed", syncErr)
		}
	}
	nodeSvc := NodeService{}
	for _, nodeID := range slices.Sorted(maps.Keys(dirtyNodes)) {
		if err := nodeSvc.MarkNodeDirtyTx(tx, nodeID); err != nil {
			return nil, nil, err
		}
	}

	return dbClientTraffics, newExpiryByEmail, nil
}

func coreUserFromClient(c *model.Client, cipher string) map[string]any {
	return map[string]any{
		"email":    c.Email,
		"id":       c.ID,
		"auth":     c.Auth,
		"security": c.Security,
		"flow":     c.Flow,
		"password": c.Password,
		"cipher":   cipher,
		"reverse":  c.Reverse,
	}
}

func apiUserFromClient(client map[string]any, cipher string) map[string]any {
	user := maps.Clone(client)
	if cipher != "" {
		user["cipher"] = cipher
	}
	return user
}

func (s *InboundService) autoRenewClients(tx *gorm.DB) (bool, int64, error) {
	needRestart, count, _, err := s.autoRenewClientsWithActions(tx)
	return needRestart, count, err
}

func (s *InboundService) autoRenewClientsWithActions(tx *gorm.DB) (bool, int64, []int, error) {
	return s.autoRenewClientsScopedWithActions(tx, nil, false)
}

func (s *InboundService) autoRenewClientsScopedWithActions(tx *gorm.DB, scopeEmails []string, scoped bool) (bool, int64, []int, error) {
	if scoped && len(scopeEmails) == 0 {
		return false, 0, nil, nil
	}
	var traffics []*xray.ClientTraffic
	now := time.Now().Unix() * 1000
	var err, err1 error

	attachedSubQuery := tx.Table("client_inbounds ci").
		Select("c.email").
		Joins("JOIN clients c ON c.id = ci.client_id").
		Joins("JOIN inbounds i ON i.id = ci.inbound_id").
		Joins("LEFT JOIN nodes n ON n.id = i.node_id").
		Where("i.node_id IS NULL OR n.mode IN ? OR n.agent_token_hash <> ''", []string{"local", "agent"})

	if scoped {
		for _, batch := range chunkStrings(scopeEmails, sqlInChunk) {
			var page []*xray.ClientTraffic
			if qErr := tx.Model(xray.ClientTraffic{}).
				Where("email IN ? and reset > 0 and expiry_time > 0 and expiry_time <= ?", batch, now).
				Where("email IN (?)", attachedSubQuery).
				Find(&page).Error; qErr != nil {
				return false, 0, nil, qErr
			}
			traffics = append(traffics, page...)
		}
	} else {
		err = tx.Model(xray.ClientTraffic{}).
			Where("reset > 0 and expiry_time > 0 and expiry_time <= ?", now).
			Where("email IN (?)", attachedSubQuery).
			Find(&traffics).Error
		if err != nil {
			return false, 0, nil, err
		}
	}
	if len(traffics) == 0 {
		return false, 0, nil, nil
	}

	var inbound_ids []int
	var inbounds []*model.Inbound
	needRestart := false
	var clientsToAdd []struct {
		protocol string
		tag      string
		client   map[string]any
	}
	dirtyNodeSet := make(map[int]struct{})

	renewEmails := make([]string, 0, len(traffics))
	for _, traffic := range traffics {
		renewEmails = append(renewEmails, traffic.Email)
	}
	for _, batch := range chunkStrings(renewEmails, sqliteMaxVars) {
		var ids []int
		if err = tx.Table("client_inbounds").
			Joins("JOIN clients ON clients.id = client_inbounds.client_id").
			Where("clients.email IN ?", batch).
			Distinct().
			Pluck("client_inbounds.inbound_id", &ids).Error; err != nil {
			return false, 0, nil, err
		}
		inbound_ids = append(inbound_ids, ids...)
	}
	inbound_ids = uniqueInts(inbound_ids)
	for _, batch := range chunkInts(inbound_ids, sqliteMaxVars) {
		var page []*model.Inbound
		if err = tx.Model(model.Inbound{}).Where("id IN ?", batch).Find(&page).Error; err != nil {
			return false, 0, nil, err
		}
		inbounds = append(inbounds, page...)
	}
	trafficByEmail := make(map[string]*xray.ClientTraffic, len(traffics))
	var switchedOff []xray.ClientTraffic
	for i := range traffics {
		trafficByEmail[traffics[i].Email] = traffics[i]
		if !traffics[i].Enable {
			switchedOff = append(switchedOff, *traffics[i])
		}
	}
	lifecycleDisabled, err := lifecycleDisabledEmails(tx, switchedOff)
	if err != nil {
		return false, 0, nil, err
	}
	for inbound_index := range inbounds {
		ib := inbounds[inbound_index]
		settings := map[string]any{}
		_ = json.Unmarshal([]byte(ib.Settings), &settings)
		clients, _ := settings["clients"].([]any)
		if len(clients) == 0 {
			continue
		}
		cipher := ""
		if ib.Protocol == model.Shadowsocks {
			cipher, _ = settings["method"].(string)
		}
		mutatedInbound := false
		for client_index := range clients {
			c := clients[client_index].(map[string]any)
			email, _ := c["email"].(string)
			traffic, ok := trafficByEmail[email]
			if !ok {
				continue
			}
			mutatedInbound = true
			newExpiryTime := traffic.ExpiryTime
			for newExpiryTime <= now {
				newExpiryTime += (int64(traffic.Reset) * 86400000)
			}
			c["expiryTime"] = newExpiryTime
			traffic.ExpiryTime = newExpiryTime
			traffic.Down = 0
			traffic.Up = 0
			if _, restore := lifecycleDisabled[email]; restore {
				traffic.Enable = true
				c["enable"] = true
				if isLocalInboundNode(ib.NodeID) && ib.Enable {
					clientsToAdd = append(clientsToAdd,
						struct {
							protocol string
							tag      string
							client   map[string]any
						}{
							protocol: string(ib.Protocol),
							tag:      ib.Tag,
							client:   apiUserFromClient(c, cipher),
						})
				}
			}
			clients[client_index] = any(c)
		}
		if mutatedInbound && isRemoteInboundNode(ib.NodeID) {
			dirtyNodeSet[*ib.NodeID] = struct{}{}
		}
		settings["clients"] = clients
		newSettings, err := json.MarshalIndent(settings, "", "  ")
		if err != nil {
			return false, 0, nil, err
		}
		ib.Settings = string(newSettings)
	}
	err = tx.Save(inbounds).Error
	if err != nil {
		return false, 0, nil, err
	}
	for _, ib := range inbounds {
		if ib == nil {
			continue
		}
		cs, gcErr := s.GetClients(ib)
		if gcErr != nil {
			logger.Warning("autoRenewClients sync clients: GetClients failed", gcErr)
			continue
		}
		if syncErr := s.clientService.SyncInbound(tx, ib.Id, cs); syncErr != nil {
			logger.Warning("autoRenewClients sync clients: SyncInbound failed", syncErr)
		}
	}
	renewedAgentNodes := slices.Sorted(maps.Keys(dirtyNodeSet))
	nodeSvc := NodeService{}
	for _, nodeID := range renewedAgentNodes {
		if err := nodeSvc.MarkNodeDirtyTx(tx, nodeID); err != nil {
			return false, 0, nil, err
		}
	}
	err = tx.Save(traffics).Error
	if err != nil {
		return false, 0, nil, err
	}
	if err = clearGlobalTraffic(tx, renewEmails...); err != nil {
		return false, 0, nil, err
	}
	if p != nil && len(clientsToAdd) > 0 {
		err1 = s.xrayApi.Init(p.GetAPIPort())
		if err1 != nil {
			return true, int64(len(traffics)), renewedAgentNodes, nil
		}
		for _, clientToAdd := range clientsToAdd {
			err1 = s.xrayApi.AddUser(clientToAdd.protocol, clientToAdd.tag, clientToAdd.client)
			if err1 != nil {
				needRestart = true
			}
		}
		s.xrayApi.Close()
	}
	return needRestart, int64(len(traffics)), renewedAgentNodes, nil
}

// AddClientStat inserts a per-client accounting row, no-op on email
// conflict. Xray reports traffic per email, so the surviving row acts as
// the shared accumulator for inbounds that re-use the same identity.
func (s *InboundService) AddClientStat(tx *gorm.DB, inboundId int, client *model.Client) error {
	clientTraffic := xray.ClientTraffic{
		InboundId:  inboundId,
		Email:      client.Email,
		Total:      client.TotalGB,
		ExpiryTime: client.ExpiryTime,
		Enable:     client.Enable,
		Reset:      client.Reset,
	}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "email"}}, DoNothing: true}).
		Create(&clientTraffic).Error
}

func (s *InboundService) UpdateClientStat(tx *gorm.DB, email string, client *model.Client) error {
	return tx.Model(xray.ClientTraffic{}).
		Where("email = ?", email).
		Where(`(email, enable, expiry_time, reset, total) IS DISTINCT FROM (?, ?, ?, ?, ?)`,
			client.Email, client.Enable, client.ExpiryTime, client.Reset, client.TotalGB).
		Updates(map[string]any{
			"enable":      client.Enable,
			"email":       client.Email,
			"total":       client.TotalGB,
			"expiry_time": client.ExpiryTime,
			"reset":       client.Reset,
		}).Error
}

type storedClientLifecycle struct {
	Email      string
	Enable     *bool
	ExpiryTime *int64
	Total      *int64
	Reset      *int
}

func (row *storedClientLifecycle) holds(client *model.Client) bool {
	return row.Enable != nil && *row.Enable == client.Enable &&
		row.ExpiryTime != nil && *row.ExpiryTime == client.ExpiryTime &&
		row.Total != nil && *row.Total == client.TotalGB &&
		row.Reset != nil && *row.Reset == client.Reset
}

func (s *InboundService) updateDriftedClientStats(tx *gorm.DB, emails []string, clients map[string]*model.Client) error {
	for _, batch := range chunkStrings(emails, sqlInChunk) {
		var rows []storedClientLifecycle
		if err := tx.Model(xray.ClientTraffic{}).
			Select("email", "enable", "expiry_time", "total", "reset").
			Where("email IN ?", batch).
			Find(&rows).Error; err != nil {
			return err
		}
		for i := range rows {
			client := clients[rows[i].Email]
			if client == nil || rows[i].holds(client) {
				continue
			}
			if err := s.UpdateClientStat(tx, rows[i].Email, client); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *InboundService) DelClientStat(tx *gorm.DB, email string) error {
	if err := tx.Where("email = ?", email).Delete(xray.ClientTraffic{}).Error; err != nil {
		return err
	}
	if err := clearGlobalTraffic(tx, email); err != nil {
		return err
	}
	return tx.Where("email = ?", email).Delete(&model.NodeClientTraffic{}).Error
}

func (s *InboundService) delClientStatsByEmails(tx *gorm.DB, emails []string) error {
	const chunk = 400
	for start := 0; start < len(emails); start += chunk {
		end := min(start+chunk, len(emails))
		batch := emails[start:end]
		if err := tx.Where("email IN ?", batch).Delete(xray.ClientTraffic{}).Error; err != nil {
			return err
		}
		if err := tx.Where("email IN ?", batch).Delete(&model.ClientGlobalTraffic{}).Error; err != nil {
			return err
		}
		if err := tx.Where("email IN ?", batch).Delete(&model.NodeClientTraffic{}).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *InboundService) ResetClientTrafficByEmail(clientEmail string) error {
	err := submitTrafficWrite(func() error {
		return database.GetDB().Transaction(func(tx *gorm.DB) error {
			keepOff, err := handDisabledEmails(tx, []string{clientEmail})
			if err != nil {
				return err
			}
			if _, err := zeroClientTraffics(tx, []string{clientEmail}, keepOff); err != nil {
				return err
			}
			if err := clearGlobalTraffic(tx, clientEmail); err != nil {
				return err
			}
			return tx.Where("email = ?", clientEmail).Delete(&model.NodeClientTraffic{}).Error
		})
	})
	return err
}

func (s *InboundService) ResetClientTraffic(id int, clientEmail string) (needRestart bool, err error) {
	err = submitTrafficWrite(func() error {
		var inner error
		needRestart, inner = s.resetClientTrafficLocked(id, clientEmail)
		return inner
	})
	return
}

func (s *InboundService) resetClientTrafficLocked(id int, clientEmail string) (bool, error) {
	needRestart := false
	var applyRuntime func()

	traffic, err := s.GetClientTrafficByEmail(clientEmail)
	if err != nil {
		return false, err
	}

	keepOff, err := handDisabledEmails(database.GetDB(), []string{clientEmail})
	if err != nil {
		return false, err
	}
	handDisabled := len(keepOff) > 0
	flipStoredEntry := false
	if !handDisabled {
		inbound, err := s.GetInbound(id)
		if err != nil {
			return false, err
		}
		clients, err := s.GetClients(inbound)
		if err != nil {
			return false, err
		}
		for _, client := range clients {
			if client.Email == clientEmail && (!client.Enable || !traffic.Enable) {
				flipStoredEntry = true
				if !inbound.Enable {
					break
				}
				rt, push, _, perr := s.nodePushPlan(inbound)
				if perr != nil {
					return false, perr
				}
				if !push {
					if isLocalInboundNode(inbound.NodeID) {
						needRestart = true
					}
					break
				}
				cipher := ""
				if string(inbound.Protocol) == "shadowsocks" {
					var oldSettings map[string]any
					err = json.Unmarshal([]byte(inbound.Settings), &oldSettings)
					if err != nil {
						return false, err
					}
					cipher, _ = oldSettings["method"].(string)
				}
				clientCopy := client
				clientMap := coreUserFromClient(&clientCopy, cipher)
				applyRuntime = func() {
					if err := rt.AddUser(context.Background(), inbound, clientMap); err != nil {
						logger.Debug("Error in enabling client on", rt.Name(), ":", err)
						needRestart = true
					}
				}
				break
			}
		}
	}

	traffic.Up = 0
	traffic.Down = 0
	traffic.Enable = !handDisabled

	db := database.GetDB()
	now := time.Now().UnixMilli()
	inbound, err := s.GetInbound(id)
	if err != nil {
		return false, err
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Save(traffic).Error; err != nil {
			return err
		}
		if err := clearGlobalTraffic(tx, clientEmail); err != nil {
			return err
		}
		if err := tx.Where("email = ?", clientEmail).Delete(&model.NodeClientTraffic{}).Error; err != nil {
			return err
		}
		if err := tx.Model(model.Inbound{}).
			Where("id = ?", id).
			Update("last_traffic_reset_time", now).Error; err != nil {
			return err
		}
		if flipStoredEntry {
			if err := s.markClientEnabledInSettings(tx, id, clientEmail); err != nil {
				return err
			}
			if err := tx.Model(&model.ClientRecord{}).Where("email = ?", clientEmail).
				Updates(map[string]any{"enable": true, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		if inbound != nil && isRemoteInboundNode(inbound.NodeID) {
			return (&NodeService{}).MarkNodeDirtyTx(tx, *inbound.NodeID)
		}
		return nil
	}); err != nil {
		return false, err
	}
	if applyRuntime != nil {
		applyRuntime()
	}

	if inbound != nil && isRemoteInboundNode(inbound.NodeID) {
		if rt, rterr := s.runtimeFor(inbound); rterr == nil {
			if e := rt.ResetClientTraffic(context.Background(), inbound, clientEmail); e != nil {
				logger.Warning("ResetClientTraffic: remote propagation to", rt.Name(), "failed:", e)
			}
		} else {
			logger.Warning("ResetClientTraffic: runtime lookup failed:", rterr)
		}
	}

	return needRestart, nil
}

func (s *InboundService) ResetAllTraffics() error {
	var restore []int
	err := submitTrafficWrite(func() error {
		var err error
		restore, err = quotaDisabledInboundIDs(database.GetDB(), time.Now().UnixMilli())
		if err != nil {
			return err
		}
		return s.resetAllTrafficsLocked()
	})
	if err == nil {
		for _, id := range restore {
			if needRestart, enableErr := s.SetInboundEnable(id, true); enableErr != nil {
				return enableErr
			} else if needRestart {
				(&XrayService{}).SetToNeedRestart()
			}
		}
	}
	return err
}

func (s *InboundService) resetAllTrafficsLocked() error {
	db := database.GetDB()
	now := time.Now().UnixMilli()

	return db.Model(model.Inbound{}).
		Where("user_id > ?", 0).
		Updates(map[string]any{
			"up":                      0,
			"down":                    0,
			"last_traffic_reset_time": now,
		}).Error
}

func (s *InboundService) ResetInboundTraffic(id int) error {
	var restore bool
	if err := submitTrafficWrite(func() error {
		var err error
		restore, err = quotaDisabledInbound(database.GetDB(), id, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		return database.GetDB().Model(model.Inbound{}).
			Where("id = ?", id).
			Updates(map[string]any{"up": 0, "down": 0}).Error
	}); err != nil {
		return err
	}
	if restore {
		if needRestart, err := s.SetInboundEnable(id, true); err != nil {
			return err
		} else if needRestart {
			(&XrayService{}).SetToNeedRestart()
		}
	}

	inbound, err := s.GetInbound(id)
	if err == nil && inbound != nil && isRemoteInboundNode(inbound.NodeID) {
		if rt, rterr := s.runtimeFor(inbound); rterr == nil {
			if e := rt.ResetInboundTraffic(context.Background(), inbound); e != nil {
				logger.Warning("ResetInboundTraffic: remote propagation to", rt.Name(), "failed:", e)
			}
		} else {
			logger.Warning("ResetInboundTraffic: runtime lookup failed:", rterr)
		}
	}
	return nil
}

func (s *InboundService) DelDepletedClients(id int) (err error) {
	db := database.GetDB()
	tx := db.Begin()
	defer func() {
		if err == nil {
			tx.Commit()
		} else {
			tx.Rollback()
		}
	}()

	// Collect depleted emails globally — a shared-email row owned by one
	// inbound depletes every sibling that lists the email.
	now := time.Now().Unix() * 1000
	depletedClause := "reset = 0 and ((total > 0 and up + down >= total) or (expiry_time > 0 and expiry_time <= ?))"
	var depletedRows []xray.ClientTraffic
	err = db.Model(xray.ClientTraffic{}).
		Where(depletedClause, now).
		Find(&depletedRows).Error
	if err != nil {
		return err
	}
	if len(depletedRows) == 0 {
		return nil
	}

	depletedEmails := make(map[string]struct{}, len(depletedRows))
	for _, r := range depletedRows {
		if r.Email == "" {
			continue
		}
		depletedEmails[strings.ToLower(r.Email)] = struct{}{}
	}
	if len(depletedEmails) == 0 {
		return nil
	}

	var inbounds []*model.Inbound
	inboundQuery := db.Model(model.Inbound{})
	if id >= 0 {
		inboundQuery = inboundQuery.Where("id = ?", id)
	}
	if err = inboundQuery.Find(&inbounds).Error; err != nil {
		return err
	}

	for _, inbound := range inbounds {
		var settings map[string]any
		if err = json.Unmarshal([]byte(inbound.Settings), &settings); err != nil {
			return err
		}
		rawClients, ok := settings["clients"].([]any)
		if !ok {
			continue
		}
		newClients := make([]any, 0, len(rawClients))
		removed := 0
		for _, client := range rawClients {
			c, ok := client.(map[string]any)
			if !ok {
				newClients = append(newClients, client)
				continue
			}
			email, _ := c["email"].(string)
			if _, isDepleted := depletedEmails[strings.ToLower(email)]; isDepleted {
				removed++
				continue
			}
			newClients = append(newClients, client)
		}
		if removed == 0 {
			continue
		}
		if len(newClients) == 0 {
			_, _ = s.DelInbound(inbound.Id)
			continue
		}
		settings["clients"] = newClients
		ns, mErr := json.MarshalIndent(settings, "", "  ")
		if mErr != nil {
			return mErr
		}
		inbound.Settings = string(ns)
		if err = tx.Save(inbound).Error; err != nil {
			return err
		}
		survivingClients, gcErr := s.GetClients(inbound)
		if gcErr != nil {
			err = gcErr
			return err
		}
		if err = s.clientService.SyncInbound(tx, inbound.Id, survivingClients); err != nil {
			return err
		}
	}

	// Drop now-orphaned rows. With id >= 0, a row is safe to drop only when
	// no out-of-scope inbound still references the email.
	if id < 0 {
		err = tx.Where(depletedClause, now).Delete(xray.ClientTraffic{}).Error
		return err
	}
	emails := make([]string, 0, len(depletedEmails))
	for e := range depletedEmails {
		emails = append(emails, e)
	}
	var stillReferenced []string
	emailExpr := database.JSONFieldText("client.value", "email")
	stillQuery := fmt.Sprintf(
		"SELECT DISTINCT LOWER(%s) %s WHERE LOWER(%s) IN ?",
		emailExpr,
		database.JSONClientsFromInbound(),
		emailExpr,
	)
	if err = tx.Raw(stillQuery, emails).Scan(&stillReferenced).Error; err != nil {
		return err
	}
	stillSet := make(map[string]struct{}, len(stillReferenced))
	for _, e := range stillReferenced {
		stillSet[e] = struct{}{}
	}
	toDelete := make([]string, 0, len(emails))
	for _, e := range emails {
		if _, kept := stillSet[e]; !kept {
			toDelete = append(toDelete, e)
		}
	}
	if len(toDelete) > 0 {
		if err = tx.Where("LOWER(email) IN ?", toDelete).Delete(xray.ClientTraffic{}).Error; err != nil {
			return err
		}
	}
	return nil
}

// BumpClientsLastOnline sets client_traffics.last_online to now for the given
// emails. Used in online-API mode for clients that hold a live connection but
// moved no bytes this poll — the traffic path (addClientTraffic) only bumps
// last_online on a non-zero delta, so idle-but-connected clients would
// otherwise show a stale "last online" while being reported online.
func (s *InboundService) BumpClientsLastOnline(emails []string) error {
	uniq := uniqueNonEmptyStrings(emails)
	if len(uniq) == 0 {
		return nil
	}
	now := time.Now().UnixMilli()
	return submitTrafficWrite(func() error {
		db := database.GetDB()
		for _, batch := range chunkStrings(uniq, sqliteMaxVars) {
			if err := db.Model(xray.ClientTraffic{}).Where("email IN ?", batch).Update("last_online", now).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *InboundService) GetActiveClientTraffics(emails []string) ([]*xray.ClientTraffic, error) {
	uniq := uniqueNonEmptyStrings(emails)
	if len(uniq) == 0 {
		return nil, nil
	}
	db := database.GetDB()
	traffics := make([]*xray.ClientTraffic, 0, len(uniq))
	for _, batch := range chunkStrings(uniq, sqliteMaxVars) {
		var page []*xray.ClientTraffic
		if err := db.Model(xray.ClientTraffic{}).Where("email IN ?", batch).Find(&page).Error; err != nil {
			return nil, err
		}
		traffics = append(traffics, page...)
	}
	overlayGlobalTraffic(db, traffics)
	return traffics, nil
}

// GetAllClientTraffics returns the full set of client_traffics rows so the
// websocket broadcasters can ship a complete snapshot every cycle. A pure
// delta path silently dropped the per-client section whenever no client moved
// bytes in the cycle or a node sync failed, leaving client rows in the UI
// stuck at stale numbers — so small installs broadcast this snapshot, and only
// above the traffic job's snapshot threshold (where the marshaled snapshot
// would exceed the hub's payload cap and be dropped wholesale) does the job
// fall back to active-row deltas.
func (s *InboundService) GetAllClientTraffics() ([]*xray.ClientTraffic, error) {
	db := database.GetDB()
	var traffics []*xray.ClientTraffic
	if err := db.Model(xray.ClientTraffic{}).Find(&traffics).Error; err != nil {
		return nil, err
	}
	overlayGlobalTraffic(db, traffics)
	return traffics, nil
}

func (s *InboundService) CountClientTraffics() (int64, error) {
	db := database.GetDB()
	var count int64
	err := db.Model(xray.ClientTraffic{}).Count(&count).Error
	return count, err
}

type InboundTrafficSummary struct {
	Id     int   `json:"id"`
	Up     int64 `json:"up"`
	Down   int64 `json:"down"`
	Total  int64 `json:"total"`
	Enable bool  `json:"enable"`
}

func (s *InboundService) GetInboundsTrafficSummary() ([]InboundTrafficSummary, error) {
	db := database.GetDB()
	var summaries []InboundTrafficSummary
	if err := db.Model(&model.Inbound{}).
		Select("id, up, down, total, enable").
		Find(&summaries).Error; err != nil {
		return nil, err
	}
	return summaries, nil
}

func (s *InboundService) GetClientTrafficByEmail(email string) (traffic *xray.ClientTraffic, err error) {
	db := database.GetDB()
	var traffics []*xray.ClientTraffic
	if err := db.Model(xray.ClientTraffic{}).Where("email = ?", email).Find(&traffics).Error; err != nil {
		logger.Warningf("Error retrieving ClientTraffic with email %s: %v", email, err)
		return nil, err
	}
	if len(traffics) == 0 {
		return nil, nil
	}
	overlayGlobalTraffic(db, traffics)
	t := traffics[0]

	if rec, rErr := s.clientService.GetRecordByEmail(db, email); rErr == nil && rec != nil {
		c := rec.ToClient()
		t.UUID = c.ID
		t.SubId = c.SubID
		return t, nil
	}

	t2, client, err := s.GetClientByEmail(email)
	if err != nil {
		logger.Warningf("Error retrieving ClientTraffic with email %s: %v", email, err)
		return nil, err
	}
	if t2 != nil && client != nil {
		t2.UUID = client.ID
		t2.SubId = client.SubID
		return t2, nil
	}
	return nil, nil
}

func (s *InboundService) UpdateClientTrafficByEmail(email string, upload int64, download int64) error {
	return submitTrafficWrite(func() error {
		db := database.GetDB()
		err := db.Model(xray.ClientTraffic{}).
			Where("email = ?", email).
			Updates(map[string]any{
				"up":   upload,
				"down": download,
			}).Error
		if err != nil {
			logger.Warningf("Error updating ClientTraffic with email %s: %v", email, err)
		}
		return err
	})
}

func (s *InboundService) SearchClientTraffic(query string) (traffic *xray.ClientTraffic, err error) {
	db := database.GetDB()
	inbound := &model.Inbound{}
	traffic = &xray.ClientTraffic{}

	// Search for inbound settings that contain the query
	err = db.Model(model.Inbound{}).Where("settings LIKE ?", "%\""+query+"\"%").First(inbound).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			logger.Warningf("Inbound settings containing query %s not found: %v", query, err)
			return nil, err
		}
		logger.Errorf("Error searching for inbound settings with query %s: %v", query, err)
		return nil, err
	}

	traffic.InboundId = inbound.Id

	clients, err := ParseInboundSettingsClients(inbound.Settings)
	if err != nil {
		logger.Errorf("Error unmarshalling inbound settings for inbound ID %d: %v", inbound.Id, err)
		return nil, err
	}

	for _, client := range clients {
		if (client.ID == query || client.Password == query) && client.Email != "" {
			traffic.Email = client.Email
			break
		}
	}

	if traffic.Email == "" {
		logger.Warningf("No client found with query %s in inbound ID %d", query, inbound.Id)
		return nil, gorm.ErrRecordNotFound
	}

	// Retrieve ClientTraffic based on the found email
	err = db.Model(xray.ClientTraffic{}).Where("email = ?", traffic.Email).First(traffic).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			logger.Warningf("ClientTraffic for email %s not found: %v", traffic.Email, err)
			return nil, err
		}
		logger.Errorf("Error retrieving ClientTraffic for email %s: %v", traffic.Email, err)
		return nil, err
	}

	return traffic, nil
}
