package controller

import (
	"net/http"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/web/middleware"
	"github.com/whjacksonli/xmb/v2/internal/web/service/panel"
	"github.com/whjacksonli/xmb/v2/internal/web/session"

	"github.com/gin-gonic/gin"
)

// APIController handles the main API routes for the 3x-ui panel, including inbounds and server management.
type APIController struct {
	BaseController
	inboundController     *InboundController
	nodeController        *NodeController
	forwardController     *ForwardController
	alertController       *AlertController
	serverController      *ServerController
	settingController     *SettingController
	xraySettingController *XraySettingController
	userService           panel.UserService
	apiTokenService       panel.ApiTokenService
}

// NewAPIController creates a new APIController instance and initializes its routes.
func NewAPIController(g *gin.RouterGroup) *APIController {
	a := &APIController{}
	a.initRouter(g)
	return a
}

func (a *APIController) checkAPIAuth(c *gin.Context) {
	auth := c.GetHeader("Authorization")
	if after, ok := strings.CutPrefix(auth, "Bearer "); ok {
		tok := after
		if a.apiTokenService.Match(tok) {
			if u, err := a.userService.GetFirstUser(); err == nil {
				session.SetAPIAuthUser(c, u)
			}
			c.Set("api_authed", true)
			c.Next()
			return
		}
	}
	if !session.IsLogin(c) {
		if c.GetHeader("X-Requested-With") == "XMLHttpRequest" {
			c.AbortWithStatus(http.StatusUnauthorized)
		} else {
			c.AbortWithStatus(http.StatusNotFound)
		}
		return
	}
	c.Next()
}

// initRouter sets up the API routes for inbounds, server, and other endpoints.
func (a *APIController) initRouter(g *gin.RouterGroup) {
	// Main API group
	api := g.Group("/panel/api")
	api.Use(a.checkAPIAuth)
	api.Use(middleware.CSRFMiddleware())

	inbounds := api.Group("/inbounds")
	a.inboundController = NewInboundController(inbounds)

	nodes := api.Group("/nodes")
	a.nodeController = NewNodeController(nodes)

	forwards := api.Group("/forwards")
	a.forwardController = NewForwardController(forwards)

	a.alertController = NewAlertController(api)

	clients := api.Group("/clients")
	NewClientController(clients)

	// Server API
	server := api.Group("/server")
	a.serverController = NewServerController(server)

	// Settings + Xray config management live under the API surface too, so the
	// same API token drives them. Paths are /panel/api/setting/* and
	// /panel/api/xray/*.
	a.settingController = NewSettingController(api)
	a.xraySettingController = NewXraySettingController(api)
}
