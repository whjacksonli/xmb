package panel

import (
	"fmt"
	"os"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

func TestIsNewerVersion(t *testing.T) {
	cases := []struct {
		latest  string
		current string
		want    bool
	}{
		{"v2.9.4", "2.9.3", true},
		{"v2.10.0", "2.9.9", true},
		{"v2.9.3", "2.9.3", false},
		{"v2.9.2", "2.9.3", false},
		{"v3.0.0", "2.9.3", true},
	}

	for _, tc := range cases {
		if got := isNewerVersion(tc.latest, tc.current); got != tc.want {
			t.Fatalf("isNewerVersion(%q, %q) = %v, want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}

func TestStableUpdateInfo(t *testing.T) {
	cases := []struct {
		name         string
		latest       string
		base         string
		panelVersion string
		devBuild     bool
		want         PanelUpdateInfo
	}{
		{
			name: "stable build behind latest", latest: "v3.6.4", base: "3.6.3", panelVersion: "3.6.3",
			want: PanelUpdateInfo{Channel: "stable", CurrentVersion: "3.6.3", LatestVersion: "v3.6.4", UpdateAvailable: true},
		},
		{
			name: "stable build on latest", latest: "v3.6.4", base: "3.6.4", panelVersion: "3.6.4",
			want: PanelUpdateInfo{Channel: "stable", CurrentVersion: "3.6.4", LatestVersion: "v3.6.4", UpdateAvailable: false},
		},
		{
			name: "dev build with older base", latest: "v3.6.4", base: "3.6.1", panelVersion: "dev+bb973a3e", devBuild: true,
			want: PanelUpdateInfo{Channel: "stable", CurrentVersion: "dev+bb973a3e", LatestVersion: "v3.6.4", UpdateAvailable: true},
		},
		{
			name: "dev build with same base cross-grades to stable", latest: "v3.6.4", base: "3.6.4", panelVersion: "dev+2c6e582f", devBuild: true,
			want: PanelUpdateInfo{Channel: "stable", CurrentVersion: "dev+2c6e582f", LatestVersion: "v3.6.4", UpdateAvailable: true},
		},
		{
			name: "dev build ahead of latest stays", latest: "v3.6.4", base: "3.6.5", panelVersion: "dev+0123abcd", devBuild: true,
			want: PanelUpdateInfo{Channel: "stable", CurrentVersion: "dev+0123abcd", LatestVersion: "v3.6.4", UpdateAvailable: false},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stableUpdateInfo(tc.latest, tc.base, tc.panelVersion, tc.devBuild)
			if *got != tc.want {
				t.Fatalf("stableUpdateInfo = %+v, want %+v", *got, tc.want)
			}
		})
	}
}

func unsetPanelTestEnv(t *testing.T, keys ...string) {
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

func TestPanelUpdateSourcesUseFork(t *testing.T) {
	unsetPanelTestEnv(t, "XMB_REPO", "XUI_REPO")
	if want := "https://raw.githubusercontent.com/whjacksonli/xmb/main/update.sh"; panelUpdaterURL != want {
		t.Fatalf("panelUpdaterURL = %q, want %q", panelUpdaterURL, want)
	}
	if want := "https://raw.githubusercontent.com/whjacksonli/xmb/main/update.sh"; panelEffectiveUpdaterURL() != want {
		t.Fatalf("panelEffectiveUpdaterURL() = %q, want %q", panelEffectiveUpdaterURL(), want)
	}
	for tag, want := range map[string]string{
		"":           "https://api.github.com/repos/whjacksonli/xmb/releases/latest",
		"dev-latest": "https://api.github.com/repos/whjacksonli/xmb/releases/tags/dev-latest",
	} {
		if got := panelReleaseAPIURL(tag); got != want {
			t.Errorf("panelReleaseAPIURL(%q) = %q, want %q", tag, got, want)
		}
	}

	t.Run("legacy XUI_REPO fallback", func(t *testing.T) {
		unsetPanelTestEnv(t, "XMB_REPO", "XUI_REPO")
		t.Setenv("XUI_REPO", "customorg/xmb-mirror")
		if want := "https://raw.githubusercontent.com/customorg/xmb-mirror/main/update.sh"; panelEffectiveUpdaterURL() != want {
			t.Fatalf("override panelEffectiveUpdaterURL() = %q, want %q", panelEffectiveUpdaterURL(), want)
		}
		if want := "https://api.github.com/repos/customorg/xmb-mirror/releases/latest"; panelReleaseAPIURL("") != want {
			t.Fatalf("override panelReleaseAPIURL = %q, want %q", panelReleaseAPIURL(""), want)
		}
	})

	t.Run("XMB_REPO wins over XUI_REPO", func(t *testing.T) {
		unsetPanelTestEnv(t, "XMB_REPO", "XUI_REPO")
		t.Setenv("XUI_REPO", "legacyorg/xmb-old")
		t.Setenv("XMB_REPO", "primaryorg/xmb-new")
		if want := "https://raw.githubusercontent.com/primaryorg/xmb-new/main/update.sh"; panelEffectiveUpdaterURL() != want {
			t.Fatalf("conflict panelEffectiveUpdaterURL() = %q, want %q", panelEffectiveUpdaterURL(), want)
		}
		if want := "https://api.github.com/repos/primaryorg/xmb-new/releases/latest"; panelReleaseAPIURL("") != want {
			t.Fatalf("conflict panelReleaseAPIURL = %q, want %q", panelReleaseAPIURL(""), want)
		}
	})

	t.Run("empty or invalid XMB_REPO uses default not XUI_REPO", func(t *testing.T) {
		unsetPanelTestEnv(t, "XMB_REPO", "XUI_REPO")
		t.Setenv("XUI_REPO", "legacyorg/xmb-old")
		t.Setenv("XMB_REPO", "")
		if got := effectivePanelRepository(); got != panelRepository {
			t.Fatalf("empty XMB_REPO = %q, want %q", got, panelRepository)
		}
		t.Setenv("XMB_REPO", "not a repo")
		if got := effectivePanelRepository(); got != panelRepository {
			t.Fatalf("invalid XMB_REPO = %q, want %q", got, panelRepository)
		}
		t.Setenv("XMB_REPO", panelRepository)
		if got := effectivePanelRepository(); got != panelRepository {
			t.Fatalf("default XMB_REPO = %q, want %q", got, panelRepository)
		}
	})
}

func TestResolveUpdateFoldersEnvPrecedence(t *testing.T) {
	t.Run("legacy only", func(t *testing.T) {
		unsetPanelTestEnv(t, "XMB_MAIN_FOLDER", "XUI_MAIN_FOLDER", "XMB_SERVICE", "XUI_SERVICE")
		t.Setenv("XUI_MAIN_FOLDER", "/opt/legacy-xmb")
		t.Setenv("XUI_SERVICE", "/etc/legacy-systemd")
		mainFolder, serviceFolder := resolveUpdateFolders()
		if mainFolder != "/opt/legacy-xmb" || serviceFolder != "/etc/legacy-systemd" {
			t.Fatalf("resolveUpdateFolders = (%q, %q)", mainFolder, serviceFolder)
		}
	})

	t.Run("primary overrides legacy", func(t *testing.T) {
		unsetPanelTestEnv(t, "XMB_MAIN_FOLDER", "XUI_MAIN_FOLDER", "XMB_SERVICE", "XUI_SERVICE")
		t.Setenv("XUI_MAIN_FOLDER", "/opt/legacy-xmb")
		t.Setenv("XUI_SERVICE", "/etc/legacy-systemd")
		t.Setenv("XMB_MAIN_FOLDER", "/opt/primary-xmb")
		t.Setenv("XMB_SERVICE", "/etc/primary-systemd")
		mainFolder, serviceFolder := resolveUpdateFolders()
		if mainFolder != "/opt/primary-xmb" || serviceFolder != "/etc/primary-systemd" {
			t.Fatalf("resolveUpdateFolders = (%q, %q)", mainFolder, serviceFolder)
		}
	})

	t.Run("explicit empty primary does not fall back to legacy", func(t *testing.T) {
		unsetPanelTestEnv(t, "XMB_MAIN_FOLDER", "XUI_MAIN_FOLDER", "XMB_SERVICE", "XUI_SERVICE")
		t.Setenv("XUI_MAIN_FOLDER", "/opt/legacy-xmb")
		t.Setenv("XUI_SERVICE", "/etc/legacy-systemd")
		t.Setenv("XMB_MAIN_FOLDER", "")
		t.Setenv("XMB_SERVICE", "")
		mainFolder, serviceFolder := resolveUpdateFolders()
		if mainFolder == "/opt/legacy-xmb" {
			t.Fatalf("empty XMB_MAIN_FOLDER leaked legacy folder: %q", mainFolder)
		}
		if serviceFolder != "/etc/systemd/system" {
			t.Fatalf("empty XMB_SERVICE = %q, want /etc/systemd/system", serviceFolder)
		}
	})
}

func TestBuildPanelUpdateEnvPairsDualEmitsForTransition(t *testing.T) {
	got := buildPanelUpdateEnvPairs("/usr/local/xmb", "/etc/systemd/system", "dev-latest", "org/xmb", 42, "/etc/xmb/update-status.json", "http://127.0.0.1:8080")
	want := []string{
		"XMB_MAIN_FOLDER=/usr/local/xmb",
		"XUI_MAIN_FOLDER=/usr/local/xmb",
		"XMB_SERVICE=/etc/systemd/system",
		"XUI_SERVICE=/etc/systemd/system",
		"XMB_UPDATE_TAG=dev-latest",
		"XUI_UPDATE_TAG=dev-latest",
		"XMB_REPO=org/xmb",
		"XUI_REPO=org/xmb",
		"XMB_UPDATE_RUN_ID=42",
		"XUI_UPDATE_RUN_ID=42",
		"XMB_UPDATE_STATUS_FILE=/etc/xmb/update-status.json",
		"XUI_UPDATE_STATUS_FILE=/etc/xmb/update-status.json",
		"XMB_UPDATE_PROXY=http://127.0.0.1:8080",
		"XUI_UPDATE_PROXY=http://127.0.0.1:8080",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildPanelUpdateEnvPairs =\n%v\nwant\n%v", got, want)
	}
}

func TestCompareVersionStringsRejectsUnexpectedFormats(t *testing.T) {
	if _, ok := compareVersionStrings("latest", "2.9.3"); ok {
		t.Fatal("expected non-semver latest tag to be rejected")
	}
	if _, ok := compareVersionStrings("v2.9", "2.9.3"); ok {
		t.Fatal("expected short version to be rejected")
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("/usr/bin/curl"); got != "'/usr/bin/curl'" {
		t.Fatalf("unexpected quote result: %s", got)
	}
	if got := shellQuote("/tmp/a'b"); got != "'/tmp/a'\\''b'" {
		t.Fatalf("unexpected quote result with single quote: %s", got)
	}
}

func TestExtractReleaseCommit(t *testing.T) {
	full := "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b"
	cases := []struct {
		name    string
		release service.Release
		want    string
	}{
		{
			name:    "from body marker",
			release: service.Release{Body: "Rolling build\n\ncommit=" + full + "\nbuilt=2026-06-24T00:00:00Z"},
			want:    full,
		},
		{
			name:    "body marker is case-insensitive and wins over target",
			release: service.Release{Body: "COMMIT=" + full, TargetCommitish: "deadbeef"},
			want:    full,
		},
		{
			name:    "fallback to target commit sha",
			release: service.Release{Body: "no marker here", TargetCommitish: full},
			want:    full,
		},
		{
			name:    "branch target is not a commit",
			release: service.Release{Body: "no marker", TargetCommitish: "main"},
			want:    "",
		},
	}
	for _, tc := range cases {
		if got := extractReleaseCommit(&tc.release); got != tc.want {
			t.Fatalf("%s: extractReleaseCommit = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCommitsEqual(t *testing.T) {
	full := "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b"
	cases := []struct {
		a, b string
		want bool
	}{
		{"1a2b3c4d", full, true},  // injected 8-char prefix matches full release sha
		{full, "1a2b3c4d", true},  // order independent
		{"1A2B3C4D", full, true},  // case insensitive
		{"deadbeef", full, false}, // different commit
		{"", full, false},         // empty current never matches
		{"1a2b3c4d", "", false},   // empty latest never matches
	}
	for _, tc := range cases {
		if got := commitsEqual(tc.a, tc.b); got != tc.want {
			t.Fatalf("commitsEqual(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestShortCommit(t *testing.T) {
	if got := shortCommit("1a2b3c4d5e6f7a8b"); got != "1a2b3c4d" {
		t.Fatalf("shortCommit truncation = %q, want %q", got, "1a2b3c4d")
	}
	if got := shortCommit("abc"); got != "abc" {
		t.Fatalf("shortCommit short input = %q, want %q", got, "abc")
	}
}

func resetUpdateSlot(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		updateMu.Lock()
		updateRunning = false
		updateRunID = 0
		updatePID = 0
		updateMu.Unlock()
	})
}

// writeStatusFile hand-writes the status file in the exact wire format
// update.sh itself produces (a bare printf, not Go's json.Marshal), since
// that's the real cross-language contract this package reads in production.
func writeStatusFile(t *testing.T, path string, runID int64, state string) {
	t.Helper()
	body := fmt.Sprintf(`{"runId":"%d","state":"%s","exitCode":0,"finishedAt":%d}`, runID, state, time.Now().Unix())
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAcquireUpdateSlot(t *testing.T) {
	resetUpdateSlot(t)

	if !acquireUpdateSlot(1) {
		t.Fatal("first acquire: got false, want true")
	}
	if acquireUpdateSlot(2) {
		t.Fatal("second acquire while first is held: got true, want false")
	}
	releaseUpdateSlot()
	if !acquireUpdateSlot(3) {
		t.Fatal("acquire after release: got false, want true")
	}
	releaseUpdateSlot()
}

func TestAcquireUpdateSlotExpiresAfterStaleWindow(t *testing.T) {
	resetUpdateSlot(t)

	if !acquireUpdateSlot(1) {
		t.Fatal("first acquire: got false, want true")
	}
	updateMu.Lock()
	updateStarted = time.Now().Add(-(updateStaleAfter + time.Second))
	updateMu.Unlock()

	if !acquireUpdateSlot(2) {
		t.Fatal("acquire after stale window elapsed: got false, want true")
	}
	releaseUpdateSlot()
}

// TestAcquireUpdateSlotWaitsForAliveProcessPastStaleWindow is the regression
// test for the concurrency bug an upstream review found: past
// updateStaleAfter, the old logic freed the slot purely on elapsed time, even
// if the process it launched was still genuinely running (not crashed) --
// update.sh's own package-manager step plus several downloads can plausibly
// run long on a slow host with nothing actually wrong. Now a confirmed-alive
// PID keeps the slot held past the stale window.
func TestAcquireUpdateSlotWaitsForAliveProcessPastStaleWindow(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("processAlive is a no-op stub on non-Linux; this test only exercises real liveness checking on Linux")
	}
	resetUpdateSlot(t)

	if !acquireUpdateSlot(1) {
		t.Fatal("first acquire: got false, want true")
	}
	recordUpdatePID(os.Getpid()) // the test process itself: guaranteed alive
	updateMu.Lock()
	updateStarted = time.Now().Add(-(updateStaleAfter + time.Second))
	updateMu.Unlock()

	if acquireUpdateSlot(2) {
		t.Fatal("acquire past the stale window while the recorded PID is still alive: got true, want false")
	}
	releaseUpdateSlot()
}

// TestAcquireUpdateSlotHardCeilingOverridesLiveness confirms the absolute
// backstop: even a confirmed-alive process can't hold the slot forever, so a
// genuinely wedged run can't lock out retries permanently.
func TestAcquireUpdateSlotHardCeilingOverridesLiveness(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("processAlive is a no-op stub on non-Linux; this test only exercises real liveness checking on Linux")
	}
	resetUpdateSlot(t)

	if !acquireUpdateSlot(1) {
		t.Fatal("first acquire: got false, want true")
	}
	recordUpdatePID(os.Getpid())
	updateMu.Lock()
	updateStarted = time.Now().Add(-(updateHardCeiling + time.Second))
	updateMu.Unlock()

	if !acquireUpdateSlot(2) {
		t.Fatal("acquire past the hard ceiling despite a live PID: got false, want true")
	}
	releaseUpdateSlot()
}

// TestAcquireUpdateSlotReleasesOnTerminalStatus is the regression test for the
// bug adversarial review found: a fast failure used to still lock out retries
// for the full updateStaleAfter window, because acquireUpdateSlot only looked
// at the in-memory started-at timestamp, never at the status file's own
// terminal state.
func TestAcquireUpdateSlotReleasesOnTerminalStatus(t *testing.T) {
	unsetPanelTestEnv(t, "XMB_DB_FOLDER", "XUI_DB_FOLDER")
	t.Setenv("XMB_DB_FOLDER", t.TempDir())
	resetUpdateSlot(t)
	path := config.GetUpdateStatusFilePath()

	if !acquireUpdateSlot(111) {
		t.Fatal("first acquire: got false, want true")
	}
	writeStatusFile(t, path, 111, updateStateFailed)

	if !acquireUpdateSlot(222) {
		t.Fatal("acquire after the in-flight run reported failed: got false, want true (should not wait out updateStaleAfter)")
	}
	releaseUpdateSlot()
}

// TestAcquireUpdateSlotIgnoresStaleUnrelatedStatus confirms the terminal-state
// check is scoped to the run it actually launched: a status file left behind
// by some earlier, unrelated run (different runID) must not be mistaken for
// this run finishing.
func TestAcquireUpdateSlotIgnoresStaleUnrelatedStatus(t *testing.T) {
	unsetPanelTestEnv(t, "XMB_DB_FOLDER", "XUI_DB_FOLDER")
	t.Setenv("XMB_DB_FOLDER", t.TempDir())
	resetUpdateSlot(t)
	path := config.GetUpdateStatusFilePath()

	writeStatusFile(t, path, 999, updateStateSuccess)
	if !acquireUpdateSlot(111) {
		t.Fatal("first acquire: got false, want true")
	}

	if acquireUpdateSlot(222) {
		t.Fatal("acquire while status file only reflects an unrelated older runID: got true, want false")
	}
	releaseUpdateSlot()
}

// TestAcquireUpdateSlotConcurrency proves the check-then-set is actually
// atomic under real concurrent access, not just correct when called
// sequentially. A prior version of this test suite only ever called
// acquireUpdateSlot from a single goroutine, so it gave no signal if the
// mutex's core promise (only one concurrent launch wins) were broken.
func TestAcquireUpdateSlotConcurrency(t *testing.T) {
	resetUpdateSlot(t)

	const attempts = 200
	var wins atomic.Int32
	var wg sync.WaitGroup
	wg.Add(attempts)
	for i := range attempts {
		go func(runID int64) {
			defer wg.Done()
			if acquireUpdateSlot(runID) {
				wins.Add(1)
			}
		}(int64(i))
	}
	wg.Wait()

	if got := wins.Load(); got != 1 {
		t.Fatalf("concurrent acquireUpdateSlot: %d of %d attempts won, want exactly 1", got, attempts)
	}
	releaseUpdateSlot()
}

func TestGetUpdateStatus(t *testing.T) {
	unsetPanelTestEnv(t, "XMB_DB_FOLDER", "XUI_DB_FOLDER")
	t.Setenv("XMB_DB_FOLDER", t.TempDir())
	path := config.GetUpdateStatusFilePath()
	svc := &PanelService{}

	if got := svc.GetUpdateStatus(); got.State != updateStatePending {
		t.Fatalf("missing status file: State = %q, want %q", got.State, updateStatePending)
	}

	writeStatusFile(t, path, 1735689600123456789, updateStateSuccess)
	got := svc.GetUpdateStatus()
	if got.RunID != "1735689600123456789" {
		t.Fatalf("RunID = %q, want %q (must round-trip as a decimal string, not a JSON number, or it loses precision past 2^53 in JS)", got.RunID, "1735689600123456789")
	}
	if got.State != updateStateSuccess {
		t.Fatalf("State = %q, want %q", got.State, updateStateSuccess)
	}

	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := svc.GetUpdateStatus(); got.State != updateStatePending {
		t.Fatalf("corrupt status file: State = %q, want %q", got.State, updateStatePending)
	}

	writeStatusFile(t, path, 1, "some-unrecognized-state")
	if got := svc.GetUpdateStatus(); got.State != updateStatePending {
		t.Fatalf("unrecognized state normalizes to pending: State = %q, want %q", got.State, updateStatePending)
	}
}

func TestGetUpdateStatusExtendedFieldsAndPendingWrite(t *testing.T) {
	unsetPanelTestEnv(t, "XMB_DB_FOLDER", "XUI_DB_FOLDER")
	t.Setenv("XMB_DB_FOLDER", t.TempDir())
	path := config.GetUpdateStatusFilePath()
	svc := &PanelService{}

	const runID int64 = 1735689600123456789
	writePendingUpdateStatus(path, runID, "v2.1.0")
	pending := svc.GetUpdateStatus()
	if pending.RunID != "1735689600123456789" {
		t.Fatalf("pending RunID = %q, want %q", pending.RunID, "1735689600123456789")
	}
	if pending.State != updateStatePending || pending.Phase != "starting" || pending.TargetVersion != "v2.1.0" {
		t.Fatalf("unexpected pending status: %+v", pending)
	}

	richBody := `{"runId":"1735689600123456789","state":"failed","exitCode":2,"finishedAt":1735689650,"phase":"migrate","reason":"数据库迁移失败","rollbackState":"manual_required","backupPath":"/var/backups/xmb/upgrade-1","recoveryHint":"请查看 RESTORE.txt","targetVersion":"v2.1.0","updatedAt":1735689650}`
	if err := os.WriteFile(path, []byte(richBody), 0o644); err != nil {
		t.Fatal(err)
	}
	got := svc.GetUpdateStatus()
	if got.State != updateStateFailed || got.ExitCode != 2 || got.Phase != "migrate" ||
		got.Reason != "数据库迁移失败" || got.RollbackState != "manual_required" ||
		got.BackupPath != "/var/backups/xmb/upgrade-1" || got.RecoveryHint != "请查看 RESTORE.txt" ||
		got.TargetVersion != "v2.1.0" || got.UpdatedAt != 1735689650 {
		t.Fatalf("extended status mismatch: %+v", got)
	}
}

func TestWriteFailedUpdateStatusOnlyMatchesOwnRunID(t *testing.T) {
	unsetPanelTestEnv(t, "XMB_DB_FOLDER", "XUI_DB_FOLDER")
	t.Setenv("XMB_DB_FOLDER", t.TempDir())
	path := config.GetUpdateStatusFilePath()
	svc := &PanelService{}

	const ownRun int64 = 1735689600111222333
	const otherRun int64 = 1735689600999888777

	if !writePendingUpdateStatus(path, ownRun, "v2.1.0") {
		t.Fatal("writePendingUpdateStatus returned false")
	}
	if writeFailedUpdateStatusIfRunIDMatches(path, otherRun, "launch", "v2.1.0", "other failed") {
		t.Fatal("failed write for mismatched runId must not overwrite active run status")
	}
	cur := svc.GetUpdateStatus()
	if cur.RunID != "1735689600111222333" || cur.State != updateStatePending {
		t.Fatalf("active pending run was clobbered: %+v", cur)
	}

	if !writeFailedUpdateStatusIfRunIDMatches(path, ownRun, "launch", "v2.1.0", "systemd-run failed") {
		t.Fatal("failed write for matching runId should succeed")
	}
	after := svc.GetUpdateStatus()
	if after.RunID != "1735689600111222333" || after.State != updateStateFailed ||
		after.Phase != "launch" || after.RollbackState != "not_needed" ||
		after.Reason != "systemd-run failed" || after.FinishedAt <= 0 {
		t.Fatalf("unexpected finalized launch failure status: %+v", after)
	}
}
