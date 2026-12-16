package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/util/netpolicy"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func (s *XraySupervisor) RestartXray() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.restartLocked(); err != nil {
		return 0, err
	}
	return s.state.AppliedRev, nil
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
