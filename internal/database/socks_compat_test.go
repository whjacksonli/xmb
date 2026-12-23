package database

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

const legacySocksOutbound = `[{"tag":"relay","protocol":"socks","settings":{"servers":[{"address":"proxy.example","port":1080,"users":[{"user":"alice","pass":"secret","level":2}]}]},"streamSettings":{"network":"tcp"}}]`

func TestSocksOutboundCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     string
		changed bool
		want    string
		problem string
	}{
		{"auth", legacySocksOutbound, true, `"settings":{"address":"proxy.example","level":2,"pass":"secret","port":1080,"user":"alice"}`, ""},
		{"no auth", `[{"protocol":"socks","settings":{"servers":[{"address":"a","port":1}]}}]`, true, `"settings":{"address":"a","port":1}`, ""},
		{"http", `[{"protocol":"http","settings":{"servers":[{"address":"a","port":1}]}}]`, false, "", ""},
		{"flat", `[{"protocol":"socks","settings":{"address":"a","port":1}}]`, false, "", ""},
		{"multiple servers", `[{"protocol":"socks","tag":"relay","settings":{"servers":[{},{}]}}]`, false, "", "一个服务器"},
		{"multiple users", `[{"protocol":"socks","tag":"relay","settings":{"servers":[{"address":"a","port":1,"users":[{"pass":"secret"},{}]}]}}]`, false, "", "一个用户"},
		{"conflict", `[{"protocol":"socks","tag":"relay","settings":{"address":"b","servers":[{"address":"a","port":1}]}}]`, false, "", "字段冲突"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed, err := rewriteSocksOutbounds(tc.raw)
			if changed != tc.changed || !changed && got != tc.raw {
				t.Fatalf("unexpected rewrite: changed=%t, got %q", changed, got)
			}
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) || !strings.Contains(err.Error(), "relay") || strings.Contains(err.Error(), "secret") {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err != nil || !strings.Contains(got, tc.want) {
				t.Fatalf("got %q (%v), want %q", got, err, tc.want)
			}
			if twice, again, err := rewriteSocksOutbounds(got); err != nil || again || twice != got {
				t.Fatalf("second rewrite changed result: %q, %v", twice, err)
			}
		})
	}
}

func TestMigrateNodeSocksSettings(t *testing.T) {
	if err := InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	node := model.Node{Name: "socks-migration", Mode: "agent", Enable: true, ConfigRev: 7, AppliedRev: 7}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	row := model.NodeXraySetting{NodeID: node.Id, Outbounds: legacySocksOutbound, Routing: `{"rules":[{"outboundTag":"relay"}]}`}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("seeder_name = ?", socksSettingsSeeder).Delete(&model.HistoryOfSeeders{}).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := runSeeders(false); err != nil {
			t.Fatal(err)
		}
	}
	var got model.NodeXraySetting
	if err := db.Where("node_id = ?", node.Id).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&node, node.Id).Error; err != nil {
		t.Fatal(err)
	}
	if node.ConfigRev != 8 || !node.ConfigDirty || node.AppliedRev != 7 || got.Routing != row.Routing {
		t.Fatalf("rev=%d/%d dirty=%t routing=%q", node.AppliedRev, node.ConfigRev, node.ConfigDirty, got.Routing)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(got.Outbounds), &list); err != nil || len(list) != 1 {
		t.Fatalf("unexpected outbounds: %v", err)
	}
	settings, _ := list[0]["settings"].(map[string]any)
	if settings["servers"] != nil || settings["user"] != "alice" || settings["pass"] != "secret" || list[0]["tag"] != "relay" || list[0]["streamSettings"] == nil {
		t.Fatal("migration did not preserve SOCKS5 credentials, tag and transport")
	}
}

func TestRewriteSocksTemplate(t *testing.T) {
	template := `{"outbounds":` + legacySocksOutbound + `,"routing":{"rules":[{"outboundTag":"relay"}]}}`
	next, changed, err := RewriteXrayTemplateCompat(template)
	if err != nil || !changed {
		t.Fatalf("rewrite template: changed=%t err=%v", changed, err)
	}
	if strings.Contains(next, `"servers"`) || !strings.Contains(next, `"user": "alice"`) || !strings.Contains(next, `"outboundTag": "relay"`) {
		t.Fatal("unexpected SOCKS template or routing")
	}
}
