package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func upgradeScriptFunction(t *testing.T, file, name string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	start := strings.Index(source, name+"() {")
	if start < 0 {
		t.Fatalf("%s: missing %s", file, name)
	}
	end := strings.Index(source[start:], "\n}\n")
	if end < 0 {
		t.Fatalf("%s: unterminated %s", file, name)
	}
	return source[start : start+end+3]
}

func upgradeShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func runUpgradeShell(t *testing.T, source string, env ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", "-c", source)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestUpgradeChecksumVerification(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "panel.tar.gz")
	payload := []byte("panel test payload")
	if err := os.WriteFile(archive, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	for _, file := range []string{"install.sh", "update.sh"} {
		for _, tc := range []struct {
			name, checksum, downloadFail string
			ok                           bool
		}{
			{"valid", digest + "  panel.tar.gz", "0", true},
			{"uppercase", strings.ToUpper(digest) + "  panel.tar.gz", "0", true},
			{"mismatch", strings.Repeat("0", 64), "0", false},
			{"malformed", "not-a-checksum", "0", false},
			{"missing", "", "1", false},
			{"empty", "", "0", false},
		} {
			t.Run(file+"/"+tc.name, func(t *testing.T) {
				source := upgradeScriptFunction(t, file, "verify_release_archive") + `
download_release() {
    local output
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) shift ;; esac
    done
    [[ "$DOWNLOAD_FAIL" != "1" ]] || return 22
    printf '%s\n' "$CHECKSUM_TEXT" > "$output"
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
verify_release_archive "$TEST_ARCHIVE" https://example.invalid/panel.tar.gz
`
				out, err := runUpgradeShell(t, source, "TEST_ARCHIVE="+archive, "CHECKSUM_TEXT="+tc.checksum, "DOWNLOAD_FAIL="+tc.downloadFail)
				if (err == nil) != tc.ok {
					t.Fatalf("success=%v, want %v: %s", err == nil, tc.ok, out)
				}
				if _, err := os.Stat(archive); err != nil {
					t.Fatal("verification removed or changed the current installation input")
				}
			})
		}
	}
}

func TestResolveLatestStableTag(t *testing.T) {
	for _, file := range []string{"install.sh", "update.sh"} {
		for _, tc := range []struct {
			name, effective, downloadFail, want string
			ok                                  bool
		}{
			{"stable-tag", "https://github.com/whjacksonli/xmb/releases/tag/v3.6.4", "0", "v3.6.4", true},
			{"no-stable-release", "https://github.com/whjacksonli/xmb/releases", "0", "", false},
			{"dev-tag-rejected", "https://github.com/whjacksonli/xmb/releases/tag/dev-latest", "0", "", false},
			{"download-fails", "", "1", "", false},
		} {
			t.Run(file+"/"+tc.name, func(t *testing.T) {
				source := upgradeScriptFunction(t, file, "resolve_latest_stable_tag") + `
download_release() {
    local last
    for last in "$@"; do :; done
    [[ "$last" == "https://github.com/whjacksonli/xmb/releases/latest" ]] || { echo "unexpected url $last" >&2; return 99; }
    [[ "$DOWNLOAD_FAIL" != "1" ]] || return 22
    printf '%s' "$TEST_EFFECTIVE"
}
xmb_github=https://github.com/whjacksonli/xmb
resolve_latest_stable_tag
`
				out, err := runUpgradeShell(t, source, "TEST_EFFECTIVE="+tc.effective, "DOWNLOAD_FAIL="+tc.downloadFail)
				if (err == nil) != tc.ok {
					t.Fatalf("success=%v, want %v: %s", err == nil, tc.ok, out)
				}
				if tc.ok && strings.TrimSpace(out) != tc.want {
					t.Fatalf("resolve_latest_stable_tag = %q, want %q", strings.TrimSpace(out), tc.want)
				}
			})
		}
	}
}

func TestBaseDepsPresentSkipsPackageRefresh(t *testing.T) {
	if _, err := os.Stat("/usr/share/zoneinfo"); err != nil {
		t.Skip("host has no /usr/share/zoneinfo")
	}
	all := []string{"curl", "tar", "socat", "openssl", "crontab"}
	for _, tc := range []struct {
		name    string
		missing string
		ok      bool
	}{
		{"all-present", "", true},
		{"missing-socat", "socat", false},
		{"missing-crontab", "crontab", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			for _, cmd := range all {
				if cmd == tc.missing {
					continue
				}
				if err := os.WriteFile(filepath.Join(bin, cmd), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			source := upgradeScriptFunction(t, "update.sh", "base_deps_present") + "\nbase_deps_present\n"
			out, err := runUpgradeShell(t, source, "PATH="+bin)
			if (err == nil) != tc.ok {
				t.Fatalf("base_deps_present success=%v, want %v: %s", err == nil, tc.ok, out)
			}
		})
	}
}

func TestFail2banRestartOnlyWhenNeeded(t *testing.T) {
	fn := upgradeScriptFunction(t, "xmb.sh", "fail2ban_restart_needed")
	for _, tc := range []struct {
		name, before, after, jailLoaded string
		restart                         bool
	}{
		{"config-changed", "1 10", "2 10", "1", true},
		{"unchanged-jail-loaded", "1 10", "1 10", "1", false},
		{"unchanged-jail-missing", "1 10", "1 10", "0", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := fn + `
fail2ban-client() { [[ "$1 $2" == "status 3x-ipl" && "$JAIL_LOADED" == "1" ]]; }
fail2ban_restart_needed "$BEFORE" "$AFTER"
`
			out, err := runUpgradeShell(t, source, "BEFORE="+tc.before, "AFTER="+tc.after, "JAIL_LOADED="+tc.jailLoaded)
			if (err == nil) != tc.restart {
				t.Fatalf("fail2ban_restart_needed=%v, want %v: %s", err == nil, tc.restart, out)
			}
		})
	}
}

func TestFail2banConfigFingerprintTracksIplimitFiles(t *testing.T) {
	root := t.TempDir()
	for _, sub := range []string{"jail.d", "filter.d", "action.d"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	jail := filepath.Join(root, "jail.d", "3x-ipl.conf")
	if err := os.WriteFile(jail, []byte("[3x-ipl]\nbantime=30m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	source := strings.ReplaceAll(upgradeScriptFunction(t, "xmb.sh", "fail2ban_iplimit_config_fingerprint"), "/etc/fail2ban", root) + "\nfail2ban_iplimit_config_fingerprint\n"
	fingerprint := func() string {
		t.Helper()
		out, err := runUpgradeShell(t, source)
		if err != nil {
			t.Fatalf("fingerprint failed: %s (%v)", out, err)
		}
		return strings.TrimSpace(out)
	}
	first := fingerprint()
	if second := fingerprint(); second != first {
		t.Fatalf("unchanged config fingerprint changed: %q -> %q", first, second)
	}
	if err := os.WriteFile(jail, []byte("[3x-ipl]\nbantime=60m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if edited := fingerprint(); edited == first {
		t.Fatalf("edited jail kept fingerprint %q", edited)
	}
}

func TestUpgradeArchitectureRejectsUnsupportedMachines(t *testing.T) {
	for _, file := range []string{"install.sh", "update.sh"} {
		for _, machine := range []string{"x86_64", "aarch64", "i686", "armv7l", "s390x"} {
			t.Run(file+"/"+machine, func(t *testing.T) {
				source := upgradeScriptFunction(t, file, "arch") + "\nuname() { printf '%s\\n' \"$TEST_MACHINE\"; }; arch\n"
				out, err := runUpgradeShell(t, source, "TEST_MACHINE="+machine)
				if machine == "x86_64" {
					if err != nil || strings.TrimSpace(out) != "amd64" {
						t.Fatalf("amd64 rejected: %s (%v)", out, err)
					}
				} else if err == nil {
					t.Fatalf("unsupported machine %q accepted", machine)
				}
			})
		}
	}
}

func TestUpgradePreservesShortPathsAndCertificateSettings(t *testing.T) {
	for _, path := range []string{"/a/", "/ab/", "/custom-panel/"} {
		t.Run(path, func(t *testing.T) {
			dir := t.TempDir()
			binary := `#!/bin/bash
case "$*" in
  'setting -show true') printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: %s\n' "$TEST_BASE_PATH" ;;
  'setting -getCert true') printf 'cert: \n' ;;
  *) printf '%s\n' "$*" >> "$TEST_CHANGES"; exit 1 ;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "xmb"), []byte(binary), 0o700); err != nil {
				t.Fatal(err)
			}
			changes := filepath.Join(dir, "changes")
			source := upgradeScriptFunction(t, "update.sh", "config_after_update") + "\nxmb_folder=" + upgradeShellQuote(dir) + "\nconfig_after_update\n"
			out, err := runUpgradeShell(t, source, "TEST_BASE_PATH="+path, "TEST_CHANGES="+changes)
			if err != nil {
				t.Fatalf("config update failed: %s (%v)", out, err)
			}
			if _, err := os.Stat(changes); !os.IsNotExist(err) {
				t.Fatal("existing settings or certificates were changed")
			}
			if !strings.Contains(out, ":2053"+path) {
				t.Fatalf("short path was not preserved: %s", out)
			}
		})
	}
}

func makeUpgradeArchive(t *testing.T, dir string) string {
	t.Helper()
	file := filepath.Join(dir, "candidate.tar.gz")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	files := map[string]string{
		"xmb/xmb": `#!/bin/bash
case "$*" in
  migrate) echo migrate >> "$TEST_ACTIONS"; exit "$TEST_MIGRATION_EXIT" ;;
  'setting -show true') printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: /a/\n' ;;
  'setting -getCert true') printf 'cert: \n' ;;
  *) exit 99 ;;
esac
`,
		"xmb/xmb.sh":               "#!/bin/bash\nexit 0\n",
		"xmb/bin/xray-linux-amd64": "test xray",
		"xmb/xmb.service.debian":   "[Service]\n",
	}
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	for _, close := range []func() error{tw.Close, gz.Close, f.Close} {
		if err := close(); err != nil {
			t.Fatal(err)
		}
	}
	return file
}

func TestUpgradeFailuresAndMigrationOrdering(t *testing.T) {
	for _, tc := range []struct {
		name, downloadFail, migrationExit string
		wantSuccess                       bool
	}{
		{"download-fails-before-stop", "1", "0", false},
		{"checksum-fails-before-stop", "2", "0", false},
		{"migration-fails-before-start", "0", "1", false},
		{"success-preserves-custom-bin", "0", "0", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			archive := makeUpgradeArchive(t, dir)
			payload, err := os.ReadFile(archive)
			if err != nil {
				t.Fatal(err)
			}
			panel := filepath.Join(dir, "xmb")
			if err := os.MkdirAll(filepath.Join(panel, "bin"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			custom := filepath.Join(panel, "bin", "custom.dat")
			if err := os.WriteFile(custom, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			etcDir := filepath.Join(dir, "etc")
			if err := os.MkdirAll(etcDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(etcDir, "xmb.db"), []byte("sqlite-db-seed"), 0o600); err != nil {
				t.Fatal(err)
			}
			actions := filepath.Join(dir, "actions")
			update := strings.ReplaceAll(upgradeScriptFunction(t, "update.sh", "update_xmb"), "/usr/bin/xmb", filepath.Join(dir, "cli"))
			source := upgradeScriptFunction(t, "update.sh", "resolve_xmb_env") + "\n" +
				upgradeScriptFunction(t, "update.sh", "verify_release_archive") + "\n" +
				upgradeScriptFunction(t, "update.sh", "config_after_update") + "\n" +
				upgradeScriptFunction(t, "update.sh", "migrate_legacy_xui") + "\n" +
				upgradeScriptFunction(t, "update.sh", "_xray_version_of") + "\n" +
				upgradeScriptFunction(t, "update.sh", "_version_gt") + "\n" +
				upgradeScriptFunction(t, "update.sh", "_should_preserve_installed_xray") + "\n" + update + `
_fail() { echo "$*" >&2; exit 2; }
load_xmb_env() { :; }
setup_fail2ban() { :; }
_install_xmb_service_unit() { :; }
chown() { :; }
systemctl() { echo "systemctl $*" >> "$TEST_ACTIONS"; }
download_release() {
    local output url
    [[ "$TEST_DOWNLOAD_FAIL" != "1" ]] || return 22
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) url="$1"; shift ;; esac
    done
    if [[ "$url" == *.sha256 ]]; then
        [[ "$TEST_DOWNLOAD_FAIL" != "2" ]] || return 22
        printf '%s  panel.tar.gz\n' "$TEST_DIGEST" > "$output"
    else
        command cp "$TEST_ARCHIVE" "$output"
    fi
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
release=debian
xmb_repo=whjacksonli/xmb
xmb_github=https://example.invalid
xmb_raw=https://example.invalid
xmb_stage_dir=""
update_xmb
`
			out, err := runCleanUpgradeShell(t, source, append(isolatedUpgradeEnv(dir),
				"XUI_UPDATE_TAG=dev-latest", "xmb_folder="+panel,
				"XMB_DB_FOLDER="+etcDir,
				"TEST_ACTIONS="+actions, "TEST_ARCHIVE="+archive,
				"TEST_DIGEST="+fmt.Sprintf("%x", sha256.Sum256(payload)), "TEST_DOWNLOAD_FAIL="+tc.downloadFail, "TEST_MIGRATION_EXIT="+tc.migrationExit)...)
			if (err == nil) != tc.wantSuccess {
				t.Fatalf("success=%v, want %v: %s (%v)", err == nil, tc.wantSuccess, out, err)
			}
			log, _ := os.ReadFile(actions)
			if tc.downloadFail != "0" && len(log) != 0 {
				t.Fatalf("download/checksum failure touched running service: %s", log)
			}
			if tc.migrationExit != "0" && strings.Contains(string(log), "systemctl start") {
				t.Fatalf("started service after failed migration: %s", log)
			}
			if tc.wantSuccess {
				if !strings.Contains(string(log), "systemctl stop xmb\nmigrate\nsystemctl daemon-reload\nsystemctl enable xmb\nsystemctl start xmb") {
					t.Fatalf("wrong migration/start order: %s", log)
				}
			}
			if content, err := os.ReadFile(custom); err != nil || string(content) != "keep" {
				t.Fatal("custom bin file was lost")
			}
		})
	}
}

func TestMigrateLegacyXuiToXmb(t *testing.T) {
	for _, scriptFile := range []string{"update.sh", "install.sh"} {
		t.Run(scriptFile, func(t *testing.T) {
			root := t.TempDir()
			legacyEtc := filepath.Join(root, "etc", "x-ui")
			targetEtc := filepath.Join(root, "etc", "xmb")
			legacyFolder := filepath.Join(root, "usr", "local", "x-ui")
			targetFolder := filepath.Join(root, "usr", "local", "xmb")
			systemdDir := filepath.Join(root, "etc", "systemd", "system")
			legacyEnv := filepath.Join(root, "etc", "default", "x-ui")
			targetEnv := filepath.Join(root, "etc", "default", "xmb")
			legacyCli := filepath.Join(root, "usr", "bin", "x-ui")
			legacyLog := filepath.Join(root, "var", "log", "x-ui")
			targetLog := filepath.Join(root, "var", "log", "xmb")

			for _, d := range []string{legacyEtc, filepath.Join(legacyFolder, "bin"), systemdDir, filepath.Dir(legacyEnv), filepath.Dir(legacyCli), legacyLog} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(legacyEtc, "x-ui.db"), []byte("sqlite-db-bytes"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(legacyFolder, "bin", "custom.dat"), []byte("custom-geo"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(systemdDir, "x-ui.service"), []byte("[Unit]\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(legacyCli, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(legacyEnv, []byte("XUI_DB_FOLDER=/etc/x-ui\nXUI_LOG_FOLDER=/var/log/x-ui\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			source := upgradeScriptFunction(t, scriptFile, "migrate_legacy_xui") + `
systemctl() { :; }
xmb_service="$TEST_SYSTEMD"
migrate_legacy_xui "$TEST_TARGET_FOLDER"
`
			out, err := runUpgradeShell(
				t,
				source,
				"TEST_SYSTEMD="+systemdDir,
				"TEST_TARGET_FOLDER="+targetFolder,
				"XMB_LEGACY_SRC_ETC="+legacyEtc,
				"XMB_LEGACY_TARGET_ETC="+targetEtc,
				"XMB_LEGACY_SRC_FOLDER="+legacyFolder,
				"XMB_LEGACY_SRC_ENV="+legacyEnv,
				"XMB_LEGACY_TARGET_ENV="+targetEnv,
				"XMB_LEGACY_SRC_CLI="+legacyCli,
				"XMB_LEGACY_SRC_LOG="+legacyLog,
				"XMB_LEGACY_TARGET_LOG="+targetLog,
			)
			if err != nil {
				t.Fatalf("migrate_legacy_xui failed: %s (%v)", out, err)
			}

			gotDB, err := os.ReadFile(filepath.Join(targetEtc, "xmb.db"))
			if err != nil || string(gotDB) != "sqlite-db-bytes" {
				t.Fatalf("expected migrated xmb.db, got %q (%v)", gotDB, err)
			}
			gotEnv, err := os.ReadFile(targetEnv)
			if err != nil || !strings.Contains(string(gotEnv), "/etc/xmb") || strings.Contains(string(gotEnv), "/etc/x-ui") {
				t.Fatalf("expected rewritten /etc/default/xmb, got %q (%v)", gotEnv, err)
			}
			gotDat, err := os.ReadFile(filepath.Join(targetFolder, "bin", "custom.dat"))
			if err != nil || string(gotDat) != "custom-geo" {
				t.Fatalf("expected preserved custom.dat, got %q (%v)", gotDat, err)
			}
			for _, removed := range []string{legacyEtc, legacyFolder, legacyCli, legacyEnv, filepath.Join(systemdDir, "x-ui.service")} {
				if _, err := os.Stat(removed); !os.IsNotExist(err) {
					t.Fatalf("expected legacy path %s to be removed, stat err = %v", removed, err)
				}
			}
		})
	}
}

func runCleanUpgradeShell(t *testing.T, source string, env ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", "-c", source)
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "XMB_") && !strings.HasPrefix(e, "XUI_") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestScriptEnvCompatibility(t *testing.T) {
	t.Run("resolve_xmb_env precedence across scripts", func(t *testing.T) {
		for _, scriptFile := range []string{"install.sh", "update.sh", "xmb.sh"} {
			fn := upgradeScriptFunction(t, scriptFile, "resolve_xmb_env")
			for _, tc := range []struct {
				name string
				env  []string
				want string
			}{
				{name: "default", want: "whjacksonli/xmb"},
				{name: "legacy only", env: []string{"XUI_REPO=legacy/fork"}, want: "legacy/fork"},
				{name: "primary only", env: []string{"XMB_REPO=primary/fork"}, want: "primary/fork"},
				{name: "conflict primary wins", env: []string{"XMB_REPO=primary/fork", "XUI_REPO=legacy/fork"}, want: "primary/fork"},
				{name: "empty primary uses default not legacy", env: []string{"XMB_REPO=", "XUI_REPO=legacy/fork"}, want: "whjacksonli/xmb"},
			} {
				t.Run(scriptFile+"/"+tc.name, func(t *testing.T) {
					out, err := runCleanUpgradeShell(t, fn+"\nresolve_xmb_env REPO whjacksonli/xmb\n", tc.env...)
					if err != nil {
						t.Fatalf("resolve_xmb_env failed: %s (%v)", out, err)
					}
					if out != tc.want {
						t.Fatalf("got %q, want %q", out, tc.want)
					}
				})
			}
		}
	})

	t.Run("install.sh prompt_or_default honors XMB over XUI", func(t *testing.T) {
		source := upgradeScriptFunction(t, "install.sh", "resolve_xmb_env") + "\n" +
			upgradeScriptFunction(t, "install.sh", "prompt_or_default") + `
NONINTERACTIVE=1
WebPort=""
prompt_or_default WebPort "prompt: " "80" XMB_ACME_HTTP_PORT
printf '%s' "$WebPort"
`
		for _, tc := range []struct {
			name string
			env  []string
			want string
		}{
			{name: "default", want: "80"},
			{name: "legacy only", env: []string{"XUI_ACME_HTTP_PORT=8080"}, want: "8080"},
			{name: "primary wins", env: []string{"XMB_ACME_HTTP_PORT=8888", "XUI_ACME_HTTP_PORT=8080"}, want: "8888"},
			{name: "empty primary falls back to default not legacy", env: []string{"XMB_ACME_HTTP_PORT=", "XUI_ACME_HTTP_PORT=8080"}, want: "80"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out, err := runCleanUpgradeShell(t, source, tc.env...)
				if err != nil {
					t.Fatalf("prompt_or_default failed: %s (%v)", out, err)
				}
				if out != tc.want {
					t.Fatalf("got %q, want %q", out, tc.want)
				}
			})
		}
	})

	t.Run("xmb.sh reads legacy and primary postgres env file with precedence", func(t *testing.T) {
		source := upgradeScriptFunction(t, "xmb.sh", "read_env_file_pair") + "\n" +
			upgradeScriptFunction(t, "xmb.sh", "env_file_is_postgres") + `
if env_file_is_postgres "$TEST_ENV_FILE"; then
    printf 'pg:%s' "$(read_env_file_pair "$TEST_ENV_FILE" XMB_DB_DSN XUI_DB_DSN || true)"
else
    printf 'sqlite'
fi
`
		for _, tc := range []struct {
			name    string
			content string
			want    string
		}{
			{name: "legacy postgres file", content: "XUI_DB_TYPE=postgres\nXUI_DB_DSN=postgres://u:p@127.0.0.1/old?sslmode=disable\n", want: "pg:postgres://u:p@127.0.0.1/old?sslmode=disable"},
			{name: "primary postgres file", content: "XMB_DB_TYPE=postgres\nXMB_DB_DSN=postgres://u:p@127.0.0.1/new?sslmode=disable\n", want: "pg:postgres://u:p@127.0.0.1/new?sslmode=disable"},
			{name: "primary sqlite overrides legacy postgres", content: "XUI_DB_TYPE=postgres\nXUI_DB_DSN=postgres://u:p@127.0.0.1/old\nXMB_DB_TYPE=sqlite\n", want: "sqlite"},
			{name: "empty primary DSN overrides legacy DSN", content: "XMB_DB_TYPE=postgres\nXUI_DB_DSN=postgres://u:p@127.0.0.1/old\nXMB_DB_DSN=\n", want: "pg:"},
			{name: "primary DSN overrides legacy DSN", content: "XUI_DB_TYPE=postgres\nXUI_DB_DSN=postgres://old\nXMB_DB_DSN=postgres://new\n", want: "pg:postgres://new"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				envFile := filepath.Join(t.TempDir(), "xmb")
				if err := os.WriteFile(envFile, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
				out, err := runCleanUpgradeShell(t, source, "TEST_ENV_FILE="+envFile)
				if err != nil {
					t.Fatalf("env file check failed: %s (%v)", out, err)
				}
				if out != tc.want {
					t.Fatalf("got %q, want %q", out, tc.want)
				}
				after, err := os.ReadFile(envFile)
				if err != nil || string(after) != tc.content {
					t.Fatalf("reading env file unexpectedly modified it: %q", after)
				}
			})
		}
	})

	t.Run("xmb.sh pg_write_env writes XMB and legacy XUI DB keys while preserving user entries", func(t *testing.T) {
		envFile := filepath.Join(t.TempDir(), "xmb")
		if err := os.WriteFile(envFile, []byte("OTHER_KEY=1\nXUI_DB_TYPE=postgres\nXUI_DB_DSN=postgres://old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		source := upgradeScriptFunction(t, "xmb.sh", "pg_write_env") + `
xmb_env_file_path() { printf '%s\n' "$TEST_ENV_FILE"; }
pg_write_env "postgres://new@127.0.0.1/xmb?sslmode=disable"
`
		out, err := runCleanUpgradeShell(t, source, "TEST_ENV_FILE="+envFile)
		if err != nil {
			t.Fatalf("pg_write_env failed: %s (%v)", out, err)
		}
		got, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		want := "OTHER_KEY=1\nXMB_DB_TYPE=postgres\nXMB_DB_DSN=postgres://new@127.0.0.1/xmb?sslmode=disable\nXUI_DB_TYPE=postgres\nXUI_DB_DSN=postgres://new@127.0.0.1/xmb?sslmode=disable\n"
		if string(got) != want {
			t.Fatalf("pg_write_env wrote:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("install.sh write_postgres_env_file preserves user entries and stays compatible with v2.0.10 CLI/service", func(t *testing.T) {
		envFile := filepath.Join(t.TempDir(), "xmb")
		if err := os.WriteFile(envFile, []byte("XUI_PORT=8080\nOTHER_KEY='keep me'\nXUI_DB_TYPE=sqlite\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		source := upgradeScriptFunction(t, "install.sh", "write_postgres_env_file") + `
write_postgres_env_file "$TEST_ENV_FILE" "postgres://pguser:pgpass@127.0.0.1:5432/xui?sslmode=disable"
unset XMB_DB_TYPE XMB_DB_DSN XUI_DB_TYPE XUI_DB_DSN
source "$TEST_ENV_FILE"
printf 'legacy=%s|%s\n' "${XUI_DB_TYPE:-}" "${XUI_DB_DSN:-}"
printf 'primary=%s|%s\n' "${XMB_DB_TYPE:-}" "${XMB_DB_DSN:-}"
`
		out, err := runCleanUpgradeShell(t, source, "TEST_ENV_FILE="+envFile)
		if err != nil {
			t.Fatalf("write_postgres_env_file failed: %s (%v)", out, err)
		}
		wantOut := "legacy=postgres|postgres://pguser:pgpass@127.0.0.1:5432/xui?sslmode=disable\nprimary=postgres|postgres://pguser:pgpass@127.0.0.1:5432/xui?sslmode=disable\n"
		if out != wantOut {
			t.Fatalf("sourced output =\n%s\nwant:\n%s", out, wantOut)
		}
		got, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		wantFile := "XUI_PORT=8080\nOTHER_KEY='keep me'\nXMB_DB_TYPE=postgres\nXMB_DB_DSN=postgres://pguser:pgpass@127.0.0.1:5432/xui?sslmode=disable\nXUI_DB_TYPE=postgres\nXUI_DB_DSN=postgres://pguser:pgpass@127.0.0.1:5432/xui?sslmode=disable\n"
		if string(got) != wantFile {
			t.Fatalf("env file =\n%s\nwant:\n%s", got, wantFile)
		}
	})

	t.Run("install.sh sync_legacy_db_env_for_cli bridges XMB_DB_* for v2.0.10 binary without leaking legacy DSN", func(t *testing.T) {
		source := upgradeScriptFunction(t, "install.sh", "resolve_xmb_env") + "\n" +
			upgradeScriptFunction(t, "install.sh", "sync_legacy_db_env_for_cli") + `
sync_legacy_db_env_for_cli
printf '%s|%s' "${XUI_DB_TYPE:-}" "${XUI_DB_DSN:-}"
`
		for _, tc := range []struct {
			name string
			env  []string
			want string
		}{
			{
				name: "XMB postgres with DSN bridges to XUI",
				env:  []string{"XMB_DB_TYPE=postgres", "XMB_DB_DSN=postgres://new@127.0.0.1/xmb"},
				want: "postgres|postgres://new@127.0.0.1/xmb",
			},
			{
				name: "XMB sqlite overrides legacy XUI postgres",
				env:  []string{"XMB_DB_TYPE=sqlite", "XMB_DB_DSN=", "XUI_DB_TYPE=postgres", "XUI_DB_DSN=postgres://old"},
				want: "sqlite|",
			},
			{
				name: "XMB postgres with empty DSN clears legacy XUI DB env instead of leaking old DSN",
				env:  []string{"XMB_DB_TYPE=postgres", "XMB_DB_DSN=", "XUI_DB_TYPE=postgres", "XUI_DB_DSN=postgres://old"},
				want: "|",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out, err := runCleanUpgradeShell(t, source, tc.env...)
				if err != nil {
					t.Fatalf("sync_legacy_db_env_for_cli failed: %s (%v)", out, err)
				}
				if out != tc.want {
					t.Fatalf("got %q, want %q", out, tc.want)
				}
			})
		}
	})

	t.Run("update.sh xray preservation flags honor XMB over XUI", func(t *testing.T) {
		dir := t.TempDir()
		installed := filepath.Join(dir, "xray-installed")
		candidate := filepath.Join(dir, "xray-candidate")
		for _, p := range []string{installed, candidate} {
			if err := os.WriteFile(p, []byte("#!/bin/sh\necho 'Xray 26.1.1'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		source := upgradeScriptFunction(t, "update.sh", "resolve_xmb_env") + "\n" +
			upgradeScriptFunction(t, "update.sh", "_xray_version_of") + "\n" +
			upgradeScriptFunction(t, "update.sh", "_version_gt") + "\n" +
			upgradeScriptFunction(t, "update.sh", "_should_preserve_installed_xray") + `
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
_should_preserve_installed_xray "$TEST_INSTALLED" "$TEST_CANDIDATE" "$TEST_BIN_DIR"
`
		for _, tc := range []struct {
			name     string
			env      []string
			preserve bool
		}{
			{name: "legacy KEEP_XRAY=1", env: []string{"XUI_KEEP_XRAY=1"}, preserve: true},
			{name: "primary KEEP_XRAY=1", env: []string{"XMB_KEEP_XRAY=1"}, preserve: true},
			{name: "primary KEEP_XRAY=0 overrides legacy KEEP_XRAY=1", env: []string{"XMB_KEEP_XRAY=0", "XUI_KEEP_XRAY=1"}, preserve: false},
			{name: "primary FORCE_BUNDLED_XRAY=1 overrides KEEP_XRAY=1", env: []string{"XMB_FORCE_BUNDLED_XRAY=1", "XMB_KEEP_XRAY=1"}, preserve: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := append([]string{"TEST_INSTALLED=" + installed, "TEST_CANDIDATE=" + candidate, "TEST_BIN_DIR=" + dir}, tc.env...)
				out, err := runCleanUpgradeShell(t, source, env...)
				if (err == nil) != tc.preserve {
					t.Fatalf("preserve=%v, want %v (out=%q err=%v)", err == nil, tc.preserve, out, err)
				}
			})
		}
	})
}

func isolatedUpgradeEnv(dir string) []string {
	return []string{
		"XMB_ENV_FILE=" + filepath.Join(dir, "etc", "default", "xmb"),
		"XMB_LEGACY_SRC_ENV=" + filepath.Join(dir, "etc", "default", "x-ui"),
		"XMB_LEGACY_TARGET_ENV=" + filepath.Join(dir, "etc", "default", "xmb"),
		"XMB_LEGACY_SRC_ETC=" + filepath.Join(dir, "etc", "x-ui"),
		"XMB_LEGACY_TARGET_ETC=" + filepath.Join(dir, "etc", "xmb"),
		"XMB_LEGACY_SRC_FOLDER=" + filepath.Join(dir, "usr", "local", "x-ui"),
		"XMB_LEGACY_SRC_CLI=" + filepath.Join(dir, "usr", "bin", "x-ui"),
		"XMB_LEGACY_SRC_LOG=" + filepath.Join(dir, "var", "log", "x-ui"),
		"XMB_LEGACY_TARGET_LOG=" + filepath.Join(dir, "var", "log", "xmb"),
		"XMB_CLI_PATH=" + filepath.Join(dir, "usr", "bin", "xmb"),
		"XMB_UPDATE_LOCK_FILE=" + filepath.Join(dir, "run", "xmb-update.lock"),
		"XMB_UPDATE_BACKUP_DIR=" + filepath.Join(dir, "backups"),
	}
}

func makeMockSQLite3(t *testing.T, binDir string) {
	t.Helper()
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/bash
db="$1"
cmd="$2"
[[ -f "$db" && -s "$db" ]] || exit 1
if [[ "$cmd" == ".backup "* ]]; then
    dst="${cmd#.backup }"
    dst="${dst#\'}"
    dst="${dst%\'}"
    dst="${dst#\"}"
    dst="${dst%\"}"
    cp -f "$db" "$dst"
    exit $?
fi
if [[ "$cmd" == *"sqlite_master"* ]]; then
    printf 'table|nodes|CREATE TABLE nodes(id INTEGER PRIMARY KEY);\n'
    exit 0
fi
exit 1
`
	if err := os.WriteFile(filepath.Join(binDir, "sqlite3"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func updateHarnessFunctions(t *testing.T) string {
	t.Helper()
	names := []string{
		"resolve_xmb_env",
		"_sanitize_status_text",
		"_json_escape",
		"_canonical_path",
		"_path_is_same_or_child",
		"_paths_overlap",
		"_validate_path_boundaries",
		"_write_update_status",
		"_set_update_phase",
		"_fail",
		"_default_lock_file",
		"_file_mtime_epoch",
		"_write_mkdir_lock_pid",
		"acquire_update_lock",
		"release_update_lock",
		"_should_skip_status_clobber_on_lock_conflict",
		"_report_update_exit",
		"verify_release_archive",
		"xmb_env_file_path",
		"load_xmb_env",
		"_reload_env_after_legacy_migration",
		"resolve_db_backend",
		"resolve_db_folder",
		"resolve_sqlite_db_file",
		"resolve_backup_root",
		"_available_kb_for_path",
		"_dir_size_kb",
		"check_partition_space",
		"check_update_preflight",
		"_split_pg_dsn",
		"_run_pg_dump_safe",
		"_capture_db_schema_fingerprint",
		"_write_restore_guide",
		"_prune_old_backups",
		"backup_current_installation",
		"_probe_panel_port",
		"verify_panel_health",
		"restore_previous_program",
		"migrate_legacy_xui",
		"config_after_update",
		"_xray_version_of",
		"_version_gt",
		"_should_preserve_installed_xray",
		"_install_xmb_service_unit",
		"update_xmb",
	}
	var b strings.Builder
	for _, name := range names {
		b.WriteString(upgradeScriptFunction(t, "update.sh", name))
		b.WriteByte('\n')
	}
	return b.String()
}

func makeUpgradeArchiveWithBinary(t *testing.T, dir, xmbScript, cliScript string) (string, string) {
	t.Helper()
	file := filepath.Join(dir, "candidate-v2.tar.gz")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	files := map[string]string{
		"xmb/xmb":                  xmbScript,
		"xmb/xmb.sh":               cliScript,
		"xmb/bin/xray-linux-amd64": "new-xray-bin",
		"xmb/xmb.service.debian":   "[Unit]\nDescription=XMB New\n[Service]\nExecStart=/usr/local/xmb/xmb\n",
	}
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	for _, closeFn := range []func() error{tw.Close, gz.Close, f.Close} {
		if err := closeFn(); err != nil {
			t.Fatal(err)
		}
	}
	payload, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return file, fmt.Sprintf("%x", sha256.Sum256(payload))
}

func TestUpdateLockPreventsConcurrentRuns(t *testing.T) {
	t.Run("active lock blocks concurrent run without overwriting active status", func(t *testing.T) {
		dir := t.TempDir()
		lockFile := filepath.Join(dir, "xmb-update.lock")
		sharedStatus := filepath.Join(dir, "update-status.json")
		staleLockDir := lockFile + ".d"
		if err := os.MkdirAll(staleLockDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staleLockDir, "pid"), []byte("999999\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_update_run_id="1735689600111222333"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
trap _report_update_exit EXIT
acquire_update_lock
_set_update_phase "download" ""
if bash -c "$TEST_CHILD_SCRIPT"; then
    echo "second run unexpectedly succeeded" >&2
    exit 9
fi
grep -q '"runId":"1735689600111222333"' "$TEST_STATUS" || { echo "active status clobbered" >&2; exit 10; }
grep -q '"state":"pending"' "$TEST_STATUS" || { echo "active pending state clobbered" >&2; exit 11; }
exit 0
`
		child := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_update_run_id="1735689600999888777"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
trap _report_update_exit EXIT
acquire_update_lock
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			"XMB_UPDATE_LOCK_BACKEND=mkdir",
			"XMB_UPDATE_LOCK_FILE="+lockFile,
			"TEST_PANEL="+filepath.Join(dir, "xmb"),
			"TEST_SYSTEMD="+filepath.Join(dir, "systemd"),
			"TEST_STATUS="+sharedStatus,
			"TEST_CHILD_SCRIPT="+child,
		)
		if err != nil {
			t.Fatalf("lock test failed: %s (%v)", out, err)
		}
		if _, err := os.Stat(staleLockDir); !os.IsNotExist(err) {
			t.Fatalf("expected lock dir released on parent exit, stat err=%v", err)
		}
		raw, err := os.ReadFile(sharedStatus)
		if err != nil {
			t.Fatalf("read shared status: %v", err)
		}
		var st struct {
			RunID string `json:"runId"`
			State string `json:"state"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("decode shared status: %v body=%s", err, raw)
		}
		if st.RunID != "1735689600111222333" || st.State != "success" {
			t.Fatalf("parent status unexpectedly affected: %+v", st)
		}
	})

	t.Run("fresh pid-less mkdir lock is not deleted by concurrent contender", func(t *testing.T) {
		dir := t.TempDir()
		lockFile := filepath.Join(dir, "xmb-update.lock")
		lockDir := lockFile + ".d"
		if err := os.MkdirAll(lockDir, 0o700); err != nil {
			t.Fatal(err)
		}
		statusFile := filepath.Join(dir, "update-status.json")
		initialStatus := `{"runId":"1735689600111222333","state":"pending","exitCode":0,"finishedAt":0,"phase":"backup"}`
		if err := os.WriteFile(statusFile, []byte(initialStatus), 0o644); err != nil {
			t.Fatal(err)
		}
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_update_run_id="1735689600888777666"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
trap _report_update_exit EXIT
acquire_update_lock
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			"XMB_UPDATE_LOCK_BACKEND=mkdir",
			"XMB_UPDATE_LOCK_GRACE_SECS=30",
			"XMB_UPDATE_LOCK_FILE="+lockFile,
			"TEST_PANEL="+filepath.Join(dir, "xmb"),
			"TEST_SYSTEMD="+filepath.Join(dir, "systemd"),
			"TEST_STATUS="+statusFile,
		)
		if err == nil {
			t.Fatalf("expected contender to fail against fresh pid-less lock: %s", out)
		}
		if _, statErr := os.Stat(lockDir); statErr != nil {
			t.Fatalf("contender deleted fresh pid-less lock dir: %v", statErr)
		}
		afterStatus, err := os.ReadFile(statusFile)
		if err != nil || string(afterStatus) != initialStatus {
			t.Fatalf("contender modified active status file: got %q, want %q", afterStatus, initialStatus)
		}
	})
}

func TestUpdatePreflightDiskSpaceAndPostgresPrereqs(t *testing.T) {
	t.Run("insufficient space aborts before stop", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "xmb")
		if err := os.MkdirAll(filepath.Join(panel, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		statusFile := filepath.Join(dir, "update-status.json")
		actions := filepath.Join(dir, "actions")
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456789"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
systemctl() { echo "systemctl $*" >> "$TEST_ACTIONS"; }
df() { printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/mock 100000 95000 5000 95%% /\n'; }
trap _report_update_exit EXIT
update_xmb
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			append(isolatedUpgradeEnv(dir),
				"XMB_UPDATE_TAG=v2.1.0",
				"XMB_DB_FOLDER="+filepath.Join(dir, "etc"),
				"TEST_PANEL="+panel,
				"TEST_SYSTEMD="+filepath.Join(dir, "systemd"),
				"TEST_STATUS="+statusFile,
				"TEST_ACTIONS="+actions,
			)...,
		)
		if err == nil {
			t.Fatalf("expected insufficient space failure, got success: %s", out)
		}
		if act, _ := os.ReadFile(actions); len(act) != 0 {
			t.Fatalf("preflight failure touched service: %s", act)
		}
		raw, err := os.ReadFile(statusFile)
		if err != nil {
			t.Fatalf("read status: %v", err)
		}
		var st struct {
			State         string `json:"state"`
			Phase         string `json:"phase"`
			RollbackState string `json:"rollbackState"`
			Reason        string `json:"reason"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("decode status: %v body=%s", err, raw)
		}
		if st.State != "failed" || st.Phase != "preflight" || st.RollbackState != "not_needed" || !strings.Contains(st.Reason, "可用空间不足") {
			t.Fatalf("unexpected preflight status: %+v", st)
		}
	})

	t.Run("postgres without pg_dump aborts safely before stop", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "xmb")
		if err := os.MkdirAll(filepath.Join(panel, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		envFile := filepath.Join(dir, "default-xmb")
		if err := os.WriteFile(envFile, []byte("XMB_DB_TYPE=postgres\nXMB_DB_DSN=postgres://xmbuser:SuperSecret99@127.0.0.1:5432/xmb?sslmode=disable\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		statusFile := filepath.Join(dir, "update-status.json")
		actions := filepath.Join(dir, "actions")
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456790"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
systemctl() { echo "systemctl $*" >> "$TEST_ACTIONS"; }
command() {
    if [[ "$1" == "-v" && "$2" == "pg_dump" ]]; then return 1; fi
    builtin command "$@"
}
trap _report_update_exit EXIT
update_xmb
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			append(isolatedUpgradeEnv(dir),
				"XMB_UPDATE_TAG=v2.1.0",
				"XMB_ENV_FILE="+envFile,
				"XMB_DB_FOLDER="+filepath.Join(dir, "etc"),
				"XMB_UPDATE_MIN_STAGE_KB=1",
				"XMB_UPDATE_MIN_INSTALL_KB=1",
				"XMB_UPDATE_MIN_BACKUP_KB=1",
				"TEST_PANEL="+panel,
				"TEST_SYSTEMD="+filepath.Join(dir, "systemd"),
				"TEST_STATUS="+statusFile,
				"TEST_ACTIONS="+actions,
			)...,
		)
		if err == nil {
			t.Fatalf("expected pg_dump missing failure, got success: %s", out)
		}
		if strings.Contains(out, "SuperSecret99") {
			t.Fatalf("output leaked postgres password: %s", out)
		}
		if act, _ := os.ReadFile(actions); len(act) != 0 {
			t.Fatalf("missing pg_dump touched service: %s", act)
		}
		raw, err := os.ReadFile(statusFile)
		if err != nil {
			t.Fatalf("read status: %v", err)
		}
		if strings.Contains(string(raw), "SuperSecret99") {
			t.Fatalf("status file leaked postgres password: %s", raw)
		}
		if !strings.Contains(string(raw), "pg_dump") {
			t.Fatalf("status file missing pg_dump explanation: %s", raw)
		}
	})
}

func TestUpdateBackupSQLiteWALAndPostgresNative(t *testing.T) {
	t.Run("sqlite wal backup stored outside stage dir and survives cleanup", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "xmb")
		etcDir := filepath.Join(dir, "etc")
		systemdDir := filepath.Join(dir, "systemd")
		backupRoot := filepath.Join(dir, "backups")
		cliPath := filepath.Join(dir, "cli-xmb")
		envFile := filepath.Join(dir, "default-xmb")
		statusFile := filepath.Join(dir, "update-status.json")
		for _, d := range []string{filepath.Join(panel, "bin"), etcDir, systemdDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\necho old-bin\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(panel, "bin", "config.json"), []byte(`{"secret":"ok"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cliPath, []byte("#!/bin/bash\necho old-cli\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(systemdDir, "xmb.service"), []byte("[Unit]\nDescription=Old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(envFile, []byte("XMB_DB_TYPE=sqlite\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(etcDir, "xmb.db"), []byte("sqlite-main-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(etcDir, "xmb.db-wal"), []byte("sqlite-wal-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(etcDir, "xmb.db-shm"), []byte("sqlite-shm-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}

		newBin := `#!/bin/bash
case "$*" in
  migrate) exit 0 ;;
  'setting -show true') printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: /panel/\n' ;;
  'setting -getCert true') printf 'cert: \n' ;;
  *) exit 99 ;;
esac
`
		archive, digest := makeUpgradeArchiveWithBinary(t, dir, newBin, "#!/bin/bash\necho new-cli\n")
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456791"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
setup_fail2ban() { :; }
chown() { :; }
systemctl() {
    if [[ "$1" == "show" ]]; then
        printf 'ActiveState=active\nSubState=running\nMainPID=12345\n'
    fi
    return 0
}
command() {
    if [[ "$1" == "-v" && "$2" == "sqlite3" ]]; then return 1; fi
    builtin command "$@"
}
download_release() {
    local output url
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) url="$1"; shift ;; esac
    done
    if [[ "$url" == *.sha256 ]]; then
        printf '%s  panel.tar.gz\n' "$TEST_DIGEST" > "$output"
    else
        cp "$TEST_ARCHIVE" "$output"
    fi
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
trap _report_update_exit EXIT
update_xmb
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			append(isolatedUpgradeEnv(dir),
				"XMB_UPDATE_TAG=v2.1.0",
				"XMB_CLI_PATH="+cliPath,
				"XMB_ENV_FILE="+envFile,
				"XMB_DB_FOLDER="+etcDir,
				"XMB_UPDATE_BACKUP_DIR="+backupRoot,
				"XMB_UPDATE_MIN_STAGE_KB=1",
				"XMB_UPDATE_MIN_INSTALL_KB=1",
				"XMB_UPDATE_MIN_BACKUP_KB=1",
				"XMB_HEALTHCHECK_TIMEOUT=3",
				"XMB_HEALTHCHECK_INTERVAL=1",
				"XMB_HEALTHCHECK_STABLE_CHECKS=1",
				"XMB_HEALTHCHECK_PROBE_CMD=true",
				"TEST_PANEL="+panel,
				"TEST_SYSTEMD="+systemdDir,
				"TEST_STATUS="+statusFile,
				"TEST_ARCHIVE="+archive,
				"TEST_DIGEST="+digest,
			)...,
		)
		if err != nil {
			t.Fatalf("sqlite WAL upgrade failed: %s (%v)", out, err)
		}
		raw, err := os.ReadFile(statusFile)
		if err != nil {
			t.Fatalf("read status: %v", err)
		}
		var st struct {
			State      string `json:"state"`
			Phase      string `json:"phase"`
			BackupPath string `json:"backupPath"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if st.State != "success" || st.Phase != "done" || st.BackupPath == "" {
			t.Fatalf("unexpected status: %+v", st)
		}
		if !strings.HasPrefix(st.BackupPath, backupRoot) {
			t.Fatalf("backupPath %q not inside backupRoot %q", st.BackupPath, backupRoot)
		}
		for _, rel := range []string{
			"app/xmb",
			"app/bin/config.json",
			"cli/xmb",
			"unit/xmb.service",
			"config/default-xmb",
			"db/xmb.db",
			"db/xmb.db-wal",
			"db/xmb.db-shm",
			"RESTORE.txt",
		} {
			if _, err := os.Stat(filepath.Join(st.BackupPath, rel)); err != nil {
				t.Fatalf("expected backup artifact %s missing: %v", rel, err)
			}
		}
		if fi, err := os.Stat(st.BackupPath); err == nil && fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("backup dir permissions too open: %o", fi.Mode().Perm())
		}
	})

	t.Run("postgres native pg_dump hides password from argv and restarts service on dump failure", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "xmb")
		binDir := filepath.Join(dir, "mockbin")
		systemdDir := filepath.Join(dir, "systemd")
		backupRoot := filepath.Join(dir, "backups")
		envFile := filepath.Join(dir, "default-xmb")
		argsLog := filepath.Join(dir, "pg_dump_args")
		pwLog := filepath.Join(dir, "pg_dump_pw")
		actions := filepath.Join(dir, "actions")
		statusFile := filepath.Join(dir, "update-status.json")
		for _, d := range []string{filepath.Join(panel, "bin"), binDir, systemdDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(envFile, []byte("XMB_DB_TYPE=postgres\nXMB_DB_DSN=postgres://xmbuser:TopSecretPass42@127.0.0.1:5432/xmb?sslmode=disable\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mockPgDump := `#!/bin/bash
printf '%s\n' "$*" > "$TEST_PG_ARGS"
printf '%s' "${PGPASSWORD:-}" > "$TEST_PG_PW"
if [[ "$TEST_PG_FAIL" == "1" ]]; then
    echo "pg_dump: connection failed for postgres://xmbuser:TopSecretPass42@127.0.0.1/xmb" >&2
    exit 1
fi
out=""
for arg in "$@"; do
    case "$arg" in
        --file=*) out="${arg#--file=}" ;;
    esac
done
if [[ -n "$out" ]]; then
    printf 'PGDMP-MOCK-CUSTOM' > "$out"
else
    printf 'CREATE TABLE nodes(id int);\n'
fi
`
		mockPgRestore := `#!/bin/bash
[[ -s "$2" ]] && grep -q 'PGDMP-MOCK-CUSTOM' "$2"
`
		if err := os.WriteFile(filepath.Join(binDir, "pg_dump"), []byte(mockPgDump), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "pg_restore"), []byte(mockPgRestore), 0o755); err != nil {
			t.Fatal(err)
		}
		newBin := `#!/bin/bash
case "$*" in
  migrate) exit 0 ;;
  'setting -show true') printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: /panel/\n' ;;
  'setting -getCert true') printf 'cert: \n' ;;
  *) exit 99 ;;
esac
`
		archive, digest := makeUpgradeArchiveWithBinary(t, dir, newBin, "#!/bin/bash\nexit 0\n")

		runPG := func(failFlag string) (string, error) {
			_ = os.Remove(actions)
			source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456792"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
setup_fail2ban() { :; }
chown() { :; }
systemctl() {
    echo "systemctl $*" >> "$TEST_ACTIONS"
    if [[ "$1" == "show" ]]; then
        printf 'ActiveState=active\nSubState=running\nMainPID=12346\n'
    fi
    return 0
}
download_release() {
    local output url
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) url="$1"; shift ;; esac
    done
    if [[ "$url" == *.sha256 ]]; then
        printf '%s  panel.tar.gz\n' "$TEST_DIGEST" > "$output"
    else
        cp "$TEST_ARCHIVE" "$output"
    fi
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
trap _report_update_exit EXIT
update_xmb
`
			return runCleanUpgradeShell(
				t,
				source,
				append(isolatedUpgradeEnv(dir),
					"PATH="+binDir+":"+os.Getenv("PATH"),
					"XMB_UPDATE_TAG=v2.1.0",
					"XMB_CLI_PATH="+filepath.Join(dir, "cli-xmb"),
					"XMB_ENV_FILE="+envFile,
					"XMB_DB_FOLDER="+filepath.Join(dir, "etc"),
					"XMB_UPDATE_BACKUP_DIR="+backupRoot,
					"XMB_UPDATE_MIN_STAGE_KB=1",
					"XMB_UPDATE_MIN_INSTALL_KB=1",
					"XMB_UPDATE_MIN_BACKUP_KB=1",
					"XMB_HEALTHCHECK_TIMEOUT=3",
					"XMB_HEALTHCHECK_INTERVAL=1",
					"XMB_HEALTHCHECK_STABLE_CHECKS=1",
					"XMB_HEALTHCHECK_PROBE_CMD=true",
					"TEST_PANEL="+panel,
					"TEST_SYSTEMD="+systemdDir,
					"TEST_STATUS="+statusFile,
					"TEST_ACTIONS="+actions,
					"TEST_ARCHIVE="+archive,
					"TEST_DIGEST="+digest,
					"TEST_PG_ARGS="+argsLog,
					"TEST_PG_PW="+pwLog,
					"TEST_PG_FAIL="+failFlag,
				)...,
			)
		}

		out, err := runPG("1")
		if err == nil {
			t.Fatalf("expected pg_dump failure to abort upgrade, got success: %s", out)
		}
		if strings.Contains(out, "TopSecretPass42") {
			t.Fatalf("pg_dump failure output leaked password: %s", out)
		}
		argsRaw, _ := os.ReadFile(argsLog)
		if strings.Contains(string(argsRaw), "TopSecretPass42") {
			t.Fatalf("pg_dump argv leaked password: %s", argsRaw)
		}
		pwRaw, _ := os.ReadFile(pwLog)
		if string(pwRaw) != "TopSecretPass42" {
			t.Fatalf("PGPASSWORD = %q, want TopSecretPass42", pwRaw)
		}
		actRaw, _ := os.ReadFile(actions)
		if !strings.Contains(string(actRaw), "systemctl stop xmb\nsystemctl start xmb") {
			t.Fatalf("expected untouched service restarted after pg_dump failure, actions=%s", actRaw)
		}
		statusRaw, _ := os.ReadFile(statusFile)
		if strings.Contains(string(statusRaw), "TopSecretPass42") {
			t.Fatalf("status JSON leaked password: %s", statusRaw)
		}

		out, err = runPG("0")
		if err != nil {
			t.Fatalf("expected pg_dump success upgrade to pass: %s (%v)", out, err)
		}
		statusRaw, _ = os.ReadFile(statusFile)
		var st struct {
			State      string `json:"state"`
			BackupPath string `json:"backupPath"`
		}
		if err := json.Unmarshal(statusRaw, &st); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if st.State != "success" {
			t.Fatalf("status state = %q, want success", st.State)
		}
		if _, err := os.Stat(filepath.Join(st.BackupPath, "db", "xmb.pg.dump")); err != nil {
			t.Fatalf("expected pg dump artifact missing: %v", err)
		}
	})
}

func TestUpdateHealthcheckAndRollbackPolicy(t *testing.T) {
	t.Run("compatible start/healthcheck failure safely restores old program without touching DB", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "xmb")
		etcDir := filepath.Join(dir, "etc")
		systemdDir := filepath.Join(dir, "systemd")
		backupRoot := filepath.Join(dir, "backups")
		cliPath := filepath.Join(dir, "cli-xmb")
		statusFile := filepath.Join(dir, "update-status.json")
		markerFile := filepath.Join(panel, "version-marker")
		for _, d := range []string{filepath.Join(panel, "bin"), etcDir, systemdDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\necho OLD_PANEL\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(markerFile, []byte("OLD_MARKER"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cliPath, []byte("OLD_CLI"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(systemdDir, "xmb.service"), []byte("OLD_UNIT"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(etcDir, "xmb.db"), []byte("DB_ORIGINAL_DATA"), 0o600); err != nil {
			t.Fatal(err)
		}

		newBin := `#!/bin/bash
case "$*" in
  migrate) exit 0 ;;
  'setting -show true') printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: /panel/\n' ;;
  'setting -getCert true') printf 'cert: \n' ;;
  *) exit 99 ;;
esac
`
		archive, digest := makeUpgradeArchiveWithBinary(t, dir, newBin, "NEW_CLI")
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456793"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
setup_fail2ban() { :; }
chown() { :; }
command() {
    if [[ "$1" == "-v" && "$2" == "sqlite3" ]]; then return 1; fi
    builtin command "$@"
}
systemctl() {
    if [[ "$1" == "is-active" ]]; then
        if grep -q 'OLD_PANEL' "$TEST_PANEL/xmb" 2>/dev/null; then
            return 0
        fi
        return 3
    fi
    if [[ "$1" == "show" ]]; then
        if grep -q 'OLD_PANEL' "$TEST_PANEL/xmb" 2>/dev/null; then
            printf 'ActiveState=active\nSubState=running\nMainPID=23456\n'
            return 0
        fi
        return 1
    fi
    return 0
}
download_release() {
    local output url
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) url="$1"; shift ;; esac
    done
    if [[ "$url" == *.sha256 ]]; then
        printf '%s  panel.tar.gz\n' "$TEST_DIGEST" > "$output"
    else
        cp "$TEST_ARCHIVE" "$output"
    fi
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
trap _report_update_exit EXIT
update_xmb
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			append(isolatedUpgradeEnv(dir),
				"XMB_UPDATE_TAG=v2.1.0",
				"XMB_CLI_PATH="+cliPath,
				"XMB_DB_FOLDER="+etcDir,
				"XMB_UPDATE_BACKUP_DIR="+backupRoot,
				"XMB_UPDATE_MIN_STAGE_KB=1",
				"XMB_UPDATE_MIN_INSTALL_KB=1",
				"XMB_UPDATE_MIN_BACKUP_KB=1",
				"XMB_HEALTHCHECK_TIMEOUT=1",
				"XMB_HEALTHCHECK_INTERVAL=1",
				"XMB_HEALTHCHECK_STABLE_CHECKS=1",
				"XMB_HEALTHCHECK_PROBE_CMD=true",
				"TEST_PANEL="+panel,
				"TEST_SYSTEMD="+systemdDir,
				"TEST_STATUS="+statusFile,
				"TEST_ARCHIVE="+archive,
				"TEST_DIGEST="+digest,
			)...,
		)
		if err == nil {
			t.Fatalf("expected healthcheck failure to exit non-zero, got success: %s", out)
		}
		binBytes, _ := os.ReadFile(filepath.Join(panel, "xmb"))
		if !strings.Contains(string(binBytes), "OLD_PANEL") {
			t.Fatalf("expected old panel binary restored, got: %s", binBytes)
		}
		cliBytes, _ := os.ReadFile(cliPath)
		if string(cliBytes) != "OLD_CLI" {
			t.Fatalf("expected old CLI restored, got: %q", cliBytes)
		}
		unitBytes, _ := os.ReadFile(filepath.Join(systemdDir, "xmb.service"))
		if string(unitBytes) != "OLD_UNIT" {
			t.Fatalf("expected old unit restored, got: %q", unitBytes)
		}
		dbBytes, _ := os.ReadFile(filepath.Join(etcDir, "xmb.db"))
		if string(dbBytes) != "DB_ORIGINAL_DATA" {
			t.Fatalf("database unexpectedly modified: %q", dbBytes)
		}
		raw, err := os.ReadFile(statusFile)
		if err != nil {
			t.Fatalf("read status: %v", err)
		}
		var st struct {
			State         string `json:"state"`
			Phase         string `json:"phase"`
			RollbackState string `json:"rollbackState"`
			BackupPath    string `json:"backupPath"`
			Reason        string `json:"reason"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("decode status: %v body=%s", err, raw)
		}
		if st.State != "failed" || st.Phase != "healthcheck" || st.RollbackState != "restored" || st.BackupPath == "" {
			t.Fatalf("unexpected rollback status: %+v", st)
		}
	})

	t.Run("migration failure never restarts old binary or overwrites DB and exposes backup steps", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "xmb")
		etcDir := filepath.Join(dir, "etc")
		systemdDir := filepath.Join(dir, "systemd")
		backupRoot := filepath.Join(dir, "backups")
		actions := filepath.Join(dir, "actions")
		statusFile := filepath.Join(dir, "update-status.json")
		for _, d := range []string{filepath.Join(panel, "bin"), etcDir, systemdDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\necho OLD_PANEL\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(etcDir, "xmb.db"), []byte("DB_BEFORE_MIGRATE"), 0o600); err != nil {
			t.Fatal(err)
		}
		newBin := `#!/bin/bash
case "$*" in
  migrate)
    printf 'DB_PARTIALLY_MIGRATED' > "$XMB_DB_FOLDER/xmb.db"
    exit 1
    ;;
  *) exit 99 ;;
esac
`
		archive, digest := makeUpgradeArchiveWithBinary(t, dir, newBin, "NEW_CLI")
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456794"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
setup_fail2ban() { :; }
chown() { :; }
command() {
    if [[ "$1" == "-v" && "$2" == "sqlite3" ]]; then return 1; fi
    builtin command "$@"
}
systemctl() { echo "systemctl $*" >> "$TEST_ACTIONS"; }
download_release() {
    local output url
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) url="$1"; shift ;; esac
    done
    if [[ "$url" == *.sha256 ]]; then
        printf '%s  panel.tar.gz\n' "$TEST_DIGEST" > "$output"
    else
        cp "$TEST_ARCHIVE" "$output"
    fi
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
trap _report_update_exit EXIT
update_xmb
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			append(isolatedUpgradeEnv(dir),
				"XMB_UPDATE_TAG=v2.1.0",
				"XMB_CLI_PATH="+filepath.Join(dir, "cli-xmb"),
				"XMB_DB_FOLDER="+etcDir,
				"XMB_UPDATE_BACKUP_DIR="+backupRoot,
				"XMB_UPDATE_MIN_STAGE_KB=1",
				"XMB_UPDATE_MIN_INSTALL_KB=1",
				"XMB_UPDATE_MIN_BACKUP_KB=1",
				"TEST_PANEL="+panel,
				"TEST_SYSTEMD="+systemdDir,
				"TEST_STATUS="+statusFile,
				"TEST_ACTIONS="+actions,
				"TEST_ARCHIVE="+archive,
				"TEST_DIGEST="+digest,
			)...,
		)
		if err == nil {
			t.Fatalf("expected migrate failure, got success: %s", out)
		}
		actRaw, _ := os.ReadFile(actions)
		if strings.Contains(string(actRaw), "systemctl start") {
			t.Fatalf("migration failure must not restart service: %s", actRaw)
		}
		dbRaw, _ := os.ReadFile(filepath.Join(etcDir, "xmb.db"))
		if string(dbRaw) != "DB_PARTIALLY_MIGRATED" {
			t.Fatalf("migration failure must not auto-overwrite DB, got %q", dbRaw)
		}
		raw, err := os.ReadFile(statusFile)
		if err != nil {
			t.Fatalf("read status: %v", err)
		}
		var st struct {
			State         string `json:"state"`
			Phase         string `json:"phase"`
			RollbackState string `json:"rollbackState"`
			BackupPath    string `json:"backupPath"`
			RecoveryHint  string `json:"recoveryHint"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("decode status: %v body=%s", err, raw)
		}
		if st.State != "failed" || st.Phase != "migrate" || st.RollbackState != "manual_required" || st.BackupPath == "" || !strings.Contains(st.RecoveryHint, "RESTORE.txt") {
			t.Fatalf("unexpected migrate failure status: %+v", st)
		}
		backupDB, err := os.ReadFile(filepath.Join(st.BackupPath, "db", "xmb.db"))
		if err != nil || string(backupDB) != "DB_BEFORE_MIGRATE" {
			t.Fatalf("expected clean pre-migrate DB backup, got %q (%v)", backupDB, err)
		}
	})
}

func TestOldMasterInvokingNewUpdateScriptCompatibility(t *testing.T) {
	dir := t.TempDir()
	panel := filepath.Join(dir, "xmb")
	etcDir := filepath.Join(dir, "etc", "xmb")
	systemdDir := filepath.Join(dir, "systemd")
	binDir := filepath.Join(dir, "mockbin")
	statusFile := filepath.Join(etcDir, "update-status.json")
	for _, d := range []string{filepath.Join(panel, "bin"), etcDir, systemdDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	makeMockSQLite3(t, binDir)
	if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etcDir, "xmb.db"), []byte("SQLite format 3\x00mock"), 0o600); err != nil {
		t.Fatal(err)
	}
	newBin := `#!/bin/bash
case "$*" in
  migrate) exit 0 ;;
  'setting -show true') printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: /panel/\n' ;;
  'setting -getCert true') printf 'cert: \n' ;;
  *) exit 99 ;;
esac
`
	archive, digest := makeUpgradeArchiveWithBinary(t, dir, newBin, "#!/bin/bash\nexit 0\n")
	source := updateHarnessFunctions(t) + `
xmb_folder="$(resolve_xmb_env MAIN_FOLDER /usr/local/xmb)"
xmb_service="$(resolve_xmb_env SERVICE /etc/systemd/system)"
xmb_repo="$(resolve_xmb_env REPO whjacksonli/xmb)"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="$(resolve_xmb_env UPDATE_RUN_ID 0)"
xmb_update_status_file="$(resolve_xmb_env UPDATE_STATUS_FILE /etc/xmb/update-status.json)"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
setup_fail2ban() { :; }
chown() { :; }
systemctl() {
    if [[ "$1" == "show" ]]; then
        printf 'ActiveState=active\nSubState=running\nMainPID=34567\n'
    fi
    return 0
}
download_release() {
    local output url
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) url="$1"; shift ;; esac
    done
    if [[ "$url" == *.sha256 ]]; then
        printf '%s  panel.tar.gz\n' "$TEST_DIGEST" > "$output"
    else
        cp "$TEST_ARCHIVE" "$output"
    fi
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
trap _report_update_exit EXIT
update_xmb
`
	out, err := runCleanUpgradeShell(
		t,
		source,
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"XUI_MAIN_FOLDER="+panel,
		"XUI_SERVICE="+systemdDir,
		"XUI_UPDATE_TAG=v2.1.0",
		"XUI_REPO=whjacksonli/xmb",
		"XUI_UPDATE_RUN_ID=1735689600123456789",
		"XUI_UPDATE_STATUS_FILE="+statusFile,
		"XUI_UPDATE_PROXY=",
		"XUI_DB_FOLDER="+etcDir,
		"XMB_ENV_FILE="+filepath.Join(dir, "etc", "default", "xmb"),
		"XMB_LEGACY_SRC_ENV="+filepath.Join(dir, "etc", "default", "x-ui"),
		"XMB_LEGACY_TARGET_ENV="+filepath.Join(dir, "etc", "default", "xmb"),
		"XMB_LEGACY_SRC_ETC="+filepath.Join(dir, "etc", "x-ui"),
		"XMB_LEGACY_TARGET_ETC="+etcDir,
		"XMB_LEGACY_SRC_FOLDER="+filepath.Join(dir, "usr", "local", "x-ui"),
		"XMB_LEGACY_SRC_CLI="+filepath.Join(dir, "usr", "bin", "x-ui"),
		"XMB_LEGACY_SRC_LOG="+filepath.Join(dir, "var", "log", "x-ui"),
		"XMB_LEGACY_TARGET_LOG="+filepath.Join(dir, "var", "log", "xmb"),
		"XMB_CLI_PATH="+filepath.Join(dir, "usr", "bin", "xmb"),
		"XMB_UPDATE_LOCK_FILE="+filepath.Join(dir, "run", "xmb-update.lock"),
		"XMB_UPDATE_BACKUP_DIR="+filepath.Join(dir, "backups"),
		"XMB_UPDATE_MIN_STAGE_KB=1",
		"XMB_UPDATE_MIN_INSTALL_KB=1",
		"XMB_UPDATE_MIN_BACKUP_KB=1",
		"XMB_HEALTHCHECK_TIMEOUT=3",
		"XMB_HEALTHCHECK_INTERVAL=1",
		"XMB_HEALTHCHECK_STABLE_CHECKS=1",
		"XMB_HEALTHCHECK_PROBE_CMD=true",
		"TEST_ARCHIVE="+archive,
		"TEST_DIGEST="+digest,
	)
	if err != nil {
		t.Fatalf("legacy master invocation failed: %s (%v)", out, err)
	}
	raw, err := os.ReadFile(statusFile)
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	var legacyStatus struct {
		RunID      string `json:"runId"`
		State      string `json:"state"`
		ExitCode   int    `json:"exitCode"`
		FinishedAt int64  `json:"finishedAt"`
	}
	if err := json.Unmarshal(raw, &legacyStatus); err != nil {
		t.Fatalf("legacy struct decode failed: %v body=%s", err, raw)
	}
	if legacyStatus.RunID != "1735689600123456789" || legacyStatus.State != "success" || legacyStatus.ExitCode != 0 || legacyStatus.FinishedAt <= 0 {
		t.Fatalf("unexpected legacy status: %+v", legacyStatus)
	}
}

func TestUpdateSafetyHardeningRegressions(t *testing.T) {
	t.Run("missing sqlite db aborts before stop and never reports success", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "xmb")
		etcDir := filepath.Join(dir, "etc")
		actions := filepath.Join(dir, "actions")
		statusFile := filepath.Join(dir, "update-status.json")
		for _, d := range []string{filepath.Join(panel, "bin"), etcDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456801"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
systemctl() { echo "systemctl $*" >> "$TEST_ACTIONS"; }
trap _report_update_exit EXIT
update_xmb
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			append(isolatedUpgradeEnv(dir),
				"XMB_UPDATE_TAG=v2.1.0",
				"XMB_DB_FOLDER="+etcDir,
				"XMB_UPDATE_MIN_STAGE_KB=1",
				"XMB_UPDATE_MIN_INSTALL_KB=1",
				"XMB_UPDATE_MIN_BACKUP_KB=1",
				"TEST_PANEL="+panel,
				"TEST_SYSTEMD="+filepath.Join(dir, "systemd"),
				"TEST_STATUS="+statusFile,
				"TEST_ACTIONS="+actions,
			)...,
		)
		if err == nil {
			t.Fatalf("expected missing sqlite db failure, got success: %s", out)
		}
		if act, _ := os.ReadFile(actions); len(act) != 0 {
			t.Fatalf("missing sqlite db touched service: %s", act)
		}
		raw, _ := os.ReadFile(statusFile)
		if !strings.Contains(string(raw), `"state":"failed"`) || !strings.Contains(string(raw), "SQLite") {
			t.Fatalf("unexpected status on missing sqlite db: %s", raw)
		}
	})

	t.Run("legacy cutover stops x-ui, backs up before migration, and reloads db folder", func(t *testing.T) {
		dir := t.TempDir()
		legacyFolder := filepath.Join(dir, "usr", "local", "x-ui")
		targetFolder := filepath.Join(dir, "usr", "local", "xmb")
		legacyEtc := filepath.Join(dir, "etc", "x-ui")
		targetEtc := filepath.Join(dir, "etc", "xmb")
		systemdDir := filepath.Join(dir, "etc", "systemd", "system")
		legacyEnv := filepath.Join(dir, "etc", "default", "x-ui")
		targetEnv := filepath.Join(dir, "etc", "default", "xmb")
		legacyCli := filepath.Join(dir, "usr", "bin", "x-ui")
		targetCli := filepath.Join(dir, "usr", "bin", "xmb")
		backupRoot := filepath.Join(dir, "backups")
		statusFile := filepath.Join(dir, "update-status.json")
		migrateSeenDB := filepath.Join(dir, "migrate-seen-db")
		for _, d := range []string{filepath.Join(legacyFolder, "bin"), legacyEtc, systemdDir, filepath.Dir(legacyEnv), filepath.Dir(legacyCli)} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(legacyFolder, "x-ui"), []byte("#!/bin/bash\necho OLD_XUI\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(legacyEtc, "x-ui.db"), []byte("LEGACY_XUI_DB_DATA"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacyEnv, []byte("XUI_DB_FOLDER="+legacyEtc+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacyCli, []byte("#!/bin/bash\necho OLD_XUI_CLI\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(systemdDir, "x-ui.service"), []byte("[Unit]\nDescription=Old XUI\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		newBin := `#!/bin/bash
case "$*" in
  migrate)
    printf '%s|%s\n' "${XUI_DB_FOLDER:-}" "${XMB_DB_FOLDER:-}" > "$TEST_SEEN_DB"
    [[ -f "$TEST_TARGET_ETC/xmb.db" ]] || exit 1
    exit 0
    ;;
  'setting -show true') printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: /panel/\n' ;;
  'setting -getCert true') printf 'cert: \n' ;;
  *) exit 99 ;;
esac
`
		archive, digest := makeUpgradeArchiveWithBinary(t, dir, newBin, "#!/bin/bash\nexit 0\n")
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_LEGACY_FOLDER"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456802"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
setup_fail2ban() { :; }
chown() { :; }
systemctl() {
    if [[ "$1" == "show" ]]; then
        printf 'ActiveState=active\nSubState=running\nMainPID=45678\n'
    fi
    return 0
}
command() {
    if [[ "$1" == "-v" && "$2" == "sqlite3" ]]; then return 1; fi
    builtin command "$@"
}
download_release() {
    local output url
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) url="$1"; shift ;; esac
    done
    if [[ "$url" == *.sha256 ]]; then
        printf '%s  panel.tar.gz\n' "$TEST_DIGEST" > "$output"
    else
        cp "$TEST_ARCHIVE" "$output"
    fi
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
trap _report_update_exit EXIT
update_xmb
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			append(isolatedUpgradeEnv(dir),
				"XMB_UPDATE_TAG=v2.1.0",
				"XMB_CLI_PATH="+targetCli,
				"XMB_ENV_FILE="+targetEnv,
				"XMB_LEGACY_SRC_FOLDER="+legacyFolder,
				"XMB_LEGACY_TARGET_FOLDER="+targetFolder,
				"XMB_LEGACY_SRC_ETC="+legacyEtc,
				"XMB_LEGACY_TARGET_ETC="+targetEtc,
				"XMB_LEGACY_SRC_ENV="+legacyEnv,
				"XMB_LEGACY_TARGET_ENV="+targetEnv,
				"XMB_LEGACY_SRC_CLI="+legacyCli,
				"XMB_UPDATE_BACKUP_DIR="+backupRoot,
				"XMB_UPDATE_MIN_STAGE_KB=1",
				"XMB_UPDATE_MIN_INSTALL_KB=1",
				"XMB_UPDATE_MIN_BACKUP_KB=1",
				"XMB_HEALTHCHECK_TIMEOUT=3",
				"XMB_HEALTHCHECK_INTERVAL=1",
				"XMB_HEALTHCHECK_STABLE_CHECKS=1",
				"XMB_HEALTHCHECK_PROBE_CMD=true",
				"TEST_LEGACY_FOLDER="+legacyFolder,
				"TEST_TARGET_ETC="+targetEtc,
				"TEST_SYSTEMD="+systemdDir,
				"TEST_STATUS="+statusFile,
				"TEST_SEEN_DB="+migrateSeenDB,
				"TEST_ARCHIVE="+archive,
				"TEST_DIGEST="+digest,
			)...,
		)
		if err != nil {
			t.Fatalf("legacy cutover upgrade failed: %s (%v)", out, err)
		}
		raw, err := os.ReadFile(statusFile)
		if err != nil {
			t.Fatalf("read status: %v", err)
		}
		var st struct {
			State      string `json:"state"`
			BackupPath string `json:"backupPath"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if st.State != "success" || st.BackupPath == "" {
			t.Fatalf("unexpected legacy cutover status: %+v", st)
		}
		if b, err := os.ReadFile(filepath.Join(st.BackupPath, "db", "x-ui.db")); err != nil || string(b) != "LEGACY_XUI_DB_DATA" {
			t.Fatalf("legacy db was not backed up before migration: %q (%v)", b, err)
		}
		if b, err := os.ReadFile(filepath.Join(st.BackupPath, "app", "x-ui")); err != nil || !strings.Contains(string(b), "OLD_XUI") {
			t.Fatalf("legacy app was not backed up before migration: %q (%v)", b, err)
		}
		seen, _ := os.ReadFile(migrateSeenDB)
		if !strings.Contains(string(seen), targetEtc) || strings.Contains(string(seen), legacyEtc) {
			t.Fatalf("stale XUI_DB_FOLDER was not refreshed after migration: %q", seen)
		}
	})

	t.Run("restore_previous_program refuses rollback when systemctl stop fails and rejects overlapping paths", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "xmb")
		backupDir := filepath.Join(dir, "backups", "upgrade-1")
		etcDir := filepath.Join(dir, "etc")
		for _, d := range []string{panel, filepath.Join(backupDir, "app"), etcDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("CURRENT_NEW"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(backupDir, "app", "xmb"), []byte("OLD_BACKUP"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(etcDir, "xmb.db"), []byte("SQLITE_DB"), 0o600); err != nil {
			t.Fatal(err)
		}

		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_update_backup_dir="$TEST_BACKUP"
xmb_stage_dir=""
xmb_update_phase="healthcheck"
xmb_update_reason="check failed"
systemctl() {
    if [[ "$1" == "stop" ]]; then return 1; fi
    return 0
}
restore_previous_program "$TEST_CLI"
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			"XMB_DB_FOLDER="+etcDir,
			"TEST_PANEL="+panel,
			"TEST_BACKUP="+backupDir,
			"TEST_SYSTEMD="+filepath.Join(dir, "systemd"),
			"TEST_CLI="+filepath.Join(dir, "cli"),
		)
		if err == nil {
			t.Fatalf("expected restore_previous_program to fail when systemctl stop fails: %s", out)
		}
		cur, _ := os.ReadFile(filepath.Join(panel, "xmb"))
		if string(cur) != "CURRENT_NEW" {
			t.Fatalf("install dir was mutated even though systemctl stop failed: %q", cur)
		}

		overlapSource := updateHarnessFunctions(t) + `
_validate_path_boundaries "$TEST_PANEL" "$TEST_OVERLAP_BACKUP" "sqlite" "$TEST_OVERLAP_DB" ""
`
		if out, err := runCleanUpgradeShell(
			t,
			overlapSource,
			"TEST_PANEL="+panel,
			"TEST_OVERLAP_BACKUP="+filepath.Join(panel, "backups"),
			"TEST_OVERLAP_DB="+etcDir,
		); err == nil {
			t.Fatalf("expected nested backup path inside app dir to be rejected: %s", out)
		}
		if out, err := runCleanUpgradeShell(
			t,
			overlapSource,
			"TEST_PANEL="+panel,
			"TEST_OVERLAP_BACKUP="+backupDir,
			"TEST_OVERLAP_DB="+filepath.Join(panel, "db"),
		); err == nil {
			t.Fatalf("expected nested db path inside app dir to be rejected: %s", out)
		}
	})

	t.Run("schema fingerprint fails on sqlite3 or pg_dump error instead of hashing empty string", func(t *testing.T) {
		dir := t.TempDir()
		etcDir := filepath.Join(dir, "etc")
		binDir := filepath.Join(dir, "bin")
		for _, d := range []string{etcDir, binDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(etcDir, "xmb.db"), []byte("db-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "sqlite3"), []byte("#!/bin/bash\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "pg_dump"), []byte("#!/bin/bash\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		source := updateHarnessFunctions(t) + `
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
_capture_db_schema_fingerprint
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			"PATH="+binDir+":"+os.Getenv("PATH"),
			"XMB_DB_TYPE=sqlite",
			"XMB_DB_FOLDER="+etcDir,
		)
		if err == nil || strings.TrimSpace(out) != "" {
			t.Fatalf("failed sqlite3 must return error and empty fingerprint, got err=%v out=%q", err, out)
		}
		out, err = runCleanUpgradeShell(
			t,
			source,
			"PATH="+binDir+":"+os.Getenv("PATH"),
			"XMB_DB_TYPE=postgres",
			"XMB_DB_DSN=postgres://u:p@127.0.0.1:5432/xmb",
		)
		if err == nil || strings.TrimSpace(out) != "" {
			t.Fatalf("failed pg_dump must return error and empty fingerprint, got err=%v out=%q", err, out)
		}
	})

	t.Run("migrate_legacy_xui refuses conflicting databases and preserves source on stop failure", func(t *testing.T) {
		dir := t.TempDir()
		legacyEtc := filepath.Join(dir, "etc", "x-ui")
		targetEtc := filepath.Join(dir, "etc", "xmb")
		legacyFolder := filepath.Join(dir, "usr", "local", "x-ui")
		targetFolder := filepath.Join(dir, "usr", "local", "xmb")
		systemdDir := filepath.Join(dir, "etc", "systemd", "system")
		for _, d := range []string{legacyEtc, targetEtc, legacyFolder, targetFolder, systemdDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(legacyEtc, "x-ui.db"), []byte("OLD_DB"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(targetEtc, "xmb.db"), []byte("NEW_DB"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(systemdDir, "x-ui.service"), []byte("[Unit]\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		conflictSource := updateHarnessFunctions(t) + `
xmb_service="$TEST_SYSTEMD"
systemctl() { :; }
migrate_legacy_xui "$TEST_TARGET_FOLDER"
`
		if out, err := runCleanUpgradeShell(
			t,
			conflictSource,
			append(isolatedUpgradeEnv(dir),
				"TEST_SYSTEMD="+systemdDir,
				"TEST_TARGET_FOLDER="+targetFolder,
			)...,
		); err == nil {
			t.Fatalf("expected conflict between legacy x-ui.db and target xmb.db to fail: %s", out)
		}
		if got, err := os.ReadFile(filepath.Join(legacyEtc, "x-ui.db")); err != nil || string(got) != "OLD_DB" {
			t.Fatalf("legacy DB must remain preserved on conflict, got %q (%v)", got, err)
		}
		if got, err := os.ReadFile(filepath.Join(targetEtc, "xmb.db")); err != nil || string(got) != "NEW_DB" {
			t.Fatalf("target DB must remain preserved on conflict, got %q (%v)", got, err)
		}

		_ = os.Remove(filepath.Join(targetEtc, "xmb.db"))
		stopFailSource := updateHarnessFunctions(t) + `
xmb_service="$TEST_SYSTEMD"
systemctl() { return 1; }
migrate_legacy_xui "$TEST_TARGET_FOLDER"
`
		if out, err := runCleanUpgradeShell(
			t,
			stopFailSource,
			append(isolatedUpgradeEnv(dir),
				"TEST_SYSTEMD="+systemdDir,
				"TEST_TARGET_FOLDER="+targetFolder,
			)...,
		); err == nil {
			t.Fatalf("expected migrate_legacy_xui to fail when systemctl stop x-ui fails: %s", out)
		}
		if got, err := os.ReadFile(filepath.Join(legacyEtc, "x-ui.db")); err != nil || string(got) != "OLD_DB" {
			t.Fatalf("legacy DB must remain preserved when stop fails, got %q (%v)", got, err)
		}
		if _, err := os.Stat(filepath.Join(systemdDir, "x-ui.service")); err != nil {
			t.Fatalf("legacy unit must remain preserved when stop fails: %v", err)
		}
	})

	t.Run("normal xmb upgrade never invokes migrate_legacy_xui or deletes unbacked legacy files", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "usr", "local", "xmb")
		etcDir := filepath.Join(dir, "etc", "xmb")
		legacyEtc := filepath.Join(dir, "etc", "x-ui")
		systemdDir := filepath.Join(dir, "etc", "systemd", "system")
		binDir := filepath.Join(dir, "mockbin")
		statusFile := filepath.Join(dir, "update-status.json")
		for _, d := range []string{filepath.Join(panel, "bin"), etcDir, legacyEtc, systemdDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		makeMockSQLite3(t, binDir)
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(etcDir, "xmb.db"), []byte("SQLite format 3\x00new"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(legacyEtc, "x-ui.db"), []byte("UNTOUCHED_LEGACY_DB"), 0o600); err != nil {
			t.Fatal(err)
		}
		newBin := `#!/bin/bash
case "$*" in
  migrate) exit 0 ;;
  'setting -show true') printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: /panel/\n' ;;
  'setting -getCert true') printf 'cert: \n' ;;
  *) exit 99 ;;
esac
`
		archive, digest := makeUpgradeArchiveWithBinary(t, dir, newBin, "#!/bin/bash\nexit 0\n")
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456810"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
setup_fail2ban() { :; }
chown() { :; }
systemctl() {
    if [[ "$1" == "show" ]]; then
        printf 'ActiveState=active\nSubState=running\nMainPID=56789\n'
    fi
    return 0
}
download_release() {
    local output url
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) url="$1"; shift ;; esac
    done
    if [[ "$url" == *.sha256 ]]; then
        printf '%s  panel.tar.gz\n' "$TEST_DIGEST" > "$output"
    else
        cp "$TEST_ARCHIVE" "$output"
    fi
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
trap _report_update_exit EXIT
update_xmb
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			append(isolatedUpgradeEnv(dir),
				"PATH="+binDir+":"+os.Getenv("PATH"),
				"XMB_UPDATE_TAG=v2.1.0",
				"XMB_DB_FOLDER="+etcDir,
				"XMB_UPDATE_MIN_STAGE_KB=1",
				"XMB_UPDATE_MIN_INSTALL_KB=1",
				"XMB_UPDATE_MIN_BACKUP_KB=1",
				"XMB_HEALTHCHECK_TIMEOUT=3",
				"XMB_HEALTHCHECK_INTERVAL=1",
				"XMB_HEALTHCHECK_STABLE_CHECKS=1",
				"XMB_HEALTHCHECK_PROBE_CMD=true",
				"TEST_PANEL="+panel,
				"TEST_SYSTEMD="+systemdDir,
				"TEST_STATUS="+statusFile,
				"TEST_ARCHIVE="+archive,
				"TEST_DIGEST="+digest,
			)...,
		)
		if err != nil {
			t.Fatalf("normal xmb upgrade failed: %s (%v)", out, err)
		}
		if got, err := os.ReadFile(filepath.Join(legacyEtc, "x-ui.db")); err != nil || string(got) != "UNTOUCHED_LEGACY_DB" {
			t.Fatalf("normal upgrade modified or deleted legacy db: %q (%v)", got, err)
		}
	})
}

func TestVerifyPanelHealthStrictSystemctlShow(t *testing.T) {
	healthHarness := func(t *testing.T) string {
		t.Helper()
		return upgradeScriptFunction(t, "update.sh", "resolve_xmb_env") + "\n" +
			upgradeScriptFunction(t, "update.sh", "_probe_panel_port") + "\n" +
			upgradeScriptFunction(t, "update.sh", "verify_panel_health") + "\n"
	}

	t.Run("empty systemctl show output retries bounded and fails", func(t *testing.T) {
		dir := t.TempDir()
		showCalls := filepath.Join(dir, "show-calls")
		probeCalls := filepath.Join(dir, "probe-calls")
		source := healthHarness(t) + `
xmb_panel_port="2053"
systemctl() {
    if [[ "$1" == "is-active" ]]; then
        return 0
    fi
    if [[ "$1" == "show" ]]; then
        echo show >> "$TEST_SHOW_CALLS"
        return 0
    fi
    return 0
}
verify_panel_health
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			"XMB_HEALTHCHECK_TIMEOUT=2",
			"XMB_HEALTHCHECK_INTERVAL=1",
			"XMB_HEALTHCHECK_STABLE_CHECKS=1",
			"XMB_HEALTHCHECK_PROBE_CMD=echo probe >> "+upgradeShellQuote(probeCalls),
			"TEST_SHOW_CALLS="+showCalls,
		)
		if err == nil {
			t.Fatalf("expected empty systemctl show output to fail healthcheck, got success: %s", out)
		}
		rawCalls, readErr := os.ReadFile(showCalls)
		if readErr != nil {
			t.Fatalf("expected systemctl show to be invoked: %v", readErr)
		}
		calls := len(strings.Split(strings.TrimSpace(string(rawCalls)), "\n"))
		if calls < 2 || calls > 4 {
			t.Fatalf("expected bounded retries (2..4), got %d calls", calls)
		}
		if _, statErr := os.Stat(probeCalls); !os.IsNotExist(statErr) {
			t.Fatalf("empty systemctl show must not pass into port probe, stat err=%v", statErr)
		}
	})

	t.Run("systemctl show command failure fails even when stdout looks healthy", func(t *testing.T) {
		dir := t.TempDir()
		showCalls := filepath.Join(dir, "show-calls")
		probeCalls := filepath.Join(dir, "probe-calls")
		source := healthHarness(t) + `
xmb_panel_port="2053"
systemctl() {
    if [[ "$1" == "is-active" ]]; then
        return 0
    fi
    if [[ "$1" == "show" ]]; then
        echo show >> "$TEST_SHOW_CALLS"
        printf 'ActiveState=active\nSubState=running\nMainPID=4242\n'
        return 1
    fi
    return 0
}
verify_panel_health
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			"XMB_HEALTHCHECK_TIMEOUT=2",
			"XMB_HEALTHCHECK_INTERVAL=1",
			"XMB_HEALTHCHECK_STABLE_CHECKS=1",
			"XMB_HEALTHCHECK_PROBE_CMD=echo probe >> "+upgradeShellQuote(probeCalls),
			"TEST_SHOW_CALLS="+showCalls,
		)
		if err == nil {
			t.Fatalf("expected failing systemctl show command to fail healthcheck, got success: %s", out)
		}
		rawCalls, readErr := os.ReadFile(showCalls)
		if readErr != nil {
			t.Fatalf("expected systemctl show to be invoked: %v", readErr)
		}
		calls := len(strings.Split(strings.TrimSpace(string(rawCalls)), "\n"))
		if calls < 2 || calls > 4 {
			t.Fatalf("expected bounded retries (2..4), got %d calls", calls)
		}
		if _, statErr := os.Stat(probeCalls); !os.IsNotExist(statErr) {
			t.Fatalf("failing systemctl show must not pass into port probe, stat err=%v", statErr)
		}
	})

	t.Run("invalid state or non-positive MainPID fails", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			output string
		}{
			{name: "inactive state", output: "ActiveState=activating\nSubState=start-pre\nMainPID=4242\n"},
			{name: "non-running substate", output: "ActiveState=active\nSubState=exited\nMainPID=4242\n"},
			{name: "zero MainPID", output: "ActiveState=active\nSubState=running\nMainPID=0\n"},
			{name: "leading zero MainPID", output: "ActiveState=active\nSubState=running\nMainPID=08\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				source := healthHarness(t) + `
xmb_panel_port="2053"
systemctl() {
    if [[ "$1" == "is-active" ]]; then
        return 0
    fi
    if [[ "$1" == "show" ]]; then
        printf '%s' "$TEST_SHOW_OUT"
        return 0
    fi
    return 0
}
verify_panel_health
`
				out, err := runCleanUpgradeShell(
					t,
					source,
					"XMB_HEALTHCHECK_TIMEOUT=1",
					"XMB_HEALTHCHECK_INTERVAL=1",
					"XMB_HEALTHCHECK_STABLE_CHECKS=1",
					"XMB_HEALTHCHECK_PROBE_CMD=true",
					"TEST_SHOW_OUT="+tc.output,
				)
				if err == nil {
					t.Fatalf("expected %s to fail healthcheck, got success: %s", tc.name, out)
				}
			})
		}
	})

	t.Run("transient empty output, show failure, and port failure reset consecutive count before consecutive successes pass", func(t *testing.T) {
		dir := t.TempDir()
		stepFile := filepath.Join(dir, "step")
		probeFile := filepath.Join(dir, "probe")
		probeCmd := `c=0; [[ -f ` + upgradeShellQuote(probeFile) + ` ]] && c=$(cat ` + upgradeShellQuote(probeFile) + `); c=$((c + 1)); printf '%s' "$c" > ` + upgradeShellQuote(probeFile) + `; [[ "$XMB_HEALTHCHECK_PORT" == "2053" && "$c" -ne 4 ]]`
		source := healthHarness(t) + `
xmb_panel_port="2053"
systemctl() {
    if [[ "$1" == "is-active" ]]; then
        return 0
    fi
    if [[ "$1" == "show" ]]; then
        local step=0
        [[ -f "$TEST_STEP_FILE" ]] && step="$(cat "$TEST_STEP_FILE")"
        step=$((step + 1))
        printf '%s' "$step" > "$TEST_STEP_FILE"
        case "$step" in
            2)
                return 0
                ;;
            4)
                printf 'ActiveState=active\nSubState=running\nMainPID=4242\n'
                return 1
                ;;
            *)
                printf 'ActiveState=active\nSubState=running\nMainPID=4242\n'
                return 0
                ;;
        esac
    fi
    return 0
}
verify_panel_health
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			"XMB_HEALTHCHECK_TIMEOUT=20",
			"XMB_HEALTHCHECK_INTERVAL=1",
			"XMB_HEALTHCHECK_STABLE_CHECKS=2",
			"XMB_HEALTHCHECK_PROBE_CMD="+probeCmd,
			"TEST_STEP_FILE="+stepFile,
		)
		if err != nil {
			t.Fatalf("expected consecutive successes after transient failures to pass: %s (%v)", out, err)
		}
		stepRaw, err := os.ReadFile(stepFile)
		if err != nil {
			t.Fatalf("read step count: %v", err)
		}
		steps, err := strconv.Atoi(strings.TrimSpace(string(stepRaw)))
		if err != nil || steps != 8 {
			t.Fatalf("expected exactly 8 show evaluations before 2 consecutive passes, got %q (%v)", stepRaw, err)
		}
		probeRaw, err := os.ReadFile(probeFile)
		if err != nil {
			t.Fatalf("read probe count: %v", err)
		}
		probes, err := strconv.Atoi(strings.TrimSpace(string(probeRaw)))
		if err != nil || probes != 6 {
			t.Fatalf("expected 6 port probes (skipping empty and failed show steps), got %q (%v)", probeRaw, err)
		}
	})

	t.Run("empty systemctl show on upgraded panel triggers rollback to healthy previous panel", func(t *testing.T) {
		dir := t.TempDir()
		panel := filepath.Join(dir, "xmb")
		etcDir := filepath.Join(dir, "etc")
		systemdDir := filepath.Join(dir, "systemd")
		backupRoot := filepath.Join(dir, "backups")
		cliPath := filepath.Join(dir, "cli-xmb")
		statusFile := filepath.Join(dir, "update-status.json")
		for _, d := range []string{filepath.Join(panel, "bin"), etcDir, systemdDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(panel, "xmb"), []byte("#!/bin/bash\necho OLD_PANEL\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cliPath, []byte("OLD_CLI"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(systemdDir, "xmb.service"), []byte("OLD_UNIT"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(etcDir, "xmb.db"), []byte("DB_ORIGINAL_DATA"), 0o600); err != nil {
			t.Fatal(err)
		}
		newBin := `#!/bin/bash
case "$*" in
  migrate) exit 0 ;;
  'setting -show true') printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: /panel/\n' ;;
  'setting -getCert true') printf 'cert: \n' ;;
  *) exit 99 ;;
esac
`
		archive, digest := makeUpgradeArchiveWithBinary(t, dir, newBin, "NEW_CLI")
		source := updateHarnessFunctions(t) + `
xmb_folder="$TEST_PANEL"
xmb_service="$TEST_SYSTEMD"
xmb_repo="whjacksonli/xmb"
xmb_github="https://example.invalid"
xmb_stage_dir=""
xmb_update_run_id="1735689600123456899"
xmb_update_status_file="$TEST_STATUS"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
setup_fail2ban() { :; }
chown() { :; }
command() {
    if [[ "$1" == "-v" && "$2" == "sqlite3" ]]; then return 1; fi
    builtin command "$@"
}
systemctl() {
    if [[ "$1" == "is-active" ]]; then
        return 0
    fi
    if [[ "$1" == "show" ]]; then
        if grep -q 'OLD_PANEL' "$TEST_PANEL/xmb" 2>/dev/null; then
            printf 'ActiveState=active\nSubState=running\nMainPID=23457\n'
            return 0
        fi
        return 0
    fi
    return 0
}
download_release() {
    local output url
    while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; *) url="$1"; shift ;; esac
    done
    if [[ "$url" == *.sha256 ]]; then
        printf '%s  panel.tar.gz\n' "$TEST_DIGEST" > "$output"
    else
        cp "$TEST_ARCHIVE" "$output"
    fi
}
if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi
trap _report_update_exit EXIT
update_xmb
`
		out, err := runCleanUpgradeShell(
			t,
			source,
			append(isolatedUpgradeEnv(dir),
				"XMB_UPDATE_TAG=v2.1.0",
				"XMB_CLI_PATH="+cliPath,
				"XMB_DB_FOLDER="+etcDir,
				"XMB_UPDATE_BACKUP_DIR="+backupRoot,
				"XMB_UPDATE_MIN_STAGE_KB=1",
				"XMB_UPDATE_MIN_INSTALL_KB=1",
				"XMB_UPDATE_MIN_BACKUP_KB=1",
				"XMB_HEALTHCHECK_TIMEOUT=1",
				"XMB_HEALTHCHECK_INTERVAL=1",
				"XMB_HEALTHCHECK_STABLE_CHECKS=1",
				"XMB_HEALTHCHECK_PROBE_CMD=true",
				"TEST_PANEL="+panel,
				"TEST_SYSTEMD="+systemdDir,
				"TEST_STATUS="+statusFile,
				"TEST_ARCHIVE="+archive,
				"TEST_DIGEST="+digest,
			)...,
		)
		if err == nil {
			t.Fatalf("expected empty systemctl show on upgraded panel to trigger failure and rollback: %s", out)
		}
		binBytes, _ := os.ReadFile(filepath.Join(panel, "xmb"))
		if !strings.Contains(string(binBytes), "OLD_PANEL") {
			t.Fatalf("expected old panel binary restored after empty show healthcheck failure, got: %s", binBytes)
		}
		raw, err := os.ReadFile(statusFile)
		if err != nil {
			t.Fatalf("read status: %v", err)
		}
		var st struct {
			State         string `json:"state"`
			Phase         string `json:"phase"`
			RollbackState string `json:"rollbackState"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("decode status: %v body=%s", err, raw)
		}
		if st.State != "failed" || st.Phase != "healthcheck" || st.RollbackState != "restored" {
			t.Fatalf("unexpected rollback status: %+v", st)
		}
	})
}
