package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func installCertHarnessSource(t *testing.T, certRoot string) string {
	t.Helper()
	certFuncs := map[string]bool{
		"setup_ssl_certificate": true,
		"setup_ip_certificate":  true,
		"ssl_cert_issue":        true,
	}
	var parts []string
	for _, fn := range []string{
		"resolve_xmb_env",
		"is_ipv4",
		"is_ipv6",
		"is_ip",
		"is_domain",
		"acme_listen_flag",
		"is_port_in_use",
		"prompt_or_default",
		"setup_ssl_certificate",
		"setup_ip_certificate",
		"ssl_cert_issue",
	} {
		extracted := upgradeScriptFunction(t, "install.sh", fn)
		if certFuncs[fn] && !strings.Contains(extracted, "/root/cert") {
			t.Fatalf("install.sh %s missing expected /root/cert path before test replacement", fn)
		}
		patched := strings.ReplaceAll(extracted, "/root/cert", certRoot)
		if strings.Contains(patched, "/root/cert") {
			t.Fatalf("install.sh %s still references /root/cert after test replacement", fn)
		}
		parts = append(parts, patched)
	}
	guard := `
install_acme() {
    echo "INTERCEPTED_INSTALL_ACME" >&2
    return 97
}
curl() {
    echo "INTERCEPTED_NETWORK_CURL" >&2
    return 98
}
`
	return guard + strings.Join(parts, "\n") + "\n"
}

func isolatedWriteInstallResultSource(t *testing.T, tempEtcXmbDir string) string {
	t.Helper()
	raw := upgradeScriptFunction(t, "install.sh", "write_install_result")
	const origFileDecl = `local result_file="/etc/xmb/install-result.env"`
	const origInstallDir = `install -d -m 700 "/etc/xmb"`
	if !strings.Contains(raw, origFileDecl) {
		t.Fatalf("write_install_result must hardcode %s", origFileDecl)
	}
	if !strings.Contains(raw, origInstallDir) {
		t.Fatalf("write_install_result must hardcode %s", origInstallDir)
	}
	quotedFile := upgradeShellQuote(filepath.Join(tempEtcXmbDir, "install-result.env"))
	quotedDir := upgradeShellQuote(tempEtcXmbDir)
	patched := strings.Replace(raw, origFileDecl, "local result_file="+quotedFile, 1)
	patched = strings.Replace(patched, origInstallDir, "install -d -m 700 "+quotedDir, 1)
	if strings.Contains(patched, "/etc/xmb") || strings.Contains(patched, "/etc/") {
		t.Fatalf("patched write_install_result still references /etc")
	}
	return patched
}

func writeFakeAcmeAndPanelBins(t *testing.T, homeDir, panelDir, callLogPath string) {
	t.Helper()
	acmeDir := filepath.Join(homeDir, ".acme.sh")
	if err := os.MkdirAll(acmeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(panelDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acmeScript := `#!/usr/bin/env bash
set -euo pipefail
printf 'ACME:' >> "$TEST_CALL_LOG"
for arg in "$@"; do
    printf '[%s]' "$arg" >> "$TEST_CALL_LOG"
done
printf '\n' >> "$TEST_CALL_LOG"

cmd="${1:-}"
case "$cmd" in
    --list)
        if [[ -n "${TEST_ACME_LIST_LINE:-}" ]]; then
            printf '%s\n' "$TEST_ACME_LIST_LINE"
        fi
        exit 0
        ;;
    --issue)
        if [[ "${TEST_ACME_ISSUE_FAIL:-0}" == "1" ]]; then
            exit 1
        fi
        exit 0
        ;;
    --installcert)
        if [[ "${TEST_ACME_INSTALL_FAIL:-0}" == "1" ]]; then
            exit 1
        fi
        key_file=""
        chain_file=""
        while [[ $# -gt 0 ]]; do
            case "$1" in
                --key-file) key_file="$2"; shift 2 ;;
                --fullchain-file) chain_file="$2"; shift 2 ;;
                *) shift ;;
            esac
        done
        mkdir -p "$(dirname "$key_file")" "$(dirname "$chain_file")"
        printf 'PRIVATE-KEY-DATA\n' > "$key_file"
        chmod 644 "$key_file"
        printf 'FULLCHAIN-DATA\n' > "$chain_file"
        chmod 600 "$chain_file"
        printf 'Installing key to: %s\nInstalling full chain to: %s\n' "$key_file" "$chain_file"
        exit 0
        ;;
    --upgrade)
        exit "${TEST_ACME_UPGRADE_RC:-0}"
        ;;
    *)
        exit 0
        ;;
esac
`
	if err := os.WriteFile(filepath.Join(acmeDir, "acme.sh"), []byte(acmeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	xmbScript := `#!/usr/bin/env bash
set -euo pipefail
if [[ "${1:-}" == "setting" && "${2:-}" == "-show" ]]; then
    printf 'hasDefaultCredential: false\nport: 2053\nwebBasePath: /panel/\n'
    exit 0
fi
printf 'XMB:' >> "$TEST_CALL_LOG"
for arg in "$@"; do
    printf '[%s]' "$arg" >> "$TEST_CALL_LOG"
done
printf '\n' >> "$TEST_CALL_LOG"
`
	if err := os.WriteFile(filepath.Join(panelDir, "xmb"), []byte(xmbScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(callLogPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertCertPermsAndPanelCall(t *testing.T, certDir, callLogPath string) {
	t.Helper()
	keyPath := filepath.Join(certDir, "privkey.pem")
	chainPath := filepath.Join(certDir, "fullchain.pem")

	keyInfo, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key %q: %v", keyPath, err)
	}
	if got := keyInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("privkey.pem perm = %04o, want 0600", got)
	}

	chainInfo, err := os.Stat(chainPath)
	if err != nil {
		t.Fatalf("stat fullchain %q: %v", chainPath, err)
	}
	if got := chainInfo.Mode().Perm(); got != 0o644 {
		t.Fatalf("fullchain.pem perm = %04o, want 0644", got)
	}

	rawLog, err := os.ReadFile(callLogPath)
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	wantCall := "XMB:[cert][-webCert][" + chainPath + "][-webCertKey][" + keyPath + "]"
	if !strings.Contains(string(rawLog), wantCall) {
		t.Fatalf("call log missing exact space-preserving xmb cert call:\nwant: %s\ngot:\n%s", wantCall, string(rawLog))
	}
}

func TestInstallCertFunctionsHandleSpaceContainingPaths(t *testing.T) {
	t.Run("setup_ssl_certificate quotes space-containing certPath HOME and xmb_folder", func(t *testing.T) {
		base := t.TempDir()
		homeDir := filepath.Join(base, "home with spaces")
		panelDir := filepath.Join(base, "xmb app dir")
		certRoot := filepath.Join(base, "cert root with spaces")
		callLog := filepath.Join(base, "calls.log")
		writeFakeAcmeAndPanelBins(t, homeDir, panelDir, callLog)

		source := installCertHarnessSource(t, certRoot) + `
NONINTERACTIVE=1
xmb_folder="$TEST_PANEL_DIR"
acme_listen_flag() { echo ""; }
systemctl() { return 0; }
setup_ssl_certificate "panel.example.com" "203.0.113.10" "2053" "panel"
`
		out, err := runCleanUpgradeShell(t, source,
			"HOME="+homeDir,
			"TEST_PANEL_DIR="+panelDir,
			"TEST_CALL_LOG="+callLog,
		)
		if err != nil {
			t.Fatalf("setup_ssl_certificate failed on space path: %v\n%s", err, out)
		}
		assertCertPermsAndPanelCall(t, filepath.Join(certRoot, "panel.example.com"), callLog)
	})

	t.Run("setup_ip_certificate quotes space-containing certDir on success and cleanup failure", func(t *testing.T) {
		base := t.TempDir()
		homeDir := filepath.Join(base, "ip home spaces")
		panelDir := filepath.Join(base, "ip panel spaces")
		certRoot := filepath.Join(base, "ip cert dir spaces")
		callLog := filepath.Join(base, "calls.log")
		writeFakeAcmeAndPanelBins(t, homeDir, panelDir, callLog)

		siblingGuard := filepath.Join(base, "ip")
		if err := os.MkdirAll(siblingGuard, 0o700); err != nil {
			t.Fatal(err)
		}

		commonPrelude := installCertHarnessSource(t, certRoot) + `
NONINTERACTIVE=1
xmb_folder="$TEST_PANEL_DIR"
is_port_in_use() { return 1; }
systemctl() { return 0; }
`
		failOut, failErr := runCleanUpgradeShell(t, commonPrelude+`setup_ip_certificate "203.0.113.25" "2001:db8::25"`+"\n",
			"HOME="+homeDir,
			"TEST_PANEL_DIR="+panelDir,
			"TEST_CALL_LOG="+callLog,
			"TEST_ACME_ISSUE_FAIL=1",
			"XMB_ACME_HTTP_PORT=8088",
		)
		if failErr == nil {
			t.Fatalf("expected setup_ip_certificate to fail when issuance fails: %s", failOut)
		}
		if _, err := os.Stat(filepath.Join(certRoot, "ip")); !os.IsNotExist(err) {
			t.Fatalf("expected space-containing certDir %q removed on failure, stat err=%v", filepath.Join(certRoot, "ip"), err)
		}
		if _, err := os.Stat(siblingGuard); err != nil {
			t.Fatalf("unquoted rm would endanger unrelated path; sibling %q missing: %v", siblingGuard, err)
		}

		okOut, okErr := runCleanUpgradeShell(t, commonPrelude+`setup_ip_certificate "203.0.113.25" "2001:db8::25"`+"\n",
			"HOME="+homeDir,
			"TEST_PANEL_DIR="+panelDir,
			"TEST_CALL_LOG="+callLog,
			"XMB_ACME_HTTP_PORT=8088",
		)
		if okErr != nil {
			t.Fatalf("setup_ip_certificate failed on space path: %v\n%s", okErr, okOut)
		}
		assertCertPermsAndPanelCall(t, filepath.Join(certRoot, "ip"), callLog)
	})

	t.Run("ssl_cert_issue quotes space-containing certPath across issue install and chmod branches", func(t *testing.T) {
		for _, upgradeRC := range []string{"0", "1"} {
			t.Run("auto_upgrade_rc_"+upgradeRC, func(t *testing.T) {
				base := t.TempDir()
				homeDir := filepath.Join(base, "manual home spaces")
				panelDir := filepath.Join(base, "manual panel spaces")
				certRoot := filepath.Join(base, "manual cert spaces")
				callLog := filepath.Join(base, "calls.log")
				writeFakeAcmeAndPanelBins(t, homeDir, panelDir, callLog)

				source := installCertHarnessSource(t, certRoot) + `
NONINTERACTIVE=1
xmb_folder="$TEST_PANEL_DIR"
acme_listen_flag() { echo "--listen-v6"; }
systemctl() { return 0; }
rc-service() { return 0; }
ssl_cert_issue
`
				out, err := runCleanUpgradeShell(t, source,
					"HOME="+homeDir,
					"TEST_PANEL_DIR="+panelDir,
					"TEST_CALL_LOG="+callLog,
					"TEST_ACME_UPGRADE_RC="+upgradeRC,
					"XMB_DOMAIN=sub.example.com",
					"XMB_ACME_HTTP_PORT=8080",
				)
				if err != nil {
					t.Fatalf("ssl_cert_issue failed (upgradeRC=%s): %v\n%s", upgradeRC, err, out)
				}
				assertCertPermsAndPanelCall(t, filepath.Join(certRoot, "sub.example.com"), callLog)
			})
		}
	})

	t.Run("unset HOME falls back to tilde or root home without network curl", func(t *testing.T) {
		base := t.TempDir()
		fakeRootHome := filepath.Join(base, "root home fallback")
		panelDir := filepath.Join(base, "panel dir")
		certRoot := filepath.Join(base, "cert dir")
		callLog := filepath.Join(base, "calls.log")
		writeFakeAcmeAndPanelBins(t, fakeRootHome, panelDir, callLog)

		harness := installCertHarnessSource(t, certRoot)
		if !strings.Contains(harness, "acme_home=~") || !strings.Contains(harness, `acme_home="/root"`) {
			t.Fatalf("expected tilde and /root fallback in cert functions")
		}
		patched := strings.ReplaceAll(harness, "acme_home=~", `acme_home=""`)
		patched = strings.ReplaceAll(patched, `acme_home="/root"`, `acme_home=`+upgradeShellQuote(fakeRootHome))

		source := patched + `
unset HOME
NONINTERACTIVE=1
xmb_folder="$TEST_PANEL_DIR"
acme_listen_flag() { echo ""; }
systemctl() { return 0; }
setup_ssl_certificate "fallback.example.com" "203.0.113.10" "2053" "panel"
`
		out, err := runCleanUpgradeShell(t, source,
			"TEST_PANEL_DIR="+panelDir,
			"TEST_CALL_LOG="+callLog,
		)
		if err != nil {
			t.Fatalf("unset HOME fallback failed: %v\n%s", err, out)
		}
		if strings.Contains(out, "INTERCEPTED_") {
			t.Fatalf("unexpected fallback to install_acme or curl:\n%s", out)
		}
		assertCertPermsAndPanelCall(t, filepath.Join(certRoot, "fallback.example.com"), callLog)
	})
}

func TestWriteInstallResultDualWritesAllSevenPairs(t *testing.T) {
	t.Run("dual writes 7 equal pairs escapes special chars and restores umask", func(t *testing.T) {
		dir := t.TempDir()
		tempEtcXmb := filepath.Join(dir, "etc xmb")
		resultFile := filepath.Join(tempEtcXmb, "install-result.env")
		pwnMarker := filepath.Join(dir, "pwned")
		fn := isolatedWriteInstallResultSource(t, tempEtcXmb)

		userVal := `admin 'user' "q"`
		passVal := "sample $(touch " + pwnMarker + ") `id` $HOME ; & \\end"
		portVal := "2053"
		wbpVal := "panel_path"
		schemeVal := "https"
		hostVal := "panel.example.com"
		tokenVal := "sample_tok$123'abc"
		dbTypeVal := "postgres"

		source := fn + `
umask 0022
write_install_result "$T_USER" "$T_PASS" "$T_PORT" "$T_WBP" "$T_SCHEME" "$T_HOST" "$T_TOKEN" "$T_DB"
after_umask=$(umask)
printf 'AFTER_UMASK=%s\n' "$after_umask"
unset XMB_USERNAME XMB_PASSWORD XMB_PANEL_PORT XMB_WEB_BASE_PATH XMB_ACCESS_URL XMB_API_TOKEN XMB_DB_TYPE
unset XUI_USERNAME XUI_PASSWORD XUI_PANEL_PORT XUI_WEB_BASE_PATH XUI_ACCESS_URL XUI_API_TOKEN XUI_DB_TYPE
. "$TEST_RESULT_FILE"
for suffix in USERNAME PASSWORD PANEL_PORT WEB_BASE_PATH ACCESS_URL API_TOKEN DB_TYPE; do
    xmb_var="XMB_${suffix}"
    xui_var="XUI_${suffix}"
    [[ "${!xmb_var}" == "${!xui_var}" ]] || { echo "pair mismatch for field ${suffix}" >&2; exit 21; }
done
[[ "$XMB_USERNAME" == "$T_USER" ]] || { echo "username field mismatch" >&2; exit 22; }
[[ "$XMB_PASSWORD" == "$T_PASS" ]] || { echo "password field mismatch" >&2; exit 23; }
[[ "$XMB_PANEL_PORT" == "$T_PORT" ]] || { echo "port field mismatch" >&2; exit 24; }
[[ "$XMB_WEB_BASE_PATH" == "$T_WBP" ]] || { echo "webBasePath field mismatch" >&2; exit 25; }
[[ "$XMB_ACCESS_URL" == "https://panel.example.com:2053/panel_path" ]] || { echo "accessUrl field mismatch" >&2; exit 26; }
[[ "$XMB_API_TOKEN" == "$T_TOKEN" ]] || { echo "apiToken field mismatch" >&2; exit 27; }
[[ "$XMB_DB_TYPE" == "$T_DB" ]] || { echo "dbType field mismatch" >&2; exit 28; }
`
		out, err := runCleanUpgradeShell(t, source,
			"TEST_RESULT_FILE="+resultFile,
			"T_USER="+userVal,
			"T_PASS="+passVal,
			"T_PORT="+portVal,
			"T_WBP="+wbpVal,
			"T_SCHEME="+schemeVal,
			"T_HOST="+hostVal,
			"T_TOKEN="+tokenVal,
			"T_DB="+dbTypeVal,
		)
		if err != nil {
			t.Fatalf("write_install_result failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "AFTER_UMASK=0022") {
			t.Fatalf("caller umask was not restored after success, output:\n%s", out)
		}
		if _, err := os.Stat(pwnMarker); !os.IsNotExist(err) {
			t.Fatalf("command substitution inside field was executed when sourcing install-result.env")
		}
		info, err := os.Stat(resultFile)
		if err != nil {
			t.Fatalf("stat result file: %v", err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("install-result.env perm = %04o, want 0600", got)
		}
		dirInfo, err := os.Stat(tempEtcXmb)
		if err != nil {
			t.Fatalf("stat result dir: %v", err)
		}
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Fatalf("result dir perm = %04o, want 0700", got)
		}
	})

	t.Run("empty host falls back to SERVER_IP_UNKNOWN in both XMB_ACCESS_URL and XUI_ACCESS_URL", func(t *testing.T) {
		dir := t.TempDir()
		tempEtcXmb := filepath.Join(dir, "etc-xmb")
		resultFile := filepath.Join(tempEtcXmb, "install-result.env")
		fn := isolatedWriteInstallResultSource(t, tempEtcXmb)
		source := fn + `
write_install_result "u1" "p1" "8443" "sec" "http" "" "tok1" "sqlite"
. "$TEST_RESULT_FILE"
[[ "$XMB_ACCESS_URL" == "http://SERVER_IP_UNKNOWN:8443/sec" ]] || { echo "unexpected XMB_ACCESS_URL fallback" >&2; exit 31; }
[[ "$XUI_ACCESS_URL" == "http://SERVER_IP_UNKNOWN:8443/sec" ]] || { echo "unexpected XUI_ACCESS_URL fallback" >&2; exit 32; }
`
		out, err := runCleanUpgradeShell(t, source, "TEST_RESULT_FILE="+resultFile)
		if err != nil {
			t.Fatalf("unknown host fallback failed: %v\n%s", err, out)
		}
	})

	t.Run("write failure returns non-zero emits warning restores umask and skips chmod chown", func(t *testing.T) {
		dir := t.TempDir()
		tempEtcXmb := filepath.Join(dir, "etc xmb fail")
		dirTarget := filepath.Join(tempEtcXmb, "install-result.env")
		if err := os.MkdirAll(dirTarget, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dirTarget, 0o755); err != nil {
			t.Fatal(err)
		}
		fn := isolatedWriteInstallResultSource(t, tempEtcXmb)
		source := fn + `
chown() {
    echo "UNEXPECTED_CHOWN_ON_FAILURE" >&2
    exit 42
}
umask 0027
if write_install_result "u1" "p1" "2053" "p" "https" "1.2.3.4" "tok" "sqlite"; then
    echo "UNEXPECTED_SUCCESS"
    exit 41
fi
printf 'FAIL_AFTER_UMASK=%s\n' "$(umask)"
`
		out, err := runCleanUpgradeShell(t, source)
		if err != nil {
			t.Fatalf("failure-path harness unexpected exit: %v\n%s", err, out)
		}
		if !strings.Contains(out, "Warning: failed to write") {
			t.Fatalf("expected failure warning in output, got:\n%s", out)
		}
		if !strings.Contains(out, "FAIL_AFTER_UMASK=0027") {
			t.Fatalf("caller umask was not restored on write failure, got:\n%s", out)
		}
		targetInfo, err := os.Stat(dirTarget)
		if err != nil {
			t.Fatalf("stat pre-existing target dir: %v", err)
		}
		if got := targetInfo.Mode().Perm(); got != 0o755 {
			t.Fatalf("failed write must not chmod target directory: perm = %04o, want 0755", got)
		}
	})
}

func TestCheckNoLineCommentsScript(t *testing.T) {
	t.Run("allows compiler directives and URLs while rejecting added line comments", func(t *testing.T) {
		dir := t.TempDir()
		cleanGo := filepath.Join(dir, "clean.go")
		cleanContent := strings.Join([]string{
			"//go:build linux",
			"//go:generate stringer -type=Kind",
			"package sample",
			`const apiURL = "https://panel.example.com:2053/panel/api"`,
			`const cdnURL = "//cdn.example.com/app.js"`,
			`const rawTpl = ` + "`ws://127.0.0.1:2053/ws // inside raw literal`" + ``,
			"/* block comment containing // not a line comment */",
		}, "\n") + "\n"
		if err := os.WriteFile(cleanGo, []byte(cleanContent), 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := runCleanUpgradeShell(t, `bash scripts/check-no-line-comments.sh --files "$TEST_FILE"`, "TEST_FILE="+cleanGo)
		if err != nil {
			t.Fatalf("expected clean file with directives and URLs to pass, got: %v\n%s", err, out)
		}

		badTS := filepath.Join(dir, "bad.ts")
		badContent := "export const base = 'https://example.com'; " + "/" + "/ trailing comment\n"
		if err := os.WriteFile(badTS, []byte(badContent), 0o600); err != nil {
			t.Fatal(err)
		}
		badOut, badErr := runCleanUpgradeShell(t, `bash scripts/check-no-line-comments.sh --files "$TEST_FILE"`, "TEST_FILE="+badTS)
		if badErr == nil {
			t.Fatalf("expected trailing line comment to be rejected, output:\n%s", badOut)
		}
	})
}
