package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/util/netsafe"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/web/runtime"
	"github.com/whjacksonli/xmb/v2/internal/web/websocket"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

const (
	defaultNodeAPIJSON    = `{"tag":"api","services":["HandlerService","LoggerService","StatsService","RoutingService"]}`
	defaultNodePolicyJSON = `{"system":{"statsInboundDownlink":true,"statsInboundUplink":true,"statsOutboundDownlink":true,"statsOutboundUplink":true},"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true,"statsUserOnline":true}}}`
)

var nodeXrayVersionRegex = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

func resolveAgentInstallScriptURL() string {
	return "https://raw.githubusercontent.com/" + config.GetRepository() + "/main/install-agent.sh"
}

func buildAgentInstallCommandPrefix() string {
	bashCmd := "sudo bash -s --"
	if customRepo, ok := config.GetCustomRepository(); ok {
		bashCmd = "sudo env XMB_REPO=" + shellSingleQuote(customRepo) + " bash -s --"
	}
	return fmt.Sprintf("curl -fsSL %s | %s", resolveAgentInstallScriptURL(), bashCmd)
}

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
		if err := database.GetDB().Create(n).Error; err != nil {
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
	if err := database.GetDB().Create(n).Error; err != nil {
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

func (s *NodeService) buildProvisionResult(n *model.Node, plainToken string, reqHost string, reqTLS bool) *AgentNodeProvisionResult {
	masterKey, _ := (&SettingService{}).GetMasterPublicKey()
	mode, primary, fallbacks := s.ResolveAgentEndpoints(reqHost, reqTLS)
	tok := plainToken
	if tok == "" {
		tok = "<NODE_TOKEN>"
	}
	cmd := fmt.Sprintf("%s --master %s --token %s",
		buildAgentInstallCommandPrefix(),
		shellSingleQuote(primary.MasterURL),
		shellSingleQuote(tok),
	)
	if masterKey != "" {
		cmd += " --master-key " + shellSingleQuote(masterKey)
	}
	if primary.CertSha256 != "" {
		cmd += " --pin " + shellSingleQuote(primary.CertSha256)
	} else {
		cmd += " --no-pin"
	}
	if primary.InsecureSkipTLSVerify {
		cmd += " --insecure-tls"
	}
	for _, fb := range fallbacks {
		cmd += " --fallback-master " + shellSingleQuote(fb.MasterURL)
		if fb.CertSha256 != "" {
			cmd += " --fallback-pin " + shellSingleQuote(fb.CertSha256)
		} else {
			cmd += " --fallback-no-pin"
		}
		if fb.InsecureSkipTLSVerify {
			cmd += " --fallback-insecure-tls"
		}
	}
	return &AgentNodeProvisionResult{
		Node:                  n,
		NodeToken:             plainToken,
		MasterWsUrl:           primary.MasterURL,
		MasterPublicKey:       masterKey,
		CertSha256:            primary.CertSha256,
		InsecureSkipTLSVerify: primary.InsecureSkipTLSVerify,
		InstallCommand:        cmd,
		ConnectMode:           mode,
		UsePin:                primary.CertSha256 != "",
		Fallbacks:             fallbacks,
	}
}

func shellSingleQuote(val string) string {
	return "'" + strings.ReplaceAll(val, "'", "'\\''") + "'"
}

func (s *NodeService) ResolveAgentEndpoints(reqHost string, reqTLS bool) (string, agentproto.MasterEndpoint, []agentproto.MasterEndpoint) {
	settings := SettingService{}
	mode, _ := settings.GetAgentConnectMode()
	publicBaseURL, _ := settings.GetPublicBaseURL()
	agentDirectHost, _ := settings.GetAgentDirectHost()
	webDomain, _ := settings.GetWebDomain()
	panelPort, _ := settings.GetPort()
	certFile, _ := settings.GetCertFile()
	keyFile, _ := settings.GetKeyFile()
	basePath, _ := settings.GetBasePath()
	agentPath, _ := settings.GetAgentPath()

	prefix := normalizeBasePath(basePath)
	hasCert := strings.TrimSpace(certFile) != "" && strings.TrimSpace(keyFile) != ""
	masterKey, _ := settings.GetMasterPublicKey()
	fallbackPin := ""
	if masterKey == "" {
		fallbackPin = s.readMasterCertPin()
	}

	var cdnEp agentproto.MasterEndpoint
	var cdnHost string
	hasCDN := false
	if parsedBase, err := url.Parse(strings.TrimSpace(publicBaseURL)); err == nil &&
		(parsedBase.Scheme == "http" || parsedBase.Scheme == "https") &&
		parsedBase.Host != "" &&
		parsedBase.Hostname() != "" {
		wsScheme := "ws"
		if strings.EqualFold(parsedBase.Scheme, "https") {
			wsScheme = "wss"
		}
		cdnEp = agentproto.MasterEndpoint{
			MasterURL:  fmt.Sprintf("%s://%s%s%s/ws", wsScheme, parsedBase.Host, prefix, agentPath),
			CertSha256: "",
		}
		cdnHost = strings.ToLower(strings.TrimSpace(parsedBase.Hostname()))
		hasCDN = true
	}

	directScheme := "ws"
	if hasCert || reqTLS {
		directScheme = "wss"
	}
	directHostCandidate := strings.TrimSpace(agentDirectHost)
	if directHostCandidate == "" {
		directHostCandidate = strings.TrimSpace(webDomain)
	}
	directHostPort := strings.TrimSpace(reqHost)
	if directHostCandidate != "" {
		if normHost, err := netsafe.NormalizeHost(directHostCandidate); err == nil && normHost != "" {
			if panelPort > 0 && !isDefaultPortForWSScheme(directScheme, panelPort) {
				directHostPort = net.JoinHostPort(normHost, strconv.Itoa(panelPort))
			} else {
				directHostPort = normHost
			}
		}
	}
	if directHostPort == "" {
		if panelPort > 0 {
			directHostPort = net.JoinHostPort("127.0.0.1", strconv.Itoa(panelPort))
		} else {
			directHostPort = "127.0.0.1:2053"
		}
	}
	directEp := agentproto.MasterEndpoint{
		MasterURL:             fmt.Sprintf("%s://%s%s%s/ws", directScheme, directHostPort, prefix, agentPath),
		CertSha256:            fallbackPin,
		InsecureSkipTLSVerify: directScheme == "wss" && masterKey != "" && directNeedsInsecureTLS(certFile, directHostPort),
	}

	hasExplicitDirectForCDN := false
	if strings.TrimSpace(agentDirectHost) != "" {
		hasExplicitDirectForCDN = true
	} else if wd := strings.TrimSpace(webDomain); wd != "" && cdnHost != "" {
		if normWD, err := netsafe.NormalizeHost(wd); err == nil && normWD != "" && !strings.EqualFold(normWD, cdnHost) {
			hasExplicitDirectForCDN = true
		}
	}

	if mode == "cdn" && hasCDN {
		var fallbacks []agentproto.MasterEndpoint
		if hasExplicitDirectForCDN && !sameMasterEndpoint(directEp, cdnEp) {
			fallbacks = []agentproto.MasterEndpoint{directEp}
		}
		return "cdn", cdnEp, fallbacks
	}

	var fallbacks []agentproto.MasterEndpoint
	if hasCDN && !sameMasterEndpoint(cdnEp, directEp) {
		fallbacks = []agentproto.MasterEndpoint{cdnEp}
	}
	return "direct", directEp, fallbacks
}

func sameMasterEndpoint(a, b agentproto.MasterEndpoint) bool {
	return a.MasterURL == b.MasterURL &&
		a.CertSha256 == b.CertSha256 &&
		a.InsecureSkipTLSVerify == b.InsecureSkipTLSVerify
}

func directNeedsInsecureTLS(certFile string, directHost string) bool {
	trimmedCert := strings.TrimSpace(certFile)
	if trimmedCert == "" {
		return false
	}
	host := strings.TrimSpace(directHost)
	if host == "" {
		return true
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if net.ParseIP(host) != nil {
		return true
	}
	raw, err := os.ReadFile(trimmedCert)
	if err != nil {
		return true
	}
	var certs []*x509.Certificate
	rest := raw
	for len(rest) > 0 {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, parseErr := x509.ParseCertificate(block.Bytes)
		if parseErr != nil {
			return true
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return true
	}
	leaf := certs[0]
	if err := leaf.VerifyHostname(host); err != nil {
		return true
	}
	if bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		return true
	}
	intermediates := x509.NewCertPool()
	for _, c := range certs[1:] {
		intermediates.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		DNSName:       host,
		Intermediates: intermediates,
	}); err != nil {
		return true
	}
	return false
}

func isDefaultPortForWSScheme(scheme string, port int) bool {
	return (scheme == "wss" && port == 443) || (scheme == "ws" && port == 80)
}

func (s *NodeService) readMasterCertPin() string {
	settings := SettingService{}
	certFile, err := settings.GetCertFile()
	if err != nil || strings.TrimSpace(certFile) == "" {
		return ""
	}
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return ""
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(cert.Raw)
	return base64.StdEncoding.EncodeToString(sum[:])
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
	if targetNode, nErr := s.GetById(nodeID); nErr == nil && targetNode != nil {
		if targetNode.IsExternal() {
			return nil, common.NewError("自定义前置机不运行 Xray")
		}
		if targetNode.IsLocal() {
			if upErr := (&ServerService{}).UpdateXray(ver); upErr != nil {
				return nil, upErr
			}
			updatedLocal, getErr := s.GetById(nodeID)
			if getErr != nil {
				return nil, getErr
			}
			if updatedLocal.InboundTags == nil {
				updatedLocal.InboundTags = []string{}
			}
			s.BroadcastNodesIfConnected()
			return updatedLocal, nil
		}
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return nil, common.NewError("node agent is offline")
	}

	var res agentproto.UpgradeXrayResult
	err := hub.Call(ctx, nodeID, agentproto.MethodUpgradeXray, agentproto.UpgradeXrayRequest{
		Version: ver,
	}, &res)
	db := database.GetDB()
	if err != nil {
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

const (
	agentEndpointUnsupportedMsg = "该 Agent 版本过旧，不支持在线切换接入地址，请在被控 VPS 上重跑一次安装命令"
	agentEndpointNeeds209Msg    = "当前接入地址启用了 Ed25519 主机密钥与跳过 TLS 域名校验，该节点 Agent 版本低于 2.0.9，请先点击「升级 Agent」升至 2.0.9+ 后再同步接入地址"
)

func endpointRequiresInsecureMasterKey(req agentproto.UpdateMasterEndpointsRequest) bool {
	if strings.TrimSpace(req.MasterKey) == "" {
		return false
	}
	if req.InsecureSkipTLSVerify {
		return true
	}
	for _, fb := range req.Fallbacks {
		if fb.InsecureSkipTLSVerify {
			return true
		}
	}
	return false
}

func isAgentVersionBelow209(agentVersion string) bool {
	trimmed := strings.TrimSpace(agentVersion)
	if trimmed == "" {
		return true
	}
	if strings.HasPrefix(trimmed, "dev+") || trimmed == "dev" {
		return false
	}
	cmp, ok := compareAgentSemver(trimmed, "2.0.9")
	return ok && cmp < 0
}

func (s *NodeService) UpdateAgentMasterEndpoints(ctx context.Context, nodeID int, reqHost string, reqTLS bool) (*model.Node, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsLocal() || node.IsExternal() {
		return nil, common.NewError("该节点类型不支持下发 Agent 接入地址")
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return nil, common.NewError("node agent is offline")
	}

	masterKey, _ := (&SettingService{}).GetMasterPublicKey()
	_, primary, fallbacks := s.ResolveAgentEndpoints(reqHost, reqTLS)
	req := agentproto.UpdateMasterEndpointsRequest{
		MasterURL:             primary.MasterURL,
		CertSha256:            primary.CertSha256,
		MasterKey:             masterKey,
		InsecureSkipTLSVerify: primary.InsecureSkipTLSVerify,
		Fallbacks:             fallbacks,
	}
	db := database.GetDB()
	if endpointRequiresInsecureMasterKey(req) && isAgentVersionBelow209(node.AgentVersion) {
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
			"endpoint_sync_state": "upgrade_required",
			"endpoint_sync_error": agentEndpointNeeds209Msg,
		}).Error
		s.BroadcastNodesIfConnected()
		return nil, common.NewError(agentEndpointNeeds209Msg)
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
	}

	var res agentproto.UpdateMasterEndpointsResult
	callErr := hub.Call(ctx, nodeID, agentproto.MethodUpdateMasterEndpoints, req, &res)
	switch {
	case callErr != nil && strings.Contains(callErr.Error(), "unsupported method"):
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
			"endpoint_sync_state": "unsupported",
			"endpoint_sync_error": agentEndpointUnsupportedMsg,
		}).Error
		s.BroadcastNodesIfConnected()
		return nil, common.NewError(agentEndpointUnsupportedMsg)
	case callErr != nil:
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
			"endpoint_sync_state": "failed",
			"endpoint_sync_error": callErr.Error(),
		}).Error
		s.BroadcastNodesIfConnected()
		return nil, callErr
	default:
		updates := map[string]any{
			"endpoint_sync_state": "",
			"endpoint_sync_error": "",
		}
		if strings.TrimSpace(res.ActiveMasterURL) != "" {
			updates["active_master_url"] = strings.TrimSpace(res.ActiveMasterURL)
		}
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(updates).Error
	}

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

func (s *NodeService) UpdateAllOnlineAgentsMasterEndpoints(ctx context.Context, reqHost string, reqTLS bool) (*AgentEndpointsBatchResult, error) {
	nodes, err := s.GetAll()
	if err != nil {
		return nil, err
	}
	hub := agenthub.GetGlobal()
	result := &AgentEndpointsBatchResult{
		Items: make([]AgentEndpointsBatchItem, 0),
	}
	for _, n := range nodes {
		if n == nil || !n.IsAgent() {
			continue
		}
		if !n.Enable || hub == nil || !hub.IsOnline(n.Id) {
			result.Offline++
			result.Items = append(result.Items, AgentEndpointsBatchItem{
				NodeID:   n.Id,
				NodeName: n.Name,
				Status:   "offline",
			})
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		_, callErr := s.UpdateAgentMasterEndpoints(callCtx, n.Id, reqHost, reqTLS)
		cancel()
		switch {
		case callErr == nil:
			result.Updated++
			result.Items = append(result.Items, AgentEndpointsBatchItem{
				NodeID:   n.Id,
				NodeName: n.Name,
				Status:   "updated",
			})
		case strings.Contains(callErr.Error(), "重跑一次安装命令"):
			result.Unsupported++
			result.Items = append(result.Items, AgentEndpointsBatchItem{
				NodeID:   n.Id,
				NodeName: n.Name,
				Status:   "unsupported",
				Error:    callErr.Error(),
			})
		default:
			result.Failed++
			result.Items = append(result.Items, AgentEndpointsBatchItem{
				NodeID:   n.Id,
				NodeName: n.Name,
				Status:   "failed",
				Error:    callErr.Error(),
			})
		}
	}
	return result, nil
}

func (s *NodeService) checkAndTriggerAgentConvergence(nodeID int, agentAppliedRev int64) {
	var row model.Node
	err := database.GetDB().Model(model.Node{}).
		Select("id", "enable", "mode", "config_rev", "config_dirty").
		Where("id = ?", nodeID).
		First(&row).Error
	if err != nil || !row.Enable || row.IsExternal() {
		return
	}
	if row.ConfigDirty || row.ConfigRev == 0 || agentAppliedRev != row.ConfigRev {
		if hub := agenthub.GetGlobal(); hub != nil {
			hub.TriggerSync(nodeID)
		}
	}
}

func (s *NodeService) BroadcastNodesIfConnected() {
	FlushPanelBroadcastNow(panelBroadcastNodes | panelBroadcastAlerts)
}

func (s *NodeService) TriggerDirtyAgentSyncs() {
	hub := agenthub.GetGlobal()
	if hub == nil {
		return
	}
	var ids []int
	err := database.GetDB().Model(model.Node{}).
		Where("enable = ? AND COALESCE(mode, '') <> ? AND (mode = ? OR agent_token_hash <> '') AND config_dirty = ?", true, "external", "agent", true).
		Pluck("id", &ids).Error
	if err != nil {
		return
	}
	for _, id := range ids {
		if hub.IsOnline(id) {
			hub.TriggerSync(id)
		}
	}
}

func (s *NodeService) SyncAgentNode(ctx context.Context, nodeID int) error {
	hub := agenthub.GetGlobal()
	if hub == nil {
		return errors.New("agent hub unavailable")
	}
	db := database.GetDB()
	var n model.Node
	if err := db.Where("id = ?", nodeID).First(&n).Error; err != nil {
		return err
	}
	if !n.Enable || n.IsExternal() {
		return nil
	}
	rev := n.ConfigRev
	dirtyAt := n.ConfigDirtyAt
	if rev <= 0 {
		rev = 1
		_ = db.Model(model.Node{}).Where("id = ? AND config_rev <= 0", nodeID).Update("config_rev", rev).Error
	}
	cfg, err := s.BuildNodeXrayConfig(nodeID)
	if err != nil {
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Update("last_error", err.Error()).Error
		s.BroadcastNodesIfConnected()
		return err
	}

	probes := (&ForwardService{}).BuildNodeProbeTargets(nodeID)
	var res agentproto.SyncConfigResult
	err = hub.Call(ctx, nodeID, agentproto.MethodSyncConfig, agentproto.SyncConfigRequest{
		ConfigRev: rev,
		Config:    cfg,
		Probes:    probes,
	}, &res)
	if err != nil {
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Update("last_error", err.Error()).Error
		s.BroadcastNodesIfConnected()
		return err
	}

	updates := map[string]any{
		"last_error": "",
	}
	if res.XrayState != "" {
		updates["xray_state"] = res.XrayState
		updates["xray_error"] = res.XrayError
	}
	if res.AppliedRev > 0 {
		updates["applied_rev"] = res.AppliedRev
		_ = db.Model(model.Node{}).
			Where("id = ? AND COALESCE(applied_rev, 0) <= ?", nodeID, res.AppliedRev).
			Updates(updates).Error
	} else {
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(updates).Error
	}
	if res.AppliedRev == rev {
		_ = db.Model(model.Node{}).
			Where("id = ? AND config_dirty_at = ? AND config_rev = ?", nodeID, dirtyAt, rev).
			Update("config_dirty", false).Error
	}
	_ = s.MarkNodeInboundsAdopted(nodeID)

	var after model.Node
	if err := db.Model(model.Node{}).Select("config_rev", "config_dirty").Where("id = ?", nodeID).First(&after).Error; err == nil {
		if after.ConfigDirty || after.ConfigRev != res.AppliedRev {
			hub.TriggerSync(nodeID)
		}
	}
	s.BroadcastNodesIfConnected()
	return nil
}

func (s *NodeService) BuildNodeXrayConfig(nodeID int) (*xray.Config, error) {
	var setting *model.NodeXraySetting
	var stored model.NodeXraySetting
	if err := database.GetDB().Where("node_id = ?", nodeID).First(&stored).Error; err == nil {
		setting = &stored
	} else {
		setting = &model.NodeXraySetting{
			NodeID:    nodeID,
			Outbounds: defaultNodeOutboundsJSON,
			Routing:   defaultNodeRoutingJSON,
		}
	}
	return s.buildNodeXrayConfigWithSetting(nodeID, setting)
}

func (s *NodeService) buildNodeXrayConfigWithSetting(nodeID int, setting *model.NodeXraySetting) (*xray.Config, error) {
	db := database.GetDB()
	quotaSuspended := IsNodeQuotaSuspended(nodeID)
	var inbounds []*model.Inbound
	if !quotaSuspended {
		if err := db.Model(model.Inbound{}).
			Preload("ClientStats").
			Where("node_id = ? AND enable = ?", nodeID, true).
			Order("id asc").
			Find(&inbounds).Error; err != nil {
			return nil, err
		}
	}

	inboundSvc := InboundService{}
	builtInbounds := make([]xray.InboundConfig, 0, len(inbounds))

	for _, inbound := range inbounds {
		clone := *inbound
		if err := normalizeVlessFallbacks(&clone); err != nil {
			return nil, err
		}
		if err := validateVlessManagedFallbacks(nil, &clone); err != nil {
			return nil, err
		}

		settings := map[string]any{}
		_ = json.Unmarshal([]byte(clone.Settings), &settings)

		dbClients, listErr := inboundSvc.clientService.ListForInbound(nil, clone.Id)
		if listErr != nil {
			return nil, listErr
		}
		enableMap := make(map[string]bool, len(clone.ClientStats))
		for _, ct := range clone.ClientStats {
			enableMap[ct.Email] = ct.Enable
		}

		var finalClients []any
		for i := range dbClients {
			c := dbClients[i]
			if en, exists := enableMap[c.Email]; exists && !en {
				continue
			}
			if !c.Enable {
				continue
			}
			flow := c.Flow
			if flow == "xtls-rprx-vision-udp443" {
				flow = "xtls-rprx-vision"
			}
			entry := map[string]any{"email": c.Email}
			switch clone.Protocol {
			case model.VLESS:
				if c.ID != "" {
					entry["id"] = c.ID
				}
				if flow != "" {
					entry["flow"] = flow
				}
				if c.Reverse != nil {
					entry["reverse"] = c.Reverse
				}
			case model.VMESS:
				if c.ID != "" {
					entry["id"] = c.ID
				}
				if c.Security != "" {
					entry["security"] = c.Security
				}
			case model.Trojan:
				if c.Password != "" {
					entry["password"] = c.Password
				}
				if flow != "" {
					entry["flow"] = flow
				}
			case model.Shadowsocks:
				if c.Password != "" {
					entry["password"] = c.Password
				}
			case model.Hysteria:
				if c.Auth != "" {
					entry["auth"] = c.Auth
				}
			}
			finalClients = append(finalClients, entry)
		}

		_, hadClients := settings["clients"]
		mutated := hadClients || len(finalClients) > 0
		if mutated {
			settings["clients"] = finalClients
		}

		if clone.Protocol == model.Shadowsocks && xray.LockShadowsocks2022(settings) {
			mutated = true
		}
		if clone.Protocol == model.VLESS {
			if _, hasEnc := settings["encryption"]; hasEnc {
				delete(settings, "encryption")
				mutated = true
			}
		}
		if inboundCanHostFallbacks(&clone) {
			fallbacks, fbErr := inboundSvc.fallbackService.BuildFallbacksJSON(nil, clone.Id)
			if fbErr != nil {
				return nil, fbErr
			}
			if len(fallbacks) > 0 {
				generic := make([]any, 0, len(fallbacks))
				for _, f := range fallbacks {
					generic = append(generic, f)
				}
				settings["fallbacks"] = generic
				mutated = true
			}
		}
		if mutated {
			modifiedSettings, err := json.MarshalIndent(settings, "", "  ")
			if err != nil {
				return nil, err
			}
			clone.Settings = string(modifiedSettings)
		}

		if upgraded, changed := database.RewriteStreamXdnsCompat(clone.StreamSettings); changed {
			clone.StreamSettings = upgraded
		}
		if len(clone.StreamSettings) > 0 {
			var stream map[string]any
			if json.Unmarshal([]byte(clone.StreamSettings), &stream) == nil && stream != nil {
				if tlsSettings, ok := stream["tlsSettings"].(map[string]any); ok {
					delete(tlsSettings, "settings")
				}
				if realitySettings, ok := stream["realitySettings"].(map[string]any); ok {
					delete(realitySettings, "settings")
				}
				delete(stream, "externalProxy")
				if len(finalMaskRealityTcpMasks(stream)) > 0 {
					delete(stream, "finalmask")
				}
				liftXhttpSessionIDKeys(stream)
				if newStream, mErr := json.MarshalIndent(stream, "", "  "); mErr == nil {
					clone.StreamSettings = string(newStream)
				}
			}
			clone.StreamSettings = runtime.PrepareInboundStreamForAgent(clone.StreamSettings)
		}

		builtInbounds = append(builtInbounds, *clone.GenXrayInboundConfig())
	}

	if !quotaSuspended {
		var activeForwards []model.Forward
		if err := db.Where("relay_node_id = ? AND enable = ? AND auto_disabled = ?", nodeID, true, false).
			Order("id asc").
			Find(&activeForwards).Error; err != nil {
			return nil, err
		}
		for i := range activeForwards {
			builtInbounds = append(builtInbounds, *activeForwards[i].GenXrayInboundConfig())
		}
	}

	cfg := &xray.Config{
		LogConfig:       json_util.RawMessage(`{"loglevel":"warning","access":"","error":""}`),
		API:             ensureAPIServices(json_util.RawMessage(defaultNodeAPIJSON)),
		Policy:          ensureStatsPolicy(json_util.RawMessage(defaultNodePolicyJSON)),
		Stats:           json_util.RawMessage(`{}`),
		InboundConfigs:  builtInbounds,
		OutboundConfigs: json_util.RawMessage(defaultNodeOutboundsJSON),
		RouterConfig:    json_util.RawMessage(`{"domainStrategy":"AsIs","rules":[{"type":"field","inboundTag":["api"],"outboundTag":"api"},{"type":"field","ip":["geoip:private"],"outboundTag":"blocked"}]}`),
	}
	if err := applyNodeXraySettingToConfig(cfg, setting, builtInbounds); err != nil {
		return nil, err
	}
	return cfg, nil
}
