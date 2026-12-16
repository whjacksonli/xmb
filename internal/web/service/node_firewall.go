package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/nftfw"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
)

var (
	localFwMgrMu sync.Mutex
	localFwMgr   *nftfw.Manager
)

type NodeFirewallSettingsInput struct {
	FwEnabled       *bool `json:"fwEnabled" form:"fwEnabled"`
	FwSshPort       *int  `json:"fwSshPort" form:"fwSshPort"`
	FwSshEnabled    *bool `json:"fwSshEnabled" form:"fwSshEnabled"`
	FwAutoEnabled   *bool `json:"fwAutoEnabled" form:"fwAutoEnabled"`
	FwCustomEnabled *bool `json:"fwCustomEnabled" form:"fwCustomEnabled"`
}

type FirewallRuleInput struct {
	Action   string `json:"action" form:"action"`
	Proto    string `json:"proto" form:"proto"`
	PortFrom int    `json:"portFrom" form:"portFrom"`
	PortTo   int    `json:"portTo" form:"portTo"`
	Source   string `json:"source" form:"source"`
	Remark   string `json:"remark" form:"remark"`
	Enable   *bool  `json:"enable" form:"enable"`
}

type NodeFirewallView struct {
	NodeID           int                   `json:"nodeId"`
	FwEnabled        bool                  `json:"fwEnabled"`
	FwSshPort        int                   `json:"fwSshPort"`
	DetectedSshPort  int                   `json:"detectedSshPort,omitempty"`
	FwSshEnabled     bool                  `json:"fwSshEnabled"`
	FwAutoEnabled    bool                  `json:"fwAutoEnabled"`
	FwCustomEnabled  bool                  `json:"fwCustomEnabled"`
	SafetyRules      []nftfw.RuleEntry     `json:"safetyRules"`
	AutoRules        []nftfw.RuleEntry     `json:"autoRules"`
	CustomRules      []model.FirewallRule  `json:"customRules"`
	DesiredRuleset   string                `json:"desiredRuleset"`
	DesiredHash      string                `json:"desiredHash"`
	AppliedRuleset   string                `json:"appliedRuleset"`
	AppliedHash      string                `json:"appliedHash"`
	HasDiff          bool                  `json:"hasDiff"`
	Offline          bool                  `json:"offline"`
	Backend          string                `json:"backend"`
	NftInstalled     bool                  `json:"nftInstalled"`
	UfwActive        bool                  `json:"ufwActive"`
	UfwRules         []nftfw.UFWParsedRule `json:"ufwRules"`
	Pending          bool                  `json:"pending"`
	PendingHash      string                `json:"pendingHash,omitempty"`
	RollbackDeadline int64                 `json:"rollbackDeadline,omitempty"`
}

func getLocalFirewallManager() *nftfw.Manager {
	localFwMgrMu.Lock()
	defer localFwMgrMu.Unlock()
	if localFwMgr != nil {
		return localFwMgr
	}
	dir := filepath.Join(config.GetDBFolderPath(), "firewall")
	localFwMgr = nftfw.NewManager(dir, func(confirmedEnabled bool, confirmedHash string) {
		lid := database.LocalNodeID()
		if lid <= 0 {
			return
		}
		if db := database.GetDB(); db != nil {
			_ = db.Model(&model.Node{}).Where("id = ?", lid).Updates(map[string]any{
				"fw_enabled":      confirmedEnabled,
				"fw_applied_hash": confirmedHash,
			}).Error
		}
		(&NodeService{}).BroadcastNodesIfConnected()
	})
	return localFwMgr
}

func (s *NodeService) RestoreLocalMasterFirewallOnBoot() {
	lid := database.LocalNodeID()
	if lid <= 0 {
		return
	}
	node, err := s.GetById(lid)
	if err != nil || node == nil || !node.FwEnabled {
		return
	}
	if err := getLocalFirewallManager().RestoreConfirmed(true); err != nil {
		logger.Warning("restore local master nftables firewall failed:", err)
	}
}

func (s *NodeService) ListNodeFirewallRules(nodeID int) ([]model.FirewallRule, error) {
	var rows []model.FirewallRule
	err := database.GetDB().
		Where("node_id = ?", nodeID).
		Order("sort_order asc, id asc").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []model.FirewallRule{}
	}
	return rows, nil
}

func computeNodeSafetyFirewallRules(node *model.Node) ([]nftfw.RuleEntry, int) {
	sshPort := node.FwSshPort
	if sshPort < 1 || sshPort > 65535 {
		sshPort = 22
	}
	rules := []nftfw.RuleEntry{
		{
			Action:   nftfw.ActionAccept,
			Proto:    nftfw.ProtoTCP,
			PortFrom: sshPort,
			PortTo:   sshPort,
			Remark:   "SSH 远程登录保底",
		},
	}
	panelPort := 0
	if node.IsLocal() {
		if p, err := (&SettingService{}).GetPort(); err == nil && p >= 1 && p <= 65535 {
			panelPort = p
			if panelPort != sshPort {
				rules = append(rules, nftfw.RuleEntry{
					Action:   nftfw.ActionAccept,
					Proto:    nftfw.ProtoTCP,
					PortFrom: panelPort,
					PortTo:   panelPort,
					Remark:   "XMB 主控面板与 Agent 握手端口",
				})
			}
		}
	}
	return rules, panelPort
}

type firewallReservedSpan struct {
	Proto    string
	PortFrom int
	PortTo   int
}

func normalizeFirewallProtoForMatch(proto string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case nftfw.ProtoUDP:
		return nftfw.ProtoUDP
	case nftfw.ProtoBoth:
		return nftfw.ProtoBoth
	default:
		return nftfw.ProtoTCP
	}
}

func firewallProtosOverlap(a string, b string) bool {
	na := normalizeFirewallProtoForMatch(a)
	nb := normalizeFirewallProtoForMatch(b)
	if na == nftfw.ProtoBoth || nb == nftfw.ProtoBoth {
		return true
	}
	return na == nb
}

func collectFirewallReservedSpans(entries []nftfw.RuleEntry) []firewallReservedSpan {
	spans := make([]firewallReservedSpan, 0, len(entries))
	for _, entry := range entries {
		if entry.PortFrom < 1 || entry.PortFrom > 65535 {
			continue
		}
		to := entry.PortTo
		if to < entry.PortFrom {
			to = entry.PortFrom
		}
		if to > 65535 {
			to = 65535
		}
		spans = append(spans, firewallReservedSpan{
			Proto:    normalizeFirewallProtoForMatch(entry.Proto),
			PortFrom: entry.PortFrom,
			PortTo:   to,
		})
	}
	return spans
}

func findConflictingFirewallPort(proto string, portFrom int, portTo int, spans []firewallReservedSpan) (int, bool) {
	if portFrom < 1 || len(spans) == 0 {
		return 0, false
	}
	if portTo < portFrom {
		portTo = portFrom
	}
	var matched []int
	for _, sp := range spans {
		if !firewallProtosOverlap(proto, sp.Proto) {
			continue
		}
		start := portFrom
		if sp.PortFrom > start {
			start = sp.PortFrom
		}
		end := portTo
		if sp.PortTo < end {
			end = sp.PortTo
		}
		if start <= end {
			matched = append(matched, start)
		}
	}
	if len(matched) == 0 {
		return 0, false
	}
	sort.Ints(matched)
	return matched[0], true
}

func filterCustomFirewallRules(rows []model.FirewallRule, safetySpans []firewallReservedSpan, autoSpans []firewallReservedSpan) []model.FirewallRule {
	if len(rows) == 0 {
		return []model.FirewallRule{}
	}
	filtered := make([]model.FirewallRule, 0, len(rows))
	for _, r := range rows {
		if _, hit := findConflictingFirewallPort(r.Proto, r.PortFrom, r.PortTo, safetySpans); hit {
			continue
		}
		if _, hit := findConflictingFirewallPort(r.Proto, r.PortFrom, r.PortTo, autoSpans); hit {
			continue
		}
		filtered = append(filtered, r)
	}
	return filtered
}

func extractInboundUDPHopRanges(ib *model.Inbound) [][2]int {
	if ib == nil || ib.Protocol != model.Hysteria || len(ib.StreamSettings) == 0 {
		return nil
	}
	var ss map[string]any
	if json.Unmarshal([]byte(ib.StreamSettings), &ss) != nil {
		return nil
	}
	fm, _ := ss["finalmask"].(map[string]any)
	qp, _ := fm["quicParams"].(map[string]any)
	hop, _ := qp["udpHop"].(map[string]any)
	rawPorts, _ := hop["ports"].(string)
	rawPorts = strings.TrimSpace(rawPorts)
	if rawPorts == "" {
		return nil
	}
	var ranges [][2]int
	for part := range strings.SplitSeq(rawPorts, ",") {
		seg := strings.TrimSpace(part)
		if seg == "" {
			continue
		}
		seg = strings.ReplaceAll(seg, ":", "-")
		pieces := strings.Split(seg, "-")
		if len(pieces) == 1 {
			p, err := strconv.Atoi(strings.TrimSpace(pieces[0]))
			if err != nil || p < 1 || p > 65535 || p == ib.Port {
				continue
			}
			ranges = append(ranges, [2]int{p, p})
			continue
		}
		if len(pieces) == 2 {
			from, err1 := strconv.Atoi(strings.TrimSpace(pieces[0]))
			to, err2 := strconv.Atoi(strings.TrimSpace(pieces[1]))
			if err1 != nil || err2 != nil || from < 1 || to > 65535 || from > to {
				continue
			}
			if from == to && from == ib.Port {
				continue
			}
			ranges = append(ranges, [2]int{from, to})
		}
	}
	return ranges
}

func computeNodeAutoFirewallRules(node *model.Node, safetySpans []firewallReservedSpan) ([]nftfw.RuleEntry, error) {
	db := database.GetDB()
	var inbounds []*model.Inbound
	q := db.Model(&model.Inbound{}).Where("enable = ?", true)
	if node.IsLocal() {
		q = q.Where("node_id = ? OR node_id IS NULL OR node_id <= 0", node.Id)
	} else {
		q = q.Where("node_id = ?", node.Id)
	}
	if err := q.Order("id asc").Find(&inbounds).Error; err != nil {
		return nil, err
	}

	out := make([]nftfw.RuleEntry, 0, len(inbounds))
	seenAuto := make(map[string]struct{}, len(inbounds))
	for _, ib := range inbounds {
		if ib.Port < 1 || ib.Port > 65535 {
			continue
		}
		listen := strings.TrimSpace(ib.Listen)
		if listen == "127.0.0.1" || listen == "::1" || strings.HasPrefix(listen, "/") || strings.HasPrefix(listen, "@") {
			continue
		}
		proto := inferInboundFirewallProto(ib)
		if _, protected := findConflictingFirewallPort(proto, ib.Port, ib.Port, safetySpans); protected {
			continue
		}
		label := strings.TrimSpace(ib.Remark)
		if label == "" {
			label = ib.Tag
		}
		if label == "" {
			label = string(ib.Protocol)
		}
		dedupKey := proto + ":" + strconv.Itoa(ib.Port)
		if _, dup := seenAuto[dedupKey]; !dup {
			seenAuto[dedupKey] = struct{}{}
			out = append(out, nftfw.RuleEntry{
				Action:   nftfw.ActionAccept,
				Proto:    proto,
				PortFrom: ib.Port,
				PortTo:   ib.Port,
				Remark:   "入站联动 · " + label,
			})
		}
		for _, hopRange := range extractInboundUDPHopRanges(ib) {
			if _, protected := findConflictingFirewallPort(nftfw.ProtoUDP, hopRange[0], hopRange[1], safetySpans); protected {
				continue
			}
			hopKey := fmt.Sprintf("hop:%s:%d-%d->%d", nftfw.ProtoUDP, hopRange[0], hopRange[1], ib.Port)
			if _, dup := seenAuto[hopKey]; dup {
				continue
			}
			seenAuto[hopKey] = struct{}{}
			out = append(out, nftfw.RuleEntry{
				Action:         nftfw.ActionAccept,
				Proto:          nftfw.ProtoUDP,
				PortFrom:       hopRange[0],
				PortTo:         hopRange[1],
				RedirectToPort: ib.Port,
				Remark:         fmt.Sprintf("端口跳跃 · %s (→ :%d)", label, ib.Port),
			})
		}
	}

	var forwards []model.Forward
	if err := db.Where("relay_node_id = ? AND enable = ? AND auto_disabled = ?", node.Id, true, false).
		Order("id asc").
		Find(&forwards).Error; err != nil {
		return nil, err
	}
	for _, fwd := range forwards {
		if fwd.ListenPort < 1 || fwd.ListenPort > 65535 {
			continue
		}
		proto := inferForwardFirewallProto(fwd.Network)
		if _, protected := findConflictingFirewallPort(proto, fwd.ListenPort, fwd.ListenPort, safetySpans); protected {
			continue
		}
		dedupKey := proto + ":" + strconv.Itoa(fwd.ListenPort)
		if _, dup := seenAuto[dedupKey]; dup {
			continue
		}
		seenAuto[dedupKey] = struct{}{}
		label := strings.TrimSpace(fwd.Remark)
		if label == "" {
			label = fwd.InboundTag() + " → " + fwd.TargetHost + ":" + strconv.Itoa(fwd.TargetPort)
		}
		out = append(out, nftfw.RuleEntry{
			Action:   nftfw.ActionAccept,
			Proto:    proto,
			PortFrom: fwd.ListenPort,
			PortTo:   fwd.ListenPort,
			Remark:   "转发联动 · " + label,
		})
	}
	return out, nil
}

func inferForwardFirewallProto(network string) string {
	switch strings.ToLower(strings.TrimSpace(network)) {
	case "tcp":
		return nftfw.ProtoTCP
	case "udp":
		return nftfw.ProtoUDP
	default:
		return nftfw.ProtoBoth
	}
}

func inferInboundFirewallProto(ib *model.Inbound) string {
	if ib.Protocol == model.Hysteria {
		return nftfw.ProtoUDP
	}
	if len(ib.StreamSettings) > 0 {
		var ss map[string]any
		if json.Unmarshal([]byte(ib.StreamSettings), &ss) == nil {
			netName, _ := ss["network"].(string)
			if netName == "kcp" || netName == "quic" || netName == "hysteria" {
				return nftfw.ProtoUDP
			}
		}
	}
	if ib.Protocol == model.Shadowsocks || ib.Protocol == model.Tunnel {
		var st map[string]any
		if json.Unmarshal([]byte(ib.Settings), &st) == nil {
			netField, _ := st["allowedNetwork"].(string)
			if netField == "" {
				netField, _ = st["network"].(string)
			}
			switch strings.ToLower(strings.TrimSpace(netField)) {
			case "tcp":
				return nftfw.ProtoTCP
			case "udp":
				return nftfw.ProtoUDP
			default:
				return nftfw.ProtoBoth
			}
		}
		return nftfw.ProtoBoth
	}
	if ib.Protocol == model.Mixed {
		var st map[string]any
		if json.Unmarshal([]byte(ib.Settings), &st) == nil {
			if udp, _ := st["udp"].(bool); udp {
				return nftfw.ProtoBoth
			}
		}
	}
	return nftfw.ProtoTCP
}

func (s *NodeService) BuildNodeDesiredFirewall(node *model.Node, customRows []model.FirewallRule) (string, string, []nftfw.RuleEntry, []nftfw.RuleEntry, []model.FirewallRule, error) {
	safetyRules, panelPort := computeNodeSafetyFirewallRules(node)
	safetySpans := collectFirewallReservedSpans(safetyRules)
	autoRules, err := computeNodeAutoFirewallRules(node, safetySpans)
	if err != nil {
		return "", "", nil, nil, nil, err
	}
	autoSpans := collectFirewallReservedSpans(autoRules)
	visibleCustom := filterCustomFirewallRules(customRows, safetySpans, autoSpans)
	enabledCustom := make([]nftfw.RuleEntry, 0, len(visibleCustom))
	for _, r := range visibleCustom {
		if !r.Enable {
			continue
		}
		enabledCustom = append(enabledCustom, nftfw.RuleEntry{
			Action:   r.Action,
			Proto:    r.Proto,
			PortFrom: r.PortFrom,
			PortTo:   r.PortTo,
			Source:   r.Source,
			Remark:   r.Remark,
		})
	}
	sshPort := node.FwSshPort
	if sshPort < 1 || sshPort > 65535 {
		sshPort = 22
	}
	ruleset, hash, err := nftfw.BuildRuleset(nftfw.BuildOptions{
		Enabled:       node.FwEnabled,
		IncludeSSH:    node.FwSshEnabled,
		SSHPort:       sshPort,
		PanelPort:     panelPort,
		IncludeAuto:   node.FwAutoEnabled,
		AutoRules:     autoRules,
		IncludeCustom: node.FwCustomEnabled,
		CustomRules:   enabledCustom,
	})
	if err != nil {
		return "", "", nil, nil, nil, err
	}
	return ruleset, hash, safetyRules, autoRules, visibleCustom, nil
}

func (s *NodeService) GetNodeFirewallView(ctx context.Context, nodeID int) (*NodeFirewallView, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不托管防火墙")
	}
	customRows, err := s.ListNodeFirewallRules(nodeID)
	if err != nil {
		return nil, err
	}
	desiredRuleset, desiredHash, safetyRules, autoRules, visibleCustom, err := s.BuildNodeDesiredFirewall(node, customRows)
	if err != nil {
		return nil, err
	}

	view := &NodeFirewallView{
		NodeID:          node.Id,
		FwEnabled:       node.FwEnabled,
		FwSshPort:       node.FwSshPort,
		FwSshEnabled:    node.FwSshEnabled,
		FwAutoEnabled:   node.FwAutoEnabled,
		FwCustomEnabled: node.FwCustomEnabled,
		SafetyRules:     safetyRules,
		AutoRules:       autoRules,
		CustomRules:     visibleCustom,
		DesiredRuleset:  desiredRuleset,
		DesiredHash:     desiredHash,
		Backend:         node.FirewallBackend,
		AppliedHash:     node.FwAppliedHash,
		UfwRules:        []nftfw.UFWParsedRule{},
	}

	var live nftfw.StatusSnapshot
	if node.IsLocal() {
		live = getLocalFirewallManager().Status()
	} else {
		hub := agenthub.GetGlobal()
		if hub == nil || !hub.IsOnline(nodeID) {
			view.Offline = true
			view.HasDiff = view.DesiredHash != view.AppliedHash
			return view, nil
		}
		if callErr := hub.Call(ctx, nodeID, agentproto.MethodGetFirewall, struct{}{}, &live); callErr != nil {
			return nil, callErr
		}
	}

	view.Backend = live.Backend
	view.NftInstalled = live.NftInstalled
	view.UfwActive = live.UfwActive
	if live.UfwRules != nil {
		view.UfwRules = live.UfwRules
	}
	view.AppliedRuleset = live.Ruleset
	view.AppliedHash = live.Hash
	view.Pending = live.Pending
	view.PendingHash = live.PendingHash
	view.RollbackDeadline = live.RollbackDeadline
	if live.DetectedSSHPort >= 1 && live.DetectedSSHPort <= 65535 {
		view.DetectedSshPort = live.DetectedSSHPort
		if !node.FwSshPortCustom && node.FwSshPort != live.DetectedSSHPort {
			if db := database.GetDB(); db != nil {
				_ = db.Model(&model.Node{}).
					Where("id = ? AND COALESCE(fw_ssh_port_custom, ?) = ?", node.Id, false, false).
					Update("fw_ssh_port", live.DetectedSSHPort).Error
			}
			node.FwSshPort = live.DetectedSSHPort
			if rebuiltRuleset, rebuiltHash, rebuiltSafety, rebuiltAuto, rebuiltCustom, rErr := s.BuildNodeDesiredFirewall(node, customRows); rErr == nil {
				view.FwSshPort = live.DetectedSSHPort
				view.SafetyRules = rebuiltSafety
				view.AutoRules = rebuiltAuto
				view.CustomRules = rebuiltCustom
				view.DesiredRuleset = rebuiltRuleset
				view.DesiredHash = rebuiltHash
			}
		}
	}

	if strings.TrimSpace(view.AppliedRuleset) == "" && !node.FwEnabled {
		view.HasDiff = false
	} else {
		view.HasDiff = strings.TrimSpace(view.DesiredRuleset) != strings.TrimSpace(view.AppliedRuleset)
	}
	return view, nil
}

func (s *NodeService) UpdateNodeFirewallSettings(nodeID int, in NodeFirewallSettingsInput) (*model.Node, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不托管防火墙")
	}
	updates := map[string]any{}
	if in.FwEnabled != nil {
		updates["fw_enabled"] = *in.FwEnabled
	}
	if in.FwSshPort != nil {
		if *in.FwSshPort < 1 || *in.FwSshPort > 65535 {
			return nil, common.NewError("SSH 端口必须在 1–65535 之间")
		}
		updates["fw_ssh_port"] = *in.FwSshPort
		updates["fw_ssh_port_custom"] = true
	}
	if in.FwSshEnabled != nil {
		updates["fw_ssh_enabled"] = *in.FwSshEnabled
	}
	if in.FwAutoEnabled != nil {
		updates["fw_auto_enabled"] = *in.FwAutoEnabled
	}
	if in.FwCustomEnabled != nil {
		updates["fw_custom_enabled"] = *in.FwCustomEnabled
	}
	if len(updates) > 0 {
		if err := database.GetDB().Model(&model.Node{}).Where("id = ?", node.Id).Updates(updates).Error; err != nil {
			return nil, err
		}
		s.BroadcastNodesIfConnected()
	}
	return s.GetById(node.Id)
}

func (s *NodeService) validateCustomRulePortExclusion(node *model.Node, proto string, portFrom int, portTo int) error {
	safetyRules, _ := computeNodeSafetyFirewallRules(node)
	safetySpans := collectFirewallReservedSpans(safetyRules)
	if port, hit := findConflictingFirewallPort(proto, portFrom, portTo, safetySpans); hit {
		return common.NewError(fmt.Sprintf("端口 %d 已在「保护组」中管理，自定义组禁止添加或操作", port))
	}
	autoRules, err := computeNodeAutoFirewallRules(node, safetySpans)
	if err != nil {
		return err
	}
	autoSpans := collectFirewallReservedSpans(autoRules)
	if port, hit := findConflictingFirewallPort(proto, portFrom, portTo, autoSpans); hit {
		return common.NewError(fmt.Sprintf("端口 %d 已在「自动关联组」中管理，自定义组禁止添加或操作", port))
	}
	return nil
}

func (s *NodeService) AddFirewallRule(nodeID int, in FirewallRuleInput) (*model.FirewallRule, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不托管防火墙")
	}
	norm, err := nftfw.NormalizeRuleEntry(nftfw.RuleEntry{
		Action:   in.Action,
		Proto:    in.Proto,
		PortFrom: in.PortFrom,
		PortTo:   in.PortTo,
		Source:   in.Source,
		Remark:   in.Remark,
	})
	if err != nil {
		return nil, common.NewError(err.Error())
	}
	if err := s.validateCustomRulePortExclusion(node, norm.Proto, norm.PortFrom, norm.PortTo); err != nil {
		return nil, err
	}
	enable := true
	if in.Enable != nil {
		enable = *in.Enable
	}

	db := database.GetDB()
	var maxOrder int
	_ = db.Model(&model.FirewallRule{}).
		Where("node_id = ?", nodeID).
		Select("COALESCE(MAX(sort_order), 0)").
		Scan(&maxOrder).Error

	row := &model.FirewallRule{
		NodeID:    nodeID,
		Action:    norm.Action,
		Proto:     norm.Proto,
		PortFrom:  norm.PortFrom,
		PortTo:    norm.PortTo,
		Source:    norm.Source,
		Remark:    norm.Remark,
		Enable:    enable,
		SortOrder: maxOrder + 1,
	}
	if err := db.Create(row).Error; err != nil {
		return nil, err
	}
	return row, nil
}

func (s *NodeService) UpdateFirewallRule(nodeID int, ruleID int, in FirewallRuleInput) (*model.FirewallRule, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不托管防火墙")
	}
	db := database.GetDB()
	var existing model.FirewallRule
	if err := db.Where("id = ? AND node_id = ?", ruleID, nodeID).First(&existing).Error; err != nil {
		return nil, err
	}
	if err := s.validateCustomRulePortExclusion(node, existing.Proto, existing.PortFrom, existing.PortTo); err != nil {
		return nil, err
	}
	norm, err := nftfw.NormalizeRuleEntry(nftfw.RuleEntry{
		Action:   in.Action,
		Proto:    in.Proto,
		PortFrom: in.PortFrom,
		PortTo:   in.PortTo,
		Source:   in.Source,
		Remark:   in.Remark,
	})
	if err != nil {
		return nil, common.NewError(err.Error())
	}
	if err := s.validateCustomRulePortExclusion(node, norm.Proto, norm.PortFrom, norm.PortTo); err != nil {
		return nil, err
	}
	enable := existing.Enable
	if in.Enable != nil {
		enable = *in.Enable
	}
	existing.Action = norm.Action
	existing.Proto = norm.Proto
	existing.PortFrom = norm.PortFrom
	existing.PortTo = norm.PortTo
	existing.Source = norm.Source
	existing.Remark = norm.Remark
	existing.Enable = enable
	if err := db.Save(&existing).Error; err != nil {
		return nil, err
	}
	return &existing, nil
}

func (s *NodeService) DeleteFirewallRule(nodeID int, ruleID int) error {
	node, err := s.GetById(nodeID)
	if err != nil {
		return err
	}
	if node.IsExternal() {
		return common.NewError("自定义前置机不托管防火墙")
	}
	db := database.GetDB()
	var existing model.FirewallRule
	if err := db.Where("id = ? AND node_id = ?", ruleID, nodeID).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if err := s.validateCustomRulePortExclusion(node, existing.Proto, existing.PortFrom, existing.PortTo); err != nil {
		return err
	}
	return db.Where("id = ? AND node_id = ?", ruleID, nodeID).Delete(&model.FirewallRule{}).Error
}

func (s *NodeService) ReorderFirewallRules(nodeID int, orderedIDs []int) error {
	node, err := s.GetById(nodeID)
	if err != nil {
		return err
	}
	if node.IsExternal() {
		return common.NewError("自定义前置机不托管防火墙")
	}
	if len(orderedIDs) == 0 {
		return nil
	}
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		for idx, id := range orderedIDs {
			if err := tx.Model(&model.FirewallRule{}).
				Where("id = ? AND node_id = ?", id, nodeID).
				Update("sort_order", idx+1).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *NodeService) ApplyNodeFirewall(ctx context.Context, nodeID int, rollbackSecs int, disableUFW bool) (*nftfw.ApplyResult, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不托管防火墙")
	}
	customRows, err := s.ListNodeFirewallRules(nodeID)
	if err != nil {
		return nil, err
	}
	ruleset, hash, _, _, _, err := s.BuildNodeDesiredFirewall(node, customRows)
	if err != nil {
		return nil, err
	}
	if rollbackSecs <= 0 {
		rollbackSecs = nftfw.DefaultRollbackSecs
	}

	var res *nftfw.ApplyResult
	if node.IsLocal() {
		wasEnabled := node.FwAppliedHash != "" && node.FwEnabled
		res, err = getLocalFirewallManager().Apply(nftfw.ApplyRequest{
			Ruleset:      ruleset,
			Hash:         hash,
			Enabled:      node.FwEnabled,
			RollbackSecs: rollbackSecs,
			DisableUFW:   disableUFW,
		}, wasEnabled)
		if err != nil {
			return nil, err
		}
	} else {
		hub := agenthub.GetGlobal()
		if hub == nil || !hub.IsOnline(nodeID) {
			return nil, common.NewError("节点当前离线，无法下发防火墙规则")
		}
		var rpcRes agentproto.ApplyFirewallResult
		if callErr := hub.Call(ctx, nodeID, agentproto.MethodApplyFirewall, agentproto.ApplyFirewallRequest{
			Ruleset:      ruleset,
			Hash:         hash,
			Enabled:      node.FwEnabled,
			RollbackSecs: rollbackSecs,
			DisableUFW:   disableUFW,
		}, &rpcRes); callErr != nil {
			return nil, callErr
		}
		res = &rpcRes
	}

	db := database.GetDB()
	updates := map[string]any{
		"config_rev": gorm.Expr("COALESCE(config_rev, 0) + 1"),
	}
	if !node.FwEnabled {
		updates["fw_applied_hash"] = res.AppliedHash
	}
	if disableUFW {
		updates["firewall_backend"] = "nftables"
	}
	_ = db.Model(&model.Node{}).Where("id = ?", node.Id).Updates(updates).Error
	s.BroadcastNodesIfConnected()
	return res, nil
}

func (s *NodeService) TakeoverNodeUFW(ctx context.Context, nodeID int, rollbackSecs int) (*nftfw.ApplyResult, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不托管防火墙")
	}

	var live nftfw.StatusSnapshot
	if node.IsLocal() {
		live = getLocalFirewallManager().Status()
	} else {
		hub := agenthub.GetGlobal()
		if hub == nil || !hub.IsOnline(nodeID) {
			return nil, common.NewError("节点当前离线，无法执行 UFW 接管")
		}
		if callErr := hub.Call(ctx, nodeID, agentproto.MethodGetFirewall, struct{}{}, &live); callErr != nil {
			return nil, callErr
		}
	}

	db := database.GetDB()
	if live.DetectedSSHPort >= 1 && live.DetectedSSHPort <= 65535 && !node.FwSshPortCustom && node.FwSshPort != live.DetectedSSHPort {
		_ = db.Model(&model.Node{}).
			Where("id = ? AND COALESCE(fw_ssh_port_custom, ?) = ?", node.Id, false, false).
			Update("fw_ssh_port", live.DetectedSSHPort).Error
		node.FwSshPort = live.DetectedSSHPort
	}

	safetyRules, _ := computeNodeSafetyFirewallRules(node)
	safetySpans := collectFirewallReservedSpans(safetyRules)
	autoRules, err := computeNodeAutoFirewallRules(node, safetySpans)
	if err != nil {
		return nil, err
	}
	autoSpans := collectFirewallReservedSpans(autoRules)

	existing, err := s.ListNodeFirewallRules(nodeID)
	if err != nil {
		return nil, err
	}
	existingKeys := make(map[string]struct{}, len(existing))
	maxOrder := 0
	for _, r := range existing {
		key := formatRuleDedupKey(r.Action, r.Proto, r.PortFrom, r.PortTo, r.Source)
		existingKeys[key] = struct{}{}
		if r.SortOrder > maxOrder {
			maxOrder = r.SortOrder
		}
	}

	for _, ur := range live.UfwRules {
		norm, normErr := nftfw.NormalizeRuleEntry(nftfw.RuleEntry{
			Action:   ur.Action,
			Proto:    ur.Proto,
			PortFrom: ur.PortFrom,
			PortTo:   ur.PortTo,
			Source:   ur.Source,
			Remark:   ur.Remark,
		})
		if normErr != nil {
			continue
		}
		if _, hit := findConflictingFirewallPort(norm.Proto, norm.PortFrom, norm.PortTo, safetySpans); hit {
			continue
		}
		if _, hit := findConflictingFirewallPort(norm.Proto, norm.PortFrom, norm.PortTo, autoSpans); hit {
			continue
		}
		key := formatRuleDedupKey(norm.Action, norm.Proto, norm.PortFrom, norm.PortTo, norm.Source)
		if _, dup := existingKeys[key]; dup {
			continue
		}
		existingKeys[key] = struct{}{}
		maxOrder++
		row := &model.FirewallRule{
			NodeID:    nodeID,
			Action:    norm.Action,
			Proto:     norm.Proto,
			PortFrom:  norm.PortFrom,
			PortTo:    norm.PortTo,
			Source:    norm.Source,
			Remark:    norm.Remark,
			Enable:    true,
			SortOrder: maxOrder,
		}
		if createErr := db.Create(row).Error; createErr != nil {
			return nil, createErr
		}
	}

	if err := db.Model(&model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
		"fw_enabled":        true,
		"fw_custom_enabled": true,
	}).Error; err != nil {
		return nil, err
	}

	return s.ApplyNodeFirewall(ctx, nodeID, rollbackSecs, true)
}

func formatRuleDedupKey(action string, proto string, from int, to int, source string) string {
	return action + "|" + proto + "|" + strings.TrimSpace(source) + "|" + strconv.Itoa(from) + "-" + strconv.Itoa(to)
}

func (s *NodeService) ConfirmNodeFirewall(ctx context.Context, nodeID int, hash string) (*nftfw.ConfirmResult, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不托管防火墙")
	}
	var res *nftfw.ConfirmResult
	if node.IsLocal() {
		res, err = getLocalFirewallManager().Confirm(hash)
		if err != nil {
			return nil, err
		}
	} else {
		hub := agenthub.GetGlobal()
		if hub == nil || !hub.IsOnline(nodeID) {
			return nil, common.NewError("节点当前离线，无法发送确认保留指令")
		}
		var rpcRes agentproto.ConfirmFirewallResult
		if callErr := hub.Call(ctx, nodeID, agentproto.MethodConfirmFirewall, agentproto.ConfirmFirewallRequest{
			Hash: hash,
		}, &rpcRes); callErr != nil {
			return nil, callErr
		}
		res = &rpcRes
	}

	_ = database.GetDB().Model(&model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
		"fw_applied_hash": res.AppliedHash,
	}).Error
	s.BroadcastNodesIfConnected()
	return res, nil
}

func (s *NodeService) RollbackNodeFirewall(ctx context.Context, nodeID int) (*nftfw.RollbackResult, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不托管防火墙")
	}
	var res *nftfw.RollbackResult
	if node.IsLocal() {
		res, err = getLocalFirewallManager().RollbackNow()
		if err != nil {
			return nil, err
		}
	} else {
		hub := agenthub.GetGlobal()
		if hub == nil || !hub.IsOnline(nodeID) {
			return nil, common.NewError("节点当前离线，无法立即执行回滚（节点将在倒计时到期后本机自动回滚）")
		}
		var rpcRes agentproto.RollbackFirewallResult
		if callErr := hub.Call(ctx, nodeID, agentproto.MethodRollbackFirewall, struct{}{}, &rpcRes); callErr != nil {
			return nil, callErr
		}
		res = &rpcRes
	}

	updates := map[string]any{
		"fw_applied_hash": res.RestoredHash,
	}
	if res.RestoredHash == nftfw.HashRuleset(nftfw.FlushOnlyRuleset()) {
		updates["fw_enabled"] = false
	}
	_ = database.GetDB().Model(&model.Node{}).Where("id = ?", nodeID).Updates(updates).Error
	s.BroadcastNodesIfConnected()
	return res, nil
}
