package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/nftfw"
	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func TestExtractSHA256FromDgst(t *testing.T) {
	validHex := strings.Repeat("ab", 32)
	dgst := "MD5= 112233\nSHA1= 445566\nSHA2-256= " + strings.ToUpper(validHex) + "\nSHA2-512= 778899\n"

	got, err := extractSHA256FromDgst([]byte(dgst))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != validHex {
		t.Fatalf("expected %s, got %s", validHex, got)
	}

	if _, err := extractSHA256FromDgst([]byte("MD5= 112233\n")); err == nil {
		t.Fatalf("expected error when SHA2-256 is missing")
	}
	if _, err := extractSHA256FromDgst([]byte("SHA2-256= tooshort\n")); err == nil {
		t.Fatalf("expected error when SHA2-256 length is invalid")
	}
}

func TestStageXrayBinaryFromZip(t *testing.T) {
	tmpDir := t.TempDir()
	zipPath := filepath.Join(tmpDir, "xray.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(zf)
	entryName := "xray"
	if runtime.GOOS == "windows" {
		entryName = "xray.exe"
	}
	w, err := zw.Create(entryName)
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	payload := []byte("#!/bin/sh\necho xray-mock\n")
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("write zip entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := zf.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}

	targetBin := filepath.Join(tmpDir, "bin", entryName)
	staged, err := stageXrayBinaryFromZip(zipPath, targetBin)
	if err != nil {
		t.Fatalf("stage binary: %v", err)
	}
	defer os.Remove(staged)

	if filepath.Dir(staged) != filepath.Dir(targetBin) {
		t.Fatalf("expected staged binary next to target (%s), got %s", filepath.Dir(targetBin), filepath.Dir(staged))
	}
	readBack, err := os.ReadFile(staged)
	if err != nil {
		t.Fatalf("read staged binary: %v", err)
	}
	if string(readBack) != string(payload) {
		t.Fatalf("staged content mismatch: %q", string(readBack))
	}
}

func TestCollectKickTargetsLocked(t *testing.T) {
	cfg := &xray.Config{
		InboundConfigs: []xray.InboundConfig{
			{
				Tag:      "api",
				Port:     10085,
				Protocol: "dokodemo-door",
			},
			{
				Tag:      "n2-vless-443",
				Port:     443,
				Protocol: "vless",
				Settings: json_util.RawMessage(`{"clients":[{"email":"alice@test","id":"uuid-1","flow":"xtls-rprx-vision"},{"email":"bob@test","id":"uuid-2"}]}`),
			},
			{
				Tag:      "n2-ss-8388",
				Port:     8388,
				Protocol: "shadowsocks",
				Settings: json_util.RawMessage(`{"method":"2022-blake3-aes-128-gcm","clients":[{"email":"alice@test","password":"pw1"}]}`),
			},
		},
	}

	targets := collectKickTargetsLocked(cfg, map[string]struct{}{"alice@test": {}})
	if len(targets) != 2 {
		t.Fatalf("expected 2 kick targets for alice@test, got %d", len(targets))
	}
	if targets[0].tag != "n2-vless-443" || targets[0].port != 443 {
		t.Fatalf("unexpected first target: %+v", targets[0])
	}
	if targets[1].tag != "n2-ss-8388" || targets[1].user["cipher"] != "2022-blake3-aes-128-gcm" {
		t.Fatalf("expected shadowsocks cipher preserved on kick target, got %+v", targets[1])
	}
}

func TestUpgradeXrayRejectsInvalidVersion(t *testing.T) {
	sup := &XraySupervisor{xrayBin: filepath.Join(t.TempDir(), "xray")}
	for _, invalid := range []string{"", "latest", "v26.6.27;rm -rf /", "../v1.0.0"} {
		if _, err := sup.UpgradeXray(agentproto.UpgradeXrayRequest{Version: invalid}); err == nil {
			t.Fatalf("expected invalid version %q to be rejected", invalid)
		}
	}
}

func TestSupervisorTailLogAndFiltering(t *testing.T) {
	sup := &XraySupervisor{
		configPath: filepath.Join(t.TempDir(), "xray.json"),
	}
	w := &logPipeWriter{ring: &sup.logRing}
	_, _ = w.Write([]byte("2026/12/03 10:00:00 from 127.0.0.1:50000 accepted tcp:127.0.0.1:0 [api -> api]\n"))
	_, _ = w.Write([]byte("2026/12/03 10:00:01 from 203.0.113.5:51234 accepted tcp:openai.com:443 [n2-vless -> socks-ai] email: alice@test\n"))
	_, _ = w.Write([]byte("2026/12/03 10:00:02 [Warning] [xmb-agent] connection reset\n"))

	accessRes, err := sup.TailLog(agentproto.TailLogRequest{Kind: "access", Lines: 50})
	if err != nil {
		t.Fatalf("TailLog access error: %v", err)
	}
	if len(accessRes.Lines) != 1 || !strings.Contains(accessRes.Lines[0], "openai.com:443") {
		t.Fatalf("unexpected access lines: %+v", accessRes.Lines)
	}

	errRes, err := sup.TailLog(agentproto.TailLogRequest{Kind: "error", Lines: 50})
	if err != nil {
		t.Fatalf("TailLog error kind failed: %v", err)
	}
	if len(errRes.Lines) != 1 || !strings.Contains(errRes.Lines[0], "[Warning]") {
		t.Fatalf("unexpected error lines: %+v", errRes.Lines)
	}
}

func TestSupervisorTestConfigAndScanReality(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock requires unix")
	}
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "xray")
	if err := os.WriteFile(mockBin, []byte("#!/bin/sh\necho 'Configuration OK.'\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write mock xray: %v", err)
	}
	sup := &XraySupervisor{
		xrayBin:    mockBin,
		configPath: filepath.Join(dir, "xray.json"),
		apiPort:    18085,
	}
	cfgRes, err := sup.TestConfig(agentproto.TestConfigRequest{Config: defaultBootstrapXrayConfig()})
	if err != nil {
		t.Fatalf("TestConfig error: %v", err)
	}
	if !cfgRes.OK {
		t.Fatalf("expected TestConfig OK, got %+v", cfgRes)
	}

	scanRes, err := sup.ScanReality(agentproto.ScanRealityRequest{
		Targets:   []string{"127.0.0.1:443"},
		Port:      443,
		TimeoutMs: 1000,
	})
	if err != nil {
		t.Fatalf("ScanReality error: %v", err)
	}
	if len(scanRes.Results) != 1 || scanRes.Results[0].Feasible {
		t.Fatalf("expected loopback scan to be blocked, got %+v", scanRes.Results)
	}
}

func TestSupervisorFirewallApplyConfirmAndBootPersistence(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	sup := NewXraySupervisor(&AgentConfig{
		XrayBin:        filepath.Join(dir, "xray"),
		XrayConfigPath: filepath.Join(dir, "config.json"),
		StatePath:      statePath,
	}, PersistedState{NodeGuid: "guid-fw-1"})
	defer sup.Stop()

	sup.ensureFirewallManager().SetHooksForTest(
		func(_ context.Context, _ string, _ ...string) (string, error) {
			return "", nil
		},
		func(file string) (string, error) {
			if file == "nft" {
				return "/usr/sbin/nft", nil
			}
			return "", os.ErrNotExist
		},
	)

	rs, hash, err := nftfw.BuildRuleset(nftfw.BuildOptions{
		Enabled:    true,
		IncludeSSH: true,
		SSHPort:    22,
	})
	if err != nil {
		t.Fatalf("BuildRuleset: %v", err)
	}

	appRes, err := sup.ApplyFirewall(agentproto.ApplyFirewallRequest{
		Ruleset:      rs,
		Hash:         hash,
		Enabled:      true,
		RollbackSecs: 60,
	})
	if err != nil || !appRes.OK {
		t.Fatalf("ApplyFirewall failed: %+v, %v", appRes, err)
	}

	if _, err := sup.ConfirmFirewall(agentproto.ConfirmFirewallRequest{Hash: hash}); err != nil {
		t.Fatalf("ConfirmFirewall failed: %v", err)
	}

	rawState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	var persisted PersistedState
	if err := json.Unmarshal(rawState, &persisted); err != nil {
		t.Fatalf("unmarshal state.json: %v", err)
	}
	if !persisted.FwEnabled || persisted.FwHash != hash {
		t.Fatalf("expected persisted FwEnabled=true and FwHash=%s, got %+v", hash, persisted)
	}
}

func TestSupervisorForwardRoutingRuleAndProbes(t *testing.T) {
	dir := t.TempDir()
	sup := NewXraySupervisor(&AgentConfig{
		XrayBin:        filepath.Join(dir, "xray"),
		XrayConfigPath: filepath.Join(dir, "config.json"),
		StatePath:      filepath.Join(dir, "state.json"),
	}, PersistedState{NodeGuid: "guid-fwd-1"})
	defer sup.Stop()

	cfg := defaultBootstrapXrayConfig()
	cfg.InboundConfigs = []xray.InboundConfig{
		{
			Tag:      "fwd-12",
			Port:     30012,
			Protocol: "tunnel",
			Settings: json_util.RawMessage(`{"address":"198.51.100.10","port":443,"network":"tcp,udp"}`),
		},
		{
			Tag:      "fwd-5",
			Port:     30005,
			Protocol: "tunnel",
			Settings: json_util.RawMessage(`{"allowedNetwork":"udp","rewriteAddress":"198.51.100.11","rewritePort":8443}`),
		},
	}

	if !isUDPOnlyInbound(cfg.InboundConfigs[1]) {
		t.Fatalf("expected tunnel inbound with allowedNetwork=udp to be detected as UDP-only")
	}
	if isUDPOnlyInbound(cfg.InboundConfigs[0]) {
		t.Fatalf("expected tcp,udp tunnel inbound not to be UDP-only")
	}

	changed := syncForwardRoutingRule(cfg)
	if !changed {
		t.Fatalf("expected syncForwardRoutingRule to inject fwd-* rule")
	}
	var parsed map[string]any
	if err := json.Unmarshal(cfg.RouterConfig, &parsed); err != nil {
		t.Fatalf("unmarshal RouterConfig: %v", err)
	}
	rules, _ := parsed["rules"].([]any)
	if len(rules) < 2 {
		t.Fatalf("expected api + fwd-* rules, got %+v", rules)
	}
	second, _ := rules[1].(map[string]any)
	if second["outboundTag"] != "direct" {
		t.Fatalf("expected second rule outboundTag=direct, got %+v", second)
	}

	sup.mu.Lock()
	sup.setProbesLocked([]agentproto.ProbeTarget{
		{ForwardID: 12, Host: "198.51.100.10", Port: 443},
	})
	sup.mu.Unlock()

	select {
	case <-sup.ProbeWake():
	default:
		t.Fatalf("expected probeWake signal when probe targets changed")
	}
	gotProbes := sup.ProbeTargets()
	if len(gotProbes) != 1 || gotProbes[0].ForwardID != 12 {
		t.Fatalf("unexpected probe targets: %+v", gotProbes)
	}
}

func TestWithLocalAPIInboundReplacesNullBlocks(t *testing.T) {
	sup := &XraySupervisor{apiPort: 19085}
	var nullWireCfg xray.Config
	if err := json.Unmarshal([]byte(`{"api":null,"policy":null,"stats":null,"inbounds":[],"outbounds":null,"routing":null,"log":null}`), &nullWireCfg); err != nil {
		t.Fatalf("unmarshal wire config: %v", err)
	}
	runtimeCfg := sup.withLocalAPIInbound(&nullWireCfg)
	var apiObj map[string]any
	if err := json.Unmarshal(runtimeCfg.API, &apiObj); err != nil || apiObj == nil || apiObj["tag"] != "api" {
		t.Fatalf("expected non-null api block with tag=api, got %q (%v)", string(runtimeCfg.API), err)
	}
	var policyObj map[string]any
	if err := json.Unmarshal(runtimeCfg.Policy, &policyObj); err != nil || policyObj == nil {
		t.Fatalf("expected non-null policy block, got %q (%v)", string(runtimeCfg.Policy), err)
	}
}

func writeFakeXrayBinary(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell mock xray binary requires unix")
	}
	binPath := filepath.Join(dir, "mock-xray")
	script := "#!/bin/sh\nif [ \"$1\" = \"version\" ]; then\n  echo \"Xray 25.3.6 (Xray, Penetrates Everything.)\"\n  exit 0\nfi\nif [ \"$2\" = \"-test\" ]; then\n  exit 0\nfi\ntrap 'exit 0' TERM INT\nsleep 30 &\nwait $!\n"
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock xray binary: %v", err)
	}
	return binPath
}

func TestBootstrapRecoversFromLastGoodOrResetsAppliedRevOnMissingOrCorruptConfig(t *testing.T) {
	t.Run("missing config without backup resets persisted appliedRev to zero", func(t *testing.T) {
		dir := t.TempDir()
		xrayBin := writeFakeXrayBinary(t, dir)
		cfgPath := filepath.Join(dir, "config.json")
		statePath := filepath.Join(dir, "state.json")

		initialState := PersistedState{NodeGuid: "guid-missing", AppliedRev: 12}
		if err := atomicWriteJSON(statePath, initialState, 0o600); err != nil {
			t.Fatalf("write state.json: %v", err)
		}

		sup := NewXraySupervisor(&AgentConfig{
			XrayBin:        xrayBin,
			AssetDir:       dir,
			XrayConfigPath: cfgPath,
			StatePath:      statePath,
		}, initialState)
		t.Cleanup(sup.Stop)

		if err := sup.Bootstrap(context.Background()); err != nil {
			t.Fatalf("Bootstrap: %v", err)
		}

		_, appliedRev, _, _, _, tags := sup.SnapshotStatus()
		if appliedRev != 0 {
			t.Fatalf("expected in-memory appliedRev reset to 0, got %d", appliedRev)
		}
		if len(tags) != 0 {
			t.Fatalf("expected 0 business tags on default bootstrap config, got %v", tags)
		}

		rawState, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("read state.json: %v", err)
		}
		var diskState PersistedState
		if err := json.Unmarshal(rawState, &diskState); err != nil {
			t.Fatalf("unmarshal state.json: %v", err)
		}
		if diskState.AppliedRev != 0 || diskState.NodeGuid != "guid-missing" {
			t.Fatalf("expected persisted appliedRev=0 and preserved guid, got %+v", diskState)
		}
	})

	t.Run("corrupt config without backup preserves corrupt file and resets appliedRev", func(t *testing.T) {
		dir := t.TempDir()
		xrayBin := writeFakeXrayBinary(t, dir)
		cfgPath := filepath.Join(dir, "config.json")
		statePath := filepath.Join(dir, "state.json")

		brokenRaw := []byte("{broken-json-payload")
		if err := os.WriteFile(cfgPath, brokenRaw, 0o600); err != nil {
			t.Fatalf("write corrupt config: %v", err)
		}
		initialState := PersistedState{NodeGuid: "guid-corrupt", AppliedRev: 19}
		if err := atomicWriteJSON(statePath, initialState, 0o600); err != nil {
			t.Fatalf("write state.json: %v", err)
		}

		sup := NewXraySupervisor(&AgentConfig{
			XrayBin:        xrayBin,
			AssetDir:       dir,
			XrayConfigPath: cfgPath,
			StatePath:      statePath,
		}, initialState)
		t.Cleanup(sup.Stop)

		if err := sup.Bootstrap(context.Background()); err != nil {
			t.Fatalf("Bootstrap: %v", err)
		}

		preserved, err := os.ReadFile(corruptConfigBackupPath(cfgPath))
		if err != nil {
			t.Fatalf("expected corrupt config preserved for diagnosis: %v", err)
		}
		if string(preserved) != string(brokenRaw) {
			t.Fatalf("corrupt backup mismatch: got %q, want %q", string(preserved), string(brokenRaw))
		}

		_, appliedRev, _, _, _, _ := sup.SnapshotStatus()
		if appliedRev != 0 {
			t.Fatalf("expected appliedRev reset to 0 after corrupt fallback, got %d", appliedRev)
		}
	})

	t.Run("corrupt config with valid last-good backup restores business inbounds and keeps appliedRev", func(t *testing.T) {
		dir := t.TempDir()
		xrayBin := writeFakeXrayBinary(t, dir)
		cfgPath := filepath.Join(dir, "config.json")
		statePath := filepath.Join(dir, "state.json")

		goodCfg := defaultBootstrapXrayConfig()
		goodCfg.InboundConfigs = []xray.InboundConfig{
			{
				Tag:      "n2-vless-443",
				Port:     24443,
				Protocol: "vless",
				Settings: json_util.RawMessage(`{"clients":[],"decryption":"none"}`),
			},
		}
		if err := atomicWriteJSON(lastGoodConfigPath(cfgPath), goodCfg, 0o600); err != nil {
			t.Fatalf("write last-good backup: %v", err)
		}
		if err := os.WriteFile(cfgPath, []byte("{corrupt"), 0o600); err != nil {
			t.Fatalf("write corrupt config: %v", err)
		}

		initialState := PersistedState{NodeGuid: "guid-recover", AppliedRev: 27}
		if err := atomicWriteJSON(statePath, initialState, 0o600); err != nil {
			t.Fatalf("write state.json: %v", err)
		}

		sup := NewXraySupervisor(&AgentConfig{
			XrayBin:        xrayBin,
			AssetDir:       dir,
			XrayConfigPath: cfgPath,
			StatePath:      statePath,
		}, initialState)
		t.Cleanup(sup.Stop)

		if err := sup.Bootstrap(context.Background()); err != nil {
			t.Fatalf("Bootstrap: %v", err)
		}

		_, appliedRev, _, _, _, tags := sup.SnapshotStatus()
		if appliedRev != 27 {
			t.Fatalf("expected appliedRev=27 preserved on backup recovery, got %d", appliedRev)
		}
		if len(tags) != 1 || tags[0] != "n2-vless-443" {
			t.Fatalf("expected business inbound n2-vless-443 restored, got %v", tags)
		}
		if _, err := os.Stat(corruptConfigBackupPath(cfgPath)); err != nil {
			t.Fatalf("expected corrupt file preserved even when recovered from backup: %v", err)
		}
	})
}
