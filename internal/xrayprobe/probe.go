package xrayprobe

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/util/netpolicy"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

const (
	DefaultTestURL      = "https://www.google.com/generate_204"
	defaultCheckTimeout = 25 * time.Second
	defaultProbeTimeout = 10 * time.Second
	portsReadyTimeout   = 5 * time.Second
	egressTraceTimeout  = 2500 * time.Millisecond
	egressTraceHost     = "cloudflare.com"
	egressTracePath     = "/cdn-cgi/trace"
	probeDrainLimit     = 64 << 10
)

var probeSemaphore = make(chan struct{}, 2)

func TestConfig(xrayBin string, env []string, workDir string, cfg *xray.Config, timeout time.Duration) *agentproto.TestConfigResult {
	if cfg == nil {
		return &agentproto.TestConfigResult{OK: false, Output: "empty xray config"}
	}
	if timeout <= 0 {
		timeout = defaultCheckTimeout
	}
	checked := *cfg
	checked.OutboundConfigs, _ = xray.ForceUserspaceWireGuardTun(cfg.OutboundConfigs)
	raw, err := json.Marshal(&checked)
	if err != nil {
		return &agentproto.TestConfigResult{OK: false, Output: err.Error()}
	}
	tmpName, err := writeTempConfig(workDir, ".xray-check-*.json", raw)
	if err != nil {
		return &agentproto.TestConfigResult{OK: false, Output: err.Error()}
	}
	defer os.Remove(tmpName)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, xrayBin, "run", "-test", "-c", tmpName)
	if len(env) > 0 {
		cmd.Env = env
	}
	out, runErr := cmd.CombinedOutput()
	trimmed := string(bytes.TrimSpace(out))
	if runErr != nil {
		if trimmed == "" {
			trimmed = runErr.Error()
		}
		return &agentproto.TestConfigResult{OK: false, Output: trimmed}
	}
	return &agentproto.TestConfigResult{OK: true, Output: trimmed}
}

func ProbeOutbound(xrayBin string, env []string, workDir string, req agentproto.TestOutboundRequest) (*agentproto.TestOutboundResult, error) {
	if len(req.Outbound) == 0 {
		return &agentproto.TestOutboundResult{OK: false, Error: "出站配置不能为空"}, nil
	}
	var ob map[string]any
	if err := json.Unmarshal(req.Outbound, &ob); err != nil || ob == nil {
		return &agentproto.TestOutboundResult{OK: false, Error: "出站 JSON 格式无效"}, nil
	}
	tag, _ := ob["tag"].(string)
	protocol, _ := ob["protocol"].(string)
	tag = strings.TrimSpace(tag)
	protocol = strings.TrimSpace(protocol)
	if tag == "" {
		return &agentproto.TestOutboundResult{OK: false, Error: "出站缺少 tag"}, nil
	}
	if protocol == "" {
		return &agentproto.TestOutboundResult{OK: false, Error: "出站缺少 protocol"}, nil
	}
	switch protocol {
	case "blackhole":
		return &agentproto.TestOutboundResult{OK: false, Error: "阻断 (blackhole) 出站不支持连通性测试"}, nil
	case "loopback", "dns":
		return &agentproto.TestOutboundResult{OK: false, Error: protocol + " 出站不支持连通性测试"}, nil
	}

	var allOutbounds []any
	if len(req.AllOutbounds) > 0 {
		if err := json.Unmarshal(req.AllOutbounds, &allOutbounds); err != nil {
			return &agentproto.TestOutboundResult{OK: false, Error: "关联出站列表 JSON 无效: " + err.Error()}, nil
		}
	}

	testURL := strings.TrimSpace(req.URL)
	if testURL == "" {
		testURL = DefaultTestURL
	}
	parsedURL, err := url.Parse(testURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		return &agentproto.TestOutboundResult{OK: false, Error: "探测目标 URL 必须为 http 或 https"}, nil
	}

	timeout := defaultProbeTimeout
	if req.TimeoutMs > 0 {
		clamped := min(max(req.TimeoutMs, 2000), 25000)
		timeout = time.Duration(clamped) * time.Millisecond
	}

	select {
	case probeSemaphore <- struct{}{}:
		defer func() { <-probeSemaphore }()
	default:
		return &agentproto.TestOutboundResult{OK: false, Error: "当前节点已有出站探测正在运行，请稍后重试"}, nil
	}

	port, releasePort, err := reserveLoopbackPort()
	if err != nil {
		return &agentproto.TestOutboundResult{OK: false, Error: "分配本地测试端口失败: " + err.Error()}, nil
	}
	defer releasePort()

	cfg := BuildSingleProbeConfig(ob, tag, allOutbounds, port)
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		return &agentproto.TestOutboundResult{OK: false, Error: err.Error()}, nil
	}
	tmpPath, err := writeTempConfig(workDir, ".xray-probe-*.json", rawCfg)
	if err != nil {
		return &agentproto.TestOutboundResult{OK: false, Error: err.Error()}, nil
	}
	defer os.Remove(tmpPath)

	procCtx, procCancel := context.WithTimeout(context.Background(), timeout+portsReadyTimeout+4*time.Second)
	defer procCancel()

	cmd := exec.CommandContext(procCtx, xrayBin, "run", "-c", tmpPath)
	if len(env) > 0 {
		cmd.Env = env
	}
	var procOut boundedBuffer
	cmd.Stdout = &procOut
	cmd.Stderr = &procOut

	releasePort()
	if err := cmd.Start(); err != nil {
		return &agentproto.TestOutboundResult{OK: false, Error: "启动测试 Xray 实例失败: " + err.Error()}, nil
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	defer func() {
		stopTempProcess(cmd, done)
	}()

	if err := waitPortOrExit(port, done, &procOut, portsReadyTimeout); err != nil {
		return &agentproto.TestOutboundResult{OK: false, Error: err.Error()}, nil
	}

	res := runSocksHTTPProbe(port, testURL, timeout)
	return res, nil
}

func BuildSingleProbeConfig(tested map[string]any, testedTag string, allOutbounds []any, socksPort int) *xray.Config {
	merged := make([]any, 0, len(allOutbounds)+2)
	replaced := false
	hasDirect := false
	for _, item := range allOutbounds {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		cp := cloneMap(m)
		t, _ := cp["tag"].(string)
		if t == "direct" {
			hasDirect = true
		}
		if t == testedTag {
			cp = cloneMap(tested)
			replaced = true
		}
		forceWireGuardNoKernel(cp)
		merged = append(merged, cp)
	}
	if !replaced {
		cp := cloneMap(tested)
		if testedTag == "direct" {
			hasDirect = true
		}
		forceWireGuardNoKernel(cp)
		merged = append(merged, cp)
	}
	if !hasDirect {
		merged = append(merged, map[string]any{
			"protocol": "freedom",
			"tag":      "direct",
		})
	}

	outboundsJSON, _ := json.Marshal(merged)
	routingJSON, _ := json.Marshal(map[string]any{
		"domainStrategy": "AsIs",
		"rules": []any{
			map[string]any{
				"type":        "field",
				"inboundTag":  []string{"probe-socks-in"},
				"outboundTag": testedTag,
			},
		},
	})
	logJSON, _ := json.Marshal(map[string]any{
		"loglevel": "warning",
		"access":   "none",
		"error":    "",
		"dnsLog":   false,
	})

	return &xray.Config{
		LogConfig: json_util.RawMessage(logJSON),
		InboundConfigs: []xray.InboundConfig{
			{
				Listen:   json_util.RawMessage(`"127.0.0.1"`),
				Port:     socksPort,
				Protocol: "socks",
				Settings: json_util.RawMessage(`{"auth":"noauth","udp":false}`),
				Tag:      "probe-socks-in",
			},
		},
		OutboundConfigs: json_util.RawMessage(outboundsJSON),
		RouterConfig:    json_util.RawMessage(routingJSON),
		Policy:          json_util.RawMessage(`{}`),
		Stats:           json_util.RawMessage(`{}`),
	}
}

func forceWireGuardNoKernel(outbound map[string]any) {
	if proto, _ := outbound["protocol"].(string); proto == "wireguard" {
		if settings, ok := outbound["settings"].(map[string]any); ok {
			settings["noKernelTun"] = true
		} else {
			outbound["settings"] = map[string]any{"noKernelTun": true}
		}
	}
}

func cloneMap(in map[string]any) map[string]any {
	raw, err := json.Marshal(in)
	if err != nil {
		return in
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil || out == nil {
		return in
	}
	return out
}

func writeTempConfig(workDir string, pattern string, data []byte) (string, error) {
	dir := strings.TrimSpace(workDir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			dir = ""
		}
	}
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func reserveLoopbackPort() (int, func(), error) {
	ln, err := netpolicy.ListenTCP(context.Background(), "127.0.0.1:0")
	if err != nil {
		return 0, nil, err
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = ln.Close()
		})
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 {
		release()
		return 0, nil, errors.New("unable to inspect bound loopback port")
	}
	return tcpAddr.Port, release, nil
}

func waitPortOrExit(port int, done <-chan struct{}, out *boundedBuffer, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	target := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	for {
		select {
		case <-done:
			detail := strings.TrimSpace(out.String())
			if detail == "" {
				detail = "未知配置错误"
			}
			return fmt.Errorf("Xray 测试进程启动失败: %s", detail)
		default:
		}
		conn, err := (&net.Dialer{Timeout: 100 * time.Millisecond}).DialContext(context.Background(), "tcp", target)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待测试入站端口 %d 超时", port)
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func stopTempProcess(cmd *exec.Cmd, done <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	select {
	case <-done:
		return
	default:
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		_ = cmd.Process.Kill()
		<-done
	}
}

func runSocksHTTPProbe(port int, testURL string, timeout time.Duration) *agentproto.TestOutboundResult {
	proxyURL := &url.URL{Scheme: "socks5", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
	tr := &http.Transport{
		Proxy:               http.ProxyURL(proxyURL),
		MaxIdleConns:        1,
		MaxIdleConnsPerHost: 1,
		IdleConnTimeout:     timeout,
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, testURL, nil)
	if err != nil {
		return &agentproto.TestOutboundResult{OK: false, Error: err.Error()}
	}
	start := time.Now()
	resp, err := client.Do(req)
	coldDelay := time.Since(start).Milliseconds()
	if err != nil {
		return &agentproto.TestOutboundResult{OK: false, Error: err.Error()}
	}
	drainBody(resp)

	delay := coldDelay
	if warm, ok := warmRequestDelay(client, testURL); ok {
		delay = warm
	}
	egressIP, country := fetchEgressMetadata(proxyURL)

	return &agentproto.TestOutboundResult{
		OK:        true,
		LatencyMs: max(delay, 1),
		Status:    resp.StatusCode,
		EgressIP:  egressIP,
		Country:   country,
	}
}

func warmRequestDelay(client *http.Client, testURL string) (int64, bool) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, testURL, nil)
	if err != nil {
		return 0, false
	}
	start := time.Now()
	resp, err := client.Do(req)
	delay := time.Since(start).Milliseconds()
	if err != nil {
		return 0, false
	}
	drainBody(resp)
	return delay, true
}

func drainBody(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, probeDrainLimit))
	_ = resp.Body.Close()
}

func fetchEgressMetadata(proxyURL *url.URL) (string, string) {
	tr := &http.Transport{
		Proxy: http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{
			ServerName: egressTraceHost,
		},
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   egressTraceTimeout,
	}
	traceURL := "https://" + egressTraceHost + egressTracePath
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, traceURL, nil)
	if err != nil {
		return "", ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err != nil {
		return "", ""
	}
	var ipStr, country string
	for line := range strings.SplitSeq(string(body), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "ip":
			ipStr = strings.TrimSpace(v)
		case "loc":
			country = strings.TrimSpace(v)
		}
	}
	return ipStr, country
}

type boundedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	const maxKeep = 4096
	b.buf = append(b.buf, p...)
	if len(b.buf) > maxKeep {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-maxKeep:]...)
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
