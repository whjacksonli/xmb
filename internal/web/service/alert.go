package service

import (
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

type PanelAlert struct {
	ID       string `json:"id" example:"node-off-2"`
	Level    string `json:"level" example:"danger"`
	Category string `json:"category" example:"node"`
	Text     string `json:"text" example:"JP-20 当前处于离线状态"`
	To       string `json:"to" example:"/nodes/2"`
}

type AlertService struct{}

func (s *AlertService) List(now time.Time) ([]PanelAlert, error) {
	db := database.GetDB()
	if db == nil {
		return []PanelAlert{}, nil
	}
	nodes, err := (&NodeService{}).GetAll()
	if err != nil {
		return nil, err
	}
	forwards, err := (&ForwardService{}).List(ForwardListFilter{})
	if err != nil {
		return nil, err
	}
	return s.ListWithSnapshots(now, nodes, forwards)
}

func (s *AlertService) ListWithSnapshots(now time.Time, nodes []*model.Node, forwards []*model.Forward) ([]PanelAlert, error) {
	db := database.GetDB()
	if db == nil {
		return []PanelAlert{}, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowMs := now.UnixMilli()

	if nodes == nil {
		var err error
		nodes, err = (&NodeService{}).GetAll()
		if err != nil {
			return nil, err
		}
	}
	if forwards == nil {
		var err error
		forwards, err = (&ForwardService{}).List(ForwardListFilter{})
		if err != nil {
			return nil, err
		}
	}

	var dangerAlerts []PanelAlert
	var warnAlerts []PanelAlert
	push := func(a PanelAlert) {
		if a.Level == "danger" {
			dangerAlerts = append(dangerAlerts, a)
		} else {
			warnAlerts = append(warnAlerts, a)
		}
	}

	for _, n := range nodes {
		if n == nil || !n.Enable || n.IsExternal() {
			continue
		}
		if n.Status == "upgrade_required" {
			push(PanelAlert{
				ID:       fmt.Sprintf("node-upg-%d", n.Id),
				Level:    "warn",
				Category: "node",
				Text:     fmt.Sprintf("%s：Agent 协议版本过旧，需要重装升级", n.Name),
				To:       fmt.Sprintf("/nodes/%d/logs", n.Id),
			})
		} else if !n.IsLocal() && n.Status != "online" {
			msg := fmt.Sprintf("%s 当前处于离线状态", n.Name)
			if strings.TrimSpace(n.LastError) != "" {
				msg = fmt.Sprintf("%s 当前处于离线状态（%s）", n.Name, strings.TrimSpace(n.LastError))
			}
			push(PanelAlert{
				ID:       fmt.Sprintf("node-off-%d", n.Id),
				Level:    "danger",
				Category: "node",
				Text:     msg,
				To:       fmt.Sprintf("/nodes/%d", n.Id),
			})
		} else {
			if strings.TrimSpace(n.LastError) != "" {
				push(PanelAlert{
					ID:       fmt.Sprintf("node-sync-%d", n.Id),
					Level:    "danger",
					Category: "node",
					Text:     fmt.Sprintf("%s 同步失败：%s", n.Name, strings.TrimSpace(n.LastError)),
					To:       fmt.Sprintf("/nodes/%d", n.Id),
				})
			}
			if !n.IsLocal() && n.XrayState != "" && n.XrayState != "running" {
				msg := fmt.Sprintf("%s Xray 未处于运行状态（%s）", n.Name, n.XrayState)
				if strings.TrimSpace(n.XrayError) != "" {
					msg = fmt.Sprintf("%s Xray 异常：%s", n.Name, strings.TrimSpace(n.XrayError))
				}
				push(PanelAlert{
					ID:       fmt.Sprintf("node-xray-%d", n.Id),
					Level:    "danger",
					Category: "node",
					Text:     msg,
					To:       fmt.Sprintf("/nodes/%d/logs", n.Id),
				})
			}
		}

		if !n.IsLocal() {
			switch n.AgentUpgradeState {
			case AgentUpgradeStateUnsupported:
				push(PanelAlert{
					ID:       fmt.Sprintf("node-agent-upg-%d", n.Id),
					Level:    "warn",
					Category: "node",
					Text:     fmt.Sprintf("%s：Agent 版本 %s 不支持自动升级，请重跑一次安装命令升至 %s", n.Name, n.AgentVersion, n.AgentUpgradeTarget),
					To:       fmt.Sprintf("/nodes/%d/logs", n.Id),
				})
			case AgentUpgradeStateFailed:
				msg := fmt.Sprintf("%s：Agent 升级到 %s 失败", n.Name, n.AgentUpgradeTarget)
				if strings.TrimSpace(n.AgentUpgradeError) != "" {
					msg = fmt.Sprintf("%s（%s）", msg, strings.TrimSpace(n.AgentUpgradeError))
				}
				push(PanelAlert{
					ID:       fmt.Sprintf("node-agent-upg-%d", n.Id),
					Level:    "danger",
					Category: "node",
					Text:     msg,
					To:       fmt.Sprintf("/nodes/%d/logs", n.Id),
				})
			}
		}

		if n.QuotaBytes > 0 {
			used := n.PeriodTrafficUsed()
			if n.QuotaExceeded || used >= n.QuotaBytes {
				pct := max(100, int(used*100/n.QuotaBytes))
				text := fmt.Sprintf("%s 月流量已达 %d%%（已触及 100%% 额度上限）", n.Name, pct)
				if n.QuotaExceeded {
					text = fmt.Sprintf("%s 月流量已达 %d%%，已自动停用该节点入站与转发", n.Name, pct)
				}
				push(PanelAlert{
					ID:       fmt.Sprintf("node-quota-%d", n.Id),
					Level:    "danger",
					Category: "node",
					Text:     text,
					To:       fmt.Sprintf("/nodes/%d", n.Id),
				})
			} else if used*100 >= n.QuotaBytes*95 {
				pct := int(used * 100 / n.QuotaBytes)
				push(PanelAlert{
					ID:       fmt.Sprintf("node-quota-%d", n.Id),
					Level:    "danger",
					Category: "node",
					Text:     fmt.Sprintf("%s 月流量已达 %d%%（超过 95%% 告警阈值）", n.Name, pct),
					To:       fmt.Sprintf("/nodes/%d", n.Id),
				})
			} else if used*100 >= n.QuotaBytes*80 {
				pct := int(used * 100 / n.QuotaBytes)
				push(PanelAlert{
					ID:       fmt.Sprintf("node-quota-%d", n.Id),
					Level:    "warn",
					Category: "node",
					Text:     fmt.Sprintf("%s 月流量已达 %d%%（超过 80%% 预警阈值）", n.Name, pct),
					To:       fmt.Sprintf("/nodes/%d", n.Id),
				})
			}
		}
	}

	const threeDaysMs = int64(3 * 86400 * 1000)

	for _, f := range forwards {
		if f == nil || !f.Enable {
			continue
		}
		relayName := strings.TrimSpace(f.RelayNodeName)
		if relayName == "" {
			relayName = fmt.Sprintf("#%d", f.RelayNodeID)
		}
		label := fmt.Sprintf("%s:%d", relayName, f.ListenPort)

		if f.AutoDisabled {
			push(PanelAlert{
				ID:       fmt.Sprintf("fwd-auto-%d", f.Id),
				Level:    "warn",
				Category: "forward",
				Text:     fmt.Sprintf("转发端口 %s 因流量超额或到期已自动停用", label),
				To:       "/forwards",
			})
			continue
		}

		if reason := strings.TrimSpace(f.UpstreamBrokenReason); reason != "" {
			level := "warn"
			if strings.Contains(reason, "删除") || strings.Contains(reason, "环路") {
				level = "danger"
			}
			push(PanelAlert{
				ID:       fmt.Sprintf("fwd-chain-%d", f.Id),
				Level:    level,
				Category: "forward",
				Text:     fmt.Sprintf("转发端口 %s 链路异常：%s", label, reason),
				To:       "/forwards",
			})
		}

		if f.ConsecutiveFails >= 3 {
			targetLabel := strings.TrimSpace(f.LandingNodeName)
			if targetLabel == "" {
				targetLabel = f.TargetHost
			}
			push(PanelAlert{
				ID:       fmt.Sprintf("fwd-probe-%d", f.Id),
				Level:    "danger",
				Category: "probe",
				Text:     fmt.Sprintf("转发线路 %s → %s 连续 %d 次探测失败", label, targetLabel, f.ConsecutiveFails),
				To:       "/topology",
			})
		}

		if f.TotalBytes > 0 {
			used := max(int64(0), f.Up) + max(int64(0), f.Down)
			if used*100 >= f.TotalBytes*90 {
				pct := int(used * 100 / f.TotalBytes)
				level := "warn"
				if used*100 >= f.TotalBytes*98 {
					level = "danger"
				}
				push(PanelAlert{
					ID:       fmt.Sprintf("fwd-quota-%d", f.Id),
					Level:    level,
					Category: "forward",
					Text:     fmt.Sprintf("转发端口 %s 流量已用 %d%%", label, pct),
					To:       "/forwards",
				})
			}
		}

		if f.ExpiryTime > nowMs && f.ExpiryTime-nowMs <= threeDaysMs {
			daysLeft := max(1, int(math.Ceil(float64(f.ExpiryTime-nowMs)/(86400*1000))))
			push(PanelAlert{
				ID:       fmt.Sprintf("fwd-exp-%d", f.Id),
				Level:    "warn",
				Category: "forward",
				Text:     fmt.Sprintf("转发端口 %s 将在 %d 天内到期", label, daysLeft),
				To:       "/forwards",
			})
		}
	}

	type expiringClientRow struct {
		ID              int    `gorm:"column:id"`
		Email           string `gorm:"column:email"`
		Comment         string `gorm:"column:comment"`
		EffectiveExpiry int64  `gorm:"column:effective_expiry"`
	}
	var expiringClients []expiringClientRow
	deadlineMs := nowMs + threeDaysMs
	clientQueryErr := db.Table("clients").
		Select("clients.id AS id, clients.email AS email, clients.comment AS comment, "+
			"CASE WHEN COALESCE(ct.expiry_time, 0) <> 0 THEN ct.expiry_time ELSE clients.expiry_time END AS effective_expiry").
		Joins("LEFT JOIN client_traffics ct ON ct.email = clients.email").
		Where("clients.enable = ? AND COALESCE(ct.enable, ?) = ? AND "+
			"((COALESCE(ct.expiry_time, 0) > ? AND COALESCE(ct.expiry_time, 0) <= ?) OR "+
			"(COALESCE(ct.expiry_time, 0) = 0 AND clients.expiry_time > ? AND clients.expiry_time <= ?))",
			true, true, true, nowMs, deadlineMs, nowMs, deadlineMs).
		Order("effective_expiry ASC, clients.id ASC").
		Limit(50).
		Scan(&expiringClients).Error
	if clientQueryErr == nil {
		for _, c := range expiringClients {
			daysLeft := max(1, int(math.Ceil(float64(c.EffectiveExpiry-nowMs)/(86400*1000))))
			display := c.Email
			if comment := strings.TrimSpace(c.Comment); comment != "" {
				display = fmt.Sprintf("%s（%s）", c.Email, comment)
			}
			push(PanelAlert{
				ID:       fmt.Sprintf("client-exp-%d", c.ID),
				Level:    "warn",
				Category: "client",
				Text:     fmt.Sprintf("用户 %s 将在 %d 天内到期", display, daysLeft),
				To:       fmt.Sprintf("/users?search=%s", url.QueryEscape(c.Email)),
			})
		}
	}

	out := make([]PanelAlert, 0, len(dangerAlerts)+len(warnAlerts))
	out = append(out, dangerAlerts...)
	out = append(out, warnAlerts...)
	return out, nil
}

func BroadcastAlertsIfConnected() {
	FlushPanelBroadcastNow(panelBroadcastAlerts)
}
