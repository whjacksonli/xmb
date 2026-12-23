package database

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

const socksSettingsSeeder = "FlattenNodeSocksSettings"

func FlattenSocksOutbound(outbound map[string]any) (bool, error) {
	protocol, _ := outbound["protocol"].(string)
	if !strings.EqualFold(strings.TrimSpace(protocol), "socks") {
		return false, nil
	}
	settings, _ := outbound["settings"].(map[string]any)
	rawServers, legacy := settings["servers"]
	if !legacy {
		return false, nil
	}
	tag, _ := outbound["tag"].(string)
	invalid := func(reason string) (bool, error) {
		return false, fmt.Errorf("SOCKS5 出站「%s」%s，请在 JSON 源码中检查配置", tag, reason)
	}
	servers, ok := rawServers.([]any)
	if !ok || len(servers) != 1 {
		return invalid("需要且仅支持一个服务器")
	}
	server, ok := servers[0].(map[string]any)
	if !ok || server["address"] == nil || server["port"] == nil {
		return invalid("缺少服务器地址或端口")
	}
	flat := maps.Clone(settings)
	delete(flat, "servers")
	for _, key := range []string{"address", "port", "user", "pass", "users"} {
		if _, exists := flat[key]; exists {
			return invalid("的新旧字段冲突")
		}
	}
	endpoint := maps.Clone(server)
	rawUsers := endpoint["users"]
	delete(endpoint, "users")
	var user map[string]any
	if rawUsers != nil {
		users, ok := rawUsers.([]any)
		if !ok || len(users) > 1 {
			return invalid("最多支持一个用户")
		}
		if len(users) == 1 {
			user, ok = users[0].(map[string]any)
			if !ok {
				return invalid("的用户配置无效")
			}
		}
	}
	for _, fields := range []map[string]any{endpoint, user} {
		for key, value := range fields {
			if _, duplicate := flat[key]; duplicate || key == "servers" || key == "users" {
				return invalid("的新旧字段冲突")
			}
			flat[key] = value
		}
	}
	for _, key := range []string{"user", "pass"} {
		if _, valid := flat[key].(string); flat[key] != nil && !valid {
			return invalid("的用户名和密码必须是字符串")
		}
	}
	outbound["settings"] = flat
	return true, nil
}

func rewriteSocksOutbounds(raw string) (string, bool, error) {
	if !strings.Contains(raw, "servers") {
		return raw, false, nil
	}
	if !json.Valid([]byte(raw)) {
		return raw, false, fmt.Errorf("出站列表 JSON 无效")
	}
	var list []map[string]any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&list); err != nil {
		return raw, false, err
	}
	changed := false
	for _, outbound := range list {
		updated, err := FlattenSocksOutbound(outbound)
		if err != nil {
			return raw, false, err
		}
		changed = changed || updated
	}
	if !changed {
		return raw, false, nil
	}
	encoded, err := json.Marshal(list)
	return string(encoded), err == nil, err
}

func rewriteTemplateSocks(raw string) (string, bool, error) {
	var template map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &template); err != nil {
		return raw, false, err
	}
	next, changed, err := rewriteSocksOutbounds(string(template["outbounds"]))
	if err != nil || !changed {
		return raw, false, err
	}
	template["outbounds"] = json.RawMessage(next)
	encoded, err := json.MarshalIndent(template, "", "  ")
	return string(encoded), err == nil, err
}

func migrateNodeSocksSettings() error {
	return db.Transaction(func(tx *gorm.DB) error {
		var rows []model.NodeXraySetting
		if err := tx.Select("node_id", "outbounds").Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			next, changed, err := rewriteSocksOutbounds(row.Outbounds)
			if err != nil {
				log.Printf("节点 %d 的出站配置需要手动检查，保留原配置", row.NodeID)
				continue
			}
			if !changed {
				continue
			}
			if err := tx.Model(&row).Update("outbounds", next).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.Node{}).Where("id = ? AND (mode = ? OR (mode = ? AND agent_token_hash <> ''))", row.NodeID, "agent", "").
				Updates(map[string]any{
					"config_rev":      gorm.Expr("COALESCE(config_rev, 0) + 1"),
					"config_dirty":    true,
					"config_dirty_at": time.Now().UnixMilli(),
				}).Error; err != nil {
				return err
			}
		}
		return tx.Create(&model.HistoryOfSeeders{SeederName: socksSettingsSeeder}).Error
	})
}
