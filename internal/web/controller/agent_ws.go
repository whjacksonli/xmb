package controller

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	ws "github.com/gorilla/websocket"

	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
)

var agentUpgrader = ws.Upgrader{
	ReadBufferSize:    65536,
	WriteBufferSize:   65536,
	EnableCompression: true,
	CheckOrigin:       func(*http.Request) bool { return true },
}

type AgentWSController struct {
	BaseController
	hub *agenthub.Hub
}

func NewAgentWSController(hub *agenthub.Hub) *AgentWSController {
	return &AgentWSController{hub: hub}
}

func (a *AgentWSController) HandleWS(c *gin.Context) {
	if a.hub == nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	auth := strings.TrimSpace(c.GetHeader("Authorization"))
	token, ok := strings.CutPrefix(auth, "Bearer ")
	token = strings.TrimSpace(token)
	if !ok || token == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	node, err := a.hub.Authenticate(token)
	if err != nil || node == nil {
		logger.Warningf("Rejected xmb-agent connection from %s: %v", getRemoteIp(c), err)
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	isProbe := strings.TrimSpace(c.GetHeader("X-XMB-Agent-Probe")) == "1"
	wantE2E := strings.TrimSpace(c.GetHeader("X-XMB-E2E")) == "1"
	if isProbe && !ws.IsWebSocketUpgrade(c.Request) {
		c.AbortWithStatus(http.StatusNoContent)
		return
	}
	conn, err := agentUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Warningf("Failed to upgrade xmb-agent WebSocket for node %s: %v", node.Name, err)
		return
	}
	if isProbe {
		if err := a.hub.HandleProbeHandshake(node, conn); err != nil {
			logger.Warningf("xmb-agent E2E probe handshake failed for node %s: %v", node.Name, err)
		}
		return
	}
	a.hub.ServeSessionWithOptions(node, conn, getRemoteIp(c), wantE2E)
}
