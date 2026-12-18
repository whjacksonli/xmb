package database

import (
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/database/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openRawSQLiteForSetup(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	gdb, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open raw sqlite %s: %v", dbPath, err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatalf("extract sql.DB: %v", err)
	}
	return sqlDB
}

func assertSQLiteColumnsPresent(t *testing.T, gdb *gorm.DB, table string, wantCols ...string) {
	t.Helper()
	cols, err := sqliteTableColumns(gdb, table)
	if err != nil {
		t.Fatalf("sqliteTableColumns(%s): %v", table, err)
	}
	for _, want := range wantCols {
		if !slices.Contains(cols, want) {
			t.Fatalf("table %s missing expected column %q (have %v)", table, want, cols)
		}
	}
}

func TestInitDB_LegacySQLiteUpgradeAndRepeatedMigration(t *testing.T) {
	t.Setenv("XMB_DB_TYPE", "sqlite")
	dbPath := filepath.Join(t.TempDir(), "xmb.db")
	t.Cleanup(func() {
		_ = CloseDB()
	})

	rawDB := openRawSQLiteForSetup(t, dbPath)
	legacyDDLAndSeed := []string{
		`CREATE TABLE users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT,
			password TEXT,
			login_epoch INTEGER DEFAULT 0
		)`,
		`INSERT INTO users (id, username, password) VALUES (1, 'legacy_admin', '$2a$10$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ01234')`,
		`CREATE TABLE history_of_seeders (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			seeder_name TEXT
		)`,
		`INSERT INTO history_of_seeders (seeder_name) VALUES
			('UserPasswordHash'),
			('ApiTokensTable'),
			('ApiTokensHash'),
			('ClientsTable'),
			('InboundClientsArrayFix'),
			('InboundClientTgIdFix2'),
			('InboundClientSubIdFix'),
			('FreedomFinalRulesReverseFix'),
			('LegacyProxySettingsCleanup'),
			('SessionSecretRotation'),
			('NodeInboundsAdopted'),
			('AgentNodeApiServiceResync'),
			('ResetIpLimitNoFail2ban'),
			('FreedomDomainStrategyFix'),
			('DNSOutboundLegacyKeysFix'),
			('DNSOutboundQTypeZeroFix'),
			('WireguardDomainStrategyFix'),
			('XdnsFinalmaskNamesAddrsFix')`,
		`CREATE TABLE settings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			key TEXT,
			value TEXT
		)`,
		`INSERT INTO settings (key, value) VALUES (
			'xrayTemplateConfig',
			'{"outbounds":[{"tag":"direct","protocol":"freedom"},{"tag":"ai-socks","protocol":"socks"}],"routing":{"domainStrategy":"IPIfNonMatch","rules":[{"type":"field","outboundTag":"ai-socks","domain":["geosite:openai"]}]},"dns":{"servers":["1.1.1.1"]}}'
		)`,
		`CREATE TABLE nodes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT,
			remark TEXT,
			scheme TEXT,
			address TEXT,
			port INTEGER,
			base_path TEXT,
			api_token TEXT,
			enable NUMERIC DEFAULT 1,
			mode TEXT DEFAULT "",
			agent_token_hash TEXT,
			guid TEXT,
			status TEXT DEFAULT "unknown"
		)`,
		`CREATE UNIQUE INDEX idx_nodes_name ON nodes(name)`,
		`CREATE INDEX idx_nodes_guid ON nodes(guid)`,
		`INSERT INTO nodes (id, name, remark, scheme, address, port, base_path, api_token, enable, mode, agent_token_hash, guid, status)
		 VALUES (2, 'hk-legacy', 'v1 agent node', 'https', '198.51.100.20', 443, '/', '', 0, 'agent', 'deadbeef', 'legacy-hk-guid', 'offline')`,
		`CREATE TABLE inbounds (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER,
			up INTEGER,
			down INTEGER,
			total INTEGER,
			remark TEXT,
			sub_sort_index INTEGER DEFAULT 1,
			enable NUMERIC,
			expiry_time INTEGER,
			traffic_reset TEXT DEFAULT "never",
			last_traffic_reset_time INTEGER DEFAULT 0,
			listen TEXT,
			port INTEGER,
			protocol TEXT,
			settings TEXT,
			stream_settings TEXT,
			tag TEXT UNIQUE,
			sniffing TEXT,
			node_id INTEGER,
			share_addr_strategy TEXT DEFAULT "node",
			share_addr TEXT,
			origin_node_guid TEXT
		)`,
		`INSERT INTO inbounds (id, user_id, up, down, remark, sub_sort_index, enable, port, protocol, settings, stream_settings, tag, sniffing, node_id)
		 VALUES (10, 1, 4096, 8192, 'legacy-local-vless', 1, 1, 8443, 'vless', '{"clients":[]}', '{"network":"tcp"}', 'in-8443', '{}', NULL)`,
		`CREATE TABLE forwards (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			relay_node_id INTEGER,
			listen_port INTEGER,
			network TEXT DEFAULT "tcp,udp",
			target_inbound_id INTEGER,
			target_host TEXT,
			target_port INTEGER,
			remark TEXT,
			client_id INTEGER,
			total_bytes INTEGER DEFAULT 0,
			expiry_time INTEGER DEFAULT 0,
			up INTEGER DEFAULT 0,
			down INTEGER DEFAULT 0,
			enable NUMERIC DEFAULT 1,
			auto_disabled NUMERIC DEFAULT 0,
			created_at INTEGER,
			updated_at INTEGER
		)`,
		`INSERT INTO forwards (id, relay_node_id, listen_port, network, target_inbound_id, target_host, target_port, remark, total_bytes, up, down, enable, auto_disabled, created_at, updated_at)
		 VALUES
		 (1, 2, 30001, 'tcp,udp', 10, '203.0.113.10', 8443, 'legacy-fwd-active', 1073741824, 1024, 2048, 1, 0, 1700000000000, 1700000000000),
		 (2, 2, 30002, 'tcp', NULL, '203.0.113.99', 9443, 'legacy-fwd-disabled', 0, 512, 256, 0, 1, 1700000001000, 1700000001000)`,
	}
	for _, stmt := range legacyDDLAndSeed {
		if strings.HasPrefix(stmt, "CREATE TABLE ") {
			stmt = strings.Join(strings.Fields(stmt), " ")
		}
		if _, err := rawDB.Exec(stmt); err != nil {
			_ = rawDB.Close()
			t.Fatalf("seed legacy sqlite statement failed: %v\nSQL: %s", err, stmt)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close setup sqlite: %v", err)
	}

	if err := InitDB(dbPath); err != nil {
		t.Fatalf("first InitDB on legacy sqlite: %v", err)
	}

	t.Run("migrates v2 schema columns and preserves legacy rows", func(t *testing.T) {
		gdb := GetDB()
		assertSQLiteColumnsPresent(t, gdb, "nodes",
			"quota_bytes", "quota_mode", "quota_reset_day", "quota_action",
			"period_up", "period_down", "period_start", "quota_exceeded",
		)
		assertSQLiteColumnsPresent(t, gdb, "forwards",
			"id", "relay_node_id", "listen_port", "network",
			"target_inbound_id", "target_forward_id", "target_host", "target_port",
			"target_host_custom", "external_link", "sub_remark", "sub_sort_index",
			"total_bytes", "expiry_time", "up", "down", "enable", "force_direct_sub", "auto_disabled",
		)
		assertSQLiteColumnsPresent(t, gdb, "node_xray_settings",
			"node_id", "outbounds", "routing", "dns", "updated_at",
		)
		assertSQLiteColumnsPresent(t, gdb, "firewall_rules",
			"id", "node_id", "action", "proto", "port_from", "port_to", "source", "remark", "enable", "sort_order",
		)

		localID := LocalNodeID()
		if localID <= 0 {
			t.Fatalf("expected positive LocalNodeID after migration, got %d", localID)
		}

		var adoptedInbound model.Inbound
		if err := gdb.First(&adoptedInbound, 10).Error; err != nil {
			t.Fatalf("load legacy inbound: %v", err)
		}
		if adoptedInbound.NodeID == nil || *adoptedInbound.NodeID != localID {
			t.Fatalf("legacy inbound node_id = %v, want %d", adoptedInbound.NodeID, localID)
		}
		if adoptedInbound.Up != 4096 || adoptedInbound.Down != 8192 || adoptedInbound.ForceDirectSub {
			t.Fatalf("unexpected migrated inbound fields: %+v", adoptedInbound)
		}

		var localNode model.Node
		if err := gdb.First(&localNode, localID).Error; err != nil {
			t.Fatalf("load local master node: %v", err)
		}
		if localNode.QuotaBytes != 0 || localNode.QuotaMode != "both" || localNode.QuotaResetDay != 1 || localNode.QuotaAction != "alert" || localNode.QuotaExceeded {
			t.Fatalf("local node quota defaults mismatch: bytes=%d mode=%q resetDay=%d action=%q exceeded=%v",
				localNode.QuotaBytes, localNode.QuotaMode, localNode.QuotaResetDay, localNode.QuotaAction, localNode.QuotaExceeded)
		}

		var legacyNode model.Node
		if err := gdb.First(&legacyNode, 2).Error; err != nil {
			t.Fatalf("load legacy agent node: %v", err)
		}
		if legacyNode.Name != "hk-legacy" || legacyNode.Guid != "legacy-hk-guid" || legacyNode.Address != "198.51.100.20" || legacyNode.Enable {
			t.Fatalf("legacy node core data altered: %+v", legacyNode)
		}
		if legacyNode.QuotaBytes != 0 || legacyNode.QuotaMode != "both" || legacyNode.QuotaResetDay != 1 || legacyNode.QuotaAction != "alert" || legacyNode.QuotaExceeded {
			t.Fatalf("legacy node quota defaults mismatch: bytes=%d mode=%q resetDay=%d action=%q exceeded=%v",
				legacyNode.QuotaBytes, legacyNode.QuotaMode, legacyNode.QuotaResetDay, legacyNode.QuotaAction, legacyNode.QuotaExceeded)
		}

		var seededXray model.NodeXraySetting
		if err := gdb.Where("node_id = ?", localID).First(&seededXray).Error; err != nil {
			t.Fatalf("load seeded local node_xray_settings: %v", err)
		}
		if seededXray.Outbounds == "" || seededXray.Routing == "" || seededXray.DNS == "" {
			t.Fatalf("expected local node_xray_settings seeded from xrayTemplateConfig, got %+v", seededXray)
		}

		var fwd1, fwd2 model.Forward
		if err := gdb.First(&fwd1, 1).Error; err != nil {
			t.Fatalf("load forward 1: %v", err)
		}
		if err := gdb.First(&fwd2, 2).Error; err != nil {
			t.Fatalf("load forward 2: %v", err)
		}
		if !fwd1.Enable || fwd1.Up != 1024 || fwd1.Down != 2048 || fwd1.SubSortIndex != 1 || fwd1.ForceDirectSub || fwd1.TargetHostCustom {
			t.Fatalf("forward 1 unexpected values after migration: %+v", fwd1)
		}
		if fwd2.Enable || !fwd2.AutoDisabled || fwd2.Up != 512 || fwd2.Down != 256 || fwd2.SubSortIndex != 1 {
			t.Fatalf("forward 2 disabled state or traffic lost after migration: %+v", fwd2)
		}
	})

	gdb := GetDB()
	localID := LocalNodeID()
	if err := gdb.Model(&model.Node{}).Where("id = ?", 2).Updates(map[string]any{
		"quota_bytes":     int64(500) << 30,
		"quota_mode":      "out",
		"quota_reset_day": 15,
		"quota_action":    "disable",
		"period_up":       int64(123456),
		"period_down":     int64(654321),
		"period_start":    int64(1700000000),
		"quota_exceeded":  true,
	}).Error; err != nil {
		t.Fatalf("populate nodes.quota_*: %v", err)
	}

	if err := gdb.Model(&model.Forward{}).Where("id = ?", 1).Updates(map[string]any{
		"sub_sort_index":     model.ForwardExplicitFirstSortIndex,
		"sub_remark":         "置顶专线",
		"target_host_custom": true,
	}).Error; err != nil {
		t.Fatalf("set forward 1 explicit first sub_sort_index=-1: %v", err)
	}
	if err := gdb.Exec("UPDATE forwards SET sub_sort_index = 0, external_link = ? WHERE id = 2", "ss://YWVzLTI1Ni1nY206cGFzcw@203.0.113.99:9443#ext").Error; err != nil {
		t.Fatalf("set forward 2 sub_sort_index=0: %v", err)
	}
	fwd3 := model.Forward{
		RelayNodeID:  2,
		ListenPort:   30003,
		Network:      "tcp,udp",
		TargetHost:   "203.0.113.88",
		TargetPort:   443,
		SubSortIndex: 3,
		Remark:       "ranked-third",
		Enable:       true,
	}
	if err := gdb.Create(&fwd3).Error; err != nil {
		t.Fatalf("create forward 3: %v", err)
	}

	customLocalOutbounds := `[{"tag":"direct","protocol":"freedom"},{"tag":"warp","protocol":"wireguard"}]`
	if err := gdb.Model(&model.NodeXraySetting{}).Where("node_id = ?", localID).Update("outbounds", customLocalOutbounds).Error; err != nil {
		t.Fatalf("update local node_xray_settings: %v", err)
	}
	remoteXray := model.NodeXraySetting{
		NodeID:    2,
		Outbounds: `[{"tag":"direct","protocol":"freedom"}]`,
		Routing:   `{"domainStrategy":"AsIs","rules":[]}`,
		DNS:       `{"servers":["8.8.8.8"]}`,
	}
	if err := gdb.Create(&remoteXray).Error; err != nil {
		t.Fatalf("create remote node_xray_settings: %v", err)
	}

	allowRule := model.FirewallRule{
		NodeID:    2,
		Action:    "accept",
		Proto:     "tcp",
		PortFrom:  8080,
		PortTo:    8080,
		Remark:    "web-hook",
		Enable:    true,
		SortOrder: 1,
	}
	dropRule := model.FirewallRule{
		NodeID:    2,
		Action:    "drop",
		Proto:     "both",
		PortFrom:  30000,
		PortTo:    30010,
		Source:    "198.51.100.0/24",
		Remark:    "block-range",
		Enable:    true,
		SortOrder: 2,
	}
	if err := gdb.Create(&allowRule).Error; err != nil {
		t.Fatalf("create allow firewall rule: %v", err)
	}
	if err := gdb.Create(&dropRule).Error; err != nil {
		t.Fatalf("create drop firewall rule: %v", err)
	}
	if err := gdb.Model(&model.FirewallRule{}).Where("id = ?", dropRule.Id).Update("enable", false).Error; err != nil {
		t.Fatalf("disable drop firewall rule: %v", err)
	}

	if err := CloseDB(); err != nil {
		t.Fatalf("CloseDB before second migration: %v", err)
	}
	if err := InitDB(dbPath); err != nil {
		t.Fatalf("second InitDB (repeated migration): %v", err)
	}

	t.Run("repeated migration is idempotent and preserves quota settings forwards sub_sort_index=-1 and firewall rules", func(t *testing.T) {
		gdb2 := GetDB()

		var localCount int64
		if err := gdb2.Model(&model.Node{}).Where("mode = ?", "local").Count(&localCount).Error; err != nil {
			t.Fatalf("count local nodes: %v", err)
		}
		if localCount != 1 {
			t.Fatalf("local master node count after repeated migration = %d, want 1", localCount)
		}

		var node2 model.Node
		if err := gdb2.First(&node2, 2).Error; err != nil {
			t.Fatalf("reload node 2: %v", err)
		}
		if node2.Guid != "legacy-hk-guid" || node2.QuotaBytes != int64(500)<<30 ||
			node2.QuotaMode != "out" ||
			node2.QuotaResetDay != 15 ||
			node2.QuotaAction != "disable" ||
			node2.PeriodUp != 123456 ||
			node2.PeriodDown != 654321 ||
			node2.PeriodStart != 1700000000 ||
			!node2.QuotaExceeded ||
			node2.Enable {
			t.Fatalf("nodes.quota_* or enable changed after repeated migration: %+v", node2)
		}

		var f1, f2, f3 model.Forward
		if err := gdb2.First(&f1, 1).Error; err != nil {
			t.Fatalf("reload forward 1: %v", err)
		}
		if f1.SubSortIndex != model.ForwardExplicitFirstSortIndex {
			t.Fatalf("forward 1 sub_sort_index = %d, want %d (-1 explicit first preserved)", f1.SubSortIndex, model.ForwardExplicitFirstSortIndex)
		}
		if f1.SubRemark != "置顶专线" || !f1.TargetHostCustom {
			t.Fatalf("forward 1 sub_remark/target_host_custom lost: %+v", f1)
		}

		if err := gdb2.First(&f2, 2).Error; err != nil {
			t.Fatalf("reload forward 2: %v", err)
		}
		if f2.SubSortIndex != 1 {
			t.Fatalf("forward 2 sub_sort_index = %d, want 1 (repaired from 0)", f2.SubSortIndex)
		}
		if f2.Enable || f2.ExternalLink != "ss://YWVzLTI1Ni1nY206cGFzcw@203.0.113.99:9443#ext" {
			t.Fatalf("forward 2 enable/external_link altered: %+v", f2)
		}

		if err := gdb2.First(&f3, fwd3.Id).Error; err != nil {
			t.Fatalf("reload forward 3: %v", err)
		}
		if f3.SubSortIndex != 3 {
			t.Fatalf("forward 3 sub_sort_index = %d, want 3", f3.SubSortIndex)
		}

		var localXray2, remoteXray2 model.NodeXraySetting
		if err := gdb2.Where("node_id = ?", localID).First(&localXray2).Error; err != nil {
			t.Fatalf("reload local node_xray_settings: %v", err)
		}
		if localXray2.Outbounds != customLocalOutbounds {
			t.Fatalf("local node_xray_settings overwritten on repeated migration: got %q, want %q", localXray2.Outbounds, customLocalOutbounds)
		}
		if err := gdb2.Where("node_id = ?", 2).First(&remoteXray2).Error; err != nil {
			t.Fatalf("reload remote node_xray_settings: %v", err)
		}
		if remoteXray2.DNS != `{"servers":["8.8.8.8"]}` {
			t.Fatalf("remote node_xray_settings altered: %+v", remoteXray2)
		}

		var rules []model.FirewallRule
		if err := gdb2.Where("node_id = ?", 2).Order("sort_order asc").Find(&rules).Error; err != nil {
			t.Fatalf("reload firewall_rules: %v", err)
		}
		if len(rules) != 2 {
			t.Fatalf("firewall_rules count = %d, want 2", len(rules))
		}
		if !rules[0].Enable || rules[0].Action != "accept" || rules[0].PortFrom != 8080 {
			t.Fatalf("firewall rule 0 altered: %+v", rules[0])
		}
		if rules[1].Enable || rules[1].Action != "drop" || rules[1].PortFrom != 30000 || rules[1].PortTo != 30010 || rules[1].Source != "198.51.100.0/24" {
			t.Fatalf("firewall rule 1 altered: %+v", rules[1])
		}
	})
}
