package database

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func unsetDBTestEnv(t *testing.T, keys ...string) {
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

func TestSqliteSynchronousEnvPrecedence(t *testing.T) {
	tests := []struct {
		name   string
		setXMB bool
		xmbVal string
		setXUI bool
		xuiVal string
		want   string
	}{
		{name: "default FULL", want: "FULL"},
		{name: "legacy NORMAL", setXUI: true, xuiVal: "normal", want: "NORMAL"},
		{name: "primary OFF", setXMB: true, xmbVal: "off", want: "OFF"},
		{name: "primary overrides legacy", setXMB: true, xmbVal: "extra", setXUI: true, xuiVal: "off", want: "EXTRA"},
		{name: "empty primary defaults to FULL not legacy", setXMB: true, xmbVal: "", setXUI: true, xuiVal: "off", want: "FULL"},
		{name: "invalid primary defaults to FULL not legacy", setXMB: true, xmbVal: "invalid", setXUI: true, xuiVal: "off", want: "FULL"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetDBTestEnv(t, "XMB_DB_SYNCHRONOUS", "XUI_DB_SYNCHRONOUS")
			if tt.setXMB {
				t.Setenv("XMB_DB_SYNCHRONOUS", tt.xmbVal)
			}
			if tt.setXUI {
				t.Setenv("XUI_DB_SYNCHRONOUS", tt.xuiVal)
			}
			if got := sqliteSynchronous(); got != tt.want {
				t.Fatalf("sqliteSynchronous = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInitDBEmptyPrimaryDSNBlocksLegacyPostgresFallback(t *testing.T) {
	unsetDBTestEnv(t, "XMB_DB_TYPE", "XUI_DB_TYPE", "XMB_DB_DSN", "XUI_DB_DSN")
	t.Setenv("XMB_DB_TYPE", "postgres")
	t.Setenv("XMB_DB_DSN", "")
	t.Setenv("XUI_DB_DSN", "postgres://legacy:secret@127.0.0.1:5432/legacy?sslmode=disable")

	err := InitDB(filepath.Join(t.TempDir(), "unused.db"))
	if err == nil || !strings.Contains(err.Error(), "XMB_DB_DSN") {
		t.Fatalf("expected empty DSN error without connecting to legacy DSN, got %v", err)
	}
}

func TestFail2banEnforcementStateEnvPrecedence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fail2ban shell fixtures are Unix-only")
	}

	tests := []struct {
		name   string
		setXMB bool
		xmbVal string
		setXUI bool
		xuiVal string
		want   fail2banState
	}{
		{name: "default unset enforces", want: fail2banEnforcing},
		{name: "legacy false disables", setXUI: true, xuiVal: "false", want: fail2banAbsent},
		{name: "primary true overrides legacy false", setXMB: true, xmbVal: "true", setXUI: true, xuiVal: "false", want: fail2banEnforcing},
		{name: "primary false overrides legacy true", setXMB: true, xmbVal: "false", setXUI: true, xuiVal: "true", want: fail2banAbsent},
		{name: "empty primary overrides legacy true", setXMB: true, xmbVal: "", setXUI: true, xuiVal: "true", want: fail2banAbsent},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetDBTestEnv(t, "XMB_ENABLE_FAIL2BAN", "XUI_ENABLE_FAIL2BAN")
			stubFail2banClient(t, 0)
			if tt.setXMB {
				t.Setenv("XMB_ENABLE_FAIL2BAN", tt.xmbVal)
			}
			if tt.setXUI {
				t.Setenv("XUI_ENABLE_FAIL2BAN", tt.xuiVal)
			}
			got, err := fail2banEnforcementState()
			if err != nil {
				t.Fatalf("fail2banEnforcementState error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("state = %v, want %v", got, tt.want)
			}
		})
	}
}
