package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/nftfw"
	"github.com/whjacksonli/xmb/v2/internal/realityscan"
	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/util/netpolicy"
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

func (s *XraySupervisor) ApplySyncConfig(req agentproto.SyncConfigRequest) (*agentproto.SyncConfigResult, error) {
	if req.Config == nil {
		return nil, errors.New("sync_config: nil config")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	cleanCfg := stripAPIInbound(req.Config)
	s.setProbesLocked(req.Probes)
	if s.desiredConfig != nil && s.isRunningLocked() && configsSemanticallyEqual(s.desiredConfig, cleanCfg) {
		s.state.AppliedRev = req.ConfigRev
		if s.statePath != "" {
			_ = atomicWriteJSON(s.statePath, s.state, 0o600)
		}
		if bp := lastGoodConfigPath(s.configPath); bp != "" {
			if _, statErr := os.Stat(bp); errors.Is(statErr, os.ErrNotExist) {
				s.saveLastGoodConfigLocked(s.withLocalAPIInbound(cleanCfg))
			}
		}
		return &agentproto.SyncConfigResult{
			AppliedRev:  s.state.AppliedRev,
			InboundTags: s.currentTagsLocked(),
			XrayState:   s.xrayState,
			XrayError:   s.xrayError,
		}, nil
	}

	if err := s.preflightPortsLocked(cleanCfg.InboundConfigs); err != nil {
		return nil, err
	}
	runtimeCfg := s.withLocalAPIInbound(cleanCfg)
	if err := s.checkXrayConfigLocked(runtimeCfg); err != nil {
		return nil, err
	}
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return nil, err
	}

	hotApplied := false
	if s.desiredConfig != nil && s.isRunningLocked() && baseConfigEqualIgnoringFwdRule(s.desiredConfig, cleanCfg) {
		routingChanged := canonicalJSON(s.desiredConfig.RouterConfig) != canonicalJSON(cleanCfg.RouterConfig)
		if err := s.hotApplyInboundsAndRoutingLocked(s.desiredConfig.InboundConfigs, cleanCfg.InboundConfigs, cleanCfg.RouterConfig, routingChanged); err == nil {
			hotApplied = true
		}
	}
	s.desiredConfig = cleanCfg
	if !hotApplied {
		if err := s.restartLocked(); err != nil {
			return nil, err
		}
	}
	s.saveLastGoodConfigLocked(runtimeCfg)
	s.state.AppliedRev = req.ConfigRev
	if s.statePath != "" {
		_ = atomicWriteJSON(s.statePath, s.state, 0o600)
	}
	return &agentproto.SyncConfigResult{
		AppliedRev:  s.state.AppliedRev,
		InboundTags: s.currentTagsLocked(),
		XrayState:   s.xrayState,
		XrayError:   s.xrayError,
	}, nil
}

func (s *XraySupervisor) AddInbound(req agentproto.InboundMutationRequest) (int64, error) {
	if req.Inbound == nil || req.Inbound.Tag == "" {
		return 0, errors.New("add_inbound: missing inbound or tag")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	base := cloneConfig(s.desiredConfig)
	next := make([]xray.InboundConfig, 0, len(base.InboundConfigs)+1)
	for _, ib := range base.InboundConfigs {
		if ib.Tag != req.Inbound.Tag {
			next = append(next, ib)
		}
	}
	next = append(next, *req.Inbound)
	base.InboundConfigs = next
	routingChanged := syncForwardRoutingRule(base)

	if err := s.preflightPortsLocked(base.InboundConfigs); err != nil {
		return 0, err
	}
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := s.checkXrayConfigLocked(runtimeCfg); err != nil {
		return 0, err
	}
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return 0, err
	}

	rawIb, err := json.Marshal(req.Inbound)
	if err != nil {
		return 0, err
	}
	applied := false
	if s.isRunningLocked() {
		err = s.withXrayAPI(func(api *xray.XrayAPI) error {
			if routingChanged && len(base.RouterConfig) > 0 {
				if rErr := api.ApplyRoutingConfig(base.RouterConfig); rErr != nil {
					return rErr
				}
			}
			_ = api.DelInbound(req.Inbound.Tag)
			return api.AddInbound(rawIb)
		})
		applied = err == nil
	}
	s.desiredConfig = base
	if !applied {
		if err := s.restartLocked(); err != nil {
			return 0, err
		}
	}
	s.saveLastGoodConfigLocked(runtimeCfg)
	if req.Probes != nil {
		s.setProbesLocked(*req.Probes)
	}
	if req.ConfigRev > 0 {
		s.state.AppliedRev = req.ConfigRev
	}
	if (req.Probes != nil || req.ConfigRev > 0) && s.statePath != "" {
		_ = atomicWriteJSON(s.statePath, s.state, 0o600)
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) DelInbound(req agentproto.DelInboundRequest) (int64, error) {
	if req.Tag == "" {
		return s.state.AppliedRev, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	base := cloneConfig(s.desiredConfig)
	next := make([]xray.InboundConfig, 0, len(base.InboundConfigs))
	found := false
	for _, ib := range base.InboundConfigs {
		if ib.Tag == req.Tag {
			found = true
			continue
		}
		next = append(next, ib)
	}
	base.InboundConfigs = next
	routingChanged := syncForwardRoutingRule(base)
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return 0, err
	}
	if req.Probes != nil {
		s.setProbesLocked(*req.Probes)
	}
	if found && s.isRunningLocked() {
		if err := s.withXrayAPI(func(api *xray.XrayAPI) error {
			if delErr := api.DelInbound(req.Tag); delErr != nil && !strings.Contains(strings.ToLower(delErr.Error()), "not found") {
				return delErr
			}
			if routingChanged && len(base.RouterConfig) > 0 {
				_ = api.ApplyRoutingConfig(base.RouterConfig)
			}
			return nil
		}); err != nil {
			s.desiredConfig = base
			if rErr := s.restartLocked(); rErr != nil {
				return 0, rErr
			}
			s.saveLastGoodConfigLocked(runtimeCfg)
			if req.ConfigRev > 0 {
				s.state.AppliedRev = req.ConfigRev
			}
			if (req.Probes != nil || req.ConfigRev > 0) && s.statePath != "" {
				_ = atomicWriteJSON(s.statePath, s.state, 0o600)
			}
			return s.state.AppliedRev, nil
		}
	}
	s.desiredConfig = base
	s.saveLastGoodConfigLocked(runtimeCfg)
	if req.ConfigRev > 0 {
		s.state.AppliedRev = req.ConfigRev
	}
	if (req.Probes != nil || req.ConfigRev > 0) && s.statePath != "" {
		_ = atomicWriteJSON(s.statePath, s.state, 0o600)
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) UpdateInbound(req agentproto.UpdateInboundRequest) (int64, error) {
	if !req.Enable {
		return s.DelInbound(agentproto.DelInboundRequest{ConfigRev: req.ConfigRev, Tag: req.OldTag, Probes: req.Probes})
	}
	if req.Inbound == nil {
		return 0, errors.New("update_inbound: missing inbound config")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	base := cloneConfig(s.desiredConfig)
	next := make([]xray.InboundConfig, 0, len(base.InboundConfigs)+1)
	for _, ib := range base.InboundConfigs {
		if ib.Tag == req.OldTag || ib.Tag == req.Inbound.Tag {
			continue
		}
		next = append(next, ib)
	}
	next = append(next, *req.Inbound)
	base.InboundConfigs = next
	routingChanged := syncForwardRoutingRule(base)

	if err := s.preflightPortsLocked(base.InboundConfigs); err != nil {
		return 0, err
	}
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := s.checkXrayConfigLocked(runtimeCfg); err != nil {
		return 0, err
	}
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return 0, err
	}

	rawIb, err := json.Marshal(req.Inbound)
	if err != nil {
		return 0, err
	}
	applied := false
	if s.isRunningLocked() {
		apiErr := s.withXrayAPI(func(api *xray.XrayAPI) error {
			if routingChanged && len(base.RouterConfig) > 0 {
				if rErr := api.ApplyRoutingConfig(base.RouterConfig); rErr != nil {
					return rErr
				}
			}
			if req.OldTag != "" {
				_ = api.DelInbound(req.OldTag)
			}
			if req.Inbound.Tag != req.OldTag {
				_ = api.DelInbound(req.Inbound.Tag)
			}
			return api.AddInbound(rawIb)
		})
		applied = apiErr == nil
	}
	s.desiredConfig = base
	if !applied {
		if err := s.restartLocked(); err != nil {
			return 0, err
		}
	}
	s.saveLastGoodConfigLocked(runtimeCfg)
	if req.Probes != nil {
		s.setProbesLocked(*req.Probes)
	}
	if req.ConfigRev > 0 {
		s.state.AppliedRev = req.ConfigRev
	}
	if (req.Probes != nil || req.ConfigRev > 0) && s.statePath != "" {
		_ = atomicWriteJSON(s.statePath, s.state, 0o600)
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) AddUser(req agentproto.AddUserRequest) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	email, _ := req.User["email"].(string)
	if req.Tag == "" || email == "" {
		return 0, errors.New("add_user: tag and email are required")
	}
	if err := s.mutateStoredInboundClientLocked(req.Tag, email, req.User); err != nil {
		return 0, err
	}
	if s.isRunningLocked() {
		if err := s.withXrayAPI(func(api *xray.XrayAPI) error {
			_ = api.RemoveUser(req.Tag, email)
			return api.AddUser(req.Protocol, req.Tag, req.User)
		}); err != nil {
			if rErr := s.restartLocked(); rErr != nil {
				return 0, err
			}
		}
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) RemoveUser(req agentproto.RemoveUserRequest) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if req.Tag == "" || req.Email == "" {
		return s.state.AppliedRev, nil
	}
	if err := s.mutateStoredInboundClientLocked(req.Tag, req.Email, nil); err != nil {
		return 0, err
	}
	if s.isRunningLocked() {
		err := s.withXrayAPI(func(api *xray.XrayAPI) error {
			return api.RemoveUser(req.Tag, req.Email)
		})
		if err != nil && !strings.Contains(strings.ToLower(err.Error()), "not found") {
			_ = s.restartLocked()
		}
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) UpdateUser(req agentproto.UpdateUserRequest) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if req.OldEmail != "" {
		_ = s.mutateStoredInboundClientLocked(req.Tag, req.OldEmail, nil)
	}
	if req.Enable && req.User != nil {
		newEmail, _ := req.User["email"].(string)
		if newEmail != "" {
			if err := s.mutateStoredInboundClientLocked(req.Tag, newEmail, req.User); err != nil {
				return 0, err
			}
		}
	}
	if s.isRunningLocked() {
		err := s.withXrayAPI(func(api *xray.XrayAPI) error {
			if req.OldEmail != "" {
				if rmErr := api.RemoveUser(req.Tag, req.OldEmail); rmErr != nil && !strings.Contains(strings.ToLower(rmErr.Error()), "not found") {
					return rmErr
				}
			}
			if !req.Enable || req.User == nil {
				return nil
			}
			return api.AddUser(req.Protocol, req.Tag, req.User)
		})
		if err != nil {
			if rErr := s.restartLocked(); rErr != nil {
				return 0, err
			}
		}
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) RestartXray() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.restartLocked(); err != nil {
		return 0, err
	}
	return s.state.AppliedRev, nil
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

func (s *XraySupervisor) DropUsers(req agentproto.DropUsersRequest) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if req.Tag == "" || len(req.Emails) == 0 {
		return s.state.AppliedRev, nil
	}
	wanted := make(map[string]struct{}, len(req.Emails))
	for _, em := range req.Emails {
		if em != "" {
			wanted[em] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return s.state.AppliedRev, nil
	}

	updatedIb, err := s.removeStoredInboundClientsLocked(req.Tag, wanted)
	if err != nil {
		return 0, err
	}

	if s.isRunningLocked() {
		if req.DropSessions && updatedIb != nil {
			rawIb, mErr := json.Marshal(updatedIb)
			if mErr == nil {
				recycleErr := s.withXrayAPI(func(api *xray.XrayAPI) error {
					_ = api.DelInbound(req.Tag)
					return api.AddInbound(rawIb)
				})
				if recycleErr != nil {
					_ = s.restartLocked()
				}
				return s.state.AppliedRev, nil
			}
		}
		rmErr := s.withXrayAPI(func(api *xray.XrayAPI) error {
			var firstErr error
			for em := range wanted {
				if e := api.RemoveUser(req.Tag, em); e != nil && !strings.Contains(strings.ToLower(e.Error()), "not found") && firstErr == nil {
					firstErr = e
				}
			}
			return firstErr
		})
		if rmErr != nil {
			_ = s.restartLocked()
		}
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) removeStoredInboundClientsLocked(tag string, emails map[string]struct{}) (*xray.InboundConfig, error) {
	if s.desiredConfig == nil {
		return nil, nil
	}
	base := cloneConfig(s.desiredConfig)
	idx := -1
	for i := range base.InboundConfigs {
		if base.InboundConfigs[i].Tag == tag {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, nil
	}
	ib := &base.InboundConfigs[idx]
	var settings map[string]any
	if err := json.Unmarshal(ib.Settings, &settings); err != nil || settings == nil {
		settings = map[string]any{}
	}
	clients, _ := settings["clients"].([]any)
	filtered := make([]any, 0, len(clients))
	for _, raw := range clients {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		em, _ := cm["email"].(string)
		if _, drop := emails[em]; drop {
			continue
		}
		filtered = append(filtered, cm)
	}
	settings["clients"] = filtered
	encoded, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	ib.Settings = json_util.RawMessage(encoded)
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return nil, err
	}
	s.desiredConfig = base
	cp := *ib
	return &cp, nil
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

type kickTargetEntry struct {
	tag      string
	port     int
	protocol string
	email    string
	user     map[string]any
}

func (s *XraySupervisor) KickUsers(req agentproto.KickUsersRequest) error {
	if len(req.Emails) == 0 {
		return nil
	}
	wanted := make(map[string]struct{}, len(req.Emails))
	for _, em := range req.Emails {
		if em != "" {
			wanted[em] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return nil
	}

	s.mu.Lock()
	if !s.isRunningLocked() || s.desiredConfig == nil {
		s.mu.Unlock()
		return nil
	}
	targets := collectKickTargetsLocked(s.desiredConfig, wanted)
	s.mu.Unlock()

	if len(targets) == 0 {
		return nil
	}

	_ = s.withXrayAPI(func(api *xray.XrayAPI) error {
		for _, t := range targets {
			_ = api.RemoveUser(t.tag, t.email)
		}
		return nil
	})

	if runtime.GOOS == "linux" && len(req.BannedIPs) > 0 {
		portSet := make(map[int]struct{}, len(targets))
		for _, t := range targets {
			if t.port > 0 {
				portSet[t.port] = struct{}{}
			}
		}
		for _, rawIP := range req.BannedIPs {
			parsed := net.ParseIP(strings.TrimSpace(rawIP))
			if parsed == nil {
				continue
			}
			ipStr := parsed.String()
			for port := range portSet {
				kCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = exec.CommandContext(kCtx, "ss", "-K", fmt.Sprintf("sport = :%d", port), "dst", ipStr).Run()
				cancel()
			}
		}
	}

	time.Sleep(150 * time.Millisecond)

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.isRunningLocked() || s.desiredConfig == nil {
		return nil
	}
	stillActive := collectKickTargetsLocked(s.desiredConfig, wanted)
	if len(stillActive) == 0 {
		return nil
	}
	return s.withXrayAPI(func(api *xray.XrayAPI) error {
		for _, t := range stillActive {
			_ = api.AddUser(t.protocol, t.tag, t.user)
		}
		return nil
	})
}

func collectKickTargetsLocked(cfg *xray.Config, wanted map[string]struct{}) []kickTargetEntry {
	if cfg == nil {
		return nil
	}
	var out []kickTargetEntry
	for _, ib := range cfg.InboundConfigs {
		if ib.Tag == "" || ib.Tag == "api" {
			continue
		}
		switch ib.Protocol {
		case "vless", "vmess", "trojan", "shadowsocks", "hysteria":
		default:
			continue
		}
		var settings map[string]any
		if json.Unmarshal(ib.Settings, &settings) != nil || settings == nil {
			continue
		}
		cipher, _ := settings["method"].(string)
		clients, _ := settings["clients"].([]any)
		for _, raw := range clients {
			cm, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			em, _ := cm["email"].(string)
			if _, hit := wanted[em]; !hit {
				continue
			}
			userCopy := make(map[string]any, len(cm)+1)
			for k, v := range cm {
				userCopy[k] = v
			}
			if ib.Protocol == "shadowsocks" && cipher != "" {
				userCopy["cipher"] = cipher
			}
			out = append(out, kickTargetEntry{
				tag:      ib.Tag,
				port:     ib.Port,
				protocol: ib.Protocol,
				email:    em,
				user:     userCopy,
			})
		}
	}
	return out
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

func (s *XraySupervisor) mutateStoredInboundClientLocked(tag, email string, replacement map[string]any) error {
	if s.desiredConfig == nil {
		return nil
	}
	base := cloneConfig(s.desiredConfig)
	idx := -1
	for i := range base.InboundConfigs {
		if base.InboundConfigs[i].Tag == tag {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	ib := &base.InboundConfigs[idx]
	var settings map[string]any
	if err := json.Unmarshal(ib.Settings, &settings); err != nil || settings == nil {
		settings = map[string]any{}
	}
	clients, _ := settings["clients"].([]any)
	filtered := make([]any, 0, len(clients)+1)
	for _, raw := range clients {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		em, _ := cm["email"].(string)
		if em == email {
			continue
		}
		filtered = append(filtered, cm)
	}
	if replacement != nil {
		entry := map[string]any{"email": email}
		for _, k := range []string{"id", "flow", "security", "password", "auth"} {
			if v, ok := replacement[k]; ok && v != "" && v != nil {
				entry[k] = v
			}
		}
		filtered = append(filtered, entry)
	}
	settings["clients"] = filtered
	encoded, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	ib.Settings = json_util.RawMessage(encoded)
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return err
	}
	s.saveLastGoodConfigLocked(runtimeCfg)
	s.desiredConfig = base
	return nil
}

func (s *XraySupervisor) hotApplyInboundsAndRoutingLocked(oldInbounds, newInbounds []xray.InboundConfig, routerCfg json_util.RawMessage, applyRouting bool) error {
	oldByTag := make(map[string]xray.InboundConfig, len(oldInbounds))
	for _, ib := range oldInbounds {
		if ib.Tag != "" && ib.Tag != "api" {
			oldByTag[ib.Tag] = ib
		}
	}
	newByTag := make(map[string]xray.InboundConfig, len(newInbounds))
	for _, ib := range newInbounds {
		if ib.Tag != "" && ib.Tag != "api" {
			newByTag[ib.Tag] = ib
		}
	}
	return s.withXrayAPI(func(api *xray.XrayAPI) error {
		if applyRouting && len(routerCfg) > 0 {
			if err := api.ApplyRoutingConfig(routerCfg); err != nil {
				return err
			}
		}
		for tag := range oldByTag {
			if _, keep := newByTag[tag]; !keep {
				if err := api.DelInbound(tag); err != nil && !strings.Contains(strings.ToLower(err.Error()), "not found") {
					return err
				}
			}
		}
		for tag, nextIb := range newByTag {
			prevIb, existed := oldByTag[tag]
			if existed && inboundEqual(prevIb, nextIb) {
				continue
			}
			if existed {
				if err := api.DelInbound(tag); err != nil && !strings.Contains(strings.ToLower(err.Error()), "not found") {
					return err
				}
			}
			raw, err := json.Marshal(nextIb)
			if err != nil {
				return err
			}
			if err := api.AddInbound(raw); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *XraySupervisor) withXrayAPI(fn func(api *xray.XrayAPI) error) error {
	if s.apiPort <= 0 {
		return errors.New("xray api port not configured")
	}
	var api xray.XrayAPI
	if err := api.Init(s.apiPort); err != nil {
		return err
	}
	defer api.Close()
	return fn(&api)
}

func (s *XraySupervisor) checkXrayConfigLocked(cfg *xray.Config) error {
	return s.checkXrayConfigWithBinLocked(s.xrayBin, cfg)
}

func (s *XraySupervisor) checkXrayConfigWithBinLocked(xrayBin string, cfg *xray.Config) error {
	checked := *cfg
	checked.OutboundConfigs, _ = xray.ForceUserspaceWireGuardTun(cfg.OutboundConfigs)
	raw, err := json.Marshal(&checked)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.configPath), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.configPath), ".xray-check-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), xrayCheckLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, xrayBin, "run", "-test", "-c", tmpName)
	cmd.Env = s.xrayChildEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("xray config test failed: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func (s *XraySupervisor) preflightPortsLocked(desired []xray.InboundConfig) error {
	owned := make(map[string]struct{})
	if s.isRunningLocked() && s.desiredConfig != nil {
		for _, ib := range s.desiredConfig.InboundConfigs {
			if ib.Port > 0 {
				owned[portKey(ib)] = struct{}{}
			}
		}
	}
	seenBatch := make(map[string]string, len(desired))
	for _, ib := range desired {
		if ib.Tag == "api" || ib.Port <= 0 {
			continue
		}
		listen := unquoteListen(ib.Listen)
		if strings.HasPrefix(listen, "/") || strings.HasPrefix(listen, "@") {
			continue
		}
		key := portKey(ib)
		if prevTag, dup := seenBatch[key]; dup {
			return fmt.Errorf("port conflict in desired config between %q and %q on %s", prevTag, ib.Tag, key)
		}
		seenBatch[key] = ib.Tag
		if _, alreadyOurs := owned[key]; alreadyOurs {
			continue
		}
		if listen == "" {
			listen = "0.0.0.0"
		}
		addr := net.JoinHostPort(listen, fmt.Sprintf("%d", ib.Port))
		if isUDPOnlyInbound(ib) {
			pc, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", addr)
			if err != nil {
				return fmt.Errorf("udp port %s unavailable for inbound %q: %w", addr, ib.Tag, err)
			}
			_ = pc.Close()
		} else {
			ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
			if err != nil {
				return fmt.Errorf("tcp port %s unavailable for inbound %q: %w", addr, ib.Tag, err)
			}
			_ = ln.Close()
		}
	}
	return nil
}

func portKey(ib xray.InboundConfig) string {
	listen := unquoteListen(ib.Listen)
	if listen == "" || listen == "::" {
		listen = "0.0.0.0"
	}
	proto := "tcp"
	if isUDPOnlyInbound(ib) {
		proto = "udp"
	}
	return fmt.Sprintf("%s:%s:%d", proto, listen, ib.Port)
}

func isUDPOnlyInbound(ib xray.InboundConfig) bool {
	if ib.Protocol == "hysteria" {
		return true
	}
	if ib.Protocol == "tunnel" || ib.Protocol == "dokodemo-door" || ib.Protocol == "shadowsocks" {
		if len(ib.Settings) > 0 {
			var st map[string]any
			if json.Unmarshal(ib.Settings, &st) == nil {
				netField, _ := st["allowedNetwork"].(string)
				if netField == "" {
					netField, _ = st["network"].(string)
				}
				if strings.EqualFold(strings.TrimSpace(netField), "udp") {
					return true
				}
			}
		}
	}
	if len(ib.StreamSettings) > 0 {
		var ss map[string]any
		if json.Unmarshal(ib.StreamSettings, &ss) == nil {
			netName, _ := ss["network"].(string)
			if netName == "kcp" || netName == "quic" || netName == "hysteria" {
				return true
			}
		}
	}
	return false
}

func unquoteListen(raw json_util.RawMessage) string {
	var s string
	if len(raw) > 0 && json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	return strings.Trim(strings.TrimSpace(string(raw)), `"`)
}

func (s *XraySupervisor) isRunningLocked() bool {
	if s.cmd == nil || s.procDone == nil {
		return false
	}
	select {
	case <-s.procDone:
		return false
	default:
		return true
	}
}

func (s *XraySupervisor) restartLocked() error {
	_ = s.stopLocked()
	return s.startLocked()
}

func (s *XraySupervisor) stopLocked() error {
	s.statsMu.Lock()
	s.statsAPI.Close()
	s.statsMu.Unlock()
	if s.cmd == nil || s.procDone == nil {
		s.xrayState = "stopped"
		return nil
	}
	done := s.procDone
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		<-done
	}
	s.cmd = nil
	s.procDone = nil
	s.xrayState = "stopped"
	return nil
}

func (s *XraySupervisor) startLocked() error {
	cmd := exec.CommandContext(context.Background(), s.xrayBin, "run", "-c", s.configPath)
	cmd.Env = s.xrayChildEnv()
	var errTail tailBuffer
	cmd.Stderr = io.MultiWriter(&errTail, &logPipeWriter{ring: &s.logRing})
	cmd.Stdout = &logPipeWriter{ring: &s.logRing}

	if err := cmd.Start(); err != nil {
		s.xrayState = "error"
		s.xrayError = err.Error()
		s.logRing.AppendLine(fmt.Sprintf("%s [Error] [xmb-agent] failed to start xray: %s", time.Now().Format("2006/01/02 15:04:05"), err.Error()))
		return err
	}
	s.logRing.AppendLine(fmt.Sprintf("%s [Info] [xmb-agent] xray started (pid=%d)", time.Now().Format("2006/01/02 15:04:05"), cmd.Process.Pid))

	done := make(chan struct{})
	s.cmd = cmd
	s.procDone = done
	s.xrayState = "running"
	s.xrayError = ""

	s.statsMu.Lock()
	s.statsAPI.Close()
	s.statsAPI.ResetTrafficForManagedProcess()
	s.statsMu.Unlock()

	go func(proc *exec.Cmd, ch chan struct{}, tail *tailBuffer) {
		waitErr := proc.Wait()
		close(ch)

		s.mu.Lock()
		defer s.mu.Unlock()
		if s.cmd != proc {
			return
		}
		s.cmd = nil
		s.procDone = nil
		if s.stopping {
			s.xrayState = "stopped"
			return
		}
		s.xrayState = "error"
		msg := strings.TrimSpace(tail.String())
		if msg == "" && waitErr != nil {
			msg = waitErr.Error()
		}
		s.xrayError = msg
		s.logRing.AppendLine(fmt.Sprintf("%s [Error] [xmb-agent] xray exited unexpectedly: %s", time.Now().Format("2006/01/02 15:04:05"), msg))
	}(cmd, done, &errTail)

	select {
	case <-done:
		return fmt.Errorf("xray exited immediately: %s", s.xrayError)
	case <-time.After(250 * time.Millisecond):
		return nil
	}
}

func (s *XraySupervisor) xrayChildEnv() []string {
	base := netpolicy.ChildEnvironment(os.Environ())
	if s.assetDir != "" {
		base = append(base, "XRAY_LOCATION_ASSET="+s.assetDir)
	}
	return base
}

func (s *XraySupervisor) withLocalAPIInbound(cfg *xray.Config) *xray.Config {
	out := cloneConfig(cfg)
	apiIb := xray.InboundConfig{
		Listen:   json_util.RawMessage(`"127.0.0.1"`),
		Port:     s.apiPort,
		Protocol: "dokodemo-door",
		Settings: json_util.RawMessage(`{"address":"127.0.0.1"}`),
		Tag:      "api",
	}
	inbounds := make([]xray.InboundConfig, 0, len(out.InboundConfigs)+1)
	inbounds = append(inbounds, apiIb)
	for _, ib := range out.InboundConfigs {
		if ib.Tag == "api" {
			continue
		}
		inbounds = append(inbounds, ib)
	}
	out.InboundConfigs = inbounds
	if isEmptyRawJSON(out.API) {
		out.API = json_util.RawMessage(`{"tag":"api","services":["HandlerService","LoggerService","StatsService","RoutingService"]}`)
	}
	if isEmptyRawJSON(out.Stats) {
		out.Stats = json_util.RawMessage(`{}`)
	}
	if isEmptyRawJSON(out.Policy) {
		out.Policy = json_util.RawMessage(`{"system":{"statsInboundDownlink":true,"statsInboundUplink":true,"statsOutboundDownlink":true,"statsOutboundUplink":true},"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true,"statsUserOnline":true}}}`)
	}
	if isEmptyRawJSON(out.OutboundConfigs) {
		out.OutboundConfigs = json_util.RawMessage(`[{"protocol":"freedom","tag":"direct"},{"protocol":"blackhole","tag":"blocked"}]`)
	}
	if isEmptyRawJSON(out.RouterConfig) {
		out.RouterConfig = json_util.RawMessage(`{"domainStrategy":"AsIs","rules":[{"type":"field","inboundTag":["api"],"outboundTag":"api"}]}`)
	}
	logMap := map[string]any{"loglevel": "warning"}
	if !isEmptyRawJSON(out.LogConfig) {
		_ = json.Unmarshal(out.LogConfig, &logMap)
		if logMap == nil {
			logMap = map[string]any{"loglevel": "warning"}
		}
	}
	if _, hasAccess := logMap["access"]; !hasAccess {
		logMap["access"] = ""
	}
	if _, hasError := logMap["error"]; !hasError {
		logMap["error"] = ""
	}
	if encodedLog, err := json.Marshal(logMap); err == nil {
		out.LogConfig = json_util.RawMessage(encodedLog)
	}
	return out
}

func isEmptyRawJSON(raw json_util.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

const maxSupervisorLogLines = 1000

type supervisorLogRing struct {
	mu    sync.Mutex
	lines []string
}

func (r *supervisorLogRing) AppendLine(line string) {
	trimmed := strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(trimmed) == "" || strings.Contains(trimmed, "api -> api") {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, trimmed)
	if len(r.lines) > maxSupervisorLogLines {
		r.lines = append([]string(nil), r.lines[len(r.lines)-maxSupervisorLogLines:]...)
	}
}

func (r *supervisorLogRing) Tail(kind string, maxLines int) []string {
	r.mu.Lock()
	snapshot := make([]string, len(r.lines))
	copy(snapshot, r.lines)
	r.mu.Unlock()

	filtered := make([]string, 0, min(len(snapshot), maxLines))
	for _, line := range snapshot {
		if !matchLogKind(line, kind) {
			continue
		}
		filtered = append(filtered, line)
	}
	if len(filtered) > maxLines {
		filtered = filtered[len(filtered)-maxLines:]
	}
	return filtered
}

func matchLogKind(line string, kind string) bool {
	isAccess := strings.Contains(line, " accepted ") || strings.Contains(line, " rejected ")
	switch kind {
	case "access":
		return isAccess
	case "error":
		return !isAccess
	default:
		return true
	}
}

type logPipeWriter struct {
	ring    *supervisorLogRing
	mu      sync.Mutex
	partial []byte
}

func (w *logPipeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.partial = append(w.partial, p...)
	for {
		idx := bytes.IndexByte(w.partial, '\n')
		if idx < 0 {
			if len(w.partial) > 8192 {
				w.ring.AppendLine(string(w.partial))
				w.partial = w.partial[:0]
			}
			break
		}
		line := string(w.partial[:idx])
		w.partial = w.partial[idx+1:]
		w.ring.AppendLine(line)
	}
	return len(p), nil
}

func tailLogFile(path string, maxLines int) ([]string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	var collected []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.Contains(line, "api -> api") {
			continue
		}
		collected = append(collected, line)
		if len(collected) > maxLines*2 {
			collected = append([]string(nil), collected[len(collected)-maxLines:]...)
		}
	}
	if scanner.Err() != nil {
		return nil, false
	}
	if len(collected) > maxLines {
		collected = collected[len(collected)-maxLines:]
	}
	return collected, true
}

type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	const maxKeep = 4096
	t.buf = append(t.buf, p...)
	if len(t.buf) > maxKeep {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-maxKeep:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

func defaultBootstrapXrayConfig() *xray.Config {
	return &xray.Config{
		LogConfig:       json_util.RawMessage(`{"loglevel":"warning"}`),
		API:             json_util.RawMessage(`{"tag":"api","services":["HandlerService","LoggerService","StatsService","RoutingService"]}`),
		Stats:           json_util.RawMessage(`{}`),
		Policy:          json_util.RawMessage(`{"system":{"statsInboundDownlink":true,"statsInboundUplink":true,"statsOutboundDownlink":true,"statsOutboundUplink":true},"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true,"statsUserOnline":true}}}`),
		InboundConfigs:  []xray.InboundConfig{},
		OutboundConfigs: json_util.RawMessage(`[{"protocol":"freedom","tag":"direct"},{"protocol":"blackhole","tag":"blocked"}]`),
		RouterConfig:    json_util.RawMessage(`{"domainStrategy":"AsIs","rules":[{"type":"field","inboundTag":["api"],"outboundTag":"api"}]}`),
	}
}

func stripAPIInbound(cfg *xray.Config) *xray.Config {
	out := cloneConfig(cfg)
	filtered := make([]xray.InboundConfig, 0, len(out.InboundConfigs))
	for _, ib := range out.InboundConfigs {
		if ib.Tag == "api" {
			continue
		}
		filtered = append(filtered, ib)
	}
	out.InboundConfigs = filtered
	return out
}

func cloneConfig(cfg *xray.Config) *xray.Config {
	if cfg == nil {
		return defaultBootstrapXrayConfig()
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		cp := *cfg
		return &cp
	}
	var out xray.Config
	if err := json.Unmarshal(raw, &out); err != nil {
		cp := *cfg
		return &cp
	}
	return &out
}

func configsSemanticallyEqual(a, b *xray.Config) bool {
	return canonicalJSON(a) == canonicalJSON(b)
}

func baseConfigEqualIgnoringFwdRule(a, b *xray.Config) bool {
	ca := *a
	cb := *b
	ca.InboundConfigs = nil
	cb.InboundConfigs = nil
	ca.RouterConfig = stripFwdSystemRuleRaw(ca.RouterConfig)
	cb.RouterConfig = stripFwdSystemRuleRaw(cb.RouterConfig)
	return canonicalJSON(&ca) == canonicalJSON(&cb)
}

func isFwdSystemRuleMap(rm map[string]any) bool {
	outTag, _ := rm["outboundTag"].(string)
	if outTag != "direct" {
		return false
	}
	rawTags, ok := rm["inboundTag"].([]any)
	if !ok || len(rawTags) == 0 {
		return false
	}
	for _, item := range rawTags {
		s, _ := item.(string)
		if !strings.HasPrefix(s, "fwd-") {
			return false
		}
	}
	return true
}

func stripFwdSystemRuleRaw(raw json_util.RawMessage) json_util.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var routing map[string]any
	if json.Unmarshal(raw, &routing) != nil || routing == nil {
		return raw
	}
	rules, ok := routing["rules"].([]any)
	if !ok {
		return raw
	}
	filtered := make([]any, 0, len(rules))
	for _, r := range rules {
		if rm, ok := r.(map[string]any); ok && isFwdSystemRuleMap(rm) {
			continue
		}
		filtered = append(filtered, r)
	}
	routing["rules"] = filtered
	out, err := json.Marshal(routing)
	if err != nil {
		return raw
	}
	return json_util.RawMessage(out)
}

func syncForwardRoutingRule(cfg *xray.Config) bool {
	if cfg == nil {
		return false
	}
	var fwdTags []string
	for _, ib := range cfg.InboundConfigs {
		if strings.HasPrefix(ib.Tag, "fwd-") {
			fwdTags = append(fwdTags, ib.Tag)
		}
	}
	sort.Strings(fwdTags)

	routing := map[string]any{"domainStrategy": "AsIs"}
	if len(cfg.RouterConfig) > 0 {
		_ = json.Unmarshal(cfg.RouterConfig, &routing)
		if routing == nil {
			routing = map[string]any{"domainStrategy": "AsIs"}
		}
	}
	rawRules, _ := routing["rules"].([]any)
	kept := make([]any, 0, len(rawRules)+2)
	hasAPI := false
	for _, item := range rawRules {
		rm, ok := item.(map[string]any)
		if !ok {
			kept = append(kept, item)
			continue
		}
		if isFwdSystemRuleMap(rm) {
			continue
		}
		if outTag, _ := rm["outboundTag"].(string); outTag == "api" {
			if tags, ok := rm["inboundTag"].([]any); ok && len(tags) == 1 {
				if first, _ := tags[0].(string); first == "api" {
					hasAPI = true
				}
			}
		}
		kept = append(kept, rm)
	}

	rebuilt := make([]any, 0, len(kept)+2)
	if !hasAPI {
		rebuilt = append(rebuilt, map[string]any{
			"type":        "field",
			"inboundTag":  []string{"api"},
			"outboundTag": "api",
		})
	}
	insertedFwd := false
	for _, item := range kept {
		rebuilt = append(rebuilt, item)
		if !insertedFwd && len(fwdTags) > 0 {
			if rm, ok := item.(map[string]any); ok {
				if outTag, _ := rm["outboundTag"].(string); outTag == "api" {
					rebuilt = append(rebuilt, map[string]any{
						"type":        "field",
						"inboundTag":  fwdTags,
						"outboundTag": "direct",
					})
					insertedFwd = true
				}
			}
		}
	}
	if !insertedFwd && len(fwdTags) > 0 {
		rebuilt = append([]any{
			map[string]any{
				"type":        "field",
				"inboundTag":  fwdTags,
				"outboundTag": "direct",
			},
		}, rebuilt...)
	}
	routing["rules"] = rebuilt

	encoded, err := json.Marshal(routing)
	if err != nil {
		return false
	}
	prev := canonicalJSON(cfg.RouterConfig)
	next := canonicalJSON(json_util.RawMessage(encoded))
	if prev == next {
		return false
	}
	cfg.RouterConfig = json_util.RawMessage(encoded)
	return true
}

func inboundEqual(a, b xray.InboundConfig) bool {
	return canonicalJSON(a) == canonicalJSON(b)
}

func canonicalJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return string(raw)
	}
	norm, err := json.Marshal(generic)
	if err != nil {
		return string(raw)
	}
	return string(norm)
}

func lastGoodConfigPath(configPath string) string {
	if strings.TrimSpace(configPath) == "" {
		return ""
	}
	return configPath + ".last-good"
}

func corruptConfigBackupPath(configPath string) string {
	if strings.TrimSpace(configPath) == "" {
		return ""
	}
	return configPath + ".corrupt"
}

func preserveCorruptConfigFile(srcPath, dstPath string) error {
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	return os.WriteFile(dstPath, raw, 0o600)
}

func (s *XraySupervisor) saveLastGoodConfigLocked(cfg *xray.Config) {
	if cfg == nil {
		return
	}
	if bp := lastGoodConfigPath(s.configPath); bp != "" {
		_ = atomicWriteJSON(bp, cfg, 0o600)
	}
}

func readConfigFromDisk(path string) (*xray.Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("empty xray config file")
	}
	var cfg xray.Config
	if err := json.Unmarshal(trimmed, &cfg); err != nil {
		return nil, err
	}
	if isEmptyRawJSON(cfg.OutboundConfigs) && isEmptyRawJSON(cfg.API) && len(cfg.InboundConfigs) == 0 {
		return nil, errors.New("incomplete xray config object")
	}
	return &cfg, nil
}

func atomicWriteJSON(path string, val any, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(val, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func pickFreeLoopbackPort() (int, error) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 {
		return 0, errors.New("unable to inspect bound loopback port")
	}
	return tcpAddr.Port, nil
}

func detectXrayVersion(ctx context.Context, xrayBin string) string {
	vCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(vCtx, xrayBin, "version").Output()
	if err != nil {
		return "unknown"
	}
	line := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	fields := strings.Fields(line)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "Xray") {
		return fields[1]
	}
	return line
}
