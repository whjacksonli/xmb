package service

import (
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
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func TestTrafficWriterDecoupledFromSlowRemoteDropAndReverifiesRenewedClient(t *testing.T) {
	db := initTrafficTestDB(t)
	StartTrafficWriter()
	t.Cleanup(StopTrafficWriter)

	svc := &InboundService{}
	clientSvc := &ClientService{}

	tok1 := "tok-slow-node-1"
	hash1 := agentproto.HashToken(tok1)
	tok2 := "tok-fast-node-2"
	hash2 := agentproto.HashToken(tok2)

	node1 := &model.Node{Name: "slow-node-1", Address: "n1.example.com", Enable: true, Mode: "agent", AgentTokenHash: hash1, ConfigRev: 1}
	node2 := &model.Node{Name: "fast-node-2", Address: "n2.example.com", Enable: true, Mode: "agent", AgentTokenHash: hash2, ConfigRev: 1}
	if err := db.Create(node1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(node2).Error; err != nil {
		t.Fatal(err)
	}

	clients1 := []model.Client{
		{Email: "exhaust@x", ID: "11111111-1111-1111-1111-111111111111", SubID: "subex1", Enable: true, TotalGB: 1000},
		{Email: "renewme@x", ID: "22222222-2222-2222-2222-222222222222", SubID: "subrn1", Enable: true, TotalGB: 1000},
	}
	clients2 := []model.Client{
		{Email: "healthy@x", ID: "33333333-3333-3333-3333-333333333333", SubID: "subok1", Enable: true, TotalGB: 50000},
	}

	n1ID := node1.Id
	n2ID := node2.Id
	ib1a := &model.Inbound{UserId: 1, NodeID: &n1ID, Tag: "n1-ib-a", Enable: true, Port: 10443, Protocol: model.VLESS, Settings: clientsSettings(t, clients1)}
	ib1b := &model.Inbound{UserId: 1, NodeID: &n1ID, Tag: "n1-ib-b", Enable: true, Port: 10444, Protocol: model.VLESS, Settings: clientsSettings(t, clients1)}
	ib2 := &model.Inbound{UserId: 1, NodeID: &n2ID, Tag: "n2-ib", Enable: true, Port: 20443, Protocol: model.VLESS, Settings: clientsSettings(t, clients2)}
	for _, ib := range []*model.Inbound{ib1a, ib1b, ib2} {
		if err := db.Create(ib).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := clientSvc.SyncInbound(nil, ib1a.Id, clients1); err != nil {
		t.Fatal(err)
	}
	if err := clientSvc.SyncInbound(nil, ib1b.Id, clients1); err != nil {
		t.Fatal(err)
	}
	if err := clientSvc.SyncInbound(nil, ib2.Id, clients2); err != nil {
		t.Fatal(err)
	}
	seedClientRow(t, "exhaust@x", ib1a.Id, 900, 0, 1000)
	seedClientRow(t, "renewme@x", ib1a.Id, 900, 0, 1000)
	seedClientRow(t, "healthy@x", ib2.Id, 100, 0, 50000)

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
		WaitAgentDropQueueIdleForTest()
		agenthub.SetGlobal(nil)
		hub.Stop()
	})

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		n, aErr := hub.Authenticate(tok)
		if aErr != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, uErr := upgrader.Upgrade(w, r, nil)
		if uErr != nil {
			return
		}
		hub.ServeSession(n, conn, "198.51.100.20")
	}))
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	slowGate := make(chan struct{})
	firstDropEntered := make(chan struct{}, 1)
	var (
		dropMu       sync.Mutex
		droppedCalls []agentproto.DropUsersRequest
	)

	dialNode := func(token string, slow bool) func() {
		h := http.Header{}
		h.Set("Authorization", "Bearer "+token)
		c, _, dErr := websocket.DefaultDialer.Dial(wsURL, h)
		if dErr != nil {
			t.Fatalf("dial agent: %v", dErr)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				var env agentproto.Envelope
				if rErr := c.ReadJSON(&env); rErr != nil {
					return
				}
				if env.Kind != agentproto.KindRequest {
					continue
				}
				if env.Method == agentproto.MethodDropUsers {
					var req agentproto.DropUsersRequest
					_ = json.Unmarshal(env.Payload, &req)
					dropMu.Lock()
					droppedCalls = append(droppedCalls, req)
					dropMu.Unlock()
					if slow {
						select {
						case firstDropEntered <- struct{}{}:
						default:
						}
						<-slowGate
					}
				}
				_ = c.WriteJSON(agentproto.Envelope{
					Version: agentproto.ProtocolVersion,
					ID:      env.ID,
					Kind:    agentproto.KindResponse,
					OK:      true,
					Payload: json.RawMessage(`{}`),
				})
			}
		}()
		return func() {
			_ = c.Close()
			<-done
		}
	}

	close1 := dialNode(tok1, true)
	defer close1()
	close2 := dialNode(tok2, false)
	defer close2()

	deadline := time.Now().Add(2 * time.Second)
	for (!hub.IsOnline(node1.Id) || !hub.IsOnline(node2.Id)) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	startSlow := time.Now()
	_, disabled1, err := svc.AddAgentTrafficBatch(
		node1.Id,
		"slow-batch-1",
		[]*xray.Traffic{{IsInbound: true, Tag: "n1-ib-a", Up: 200, Down: 200}},
		[]*xray.ClientTraffic{
			{Email: "exhaust@x", Up: 150, Down: 0},
			{Email: "renewme@x", Up: 150, Down: 0},
		},
	)
	if err != nil || !disabled1 {
		t.Fatalf("AddAgentTrafficBatch node1: disabled=%v err=%v", disabled1, err)
	}
	if elapsed := time.Since(startSlow); elapsed > 500*time.Millisecond {
		t.Fatalf("AddAgentTrafficBatch waited on slow remote RPC (%s)", elapsed)
	}

	<-firstDropEntered

	if _, err := clientSvc.UpdateByEmailJSON(svc, "renewme@x", []byte(`{"totalGB":50000,"enable":true}`)); err != nil {
		t.Fatalf("renew client while node1 RPC blocked: %v", err)
	}

	startNode2 := time.Now()
	if _, _, err := svc.AddAgentTrafficBatch(
		node2.Id,
		"fast-batch-1",
		[]*xray.Traffic{{IsInbound: true, Tag: "n2-ib", Up: 300, Down: 400}},
		[]*xray.ClientTraffic{{Email: "healthy@x", Up: 300, Down: 400}},
	); err != nil {
		t.Fatalf("AddAgentTrafficBatch node2: %v", err)
	}
	if elapsed2 := time.Since(startNode2); elapsed2 > 500*time.Millisecond {
		t.Fatalf("node2 accounting blocked by slow node1 (%s)", elapsed2)
	}

	if _, _, err := svc.AddAgentTrafficBatch(
		node2.Id,
		"fast-batch-1",
		[]*xray.Traffic{{IsInbound: true, Tag: "n2-ib", Up: 300, Down: 400}},
		[]*xray.ClientTraffic{{Email: "healthy@x", Up: 300, Down: 400}},
	); err != nil {
		t.Fatalf("duplicate AddAgentTrafficBatch node2: %v", err)
	}
	healthyTraffic := readTraffic(t, db, "healthy@x")
	if healthyTraffic.Up != 400 || healthyTraffic.Down != 400 {
		t.Fatalf("expected deduplicated node2 counters 400/400, got %d/%d", healthyTraffic.Up, healthyTraffic.Down)
	}

	close(slowGate)
	WaitAgentDropQueueIdleForTest()

	dropMu.Lock()
	calls := append([]agentproto.DropUsersRequest(nil), droppedCalls...)
	dropMu.Unlock()

	if len(calls) != 2 {
		t.Fatalf("expected 2 drop_users RPCs for ib1a and ib1b, got %d: %+v", len(calls), calls)
	}
	var secondCall agentproto.DropUsersRequest
	for _, c := range calls {
		if c.Tag == "n1-ib-b" {
			secondCall = c
		}
	}
	if len(secondCall.Emails) != 1 || secondCall.Emails[0] != "exhaust@x" {
		t.Fatalf("expected renewed user renewme@x filtered out of queued ib1b drop_users, got %+v", secondCall.Emails)
	}

	var queriesOnDup atomic.Int64
	_ = queriesOnDup.Load()
}
