package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
)

func buildAgentArchiveWithEntry(t *testing.T, entryName string, script string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte(script)
	if err := tw.WriteHeader(&tar.Header{Name: entryName, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func buildAgentArchive(t *testing.T, script string) []byte {
	t.Helper()
	return buildAgentArchiveWithEntry(t, "xmb-agent/xmb-agent", script)
}

func newReleaseServer(t *testing.T, archive []byte, checksum string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v9.9.9/"+agentReleaseAssetName):
			_, _ = w.Write(archive)
		case strings.HasSuffix(r.URL.Path, "/v9.9.9/"+agentReleaseAssetName+".sha256"):
			_, _ = w.Write([]byte(checksum + "  " + agentReleaseAssetName + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestUpgrader(t *testing.T, releaseHost string, restarts *atomic.Int32) *AgentUpgrader {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "xmb-agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'xmb-agent 2.0.3'\n"), 0o755); err != nil {
		t.Fatalf("write current binary: %v", err)
	}
	return &AgentUpgrader{
		markerPath:     filepath.Join(dir, agentUpgradeMarkerFile),
		binaryPath:     bin,
		currentVersion: "2.0.3",
		releaseHost:    releaseHost,
		httpClient:     &http.Client{Timeout: 10 * time.Second},
		requestRestart: func() { restarts.Add(1) },
	}
}

func TestAgentUpgradeInstallsVerifiedBinaryAndWritesMarker(t *testing.T) {
	archive := buildAgentArchive(t, "#!/bin/sh\necho 'xmb-agent 9.9.9'\n")
	sum := sha256.Sum256(archive)
	srv := newReleaseServer(t, archive, hex.EncodeToString(sum[:]))
	var restarts atomic.Int32
	u := newTestUpgrader(t, srv.URL, &restarts)

	res, err := u.Upgrade(context.Background(), agentproto.UpgradeAgentRequest{Version: "9.9.9", Repo: "owner/repo"})
	if err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	if res.FromVersion != "2.0.3" || res.ToVersion != "9.9.9" || !res.Restarting {
		t.Fatalf("unexpected result %+v", res)
	}
	installed, err := os.ReadFile(u.binaryPath)
	if err != nil || !strings.Contains(string(installed), "xmb-agent 9.9.9") {
		t.Fatalf("expected new binary installed, got %q (%v)", installed, err)
	}
	backup, err := os.ReadFile(u.binaryPath + ".bak")
	if err != nil || !strings.Contains(string(backup), "xmb-agent 2.0.3") {
		t.Fatalf("expected backup of old binary, got %q (%v)", backup, err)
	}
	m, err := u.readMarker()
	if err != nil {
		t.Fatalf("readMarker: %v", err)
	}
	if m.FromVersion != "2.0.3" || m.ToVersion != "9.9.9" || m.BackupPath != u.binaryPath+".bak" {
		t.Fatalf("unexpected marker %+v", m)
	}
	deadline := time.Now().Add(5 * time.Second)
	for restarts.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if restarts.Load() != 1 {
		t.Fatalf("expected one restart request, got %d", restarts.Load())
	}
	if _, err := u.Upgrade(context.Background(), agentproto.UpgradeAgentRequest{Version: "v9.9.9"}); !errors.Is(err, errAgentUpgradeBusy) {
		t.Fatalf("expected busy error after pending restart, got %v", err)
	}
}

func TestAgentUpgradeRejectsChecksumMismatch(t *testing.T) {
	archive := buildAgentArchive(t, "#!/bin/sh\necho 'xmb-agent 9.9.9'\n")
	srv := newReleaseServer(t, archive, strings.Repeat("0", 64))
	var restarts atomic.Int32
	u := newTestUpgrader(t, srv.URL, &restarts)

	_, err := u.Upgrade(context.Background(), agentproto.UpgradeAgentRequest{Version: "v9.9.9"})
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}
	current, _ := os.ReadFile(u.binaryPath)
	if !strings.Contains(string(current), "xmb-agent 2.0.3") {
		t.Fatalf("binary must stay untouched on checksum failure, got %q", current)
	}
	if _, err := os.Stat(u.markerPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker must not exist on failure, stat err = %v", err)
	}
}

func TestAgentUpgradeRejectsVersionMismatch(t *testing.T) {
	archive := buildAgentArchive(t, "#!/bin/sh\necho 'xmb-agent 1.0.0'\n")
	sum := sha256.Sum256(archive)
	srv := newReleaseServer(t, archive, hex.EncodeToString(sum[:]))
	var restarts atomic.Int32
	u := newTestUpgrader(t, srv.URL, &restarts)

	_, err := u.Upgrade(context.Background(), agentproto.UpgradeAgentRequest{Version: "v9.9.9"})
	if err == nil || !strings.Contains(err.Error(), `reports version "1.0.0", expected "9.9.9"`) {
		t.Fatalf("expected version mismatch error, got %v", err)
	}
}

func TestAgentUpgradePrefersThinPackageAndStrictFallback(t *testing.T) {
	t.Run("prefers thin package without downloading full archive", func(t *testing.T) {
		thinArchive := buildAgentArchiveWithEntry(t, "xmb-agent", "#!/bin/sh\necho 'xmb-agent 9.9.9'\n")
		thinSum := sha256.Sum256(thinArchive)
		thinHex := hex.EncodeToString(thinSum[:])

		var fullHits atomic.Int32
		var requestedPaths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestedPaths = append(requestedPaths, r.URL.Path)
			switch r.URL.Path {
			case "/whjacksonli/xmb/releases/download/v9.9.9/" + agentThinReleaseAssetName + ".sha256":
				_, _ = w.Write([]byte(thinHex + "  " + agentThinReleaseAssetName + "\n"))
			case "/whjacksonli/xmb/releases/download/v9.9.9/" + agentThinReleaseAssetName:
				_, _ = w.Write(thinArchive)
			case "/whjacksonli/xmb/releases/download/v9.9.9/" + agentReleaseAssetName,
				"/whjacksonli/xmb/releases/download/v9.9.9/" + agentReleaseAssetName + ".sha256":
				fullHits.Add(1)
				http.Error(w, "should not request full archive", http.StatusInternalServerError)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		var restarts atomic.Int32
		u := newTestUpgrader(t, srv.URL, &restarts)
		res, err := u.Upgrade(context.Background(), agentproto.UpgradeAgentRequest{Version: "v9.9.9"})
		if err != nil {
			t.Fatalf("Upgrade via thin package: %v (paths=%v)", err, requestedPaths)
		}
		if res.ToVersion != "9.9.9" || !res.Restarting {
			t.Fatalf("unexpected upgrade result: %+v", res)
		}
		if fullHits.Load() != 0 {
			t.Fatalf("expected zero full archive requests, got %d", fullHits.Load())
		}
	})

	t.Run("does not fallback when thin package fails checksum or server error", func(t *testing.T) {
		thinArchive := buildAgentArchiveWithEntry(t, "xmb-agent", "#!/bin/sh\necho 'xmb-agent 9.9.9'\n")
		fullArchive := buildAgentArchive(t, "#!/bin/sh\necho 'xmb-agent 9.9.9'\n")
		fullSum := sha256.Sum256(fullArchive)
		fullHex := hex.EncodeToString(fullSum[:])

		var fullHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/"+agentThinReleaseAssetName+".sha256"):
				_, _ = w.Write([]byte(strings.Repeat("a", 64) + "  " + agentThinReleaseAssetName + "\n"))
			case strings.HasSuffix(r.URL.Path, "/"+agentThinReleaseAssetName):
				_, _ = w.Write(thinArchive)
			case strings.HasSuffix(r.URL.Path, "/"+agentReleaseAssetName+".sha256"):
				fullHits.Add(1)
				_, _ = w.Write([]byte(fullHex + "  " + agentReleaseAssetName + "\n"))
			case strings.HasSuffix(r.URL.Path, "/"+agentReleaseAssetName):
				fullHits.Add(1)
				_, _ = w.Write(fullArchive)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		var restarts atomic.Int32
		u := newTestUpgrader(t, srv.URL, &restarts)
		_, err := u.Upgrade(context.Background(), agentproto.UpgradeAgentRequest{Version: "v9.9.9"})
		if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
			t.Fatalf("expected thin sha256 mismatch without fallback, got %v", err)
		}
		if fullHits.Load() != 0 {
			t.Fatalf("must not fallback to full archive on checksum mismatch, fullHits=%d", fullHits.Load())
		}
	})

	t.Run("honors XMB_REPO environment override when request repo is empty", func(t *testing.T) {
		t.Setenv("XMB_REPO", "customorg/xmb-fork")
		thinArchive := buildAgentArchiveWithEntry(t, "xmb-agent", "#!/bin/sh\necho 'xmb-agent 9.9.9'\n")
		thinSum := sha256.Sum256(thinArchive)
		thinHex := hex.EncodeToString(thinSum[:])

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/customorg/xmb-fork/releases/download/v9.9.9/" + agentThinReleaseAssetName + ".sha256":
				_, _ = w.Write([]byte(thinHex + "  " + agentThinReleaseAssetName + "\n"))
			case "/customorg/xmb-fork/releases/download/v9.9.9/" + agentThinReleaseAssetName:
				_, _ = w.Write(thinArchive)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		var restarts atomic.Int32
		u := newTestUpgrader(t, srv.URL, &restarts)
		if _, err := u.Upgrade(context.Background(), agentproto.UpgradeAgentRequest{Version: "v9.9.9"}); err != nil {
			t.Fatalf("Upgrade with XMB_REPO override: %v", err)
		}
	})

	t.Run("RPC req.Repo overrides XMB_REPO and agent ignores legacy XUI_REPO", func(t *testing.T) {
		t.Setenv("XMB_REPO", "envorg/xmb-env")
		t.Setenv("XUI_REPO", "legacyorg/xui-old")
		if got := resolveAgentReleaseRepo("rpcorg/xmb-rpc"); got != "rpcorg/xmb-rpc" {
			t.Fatalf("resolveAgentReleaseRepo with RPC repo = %q, want rpcorg/xmb-rpc", got)
		}
		if got := resolveAgentReleaseRepo(""); got != "envorg/xmb-env" {
			t.Fatalf("resolveAgentReleaseRepo with XMB_REPO = %q, want envorg/xmb-env", got)
		}
		t.Setenv("XMB_REPO", "")
		if got := resolveAgentReleaseRepo(""); got != defaultAgentReleaseRepo {
			t.Fatalf("resolveAgentReleaseRepo with empty XMB_REPO = %q, want %q", got, defaultAgentReleaseRepo)
		}
	})
}

func TestAgentUpgradeResume(t *testing.T) {
	t.Run("rolls back after max attempts", func(t *testing.T) {
		var restarts atomic.Int32
		u := newTestUpgrader(t, "http://127.0.0.1", &restarts)
		u.currentVersion = "9.9.9"
		backup := u.binaryPath + ".bak"
		if err := os.WriteFile(backup, []byte("old"), 0o755); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		marker := &agentUpgradeMarker{FromVersion: "2.0.3", ToVersion: "9.9.9", BinaryPath: u.binaryPath, BackupPath: backup, Attempts: agentUpgradeMaxAttempts}
		if err := atomicWriteJSON(u.markerPath, marker, 0o600); err != nil {
			t.Fatalf("write marker: %v", err)
		}
		if !u.Resume() {
			t.Fatal("expected Resume to request exit after rollback")
		}
		restored, _ := os.ReadFile(u.binaryPath)
		if string(restored) != "old" {
			t.Fatalf("expected backup restored, got %q", restored)
		}
		m, err := u.readMarker()
		if err != nil || !m.RolledBack || !strings.Contains(m.Error, "已自动回滚到 2.0.3") {
			t.Fatalf("expected rolled back marker, got %+v (%v)", m, err)
		}
	})

	t.Run("old binary reports rollback reason", func(t *testing.T) {
		var restarts atomic.Int32
		u := newTestUpgrader(t, "http://127.0.0.1", &restarts)
		marker := &agentUpgradeMarker{FromVersion: "2.0.3", ToVersion: "9.9.9", RolledBack: true, Error: "回滚原因"}
		if err := atomicWriteJSON(u.markerPath, marker, 0o600); err != nil {
			t.Fatalf("write marker: %v", err)
		}
		if u.Resume() {
			t.Fatal("old binary must not exit")
		}
		if got := u.LastError(); got != "回滚原因" {
			t.Fatalf("expected last error %q, got %q", "回滚原因", got)
		}
		if _, err := os.Stat(u.markerPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marker should be removed, stat err = %v", err)
		}
	})

	t.Run("stable session confirms upgrade", func(t *testing.T) {
		var restarts atomic.Int32
		u := newTestUpgrader(t, "http://127.0.0.1", &restarts)
		u.currentVersion = "9.9.9"
		marker := &agentUpgradeMarker{FromVersion: "2.0.3", ToVersion: "9.9.9", BinaryPath: u.binaryPath, BackupPath: u.binaryPath + ".bak"}
		if err := atomicWriteJSON(u.markerPath, marker, 0o600); err != nil {
			t.Fatalf("write marker: %v", err)
		}
		if u.Resume() {
			t.Fatal("first attempt must not exit")
		}
		u.MarkSessionStable()
		if _, err := os.Stat(u.markerPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marker should be cleared after confirmation, stat err = %v", err)
		}
		if restarts.Load() != 0 {
			t.Fatalf("confirmed upgrade must not restart, got %d", restarts.Load())
		}
	})
}
