package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/nftfw"
	"github.com/whjacksonli/xmb/v2/internal/realityscan"
	"github.com/whjacksonli/xmb/v2/internal/xray"
	"github.com/whjacksonli/xmb/v2/internal/xrayprobe"
)

const (
	xrayCheckLimit       = 30 * time.Second
	maxAgentXrayZipBytes = 200 << 20
	maxAgentDigestBytes  = 64 << 10
)

var xraySemverTagRegex = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

type PersistedState struct {
	NodeGuid   string                   `json:"nodeGuid"`
	AppliedRev int64                    `json:"appliedRev"`
	FwEnabled  bool                     `json:"fwEnabled,omitempty"`
	FwHash     string                   `json:"fwHash,omitempty"`
	Probes     []agentproto.ProbeTarget `json:"probes,omitempty"`
}

type XraySupervisor struct {
	xrayBin    string
	assetDir   string
	configPath string
	statePath  string

	mu            sync.Mutex
	state         PersistedState
	desiredConfig *xray.Config
	apiPort       int
	cmd           *exec.Cmd
	procDone      chan struct{}
	xrayVersion   string
	xrayState     string
	xrayError     string
	stopping      bool

	statsMu   sync.Mutex
	statsAPI  xray.XrayAPI
	logRing   supervisorLogRing
	fwMgr     *nftfw.Manager
	probeWake chan struct{}
}

func NewXraySupervisor(cfg *AgentConfig, initialState PersistedState) *XraySupervisor {
	sup := &XraySupervisor{
		xrayBin:    cfg.XrayBin,
		assetDir:   cfg.AssetDir,
		configPath: cfg.XrayConfigPath,
		statePath:  cfg.StatePath,
		state:      initialState,
		apiPort:    cfg.APIPort,
		xrayState:  "stopped",
		probeWake:  make(chan struct{}, 1),
	}
	sup.fwMgr = nftfw.NewManager(filepath.Dir(cfg.StatePath), sup.persistConfirmedFirewallState)
	return sup
}

func (s *XraySupervisor) ProbeTargets() []agentproto.ProbeTarget {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.state.Probes) == 0 {
		return nil
	}
	cp := make([]agentproto.ProbeTarget, len(s.state.Probes))
	copy(cp, s.state.Probes)
	return cp
}

func (s *XraySupervisor) ProbeWake() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.probeWake == nil {
		s.probeWake = make(chan struct{}, 1)
	}
	return s.probeWake
}

func (s *XraySupervisor) setProbesLocked(probes []agentproto.ProbeTarget) {
	cleaned := make([]agentproto.ProbeTarget, 0, len(probes))
	for _, p := range probes {
		host := strings.TrimSpace(p.Host)
		if p.ForwardID <= 0 || host == "" || p.Port < 1 || p.Port > 65535 {
			continue
		}
		cleaned = append(cleaned, agentproto.ProbeTarget{
			ForwardID: p.ForwardID,
			Host:      host,
			Port:      p.Port,
		})
	}
	changed := canonicalJSON(s.state.Probes) != canonicalJSON(cleaned)
	s.state.Probes = cleaned
	if changed && len(cleaned) > 0 {
		if s.probeWake == nil {
			s.probeWake = make(chan struct{}, 1)
		}
		select {
		case s.probeWake <- struct{}{}:
		default:
		}
	}
}

func (s *XraySupervisor) persistConfirmedFirewallState(enabled bool, hash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.FwEnabled = enabled
	s.state.FwHash = hash
	if s.statePath != "" {
		_ = atomicWriteJSON(s.statePath, s.state, 0o600)
	}
}

func (s *XraySupervisor) Bootstrap(ctx context.Context) error {
	s.mu.Lock()
	fwEnabled := s.state.FwEnabled
	s.mu.Unlock()
	if s.fwMgr != nil && fwEnabled {
		if err := s.fwMgr.RestoreConfirmed(true); err != nil {
			s.logRing.AppendLine(fmt.Sprintf("%s [Warning] [xmb-agent] restore boot firewall failed: %s", time.Now().Format("2006/01/02 15:04:05"), err.Error()))
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.xrayVersion = detectXrayVersion(ctx, s.xrayBin)
	if s.apiPort <= 0 {
		port, err := pickFreeLoopbackPort()
		if err != nil {
			return fmt.Errorf("allocate local xray api port: %w", err)
		}
		s.apiPort = port
	}

	loaded, err := readConfigFromDisk(s.configPath)
	if err != nil || loaded == nil {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			if corruptPath := corruptConfigBackupPath(s.configPath); corruptPath != "" {
				_ = preserveCorruptConfigFile(s.configPath, corruptPath)
				s.logRing.AppendLine(fmt.Sprintf("%s [Warning] [xmb-agent] invalid xray config preserved at %s: %v", time.Now().Format("2006/01/02 15:04:05"), corruptPath, err))
			}
		}
		var recovered *xray.Config
		if bp := lastGoodConfigPath(s.configPath); bp != "" {
			if bakCfg, bakErr := readConfigFromDisk(bp); bakErr == nil && bakCfg != nil {
				recovered = stripAPIInbound(bakCfg)
			}
		}
		if recovered != nil {
			loaded = recovered
			runtimeCfg := s.withLocalAPIInbound(loaded)
			if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
				return err
			}
			s.logRing.AppendLine(fmt.Sprintf("%s [Warning] [xmb-agent] restored xray config from %s", time.Now().Format("2006/01/02 15:04:05"), lastGoodConfigPath(s.configPath)))
		} else {
			loaded = defaultBootstrapXrayConfig()
			runtimeCfg := s.withLocalAPIInbound(loaded)
			if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
				return err
			}
			if s.state.AppliedRev != 0 {
				s.state.AppliedRev = 0
				if s.statePath != "" {
					if stErr := atomicWriteJSON(s.statePath, s.state, 0o600); stErr != nil {
						return stErr
					}
				}
			}
		}
	} else {
		loaded = stripAPIInbound(loaded)
		runtimeCfg := s.withLocalAPIInbound(loaded)
		if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
			return err
		}
		if bp := lastGoodConfigPath(s.configPath); bp != "" {
			if _, statErr := os.Stat(bp); errors.Is(statErr, os.ErrNotExist) && (len(loaded.InboundConfigs) > 0 || s.state.AppliedRev > 0) {
				s.saveLastGoodConfigLocked(runtimeCfg)
			}
		}
	}
	s.desiredConfig = loaded
	return s.startLocked()
}

func (s *XraySupervisor) Stop() {
	if s.fwMgr != nil {
		s.fwMgr.Stop()
	}
	s.mu.Lock()
	s.stopping = true
	err := s.stopLocked()
	s.mu.Unlock()
	_ = err
}

func (s *XraySupervisor) ensureFirewallManager() *nftfw.Manager {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fwMgr == nil {
		dir := filepath.Dir(s.statePath)
		if dir == "" || dir == "." {
			dir = filepath.Dir(s.configPath)
		}
		s.fwMgr = nftfw.NewManager(dir, s.persistConfirmedFirewallState)
	}
	return s.fwMgr
}

func (s *XraySupervisor) FirewallBackendAndHash() (string, string, int) {
	mgr := s.ensureFirewallManager()
	return mgr.CurrentBackendHashAndSSH()
}

func (s *XraySupervisor) GetFirewall() (*agentproto.GetFirewallResult, error) {
	st := s.ensureFirewallManager().Status()
	return &st, nil
}

func (s *XraySupervisor) ApplyFirewall(req agentproto.ApplyFirewallRequest) (*agentproto.ApplyFirewallResult, error) {
	s.mu.Lock()
	wasEnabled := s.state.FwEnabled
	s.mu.Unlock()
	return s.ensureFirewallManager().Apply(nftfw.ApplyRequest{
		Ruleset:      req.Ruleset,
		Hash:         req.Hash,
		Enabled:      req.Enabled,
		RollbackSecs: req.RollbackSecs,
		DisableUFW:   req.DisableUFW,
	}, wasEnabled)
}

func (s *XraySupervisor) ConfirmFirewall(req agentproto.ConfirmFirewallRequest) (*agentproto.ConfirmFirewallResult, error) {
	return s.ensureFirewallManager().Confirm(req.Hash)
}

func (s *XraySupervisor) RollbackFirewall() (*agentproto.RollbackFirewallResult, error) {
	return s.ensureFirewallManager().RollbackNow()
}

func (s *XraySupervisor) SnapshotStatus() (guid string, appliedRev int64, xrayVer string, xrayState string, xrayErr string, tags []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tags = s.currentTagsLocked()
	return s.state.NodeGuid, s.state.AppliedRev, s.xrayVersion, s.xrayState, s.xrayError, tags
}

func (s *XraySupervisor) currentTagsLocked() []string {
	if s.desiredConfig == nil {
		return nil
	}
	tags := make([]string, 0, len(s.desiredConfig.InboundConfigs))
	for _, ib := range s.desiredConfig.InboundConfigs {
		if ib.Tag != "" && ib.Tag != "api" {
			tags = append(tags, ib.Tag)
		}
	}
	sort.Strings(tags)
	return tags
}

func (s *XraySupervisor) TestConfig(req agentproto.TestConfigRequest) (*agentproto.TestConfigResult, error) {
	if req.Config == nil {
		return &agentproto.TestConfigResult{OK: false, Output: "missing xray config"}, nil
	}
	s.mu.Lock()
	xrayBin := s.xrayBin
	env := s.xrayChildEnv()
	workDir := filepath.Dir(s.configPath)
	runtimeCfg := s.withLocalAPIInbound(req.Config)
	s.mu.Unlock()

	return xrayprobe.TestConfig(xrayBin, env, workDir, runtimeCfg, xrayCheckLimit), nil
}

func (s *XraySupervisor) TestOutbound(req agentproto.TestOutboundRequest) (*agentproto.TestOutboundResult, error) {
	s.mu.Lock()
	xrayBin := s.xrayBin
	env := s.xrayChildEnv()
	workDir := filepath.Dir(s.configPath)
	s.mu.Unlock()

	return xrayprobe.ProbeOutbound(xrayBin, env, workDir, req)
}

func (s *XraySupervisor) ScanReality(req agentproto.ScanRealityRequest) (*agentproto.ScanRealityResult, error) {
	var timeout time.Duration
	if req.TimeoutMs > 0 {
		timeout = time.Duration(min(max(req.TimeoutMs, 1000), 20000)) * time.Millisecond
	}
	results, err := realityscan.ScanTargetList(req.Targets, req.Port, timeout)
	if err != nil {
		return nil, err
	}
	return &agentproto.ScanRealityResult{Results: results}, nil
}

func (s *XraySupervisor) TailLog(req agentproto.TailLogRequest) (*agentproto.TailLogResult, error) {
	lines := req.Lines
	if lines <= 0 {
		lines = 100
	}
	if lines > 500 {
		lines = 500
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))

	s.mu.Lock()
	var logCfg map[string]any
	if s.desiredConfig != nil && len(s.desiredConfig.LogConfig) > 0 {
		_ = json.Unmarshal(s.desiredConfig.LogConfig, &logCfg)
	}
	s.mu.Unlock()

	if logCfg != nil {
		var filePath string
		switch kind {
		case "access":
			filePath, _ = logCfg["access"].(string)
		case "error":
			filePath, _ = logCfg["error"].(string)
		}
		filePath = strings.TrimSpace(filePath)
		if filePath != "" && filePath != "none" {
			if fileLines, ok := tailLogFile(filePath, lines); ok {
				return &agentproto.TailLogResult{Lines: fileLines}, nil
			}
		}
	}

	return &agentproto.TailLogResult{Lines: s.logRing.Tail(kind, lines)}, nil
}

func (s *XraySupervisor) CollectTrafficSample() ([]*xray.Traffic, []*xray.ClientTraffic, []xray.OnlineUser, string, bool, error) {
	s.mu.Lock()
	running := s.isRunningLocked()
	apiPort := s.apiPort
	guid := s.state.NodeGuid
	s.mu.Unlock()

	if !running || apiPort <= 0 {
		return nil, nil, nil, guid, false, nil
	}

	s.statsMu.Lock()
	defer s.statsMu.Unlock()

	if s.statsAPI.StatsServiceClient == nil {
		if err := s.statsAPI.Init(apiPort); err != nil {
			return nil, nil, nil, guid, true, err
		}
	}
	traffics, clients, err := s.statsAPI.GetTraffic()
	if err != nil {
		s.statsAPI.Close()
		return nil, nil, nil, guid, true, err
	}
	online, ouErr := s.statsAPI.GetOnlineUsers()
	if ouErr != nil && !xray.IsUnimplementedErr(ouErr) {
		online = nil
	}
	return traffics, clients, online, guid, true, nil
}

func (s *XraySupervisor) UpgradeXray(req agentproto.UpgradeXrayRequest) (*agentproto.UpgradeXrayResult, error) {
	ver := strings.TrimSpace(req.Version)
	if ver != "" && !strings.HasPrefix(ver, "v") {
		ver = "v" + ver
	}
	if !xraySemverTagRegex.MatchString(ver) {
		return nil, fmt.Errorf("invalid xray version tag: %q", req.Version)
	}

	zipPath, err := downloadVerifiedXrayZip(ver)
	if err != nil {
		return nil, err
	}
	defer os.Remove(zipPath)

	stagedBin, err := stageXrayBinaryFromZip(zipPath, s.xrayBin)
	if err != nil {
		return nil, err
	}
	defer os.Remove(stagedBin)

	s.mu.Lock()
	defer s.mu.Unlock()

	runtimeCfg := s.withLocalAPIInbound(cloneConfig(s.desiredConfig))
	if err := s.checkXrayConfigWithBinLocked(stagedBin, runtimeCfg); err != nil {
		return nil, fmt.Errorf("xray %s failed config test: %w", ver, err)
	}
	if err := os.Rename(stagedBin, s.xrayBin); err != nil {
		return nil, err
	}
	s.xrayVersion = detectXrayVersion(context.Background(), s.xrayBin)
	if err := s.restartLocked(); err != nil {
		return nil, err
	}
	return &agentproto.UpgradeXrayResult{
		XrayVersion: s.xrayVersion,
		XrayState:   s.xrayState,
		XrayError:   s.xrayError,
	}, nil
}

func downloadVerifiedXrayZip(version string) (string, error) {
	osName := runtime.GOOS
	switch osName {
	case "darwin":
		osName = "macos"
	}
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "64"
	case "arm64":
		arch = "arm64-v8a"
	case "386":
		arch = "32"
	}
	archiveURL := fmt.Sprintf("https://github.com/XTLS/Xray-core/releases/download/%s/Xray-%s-%s.zip", version, osName, arch)
	httpClient := &http.Client{Timeout: 90 * time.Second}

	dgstReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, archiveURL+".dgst", nil)
	if err != nil {
		return "", err
	}
	dgstResp, err := httpClient.Do(dgstReq)
	if err != nil {
		return "", fmt.Errorf("download xray digest: %w", err)
	}
	dgstBytes, dgstReadErr := io.ReadAll(io.LimitReader(dgstResp.Body, maxAgentDigestBytes))
	_ = dgstResp.Body.Close()
	if dgstReadErr != nil {
		return "", dgstReadErr
	}
	if dgstResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download xray digest: HTTP %d", dgstResp.StatusCode)
	}
	expectedHex, err := extractSHA256FromDgst(dgstBytes)
	if err != nil {
		return "", err
	}

	zipReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, archiveURL, nil)
	if err != nil {
		return "", err
	}
	zipResp, err := httpClient.Do(zipReq)
	if err != nil {
		return "", fmt.Errorf("download xray archive: %w", err)
	}
	defer zipResp.Body.Close()
	if zipResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download xray archive: HTTP %d", zipResp.StatusCode)
	}

	tmpZip, err := os.CreateTemp("", "xmb-xray-*.zip")
	if err != nil {
		return "", err
	}
	zipName := tmpZip.Name()
	keep := false
	defer func() {
		_ = tmpZip.Close()
		if !keep {
			_ = os.Remove(zipName)
		}
	}()

	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmpZip, hasher), io.LimitReader(zipResp.Body, maxAgentXrayZipBytes+1))
	if err != nil {
		return "", err
	}
	if written > maxAgentXrayZipBytes {
		return "", errors.New("downloaded xray archive exceeds size limit")
	}
	actualHex := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualHex, expectedHex) {
		return "", fmt.Errorf("xray archive sha256 mismatch: expected %s, got %s", expectedHex, actualHex)
	}
	if err := tmpZip.Close(); err != nil {
		return "", err
	}
	keep = true
	return zipName, nil
}

func extractSHA256FromDgst(raw []byte) (string, error) {
	for line := range strings.SplitSeq(string(raw), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "SHA2-256=")
		if !ok {
			continue
		}
		sum := strings.ToLower(strings.TrimSpace(rest))
		if len(sum) != 64 {
			return "", errors.New("malformed SHA2-256 digest in .dgst")
		}
		return sum, nil
	}
	return "", errors.New("SHA2-256 entry missing in .dgst")
}

func stageXrayBinaryFromZip(zipPath string, targetBin string) (string, error) {
	zf, err := os.Open(zipPath)
	if err != nil {
		return "", err
	}
	defer zf.Close()

	st, err := zf.Stat()
	if err != nil {
		return "", err
	}
	zr, err := zip.NewReader(zf, st.Size())
	if err != nil {
		return "", err
	}

	entryName := "xray"
	if runtime.GOOS == "windows" {
		entryName = "xray.exe"
	}
	rc, err := zr.Open(entryName)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	targetDir := filepath.Dir(targetBin)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", err
	}
	tmpBin, err := os.CreateTemp(targetDir, ".xray-upgrade-*"+filepath.Ext(targetBin))
	if err != nil {
		return "", err
	}
	tmpPath := tmpBin.Name()
	keep := false
	defer func() {
		_ = tmpBin.Close()
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(tmpBin, io.LimitReader(rc, maxAgentXrayZipBytes+1))
	if err != nil {
		return "", err
	}
	if written > maxAgentXrayZipBytes {
		return "", errors.New("extracted xray binary exceeds size limit")
	}
	if err := tmpBin.Chmod(0o755); err != nil {
		return "", err
	}
	if err := tmpBin.Sync(); err != nil {
		return "", err
	}
	if err := tmpBin.Close(); err != nil {
		return "", err
	}
	keep = true
	return tmpPath, nil
}
