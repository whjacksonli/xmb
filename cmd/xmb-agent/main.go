package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/google/uuid"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/config"
)

const (
	defaultAgentConfigPath = "/etc/xmb-agent/agent.json"
	defaultXrayBinPath     = "/usr/local/xmb-agent/bin/xray-linux-amd64"
	defaultAssetDir        = "/usr/local/xmb-agent/bin"
	defaultXrayConfigPath  = "/etc/xmb-agent/config.json"
	defaultStatePath       = "/etc/xmb-agent/state.json"
)

type AgentConfig struct {
	MasterURL             string                      `json:"masterUrl"`
	NodeToken             string                      `json:"nodeToken"`
	MasterKey             string                      `json:"masterKey,omitempty"`
	CertSha256            string                      `json:"certSha256,omitempty"`
	InsecureSkipTLSVerify bool                        `json:"insecureSkipTlsVerify,omitempty"`
	Fallbacks             []agentproto.MasterEndpoint `json:"fallbacks,omitempty"`
	NodeGuid              string                      `json:"nodeGuid,omitempty"`
	XrayBin               string                      `json:"xrayBin,omitempty"`
	AssetDir              string                      `json:"assetDir,omitempty"`
	XrayConfigPath        string                      `json:"xrayConfigPath,omitempty"`
	StatePath             string                      `json:"statePath,omitempty"`
	APIPort               int                         `json:"apiPort,omitempty"`
}

func loadAgentConfig(path string) (*AgentConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg AgentConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	cfg.MasterURL = strings.TrimSpace(cfg.MasterURL)
	cfg.NodeToken = strings.TrimSpace(cfg.NodeToken)
	cfg.MasterKey = strings.TrimSpace(cfg.MasterKey)
	cfg.CertSha256 = strings.TrimSpace(cfg.CertSha256)
	cfg.NodeGuid = strings.TrimSpace(cfg.NodeGuid)
	if cfg.MasterURL == "" {
		return nil, errors.New("masterUrl is required in agent.json")
	}
	if !strings.HasPrefix(cfg.MasterURL, "wss://") && !strings.HasPrefix(cfg.MasterURL, "ws://") {
		return nil, fmt.Errorf("masterUrl must use wss:// or ws://, got %q", cfg.MasterURL)
	}
	hasMasterKey := cfg.MasterKey != ""
	if hasMasterKey {
		if _, err := agentproto.DecodeMasterPublicKey(cfg.MasterKey); err != nil {
			return nil, fmt.Errorf("invalid masterKey in agent.json: %w", err)
		}
	}
	if _, err := agentproto.BuildMasterTLSConfigWithOptions(cfg.CertSha256, cfg.InsecureSkipTLSVerify, hasMasterKey); err != nil {
		return nil, fmt.Errorf("invalid TLS config in agent.json: %w", err)
	}
	cleanFallbacks := make([]agentproto.MasterEndpoint, 0, len(cfg.Fallbacks))
	for _, fb := range cfg.Fallbacks {
		fbURL := strings.TrimSpace(fb.MasterURL)
		if fbURL == "" {
			continue
		}
		if !strings.HasPrefix(fbURL, "wss://") && !strings.HasPrefix(fbURL, "ws://") {
			return nil, fmt.Errorf("fallback masterUrl must use wss:// or ws://, got %q", fbURL)
		}
		fbPin := strings.TrimSpace(fb.CertSha256)
		if _, err := agentproto.BuildMasterTLSConfigWithOptions(fbPin, fb.InsecureSkipTLSVerify, hasMasterKey); err != nil {
			return nil, fmt.Errorf("invalid fallback TLS config for %s: %w", fbURL, err)
		}
		cleanFallbacks = append(cleanFallbacks, agentproto.MasterEndpoint{
			MasterURL:             fbURL,
			CertSha256:            fbPin,
			InsecureSkipTLSVerify: fb.InsecureSkipTLSVerify,
		})
	}
	cfg.Fallbacks = cleanFallbacks
	if cfg.NodeToken == "" {
		return nil, errors.New("nodeToken is required in agent.json")
	}
	if strings.TrimSpace(cfg.XrayBin) == "" {
		cfg.XrayBin = defaultXrayBinPath
	}
	if strings.TrimSpace(cfg.AssetDir) == "" {
		cfg.AssetDir = defaultAssetDir
	}
	if strings.TrimSpace(cfg.XrayConfigPath) == "" {
		cfg.XrayConfigPath = defaultXrayConfigPath
	}
	if strings.TrimSpace(cfg.StatePath) == "" {
		cfg.StatePath = defaultStatePath
	}
	return &cfg, nil
}

func loadOrInitState(cfg *AgentConfig) (PersistedState, error) {
	var st PersistedState
	if raw, err := os.ReadFile(cfg.StatePath); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	if st.NodeGuid == "" && cfg.NodeGuid != "" {
		st.NodeGuid = cfg.NodeGuid
	}
	if st.NodeGuid == "" {
		st.NodeGuid = uuid.NewString()
		if err := atomicWriteJSON(cfg.StatePath, st, 0o600); err != nil {
			return st, err
		}
	}
	return st, nil
}

func main() {
	configPath := flag.String("config", defaultAgentConfigPath, "path to xmb-agent JSON config")
	showVersion := flag.Bool("version", false, "print xmb-agent version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("xmb-agent %s\n", config.GetPanelVersion())
		return
	}

	cfg, err := loadAgentConfig(*configPath)
	if err != nil {
		log.Fatalf("xmb-agent: failed to load config %s: %v", *configPath, err)
	}
	st, err := loadOrInitState(cfg)
	if err != nil {
		log.Fatalf("xmb-agent: failed to initialize state %s: %v", cfg.StatePath, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	upgrader := NewAgentUpgrader(cfg, config.GetPanelVersion(), func() {
		log.Printf("xmb-agent: restart requested by upgrader")
		cancel()
	})
	if upgrader.Resume() {
		log.Printf("xmb-agent: rolled back to previous binary, exiting for service restart")
		os.Exit(1)
	}

	sup := NewXraySupervisor(cfg, st)
	if err := sup.Bootstrap(ctx); err != nil {
		log.Printf("xmb-agent: initial local xray bootstrap warning: %v", err)
	}
	defer sup.Stop()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		log.Printf("xmb-agent: received %v, shutting down", sig)
		cancel()
	}()

	client := NewAgentClient(cfg, *configPath, sup, upgrader)
	if err := client.Run(ctx); err != nil {
		log.Fatalf("xmb-agent: exited with error: %v", err)
	}
}
