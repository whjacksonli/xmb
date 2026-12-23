package service

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/web/runtime"
	"github.com/whjacksonli/xmb/v2/internal/web/websocket"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

var nodeXrayVersionRegex = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

type agentLiveTrafficEntry struct {
	updatedAt       time.Time
	inboundTraffics []*xray.Traffic
	clientTraffics  []*xray.ClientTraffic
}

var (
	agentLiveTrafficMu sync.Mutex
	agentLiveTraffic   = make(map[int]agentLiveTrafficEntry)
)

func RecordLocalLiveTraffic(traffics []*xray.Traffic) {
	lid := database.LocalNodeID()
	if lid <= 0 {
		return
	}
	recordAgentLiveTraffic(lid, traffics, nil)
}

func snapshotForwardLiveSpeeds() (map[int]int64, map[int]int64) {
	cutoff := time.Now().Add(-15 * time.Second)
	up := make(map[int]int64)
	down := make(map[int]int64)
	agentLiveTrafficMu.Lock()
	for _, entry := range agentLiveTraffic {
		if entry.updatedAt.Before(cutoff) {
			continue
		}
		for _, tr := range entry.inboundTraffics {
			if tr == nil || !tr.IsInbound {
				continue
			}
			if fwdID, ok := parseForwardIDFromTag(tr.Tag); ok {
				up[fwdID] += tr.Up / 5
				down[fwdID] += tr.Down / 5
			}
		}
	}
	agentLiveTrafficMu.Unlock()
	return up, down
}

func recordAgentLiveTraffic(nodeID int, traffics []*xray.Traffic, clients []*xray.ClientTraffic) {
	inboundOnly := make([]*xray.Traffic, 0, len(traffics))
	for _, tr := range traffics {
		if tr != nil && tr.IsInbound && (tr.Up > 0 || tr.Down > 0) {
			cp := *tr
			inboundOnly = append(inboundOnly, &cp)
		}
	}
	movedClients := make([]*xray.ClientTraffic, 0, len(clients))
	for _, ct := range clients {
		if ct != nil && ct.Email != "" && (ct.Up > 0 || ct.Down > 0) {
			cp := *ct
			movedClients = append(movedClients, &cp)
		}
	}
	agentLiveTrafficMu.Lock()
	agentLiveTraffic[nodeID] = agentLiveTrafficEntry{
		updatedAt:       time.Now(),
		inboundTraffics: inboundOnly,
		clientTraffics:  movedClients,
	}
	agentLiveTrafficMu.Unlock()
}

func clearAgentLiveTraffic(nodeID int) {
	agentLiveTrafficMu.Lock()
	delete(agentLiveTraffic, nodeID)
	agentLiveTrafficMu.Unlock()
}

func snapshotAgentNodeSpeeds() (map[int]int64, map[int]int64) {
	cutoff := time.Now().Add(-15 * time.Second)
	up := make(map[int]int64)
	down := make(map[int]int64)
	agentLiveTrafficMu.Lock()
	for id, entry := range agentLiveTraffic {
		if entry.updatedAt.Before(cutoff) {
			continue
		}
		var sumUp, sumDown int64
		for _, tr := range entry.inboundTraffics {
			if tr != nil {
				sumUp += tr.Up
				sumDown += tr.Down
			}
		}
		up[id] = sumUp / 5
		down[id] = sumDown / 5
	}
	agentLiveTrafficMu.Unlock()
	return up, down
}

func (s *NodeService) MergedAgentLiveTraffic() ([]*xray.Traffic, []*xray.ClientTraffic, bool) {
	hub := agenthub.GetGlobal()
	cutoff := time.Now().Add(-15 * time.Second)

	localID := database.LocalNodeID()
	agentLiveTrafficMu.Lock()
	for id, entry := range agentLiveTraffic {
		if entry.updatedAt.Before(cutoff) || (id != localID && hub != nil && !hub.IsOnline(id)) {
			delete(agentLiveTraffic, id)
		}
	}
	hasOnline := false
	for id := range agentLiveTraffic {
		if id != localID {
			hasOnline = true
			break
		}
	}
	if !hasOnline && hub != nil {
		var ids []int
		if err := database.GetDB().Model(model.Node{}).
			Where("enable = ? AND COALESCE(mode, '') <> ? AND (mode = ? OR agent_token_hash <> '')", true, "external", "agent").
			Pluck("id", &ids).Error; err == nil {
			for _, id := range ids {
				if hub.IsOnline(id) {
					hasOnline = true
					break
				}
			}
		}
	}
	nodeTraffics := make([]*xray.Traffic, 0)
	clientByEmail := make(map[string]*xray.ClientTraffic)
	for id, entry := range agentLiveTraffic {
		if id == localID {
			continue
		}
		for _, tr := range entry.inboundTraffics {
			cp := *tr
			nodeTraffics = append(nodeTraffics, &cp)
		}
		for _, ct := range entry.clientTraffics {
			if existing, ok := clientByEmail[ct.Email]; ok {
				existing.Up += ct.Up
				existing.Down += ct.Down
			} else {
				cp := *ct
				clientByEmail[ct.Email] = &cp
			}
		}
	}
	agentLiveTrafficMu.Unlock()

	mergedClients := make([]*xray.ClientTraffic, 0, len(clientByEmail))
	for _, ct := range clientByEmail {
		mergedClients = append(mergedClients, ct)
	}
	return nodeTraffics, mergedClients, hasOnline
}

type AgentNodeProvisionResult struct {
	Node                  *model.Node                 `json:"node"`
	NodeToken             string                      `json:"nodeToken,omitempty" example:"xmbt_0123456789abcdef0123456789abcdef0123456789abcdef"`
	MasterWsUrl           string                      `json:"masterWsUrl" example:"wss://panel.example.com:2053/xmb-agent/ws"`
	MasterPublicKey       string                      `json:"masterPublicKey,omitempty" example:"AbCdEf0123456789+/0123456789abcdef012345678="`
	CertSha256            string                      `json:"certSha256,omitempty" example:"AbCdEf0123456789+/=="`
	InsecureSkipTLSVerify bool                        `json:"insecureSkipTlsVerify" example:"false"`
	InstallCommand        string                      `json:"installCommand" example:"curl -fsSL https://raw.githubusercontent.com/whjacksonli/xmb/main/install-agent.sh | sudo bash -s -- --master 'wss://panel.example.com:2053/xmb-agent/ws' --token 'xmbt_example'"`
	ConnectMode           string                      `json:"connectMode" example:"direct"`
	UsePin                bool                        `json:"usePin" example:"false"`
	Fallbacks             []agentproto.MasterEndpoint `json:"fallbacks,omitempty"`
	CloudflareDetected    bool                        `json:"cloudflareDetected" example:"false"`
}

type AgentEndpointsBatchItem struct {
	NodeID   int    `json:"nodeId"`
	NodeName string `json:"nodeName"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

type AgentEndpointsBatchResult struct {
	Updated     int                       `json:"updated"`
	Unsupported int                       `json:"unsupported"`
	Failed      int                       `json:"failed"`
	Offline     int                       `json:"offline"`
	Items       []AgentEndpointsBatchItem `json:"items"`
}

func createNodeWithExplicitEnable(db *gorm.DB, n *model.Node, enable bool) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(n).Error; err != nil {
			return err
		}
		if !enable {
			if err := tx.Model(&model.Node{}).Where("id = ?", n.Id).Update("enable", false).Error; err != nil {
				return err
			}
			n.Enable = false
		}
		return nil
	})
}

func (s *NodeService) CreateAgentNode(in NodeFormInput, reqHost string, reqTLS bool) (*AgentNodeProvisionResult, error) {
	enable := true
	if in.Enable != nil {
		enable = *in.Enable
	}
	pubHost := strings.TrimSpace(in.PublicHost)
	addr := strings.TrimSpace(in.Address)
	if addr == "" && pubHost != "" {
		addr = pubHost
	}
	if pubHost == "" && addr != "" {
		pubHost = addr
	}
	if strings.EqualFold(strings.TrimSpace(in.Mode), "external") {
		n := &model.Node{
			Name:            strings.TrimSpace(in.Name),
			Address:         addr,
			PublicHost:      pubHost,
			Role:            in.Role,
			CountryCode:     in.CountryCode,
			Provider:        in.Provider,
			Remark:          strings.TrimSpace(in.Remark),
			SortOrder:       in.SortOrder,
			Enable:          enable,
			Mode:            "external",
			Scheme:          "https",
			Port:            443,
			BasePath:        "/",
			TlsVerifyMode:   "verify",
			InboundSyncMode: "all",
			InboundTags:     []string{},
			Status:          "manual",
		}
		if err := s.normalize(n); err != nil {
			return nil, err
		}
		if n.InboundTags == nil {
			n.InboundTags = []string{}
		}
		if err := createNodeWithExplicitEnable(database.GetDB(), n, enable); err != nil {
			return nil, err
		}
		s.BroadcastNodesIfConnected()
		return &AgentNodeProvisionResult{Node: n}, nil
	}
	plain, prefix, hash, err := agentproto.GenerateToken()
	if err != nil {
		return nil, err
	}
	n := &model.Node{
		Name:             strings.TrimSpace(in.Name),
		Address:          addr,
		PublicHost:       pubHost,
		Role:             in.Role,
		CountryCode:      in.CountryCode,
		Provider:         in.Provider,
		Remark:           strings.TrimSpace(in.Remark),
		SortOrder:        in.SortOrder,
		QuotaBytes:       in.QuotaBytes,
		QuotaMode:        in.QuotaMode,
		QuotaResetDay:    in.QuotaResetDay,
		QuotaAction:      in.QuotaAction,
		PeriodStart:      time.Now().Unix(),
		FwSshPort:        22,
		FwSshEnabled:     true,
		FwAutoEnabled:    true,
		FwCustomEnabled:  true,
		Enable:           enable,
		Mode:             "agent",
		Scheme:           "https",
		Port:             443,
		BasePath:         "/",
		TlsVerifyMode:    "verify",
		InboundSyncMode:  "all",
		InboundTags:      []string{},
		Status:           "offline",
		AgentTokenHash:   hash,
		AgentTokenPrefix: prefix,
		ConfigRev:        1,
		AppliedRev:       0,
		ConfigDirty:      true,
		ConfigDirtyAt:    time.Now().UnixMilli(),
	}
	if err := s.normalize(n); err != nil {
		return nil, err
	}
	if n.InboundTags == nil {
		n.InboundTags = []string{}
	}
	if err := createNodeWithExplicitEnable(database.GetDB(), n, enable); err != nil {
		return nil, err
	}
	s.BroadcastNodesIfConnected()
	return s.buildProvisionResult(n, plain, reqHost, reqTLS), nil
}

func (s *NodeService) UpdateAgentNode(id int, in NodeFormInput) (*model.Node, error) {
	db := database.GetDB()
	existing := &model.Node{}
	if err := db.Where("id = ?", id).First(existing).Error; err != nil {
		return nil, err
	}
	prevEffectiveHost := existing.EffectivePublicHost()
	enable := existing.Enable
	if in.Enable != nil {
		enable = *in.Enable
	}
	existing.Name = strings.TrimSpace(in.Name)
	existing.Remark = strings.TrimSpace(in.Remark)
	existing.Role = in.Role
	existing.CountryCode = in.CountryCode
	existing.Provider = in.Provider
	existing.SortOrder = in.SortOrder
	existing.QuotaBytes = in.QuotaBytes
	existing.QuotaMode = in.QuotaMode
	existing.QuotaResetDay = in.QuotaResetDay
	existing.QuotaAction = in.QuotaAction
	existing.PublicHost = strings.TrimSpace(in.PublicHost)
	if existing.IsLocal() {
		existing.Enable = true
		if strings.TrimSpace(in.Address) != "" {
			existing.Address = strings.TrimSpace(in.Address)
		}
	} else if existing.IsExternal() {
		existing.Enable = enable
		addr := strings.TrimSpace(in.Address)
		if addr == "" && existing.PublicHost != "" {
			addr = existing.PublicHost
		}
		existing.Address = addr
		existing.QuotaBytes = 0
		existing.QuotaExceeded = false
		existing.Status = "manual"
	} else {
		existing.Enable = enable
		addr := strings.TrimSpace(in.Address)
		if addr == "" && existing.PublicHost != "" {
			addr = existing.PublicHost
		}
		existing.Address = addr
		if existing.Mode == "" {
			existing.Mode = "agent"
		}
	}
	if existing.Port <= 0 {
		existing.Port = 443
	}
	if err := s.normalize(existing); err != nil {
		return nil, err
	}
	updates := map[string]any{
		"name":            existing.Name,
		"remark":          existing.Remark,
		"address":         existing.Address,
		"public_host":     existing.PublicHost,
		"role":            existing.Role,
		"country_code":    existing.CountryCode,
		"provider":        existing.Provider,
		"sort_order":      existing.SortOrder,
		"quota_bytes":     existing.QuotaBytes,
		"quota_mode":      existing.QuotaMode,
		"quota_reset_day": existing.QuotaResetDay,
		"quota_action":    existing.QuotaAction,
		"enable":          existing.Enable,
		"mode":            existing.Mode,
	}
	nextEffectiveHost := existing.EffectivePublicHost()
	var hostCascade *forwardCascadePlan
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(model.Node{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		if nextEffectiveHost != "" && nextEffectiveHost != prevEffectiveHost {
			plan, cErr := syncLandingNodeForwardsTargetHostTx(tx, id, nextEffectiveHost)
			if cErr != nil {
				return cErr
			}
			hostCascade = plan
		}
		if existing.IsLocal() || existing.IsExternal() {
			return nil
		}
		return s.MarkNodeDirtyTx(tx, id)
	}); err != nil {
		return nil, err
	}
	if mgr := runtime.GetManager(); mgr != nil {
		mgr.InvalidateNode(id)
	}
	if !existing.IsLocal() && !existing.IsExternal() {
		if hub := agenthub.GetGlobal(); hub != nil {
			if !existing.Enable {
				hub.Disconnect(id, "node disabled")
			} else {
				hub.TriggerSync(id)
			}
		}
	}
	if hostCascade != nil && hostCascade.hasUpdates() {
		hostCascade.dispatch(context.Background())
	}
	updated, err := s.GetById(id)
	if err != nil {
		return nil, err
	}
	if updated.InboundTags == nil {
		updated.InboundTags = []string{}
	}
	if _, _, qErr := s.ReconcileNodeQuotas(context.Background()); qErr == nil {
		if refreshed, rErr := s.GetById(id); rErr == nil && refreshed != nil {
			if refreshed.InboundTags == nil {
				refreshed.InboundTags = []string{}
			}
			updated = refreshed
		}
	}
	s.BroadcastNodesIfConnected()
	return updated, nil
}

func (s *NodeService) RotateAgentToken(id int, reqHost string, reqTLS bool) (*AgentNodeProvisionResult, error) {
	db := database.GetDB()
	n := &model.Node{}
	if err := db.Where("id = ?", id).First(n).Error; err != nil {
		return nil, err
	}
	if n.IsLocal() || n.IsExternal() {
		return nil, common.NewError("该节点类型不支持轮换 Agent 令牌")
	}
	plain, prefix, hash, err := agentproto.GenerateToken()
	if err != nil {
		return nil, err
	}
	updates := map[string]any{
		"mode":               "agent",
		"agent_token_hash":   hash,
		"agent_token_prefix": prefix,
	}
	if err := db.Model(model.Node{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return nil, err
	}
	n.Mode = "agent"
	n.AgentTokenHash = hash
	n.AgentTokenPrefix = prefix
	if n.InboundTags == nil {
		n.InboundTags = []string{}
	}
	if mgr := runtime.GetManager(); mgr != nil {
		mgr.InvalidateNode(id)
	}
	if hub := agenthub.GetGlobal(); hub != nil {
		hub.Disconnect(id, "token rotated")
	}
	s.BroadcastNodesIfConnected()
	return s.buildProvisionResult(n, plain, reqHost, reqTLS), nil
}

func (s *NodeService) GetAgentInstallInfo(id int, reqHost string, reqTLS bool) (*AgentNodeProvisionResult, error) {
	n, err := s.GetById(id)
	if err != nil {
		return nil, err
	}
	if n.IsExternal() {
		return nil, common.NewError("自定义前置机不安装受控端")
	}
	if n.InboundTags == nil {
		n.InboundTags = []string{}
	}
	return s.buildProvisionResult(n, "", reqHost, reqTLS), nil
}

func (s *NodeService) AuthenticateAgentToken(plainToken string) (*model.Node, error) {
	hash := agentproto.HashToken(plainToken)
	if hash == "" {
		return nil, common.NewError("empty agent token")
	}
	var n model.Node
	if err := database.GetDB().Where("agent_token_hash = ?", hash).First(&n).Error; err != nil {
		return nil, common.NewError("invalid agent token")
	}
	if !agentproto.MatchTokenHash(plainToken, n.AgentTokenHash) {
		return nil, common.NewError("invalid agent token")
	}
	if !n.Enable {
		return nil, common.NewError("node is disabled")
	}
	return &n, nil
}

func (s *NodeService) HandleAgentHello(_ context.Context, nodeID int, remoteIP string, rttMs int, hello agentproto.HelloPayload) {
	now := time.Now().Unix()
	updates := map[string]any{
		"status":           "online",
		"last_heartbeat":   now,
		"latency_ms":       rttMs,
		"agent_version":    hello.AgentVersion,
		"panel_version":    hello.AgentVersion,
		"xray_version":     hello.XrayVersion,
		"xray_state":       hello.XrayState,
		"xray_error":       hello.XrayError,
		"applied_rev":      hello.AppliedRev,
		"os":               hello.OS,
		"firewall_backend": hello.FirewallBackend,
		"remote_ip":        remoteIP,
		"last_error":       "",
	}
	if hello.FirewallHash != "" {
		updates["fw_applied_hash"] = hello.FirewallHash
	}
	if strings.TrimSpace(hello.ActiveMasterURL) != "" {
		updates["active_master_url"] = strings.TrimSpace(hello.ActiveMasterURL)
	}
	if hello.NodeGuid != "" {
		updates["guid"] = hello.NodeGuid
		s.warnOnDuplicateGuid(nodeID, hello.NodeGuid)
	}
	db := database.GetDB()
	var helloHostCascade *forwardCascadePlan
	if remoteIP != "" {
		if backfillErr := db.Transaction(func(tx *gorm.DB) error {
			res := tx.Model(model.Node{}).Where("id = ? AND (public_host IS NULL OR public_host = '')", nodeID).Update("public_host", remoteIP)
			if res.Error != nil {
				return res.Error
			}
			if err := tx.Model(model.Node{}).Where("id = ? AND (address IS NULL OR address = '')", nodeID).Update("address", remoteIP).Error; err != nil {
				return err
			}
			if res.RowsAffected > 0 {
				plan, cErr := syncLandingNodeForwardsTargetHostTx(tx, nodeID, remoteIP)
				if cErr != nil {
					return cErr
				}
				helloHostCascade = plan
			}
			return nil
		}); backfillErr != nil {
			logger.Warningf("agenthub: backfill address and sync forwards on hello for node %d failed: %v", nodeID, backfillErr)
		}
	}
	if hello.SSHPort >= 1 && hello.SSHPort <= 65535 {
		_ = db.Model(model.Node{}).
			Where("id = ? AND COALESCE(fw_ssh_port_custom, ?) = ?", nodeID, false, false).
			Update("fw_ssh_port", hello.SSHPort).Error
	}
	if err := db.Model(model.Node{}).Where("id = ?", nodeID).Updates(updates).Error; err != nil {
		logger.Warningf("agenthub: failed to update hello state for node %d: %v", nodeID, err)
	}
	if !isAgentVersionBelow209(hello.AgentVersion) {
		_ = db.Model(model.Node{}).
			Where("id = ? AND endpoint_sync_state = ?", nodeID, "upgrade_required").
			Updates(map[string]any{
				"endpoint_sync_state": "",
				"endpoint_sync_error": "",
			}).Error
	}
	if helloHostCascade != nil && helloHostCascade.hasUpdates() {
		helloHostCascade.dispatch(context.Background())
	}
	s.reconcileAgentUpgradeOnHello(nodeID, hello)
	s.checkAndTriggerAgentConvergence(nodeID, hello.AppliedRev)
	FlushPanelBroadcastNowAsync(panelBroadcastNodes | panelBroadcastAlerts)
}

func (s *NodeService) HandleAgentHeartbeat(_ context.Context, nodeID int, remoteIP string, rttMs int, hb agentproto.HeartbeatPayload) {
	now := time.Now().Unix()
	updates := map[string]any{
		"status":           "online",
		"last_heartbeat":   now,
		"latency_ms":       rttMs,
		"agent_version":    hb.AgentVersion,
		"panel_version":    hb.AgentVersion,
		"xray_version":     hb.XrayVersion,
		"xray_state":       hb.XrayState,
		"xray_error":       hb.XrayError,
		"applied_rev":      hb.AppliedRev,
		"os":               hb.OS,
		"firewall_backend": hb.FirewallBackend,
		"remote_ip":        remoteIP,
		"last_error":       "",
	}
	if hb.FirewallHash != "" {
		updates["fw_applied_hash"] = hb.FirewallHash
	}
	if strings.TrimSpace(hb.ActiveMasterURL) != "" {
		updates["active_master_url"] = strings.TrimSpace(hb.ActiveMasterURL)
	}
	if hb.NodeGuid != "" {
		updates["guid"] = hb.NodeGuid
		s.warnOnDuplicateGuid(nodeID, hb.NodeGuid)
	}
	db := database.GetDB()
	if hb.SSHPort >= 1 && hb.SSHPort <= 65535 {
		_ = db.Model(model.Node{}).
			Where("id = ? AND COALESCE(fw_ssh_port_custom, ?) = ?", nodeID, false, false).
			Update("fw_ssh_port", hb.SSHPort).Error
	}
	if err := db.Model(model.Node{}).Where("id = ?", nodeID).Updates(updates).Error; err != nil {
		logger.Warningf("agenthub: failed to update heartbeat for node %d: %v", nodeID, err)
	}
	s.checkAndTriggerAgentConvergence(nodeID, hb.AppliedRev)
	ScheduleNodesBroadcastCoalesced()
}

func (s *NodeService) HandleAgentOffline(nodeID int, reason string) {
	s.notifyAgentUpgradeOffline(nodeID)
	clearAgentLiveTraffic(nodeID)
	clearAgentOnlineUsers(nodeID)
	(&InboundService{}).ClearNodeOnlineClients(nodeID)
	status := "offline"
	if reason == "Agent 需要升级" {
		status = "upgrade_required"
	}
	err := database.GetDB().Model(model.Node{}).
		Where("id = ?", nodeID).
		Updates(map[string]any{
			"status":     status,
			"last_error": reason,
		}).Error
	if err != nil {
		logger.Warningf("agenthub: failed to mark node %d offline: %v", nodeID, err)
	}
	FlushPanelBroadcastNowAsync(panelBroadcastNodes | panelBroadcastAlerts)
}

func (s *NodeService) HandleAgentTraffic(_ context.Context, nodeID int, sample agentproto.TrafficSamplePayload) error {
	inboundSvc := InboundService{}
	if sample.SampleUUID != "" && (len(sample.Traffics) > 0 || len(sample.ClientTraffics) > 0) {
		needRestart, clientsDisabled, err := inboundSvc.AddAgentTrafficBatch(
			nodeID,
			sample.SampleUUID,
			sample.Traffics,
			sample.ClientTraffics,
		)
		if err != nil {
			return err
		}
		if clientsDisabled {
			websocket.BroadcastInvalidate(websocket.MessageTypeInbounds)
			websocket.BroadcastInvalidate(websocket.MessageTypeClients)
		}
		if needRestart {
			(&XrayService{}).SetToNeedRestart()
		}
		for _, tr := range sample.Traffics {
			if tr != nil && tr.IsInbound && strings.HasPrefix(tr.Tag, "fwd-") && (tr.Up > 0 || tr.Down > 0) {
				ScheduleForwardsBroadcastCoalesced()
				break
			}
		}
	}

	deltaActive := make(map[string]bool, len(sample.ClientTraffics))
	activeEmails := make([]string, 0, len(sample.ClientTraffics)+len(sample.OnlineUsers))
	for _, ct := range sample.ClientTraffics {
		if ct == nil || ct.Email == "" || ct.Up+ct.Down <= 0 {
			continue
		}
		if !deltaActive[ct.Email] {
			deltaActive[ct.Email] = true
			activeEmails = append(activeEmails, ct.Email)
		}
	}
	idleOnline := make([]string, 0, len(sample.OnlineUsers))
	for _, u := range sample.OnlineUsers {
		if u.Email == "" {
			continue
		}
		if !deltaActive[u.Email] {
			deltaActive[u.Email] = true
			activeEmails = append(activeEmails, u.Email)
			idleOnline = append(idleOnline, u.Email)
		}
	}
	if len(idleOnline) > 0 {
		if err := inboundSvc.BumpClientsLastOnline(idleOnline); err != nil {
			logger.Warningf("agenthub: bump last online for node %d failed: %v", nodeID, err)
		}
	}

	var nodeKey string
	if n, err := s.GetById(nodeID); err == nil && n != nil {
		if sample.NodeGuid != "" && n.Guid == "" {
			n.Guid = sample.NodeGuid
			_ = database.GetDB().Model(model.Node{}).Where("id = ?", nodeID).Update("guid", sample.NodeGuid).Error
		}
		nodeKey = effectiveNodeKey(n)
		if nodeKey != "" {
			if len(activeEmails) > 0 {
				inboundSvc.SetNodeOnlineTree(nodeID, map[string][]string{nodeKey: activeEmails})
			} else {
				inboundSvc.SetNodeOnlineTree(nodeID, map[string][]string{})
			}
		}
	}

	recordAgentOnlineUsers(nodeID, nodeKey, sample.OnlineUsers)
	recordAgentLiveTraffic(nodeID, sample.Traffics, sample.ClientTraffics)
	return nil
}

func (s *NodeService) UpgradeAgentXray(ctx context.Context, nodeID int, version string) (*model.Node, error) {
	if nodeID <= 0 {
		return nil, common.NewError("invalid node id")
	}
	ver := strings.TrimSpace(version)
	if ver != "" && !strings.HasPrefix(ver, "v") {
		ver = "v" + ver
	}
	if !nodeXrayVersionRegex.MatchString(ver) {
		return nil, common.NewError("invalid xray version:", version)
	}
	targetNode, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if targetNode.IsExternal() {
		return nil, common.NewError("自定义前置机不运行 Xray")
	}
	if targetNode.IsLocal() {
		targetNode.XrayVersion = (&XrayService{}).GetXrayVersion()
	}
	if strings.TrimPrefix(strings.TrimSpace(targetNode.XrayVersion), "v") == strings.TrimPrefix(ver, "v") {
		return nil, common.NewErrorf("当前已是 Xray %s，无需重复切换", ver)
	}
	if targetNode.IsLocal() {
		if upErr := (&ServerService{}).UpdateXray(ver); upErr != nil {
			return nil, xrayPreflightError(upErr)
		}
		targetNode.XrayVersion = (&XrayService{}).GetXrayVersion()
		if targetNode.InboundTags == nil {
			targetNode.InboundTags = []string{}
		}
		s.BroadcastNodesIfConnected()
		return targetNode, nil
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return nil, common.NewError("node agent is offline")
	}
	if targetNode.ConfigDirty || targetNode.ConfigRev != targetNode.AppliedRev {
		if syncErr := s.SyncAgentNode(ctx, nodeID); syncErr != nil {
			return nil, syncErr
		}
	}

	var res agentproto.UpgradeXrayResult
	err = hub.Call(ctx, nodeID, agentproto.MethodUpgradeXray, agentproto.UpgradeXrayRequest{
		Version: ver,
	}, &res)
	db := database.GetDB()
	if err != nil {
		err = xrayPreflightError(err)
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Update("last_error", err.Error()).Error
		s.BroadcastNodesIfConnected()
		return nil, err
	}

	updates := map[string]any{
		"last_error": "",
	}
	if res.XrayVersion != "" {
		updates["xray_version"] = res.XrayVersion
	}
	if res.XrayState != "" {
		updates["xray_state"] = res.XrayState
		updates["xray_error"] = res.XrayError
	}
	_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(updates).Error

	updated, getErr := s.GetById(nodeID)
	if getErr != nil {
		return nil, getErr
	}
	if updated.InboundTags == nil {
		updated.InboundTags = []string{}
	}
	s.BroadcastNodesIfConnected()
	return updated, nil
}

var outboundConfigTag = regexp.MustCompile(`failed to build outbound config with tag ([^<>\r\n]{1,100}) >`)

func xrayPreflightError(err error) error {
	raw := err.Error()
	if !strings.Contains(raw, "config test failed") && !strings.Contains(raw, "failed config test") &&
		!strings.Contains(raw, "failed the config check") && !strings.Contains(raw, "failed to build outbound config") {
		return err
	}
	detail := "请检查目标版本支持的配置格式"
	if strings.Contains(raw, `SOCKS outbound "settings.servers"`) {
		detail = "目标版本不支持旧版 SOCKS5 settings.servers，请在出站与分流中保存并下发新版配置"
	}
	if match := outboundConfigTag.FindStringSubmatch(raw); match != nil {
		return common.NewErrorf("Xray 配置预检失败，出站「%s」配置不兼容，%s", strings.TrimSpace(match[1]), detail)
	}
	return common.NewErrorf("Xray 配置预检失败，%s", detail)
}
