package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func setupNodeXraySettingTestDB(t *testing.T) {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
}

func TestNodeXraySettingSaveAndBuildConfigInvariants(t *testing.T) {
	setupNodeXraySettingTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}

	agentNode := model.Node{
		Name:            "jp-tokyo-1",
		Mode:            "agent",
		Role:            "landing",
		Scheme:          "https",
		Address:         "jp1.example.com",
		Port:            443,
		Enable:          true,
		InboundSyncMode: "all",
		InboundTags:     []string{},
	}
	if err := db.Create(&agentNode).Error; err != nil {
		t.Fatalf("create agent node: %v", err)
	}

	fwdInbound := model.Inbound{
		NodeID:   &agentNode.Id,
		Tag:      "fwd-12",
		Listen:   "0.0.0.0",
		Port:     30012,
		Protocol: model.Tunnel,
		Settings: `{"address":"198.51.100.10","port":443,"network":"tcp,udp"}`,
		Enable:   true,
	}
	if err := db.Create(&fwdInbound).Error; err != nil {
		t.Fatalf("create fwd inbound: %v", err)
	}

	t.Run("default_setting_has_direct_and_blocked", func(t *testing.T) {
		def, err := nodeSvc.GetNodeXraySetting(agentNode.Id)
		if err != nil {
			t.Fatalf("GetNodeXraySetting: %v", err)
		}
		var outbounds []map[string]any
		if err := json.Unmarshal([]byte(def.Outbounds), &outbounds); err != nil {
			t.Fatalf("unmarshal default outbounds: %v", err)
		}
		if len(outbounds) != 2 {
			t.Fatalf("expected 2 default outbounds, got %d", len(outbounds))
		}
	})

	t.Run("save_injects_direct_and_prepends_system_rules", func(t *testing.T) {
		saveRes, err := nodeSvc.SaveNodeXraySetting(context.Background(), agentNode.Id, NodeXraySettingInput{
			Outbounds: json.RawMessage(`[
				{"tag":"socks-ai","protocol":"socks","settings":{"servers":[{"address":"198.51.100.55","port":1080}]}}
			]`),
			Routing: json.RawMessage(`{
				"domainStrategy":"IPIfNonMatch",
				"rules":[
					{"type":"field","domain":["geosite:openai"],"outboundTag":"socks-ai"},
					{"type":"field","domain":["example.org"],"outboundTag":"blocked","enabled":false}
				]
			}`),
			DNS: json.RawMessage(`{"servers":["1.1.1.1","8.8.8.8"]}`),
		})
		if err != nil {
			t.Fatalf("SaveNodeXraySetting: %v", err)
		}
		if saveRes.Synced {
			t.Fatalf("expected Synced=false when agent is offline")
		}
		if saveRes.ConfigRev < 1 {
			t.Fatalf("expected ConfigRev >= 1, got %d", saveRes.ConfigRev)
		}

		cfg, err := nodeSvc.BuildNodeXrayConfig(agentNode.Id)
		if err != nil {
			t.Fatalf("BuildNodeXrayConfig: %v", err)
		}

		var outbounds []map[string]any
		if err := json.Unmarshal(cfg.OutboundConfigs, &outbounds); err != nil {
			t.Fatalf("unmarshal built outbounds: %v", err)
		}
		tags := map[string]bool{}
		for _, ob := range outbounds {
			tag, _ := ob["tag"].(string)
			tags[tag] = true
		}
		if !tags["socks-ai"] || !tags["direct"] || !tags["blocked"] {
			t.Fatalf("expected socks-ai, direct, and blocked in outbounds, got %v", tags)
		}

		var routing map[string]any
		if err := json.Unmarshal(cfg.RouterConfig, &routing); err != nil {
			t.Fatalf("unmarshal built routing: %v", err)
		}
		if routing["domainStrategy"] != "IPIfNonMatch" {
			t.Fatalf("expected domainStrategy IPIfNonMatch, got %v", routing["domainStrategy"])
		}
		rules, _ := routing["rules"].([]any)
		if len(rules) != 3 {
			t.Fatalf("expected 3 active rules (api, fwd-12, openai), got %d: %+v", len(rules), rules)
		}
		r0, _ := rules[0].(map[string]any)
		r1, _ := rules[1].(map[string]any)
		r2, _ := rules[2].(map[string]any)
		if r0["outboundTag"] != "api" {
			t.Fatalf("rule[0] must route api -> api, got %+v", r0)
		}
		if r1["outboundTag"] != "direct" {
			t.Fatalf("rule[1] must protect fwd-* -> direct before user rules, got %+v", r1)
		}
		if r2["outboundTag"] != "socks-ai" {
			t.Fatalf("rule[2] must be user rule -> socks-ai, got %+v", r2)
		}

		if len(cfg.DNSConfig) == 0 {
			t.Fatalf("expected DNSConfig to be populated")
		}

		var apiCfg map[string]any
		if err := json.Unmarshal(cfg.API, &apiCfg); err != nil || apiCfg == nil {
			t.Fatalf("expected non-null API config in BuildNodeXrayConfig, got %q (%v)", string(cfg.API), err)
		}
		if apiCfg["tag"] != "api" {
			t.Fatalf("expected API tag=api, got %+v", apiCfg)
		}
		var policyCfg map[string]any
		if err := json.Unmarshal(cfg.Policy, &policyCfg); err != nil || policyCfg == nil {
			t.Fatalf("expected non-null Policy config in BuildNodeXrayConfig, got %q (%v)", string(cfg.Policy), err)
		}
	})

	t.Run("duplicate_outbound_tag_rejected", func(t *testing.T) {
		_, err := nodeSvc.SaveNodeXraySetting(context.Background(), agentNode.Id, NodeXraySettingInput{
			Outbounds: json.RawMessage(`[
				{"tag":"dup","protocol":"socks","settings":{"servers":[{"address":"198.51.100.1","port":1080}]}},
				{"tag":"dup","protocol":"http","settings":{"servers":[{"address":"198.51.100.2","port":8080}]}}
			]`),
			Routing: json.RawMessage(`{"domainStrategy":"AsIs","rules":[]}`),
		})
		if err == nil {
			t.Fatalf("expected duplicate outbound tag error")
		}
	})

	t.Run("offline_logs_report_offline_flag", func(t *testing.T) {
		logs, err := nodeSvc.GetNodeLogs(context.Background(), agentNode.Id, "access", 50)
		if err != nil {
			t.Fatalf("GetNodeLogs: %v", err)
		}
		if !logs.Offline {
			t.Fatalf("expected Offline=true for disconnected agent node")
		}
	})
}

func TestLocalNodeXraySettingSyncsTemplateAndAppliesConfig(t *testing.T) {
	setupNodeXraySettingTestDB(t)
	nodeSvc := &NodeService{}
	localID := database.LocalNodeID()
	if localID <= 0 {
		t.Fatalf("expected positive LocalNodeID, got %d", localID)
	}

	saveRes, err := nodeSvc.SaveNodeXraySetting(context.Background(), localID, NodeXraySettingInput{
		Outbounds: json.RawMessage(`[
			{"tag":"socks-local","protocol":"socks","settings":{"servers":[{"address":"198.51.100.77","port":1080}]}}
		]`),
		Routing: json.RawMessage(`{
			"domainStrategy":"AsIs",
			"rules":[{"type":"field","domain":["geosite:anthropic"],"outboundTag":"socks-local"}]
		}`),
	})
	if err != nil {
		t.Fatalf("SaveNodeXraySetting local: %v", err)
	}
	if !saveRes.Synced {
		t.Fatalf("expected Synced=true for local node")
	}

	localCfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatalf("GetXrayConfig: %v", err)
	}
	var outbounds []map[string]any
	if err := json.Unmarshal(localCfg.OutboundConfigs, &outbounds); err != nil {
		t.Fatalf("unmarshal local outbounds: %v", err)
	}
	hasLocalSocks := false
	hasDirect := false
	for _, ob := range outbounds {
		if ob["tag"] == "socks-local" {
			hasLocalSocks = true
		}
		if ob["tag"] == "direct" {
			hasDirect = true
		}
	}
	if !hasLocalSocks || !hasDirect {
		t.Fatalf("expected socks-local and direct in local Xray config, got %+v", outbounds)
	}
}
