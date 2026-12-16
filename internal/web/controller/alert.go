package controller

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

type AlertController struct {
	BaseController
	alertService service.AlertService
}

func NewAlertController(g *gin.RouterGroup) *AlertController {
	c := &AlertController{}
	g.GET("/alerts", c.listAlerts)
	return c
}

func (a *AlertController) listAlerts(c *gin.Context) {
	alerts, err := a.alertService.List(time.Now())
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, alerts, nil)
}
