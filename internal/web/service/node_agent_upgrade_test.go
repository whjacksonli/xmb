package service

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
)

func stubMasterAgentTag(t *testing.T, tag string, ok bool) {
	t.Helper()
	prev := masterAgentTagFunc
	masterAgentTagFunc = func() (string, bool) { return tag, ok }
	t.Cleanup(func() { masterAgentTagFunc = prev })
}

func TestCompareAgentSemver(t *testing.T) {
	cases := []struct {
		a, b   string
		want   int
		wantOK bool
	}{
		{"2.0.2", "v2.0.3", -1, true},
		{"2.0.10", "2.0.9", 1, true},
		{"v2.0.3", "2.0.3", 0, true},
		{"dev+abcd1234", "2.0.3", 0, false},
		{"", "2.0.3", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.a+"_vs_"+tc.b, func(t *testing.T) {
			got, ok := compareAgentSemver(tc.a, tc.b)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("compareAgentSemver(%q, %q) = %d, %v; want %d, %v", tc.a, tc.b, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestAgentAutoUpgradeTarget(t *testing.T) {
	t.Run("older agent on stable master", func(t *testing.T) {
		stubMasterAgentTag(t, "v2.0.3", true)
		tag, ok := agentAutoUpgradeTarget("2.0.2")
		if !ok || tag != "v2.0.3" {
			t.Fatalf("got %q, %v; want v2.0.3, true", tag, ok)
		}
	})
	t.Run("newer agent is never downgraded", func(t *testing.T) {
		stubMasterAgentTag(t, "v2.0.3", true)
		if tag, ok := agentAutoUpgradeTarget("2.1.0"); ok {
			t.Fatalf("expected no upgrade, got %q", tag)
		}
	})
	t.Run("dev master skips auto upgrade", func(t *testing.T) {
		stubMasterAgentTag(t, "", false)
		if tag, ok := agentAutoUpgradeTarget("2.0.2"); ok {
			t.Fatalf("expected no upgrade on dev master, got %q", tag)
		}
	})
}

func TestReconcileAgentUpgradeOnHello(t *testing.T) {
	stubMasterAgentTag(t, "v2.0.3", true)
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	nodeSvc := &NodeService{}
	prov, err := nodeSvc.CreateAgentNode(NodeFormInput{Name: "up-1", Address: "up1.example.com"}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode: %v", err)
	}
	id := prov.Node.Id

	cases := []struct {
		name       string
		startState string
		hello      agentproto.HelloPayload
		wantState  string
		wantError  string
	}{
		{"new version confirms upgrade", AgentUpgradeStateRestarting, agentproto.HelloPayload{AgentVersion: "2.0.3"}, "", ""},
		{"rollback reason is surfaced", AgentUpgradeStateRestarting, agentproto.HelloPayload{AgentVersion: "2.0.2", UpgradeError: "已自动回滚"}, AgentUpgradeStateFailed, "已自动回滚"},
		{"old version after restart fails", AgentUpgradeStateRestarting, agentproto.HelloPayload{AgentVersion: "2.0.2"}, AgentUpgradeStateFailed, "Agent 重启后仍为 2.0.2，升级未生效"},
		{"unsupported agent stays unsupported", AgentUpgradeStateUnsupported, agentproto.HelloPayload{AgentVersion: "2.0.2"}, AgentUpgradeStateUnsupported, agentUpgradeUnsupportedMsg},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			startErr := ""
			if tc.startState == AgentUpgradeStateUnsupported {
				startErr = agentUpgradeUnsupportedMsg
			}
			nodeSvc.setAgentUpgradeState(id, tc.startState, "2.0.3", startErr)
			nodeSvc.HandleAgentHello(context.Background(), id, "203.0.113.9", 5, tc.hello)
			got, err := nodeSvc.GetById(id)
			if err != nil {
				t.Fatalf("GetById: %v", err)
			}
			if got.AgentUpgradeState != tc.wantState || got.AgentUpgradeError != tc.wantError {
				t.Fatalf("state/error = %q / %q; want %q / %q", got.AgentUpgradeState, got.AgentUpgradeError, tc.wantState, tc.wantError)
			}
		})
	}
}
