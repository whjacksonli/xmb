package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/tcping"
)

const (
	heartbeatInterval        = 10 * time.Second
	trafficInterval          = 5 * time.Second
	probeInterval            = 30 * time.Second
	readDeadlineWait         = 50 * time.Second
	writeDeadlineWait        = 15 * time.Second
	maxAgentFrameSize        = 32 << 20
	primaryFailoverThreshold = 3
)

var (
	primaryRetryInterval   = 10 * time.Minute
	endpointProbeTimeout   = 15 * time.Second
	endpointReconnectDelay = 300 * time.Millisecond
)

type AgentClient struct {
	cfg        *AgentConfig
	configPath string
	supervisor *XraySupervisor
	upgrader   *AgentUpgrader
	hostOS     string

	cfgMu            sync.RWMutex
	activeMasterURL  string
	sessCancelMu     sync.Mutex
	sessCancel       context.CancelFunc
	endpointsUpdated atomic.Bool

	trafficMu     sync.Mutex
	pendingSample *agentproto.TrafficSamplePayload
	lastHadOnline bool
}

func NewAgentClient(cfg *AgentConfig, configPath string, sup *XraySupervisor, upgrader *AgentUpgrader) *AgentClient {
	return &AgentClient{
		cfg:        cfg,
		configPath: configPath,
		supervisor: sup,
		upgrader:   upgrader,
		hostOS:     detectHostOS(),
	}
}

func detectHostOS() string {
	for _, path := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var pretty, id, version string
		for line := range strings.SplitSeq(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				pretty = strings.Trim(v, `"'`)
			} else if v, ok := strings.CutPrefix(line, "ID="); ok {
				id = strings.Trim(v, `"'`)
			} else if v, ok := strings.CutPrefix(line, "VERSION_ID="); ok {
				version = strings.Trim(v, `"'`)
			}
		}
		if pretty != "" {
			return pretty
		}
		if id != "" {
			if version != "" {
				return id + " " + version
			}
			return id
		}
	}
	return runtime.GOOS + "/" + runtime.GOARCH
}

func (c *AgentClient) snapshotEndpoints() []agentproto.MasterEndpoint {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	eps := make([]agentproto.MasterEndpoint, 0, 1+len(c.cfg.Fallbacks))
	eps = append(eps, agentproto.MasterEndpoint{
		MasterURL:             c.cfg.MasterURL,
		CertSha256:            c.cfg.CertSha256,
		InsecureSkipTLSVerify: c.cfg.InsecureSkipTLSVerify,
	})
	eps = append(eps, c.cfg.Fallbacks...)
	return eps
}

func (c *AgentClient) snapshotMasterKey() string {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	return strings.TrimSpace(c.cfg.MasterKey)
}

func (c *AgentClient) currentActiveMasterURL() string {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	if c.activeMasterURL != "" {
		return c.activeMasterURL
	}
	return c.cfg.MasterURL
}

func (c *AgentClient) setActiveMasterURL(raw string) {
	c.cfgMu.Lock()
	c.activeMasterURL = raw
	c.cfgMu.Unlock()
}

func (c *AgentClient) setSessionCancel(fn context.CancelFunc) {
	c.sessCancelMu.Lock()
	c.sessCancel = fn
	c.sessCancelMu.Unlock()
}

func (c *AgentClient) cancelActiveSession() {
	c.sessCancelMu.Lock()
	fn := c.sessCancel
	c.sessCancelMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (c *AgentClient) Run(ctx context.Context) error {
	endpointIdx := 0
	consecutiveFails := 0
	attempt := 0
	for {
		if ctx.Err() != nil {
			return nil
		}
		eps := c.snapshotEndpoints()
		if len(eps) == 0 {
			return errors.New("no master endpoints configured")
		}
		if endpointIdx >= len(eps) {
			endpointIdx = 0
		}
		ep := eps[endpointIdx]
		isFallback := endpointIdx > 0

		connected, switchToPrimary, err := c.connectAndServeEndpoint(ctx, ep, isFallback)
		if ctx.Err() != nil {
			return nil
		}
		if c.endpointsUpdated.Swap(false) {
			endpointIdx = 0
			consecutiveFails = 0
			attempt = 0
			continue
		}
		if switchToPrimary {
			log.Printf("xmb-agent: primary master reachable again, switching back to primary endpoint")
			endpointIdx = 0
			consecutiveFails = 0
			attempt = 0
			continue
		}
		if err != nil {
			log.Printf("xmb-agent: session disconnected (%s): %v", ep.MasterURL, err)
		}
		if connected {
			consecutiveFails = 0
			attempt = 0
		} else {
			consecutiveFails++
			if len(eps) > 1 && consecutiveFails >= primaryFailoverThreshold {
				endpointIdx = (endpointIdx + 1) % len(eps)
				consecutiveFails = 0
				attempt = 0
				log.Printf("xmb-agent: failed %d times on %s, switching to %s", primaryFailoverThreshold, ep.MasterURL, eps[endpointIdx].MasterURL)
				continue
			}
		}

		backoff := computeBackoff(attempt)
		attempt++
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func (c *AgentClient) performClientHandshake(conn *websocket.Conn, masterKey string) (*agentproto.E2ECipher, error) {
	masterPub, err := agentproto.DecodeMasterPublicKey(masterKey)
	if err != nil {
		return nil, err
	}
	tokenHash := agentproto.HashToken(c.cfg.NodeToken)
	hs, initPayload, err := agentproto.NewClientHandshake(masterPub, tokenHash)
	if err != nil {
		return nil, err
	}
	initWire, err := agentproto.MarshalEnvelope(agentproto.KindAuthInit, "hs", "", true, "", initPayload)
	if err != nil {
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeDeadlineWait))
	if err := conn.WriteMessage(websocket.TextMessage, initWire); err != nil {
		return nil, err
	}
	conn.SetReadLimit(maxAgentFrameSize)
	_ = conn.SetReadDeadline(time.Now().Add(writeDeadlineWait))
	_, respRaw, err := conn.ReadMessage()
	if err != nil {
		return nil, err
	}
	var env agentproto.Envelope
	if err := json.Unmarshal(respRaw, &env); err != nil {
		return nil, fmt.Errorf("invalid auth_resp envelope: %w", err)
	}
	if env.Kind != agentproto.KindAuthResp || !env.OK {
		if env.Error != "" {
			return nil, errors.New(env.Error)
		}
		return nil, fmt.Errorf("unexpected handshake response kind=%q", env.Kind)
	}
	var respPayload agentproto.AuthRespPayload
	if err := json.Unmarshal(env.Payload, &respPayload); err != nil {
		return nil, fmt.Errorf("invalid auth_resp payload: %w", err)
	}
	return hs.Finish(respPayload)
}

func (c *AgentClient) connectAndServeEndpoint(ctx context.Context, ep agentproto.MasterEndpoint, isFallback bool) (connected bool, switchToPrimary bool, err error) {
	masterKey := c.snapshotMasterKey()
	tlsCfg, err := agentproto.BuildMasterTLSConfigWithOptions(ep.CertSha256, ep.InsecureSkipTLSVerify, masterKey != "")
	if err != nil {
		return false, false, err
	}
	dialer := websocket.Dialer{
		HandshakeTimeout:  15 * time.Second,
		ReadBufferSize:    65536,
		WriteBufferSize:   65536,
		EnableCompression: true,
		TLSClientConfig:   tlsCfg,
	}

	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+strings.TrimSpace(c.cfg.NodeToken))
	headers.Set("User-Agent", "xmb-agent/"+config.GetPanelVersion())
	if masterKey != "" {
		headers.Set("X-XMB-E2E", "1")
	}

	dialCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	conn, resp, err := dialer.DialContext(dialCtx, ep.MasterURL, headers)
	cancel()
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return false, false, err
	}

	var ciph *agentproto.E2ECipher
	if masterKey != "" {
		ciph, err = c.performClientHandshake(conn, masterKey)
		if err != nil {
			_ = conn.Close()
			return false, false, fmt.Errorf("master identity handshake failed: %w", err)
		}
	}

	c.setActiveMasterURL(ep.MasterURL)
	if ciph != nil {
		log.Printf("xmb-agent: connected to master %s (E2E encrypted)", ep.MasterURL)
	} else {
		log.Printf("xmb-agent: connected to master %s", ep.MasterURL)
	}

	var writeMu sync.Mutex
	writeFrame := func(data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(writeDeadlineWait))
		if ciph != nil {
			sealed, sErr := ciph.Seal(data)
			if sErr != nil {
				return sErr
			}
			return conn.WriteMessage(websocket.BinaryMessage, sealed)
		}
		return conn.WriteMessage(websocket.TextMessage, data)
	}

	conn.SetReadLimit(maxAgentFrameSize)
	_ = conn.SetReadDeadline(time.Now().Add(readDeadlineWait))
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(readDeadlineWait))
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(writeDeadlineWait))
	})
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(readDeadlineWait))
		return nil
	})

	sessCtx, sessCancel := context.WithCancel(ctx)
	c.setSessionCancel(sessCancel)
	defer func() {
		c.setSessionCancel(nil)
		sessCancel()
		writeMu.Lock()
		_ = conn.Close()
		writeMu.Unlock()
	}()

	go func() {
		<-sessCtx.Done()
		writeMu.Lock()
		_ = conn.Close()
		writeMu.Unlock()
	}()

	if err := c.sendHello(writeFrame); err != nil {
		return false, false, err
	}
	connected = true
	_ = c.flushPendingTraffic(writeFrame)

	var wantPrimary atomic.Bool
	if isFallback {
		go c.primaryProbeLoop(sessCtx, ep, func() {
			wantPrimary.Store(true)
			sessCancel()
		})
	}

	go c.watchSessionStable(sessCtx)
	go c.heartbeatLoop(sessCtx, writeFrame)
	go c.trafficLoop(sessCtx, writeFrame)
	go c.probeLoop(sessCtx, writeFrame)

	for {
		msgType, raw, err := conn.ReadMessage()
		if err != nil {
			return connected, wantPrimary.Load(), err
		}
		_ = conn.SetReadDeadline(time.Now().Add(readDeadlineWait))

		if ciph != nil {
			if msgType != websocket.BinaryMessage {
				return connected, wantPrimary.Load(), errors.New("unexpected plaintext frame on encrypted session")
			}
			plain, decErr := ciph.Open(raw)
			if decErr != nil {
				return connected, wantPrimary.Load(), fmt.Errorf("frame decryption failed: %w", decErr)
			}
			raw = plain
		}

		var env agentproto.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		switch env.Kind {
		case agentproto.KindRequest:
			go c.handleRPC(env, writeFrame)
		case agentproto.KindTrafficAck:
			var ack agentproto.TrafficAckPayload
			if json.Unmarshal(env.Payload, &ack) == nil && ack.SampleUUID != "" {
				c.ackTrafficSample(ack.SampleUUID)
			}
		}
	}
}

func (c *AgentClient) primaryProbeLoop(ctx context.Context, current agentproto.MasterEndpoint, onPrimaryReady func()) {
	ticker := time.NewTicker(primaryRetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			eps := c.snapshotEndpoints()
			if len(eps) == 0 {
				continue
			}
			primary := eps[0]
			if primary.MasterURL == current.MasterURL &&
				primary.CertSha256 == current.CertSha256 &&
				primary.InsecureSkipTLSVerify == current.InsecureSkipTLSVerify {
				continue
			}
			probeCtx, cancel := context.WithTimeout(ctx, endpointProbeTimeout)
			err := c.probeMasterEndpoint(probeCtx, primary, c.snapshotMasterKey())
			cancel()
			if err == nil {
				onPrimaryReady()
				return
			}
		}
	}
}

func wsURLToHTTPURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "wss":
		u.Scheme = "https"
	case "ws":
		u.Scheme = "http"
	default:
		return "", fmt.Errorf("masterUrl must use wss:// or ws://, got %q", raw)
	}
	if u.Host == "" {
		return "", fmt.Errorf("masterUrl missing host: %q", raw)
	}
	return u.String(), nil
}

func (c *AgentClient) probeMasterEndpoint(ctx context.Context, ep agentproto.MasterEndpoint, masterKey string) error {
	trimmedKey := strings.TrimSpace(masterKey)
	if trimmedKey != "" {
		tlsCfg, err := agentproto.BuildMasterTLSConfigWithOptions(ep.CertSha256, ep.InsecureSkipTLSVerify, true)
		if err != nil {
			return err
		}
		dialer := websocket.Dialer{
			HandshakeTimeout:  endpointProbeTimeout,
			ReadBufferSize:    16384,
			WriteBufferSize:   16384,
			EnableCompression: true,
			TLSClientConfig:   tlsCfg,
		}
		headers := http.Header{}
		headers.Set("Authorization", "Bearer "+strings.TrimSpace(c.cfg.NodeToken))
		headers.Set("User-Agent", "xmb-agent/"+config.GetPanelVersion())
		headers.Set("X-XMB-Agent-Probe", "1")
		headers.Set("X-XMB-E2E", "1")
		conn, resp, err := dialer.DialContext(ctx, ep.MasterURL, headers)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if err != nil {
			return err
		}
		defer conn.Close()
		if _, err := c.performClientHandshake(conn, trimmedKey); err != nil {
			return err
		}
		return nil
	}

	httpURL, err := wsURLToHTTPURL(ep.MasterURL)
	if err != nil {
		return err
	}
	tlsCfg, err := agentproto.BuildMasterTLSConfigWithOptions(ep.CertSha256, ep.InsecureSkipTLSVerify, false)
	if err != nil {
		return err
	}
	transport := &http.Transport{
		TLSClientConfig:     tlsCfg,
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true,
	}
	defer transport.CloseIdleConnections()

	httpClient := &http.Client{
		Transport: transport,
		Timeout:   endpointProbeTimeout,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, httpURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(c.cfg.NodeToken))
	req.Header.Set("User-Agent", "xmb-agent/"+config.GetPanelVersion())
	req.Header.Set("X-XMB-Agent-Probe", "1")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK {
		return nil
	}
	return fmt.Errorf("probe %s returned HTTP %d", ep.MasterURL, resp.StatusCode)
}

func (c *AgentClient) updateMasterEndpoints(req agentproto.UpdateMasterEndpointsRequest) (*agentproto.UpdateMasterEndpointsResult, error) {
	primaryURL := strings.TrimSpace(req.MasterURL)
	primaryPin := strings.TrimSpace(req.CertSha256)
	nextMasterKey := strings.TrimSpace(req.MasterKey)
	if primaryURL == "" {
		return nil, errors.New("masterUrl is required")
	}
	if _, err := wsURLToHTTPURL(primaryURL); err != nil {
		return nil, err
	}
	hasMasterKey := nextMasterKey != ""
	if hasMasterKey {
		if _, err := agentproto.DecodeMasterPublicKey(nextMasterKey); err != nil {
			return nil, fmt.Errorf("invalid masterKey: %w", err)
		}
	}
	if _, err := agentproto.BuildMasterTLSConfigWithOptions(primaryPin, req.InsecureSkipTLSVerify, hasMasterKey); err != nil {
		return nil, fmt.Errorf("invalid TLS config: %w", err)
	}

	cleanFallbacks := make([]agentproto.MasterEndpoint, 0, len(req.Fallbacks))
	for _, fb := range req.Fallbacks {
		fbURL := strings.TrimSpace(fb.MasterURL)
		if fbURL == "" {
			continue
		}
		if _, err := wsURLToHTTPURL(fbURL); err != nil {
			return nil, fmt.Errorf("invalid fallback %q: %w", fbURL, err)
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

	probeCtx, cancel := context.WithTimeout(context.Background(), endpointProbeTimeout)
	defer cancel()
	if err := c.probeMasterEndpoint(probeCtx, agentproto.MasterEndpoint{
		MasterURL:             primaryURL,
		CertSha256:            primaryPin,
		InsecureSkipTLSVerify: req.InsecureSkipTLSVerify,
	}, nextMasterKey); err != nil {
		return nil, fmt.Errorf("新接入地址试连失败（已保留旧配置）: %w", err)
	}

	c.cfgMu.Lock()
	nextCfg := *c.cfg
	nextCfg.MasterURL = primaryURL
	nextCfg.MasterKey = nextMasterKey
	nextCfg.CertSha256 = primaryPin
	nextCfg.InsecureSkipTLSVerify = req.InsecureSkipTLSVerify
	nextCfg.Fallbacks = cleanFallbacks
	if c.configPath != "" {
		if err := atomicWriteJSON(c.configPath, nextCfg, 0o600); err != nil {
			c.cfgMu.Unlock()
			return nil, fmt.Errorf("failed to persist agent.json: %w", err)
		}
	}
	c.cfg.MasterURL = primaryURL
	c.cfg.MasterKey = nextMasterKey
	c.cfg.CertSha256 = primaryPin
	c.cfg.InsecureSkipTLSVerify = req.InsecureSkipTLSVerify
	c.cfg.Fallbacks = cleanFallbacks
	c.cfgMu.Unlock()

	c.endpointsUpdated.Store(true)
	go func() {
		time.Sleep(endpointReconnectDelay)
		c.cancelActiveSession()
	}()

	return &agentproto.UpdateMasterEndpointsResult{
		ActiveMasterURL: primaryURL,
		Reconnecting:    true,
	}, nil
}

func (c *AgentClient) watchSessionStable(ctx context.Context) {
	if c.upgrader == nil {
		return
	}
	timer := time.NewTimer(agentUpgradeStableSession)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
		c.upgrader.MarkSessionStable()
	}
}

func (c *AgentClient) upgradeError() string {
	if c.upgrader == nil {
		return ""
	}
	return c.upgrader.LastError()
}

func (c *AgentClient) sendHello(writeFrame func([]byte) error) error {
	guid, rev, xrayVer, xrayState, xrayErr, tags := c.supervisor.SnapshotStatus()
	fwBackend, fwHash, sshPort := c.supervisor.FirewallBackendAndHash()
	hello := agentproto.HelloPayload{
		NodeGuid:        guid,
		AgentVersion:    config.GetPanelVersion(),
		XrayVersion:     xrayVer,
		XrayState:       xrayState,
		XrayError:       xrayErr,
		AppliedRev:      rev,
		InboundTags:     tags,
		OS:              c.hostOS,
		FirewallBackend: fwBackend,
		FirewallHash:    fwHash,
		SSHPort:         sshPort,
		UpgradeError:    c.upgradeError(),
		ActiveMasterURL: c.currentActiveMasterURL(),
	}
	wire, err := agentproto.MarshalEnvelope(agentproto.KindHello, "", "", true, "", hello)
	if err != nil {
		return err
	}
	return writeFrame(wire)
}

func (c *AgentClient) heartbeatLoop(ctx context.Context, writeFrame func([]byte) error) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			guid, rev, xrayVer, xrayState, xrayErr, tags := c.supervisor.SnapshotStatus()
			fwBackend, fwHash, sshPort := c.supervisor.FirewallBackendAndHash()
			hb := agentproto.HeartbeatPayload{
				NodeGuid:        guid,
				AgentVersion:    config.GetPanelVersion(),
				XrayVersion:     xrayVer,
				XrayState:       xrayState,
				XrayError:       xrayErr,
				AppliedRev:      rev,
				InboundTags:     tags,
				OS:              c.hostOS,
				FirewallBackend: fwBackend,
				FirewallHash:    fwHash,
				SSHPort:         sshPort,
				ActiveMasterURL: c.currentActiveMasterURL(),
			}
			wire, err := agentproto.MarshalEnvelope(agentproto.KindHeartbeat, "", "", true, "", hb)
			if err != nil {
				continue
			}
			if err := writeFrame(wire); err != nil {
				return
			}
		}
	}
}

func (c *AgentClient) handleRPC(env agentproto.Envelope, writeFrame func([]byte) error) {
	payload, err := c.dispatchMethod(env.Method, env.Payload)
	errMsg := ""
	ok := true
	if err != nil {
		ok = false
		errMsg = err.Error()
	}
	resp, mErr := agentproto.MarshalEnvelope(agentproto.KindResponse, env.ID, env.Method, ok, errMsg, payload)
	if mErr != nil {
		return
	}
	_ = writeFrame(resp)
}

func (c *AgentClient) dispatchMethod(method string, raw json.RawMessage) (any, error) {
	switch method {
	case agentproto.MethodSyncConfig:
		var req agentproto.SyncConfigRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return c.supervisor.ApplySyncConfig(req)
	case agentproto.MethodAddInbound:
		var req agentproto.InboundMutationRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		rev, err := c.supervisor.AddInbound(req)
		return agentproto.MutationResult{AppliedRev: rev}, err
	case agentproto.MethodDelInbound:
		var req agentproto.DelInboundRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		rev, err := c.supervisor.DelInbound(req)
		return agentproto.MutationResult{AppliedRev: rev}, err
	case agentproto.MethodUpdateInbound:
		var req agentproto.UpdateInboundRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		rev, err := c.supervisor.UpdateInbound(req)
		return agentproto.MutationResult{AppliedRev: rev}, err
	case agentproto.MethodAddUser:
		var req agentproto.AddUserRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		rev, err := c.supervisor.AddUser(req)
		return agentproto.MutationResult{AppliedRev: rev}, err
	case agentproto.MethodRemoveUser:
		var req agentproto.RemoveUserRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		rev, err := c.supervisor.RemoveUser(req)
		return agentproto.MutationResult{AppliedRev: rev}, err
	case agentproto.MethodUpdateUser:
		var req agentproto.UpdateUserRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		rev, err := c.supervisor.UpdateUser(req)
		return agentproto.MutationResult{AppliedRev: rev}, err
	case agentproto.MethodDropUsers:
		var req agentproto.DropUsersRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		rev, err := c.supervisor.DropUsers(req)
		return agentproto.MutationResult{AppliedRev: rev}, err
	case agentproto.MethodKickUsers:
		var req agentproto.KickUsersRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return struct{}{}, c.supervisor.KickUsers(req)
	case agentproto.MethodUpgradeXray:
		var req agentproto.UpgradeXrayRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return c.supervisor.UpgradeXray(req)
	case agentproto.MethodUpgradeAgent:
		if c.upgrader == nil {
			return nil, errors.New("agent self-upgrade is not available")
		}
		var req agentproto.UpgradeAgentRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return c.upgrader.Upgrade(context.Background(), req)
	case agentproto.MethodRestartXray:
		rev, err := c.supervisor.RestartXray()
		return agentproto.MutationResult{AppliedRev: rev}, err
	case agentproto.MethodListTags:
		_, rev, _, _, _, tags := c.supervisor.SnapshotStatus()
		return agentproto.ListTagsResult{Tags: tags, AppliedRev: rev}, nil
	case agentproto.MethodTestConfig:
		var req agentproto.TestConfigRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return c.supervisor.TestConfig(req)
	case agentproto.MethodTestOutbound:
		var req agentproto.TestOutboundRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return c.supervisor.TestOutbound(req)
	case agentproto.MethodScanReality:
		var req agentproto.ScanRealityRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
		}
		return c.supervisor.ScanReality(req)
	case agentproto.MethodTailLog:
		var req agentproto.TailLogRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
		}
		return c.supervisor.TailLog(req)
	case agentproto.MethodGetFirewall:
		return c.supervisor.GetFirewall()
	case agentproto.MethodApplyFirewall:
		var req agentproto.ApplyFirewallRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return c.supervisor.ApplyFirewall(req)
	case agentproto.MethodConfirmFirewall:
		var req agentproto.ConfirmFirewallRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
		}
		return c.supervisor.ConfirmFirewall(req)
	case agentproto.MethodRollbackFirewall:
		return c.supervisor.RollbackFirewall()
	case agentproto.MethodUpdateMasterEndpoints:
		var req agentproto.UpdateMasterEndpointsRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return c.updateMasterEndpoints(req)
	default:
		return nil, errors.New("unsupported method: " + method)
	}
}

func (c *AgentClient) ackTrafficSample(sampleUUID string) {
	c.trafficMu.Lock()
	if c.pendingSample != nil && c.pendingSample.SampleUUID == sampleUUID {
		c.pendingSample = nil
	}
	c.trafficMu.Unlock()
}

func (c *AgentClient) flushPendingTraffic(writeFrame func([]byte) error) error {
	c.trafficMu.Lock()
	pending := c.pendingSample
	c.trafficMu.Unlock()
	if pending == nil {
		return nil
	}
	wire, err := agentproto.MarshalEnvelope(agentproto.KindTraffic, "", "", true, "", pending)
	if err != nil {
		return err
	}
	return writeFrame(wire)
}

func (c *AgentClient) trafficLoop(ctx context.Context, writeFrame func([]byte) error) {
	ticker := time.NewTicker(trafficInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := c.pollAndSendTraffic(writeFrame); err != nil {
				return
			}
		}
	}
}

func (c *AgentClient) pollAndSendTraffic(writeFrame func([]byte) error) error {
	c.trafficMu.Lock()
	pending := c.pendingSample
	c.trafficMu.Unlock()

	if pending != nil {
		wire, err := agentproto.MarshalEnvelope(agentproto.KindTraffic, "", "", true, "", pending)
		if err != nil {
			return nil
		}
		return writeFrame(wire)
	}

	traffics, clients, online, guid, running, err := c.supervisor.CollectTrafficSample()
	if err != nil || !running {
		return nil
	}

	hasDelta := len(traffics) > 0 || len(clients) > 0
	hasOnline := len(online) > 0

	c.trafficMu.Lock()
	wasOnline := c.lastHadOnline
	c.lastHadOnline = hasOnline
	var sample *agentproto.TrafficSamplePayload
	if hasDelta {
		sample = &agentproto.TrafficSamplePayload{
			SampleUUID:     uuid.NewString(),
			NodeGuid:       guid,
			Traffics:       traffics,
			ClientTraffics: clients,
			OnlineUsers:    online,
		}
		c.pendingSample = sample
	} else if hasOnline || wasOnline {
		sample = &agentproto.TrafficSamplePayload{
			NodeGuid:    guid,
			OnlineUsers: online,
		}
	}
	c.trafficMu.Unlock()

	if sample == nil {
		return nil
	}
	wire, mErr := agentproto.MarshalEnvelope(agentproto.KindTraffic, "", "", true, "", sample)
	if mErr != nil {
		return nil
	}
	return writeFrame(wire)
}

func (c *AgentClient) probeLoop(ctx context.Context, writeFrame func([]byte) error) {
	ticker := time.NewTicker(probeInterval)
	defer ticker.Stop()

	wakeCh := c.supervisor.ProbeWake()
	runOnce := func() error {
		targets := c.supervisor.ProbeTargets()
		if len(targets) == 0 {
			return nil
		}
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		results := tcping.ProbeBatch(probeCtx, targets, tcping.DefaultDialTimeout)
		cancel()
		if ctx.Err() != nil || len(results) == 0 {
			return nil
		}
		wire, err := agentproto.MarshalEnvelope(agentproto.KindProbe, "", "", true, "", results)
		if err != nil {
			return nil
		}
		return writeFrame(wire)
	}

	if len(c.supervisor.ProbeTargets()) > 0 {
		if err := runOnce(); err != nil {
			return
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-wakeCh:
			if err := runOnce(); err != nil {
				return
			}
		case <-ticker.C:
			if err := runOnce(); err != nil {
				return
			}
		}
	}
}

func computeBackoff(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt > 5 {
		attempt = 5
	}
	base := time.Second << attempt
	if base > 30*time.Second {
		base = 30 * time.Second
	}
	var b [2]byte
	_, _ = rand.Read(b[:])
	jitter := time.Duration(binary.LittleEndian.Uint16(b[:])%1000) * time.Millisecond
	return base + jitter
}
