package xrayprobe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func TestBuildSingleProbeConfigOverridesTagAndInjectsDirect(t *testing.T) {
	tested := map[string]any{
		"tag":      "socks-ai",
		"protocol": "socks",
		"settings": map[string]any{"servers": []any{map[string]any{"address": "127.0.0.1", "port": 1080}}},
	}
	existing := []any{
		map[string]any{
			"tag":      "socks-ai",
			"protocol": "socks",
			"settings": map[string]any{"servers": []any{map[string]any{"address": "192.0.2.1", "port": 9999}}},
		},
		map[string]any{
			"tag":      "wg-out",
			"protocol": "wireguard",
			"settings": map[string]any{"secretKey": "abc"},
		},
	}

	cfg := BuildSingleProbeConfig(tested, "socks-ai", existing, 23456)
	var outbounds []map[string]any
	if err := json.Unmarshal(cfg.OutboundConfigs, &outbounds); err != nil {
		t.Fatalf("unmarshal outbounds: %v", err)
	}
	if len(outbounds) != 3 {
		t.Fatalf("expected 3 outbounds (socks-ai, wg-out, direct), got %d", len(outbounds))
	}

	foundDirect := false
	for _, ob := range outbounds {
		switch ob["tag"] {
		case "socks-ai":
			raw, _ := json.Marshal(ob["settings"])
			if !strings.Contains(string(raw), "127.0.0.1") {
				t.Fatalf("expected tested socks-ai to override existing settings, got %s", string(raw))
			}
		case "wg-out":
			settings, _ := ob["settings"].(map[string]any)
			if settings["noKernelTun"] != true {
				t.Fatalf("expected wireguard noKernelTun=true, got %+v", settings)
			}
		case "direct":
			foundDirect = true
		}
	}
	if !foundDirect {
		t.Fatalf("expected direct outbound to be injected")
	}
}

func TestProbeOutboundValidation(t *testing.T) {
	res, err := ProbeOutbound("/nonexistent/xray", nil, t.TempDir(), agentproto.TestOutboundRequest{
		Outbound: json.RawMessage(`{"tag":"blocked","protocol":"blackhole"}`),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.OK || !strings.Contains(res.Error, "blackhole") {
		t.Fatalf("expected blackhole rejection, got %+v", res)
	}
}

func TestTestConfigWithMockScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock requires unix")
	}
	dir := t.TempDir()
	okBin := filepath.Join(dir, "xray-ok")
	if err := os.WriteFile(okBin, []byte("#!/bin/sh\necho 'Configuration OK.'\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write mock script: %v", err)
	}
	res := TestConfig(okBin, nil, dir, &xray.Config{}, 5*time.Second)
	if !res.OK || !strings.Contains(res.Output, "Configuration OK.") {
		t.Fatalf("expected OK result, got %+v", res)
	}

	failBin := filepath.Join(dir, "xray-fail")
	if err := os.WriteFile(failBin, []byte("#!/bin/sh\necho 'invalid outbound' >&2\nexit 23\n"), 0o755); err != nil {
		t.Fatalf("write fail script: %v", err)
	}
	failRes := TestConfig(failBin, nil, dir, &xray.Config{}, 5*time.Second)
	if failRes.OK || !strings.Contains(failRes.Output, "invalid outbound") {
		t.Fatalf("expected failure output, got %+v", failRes)
	}
}
