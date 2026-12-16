package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
)

const (
	defaultAgentReleaseRepo   = "whjacksonli/xmb"
	defaultAgentReleaseHost   = "https://github.com"
	agentThinReleaseAssetName = "xmb-agent-bin-linux-amd64.tar.gz"
	agentReleaseAssetName     = "xmb-agent-linux-amd64.tar.gz"
	agentUpgradeMarkerFile    = "upgrade.json"
	agentUpgradeConfirmWindow = 3 * time.Minute
	agentUpgradeStableSession = 20 * time.Second
	agentUpgradeMaxAttempts   = 3
	agentUpgradeRestartDelay  = 2 * time.Second
	maxAgentArchiveBytes      = 256 << 20
	maxAgentBinaryBytes       = 128 << 20
)

var (
	agentReleaseTagRegex  = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	agentReleaseRepoRegex = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	errAgentUpgradeBusy   = errors.New("agent upgrade already in progress")
)

type agentUpgradeMarker struct {
	FromVersion string `json:"fromVersion"`
	ToVersion   string `json:"toVersion"`
	BinaryPath  string `json:"binaryPath"`
	BackupPath  string `json:"backupPath"`
	StartedAt   int64  `json:"startedAt"`
	Attempts    int    `json:"attempts"`
	RolledBack  bool   `json:"rolledBack,omitempty"`
	Error       string `json:"error,omitempty"`
}

type AgentUpgrader struct {
	markerPath     string
	binaryPath     string
	currentVersion string
	releaseHost    string
	httpClient     *http.Client
	requestRestart func()

	mu        sync.Mutex
	busy      bool
	pending   *agentUpgradeMarker
	confirmCh chan struct{}
	lastError string
}

func NewAgentUpgrader(cfg *AgentConfig, currentVersion string, requestRestart func()) *AgentUpgrader {
	bin, err := os.Executable()
	if err == nil {
		if resolved, rErr := filepath.EvalSymlinks(bin); rErr == nil {
			bin = resolved
		}
	}
	return &AgentUpgrader{
		markerPath:     filepath.Join(filepath.Dir(cfg.StatePath), agentUpgradeMarkerFile),
		binaryPath:     bin,
		currentVersion: currentVersion,
		releaseHost:    defaultAgentReleaseHost,
		httpClient:     &http.Client{Timeout: 5 * time.Minute},
		requestRestart: requestRestart,
	}
}

func (u *AgentUpgrader) LastError() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.lastError
}

func (u *AgentUpgrader) readMarker() (*agentUpgradeMarker, error) {
	raw, err := os.ReadFile(u.markerPath)
	if err != nil {
		return nil, err
	}
	var m agentUpgradeMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func (u *AgentUpgrader) Resume() (mustExit bool) {
	m, err := u.readMarker()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("xmb-agent: discarding unreadable upgrade marker: %v", err)
			_ = os.Remove(u.markerPath)
		}
		return false
	}
	if m.RolledBack || m.ToVersion != u.currentVersion {
		reason := m.Error
		if reason == "" {
			reason = fmt.Sprintf("升级到 %s 未能完成，当前仍为 %s", m.ToVersion, u.currentVersion)
		}
		u.mu.Lock()
		u.lastError = reason
		u.mu.Unlock()
		_ = os.Remove(u.markerPath)
		log.Printf("xmb-agent: previous upgrade did not stick: %s", reason)
		return false
	}
	m.Attempts++
	if m.Attempts > agentUpgradeMaxAttempts {
		reason := fmt.Sprintf("新版本 %s 连续 %d 次启动未能连回主控，已自动回滚到 %s", m.ToVersion, agentUpgradeMaxAttempts, m.FromVersion)
		if err := u.rollback(m, reason); err != nil {
			log.Printf("xmb-agent: rollback failed: %v", err)
			return false
		}
		return true
	}
	if err := atomicWriteJSON(u.markerPath, m, 0o600); err != nil {
		log.Printf("xmb-agent: failed to persist upgrade attempt: %v", err)
	}
	u.mu.Lock()
	u.pending = m
	u.confirmCh = make(chan struct{})
	confirmCh := u.confirmCh
	u.mu.Unlock()
	log.Printf("xmb-agent: running upgraded version %s (attempt %d), waiting for master confirmation", m.ToVersion, m.Attempts)
	go u.watchConfirmation(m, confirmCh, agentUpgradeConfirmWindow)
	return false
}

func (u *AgentUpgrader) watchConfirmation(m *agentUpgradeMarker, confirmCh chan struct{}, window time.Duration) {
	timer := time.NewTimer(window)
	defer timer.Stop()
	select {
	case <-confirmCh:
		return
	case <-timer.C:
	}
	reason := fmt.Sprintf("新版本 %s 在 %s 内未能连回主控，已自动回滚到 %s", m.ToVersion, window, m.FromVersion)
	if err := u.rollback(m, reason); err != nil {
		log.Printf("xmb-agent: rollback failed: %v", err)
		return
	}
	if u.requestRestart != nil {
		u.requestRestart()
	}
}

func (u *AgentUpgrader) rollback(m *agentUpgradeMarker, reason string) error {
	if m.BackupPath == "" || m.BinaryPath == "" {
		return errors.New("upgrade marker has no backup path")
	}
	if _, err := os.Stat(m.BackupPath); err != nil {
		return fmt.Errorf("backup binary missing: %w", err)
	}
	if err := os.Rename(m.BackupPath, m.BinaryPath); err != nil {
		return err
	}
	m.RolledBack = true
	m.Error = reason
	if err := atomicWriteJSON(u.markerPath, m, 0o600); err != nil {
		return err
	}
	log.Printf("xmb-agent: %s", reason)
	return nil
}

func (u *AgentUpgrader) MarkSessionStable() {
	u.mu.Lock()
	pending := u.pending
	confirmCh := u.confirmCh
	u.pending = nil
	u.confirmCh = nil
	u.lastError = ""
	u.mu.Unlock()
	if pending == nil {
		return
	}
	close(confirmCh)
	if err := os.Remove(u.markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("xmb-agent: failed to clear upgrade marker: %v", err)
	}
	log.Printf("xmb-agent: upgrade to %s confirmed", pending.ToVersion)
}

func normalizeAgentReleaseTag(version string) (string, error) {
	v := strings.TrimSpace(version)
	if v == "dev-latest" {
		return v, nil
	}
	if v != "" && !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	if !agentReleaseTagRegex.MatchString(v) {
		return "", fmt.Errorf("invalid agent release tag: %q", version)
	}
	return v, nil
}

func expectedAgentVersionOutput(tag string) string {
	if tag == "dev-latest" {
		return "dev+"
	}
	return strings.TrimPrefix(tag, "v")
}

func resolveAgentReleaseRepo(reqRepo string) string {
	if repo := strings.TrimSpace(reqRepo); repo != "" {
		return repo
	}
	if repo := strings.TrimSpace(os.Getenv("XMB_REPO")); repo != "" {
		return repo
	}
	return defaultAgentReleaseRepo
}

type agentHTTPStatusError struct {
	URL        string
	StatusCode int
}

func (e *agentHTTPStatusError) Error() string {
	return fmt.Sprintf("download %s: HTTP %d", e.URL, e.StatusCode)
}

func isAgentDownloadNotFound(err error) bool {
	var statusErr *agentHTTPStatusError
	return errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusNotFound
}

func (u *AgentUpgrader) Upgrade(ctx context.Context, req agentproto.UpgradeAgentRequest) (*agentproto.UpgradeAgentResult, error) {
	tag, err := normalizeAgentReleaseTag(req.Version)
	if err != nil {
		return nil, err
	}
	repo := resolveAgentReleaseRepo(req.Repo)
	if !agentReleaseRepoRegex.MatchString(repo) {
		return nil, fmt.Errorf("invalid release repo: %q", repo)
	}
	if tag != "dev-latest" && expectedAgentVersionOutput(tag) == u.currentVersion {
		return &agentproto.UpgradeAgentResult{FromVersion: u.currentVersion, ToVersion: u.currentVersion}, nil
	}
	if u.binaryPath == "" {
		return nil, errors.New("cannot resolve xmb-agent executable path")
	}

	u.mu.Lock()
	if u.busy {
		u.mu.Unlock()
		return nil, errAgentUpgradeBusy
	}
	u.busy = true
	u.mu.Unlock()
	keepBusy := false
	defer func() {
		if !keepBusy {
			u.mu.Lock()
			u.busy = false
			u.mu.Unlock()
		}
	}()

	stageDir, err := os.MkdirTemp(filepath.Dir(u.binaryPath), ".xmb-agent-upgrade-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stageDir)

	baseDownloadURL := fmt.Sprintf("%s/%s/releases/download/%s", strings.TrimRight(u.releaseHost, "/"), repo, tag)
	archivePath := filepath.Join(stageDir, agentThinReleaseAssetName)
	if err := u.downloadVerifiedArchive(ctx, baseDownloadURL+"/"+agentThinReleaseAssetName, archivePath); err != nil {
		if !isAgentDownloadNotFound(err) {
			return nil, err
		}
		archivePath = filepath.Join(stageDir, agentReleaseAssetName)
		if err := u.downloadVerifiedArchive(ctx, baseDownloadURL+"/"+agentReleaseAssetName, archivePath); err != nil {
			return nil, err
		}
	}
	stagedBin := filepath.Join(stageDir, "xmb-agent")
	if err := extractAgentBinary(archivePath, stagedBin); err != nil {
		return nil, err
	}
	newVersion, err := probeAgentBinaryVersion(ctx, stagedBin)
	if err != nil {
		return nil, err
	}
	want := expectedAgentVersionOutput(tag)
	if (tag == "dev-latest" && !strings.HasPrefix(newVersion, want)) || (tag != "dev-latest" && newVersion != want) {
		return nil, fmt.Errorf("downloaded xmb-agent reports version %q, expected %q", newVersion, want)
	}
	if newVersion == u.currentVersion {
		return &agentproto.UpgradeAgentResult{FromVersion: u.currentVersion, ToVersion: newVersion}, nil
	}

	backupPath := u.binaryPath + ".bak"
	if err := os.Rename(u.binaryPath, backupPath); err != nil {
		return nil, fmt.Errorf("backup current binary: %w", err)
	}
	if err := os.Rename(stagedBin, u.binaryPath); err != nil {
		_ = os.Rename(backupPath, u.binaryPath)
		return nil, fmt.Errorf("install new binary: %w", err)
	}
	marker := &agentUpgradeMarker{
		FromVersion: u.currentVersion,
		ToVersion:   newVersion,
		BinaryPath:  u.binaryPath,
		BackupPath:  backupPath,
		StartedAt:   time.Now().Unix(),
	}
	if err := atomicWriteJSON(u.markerPath, marker, 0o600); err != nil {
		_ = os.Rename(backupPath, u.binaryPath)
		return nil, fmt.Errorf("write upgrade marker: %w", err)
	}

	keepBusy = true
	log.Printf("xmb-agent: installed %s (from %s), restarting", newVersion, u.currentVersion)
	if u.requestRestart != nil {
		go func() {
			time.Sleep(agentUpgradeRestartDelay)
			u.requestRestart()
		}()
	}
	return &agentproto.UpgradeAgentResult{
		FromVersion: u.currentVersion,
		ToVersion:   newVersion,
		Restarting:  true,
	}, nil
}

func (u *AgentUpgrader) fetch(ctx context.Context, url string, limit int64, dst io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := u.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, &agentHTTPStatusError{URL: url, StatusCode: resp.StatusCode}
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return n, err
	}
	if n > limit {
		return n, fmt.Errorf("download %s exceeds size limit", url)
	}
	return n, nil
}

func (u *AgentUpgrader) downloadVerifiedArchive(ctx context.Context, archiveURL, dst string) error {
	var sumBuf strings.Builder
	if _, err := u.fetch(ctx, archiveURL+".sha256", maxAgentDigestBytes, &sumBuf); err != nil {
		return fmt.Errorf("download agent checksum: %w", err)
	}
	fields := strings.Fields(sumBuf.String())
	if len(fields) == 0 || len(fields[0]) != 64 {
		return errors.New("invalid agent checksum file")
	}
	expected := strings.ToLower(fields[0])
	if _, err := hex.DecodeString(expected); err != nil {
		return errors.New("invalid agent checksum file")
	}

	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	_, fetchErr := u.fetch(ctx, archiveURL, maxAgentArchiveBytes, io.MultiWriter(f, hasher))
	closeErr := f.Close()
	if fetchErr != nil {
		return fmt.Errorf("download agent archive: %w", fetchErr)
	}
	if closeErr != nil {
		return closeErr
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != expected {
		return fmt.Errorf("agent archive sha256 mismatch: expected %s, got %s", expected, actual)
	}
	return nil
}

func extractAgentBinary(archivePath, dst string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("archive did not contain xmb-agent binary")
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./")
		if hdr.Typeflag != tar.TypeReg || (name != "xmb-agent/xmb-agent" && name != "xmb-agent") {
			continue
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(tr, maxAgentBinaryBytes+1))
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if n > maxAgentBinaryBytes {
			return errors.New("xmb-agent binary exceeds size limit")
		}
		return os.Chmod(dst, 0o755)
	}
}

func probeAgentBinaryVersion(ctx context.Context, bin string) (string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, bin, "-version").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("new xmb-agent binary failed self-check: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	line := strings.TrimSpace(string(out))
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	ver, ok := strings.CutPrefix(line, "xmb-agent ")
	if !ok || strings.TrimSpace(ver) == "" {
		return "", fmt.Errorf("unexpected xmb-agent -version output: %q", line)
	}
	return strings.TrimSpace(ver), nil
}
