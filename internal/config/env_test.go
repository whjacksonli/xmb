package config

import (
	"os"
	"strings"
	"testing"
)

func unsetTestEnv(t *testing.T, keys ...string) {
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

func TestEnvHelpersPrecedence(t *testing.T) {
	const suffix = "TEST_PRECEDENCE"
	primary := "XMB_" + suffix
	legacy := "XUI_" + suffix

	tests := []struct {
		name           string
		setPrimary     bool
		primaryVal     string
		setLegacy      bool
		legacyVal      string
		wantVal        string
		wantKey        string
		wantOK         bool
		wantDefault    string
		wantTrimmedDef string
	}{
		{
			name:           "default when both unset",
			wantDefault:    "fallback",
			wantTrimmedDef: "fallback",
		},
		{
			name:           "legacy only",
			setLegacy:      true,
			legacyVal:      " old ",
			wantVal:        " old ",
			wantKey:        legacy,
			wantOK:         true,
			wantDefault:    " old ",
			wantTrimmedDef: "old",
		},
		{
			name:           "primary only",
			setPrimary:     true,
			primaryVal:     " new ",
			wantVal:        " new ",
			wantKey:        primary,
			wantOK:         true,
			wantDefault:    " new ",
			wantTrimmedDef: "new",
		},
		{
			name:           "primary wins on conflict",
			setPrimary:     true,
			primaryVal:     "new",
			setLegacy:      true,
			legacyVal:      "old",
			wantVal:        "new",
			wantKey:        primary,
			wantOK:         true,
			wantDefault:    "new",
			wantTrimmedDef: "new",
		},
		{
			name:           "explicit empty primary does not fall back to legacy",
			setPrimary:     true,
			primaryVal:     "",
			setLegacy:      true,
			legacyVal:      "old",
			wantVal:        "",
			wantKey:        primary,
			wantOK:         true,
			wantDefault:    "fallback",
			wantTrimmedDef: "fallback",
		},
		{
			name:           "whitespace primary does not fall back to legacy",
			setPrimary:     true,
			primaryVal:     "   ",
			setLegacy:      true,
			legacyVal:      "old",
			wantVal:        "   ",
			wantKey:        primary,
			wantOK:         true,
			wantDefault:    "   ",
			wantTrimmedDef: "fallback",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetTestEnv(t, primary, legacy)
			if tt.setPrimary {
				t.Setenv(primary, tt.primaryVal)
			}
			if tt.setLegacy {
				t.Setenv(legacy, tt.legacyVal)
			}

			gotVal, gotKey, gotOK := LookupEnvWithKey(suffix)
			if gotVal != tt.wantVal || gotKey != tt.wantKey || gotOK != tt.wantOK {
				t.Fatalf("LookupEnvWithKey = (%q, %q, %t), want (%q, %q, %t)", gotVal, gotKey, gotOK, tt.wantVal, tt.wantKey, tt.wantOK)
			}
			if v, ok := LookupEnv(suffix); v != tt.wantVal || ok != tt.wantOK {
				t.Fatalf("LookupEnv = (%q, %t), want (%q, %t)", v, ok, tt.wantVal, tt.wantOK)
			}
			if got := Getenv(suffix); got != tt.wantVal {
				t.Fatalf("Getenv = %q, want %q", got, tt.wantVal)
			}
			if got := GetenvDefault(suffix, "fallback"); got != tt.wantDefault {
				t.Fatalf("GetenvDefault = %q, want %q", got, tt.wantDefault)
			}
			if got := GetenvTrimmedDefault(suffix, "fallback"); got != tt.wantTrimmedDef {
				t.Fatalf("GetenvTrimmedDefault = %q, want %q", got, tt.wantTrimmedDef)
			}
		})
	}
}

func TestGetPositiveIntEnv(t *testing.T) {
	const suffix = "TEST_POS_INT"
	primary := "XMB_" + suffix
	legacy := "XUI_" + suffix

	tests := []struct {
		name       string
		setPrimary bool
		primaryVal string
		setLegacy  bool
		legacyVal  string
		want       int
	}{
		{name: "default when unset", want: 32},
		{name: "legacy valid", setLegacy: true, legacyVal: "64", want: 64},
		{name: "primary valid", setPrimary: true, primaryVal: "128", want: 128},
		{name: "primary wins over legacy", setPrimary: true, primaryVal: "96", setLegacy: true, legacyVal: "64", want: 96},
		{name: "empty primary uses default not legacy", setPrimary: true, primaryVal: "", setLegacy: true, legacyVal: "64", want: 32},
		{name: "invalid primary uses default not legacy", setPrimary: true, primaryVal: "abc", setLegacy: true, legacyVal: "64", want: 32},
		{name: "zero primary uses default not legacy", setPrimary: true, primaryVal: "0", setLegacy: true, legacyVal: "64", want: 32},
		{name: "negative primary uses default not legacy", setPrimary: true, primaryVal: "-5", setLegacy: true, legacyVal: "64", want: 32},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetTestEnv(t, primary, legacy)
			if tt.setPrimary {
				t.Setenv(primary, tt.primaryVal)
			}
			if tt.setLegacy {
				t.Setenv(legacy, tt.legacyVal)
			}
			if got := GetPositiveIntEnv(suffix, 32); got != tt.want {
				t.Fatalf("GetPositiveIntEnv = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestDBConfigPrecedencePreventsWrongDatabase(t *testing.T) {
	tests := []struct {
		name       string
		setXMBType bool
		xmbType    string
		setXUIType bool
		xuiType    string
		setXMBDSN  bool
		xmbDSN     string
		setXUIDSN  bool
		xuiDSN     string
		wantDBKind string
		wantDBDSN  string
	}{
		{
			name:       "default sqlite",
			wantDBKind: "sqlite",
			wantDBDSN:  "",
		},
		{
			name:       "legacy postgres only",
			setXUIType: true,
			xuiType:    "postgres",
			setXUIDSN:  true,
			xuiDSN:     "postgres://legacy@127.0.0.1/old",
			wantDBKind: "postgres",
			wantDBDSN:  "postgres://legacy@127.0.0.1/old",
		},
		{
			name:       "primary postgres only",
			setXMBType: true,
			xmbType:    "postgresql",
			setXMBDSN:  true,
			xmbDSN:     "postgres://primary@127.0.0.1/new",
			wantDBKind: "postgres",
			wantDBDSN:  "postgres://primary@127.0.0.1/new",
		},
		{
			name:       "primary sqlite overrides legacy postgres",
			setXMBType: true,
			xmbType:    "sqlite",
			setXUIType: true,
			xuiType:    "postgres",
			setXUIDSN:  true,
			xuiDSN:     "postgres://legacy@127.0.0.1/old",
			wantDBKind: "sqlite",
			wantDBDSN:  "postgres://legacy@127.0.0.1/old",
		},
		{
			name:       "explicit empty primary type prevents legacy postgres",
			setXMBType: true,
			xmbType:    "",
			setXUIType: true,
			xuiType:    "postgres",
			wantDBKind: "sqlite",
			wantDBDSN:  "",
		},
		{
			name:       "invalid primary type prevents legacy postgres",
			setXMBType: true,
			xmbType:    "mysql",
			setXUIType: true,
			xuiType:    "postgres",
			wantDBKind: "sqlite",
			wantDBDSN:  "",
		},
		{
			name:       "explicit empty primary DSN prevents legacy DSN",
			setXMBType: true,
			xmbType:    "postgres",
			setXMBDSN:  true,
			xmbDSN:     "",
			setXUIDSN:  true,
			xuiDSN:     "postgres://legacy@127.0.0.1/old",
			wantDBKind: "postgres",
			wantDBDSN:  "",
		},
		{
			name:       "primary DSN overrides legacy DSN",
			setXMBType: true,
			xmbType:    "pg",
			setXMBDSN:  true,
			xmbDSN:     " postgres://primary@127.0.0.1/new ",
			setXUIDSN:  true,
			xuiDSN:     "postgres://legacy@127.0.0.1/old",
			wantDBKind: "postgres",
			wantDBDSN:  "postgres://primary@127.0.0.1/new",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetTestEnv(t, "XMB_DB_TYPE", "XUI_DB_TYPE", "XMB_DB_DSN", "XUI_DB_DSN")
			if tt.setXMBType {
				t.Setenv("XMB_DB_TYPE", tt.xmbType)
			}
			if tt.setXUIType {
				t.Setenv("XUI_DB_TYPE", tt.xuiType)
			}
			if tt.setXMBDSN {
				t.Setenv("XMB_DB_DSN", tt.xmbDSN)
			}
			if tt.setXUIDSN {
				t.Setenv("XUI_DB_DSN", tt.xuiDSN)
			}

			if got := GetDBKind(); got != tt.wantDBKind {
				t.Fatalf("GetDBKind = %q, want %q", got, tt.wantDBKind)
			}
			if got := GetDBDSN(); got != tt.wantDBDSN {
				t.Fatalf("GetDBDSN = %q, want %q", got, tt.wantDBDSN)
			}
		})
	}
}

func TestGetPortOverridePrecedence(t *testing.T) {
	tests := []struct {
		name       string
		setXMB     bool
		xmbVal     string
		setXUI     bool
		xuiVal     string
		wantPort   int
		configured bool
		wantErrSub string
	}{
		{name: "both unset"},
		{name: "legacy only", setXUI: true, xuiVal: "2053", wantPort: 2053, configured: true},
		{name: "primary only", setXMB: true, xmbVal: "8080", wantPort: 8080, configured: true},
		{name: "primary wins over legacy", setXMB: true, xmbVal: "8080", setXUI: true, xuiVal: "2053", wantPort: 8080, configured: true},
		{name: "empty primary does not fall back to legacy", setXMB: true, xmbVal: "", setXUI: true, xuiVal: "2053"},
		{name: "invalid primary reports XMB_PORT and does not fall back", setXMB: true, xmbVal: "abc", setXUI: true, xuiVal: "2053", configured: true, wantErrSub: "XMB_PORT"},
		{name: "out of range primary reports XMB_PORT", setXMB: true, xmbVal: "70000", setXUI: true, xuiVal: "2053", configured: true, wantErrSub: "XMB_PORT"},
		{name: "invalid legacy reports XUI_PORT", setXUI: true, xuiVal: "bad", configured: true, wantErrSub: "XUI_PORT"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetTestEnv(t, "XMB_PORT", "XUI_PORT")
			if tt.setXMB {
				t.Setenv("XMB_PORT", tt.xmbVal)
			}
			if tt.setXUI {
				t.Setenv("XUI_PORT", tt.xuiVal)
			}

			port, configured, err := GetPortOverride()
			if port != tt.wantPort {
				t.Errorf("port = %d, want %d", port, tt.wantPort)
			}
			if configured != tt.configured {
				t.Errorf("configured = %t, want %t", configured, tt.configured)
			}
			if tt.wantErrSub == "" && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if tt.wantErrSub != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErrSub)) {
				t.Errorf("error = %v, want substring %q", err, tt.wantErrSub)
			}
		})
	}
}

func TestFail2banEnvPrecedence(t *testing.T) {
	tests := []struct {
		name           string
		setXMB         bool
		xmbVal         string
		setXUI         bool
		xuiVal         string
		wantConfigured bool
		wantEnabled    bool
	}{
		{name: "both unset defaults enabled", wantConfigured: false, wantEnabled: true},
		{name: "legacy false", setXUI: true, xuiVal: "false", wantConfigured: true, wantEnabled: false},
		{name: "legacy empty disables", setXUI: true, xuiVal: "", wantConfigured: true, wantEnabled: false},
		{name: "legacy true", setXUI: true, xuiVal: "true", wantConfigured: true, wantEnabled: true},
		{name: "primary false overrides legacy true", setXMB: true, xmbVal: "false", setXUI: true, xuiVal: "true", wantConfigured: true, wantEnabled: false},
		{name: "primary empty overrides legacy true", setXMB: true, xmbVal: "", setXUI: true, xuiVal: "true", wantConfigured: true, wantEnabled: false},
		{name: "primary true overrides legacy false", setXMB: true, xmbVal: "true", setXUI: true, xuiVal: "false", wantConfigured: true, wantEnabled: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetTestEnv(t, "XMB_ENABLE_FAIL2BAN", "XUI_ENABLE_FAIL2BAN")
			if tt.setXMB {
				t.Setenv("XMB_ENABLE_FAIL2BAN", tt.xmbVal)
			}
			if tt.setXUI {
				t.Setenv("XUI_ENABLE_FAIL2BAN", tt.xuiVal)
			}
			if got := IsFail2banConfigured(); got != tt.wantConfigured {
				t.Fatalf("IsFail2banConfigured = %t, want %t", got, tt.wantConfigured)
			}
			if got := IsFail2banEnabled(); got != tt.wantEnabled {
				t.Fatalf("IsFail2banEnabled = %t, want %t", got, tt.wantEnabled)
			}
		})
	}
}

func TestGetRepositoryPrecedence(t *testing.T) {
	tests := []struct {
		name   string
		setXMB bool
		xmbVal string
		setXUI bool
		xuiVal string
		want   string
	}{
		{name: "both unset uses default", want: DefaultRepository},
		{name: "legacy only", setXUI: true, xuiVal: "legacyorg/xmb-mirror", want: "legacyorg/xmb-mirror"},
		{name: "primary only", setXMB: true, xmbVal: "primaryorg/xmb-fork", want: "primaryorg/xmb-fork"},
		{name: "primary wins on conflict", setXMB: true, xmbVal: "primaryorg/xmb-fork", setXUI: true, xuiVal: "legacyorg/xmb-mirror", want: "primaryorg/xmb-fork"},
		{name: "empty primary uses default not legacy", setXMB: true, xmbVal: "", setXUI: true, xuiVal: "legacyorg/xmb-mirror", want: DefaultRepository},
		{name: "invalid primary uses default not legacy", setXMB: true, xmbVal: "invalid repo", setXUI: true, xuiVal: "legacyorg/xmb-mirror", want: DefaultRepository},
		{name: "default primary overrides legacy custom", setXMB: true, xmbVal: DefaultRepository, setXUI: true, xuiVal: "legacyorg/xmb-mirror", want: DefaultRepository},
		{name: "invalid legacy uses default", setXUI: true, xuiVal: "bad/repo/extra", want: DefaultRepository},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetTestEnv(t, "XMB_REPO", "XUI_REPO")
			if tt.setXMB {
				t.Setenv("XMB_REPO", tt.xmbVal)
			}
			if tt.setXUI {
				t.Setenv("XUI_REPO", tt.xuiVal)
			}
			if got := GetRepository(); got != tt.want {
				t.Fatalf("GetRepository = %q, want %q", got, tt.want)
			}
			gotCustom, gotOK := GetCustomRepository()
			wantOK := tt.want != DefaultRepository
			wantCustom := ""
			if wantOK {
				wantCustom = tt.want
			}
			if gotCustom != wantCustom || gotOK != wantOK {
				t.Fatalf("GetCustomRepository = (%q, %t), want (%q, %t)", gotCustom, gotOK, wantCustom, wantOK)
			}
		})
	}
}

func TestRuntimeFlagsAndPathsPrecedence(t *testing.T) {
	t.Run("debug skip-hsts pprof and log level", func(t *testing.T) {
		unsetTestEnv(t, "XMB_DEBUG", "XUI_DEBUG", "XMB_SKIP_HSTS", "XUI_SKIP_HSTS", "XMB_PPROF", "XUI_PPROF", "XMB_LOG_LEVEL", "XUI_LOG_LEVEL")

		if IsDebug() || IsSkipHSTS() || IsPprofEnabled() || GetLogLevel() != Info {
			t.Fatalf("unexpected defaults: debug=%t hsts=%t pprof=%t level=%q", IsDebug(), IsSkipHSTS(), IsPprofEnabled(), GetLogLevel())
		}

		t.Setenv("XUI_DEBUG", "true")
		t.Setenv("XUI_SKIP_HSTS", "true")
		t.Setenv("XUI_PPROF", "true")
		t.Setenv("XUI_LOG_LEVEL", "warning")
		if !IsDebug() || !IsSkipHSTS() || !IsPprofEnabled() || GetLogLevel() != Debug {
			t.Fatalf("legacy fallback failed: debug=%t hsts=%t pprof=%t level=%q", IsDebug(), IsSkipHSTS(), IsPprofEnabled(), GetLogLevel())
		}

		t.Setenv("XMB_DEBUG", "false")
		t.Setenv("XMB_SKIP_HSTS", "")
		t.Setenv("XMB_PPROF", "false")
		t.Setenv("XMB_LOG_LEVEL", "error")
		if IsDebug() || IsSkipHSTS() || IsPprofEnabled() || GetLogLevel() != Error {
			t.Fatalf("primary override failed: debug=%t hsts=%t pprof=%t level=%q", IsDebug(), IsSkipHSTS(), IsPprofEnabled(), GetLogLevel())
		}

		t.Setenv("XMB_LOG_LEVEL", "")
		if GetLogLevel() != Info {
			t.Fatalf("empty XMB_LOG_LEVEL = %q, want %q", GetLogLevel(), Info)
		}
	})

	t.Run("folders", func(t *testing.T) {
		unsetTestEnv(t, "XMB_BIN_FOLDER", "XUI_BIN_FOLDER", "XMB_DB_FOLDER", "XUI_DB_FOLDER", "XMB_LOG_FOLDER", "XUI_LOG_FOLDER")

		if GetBinFolderPath() != "bin" {
			t.Fatalf("default GetBinFolderPath = %q, want bin", GetBinFolderPath())
		}
		t.Setenv("XUI_BIN_FOLDER", "/legacy/bin")
		t.Setenv("XUI_DB_FOLDER", "/legacy/db")
		t.Setenv("XUI_LOG_FOLDER", "/legacy/log")
		if GetBinFolderPath() != "/legacy/bin" || GetDBFolderPath() != "/legacy/db" || GetLogFolder() != "/legacy/log" {
			t.Fatalf("legacy folder fallback failed: bin=%q db=%q log=%q", GetBinFolderPath(), GetDBFolderPath(), GetLogFolder())
		}

		t.Setenv("XMB_BIN_FOLDER", "/new/bin")
		t.Setenv("XMB_DB_FOLDER", "/new/db")
		t.Setenv("XMB_LOG_FOLDER", "/new/log")
		if GetBinFolderPath() != "/new/bin" || GetDBFolderPath() != "/new/db" || GetLogFolder() != "/new/log" {
			t.Fatalf("primary folder override failed: bin=%q db=%q log=%q", GetBinFolderPath(), GetDBFolderPath(), GetLogFolder())
		}

		t.Setenv("XMB_BIN_FOLDER", "")
		t.Setenv("XMB_DB_FOLDER", "")
		t.Setenv("XMB_LOG_FOLDER", "")
		if GetBinFolderPath() != "bin" {
			t.Fatalf("empty XMB_BIN_FOLDER = %q, want bin", GetBinFolderPath())
		}
		if GetDBFolderPath() == "/legacy/db" {
			t.Fatalf("empty XMB_DB_FOLDER leaked legacy db folder: %q", GetDBFolderPath())
		}
		if GetLogFolder() == "/legacy/log" {
			t.Fatalf("empty XMB_LOG_FOLDER leaked legacy log folder: %q", GetLogFolder())
		}
	})
}
