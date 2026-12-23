package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/realityscan"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/util/netpolicy"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/xray"
	"github.com/whjacksonli/xmb/v2/internal/xrayprobe"
)

const (
	defaultNodeOutboundsJSON = `[{"protocol":"freedom","tag":"direct"},{"protocol":"blackhole","tag":"blocked"}]`
	defaultNodeRoutingJSON   = `{"domainStrategy":"AsIs","rules":[{"type":"field","ip":["geoip:private"],"outboundTag":"blocked"}]}`
)

type NodeXraySettingInput struct {
	Outbounds json.RawMessage `json:"outbounds"`
	Routing   json.RawMessage `json:"routing"`
	DNS       json.RawMessage `json:"dns,omitempty"`
}

type NodeXraySaveResult struct {
	Setting   *model.NodeXraySetting `json:"setting"`
	Synced    bool                   `json:"synced"`
	ConfigRev int64                  `json:"configRev"`
	Message   string                 `json:"message"`
}

type NodeConfigTestResult struct {
	OK     bool   `json:"ok"`
	Output string `json:"output"`
}

type NodeOutboundTestInput struct {
	Outbound     json.RawMessage `json:"outbound"`
	AllOutbounds json.RawMessage `json:"allOutbounds,omitempty"`
	URL          string          `json:"url,omitempty"`
	TimeoutMs    int             `json:"timeoutMs,omitempty"`
}

type NodeOutboundTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs,omitempty"`
	Status    int    `json:"status,omitempty"`
	EgressIP  string `json:"egressIp,omitempty"`
	Country   string `json:"country,omitempty"`
	Error     string `json:"error,omitempty"`
}

type NodeTailLogResult struct {
	Lines   []string `json:"lines"`
	Offline bool     `json:"offline"`
}

func (s *NodeService) GetNodeXraySetting(nodeID int) (*model.NodeXraySetting, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不运行 Xray，无出站与分流配置")
	}

	var row model.NodeXraySetting
	err = database.GetDB().Where("node_id = ?", nodeID).First(&row).Error
	if err == nil {
		normalizedOutbounds, nErr := normalizeNodeOutboundsJSON(row.Outbounds)
		if nErr == nil {
			row.Outbounds = normalizedOutbounds
		}
		normalizedRouting, rErr := normalizeNodeRoutingUserJSON(row.Routing)
		if rErr == nil {
			row.Routing = normalizedRouting
		}
		return &row, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	if node.IsLocal() {
		return buildLocalDefaultNodeXraySetting(nodeID)
	}
	return &model.NodeXraySetting{
		NodeID:    nodeID,
		Outbounds: defaultNodeOutboundsJSON,
		Routing:   defaultNodeRoutingJSON,
		DNS:       "",
	}, nil
}

func buildLocalDefaultNodeXraySetting(nodeID int) (*model.NodeXraySetting, error) {
	tpl, err := (&SettingService{}).GetXrayConfigTemplate()
	if err != nil || strings.TrimSpace(tpl) == "" {
		return &model.NodeXraySetting{
			NodeID:    nodeID,
			Outbounds: defaultNodeOutboundsJSON,
			Routing:   defaultNodeRoutingJSON,
		}, nil
	}
	var parsed map[string]json.RawMessage
	if json.Unmarshal([]byte(tpl), &parsed) != nil || parsed == nil {
		return &model.NodeXraySetting{
			NodeID:    nodeID,
			Outbounds: defaultNodeOutboundsJSON,
			Routing:   defaultNodeRoutingJSON,
		}, nil
	}
	outbounds, err := normalizeNodeOutboundsJSON(string(parsed["outbounds"]))
	if err != nil {
		outbounds = defaultNodeOutboundsJSON
	}
	routing, err := normalizeNodeRoutingUserJSON(string(parsed["routing"]))
	if err != nil {
		routing = defaultNodeRoutingJSON
	}
	dns, _ := normalizeNodeDNSJSON(string(parsed["dns"]))
	return &model.NodeXraySetting{
		NodeID:    nodeID,
		Outbounds: outbounds,
		Routing:   routing,
		DNS:       dns,
	}, nil
}

func normalizeNodeOutboundsJSON(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return defaultNodeOutboundsJSON, nil
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
		return "", common.NewError("出站列表必须是 JSON 数组: ", err)
	}
	hasDirect := false
	hasBlocked := false
	seenTags := make(map[string]struct{}, len(list))
	cleaned := make([]map[string]any, 0, len(list)+2)
	for i, item := range list {
		if item == nil {
			continue
		}
		tag, _ := item["tag"].(string)
		proto, _ := item["protocol"].(string)
		tag = strings.TrimSpace(tag)
		proto = strings.TrimSpace(proto)
		if proto == "" {
			return "", common.NewError(fmt.Sprintf("第 %d 个出站缺少 protocol 字段", i+1))
		}
		if tag == "" {
			return "", common.NewError(fmt.Sprintf("第 %d 个出站 (%s) 缺少 tag 字段", i+1, proto))
		}
		if tag == "api" {
			continue
		}
		if _, dup := seenTags[tag]; dup {
			return "", common.NewError("存在重复的出站标识: ", tag)
		}
		seenTags[tag] = struct{}{}
		item["tag"] = tag
		item["protocol"] = proto
		if _, err := database.FlattenSocksOutbound(item); err != nil {
			return "", err
		}
		if tag == "direct" {
			hasDirect = true
		}
		if tag == "blocked" {
			hasBlocked = true
		}
		cleaned = append(cleaned, item)
	}
	if !hasDirect {
		cleaned = append(cleaned, map[string]any{
			"protocol": "freedom",
			"tag":      "direct",
		})
	}
	if !hasBlocked {
		cleaned = append(cleaned, map[string]any{
			"protocol": "blackhole",
			"tag":      "blocked",
		})
	}
	encoded, err := json.Marshal(cleaned)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func normalizeNodeRoutingUserJSON(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return defaultNodeRoutingJSON, nil
	}
	var routing map[string]any
	if err := json.Unmarshal([]byte(trimmed), &routing); err != nil || routing == nil {
		return "", common.NewError("路由配置必须是 JSON 对象: ", err)
	}
	ds, _ := routing["domainStrategy"].(string)
	if strings.TrimSpace(ds) == "" {
		routing["domainStrategy"] = "AsIs"
	}
	var userRules []any
	if rawRules, hasRules := routing["rules"]; hasRules && rawRules != nil {
		slice, ok := rawRules.([]any)
		if !ok {
			return "", common.NewError("routing.rules 必须是数组")
		}
		userRules = make([]any, 0, len(slice))
		for _, r := range slice {
			rm, ok := r.(map[string]any)
			if !ok {
				continue
			}
			if isSystemManagedRule(rm) {
				continue
			}
			if _, hasType := rm["type"]; !hasType {
				rm["type"] = "field"
			}
			userRules = append(userRules, rm)
		}
	} else {
		userRules = []any{}
	}
	routing["rules"] = userRules
	encoded, err := json.Marshal(routing)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func normalizeNodeDNSJSON(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return "", nil
	}
	var dnsObj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &dnsObj); err != nil || dnsObj == nil {
		return "", common.NewError("DNS 配置必须是 JSON 对象: ", err)
	}
	if len(dnsObj) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(dnsObj)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func isSystemManagedRule(rule map[string]any) bool {
	outTag, _ := rule["outboundTag"].(string)
	rawTags, ok := rule["inboundTag"].([]any)
	if !ok || len(rawTags) == 0 {
		return false
	}
	if outTag == "api" && len(rawTags) == 1 {
		if first, _ := rawTags[0].(string); first == "api" {
			return true
		}
	}
	if outTag == "direct" {
		allFwd := true
		for _, item := range rawTags {
			s, _ := item.(string)
			if !strings.HasPrefix(s, "fwd-") {
				allFwd = false
				break
			}
		}
		if allFwd {
			return true
		}
	}
	return false
}

func applyNodeXraySettingToConfig(cfg *xray.Config, setting *model.NodeXraySetting, builtInbounds []xray.InboundConfig) error {
	if cfg == nil || setting == nil {
		return nil
	}
	normOutbounds, err := normalizeNodeOutboundsJSON(setting.Outbounds)
	if err != nil {
		return err
	}
	cfg.OutboundConfigs = liftOutboundsXhttpSessionIDKeys(json_util.RawMessage(normOutbounds))

	normRouting, err := normalizeNodeRoutingUserJSON(setting.Routing)
	if err != nil {
		return err
	}
	strippedRouting := stripDisabledRules(json_util.RawMessage(normRouting))
	var routingMap map[string]any
	if err := json.Unmarshal(strippedRouting, &routingMap); err != nil || routingMap == nil {
		routingMap = map[string]any{"domainStrategy": "AsIs"}
	}
	userRules, _ := routingMap["rules"].([]any)

	var fwdTags []string
	for _, ib := range builtInbounds {
		if strings.HasPrefix(ib.Tag, "fwd-") {
			fwdTags = append(fwdTags, ib.Tag)
		}
	}

	systemRules := make([]any, 0, 2+len(userRules))
	systemRules = append(systemRules, map[string]any{
		"type":        "field",
		"inboundTag":  []string{"api"},
		"outboundTag": "api",
	})
	if len(fwdTags) > 0 {
		systemRules = append(systemRules, map[string]any{
			"type":        "field",
			"inboundTag":  fwdTags,
			"outboundTag": "direct",
		})
	}
	systemRules = append(systemRules, userRules...)
	routingMap["rules"] = systemRules

	routingBytes, err := json.Marshal(routingMap)
	if err != nil {
		return err
	}
	cfg.RouterConfig = json_util.RawMessage(routingBytes)

	normDNS, err := normalizeNodeDNSJSON(setting.DNS)
	if err != nil {
		return err
	}
	if normDNS != "" {
		cfg.DNSConfig = json_util.RawMessage(normDNS)
	} else {
		cfg.DNSConfig = nil
	}
	return nil
}

func rawFieldToString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var unquoted string
		if json.Unmarshal(trimmed, &unquoted) == nil {
			return unquoted
		}
	}
	return string(trimmed)
}

func normalizeSettingInput(nodeID int, input NodeXraySettingInput) (*model.NodeXraySetting, error) {
	outbounds, err := normalizeNodeOutboundsJSON(rawFieldToString(input.Outbounds))
	if err != nil {
		return nil, err
	}
	routing, err := normalizeNodeRoutingUserJSON(rawFieldToString(input.Routing))
	if err != nil {
		return nil, err
	}
	dns, err := normalizeNodeDNSJSON(rawFieldToString(input.DNS))
	if err != nil {
		return nil, err
	}
	return &model.NodeXraySetting{
		NodeID:    nodeID,
		Outbounds: outbounds,
		Routing:   routing,
		DNS:       dns,
	}, nil
}

func (s *NodeService) buildCandidateNodeConfig(node *model.Node, candidateSetting *model.NodeXraySetting) (*xray.Config, error) {
	if node.IsLocal() {
		cfg, err := (&XrayService{}).buildXrayConfigWithOverride(candidateSetting)
		if err != nil {
			return nil, err
		}
		return cfg, nil
	}
	return s.buildNodeXrayConfigWithSetting(node.Id, candidateSetting)
}

func (s *NodeService) TestNodeConfig(ctx context.Context, nodeID int, input *NodeXraySettingInput) (*NodeConfigTestResult, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不运行 Xray")
	}
	var candidateSetting *model.NodeXraySetting
	if input != nil {
		candidateSetting, err = normalizeSettingInput(nodeID, *input)
		if err != nil {
			return &NodeConfigTestResult{OK: false, Output: err.Error()}, nil
		}
	} else {
		candidateSetting, err = s.GetNodeXraySetting(nodeID)
		if err != nil {
			return nil, err
		}
	}

	candidateCfg, err := s.buildCandidateNodeConfig(node, candidateSetting)
	if err != nil {
		return &NodeConfigTestResult{OK: false, Output: err.Error()}, nil
	}
	rawCandidate, err := json.Marshal(candidateCfg)
	if err != nil {
		return nil, err
	}
	if checkErr := (&XraySettingService{}).CheckXrayConfig(string(rawCandidate)); checkErr != nil {
		return &NodeConfigTestResult{OK: false, Output: checkErr.Error()}, nil
	}

	if node.IsLocal() {
		binPath := xray.GetBinaryPath()
		if _, statErr := os.Stat(binPath); statErr != nil {
			return &NodeConfigTestResult{
				OK:     true,
				Output: "配置结构校验通过",
			}, nil
		}
		probeRes := xrayprobe.TestConfig(binPath, localXrayChildEnv(), config.GetBinFolderPath(), candidateCfg, 25*time.Second)
		outMsg := probeRes.Output
		if probeRes.OK && outMsg == "" {
			outMsg = "Xray 配置预检通过"
		}
		return &NodeConfigTestResult{OK: probeRes.OK, Output: outMsg}, nil
	}

	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return &NodeConfigTestResult{
			OK:     true,
			Output: "配置结构校验通过（节点当前离线，重连后将自动下发）",
		}, nil
	}

	var rpcRes agentproto.TestConfigResult
	if callErr := hub.Call(ctx, nodeID, agentproto.MethodTestConfig, agentproto.TestConfigRequest{
		Config: candidateCfg,
	}, &rpcRes); callErr != nil {
		return nil, callErr
	}
	outMsg := rpcRes.Output
	if rpcRes.OK && outMsg == "" {
		outMsg = "节点 Xray 配置预检通过"
	}
	return &NodeConfigTestResult{
		OK:     rpcRes.OK,
		Output: outMsg,
	}, nil
}

func (s *NodeService) SaveNodeXraySetting(ctx context.Context, nodeID int, input NodeXraySettingInput) (*NodeXraySaveResult, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不运行 Xray")
	}
	normalized, err := normalizeSettingInput(nodeID, input)
	if err != nil {
		return nil, err
	}

	testRes, err := s.TestNodeConfig(ctx, nodeID, &input)
	if err != nil {
		return nil, err
	}
	if !testRes.OK {
		return nil, common.NewError("Xray 配置预检未通过: ", testRes.Output)
	}

	db := database.GetDB()
	normalized.UpdatedAt = time.Now().UnixMilli()
	if node.IsLocal() {
		if err := db.Save(normalized).Error; err != nil {
			return nil, err
		}
		if err := syncLocalNodeSettingToTemplate(normalized); err != nil {
			logger.Warning("sync local node_xray_settings to xrayTemplateConfig failed:", err)
		}
		_ = db.Model(&model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
			"config_rev":   gorm.Expr("COALESCE(config_rev, 0) + 1"),
			"applied_rev":  gorm.Expr("COALESCE(config_rev, 0) + 1"),
			"config_dirty": false,
		}).Error
		xraySvc := &XrayService{}
		if xraySvc.IsXrayRunning() {
			if restartErr := xraySvc.RestartXray(false); restartErr != nil {
				return nil, restartErr
			}
		} else {
			xraySvc.SetToNeedRestart()
		}
		var updatedNode model.Node
		_ = db.Select("config_rev").Where("id = ?", nodeID).First(&updatedNode).Error
		s.BroadcastNodesIfConnected()
		return &NodeXraySaveResult{
			Setting:   normalized,
			Synced:    true,
			ConfigRev: updatedNode.ConfigRev,
			Message:   "已保存并更新主控 Xray 配置",
		}, nil
	}

	err = db.Transaction(func(tx *gorm.DB) error {
		if saveErr := tx.Save(normalized).Error; saveErr != nil {
			return saveErr
		}
		return s.MarkNodeDirtyTx(tx, nodeID)
	})
	if err != nil {
		return nil, err
	}

	var updatedNode model.Node
	_ = db.Select("config_rev").Where("id = ?", nodeID).First(&updatedNode).Error

	hub := agenthub.GetGlobal()
	if hub != nil && hub.IsOnline(nodeID) {
		if syncErr := s.SyncAgentNode(ctx, nodeID); syncErr != nil {
			return nil, syncErr
		}
		return &NodeXraySaveResult{
			Setting:   normalized,
			Synced:    true,
			ConfigRev: updatedNode.ConfigRev,
			Message:   "已通过预检并下发至节点",
		}, nil
	}

	s.BroadcastNodesIfConnected()
	return &NodeXraySaveResult{
		Setting:   normalized,
		Synced:    false,
		ConfigRev: updatedNode.ConfigRev,
		Message:   "已保存配置，节点离线，将在重连后自动同步",
	}, nil
}

func syncLocalNodeSettingToTemplate(setting *model.NodeXraySetting) error {
	settingSvc := &SettingService{}
	tpl, err := settingSvc.GetXrayConfigTemplate()
	if err != nil {
		return err
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(tpl), &root); err != nil || root == nil {
		return nil
	}
	var outbounds any
	if err := json.Unmarshal([]byte(setting.Outbounds), &outbounds); err == nil {
		root["outbounds"] = outbounds
	}
	var routing map[string]any
	if err := json.Unmarshal([]byte(setting.Routing), &routing); err == nil && routing != nil {
		userRules, _ := routing["rules"].([]any)
		rules := make([]any, 0, len(userRules)+1)
		rules = append(rules, map[string]any{
			"type":        "field",
			"inboundTag":  []string{"api"},
			"outboundTag": "api",
		})
		rules = append(rules, userRules...)
		routing["rules"] = rules
		root["routing"] = routing
	}
	if strings.TrimSpace(setting.DNS) != "" {
		var dns any
		if err := json.Unmarshal([]byte(setting.DNS), &dns); err == nil {
			root["dns"] = dns
		}
	} else {
		delete(root, "dns")
	}
	encoded, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return settingSvc.saveSetting("xrayTemplateConfig", string(encoded))
}

func (s *NodeService) TestNodeOutbound(ctx context.Context, nodeID int, input NodeOutboundTestInput) (*NodeOutboundTestResult, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不支持出站连通性测试")
	}
	allRaw := input.AllOutbounds
	if len(bytes.TrimSpace(allRaw)) == 0 {
		if st, stErr := s.GetNodeXraySetting(nodeID); stErr == nil && st != nil && st.Outbounds != "" {
			allRaw = json.RawMessage(st.Outbounds)
		}
	}
	var outbound map[string]any
	if err := json.Unmarshal([]byte(rawFieldToString(input.Outbound)), &outbound); err != nil || outbound == nil {
		return nil, common.NewError("出站 JSON 格式无效")
	}
	if _, err := database.FlattenSocksOutbound(outbound); err != nil {
		return nil, err
	}
	tested, err := json.Marshal(outbound)
	if err != nil {
		return nil, err
	}
	associated, err := normalizeNodeOutboundsJSON(rawFieldToString(allRaw))
	if err != nil {
		return nil, err
	}
	req := agentproto.TestOutboundRequest{
		Outbound:     tested,
		AllOutbounds: json.RawMessage(associated),
		URL:          strings.TrimSpace(input.URL),
		TimeoutMs:    input.TimeoutMs,
	}

	if node.IsLocal() {
		res, probeErr := xrayprobe.ProbeOutbound(xray.GetBinaryPath(), localXrayChildEnv(), config.GetBinFolderPath(), req)
		if probeErr != nil {
			return nil, probeErr
		}
		return &NodeOutboundTestResult{
			OK:        res.OK,
			LatencyMs: res.LatencyMs,
			Status:    res.Status,
			EgressIP:  res.EgressIP,
			Country:   res.Country,
			Error:     res.Error,
		}, nil
	}

	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return nil, common.NewError("节点当前离线，无法从该节点执行出站探测")
	}
	var res agentproto.TestOutboundResult
	if err := hub.Call(ctx, nodeID, agentproto.MethodTestOutbound, req, &res); err != nil {
		return nil, err
	}
	return &NodeOutboundTestResult{
		OK:        res.OK,
		LatencyMs: res.LatencyMs,
		Status:    res.Status,
		EgressIP:  res.EgressIP,
		Country:   res.Country,
		Error:     res.Error,
	}, nil
}

func (s *NodeService) ScanNodeReality(ctx context.Context, nodeID int, targetsCSV string, port int, timeoutMs int) ([]*realityscan.RealityScanResult, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不支持 REALITY 远端探测")
	}
	var tokens []string
	for raw := range strings.SplitSeq(targetsCSV, ",") {
		for line := range strings.SplitSeq(raw, "\n") {
			if t := strings.TrimSpace(line); t != "" {
				tokens = append(tokens, t)
			}
		}
	}

	if node.IsLocal() {
		var timeout time.Duration
		if timeoutMs > 0 {
			timeout = time.Duration(min(max(timeoutMs, 1000), 20000)) * time.Millisecond
		}
		return realityscan.ScanTargetList(tokens, port, timeout)
	}

	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return nil, common.NewError("节点当前离线，无法从该节点执行 REALITY 探测")
	}
	var res agentproto.ScanRealityResult
	if err := hub.Call(ctx, nodeID, agentproto.MethodScanReality, agentproto.ScanRealityRequest{
		Targets:   tokens,
		Port:      port,
		TimeoutMs: timeoutMs,
	}, &res); err != nil {
		return nil, err
	}
	if res.Results == nil {
		return []*realityscan.RealityScanResult{}, nil
	}
	return res.Results, nil
}

func (s *NodeService) GetNodeLogs(ctx context.Context, nodeID int, kind string, lines int) (*NodeTailLogResult, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不支持远程日志查看")
	}
	if lines <= 0 {
		lines = 100
	}
	if lines > 500 {
		lines = 500
	}
	normalizedKind := strings.ToLower(strings.TrimSpace(kind))

	if node.IsLocal() {
		return &NodeTailLogResult{
			Lines:   readLocalNodeLogs(normalizedKind, lines),
			Offline: false,
		}, nil
	}

	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return &NodeTailLogResult{
			Lines:   []string{},
			Offline: true,
		}, nil
	}
	var res agentproto.TailLogResult
	if err := hub.Call(ctx, nodeID, agentproto.MethodTailLog, agentproto.TailLogRequest{
		Kind:  normalizedKind,
		Lines: lines,
	}, &res); err != nil {
		return nil, err
	}
	if res.Lines == nil {
		res.Lines = []string{}
	}
	return &NodeTailLogResult{
		Lines:   res.Lines,
		Offline: false,
	}, nil
}

func readLocalNodeLogs(kind string, lines int) []string {
	switch kind {
	case "access":
		if accessPath, err := xray.GetAccessLogPath(); err == nil && accessPath != "" && accessPath != "none" {
			if out, ok := readTailLinesFromFile(accessPath, lines); ok {
				return out
			}
		}
		return []string{}
	case "error":
		if errPath, err := xray.GetErrorLogPath(); err == nil && errPath != "" && errPath != "none" {
			if out, ok := readTailLinesFromFile(errPath, lines); ok && len(out) > 0 {
				return out
			}
		}
		return logger.GetLogs(lines, "warning")
	default:
		return logger.GetLogs(lines, "info")
	}
}

func readTailLinesFromFile(path string, maxLines int) ([]string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	var collected []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.Contains(line, "api -> api") {
			continue
		}
		collected = append(collected, line)
		if len(collected) > maxLines*2 {
			collected = append([]string(nil), collected[len(collected)-maxLines:]...)
		}
	}
	if scanner.Err() != nil {
		return nil, false
	}
	if len(collected) > maxLines {
		collected = collected[len(collected)-maxLines:]
	}
	return collected, true
}

func (s *NodeService) RestartNodeXray(ctx context.Context, nodeID int) error {
	node, err := s.GetById(nodeID)
	if err != nil {
		return err
	}
	if node.IsExternal() {
		return common.NewError("自定义前置机不运行 Xray")
	}
	if node.IsLocal() {
		return (&XrayService{}).RestartXray(true)
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return common.NewError("节点当前离线，无法重启 Xray")
	}
	var res agentproto.MutationResult
	return hub.Call(ctx, nodeID, agentproto.MethodRestartXray, struct{}{}, &res)
}

func localXrayChildEnv() []string {
	env := netpolicy.ChildEnvironment(os.Environ())
	binDir := config.GetBinFolderPath()
	if binDir != "" {
		env = append(env, "XRAY_LOCATION_ASSET="+binDir)
	}
	return env
}
