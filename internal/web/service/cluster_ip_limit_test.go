package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func TestEnforceClusterClientIPsEvictsOldestAcrossNodes(t *testing.T) {
	db := initTrafficTestDB(t)
	inboundSvc := &InboundService{}

	plain1, _, hash1, err := agentproto.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	plain2, _, hash2, err := agentproto.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}

	node1 := &model.Node{Name: "hk-1", Guid: "guid-hk-1", Address: "hk1.example.com", Port: 443, Scheme: "https", Enable: true, Mode: "agent", AgentTokenHash: hash1}
	node2 := &model.Node{Name: "jp-1", Guid: "guid-jp-1", Address: "jp1.example.com", Port: 443, Scheme: "https", Enable: true, Mode: "agent", AgentTokenHash: hash2}
	if err := db.Create(node1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(node2).Error; err != nil {
		t.Fatal(err)
	}

	clients := []model.Client{
		{Email: "limited@x", ID: "11111111-1111-1111-1111-111111111111", SubID: "sublimit12345678", Enable: true, LimitIP: 2},
	}
	n1ID := node1.Id
	n2ID := node2.Id
	ib1 := &model.Inbound{UserId: 1, NodeID: &n1ID, Tag: "n1-vless", Enable: true, Port: 443, Protocol: model.VLESS, Settings: clientsSettings(t, clients)}
	ib2 := &model.Inbound{UserId: 1, NodeID: &n2ID, Tag: "n2-vless", Enable: true, Port: 443, Protocol: model.VLESS, Settings: clientsSettings(t, clients)}
	if err := db.Create(ib1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(ib2).Error; err != nil {
		t.Fatal(err)
	}
	if err := inboundSvc.clientService.SyncInbound(nil, ib1.Id, clients); err != nil {
		t.Fatal(err)
	}
	if err := inboundSvc.clientService.SyncInbound(nil, ib2.Id, clients); err != nil {
		t.Fatal(err)
	}

	hub := agenthub.NewHub(agenthub.Hooks{
		Authenticate: func(tok string) (*model.Node, error) {
			if agentproto.MatchTokenHash(tok, hash1) {
				return node1, nil
			}
			if agentproto.MatchTokenHash(tok, hash2) {
				return node2, nil
			}
			return nil, errors.New("unauthorized")
		},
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
		hub.ServeSession(n, conn, "198.51.100.10")
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	dialAgent := func(token string) (*websocket.Conn, chan agentproto.KickUsersRequest) {
		h := http.Header{}
		h.Set("Authorization", "Bearer "+token)
		c, _, dErr := websocket.DefaultDialer.Dial(wsURL, h)
		if dErr != nil {
			t.Fatalf("dial failed: %v", dErr)
		}
		kickCh := make(chan agentproto.KickUsersRequest, 2)
		go func() {
			for {
				_, raw, rErr := c.ReadMessage()
				if rErr != nil {
					return
				}
				var env agentproto.Envelope
				if json.Unmarshal(raw, &env) != nil {
					continue
				}
				if env.Kind == agentproto.KindRequest && env.Method == agentproto.MethodKickUsers {
					var req agentproto.KickUsersRequest
					_ = json.Unmarshal(env.Payload, &req)
					kickCh <- req
					resp, _ := agentproto.MarshalEnvelope(agentproto.KindResponse, env.ID, env.Method, true, "", struct{}{})
					_ = c.WriteMessage(websocket.TextMessage, resp)
				}
			}
		}()
		return c, kickCh
	}

	c1, kick1 := dialAgent(plain1)
	defer c1.Close()
	c2, kick2 := dialAgent(plain2)
	defer c2.Close()

	deadline := time.Now().Add(2 * time.Second)
	for (!hub.IsOnline(node1.Id) || !hub.IsOnline(node2.Id)) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	now := time.Now().Unix()
	clusterBanMu.Lock()
	clusterBanSeen = make(map[string]clusterBanRecord)
	clusterBanMu.Unlock()

	recordAgentOnlineUsers(node1.Id, "guid-hk-1", []xray.OnlineUser{
		{
			Email: "limited@x",
			IPs: []xray.OnlineIP{
				{IP: "203.0.113.1", LastSeen: now - 50},
				{IP: "203.0.113.3", LastSeen: now - 5},
			},
		},
	})
	recordAgentOnlineUsers(node2.Id, "guid-jp-1", []xray.OnlineUser{
		{
			Email: "limited@x",
			IPs: []xray.OnlineIP{
				{IP: "198.51.100.2", LastSeen: now - 20},
			},
		},
	})
	t.Cleanup(func() {
		clearAgentOnlineUsers(node1.Id)
		clearAgentOnlineUsers(node2.Id)
	})

	snaps := SnapshotAgentOnlineUsers()
	kicked, err := EnforceClusterClientIPs(nil, snaps, nil)
	if err != nil {
		t.Fatalf("EnforceClusterClientIPs: %v", err)
	}
	if len(kicked) != 1 || kicked[0] != "limited@x" {
		t.Fatalf("kicked = %v, want [limited@x]", kicked)
	}

	select {
	case req := <-kick1:
		if len(req.BannedIPs) != 1 || req.BannedIPs[0] != "203.0.113.1" {
			t.Fatalf("expected node1 to evict oldest IP 203.0.113.1, got %+v", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for kick_users on node1")
	}

	select {
	case unexpected := <-kick2:
		t.Fatalf("node2 only hosted allowed newer IP and should not be kicked, got %+v", unexpected)
	case <-time.After(120 * time.Millisecond):
	}

	infos, err := inboundSvc.GetClientIpsWithNodes("limited@x")
	if err != nil {
		t.Fatalf("GetClientIpsWithNodes: %v", err)
	}
	if len(infos) != 2 {
		t.Fatalf("expected 2 kept IPs in client IP log, got %+v", infos)
	}
	_ = context.Background()
}
