package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
			source := upgradeScriptFunction(t, "update.sh", "config_after_update") + "\nxui_folder=" + upgradeShellQuote(dir) + "\nconfig_after_update\n"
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
			out, err := runCleanUpgradeShell(t, source, "XUI_UPDATE_TAG=dev-latest", "xmb_folder="+panel, "TEST_ACTIONS="+actions, "TEST_ARCHIVE="+archive,
				"TEST_DIGEST="+fmt.Sprintf("%x", sha256.Sum256(payload)), "TEST_DOWNLOAD_FAIL="+tc.downloadFail, "TEST_MIGRATION_EXIT="+tc.migrationExit)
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
