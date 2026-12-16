package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
)

func TestLoadAgentConfigFallbacks(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent.json")
	raw := `{
		"masterUrl": "wss://primary.example.com/xmb-agent/ws",
		"nodeToken": "xmbt_test_token",
		"certSha256": "",
		"fallbacks": [
			{"masterUrl": "wss://backup.example.com:20223/xmb-agent/ws", "certSha256": ""}
		]
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write agent.json: %v", err)
	}
	cfg, err := loadAgentConfig(cfgPath)
	if err != nil {
		t.Fatalf("loadAgentConfig: %v", err)
	}
	if len(cfg.Fallbacks) != 1 || cfg.Fallbacks[0].MasterURL != "wss://backup.example.com:20223/xmb-agent/ws" {
		t.Fatalf("unexpected fallbacks: %+v", cfg.Fallbacks)
	}
}

func TestUpdateMasterEndpointsProbesBeforePersisting(t *testing.T) {
	probeHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer xmbt_secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-XMB-Agent-Probe") == "1" {
			probeHits++
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer badSrv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent.json")
	initialCfg := &AgentConfig{
		MasterURL: "ws://old.example.com:2053/xmb-agent/ws",
		NodeToken: "xmbt_secret",
	}
	if err := atomicWriteJSON(cfgPath, initialCfg, 0o600); err != nil {
		t.Fatalf("atomicWriteJSON: %v", err)
	}
	client := NewAgentClient(initialCfg, cfgPath, nil, nil)

	t.Run("failed probe preserves existing agent.json", func(t *testing.T) {
		badWS := "ws" + strings.TrimPrefix(badSrv.URL, "http") + "/xmb-agent/ws"
		_, err := client.updateMasterEndpoints(agentproto.UpdateMasterEndpointsRequest{
			MasterURL: badWS,
		})
		if err == nil {
			t.Fatalf("expected error on 403 probe")
		}
		raw, rErr := os.ReadFile(cfgPath)
		if rErr != nil {
			t.Fatalf("ReadFile: %v", rErr)
		}
		var persisted AgentConfig
		if uErr := json.Unmarshal(raw, &persisted); uErr != nil {
			t.Fatalf("Unmarshal: %v", uErr)
		}
		if persisted.MasterURL != "ws://old.example.com:2053/xmb-agent/ws" {
			t.Fatalf("agent.json was overwritten on failed probe: %+v", persisted)
		}
	})

	t.Run("successful probe persists primary and fallbacks", func(t *testing.T) {
		goodWS := "ws" + strings.TrimPrefix(srv.URL, "http") + "/xmb-agent/ws"
		res, err := client.updateMasterEndpoints(agentproto.UpdateMasterEndpointsRequest{
			MasterURL:  goodWS,
			CertSha256: "",
			Fallbacks: []agentproto.MasterEndpoint{
				{MasterURL: "ws://backup.example.com:2053/xmb-agent/ws"},
			},
		})
		if err != nil {
			t.Fatalf("updateMasterEndpoints: %v", err)
		}
		if res.ActiveMasterURL != goodWS || !res.Reconnecting {
			t.Fatalf("unexpected result: %+v", res)
		}
		if probeHits != 1 {
			t.Fatalf("probeHits = %d, want 1", probeHits)
		}
		raw, rErr := os.ReadFile(cfgPath)
		if rErr != nil {
			t.Fatalf("ReadFile: %v", rErr)
		}
		var persisted AgentConfig
		if uErr := json.Unmarshal(raw, &persisted); uErr != nil {
			t.Fatalf("Unmarshal: %v", uErr)
		}
		if persisted.MasterURL != goodWS || len(persisted.Fallbacks) != 1 {
			t.Fatalf("unexpected persisted config: %+v", persisted)
		}
		eps := client.snapshotEndpoints()
		if len(eps) != 2 || eps[0].MasterURL != goodWS {
			t.Fatalf("unexpected in-memory endpoints: %+v", eps)
		}
	})

	t.Run("probeMasterEndpoint honors context and auth", func(t *testing.T) {
		goodWS := "ws" + strings.TrimPrefix(srv.URL, "http") + "/xmb-agent/ws"
		if err := client.probeMasterEndpoint(context.Background(), agentproto.MasterEndpoint{MasterURL: goodWS}, ""); err != nil {
			t.Fatalf("probeMasterEndpoint: %v", err)
		}
	})
}

func TestLoadAgentConfigMasterKeyAndInsecureTLS(t *testing.T) {
	pub, _, err := agentproto.GenerateMasterKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	pubStr := agentproto.EncodeMasterPublicKey(pub)

	t.Run("rejects insecureSkipTlsVerify without masterKey", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "agent.json")
		raw := `{"masterUrl":"wss://agent.example.com:20223/xmb-agent/ws","nodeToken":"xmbt_tok","insecureSkipTlsVerify":true}`
		if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadAgentConfig(cfgPath); err == nil {
			t.Fatal("expected error when insecureSkipTlsVerify is true without masterKey")
		}
	})

	t.Run("accepts masterKey with insecureSkipTlsVerify on primary and fallback", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "agent.json")
		raw := `{
			"masterUrl":"wss://agent.example.com:20223/xmb-agent/ws",
			"nodeToken":"xmbt_tok",
			"masterKey":"` + pubStr + `",
			"insecureSkipTlsVerify":true,
			"fallbacks":[{"masterUrl":"wss://cdn.example.com/xmb-agent/ws","insecureSkipTlsVerify":false}]
		}`
		if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadAgentConfig(cfgPath)
		if err != nil {
			t.Fatalf("loadAgentConfig: %v", err)
		}
		if cfg.MasterKey != pubStr || !cfg.InsecureSkipTLSVerify || len(cfg.Fallbacks) != 1 {
			t.Fatalf("unexpected loaded config: %+v", cfg)
		}
	})
}

func TestUpdateMasterEndpointsE2EProbeVerification(t *testing.T) {
	pub, priv, err := agentproto.GenerateMasterKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	wrongPub, _, err := agentproto.GenerateMasterKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	token := "xmbt_e2e_probe_secret"
	tokenHash := agentproto.HashToken(token)

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	e2eSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-XMB-Agent-Probe") != "1" || r.Header.Get("X-XMB-E2E") != "1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		conn, upErr := upgrader.Upgrade(w, r, nil)
		if upErr != nil {
			return
		}
		defer conn.Close()
		_, raw, rErr := conn.ReadMessage()
		if rErr != nil {
			return
		}
		var env agentproto.Envelope
		if json.Unmarshal(raw, &env) != nil || env.Kind != agentproto.KindAuthInit {
			return
		}
		var initPayload agentproto.AuthInitPayload
		if json.Unmarshal(env.Payload, &initPayload) != nil {
			return
		}
		respPayload, _, hsErr := agentproto.CompleteServerHandshake(priv, tokenHash, initPayload)
		if hsErr != nil {
			return
		}
		wire, _ := agentproto.MarshalEnvelope(agentproto.KindAuthResp, env.ID, "", true, "", respPayload)
		_ = conn.WriteMessage(websocket.TextMessage, wire)
	}))
	defer e2eSrv.Close()

	cfgPath := filepath.Join(t.TempDir(), "agent.json")
	initialCfg := &AgentConfig{
		MasterURL: "ws://old.example.com:2053/xmb-agent/ws",
		NodeToken: token,
	}
	if err := atomicWriteJSON(cfgPath, initialCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	client := NewAgentClient(initialCfg, cfgPath, nil, nil)
	wsURL := "ws" + strings.TrimPrefix(e2eSrv.URL, "http") + "/xmb-agent/ws"

	t.Run("wrong masterKey rejects endpoint update and keeps old config", func(t *testing.T) {
		_, err := client.updateMasterEndpoints(agentproto.UpdateMasterEndpointsRequest{
			MasterURL: wsURL,
			MasterKey: agentproto.EncodeMasterPublicKey(wrongPub),
		})
		if err == nil {
			t.Fatal("expected E2E probe to fail with wrong masterKey")
		}
		raw, _ := os.ReadFile(cfgPath)
		var persisted AgentConfig
		_ = json.Unmarshal(raw, &persisted)
		if persisted.MasterURL != "ws://old.example.com:2053/xmb-agent/ws" {
			t.Fatalf("config overwritten on wrong masterKey: %+v", persisted)
		}
	})

	t.Run("valid masterKey verifies handshake and persists masterKey and insecure flag", func(t *testing.T) {
		pubStr := agentproto.EncodeMasterPublicKey(pub)
		res, err := client.updateMasterEndpoints(agentproto.UpdateMasterEndpointsRequest{
			MasterURL:             wsURL,
			MasterKey:             pubStr,
			InsecureSkipTLSVerify: true,
		})
		if err != nil {
			t.Fatalf("updateMasterEndpoints: %v", err)
		}
		if res.ActiveMasterURL != wsURL || !res.Reconnecting {
			t.Fatalf("unexpected res: %+v", res)
		}
		raw, _ := os.ReadFile(cfgPath)
		var persisted AgentConfig
		_ = json.Unmarshal(raw, &persisted)
		if persisted.MasterKey != pubStr || !persisted.InsecureSkipTLSVerify || persisted.CertSha256 != "" {
			t.Fatalf("unexpected persisted E2E config: %+v", persisted)
		}
	})
}
