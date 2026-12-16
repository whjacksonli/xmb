package service

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
)

func writeTestSelfSignedCert(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "panel.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		DNSNames:     []string{"panel.example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey: %v", err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

func TestSettingCDNValidation(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	settingSvc := &SettingService{}

	t.Run("cdn mode requires publicBaseURL", func(t *testing.T) {
		all, err := settingSvc.GetAllSetting()
		if err != nil {
			t.Fatalf("GetAllSetting: %v", err)
		}
		all.AgentConnectMode = "cdn"
		all.PublicBaseURL = ""
		if err := all.CheckValid(); err == nil || !strings.Contains(err.Error(), "publicBaseURL") {
			t.Fatalf("expected publicBaseURL error, got %v", err)
		}
	})

	t.Run("publicBaseURL rejects path", func(t *testing.T) {
		all, err := settingSvc.GetAllSetting()
		if err != nil {
			t.Fatalf("GetAllSetting: %v", err)
		}
		all.PublicBaseURL = "https://xmb.example.com/panel"
		if err := all.CheckValid(); err == nil || !strings.Contains(err.Error(), "面板对外地址") {
			t.Fatalf("expected path validation error, got %v", err)
		}
	})

	t.Run("valid cdn settings and agentDirectHost normalize cleanly", func(t *testing.T) {
		all, err := settingSvc.GetAllSetting()
		if err != nil {
			t.Fatalf("GetAllSetting: %v", err)
		}
		all.PublicBaseURL = "https://xmb.example.com/"
		all.AgentConnectMode = "cdn"
		all.AgentDirectHost = "agent.example.com"
		all.TrustCloudflare = true
		if err := all.CheckValid(); err != nil {
			t.Fatalf("CheckValid unexpected err: %v", err)
		}
		if all.PublicBaseURL != "https://xmb.example.com" {
			t.Fatalf("PublicBaseURL = %q, want trimmed", all.PublicBaseURL)
		}
		if err := settingSvc.UpdateAllSetting(all); err != nil {
			t.Fatalf("UpdateAllSetting: %v", err)
		}
		rawDefaults, err := settingSvc.GetDefaultSettings("xmb.example.com")
		if err != nil {
			t.Fatalf("GetDefaultSettings: %v", err)
		}
		defMap := rawDefaults.(map[string]any)
		if defMap["publicBaseURL"] != "https://xmb.example.com" || defMap["agentConnectMode"] != "cdn" || defMap["trustCloudflare"] != true {
			t.Fatalf("unexpected defaults: %+v", defMap)
		}
	})
}

type testAgentEndpointCfg struct {
	webDomain   string
	webPort     int
	webBasePath string
	publicBase  string
	connectMode string
	directHost  string
}

func TestResolveAgentEndpointsAndInstallCommand(t *testing.T) {
	unsetServiceTestEnv(t, "XMB_REPO", "XUI_REPO")
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	certPath, keyPath := writeTestSelfSignedCert(t)
	settingSvc := &SettingService{}
	nodeSvc := &NodeService{}

	configure := func(t *testing.T, fn func(cfg *testAgentEndpointCfg)) {
		t.Helper()
		all, err := settingSvc.GetAllSetting()
		if err != nil {
			t.Fatalf("GetAllSetting: %v", err)
		}
		cfg := testAgentEndpointCfg{
			webDomain:   "xmb.example.com",
			webPort:     20223,
			webBasePath: "/p/",
			connectMode: "direct",
		}
		fn(&cfg)
		all.WebCertFile = certPath
		all.WebKeyFile = keyPath
		all.WebDomain = cfg.webDomain
		all.WebPort = cfg.webPort
		all.WebBasePath = cfg.webBasePath
		all.PublicBaseURL = cfg.publicBase
		all.AgentConnectMode = cfg.connectMode
		all.AgentDirectHost = cfg.directHost
		if err := settingSvc.UpdateAllSetting(all); err != nil {
			t.Fatalf("UpdateAllSetting: %v", err)
		}
	}

	t.Run("direct mode with agentDirectHost and publicBaseURL generates masterKey, insecure-tls and CDN fallback", func(t *testing.T) {
		configure(t, func(c *testAgentEndpointCfg) {
			c.publicBase = "https://xmb.example.com"
			c.directHost = "agent.example.com"
			c.connectMode = "direct"
		})
		prov, err := nodeSvc.CreateAgentNode(NodeFormInput{Name: "n-direct-dual"}, "xmb.example.com", true)
		if err != nil {
			t.Fatalf("CreateAgentNode: %v", err)
		}
		if prov.ConnectMode != "direct" || prov.UsePin || prov.CertSha256 != "" || prov.MasterPublicKey == "" || !prov.InsecureSkipTLSVerify {
			t.Fatalf("unexpected provision mode/key: %+v", prov)
		}
		if _, err := agentproto.DecodeMasterPublicKey(prov.MasterPublicKey); err != nil {
			t.Fatalf("invalid MasterPublicKey %q: %v", prov.MasterPublicKey, err)
		}
		if prov.MasterWsUrl != "wss://agent.example.com:20223/p/xmb-agent/ws" {
			t.Fatalf("MasterWsUrl = %q", prov.MasterWsUrl)
		}
		if len(prov.Fallbacks) != 1 || prov.Fallbacks[0].MasterURL != "wss://xmb.example.com/p/xmb-agent/ws" || prov.Fallbacks[0].CertSha256 != "" || prov.Fallbacks[0].InsecureSkipTLSVerify {
			t.Fatalf("Fallbacks = %+v", prov.Fallbacks)
		}
		if !strings.Contains(prov.InstallCommand, "--master-key '") ||
			!strings.Contains(prov.InstallCommand, "--no-pin") ||
			!strings.Contains(prov.InstallCommand, "--insecure-tls") ||
			!strings.Contains(prov.InstallCommand, "--fallback-master 'wss://xmb.example.com/p/xmb-agent/ws' --fallback-no-pin") {
			t.Fatalf("InstallCommand = %s", prov.InstallCommand)
		}
	})

	t.Run("cdn mode without separate direct host emits --master-key, --no-pin and no broken fallback", func(t *testing.T) {
		configure(t, func(c *testAgentEndpointCfg) {
			c.publicBase = "https://xmb.example.com"
			c.directHost = ""
			c.connectMode = "cdn"
		})
		prov, err := nodeSvc.CreateAgentNode(NodeFormInput{Name: "n-cdn-only"}, "xmb.example.com", true)
		if err != nil {
			t.Fatalf("CreateAgentNode: %v", err)
		}
		if prov.ConnectMode != "cdn" || prov.UsePin || prov.CertSha256 != "" || prov.MasterPublicKey == "" || prov.InsecureSkipTLSVerify {
			t.Fatalf("unexpected cdn provision: %+v", prov)
		}
		if prov.MasterWsUrl != "wss://xmb.example.com/p/xmb-agent/ws" {
			t.Fatalf("MasterWsUrl = %q", prov.MasterWsUrl)
		}
		if len(prov.Fallbacks) != 0 {
			t.Fatalf("expected no fallback when webDomain matches publicBaseURL, got %+v", prov.Fallbacks)
		}
		if !strings.Contains(prov.InstallCommand, "--master-key '") || !strings.Contains(prov.InstallCommand, "--no-pin") || strings.Contains(prov.InstallCommand, " --pin ") || strings.Contains(prov.InstallCommand, "--insecure-tls") {
			t.Fatalf("InstallCommand = %s", prov.InstallCommand)
		}
	})

	t.Run("cdn mode with agentDirectHost includes direct fallback with --fallback-insecure-tls", func(t *testing.T) {
		configure(t, func(c *testAgentEndpointCfg) {
			c.publicBase = "https://xmb.example.com"
			c.directHost = "203.0.113.55"
			c.connectMode = "cdn"
		})
		prov, err := nodeSvc.CreateAgentNode(NodeFormInput{Name: "n-cdn-dual"}, "xmb.example.com", true)
		if err != nil {
			t.Fatalf("CreateAgentNode: %v", err)
		}
		if len(prov.Fallbacks) != 1 || prov.Fallbacks[0].MasterURL != "wss://203.0.113.55:20223/p/xmb-agent/ws" || prov.Fallbacks[0].CertSha256 != "" || !prov.Fallbacks[0].InsecureSkipTLSVerify {
			t.Fatalf("Fallbacks = %+v", prov.Fallbacks)
		}
		if !strings.Contains(prov.InstallCommand, "--master-key '") || !strings.Contains(prov.InstallCommand, "--no-pin") || !strings.Contains(prov.InstallCommand, "--fallback-master 'wss://203.0.113.55:20223/p/xmb-agent/ws' --fallback-no-pin --fallback-insecure-tls") {
			t.Fatalf("InstallCommand = %s", prov.InstallCommand)
		}
	})

	t.Run("master Ed25519 key persists stably across repeated reads", func(t *testing.T) {
		k1, err := settingSvc.GetMasterPublicKey()
		if err != nil {
			t.Fatalf("GetMasterPublicKey(1): %v", err)
		}
		k2, err := settingSvc.GetMasterPublicKey()
		if err != nil {
			t.Fatalf("GetMasterPublicKey(2): %v", err)
		}
		if k1 == "" || k1 != k2 {
			t.Fatalf("master public key not stable: %q vs %q", k1, k2)
		}
		view, err := settingSvc.GetAllSettingView()
		if err != nil {
			t.Fatalf("GetAllSettingView: %v", err)
		}
		if view.MasterPublicKey != k1 {
			t.Fatalf("view.MasterPublicKey = %q, want %q", view.MasterPublicKey, k1)
		}
	})

	t.Run("hello and heartbeat persist activeMasterUrl", func(t *testing.T) {
		prov, err := nodeSvc.CreateAgentNode(NodeFormInput{Name: "n-active-url"}, "xmb.example.com", true)
		if err != nil {
			t.Fatalf("CreateAgentNode: %v", err)
		}
		nodeSvc.HandleAgentHello(context.Background(), prov.Node.Id, "198.51.100.7", 12, agentproto.HelloPayload{
			AgentVersion:    "2.0.8",
			ActiveMasterURL: "wss://xmb.example.com/p/xmb-agent/ws",
		})
		got, err := nodeSvc.GetById(prov.Node.Id)
		if err != nil {
			t.Fatalf("GetById: %v", err)
		}
		if got.ActiveMasterURL != "wss://xmb.example.com/p/xmb-agent/ws" {
			t.Fatalf("ActiveMasterURL after hello = %q", got.ActiveMasterURL)
		}
		nodeSvc.HandleAgentHeartbeat(context.Background(), prov.Node.Id, "198.51.100.7", 10, agentproto.HeartbeatPayload{
			AgentVersion:    "2.0.8",
			ActiveMasterURL: "wss://203.0.113.55:20223/p/xmb-agent/ws",
		})
		got, err = nodeSvc.GetById(prov.Node.Id)
		if err != nil {
			t.Fatalf("GetById: %v", err)
		}
		if got.ActiveMasterURL != "wss://203.0.113.55:20223/p/xmb-agent/ws" {
			t.Fatalf("ActiveMasterURL after heartbeat = %q", got.ActiveMasterURL)
		}
	})

	t.Run("UpdateAgentMasterEndpoints prompts upgrade for <2.0.9 agent when insecureSkipTlsVerify is required", func(t *testing.T) {
		configure(t, func(c *testAgentEndpointCfg) {
			c.publicBase = "https://xmb.example.com"
			c.directHost = "agent-direct.example.com"
			c.connectMode = "direct"
		})
		allSetting, err := settingSvc.GetAllSetting()
		if err != nil {
			t.Fatalf("GetAllSetting: %v", err)
		}
		allSetting.AgentAutoUpgrade = false
		if err := settingSvc.UpdateAllSetting(allSetting); err != nil {
			t.Fatalf("disable auto upgrade for endpoint test: %v", err)
		}

		prov, err := nodeSvc.CreateAgentNode(NodeFormInput{Name: "n-old-208"}, "xmb.example.com", true)
		if err != nil {
			t.Fatalf("CreateAgentNode: %v", err)
		}

		hub := agenthub.NewHub(agenthub.Hooks{
			Authenticate: nodeSvc.AuthenticateAgentToken,
			OnHello:      nodeSvc.HandleAgentHello,
		})
		agenthub.SetGlobal(hub)
		t.Cleanup(func() {
			agenthub.SetGlobal(nil)
			hub.Stop()
		})

		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			n, authErr := hub.Authenticate(tok)
			if authErr != nil {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			conn, upErr := upgrader.Upgrade(w, r, nil)
			if upErr != nil {
				return
			}
			hub.ServeSession(n, conn, "198.51.100.25")
		}))
		t.Cleanup(srv.Close)
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

		var endpointCalls atomic.Int32
		hdr := http.Header{}
		hdr.Set("Authorization", "Bearer "+prov.NodeToken)
		conn, _, dialErr := websocket.DefaultDialer.Dial(wsURL, hdr)
		if dialErr != nil {
			t.Fatalf("dial fake agent: %v", dialErr)
		}
		t.Cleanup(func() { _ = conn.Close() })
		go func() {
			for {
				var env agentproto.Envelope
				if rErr := conn.ReadJSON(&env); rErr != nil {
					return
				}
				if env.Kind == agentproto.KindRequest && env.Method == agentproto.MethodUpdateMasterEndpoints {
					endpointCalls.Add(1)
					var req agentproto.UpdateMasterEndpointsRequest
					_ = json.Unmarshal(env.Payload, &req)
					resBytes, _ := json.Marshal(agentproto.UpdateMasterEndpointsResult{ActiveMasterURL: req.MasterURL})
					_ = conn.WriteJSON(agentproto.Envelope{
						Version: agentproto.ProtocolVersion,
						Kind:    agentproto.KindResponse,
						ID:      env.ID,
						OK:      true,
						Payload: resBytes,
					})
				}
			}
		}()

		deadline := time.Now().Add(3 * time.Second)
		for !hub.IsOnline(prov.Node.Id) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if !hub.IsOnline(prov.Node.Id) {
			t.Fatal("agent did not come online")
		}

		nodeSvc.HandleAgentHello(context.Background(), prov.Node.Id, "198.51.100.25", 10, agentproto.HelloPayload{
			AgentVersion: "2.0.8",
		})

		_, err = nodeSvc.UpdateAgentMasterEndpoints(context.Background(), prov.Node.Id, "xmb.example.com", true)
		if err == nil || !strings.Contains(err.Error(), "2.0.9+") {
			t.Fatalf("expected upgrade-to-2.0.9+ prompt error, got %v", err)
		}
		if endpointCalls.Load() != 0 {
			t.Fatalf("must not invoke update_master_endpoints RPC on <2.0.9 agent, calls=%d", endpointCalls.Load())
		}
		stored, err := nodeSvc.GetById(prov.Node.Id)
		if err != nil {
			t.Fatalf("GetById: %v", err)
		}
		if stored.EndpointSyncState != "upgrade_required" || !strings.Contains(stored.EndpointSyncError, "2.0.9+") {
			t.Fatalf("expected endpoint_sync_state=upgrade_required, got state=%q err=%q", stored.EndpointSyncState, stored.EndpointSyncError)
		}

		nodeSvc.HandleAgentHello(context.Background(), prov.Node.Id, "198.51.100.25", 10, agentproto.HelloPayload{
			AgentVersion: "2.0.9",
		})
		afterHello, err := nodeSvc.GetById(prov.Node.Id)
		if err != nil {
			t.Fatalf("GetById after 2.0.9 hello: %v", err)
		}
		if afterHello.EndpointSyncState != "" || afterHello.EndpointSyncError != "" {
			t.Fatalf("expected upgrade_required cleared on 2.0.9 hello, got state=%q err=%q", afterHello.EndpointSyncState, afterHello.EndpointSyncError)
		}

		updated, err := nodeSvc.UpdateAgentMasterEndpoints(context.Background(), prov.Node.Id, "xmb.example.com", true)
		if err != nil {
			t.Fatalf("UpdateAgentMasterEndpoints on 2.0.9 agent: %v", err)
		}
		if endpointCalls.Load() != 1 || updated.ActiveMasterURL != "wss://agent-direct.example.com:20223/p/xmb-agent/ws" {
			t.Fatalf("expected RPC call=1 and updated ActiveMasterURL, calls=%d url=%q", endpointCalls.Load(), updated.ActiveMasterURL)
		}
	})
}
