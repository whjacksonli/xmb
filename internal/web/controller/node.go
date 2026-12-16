package controller

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/web/runtime"
	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

type NodeController struct {
	BaseController
	nodeService    service.NodeService
	serverService  service.ServerService
	settingService service.SettingService
	xrayService    service.XrayService
}

func NewNodeController(g *gin.RouterGroup) *NodeController {
	c := &NodeController{}
	c.initRouter(g)
	return c
}

func (a *NodeController) initRouter(g *gin.RouterGroup) {
	g.GET("/list", a.listNodes)
	g.GET("/installCommand/:id", a.getInstallCommand)
	g.GET("/webCert/:id", a.getWebCert)
	g.GET("/xrayVersions", a.getXrayVersions)
	g.GET("/xraySettings/:id", a.getNodeXraySettings)
	g.GET("/logs/:id", a.getNodeLogs)
	g.GET("/firewall/:id", a.getNodeFirewall)
	g.GET("/upgradeAgentsStatus", a.getAgentUpgradeBatchStatus)

	g.POST("/add", a.addNode)
	g.POST("/update/:id", a.updateNode)
	g.POST("/del/:id", a.delNode)
	g.POST("/setEnable/:id", a.setNodeEnable)
	g.POST("/rotateToken/:id", a.rotateToken)
	g.POST("/sync/:id", a.syncNode)
	g.POST("/installXray/:id", a.installNodeXray)
	g.POST("/upgradeAgent/:id", a.upgradeNodeAgent)
	g.POST("/upgradeAgentsBatch", a.upgradeNodeAgentsBatch)
	g.POST("/upgradeAgentsBatch/retry", a.retryNodeAgentsUpgradeBatch)
	g.POST("/updateMasterEndpoints/:id", a.updateNodeMasterEndpoints)
	g.POST("/updateMasterEndpointsAll", a.updateAllNodesMasterEndpoints)
	g.POST("/xraySettings/:id", a.saveNodeXraySettings)
	g.POST("/testConfig/:id", a.testNodeConfig)
	g.POST("/testOutbound/:id", a.testNodeOutbound)
	g.POST("/scanReality/:id", a.scanNodeReality)
	g.POST("/restartXray/:id", a.restartNodeXray)
	g.POST("/resetPeriodTraffic/:id", a.resetNodePeriodTraffic)
	g.POST("/firewall/settings/:id", a.saveNodeFirewallSettings)
	g.POST("/firewall/rules/add/:id", a.addNodeFirewallRule)
	g.POST("/firewall/rules/update/:id/:ruleId", a.updateNodeFirewallRule)
	g.POST("/firewall/rules/del/:id/:ruleId", a.delNodeFirewallRule)
	g.POST("/firewall/rules/reorder/:id", a.reorderNodeFirewallRules)
	g.POST("/firewall/apply/:id", a.applyNodeFirewall)
	g.POST("/firewall/takeover/:id", a.takeoverNodeFirewall)
	g.POST("/firewall/confirm/:id", a.confirmNodeFirewall)
	g.POST("/firewall/rollback/:id", a.rollbackNodeFirewall)
	g.POST("/topoPositions", a.saveNodeTopoPositions)
}

func requestOriginForAgent(c *gin.Context) (hostPort string, isTLS bool) {
	hostPort = strings.TrimSpace(c.Request.Host)
	isTLS = c.Request.TLS != nil
	if isTrustedForwardedRequest(c) {
		if fh := strings.TrimSpace(c.GetHeader("X-Forwarded-Host")); fh != "" {
			if idx := strings.Index(fh, ","); idx >= 0 {
				fh = strings.TrimSpace(fh[:idx])
			}
			hostPort = fh
		}
		if fp := strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")); strings.EqualFold(fp, "https") {
			isTLS = true
		}
	}
	return hostPort, isTLS
}

func (a *NodeController) listNodes(c *gin.Context) {
	nodes, err := a.nodeService.GetAll()
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, nodes, nil)
}

func (a *NodeController) addNode(c *gin.Context) {
	var req service.NodeFormInput
	if err := c.ShouldBind(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	reqHost, reqTLS := requestOriginForAgent(c)
	res, err := a.nodeService.CreateAgentNode(req, reqHost, reqTLS)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if res != nil {
		res.CloudflareDetected = isCloudflareRequest(c)
	}
	jsonMsgObj(c, I18nWeb(c, "pages.nodes.toasts.created"), res, nil)
}

func (a *NodeController) updateNode(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req service.NodeFormInput
	if err := c.ShouldBind(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	updated, err := a.nodeService.UpdateAgentNode(id, req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.nodes.toasts.updated"), updated, nil)
}

func (a *NodeController) delNode(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req struct {
		Cascade bool `json:"cascade" form:"cascade"`
	}
	if c.Request.ContentLength > 0 {
		_ = bindJSONOrForm(c, &req)
	}
	if !req.Cascade && strings.EqualFold(strings.TrimSpace(c.Query("cascade")), "true") {
		req.Cascade = true
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	if err := a.nodeService.DeleteWithOptions(ctx, id, req.Cascade); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.nodes.toasts.deleted"), id, nil)
}

func (a *NodeController) setNodeEnable(c *gin.Context) {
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
	if err := a.nodeService.SetEnable(id, req.Enable); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.nodes.toasts.updated"), nil)
}

func (a *NodeController) rotateToken(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	reqHost, reqTLS := requestOriginForAgent(c)
	res, err := a.nodeService.RotateAgentToken(id, reqHost, reqTLS)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if res != nil {
		res.CloudflareDetected = isCloudflareRequest(c)
	}
	jsonMsgObj(c, I18nWeb(c, "pages.nodes.toasts.tokenRotated"), res, nil)
}

func (a *NodeController) getInstallCommand(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	reqHost, reqTLS := requestOriginForAgent(c)
	res, err := a.nodeService.GetAgentInstallInfo(id, reqHost, reqTLS)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if res != nil {
		res.CloudflareDetected = isCloudflareRequest(c)
	}
	jsonObj(c, res, nil)
}

func (a *NodeController) syncNode(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if n, getErr := a.nodeService.GetById(id); getErr == nil && n != nil {
		if n.IsExternal() {
			jsonMsg(c, I18nWeb(c, "somethingWentWrong"), errors.New("自定义前置机无需同步配置"))
			return
		}
		if n.IsLocal() {
			if a.xrayService.IsXrayRunning() {
				if restartErr := a.xrayService.RestartXray(false); restartErr != nil {
					jsonMsg(c, I18nWeb(c, "somethingWentWrong"), restartErr)
					return
				}
			}
			jsonMsg(c, I18nWeb(c, "pages.nodes.toasts.synced"), nil)
			return
		}
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(id) {
		_ = a.nodeService.MarkNodeDirty(id)
		jsonMsg(c, I18nWeb(c, "pages.nodes.toasts.syncQueuedOffline"), nil)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	if err := a.nodeService.SyncAgentNode(ctx, id); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.nodes.toasts.synced"), nil)
}

func (a *NodeController) getWebCert(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if _, err := a.nodeService.GetById(id); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	certFile, _ := a.settingService.GetCertFile()
	keyFile, _ := a.settingService.GetKeyFile()
	jsonObj(c, &runtime.WebCertFiles{
		WebCertFile: certFile,
		WebKeyFile:  keyFile,
	}, nil)
}

func (a *NodeController) getXrayVersions(c *gin.Context) {
	versions, err := a.serverService.GetXrayVersionsCached()
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, versions, nil)
}

func (a *NodeController) installNodeXray(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req struct {
		Version string `json:"version" form:"version"`
	}
	if err := c.ShouldBind(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 120*time.Second)
	defer cancel()
	updated, err := a.nodeService.UpgradeAgentXray(ctx, id, req.Version)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.nodes.toasts.xrayUpgraded"), updated, nil)
}

func (a *NodeController) upgradeNodeAgent(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 6*time.Minute)
	defer cancel()
	updated, err := a.nodeService.UpgradeAgent(ctx, id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已下发 Agent 升级，节点将自动重启并重连", updated, nil)
}

func (a *NodeController) upgradeNodeAgentsBatch(c *gin.Context) {
	var req service.AgentUpgradeBatchRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
			return
		}
	}
	res, err := a.nodeService.StartAgentUpgradeBatch(req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已启动 Agent 分批升级任务", res, nil)
}

func (a *NodeController) getAgentUpgradeBatchStatus(c *gin.Context) {
	res, err := a.nodeService.GetAgentUpgradeBatchStatus(c.Query("batchId"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, res, nil)
}

func (a *NodeController) retryNodeAgentsUpgradeBatch(c *gin.Context) {
	var req service.AgentUpgradeBatchRetryRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
			return
		}
	}
	res, err := a.nodeService.RetryAgentUpgradeBatch(req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已重新派发失败节点进行分批升级", res, nil)
}

func (a *NodeController) updateNodeMasterEndpoints(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	reqHost, reqTLS := requestOriginForAgent(c)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	updated, err := a.nodeService.UpdateAgentMasterEndpoints(ctx, id, reqHost, reqTLS)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已下发新接入地址，节点正在重连切换", updated, nil)
}

func (a *NodeController) updateAllNodesMasterEndpoints(c *gin.Context) {
	reqHost, reqTLS := requestOriginForAgent(c)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	defer cancel()
	res, err := a.nodeService.UpdateAllOnlineAgentsMasterEndpoints(ctx, reqHost, reqTLS)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已完成在线节点接入地址批量下发", res, nil)
}

func (a *NodeController) getNodeXraySettings(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	res, err := a.nodeService.GetNodeXraySetting(id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, res, nil)
}

func (a *NodeController) saveNodeXraySettings(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req service.NodeXraySettingInput
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 35*time.Second)
	defer cancel()
	res, err := a.nodeService.SaveNodeXraySetting(ctx, id, req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, res.Message, res, nil)
}

func (a *NodeController) testNodeConfig(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req service.NodeXraySettingInput
	var opt *service.NodeXraySettingInput
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
			return
		}
		opt = &req
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	res, err := a.nodeService.TestNodeConfig(ctx, id, opt)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, res, nil)
}

func (a *NodeController) testNodeOutbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req service.NodeOutboundTestInput
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 35*time.Second)
	defer cancel()
	res, err := a.nodeService.TestNodeOutbound(ctx, id, req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, res, nil)
}

func (a *NodeController) scanNodeReality(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req struct {
		Targets   string `json:"targets" form:"targets"`
		Port      int    `json:"port" form:"port"`
		TimeoutMs int    `json:"timeoutMs" form:"timeoutMs"`
	}
	_ = c.ShouldBind(&req)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
	defer cancel()
	res, err := a.nodeService.ScanNodeReality(ctx, id, req.Targets, req.Port, req.TimeoutMs)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, res, nil)
}

func (a *NodeController) getNodeLogs(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	kind := c.DefaultQuery("kind", "all")
	lines, _ := strconv.Atoi(c.DefaultQuery("lines", "100"))
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	res, err := a.nodeService.GetNodeLogs(ctx, id, kind, lines)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, res, nil)
}

func (a *NodeController) restartNodeXray(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	if err := a.nodeService.RestartNodeXray(ctx, id); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, "Xray 已重启", nil)
}

func (a *NodeController) resetNodePeriodTraffic(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	updated, err := a.nodeService.ResetNodePeriodTraffic(ctx, id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已重置节点本周期流量统计", updated, nil)
}

func (a *NodeController) getNodeFirewall(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	view, err := a.nodeService.GetNodeFirewallView(ctx, id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, view, nil)
}

func (a *NodeController) saveNodeFirewallSettings(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req service.NodeFirewallSettingsInput
	if err := bindJSONOrForm(c, &req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	updated, err := a.nodeService.UpdateNodeFirewallSettings(id, req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "防火墙策略已保存，请核对下方变更并下发应用", updated, nil)
}

func (a *NodeController) addNodeFirewallRule(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req service.FirewallRuleInput
	if err := bindJSONOrForm(c, &req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	row, err := a.nodeService.AddFirewallRule(id, req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已添加自定义防火墙规则", row, nil)
}

func (a *NodeController) updateNodeFirewallRule(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ruleID, err := strconv.Atoi(c.Param("ruleId"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req service.FirewallRuleInput
	if err := bindJSONOrForm(c, &req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	row, err := a.nodeService.UpdateFirewallRule(id, ruleID, req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已更新自定义防火墙规则", row, nil)
}

func (a *NodeController) delNodeFirewallRule(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ruleID, err := strconv.Atoi(c.Param("ruleId"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if err := a.nodeService.DeleteFirewallRule(id, ruleID); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, "已删除自定义防火墙规则", nil)
}

func (a *NodeController) reorderNodeFirewallRules(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req struct {
		OrderedIDs []int `json:"orderedIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if err := a.nodeService.ReorderFirewallRules(id, req.OrderedIDs); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, "已保存规则排序", nil)
}

func (a *NodeController) applyNodeFirewall(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req struct {
		RollbackSecs int `json:"rollbackSecs" form:"rollbackSecs"`
	}
	_ = bindJSONOrForm(c, &req)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	res, err := a.nodeService.ApplyNodeFirewall(ctx, id, req.RollbackSecs, false)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	msg := "已下发防火墙规则，请在倒计时结束前点击「确认保留」"
	if res.RollbackDeadline == 0 {
		msg = "已清理并停用节点防火墙规则集"
	}
	jsonMsgObj(c, msg, res, nil)
}

func (a *NodeController) takeoverNodeFirewall(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req struct {
		RollbackSecs int `json:"rollbackSecs" form:"rollbackSecs"`
	}
	_ = bindJSONOrForm(c, &req)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 35*time.Second)
	defer cancel()
	res, err := a.nodeService.TakeoverNodeUFW(ctx, id, req.RollbackSecs)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已导入 UFW 规则并切换至 nftables，请确认保留", res, nil)
}

func (a *NodeController) confirmNodeFirewall(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var req struct {
		Hash string `json:"hash" form:"hash"`
	}
	_ = bindJSONOrForm(c, &req)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	res, err := a.nodeService.ConfirmNodeFirewall(ctx, id, req.Hash)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已确认保留当前节点防火墙规则集", res, nil)
}

func (a *NodeController) rollbackNodeFirewall(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	res, err := a.nodeService.RollbackNodeFirewall(ctx, id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, "已回滚至上一版防火墙规则集", res, nil)
}

func (a *NodeController) saveNodeTopoPositions(c *gin.Context) {
	var req struct {
		Positions []service.NodeTopoPositionItem `json:"positions"`
		Reset     bool                           `json:"reset"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if err := a.nodeService.UpdateTopoPositions(req.Positions, req.Reset); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	msg := "已保存拓扑节点位置"
	if req.Reset {
		msg = "已恢复拓扑自动布局"
	}
	jsonMsg(c, msg, nil)
}
