package service

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/web/runtime"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

const (
	defaultNodeAPIJSON    = `{"tag":"api","services":["HandlerService","LoggerService","StatsService","RoutingService"]}`
	defaultNodePolicyJSON = `{"system":{"statsInboundDownlink":true,"statsInboundUplink":true,"statsOutboundDownlink":true,"statsOutboundUplink":true},"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true,"statsUserOnline":true}}}`
)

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
		err = xrayPreflightError(err)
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
