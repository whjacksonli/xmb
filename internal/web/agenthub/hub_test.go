package agenthub

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func TestHubSessionLifecycleAndRPC(t *testing.T) {
	plain, _, hash, err := agentproto.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}

	helloCh := make(chan agentproto.HelloPayload, 1)
	trafficCh := make(chan agentproto.TrafficSamplePayload, 1)
	offlineCh := make(chan int, 1)
	var syncCalled atomic.Int32

	var hub *Hub
	hub = NewHub(Hooks{
		Authenticate: func(tok string) (*model.Node, error) {
			if !agentproto.MatchTokenHash(tok, hash) {
				return nil, errors.New("bad token")
			}
			return &model.Node{Id: 7, Name: "hk-1", Enable: true, Mode: "agent"}, nil
		},
		OnHello: func(_ context.Context, nodeID int, _ string, _ int, hello agentproto.HelloPayload) {
			if nodeID == 7 {
				helloCh <- hello
				hub.TriggerSync(nodeID)
			}
		},
		OnTraffic: func(_ context.Context, nodeID int, sample agentproto.TrafficSamplePayload) error {
			if nodeID == 7 {
				trafficCh <- sample
			}
			return nil
		},
		OnOffline: func(nodeID int, _ string) {
			offlineCh <- nodeID
		},
		SyncNode: func(_ context.Context, nodeID int) error {
			if nodeID == 7 {
				syncCalled.Add(1)
			}
			return nil
		},
	})
	t.Cleanup(func() { hub.Stop() })

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		node, authErr := hub.Authenticate(tok)
		if authErr != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, upErr := upgrader.Upgrade(w, r, nil)
		if upErr != nil {
			return
		}
		hub.ServeSession(node, conn, "198.51.100.9")
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+plain)
	agentConn, _, err := websocket.DefaultDialer.Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	var agentWriteMu sync.Mutex
	writeAgent := func(data []byte) error {
		agentWriteMu.Lock()
		defer agentWriteMu.Unlock()
		return agentConn.WriteMessage(websocket.TextMessage, data)
	}

	helloWire, err := agentproto.MarshalEnvelope(agentproto.KindHello, "", "", true, "", agentproto.HelloPayload{
		NodeGuid:     "guid-hk-1",
		AgentVersion: "3.6.6",
		XrayVersion:  "26.10.31",
		XrayState:    "running",
		AppliedRev:   2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAgent(helloWire); err != nil {
		t.Fatal(err)
	}

	agentDone := make(chan struct{})
	ackCh := make(chan string, 1)
	go func() {
		defer close(agentDone)
		for {
			_, raw, rErr := agentConn.ReadMessage()
			if rErr != nil {
				return
			}
			var env agentproto.Envelope
			if json.Unmarshal(raw, &env) != nil {
				continue
			}
			if env.Kind == agentproto.KindRequest && env.Method == agentproto.MethodListTags {
				resp, _ := agentproto.MarshalEnvelope(agentproto.KindResponse, env.ID, env.Method, true, "", agentproto.ListTagsResult{
					Tags:       []string{"n7-in-443-tcp"},
					AppliedRev: 2,
				})
				_ = writeAgent(resp)
			} else if env.Kind == agentproto.KindTrafficAck {
				var ack agentproto.TrafficAckPayload
				if json.Unmarshal(env.Payload, &ack) == nil {
					ackCh <- ack.SampleUUID
				}
			}
		}
	}()

	select {
	case gotHello := <-helloCh:
		if gotHello.NodeGuid != "guid-hk-1" || gotHello.AppliedRev != 2 {
			t.Fatalf("unexpected hello payload: %+v", gotHello)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnHello")
	}

	if !hub.IsOnline(7) {
		t.Fatal("expected node 7 to be online")
	}

	var listOut agentproto.ListTagsResult
	if err := hub.Call(context.Background(), 7, agentproto.MethodListTags, struct{}{}, &listOut); err != nil {
		t.Fatalf("hub.Call(list_tags) failed: %v", err)
	}
	if len(listOut.Tags) != 1 || listOut.Tags[0] != "n7-in-443-tcp" {
		t.Fatalf("listOut = %+v, want [n7-in-443-tcp]", listOut)
	}

	deadline := time.Now().Add(3 * time.Second)
	for syncCalled.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if syncCalled.Load() == 0 {
		t.Fatal("expected TriggerSync to invoke SyncNode")
	}

	trafficWire, err := agentproto.MarshalEnvelope(agentproto.KindTraffic, "", "", true, "", agentproto.TrafficSamplePayload{
		SampleUUID: "sample-uuid-123",
		NodeGuid:   "guid-hk-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAgent(trafficWire); err != nil {
		t.Fatal(err)
	}
	select {
	case gotSample := <-trafficCh:
		if gotSample.SampleUUID != "sample-uuid-123" {
			t.Fatalf("unexpected sample UUID: %q", gotSample.SampleUUID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnTraffic")
	}
	select {
	case gotAck := <-ackCh:
		if gotAck != "sample-uuid-123" {
			t.Fatalf("unexpected ack UUID: %q", gotAck)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for KindTrafficAck")
	}

	agentWriteMu.Lock()
	_ = agentConn.Close()
	agentWriteMu.Unlock()
	<-agentDone

	select {
	case offID := <-offlineCh:
		if offID != 7 {
			t.Fatalf("offline nodeID = %d, want 7", offID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnOffline")
	}
}

func TestHubRejectsLegacyV1Agent(t *testing.T) {
	plain, _, hash, err := agentproto.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}

	var helloCalled atomic.Bool
	var syncCalled atomic.Bool
	offlineReasonCh := make(chan string, 1)

	hub := NewHub(Hooks{
		Authenticate: func(tok string) (*model.Node, error) {
			if !agentproto.MatchTokenHash(tok, hash) {
				return nil, errors.New("bad token")
			}
			return &model.Node{Id: 9, Name: "legacy-node", Enable: true, Mode: "agent"}, nil
		},
		OnHello: func(_ context.Context, _ int, _ string, _ int, _ agentproto.HelloPayload) {
			helloCalled.Store(true)
		},
		OnOffline: func(nodeID int, reason string) {
			if nodeID == 9 {
				offlineReasonCh <- reason
			}
		},
		SyncNode: func(_ context.Context, _ int) error {
			syncCalled.Store(true)
			return nil
		},
	})
	t.Cleanup(func() { hub.Stop() })

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		node, authErr := hub.Authenticate(tok)
		if authErr != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, upErr := upgrader.Upgrade(w, r, nil)
		if upErr != nil {
			return
		}
		hub.ServeSession(node, conn, "198.51.100.22")
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+plain)
	agentConn, _, err := websocket.DefaultDialer.Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer agentConn.Close()

	v1Frame, err := json.Marshal(agentproto.Envelope{
		Version: 1,
		Kind:    agentproto.KindHello,
		Payload: json.RawMessage(`{"nodeGuid":"old-guid","agentVersion":"3.6.0"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := agentConn.WriteMessage(websocket.TextMessage, v1Frame); err != nil {
		t.Fatal(err)
	}

	select {
	case reason := <-offlineReasonCh:
		if reason != "Agent 需要升级" {
			t.Fatalf("offline reason = %q, want Agent 需要升级", reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for legacy agent disconnect")
	}

	if helloCalled.Load() {
		t.Fatal("OnHello must not be invoked for v1 agent")
	}
	if syncCalled.Load() {
		t.Fatal("SyncNode must not be invoked for v1 agent")
	}
	if hub.IsOnline(9) {
		t.Fatal("v1 agent must not remain online")
	}
}

func TestHubE2EHandshakeEncryptedRPCAndProbe(t *testing.T) {
	pub, priv, err := agentproto.GenerateMasterKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	plain, _, hash, err := agentproto.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}

	helloCh := make(chan agentproto.HelloPayload, 1)
	hub := NewHub(Hooks{
		Authenticate: func(tok string) (*model.Node, error) {
			if !agentproto.MatchTokenHash(tok, hash) {
				return nil, errors.New("bad token")
			}
			return &model.Node{Id: 11, Name: "e2e-node", Enable: true, Mode: "agent", AgentTokenHash: hash}, nil
		},
		MasterKey: func() (ed25519.PrivateKey, error) {
			return priv, nil
		},
		OnHello: func(_ context.Context, nodeID int, _ string, _ int, hello agentproto.HelloPayload) {
			if nodeID == 11 {
				helloCh <- hello
			}
		},
	})
	t.Cleanup(func() { hub.Stop() })

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		node, authErr := hub.Authenticate(tok)
		if authErr != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, upErr := upgrader.Upgrade(w, r, nil)
		if upErr != nil {
			return
		}
		if r.Header.Get("X-XMB-Agent-Probe") == "1" {
			_ = hub.HandleProbeHandshake(node, conn)
			return
		}
		hub.ServeSessionWithOptions(node, conn, "198.51.100.33", r.Header.Get("X-XMB-E2E") == "1")
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+plain)
	headers.Set("X-XMB-E2E", "1")
	agentConn, _, err := websocket.DefaultDialer.Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	t.Cleanup(func() { _ = agentConn.Close() })

	clientHS, initPayload, err := agentproto.NewClientHandshake(pub, hash)
	if err != nil {
		t.Fatal(err)
	}
	initWire, err := agentproto.MarshalEnvelope(agentproto.KindAuthInit, "hs-1", "", true, "", initPayload)
	if err != nil {
		t.Fatal(err)
	}
	if err := agentConn.WriteMessage(websocket.TextMessage, initWire); err != nil {
		t.Fatal(err)
	}
	_, respRaw, err := agentConn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var respEnv agentproto.Envelope
	if err := json.Unmarshal(respRaw, &respEnv); err != nil {
		t.Fatal(err)
	}
	var respPayload agentproto.AuthRespPayload
	if err := json.Unmarshal(respEnv.Payload, &respPayload); err != nil {
		t.Fatal(err)
	}
	clientCipher, err := clientHS.Finish(respPayload)
	if err != nil {
		t.Fatalf("client handshake finish: %v", err)
	}

	var agentWriteMu sync.Mutex
	writeEncrypted := func(plainWire []byte) error {
		agentWriteMu.Lock()
		defer agentWriteMu.Unlock()
		sealed, sErr := clientCipher.Seal(plainWire)
		if sErr != nil {
			return sErr
		}
		return agentConn.WriteMessage(websocket.BinaryMessage, sealed)
	}

	helloWire, err := agentproto.MarshalEnvelope(agentproto.KindHello, "", "", true, "", agentproto.HelloPayload{
		NodeGuid:     "guid-e2e-11",
		AgentVersion: "2.0.9",
		XrayState:    "running",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeEncrypted(helloWire); err != nil {
		t.Fatal(err)
	}

	go func() {
		for {
			mt, raw, rErr := agentConn.ReadMessage()
			if rErr != nil {
				return
			}
			if mt != websocket.BinaryMessage {
				return
			}
			plainBytes, decErr := clientCipher.Open(raw)
			if decErr != nil {
				return
			}
			var env agentproto.Envelope
			if json.Unmarshal(plainBytes, &env) != nil {
				continue
			}
			if env.Kind == agentproto.KindRequest && env.Method == agentproto.MethodListTags {
				reply, _ := agentproto.MarshalEnvelope(agentproto.KindResponse, env.ID, env.Method, true, "", agentproto.ListTagsResult{
					Tags:       []string{"e2e-tag-443"},
					AppliedRev: 5,
				})
				_ = writeEncrypted(reply)
			}
		}
	}()

	select {
	case got := <-helloCh:
		if got.NodeGuid != "guid-e2e-11" {
			t.Fatalf("unexpected hello: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for E2E OnHello")
	}

	if !hub.IsOnline(11) || !hub.IsE2E(11) {
		t.Fatalf("expected node 11 online=%v e2e=%v", hub.IsOnline(11), hub.IsE2E(11))
	}

	probeHeaders := http.Header{}
	probeHeaders.Set("Authorization", "Bearer "+plain)
	probeHeaders.Set("X-XMB-E2E", "1")
	probeHeaders.Set("X-XMB-Agent-Probe", "1")
	probeConn, _, err := websocket.DefaultDialer.Dial(wsURL, probeHeaders)
	if err != nil {
		t.Fatalf("probe Dial failed: %v", err)
	}
	probeHS, probeInit, err := agentproto.NewClientHandshake(pub, hash)
	if err != nil {
		t.Fatal(err)
	}
	probeWire, _ := agentproto.MarshalEnvelope(agentproto.KindAuthInit, "p1", "", true, "", probeInit)
	if err := probeConn.WriteMessage(websocket.TextMessage, probeWire); err != nil {
		t.Fatal(err)
	}
	_, probeRespRaw, err := probeConn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var probeEnv agentproto.Envelope
	if err := json.Unmarshal(probeRespRaw, &probeEnv); err != nil {
		t.Fatal(err)
	}
	var probeResp agentproto.AuthRespPayload
	if err := json.Unmarshal(probeEnv.Payload, &probeResp); err != nil {
		t.Fatal(err)
	}
	if _, err := probeHS.Finish(probeResp); err != nil {
		t.Fatalf("probe handshake verification failed: %v", err)
	}
	_ = probeConn.Close()

	var listOut agentproto.ListTagsResult
	if err := hub.Call(context.Background(), 11, agentproto.MethodListTags, struct{}{}, &listOut); err != nil {
		t.Fatalf("hub.Call after probe failed: %v", err)
	}
	if len(listOut.Tags) != 1 || listOut.Tags[0] != "e2e-tag-443" {
		t.Fatalf("listOut = %+v", listOut)
	}
}
