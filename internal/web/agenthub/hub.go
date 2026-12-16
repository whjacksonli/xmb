package agenthub

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
)

const (
	pingInterval      = 15 * time.Second
	pongWait          = 45 * time.Second
	writeWait         = 15 * time.Second
	defaultRPCTimeout = 20 * time.Second
	handshakeWait     = 15 * time.Second
	maxFrameBytes     = 32 << 20
	syncQueueSize     = 256
)

var (
	ErrAgentOffline = errors.New("agent is offline")
	ErrHubClosed    = errors.New("agent hub is closed")
)

type Hooks struct {
	Authenticate func(plainToken string) (*model.Node, error)
	MasterKey    func() (ed25519.PrivateKey, error)
	OnHello      func(ctx context.Context, nodeID int, remoteIP string, rttMs int, hello agentproto.HelloPayload)
	OnHeartbeat  func(ctx context.Context, nodeID int, remoteIP string, rttMs int, hb agentproto.HeartbeatPayload)
	OnTraffic    func(ctx context.Context, nodeID int, sample agentproto.TrafficSamplePayload) error
	OnProbe      func(ctx context.Context, nodeID int, results []agentproto.ProbeResultItem)
	OnOffline    func(nodeID int, reason string)
	SyncNode     func(ctx context.Context, nodeID int) error
}

type pendingCall struct {
	ch chan agentproto.Envelope
}

type session struct {
	nodeID   int
	nodeName string
	remoteIP string
	gen      uint64
	conn     *websocket.Conn
	cipher   *agentproto.E2ECipher

	writeMu   sync.Mutex
	pendMu    sync.Mutex
	pending   map[string]*pendingCall
	reqSeq    atomic.Uint64
	trafficCh chan agentproto.TrafficSamplePayload

	pingSentNano atomic.Int64
	rttMs        atomic.Int64
	closed       atomic.Bool
	closeOnce    sync.Once
	done         chan struct{}
}

func (s *session) writeEnvelope(plaintext []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() {
		return ErrAgentOffline
	}
	_ = s.conn.SetWriteDeadline(time.Now().Add(writeWait))
	if s.cipher != nil {
		sealed, err := s.cipher.Seal(plaintext)
		if err != nil {
			return err
		}
		return s.conn.WriteMessage(websocket.BinaryMessage, sealed)
	}
	return s.conn.WriteMessage(websocket.TextMessage, plaintext)
}

func (s *session) writeControl(msgType int, data []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() {
		return ErrAgentOffline
	}
	return s.conn.WriteControl(msgType, data, time.Now().Add(writeWait))
}

func (s *session) close(reason string) {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		close(s.done)
		s.writeMu.Lock()
		_ = s.conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, reason),
			time.Now().Add(2*time.Second),
		)
		_ = s.conn.Close()
		s.writeMu.Unlock()

		s.pendMu.Lock()
		for id, call := range s.pending {
			delete(s.pending, id)
			close(call.ch)
		}
		s.pendMu.Unlock()
	})
}

type Hub struct {
	hooks Hooks

	mu       sync.RWMutex
	sessions map[int]*session
	genSeq   atomic.Uint64

	syncQueue chan int
	syncingMu sync.Mutex
	syncing   map[int]bool
	resync    map[int]bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func NewHub(hooks Hooks) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	h := &Hub{
		hooks:     hooks,
		sessions:  make(map[int]*session),
		syncQueue: make(chan int, syncQueueSize),
		syncing:   make(map[int]bool),
		resync:    make(map[int]bool),
		ctx:       ctx,
		cancel:    cancel,
	}
	h.wg.Add(1)
	go h.syncWorker()
	return h
}

func (h *Hub) Stop() {
	h.cancel()
	h.mu.Lock()
	active := make([]*session, 0, len(h.sessions))
	for id, sess := range h.sessions {
		delete(h.sessions, id)
		active = append(active, sess)
	}
	h.mu.Unlock()
	for _, sess := range active {
		sess.close("master shutting down")
	}
	h.wg.Wait()
}

func (h *Hub) Authenticate(plainToken string) (*model.Node, error) {
	if h.hooks.Authenticate == nil {
		return nil, errors.New("agent authenticator unavailable")
	}
	return h.hooks.Authenticate(plainToken)
}

func (h *Hub) IsOnline(nodeID int) bool {
	h.mu.RLock()
	sess, ok := h.sessions[nodeID]
	h.mu.RUnlock()
	return ok && sess != nil && !sess.closed.Load()
}

func (h *Hub) IsE2E(nodeID int) bool {
	h.mu.RLock()
	sess, ok := h.sessions[nodeID]
	h.mu.RUnlock()
	return ok && sess != nil && !sess.closed.Load() && sess.cipher != nil
}

func (h *Hub) Disconnect(nodeID int, reason string) {
	h.mu.Lock()
	sess, ok := h.sessions[nodeID]
	if ok {
		delete(h.sessions, nodeID)
	}
	h.mu.Unlock()
	if ok && sess != nil {
		sess.close(reason)
		if h.hooks.OnOffline != nil {
			h.hooks.OnOffline(nodeID, reason)
		}
	}
}

func (h *Hub) TriggerSync(nodeID int) {
	if nodeID <= 0 {
		return
	}
	select {
	case <-h.ctx.Done():
		return
	case h.syncQueue <- nodeID:
	default:
		go func() {
			select {
			case <-h.ctx.Done():
			case h.syncQueue <- nodeID:
			}
		}()
	}
}

func (h *Hub) syncWorker() {
	defer h.wg.Done()
	for {
		select {
		case <-h.ctx.Done():
			return
		case nodeID := <-h.syncQueue:
			h.launchNodeSync(nodeID)
		}
	}
}

func (h *Hub) launchNodeSync(nodeID int) {
	if h.hooks.SyncNode == nil || !h.IsOnline(nodeID) {
		return
	}
	h.syncingMu.Lock()
	if h.syncing[nodeID] {
		h.resync[nodeID] = true
		h.syncingMu.Unlock()
		return
	}
	h.syncing[nodeID] = true
	h.syncingMu.Unlock()

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		for {
			ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
			err := h.hooks.SyncNode(ctx, nodeID)
			cancel()
			if err != nil && !errors.Is(err, context.Canceled) {
				logger.Warningf("agenthub: config sync for node %d failed: %v", nodeID, err)
			}

			h.syncingMu.Lock()
			again := h.resync[nodeID]
			delete(h.resync, nodeID)
			if !again || !h.IsOnline(nodeID) {
				delete(h.syncing, nodeID)
				h.syncingMu.Unlock()
				return
			}
			h.syncingMu.Unlock()
		}
	}()
}

func (h *Hub) performServerHandshake(node *model.Node, conn *websocket.Conn) (*agentproto.E2ECipher, error) {
	if h.hooks.MasterKey == nil {
		return nil, errors.New("master Ed25519 key provider unavailable")
	}
	masterPriv, err := h.hooks.MasterKey()
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(maxFrameBytes)
	_ = conn.SetReadDeadline(time.Now().Add(handshakeWait))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		return nil, err
	}
	var env agentproto.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("invalid auth_init envelope: %w", err)
	}
	if !agentproto.IsCompatibleProtocolVersion(env.Version) {
		return nil, errors.New("Agent 需要升级")
	}
	if env.Kind != agentproto.KindAuthInit {
		return nil, fmt.Errorf("expected %s frame, got %s", agentproto.KindAuthInit, env.Kind)
	}
	var initPayload agentproto.AuthInitPayload
	if err := json.Unmarshal(env.Payload, &initPayload); err != nil {
		return nil, fmt.Errorf("invalid auth_init payload: %w", err)
	}
	respPayload, ciph, err := agentproto.CompleteServerHandshake(masterPriv, node.AgentTokenHash, initPayload)
	if err != nil {
		return nil, err
	}
	wire, err := agentproto.MarshalEnvelope(agentproto.KindAuthResp, env.ID, "", true, "", respPayload)
	if err != nil {
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(handshakeWait))
	if err := conn.WriteMessage(websocket.TextMessage, wire); err != nil {
		return nil, err
	}
	return ciph, nil
}

func (h *Hub) HandleProbeHandshake(node *model.Node, conn *websocket.Conn) error {
	defer func() {
		_ = conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, "probe ok"),
			time.Now().Add(2*time.Second),
		)
		_ = conn.Close()
	}()
	if h.ctx.Err() != nil {
		return ErrHubClosed
	}
	_, err := h.performServerHandshake(node, conn)
	return err
}

func (h *Hub) ServeSession(node *model.Node, conn *websocket.Conn, remoteIP string) {
	h.ServeSessionWithOptions(node, conn, remoteIP, false)
}

func (h *Hub) ServeSessionWithOptions(node *model.Node, conn *websocket.Conn, remoteIP string, requireE2E bool) {
	if h.ctx.Err() != nil {
		_ = conn.Close()
		return
	}
	var ciph *agentproto.E2ECipher
	if requireE2E {
		var err error
		ciph, err = h.performServerHandshake(node, conn)
		if err != nil {
			logger.Warningf("agenthub: E2E handshake failed for node %d (%s): %v", node.Id, node.Name, err)
			_ = conn.WriteControl(
				websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "handshake failed"),
				time.Now().Add(2*time.Second),
			)
			_ = conn.Close()
			return
		}
	}
	gen := h.genSeq.Add(1)
	sess := &session{
		nodeID:    node.Id,
		nodeName:  node.Name,
		remoteIP:  remoteIP,
		gen:       gen,
		conn:      conn,
		cipher:    ciph,
		pending:   make(map[string]*pendingCall),
		trafficCh: make(chan agentproto.TrafficSamplePayload, 16),
		done:      make(chan struct{}),
	}

	var replaced *session
	h.mu.Lock()
	if prev, ok := h.sessions[node.Id]; ok {
		replaced = prev
	}
	h.sessions[node.Id] = sess
	h.mu.Unlock()
	if replaced != nil {
		replaced.close("superseded by new connection")
	}

	conn.SetReadLimit(maxFrameBytes)
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(pongWait))
		if sentNano, err := strconv.ParseInt(appData, 10, 64); err == nil && sentNano > 0 {
			rtt := time.Since(time.Unix(0, sentNano)).Milliseconds()
			if rtt < 0 {
				rtt = 0
			}
			sess.rttMs.Store(rtt)
		} else if prevSent := sess.pingSentNano.Load(); prevSent > 0 {
			rtt := time.Since(time.Unix(0, prevSent)).Milliseconds()
			if rtt >= 0 {
				sess.rttMs.Store(rtt)
			}
		}
		return nil
	})

	h.wg.Add(3)
	go h.pingLoop(sess)
	go h.trafficWorker(sess)
	go h.readLoop(sess)
}

func (h *Hub) trafficWorker(sess *session) {
	defer h.wg.Done()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-sess.done:
			return
		case sample := <-sess.trafficCh:
			if h.hooks.OnTraffic == nil {
				continue
			}
			if err := h.hooks.OnTraffic(h.ctx, sess.nodeID, sample); err != nil {
				logger.Warningf("agenthub: traffic commit failed for node %d (%s): %v", sess.nodeID, sess.nodeName, err)
				continue
			}
			if sample.SampleUUID != "" {
				ack, err := agentproto.MarshalEnvelope(
					agentproto.KindTrafficAck,
					"",
					"",
					true,
					"",
					agentproto.TrafficAckPayload{SampleUUID: sample.SampleUUID},
				)
				if err == nil {
					_ = sess.writeEnvelope(ack)
				}
			}
		}
	}
}

func (h *Hub) pingLoop(sess *session) {
	defer h.wg.Done()
	h.sendPing(sess)
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-sess.done:
			return
		case <-ticker.C:
			if !h.sendPing(sess) {
				sess.close("ping write failed")
				return
			}
		}
	}
}

func (h *Hub) sendPing(sess *session) bool {
	now := time.Now().UnixNano()
	sess.pingSentNano.Store(now)
	err := sess.writeControl(websocket.PingMessage, []byte(strconv.FormatInt(now, 10)))
	return err == nil
}

func (h *Hub) readLoop(sess *session) {
	defer h.wg.Done()
	disconnectReason := "connection closed"
	defer func() {
		sess.close(disconnectReason)
		var becameOffline bool
		h.mu.Lock()
		if cur, ok := h.sessions[sess.nodeID]; ok && cur.gen == sess.gen {
			delete(h.sessions, sess.nodeID)
			becameOffline = true
		}
		h.mu.Unlock()
		if becameOffline && h.ctx.Err() == nil && h.hooks.OnOffline != nil {
			h.hooks.OnOffline(sess.nodeID, disconnectReason)
		}
	}()

	for {
		msgType, raw, err := sess.conn.ReadMessage()
		if err != nil {
			disconnectReason = err.Error()
			return
		}
		_ = sess.conn.SetReadDeadline(time.Now().Add(pongWait))

		if sess.cipher != nil {
			if msgType != websocket.BinaryMessage {
				disconnectReason = "unexpected plaintext frame on encrypted session"
				return
			}
			plain, decErr := sess.cipher.Open(raw)
			if decErr != nil {
				logger.Warningf("agenthub: frame decryption failed from node %d (%s): %v", sess.nodeID, sess.nodeName, decErr)
				disconnectReason = "encrypted frame verification failed"
				return
			}
			raw = plain
		}

		var env agentproto.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			logger.Warningf("agenthub: invalid frame from node %d (%s): %v", sess.nodeID, sess.nodeName, err)
			continue
		}
		if !agentproto.IsCompatibleProtocolVersion(env.Version) {
			logger.Warningf("agenthub: rejecting protocol v%d from node %d (%s), expected v%d..v%d", env.Version, sess.nodeID, sess.nodeName, agentproto.MinCompatibleProtocolVersion, agentproto.ProtocolVersion)
			disconnectReason = "Agent 需要升级"
			return
		}

		switch env.Kind {
		case agentproto.KindHello:
			var hello agentproto.HelloPayload
			if err := json.Unmarshal(env.Payload, &hello); err != nil {
				logger.Warningf("agenthub: invalid hello from node %d: %v", sess.nodeID, err)
				continue
			}
			if h.hooks.OnHello != nil {
				h.hooks.OnHello(h.ctx, sess.nodeID, sess.remoteIP, int(sess.rttMs.Load()), hello)
			}
		case agentproto.KindHeartbeat:
			var hb agentproto.HeartbeatPayload
			if err := json.Unmarshal(env.Payload, &hb); err != nil {
				logger.Warningf("agenthub: invalid heartbeat from node %d: %v", sess.nodeID, err)
				continue
			}
			if h.hooks.OnHeartbeat != nil {
				h.hooks.OnHeartbeat(h.ctx, sess.nodeID, sess.remoteIP, int(sess.rttMs.Load()), hb)
			}
		case agentproto.KindTraffic:
			var sample agentproto.TrafficSamplePayload
			if err := json.Unmarshal(env.Payload, &sample); err != nil {
				logger.Warningf("agenthub: invalid traffic sample from node %d: %v", sess.nodeID, err)
				continue
			}
			select {
			case sess.trafficCh <- sample:
			case <-sess.done:
			default:
				logger.Warningf("agenthub: traffic queue full for node %d (%s), awaiting agent retry", sess.nodeID, sess.nodeName)
			}
		case agentproto.KindProbe:
			var results []agentproto.ProbeResultItem
			if err := json.Unmarshal(env.Payload, &results); err != nil {
				logger.Warningf("agenthub: invalid probe report from node %d: %v", sess.nodeID, err)
				continue
			}
			if h.hooks.OnProbe != nil && len(results) > 0 {
				h.hooks.OnProbe(h.ctx, sess.nodeID, results)
			}
		case agentproto.KindResponse:
			if env.ID == "" {
				continue
			}
			sess.pendMu.Lock()
			call, ok := sess.pending[env.ID]
			if ok {
				delete(sess.pending, env.ID)
			}
			sess.pendMu.Unlock()
			if ok {
				call.ch <- env
				close(call.ch)
			}
		}
	}
}

func (h *Hub) Call(ctx context.Context, nodeID int, method string, req any, out any) error {
	if h.ctx.Err() != nil {
		return ErrHubClosed
	}
	h.mu.RLock()
	sess, ok := h.sessions[nodeID]
	h.mu.RUnlock()
	if !ok || sess == nil || sess.closed.Load() {
		return ErrAgentOffline
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultRPCTimeout)
		defer cancel()
	}

	reqID := strconv.FormatUint(sess.reqSeq.Add(1), 10)
	wire, err := agentproto.MarshalEnvelope(agentproto.KindRequest, reqID, method, false, "", req)
	if err != nil {
		return err
	}

	call := &pendingCall{ch: make(chan agentproto.Envelope, 1)}
	sess.pendMu.Lock()
	if sess.closed.Load() {
		sess.pendMu.Unlock()
		return ErrAgentOffline
	}
	sess.pending[reqID] = call
	sess.pendMu.Unlock()

	if err := sess.writeEnvelope(wire); err != nil {
		sess.pendMu.Lock()
		delete(sess.pending, reqID)
		sess.pendMu.Unlock()
		return err
	}

	select {
	case <-ctx.Done():
		sess.pendMu.Lock()
		delete(sess.pending, reqID)
		sess.pendMu.Unlock()
		return ctx.Err()
	case <-sess.done:
		return ErrAgentOffline
	case resp, ok := <-call.ch:
		if !ok {
			return ErrAgentOffline
		}
		if !resp.OK {
			if resp.Error != "" {
				return fmt.Errorf("agent %s: %s", sess.nodeName, resp.Error)
			}
			return fmt.Errorf("agent %s: rpc %s failed", sess.nodeName, method)
		}
		if out != nil && len(resp.Payload) > 0 {
			if err := json.Unmarshal(resp.Payload, out); err != nil {
				return err
			}
		}
		return nil
	}
}

var (
	globalMu  sync.RWMutex
	globalHub *Hub
)

func SetGlobal(h *Hub) {
	globalMu.Lock()
	defer globalMu.Unlock()
	globalHub = h
}

func GetGlobal() *Hub {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return globalHub
}
