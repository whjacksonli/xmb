package service

import (
	"os"
	"testing"
)

func unsetServiceTestEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		orig, existed := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(key, orig)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}

func TestResolveAgentInstallScriptURLPrecedence(t *testing.T) {
	const defaultURL = "https://raw.githubusercontent.com/whjacksonli/xmb/main/install-agent.sh"
	tests := []struct {
		name   string
		setXMB bool
		xmbVal string
		setXUI bool
		xuiVal string
		want   string
	}{
		{name: "default when unset", want: defaultURL},
		{name: "legacy XUI_REPO only", setXUI: true, xuiVal: "legacyorg/xmb-fork", want: "https://raw.githubusercontent.com/legacyorg/xmb-fork/main/install-agent.sh"},
		{name: "primary XMB_REPO only", setXMB: true, xmbVal: "primaryorg/xmb-fork", want: "https://raw.githubusercontent.com/primaryorg/xmb-fork/main/install-agent.sh"},
		{name: "XMB_REPO wins over XUI_REPO", setXMB: true, xmbVal: "primaryorg/xmb-fork", setXUI: true, xuiVal: "legacyorg/xmb-fork", want: "https://raw.githubusercontent.com/primaryorg/xmb-fork/main/install-agent.sh"},
		{name: "empty XMB_REPO uses default not XUI_REPO", setXMB: true, xmbVal: "", setXUI: true, xuiVal: "legacyorg/xmb-fork", want: defaultURL},
		{name: "invalid XMB_REPO uses default not XUI_REPO", setXMB: true, xmbVal: "bad repo", setXUI: true, xuiVal: "legacyorg/xmb-fork", want: defaultURL},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetServiceTestEnv(t, "XMB_REPO", "XUI_REPO")
			if tt.setXMB {
				t.Setenv("XMB_REPO", tt.xmbVal)
			}
			if tt.setXUI {
				t.Setenv("XUI_REPO", tt.xuiVal)
			}
			if got := resolveAgentInstallScriptURL(); got != tt.want {
				t.Fatalf("resolveAgentInstallScriptURL = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAgentInstallCommandAndUpgradeRepoPropagation(t *testing.T) {
	const defaultPrefix = "curl -fsSL https://raw.githubusercontent.com/whjacksonli/xmb/main/install-agent.sh | sudo bash -s --"
	tests := []struct {
		name        string
		setXMB      bool
		xmbVal      string
		setXUI      bool
		xuiVal      string
		wantPrefix  string
		wantRPCRepo string
	}{
		{
			name:        "unset preserves agent setting",
			wantPrefix:  defaultPrefix,
			wantRPCRepo: "",
		},
		{
			name:        "explicit default repo preserves agent setting",
			setXMB:      true,
			xmbVal:      "whjacksonli/xmb",
			setXUI:      true,
			xuiVal:      "legacyorg/xmb-fork",
			wantPrefix:  defaultPrefix,
			wantRPCRepo: "",
		},
		{
			name:        "legacy custom repo propagates to sudo script and RPC",
			setXUI:      true,
			xuiVal:      "legacyorg/xmb-fork",
			wantPrefix:  "curl -fsSL https://raw.githubusercontent.com/legacyorg/xmb-fork/main/install-agent.sh | sudo env XMB_REPO='legacyorg/xmb-fork' bash -s --",
			wantRPCRepo: "legacyorg/xmb-fork",
		},
		{
			name:        "primary custom repo propagates to sudo script and RPC",
			setXMB:      true,
			xmbVal:      "primaryorg/xmb-fork",
			wantPrefix:  "curl -fsSL https://raw.githubusercontent.com/primaryorg/xmb-fork/main/install-agent.sh | sudo env XMB_REPO='primaryorg/xmb-fork' bash -s --",
			wantRPCRepo: "primaryorg/xmb-fork",
		},
		{
			name:        "conflict uses XMB_REPO for sudo script and RPC",
			setXMB:      true,
			xmbVal:      "primaryorg/xmb-fork",
			setXUI:      true,
			xuiVal:      "legacyorg/xmb-fork",
			wantPrefix:  "curl -fsSL https://raw.githubusercontent.com/primaryorg/xmb-fork/main/install-agent.sh | sudo env XMB_REPO='primaryorg/xmb-fork' bash -s --",
			wantRPCRepo: "primaryorg/xmb-fork",
		},
		{
			name:        "empty XMB_REPO blocks legacy XUI_REPO and preserves agent setting",
			setXMB:      true,
			xmbVal:      "",
			setXUI:      true,
			xuiVal:      "legacyorg/xmb-fork",
			wantPrefix:  defaultPrefix,
			wantRPCRepo: "",
		},
		{
			name:        "invalid XMB_REPO blocks legacy XUI_REPO and preserves agent setting",
			setXMB:      true,
			xmbVal:      "bad repo",
			setXUI:      true,
			xuiVal:      "legacyorg/xmb-fork",
			wantPrefix:  defaultPrefix,
			wantRPCRepo: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetServiceTestEnv(t, "XMB_REPO", "XUI_REPO")
			if tt.setXMB {
				t.Setenv("XMB_REPO", tt.xmbVal)
			}
			if tt.setXUI {
				t.Setenv("XUI_REPO", tt.xuiVal)
			}
			if got := buildAgentInstallCommandPrefix(); got != tt.wantPrefix {
				t.Fatalf("buildAgentInstallCommandPrefix = %q, want %q", got, tt.wantPrefix)
			}
			req := buildUpgradeAgentRequest("v2.1.0")
			if req.Version != "v2.1.0" || req.Repo != tt.wantRPCRepo {
				t.Fatalf("buildUpgradeAgentRequest = %+v, want Version=v2.1.0 Repo=%q", req, tt.wantRPCRepo)
			}
		})
	}
}

func TestInitWebBasePathFromEnvPrecedence(t *testing.T) {
	tests := []struct {
		name   string
		setXMB bool
		xmbVal string
		setXUI bool
		xuiVal string
		want   string
	}{
		{name: "default root", want: "/"},
		{name: "legacy only", setXUI: true, xuiVal: "legacy", want: "/legacy/"},
		{name: "primary only", setXMB: true, xmbVal: "/panel", want: "/panel/"},
		{name: "primary wins over legacy", setXMB: true, xmbVal: "newpath", setXUI: true, xuiVal: "oldpath", want: "/newpath/"},
		{name: "empty primary falls back to default not legacy", setXMB: true, xmbVal: "", setXUI: true, xuiVal: "oldpath", want: "/"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetServiceTestEnv(t, "XMB_INIT_WEB_BASE_PATH", "XUI_INIT_WEB_BASE_PATH")
			if tt.setXMB {
				t.Setenv("XMB_INIT_WEB_BASE_PATH", tt.xmbVal)
			}
			if tt.setXUI {
				t.Setenv("XUI_INIT_WEB_BASE_PATH", tt.xuiVal)
			}
			if got := initWebBasePathFromEnv(); got != tt.want {
				t.Fatalf("initWebBasePathFromEnv = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestServerFail2banEnvPrecedence(t *testing.T) {
	unsetServiceTestEnv(t, "XMB_ENABLE_FAIL2BAN", "XUI_ENABLE_FAIL2BAN")
	if !isFail2banEnabled() {
		t.Fatal("default must be enabled")
	}
	t.Setenv("XUI_ENABLE_FAIL2BAN", "false")
	if isFail2banEnabled() {
		t.Fatal("legacy false must disable")
	}
	t.Setenv("XMB_ENABLE_FAIL2BAN", "true")
	if !isFail2banEnabled() {
		t.Fatal("XMB true must override XUI false")
	}
	t.Setenv("XUI_ENABLE_FAIL2BAN", "true")
	t.Setenv("XMB_ENABLE_FAIL2BAN", "")
	if isFail2banEnabled() {
		t.Fatal("empty XMB must disable without falling back to XUI true")
	}
}
