package controller

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

type ForwardController struct {
	BaseController
	forwardService service.ForwardService
}

func NewForwardController(g *gin.RouterGroup) *ForwardController {
	c := &ForwardController{}
	c.initRouter(g)
	return c
}

func (a *ForwardController) initRouter(g *gin.RouterGroup) {
	g.GET("/list", a.listForwards)
	g.GET("/links/:id", a.getForwardLinks)

	g.POST("/add", a.addForward)
	g.POST("/update/:id", a.updateForward)
	g.POST("/del/:id", a.delForward)
	g.POST("/setEnable/:id", a.setForwardEnable)
	g.POST("/resetTraffic/:id", a.resetForwardTraffic)
	g.POST("/bulk", a.bulkForwards)
}

func (a *ForwardController) listForwards(c *gin.Context) {
	nodeID, _ := strconv.Atoi(c.Query("nodeId"))
	relayNodeID, _ := strconv.Atoi(c.Query("relayNodeId"))
	landingNodeID, _ := strconv.Atoi(c.Query("landingNodeId"))
	rows, err := a.forwardService.List(service.ForwardListFilter{
		NodeID:        nodeID,
		RelayNodeID:   relayNodeID,
		LandingNodeID: landingNodeID,
	})
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, rows, nil)
}

func (a *ForwardController) getForwardLinks(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	reqHost := strings.TrimSpace(c.Request.Host)
	links, err := a.forwardService.GetShareLinks(id, reqHost)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, links, nil)
}

func (a *ForwardController) addForward(c *gin.Context) {
	var req service.ForwardFormInput
	if err := bindJSONOrForm(c, &req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	created, err := a.forwardService.Create(ctx, req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已创建中转转发端口", created, nil)
}

func (a *ForwardController) updateForward(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req service.ForwardFormInput
	if err := bindJSONOrForm(c, &req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	updated, err := a.forwardService.Update(ctx, id, req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已更新中转转发配置", updated, nil)
}

func (a *ForwardController) delForward(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	if err := a.forwardService.Delete(ctx, id); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, "已删除中转转发端口", nil)
}

func (a *ForwardController) setForwardEnable(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req struct {
		Enable bool `json:"enable" form:"enable"`
	}
	if err := c.ShouldBind(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	updated, err := a.forwardService.SetEnable(ctx, id, req.Enable)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已更新转发状态", updated, nil)
}

func (a *ForwardController) resetForwardTraffic(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	updated, err := a.forwardService.ResetTraffic(ctx, id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已清零该转发端口流量", updated, nil)
}

func (a *ForwardController) bulkForwards(c *gin.Context) {
	var req service.ForwardBulkInput
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
	defer cancel()
	res, err := a.forwardService.Bulk(ctx, req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "批量操作已完成", res, nil)
}
