package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/util/netsafe"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

type ForwardService struct{}

type ForwardListFilter struct {
	NodeID        int
	RelayNodeID   int
	LandingNodeID int
}

type ForwardFormInput struct {
	RelayNodeID      int                          `json:"relayNodeId" form:"relayNodeId" example:"2"`
	ListenPort       int                          `json:"listenPort" form:"listenPort" example:"30012"`
	Network          string                       `json:"network" form:"network" example:"tcp,udp"`
	TargetInboundID  *int                         `json:"targetInboundId,omitempty" form:"targetInboundId"`
	TargetForwardID  *int                         `json:"targetForwardId,omitempty" form:"targetForwardId"`
	TargetHost       string                       `json:"targetHost" form:"targetHost" example:"jp1.example.com"`
	TargetPort       int                          `json:"targetPort" form:"targetPort" example:"443"`
	TargetHostCustom *bool                        `json:"targetHostCustom,omitempty" form:"targetHostCustom"`
	ExternalLink     string                       `json:"externalLink,omitempty" form:"externalLink"`
	XhttpSubConfig   *model.ForwardXhttpSubConfig `json:"xhttpSubConfig,omitempty"`
	SubRemark        string                       `json:"subRemark,omitempty" form:"subRemark"`
	SubSortIndex     *int                         `json:"subSortIndex,omitempty" form:"subSortIndex"`
	Remark           string                       `json:"remark" form:"remark" example:"专线转发"`
	ClientID         *int                         `json:"clientId,omitempty" form:"clientId"`
	TotalBytes       int64                        `json:"totalBytes" form:"totalBytes"`
	ExpiryTime       int64                        `json:"expiryTime" form:"expiryTime"`
	Enable           *bool                        `json:"enable,omitempty" form:"enable"`
	ForceDirectSub   *bool                        `json:"forceDirectSub,omitempty" form:"forceDirectSub"`
}

type ForwardShareLink struct {
	ClientID    int    `json:"clientId" example:"1"`
	ClientEmail string `json:"clientEmail" example:"alice@example.com"`
	Remark      string `json:"remark" example:"RFC → JP-20"`
	Link        string `json:"link" example:"vless://..."`
}

type ForwardBulkSkip struct {
	Id     int    `json:"id" example:"1"`
	Reason string `json:"reason" example:"端口冲突"`
}

type ForwardBulkInput struct {
	Ids               []int  `json:"ids"`
	Action            string `json:"action" example:"renew"`
	AddDays           int    `json:"addDays,omitempty"`
	AddBytes          int64  `json:"addBytes,omitempty"`
	TargetRelayNodeID int    `json:"targetRelayNodeId,omitempty"`
	AutoReassignPort  bool   `json:"autoReassignPort,omitempty"`
}

type ForwardBulkResult struct {
	Updated int               `json:"updated" example:"3"`
	Skipped []ForwardBulkSkip `json:"skipped"`
}

func normalizeForwardNetwork(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tcp":
		return "tcp"
	case "udp":
		return "udp"
	case "tcp,udp", "udp,tcp", "both", "":
		return "tcp,udp"
	default:
		return "tcp,udp"
	}
}

func normalizeForwardTargetHost(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", common.NewError("目标地址不能为空")
	}
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		ip := net.ParseIP(trimmed[1 : len(trimmed)-1])
		if ip == nil {
			return "", common.NewError("无效的 IPv6 目标地址")
		}
		return ip.String(), nil
	}
	if ip := net.ParseIP(trimmed); ip != nil {
		return ip.String(), nil
	}
	norm, err := netsafe.NormalizeHost(trimmed)
	if err != nil {
		return "", common.NewError("目标地址格式无效: ", err.Error())
	}
	return norm, nil
}

func resolveInboundTargetEndpoint(ib *model.Inbound, landingNode *model.Node, relayNodeID int) (string, int, error) {
	if ib == nil {
		return "", 0, common.NewError("目标入站不存在")
	}
	if ib.Port < 1 || ib.Port > 65535 {
		return "", 0, common.NewError("目标入站端口无效")
	}
	var host string
	if ib.ShareAddrStrategy == "custom" && strings.TrimSpace(ib.ShareAddr) != "" {
		host = strings.TrimSpace(ib.ShareAddr)
	}
	if host == "" && landingNode != nil {
		host = landingNode.EffectivePublicHost()
	}
	if host == "" && landingNode != nil && landingNode.Id == relayNodeID {
		host = "127.0.0.1"
	}
	if host == "" && !isAnyListen(strings.TrimSpace(ib.Listen)) {
		host = strings.TrimSpace(ib.Listen)
	}
	if host == "" {
		return "", 0, common.NewError("落地节点尚未配置对外连接地址（PublicHost / Address），请先完善落地节点信息或手动填写目标地址")
	}
	normHost, err := normalizeForwardTargetHost(host)
	if err != nil {
		return "", 0, err
	}
	return normHost, ib.Port, nil
}

func shouldAutoDisableForward(totalBytes int64, up int64, down int64, expiryTime int64, nowMs int64) bool {
	if totalBytes > 0 && up+down >= totalBytes {
		return true
	}
	if expiryTime > 0 && expiryTime <= nowMs {
		return true
	}
	return false
}

func parseForwardIDFromTag(tag string) (int, bool) {
	suffix, ok := strings.CutPrefix(tag, "fwd-")
	if !ok || suffix == "" {
		return 0, false
	}
	id, err := strconv.Atoi(suffix)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func (s *ForwardService) List(filter ForwardListFilter) ([]*model.Forward, error) {
	db := database.GetDB()
	var rows []*model.Forward
	q := db.Model(&model.Forward{})
	allLoaded := filter.RelayNodeID <= 0
	if filter.RelayNodeID > 0 {
		q = q.Where("relay_node_id = ?", filter.RelayNodeID)
	}
	if err := q.Order("id DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	if err := s.enrichForwardsScope(db, rows, allLoaded); err != nil {
		return nil, err
	}
	if filter.LandingNodeID > 0 {
		filtered := make([]*model.Forward, 0, len(rows))
		for _, f := range rows {
			if f.LandingNodeID == filter.LandingNodeID || f.TerminalNodeID == filter.LandingNodeID {
				filtered = append(filtered, f)
			}
		}
		rows = filtered
	}
	if filter.NodeID > 0 {
		filtered := make([]*model.Forward, 0, len(rows))
		for _, f := range rows {
			if f.RelayNodeID == filter.NodeID || f.LandingNodeID == filter.NodeID || f.TerminalNodeID == filter.NodeID {
				filtered = append(filtered, f)
			}
		}
		rows = filtered
	}
	if rows == nil {
		rows = []*model.Forward{}
	}
	return rows, nil
}

func (s *ForwardService) GetByID(id int) (*model.Forward, error) {
	db := database.GetDB()
	var row model.Forward
	if err := db.Where("id = ?", id).First(&row).Error; err != nil {
		return nil, err
	}
	list := []*model.Forward{&row}
	if err := s.enrichForwards(db, list); err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *ForwardService) enrichForwards(db *gorm.DB, rows []*model.Forward) error {
	return s.enrichForwardsScope(db, rows, false)
}

func (s *ForwardService) enrichForwardsScope(db *gorm.DB, rows []*model.Forward, allLoaded bool) error {
	if len(rows) == 0 {
		return nil
	}

	allFwdsByID := make(map[int]*model.Forward, len(rows))
	for _, r := range rows {
		allFwdsByID[r.Id] = r
	}
	if !allLoaded {
		if err := loadMissingForwardChainHops(db, allFwdsByID); err != nil {
			return err
		}
	}

	nodeIDSet := make(map[int]struct{})
	inboundIDSet := make(map[int]struct{})
	clientIDSet := make(map[int]struct{})
	for _, r := range allFwdsByID {
		if r.RelayNodeID > 0 {
			nodeIDSet[r.RelayNodeID] = struct{}{}
		}
		if r.TargetInboundID != nil && *r.TargetInboundID > 0 {
			inboundIDSet[*r.TargetInboundID] = struct{}{}
		}
		if r.ClientID != nil && *r.ClientID > 0 {
			clientIDSet[*r.ClientID] = struct{}{}
		}
	}

	localID := database.LocalNodeID()
	inboundsByID := make(map[int]*model.Inbound, len(inboundIDSet))
	if len(inboundIDSet) > 0 {
		ids := make([]int, 0, len(inboundIDSet))
		for id := range inboundIDSet {
			ids = append(ids, id)
		}
		var inbounds []model.Inbound
		if err := db.Select("id", "remark", "tag", "protocol", "port", "enable", "node_id", "up", "down").Where("id IN ?", ids).Find(&inbounds).Error; err != nil {
			return err
		}
		for i := range inbounds {
			ib := &inbounds[i]
			inboundsByID[ib.Id] = ib
			nid := localID
			if ib.NodeID != nil && *ib.NodeID > 0 {
				nid = *ib.NodeID
			}
			if nid > 0 {
				nodeIDSet[nid] = struct{}{}
			}
		}
	}

	nodesByID := make(map[int]*model.Node, len(nodeIDSet))
	if len(nodeIDSet) > 0 {
		ids := make([]int, 0, len(nodeIDSet))
		for id := range nodeIDSet {
			ids = append(ids, id)
		}
		var nodes []model.Node
		if err := db.Where("id IN ?", ids).Find(&nodes).Error; err != nil {
			return err
		}
		for i := range nodes {
			nodesByID[nodes[i].Id] = &nodes[i]
		}
	}

	clientsByID := make(map[int]string, len(clientIDSet))
	if len(clientIDSet) > 0 {
		ids := make([]int, 0, len(clientIDSet))
		for id := range clientIDSet {
			ids = append(ids, id)
		}
		var clients []model.ClientRecord
		if err := db.Select("id", "email").Where("id IN ?", ids).Find(&clients).Error; err != nil {
			return err
		}
		for _, c := range clients {
			clientsByID[c.Id] = c.Email
		}
	}

	probesByFwd := SnapshotForwardProbes()
	liveUpByFwd, liveDownByFwd := snapshotForwardLiveSpeeds()

	nodeDisplay := func(nodeID int) string {
		if n := nodesByID[nodeID]; n != nil && strings.TrimSpace(n.Name) != "" {
			return strings.TrimSpace(n.Name)
		}
		return fmt.Sprintf("#%d", nodeID)
	}
	landingDisplay := func(n *model.Node, ib *model.Inbound) string {
		if n != nil && strings.TrimSpace(n.Name) != "" {
			return strings.TrimSpace(n.Name)
		}
		if ib != nil && strings.TrimSpace(ib.Remark) != "" {
			return strings.TrimSpace(ib.Remark)
		}
		if ib != nil {
			return ib.Tag
		}
		return ""
	}

	for _, r := range rows {
		r.Tag = r.InboundTag()
		r.XhttpSubConfig = r.ParsedXhttpSubConfig()
		if r.SubSortIndex == model.ForwardExplicitFirstSortIndex || r.SubSortIndex < 1 {
			r.SubSortIndex = 1
		}
		r.LiveUp = liveUpByFwd[r.Id]
		r.LiveDown = liveDownByFwd[r.Id]
		if snap, ok := probesByFwd[r.Id]; ok {
			r.LatencyMs = snap.LatencyMs
			r.LossPct = snap.LossPct
			r.ConsecutiveFails = snap.ConsecutiveFails
			r.ProbeSamples = snap.ProbeSamples
		} else {
			r.ProbeSamples = []model.ForwardProbeSample{}
		}

		relay := nodesByID[r.RelayNodeID]
		if relay != nil {
			r.RelayNodeName = relay.Name
			r.RelayNodeMode = relay.Mode
			r.RelayCountryCode = relay.CountryCode
			r.RelayPublicHost = relay.EffectivePublicHost()
		}
		isExternalRelay := relay != nil && relay.IsExternal()
		hasDownstreamSample := false
		if r.ClientID != nil && *r.ClientID > 0 {
			r.ClientEmail = clientsByID[*r.ClientID]
		}

		hopNames := []string{nodeDisplay(r.RelayNodeID)}

		if r.TargetInboundID != nil && *r.TargetInboundID > 0 {
			ib := inboundsByID[*r.TargetInboundID]
			if ib == nil {
				r.UpstreamBrokenReason = "关联的目标入站已被删除"
			} else {
				r.TargetInboundRemark = ib.Remark
				if r.TargetInboundRemark == "" {
					r.TargetInboundRemark = ib.Tag
				}
				r.TargetInboundProtocol = string(ib.Protocol)
				nid := localID
				if ib.NodeID != nil && *ib.NodeID > 0 {
					nid = *ib.NodeID
				}
				r.LandingNodeID = nid
				r.TerminalInboundID = ib.Id
				r.TerminalNodeID = nid
				landing := nodesByID[nid]
				if landing != nil {
					r.LandingNodeName = landing.Name
					r.LandingCountryCode = landing.CountryCode
					r.TerminalNodeName = landing.Name
					if !landing.Enable {
						r.UpstreamBrokenReason = fmt.Sprintf("目标节点 %s 已停用", landing.Name)
					} else if landing.QuotaExceeded {
						r.UpstreamBrokenReason = fmt.Sprintf("目标节点 %s 月流量超额已暂停", landing.Name)
					}
				}
				if !ib.Enable && r.UpstreamBrokenReason == "" {
					r.UpstreamBrokenReason = fmt.Sprintf("目标入站 %s 已停用", r.TargetInboundRemark)
				}
				disp := landingDisplay(landing, ib)
				if disp != "" {
					hopNames = append(hopNames, disp)
				}
				if isExternalRelay {
					r.DownstreamUp = ib.Up
					r.DownstreamDown = ib.Down
					r.DownstreamSource = disp
				}
			}
		} else if r.TargetForwardID != nil && *r.TargetForwardID > 0 {
			chain := walkForwardChain(r, func(fid int) *model.Forward {
				return allFwdsByID[fid]
			})
			if len(chain.Hops) < 2 {
				if chain.Cycle {
					r.UpstreamBrokenReason = "转发链路存在环路"
				} else {
					r.UpstreamBrokenReason = "关联的下一跳转发规则已被删除"
				}
			} else {
				next := chain.Hops[1]
				r.TargetForwardListenPort = next.ListenPort
				r.TargetForwardRemark = strings.TrimSpace(next.Remark)
				if r.TargetForwardRemark == "" {
					r.TargetForwardRemark = next.InboundTag()
				}
				r.LandingNodeID = next.RelayNodeID
				if nextNode := nodesByID[next.RelayNodeID]; nextNode != nil {
					r.LandingNodeName = nextNode.Name
					r.LandingCountryCode = nextNode.CountryCode
				}

				for _, step := range chain.Hops[1:] {
					stepNode := nodesByID[step.RelayNodeID]
					stepNodeName := nodeDisplay(step.RelayNodeID)
					hopNames = append(hopNames, stepNodeName)

					if isExternalRelay && !hasDownstreamSample && stepNode != nil && !stepNode.IsExternal() {
						r.DownstreamUp = step.Up
						r.DownstreamDown = step.Down
						r.DownstreamSource = fmt.Sprintf("%s:%d", stepNodeName, step.ListenPort)
						hasDownstreamSample = true
					}

					if r.UpstreamBrokenReason == "" {
						if stepNode != nil && !stepNode.Enable {
							r.UpstreamBrokenReason = fmt.Sprintf("下游节点 %s 已停用", stepNodeName)
						} else if stepNode != nil && stepNode.QuotaExceeded {
							r.UpstreamBrokenReason = fmt.Sprintf("下游节点 %s 月流量超额已暂停", stepNodeName)
						} else if !step.Enable {
							r.UpstreamBrokenReason = fmt.Sprintf("下游转发 %s:%d 已停用", stepNodeName, step.ListenPort)
						} else if step.AutoDisabled {
							r.UpstreamBrokenReason = fmt.Sprintf("下游转发 %s:%d 因超额或到期已自动停用", stepNodeName, step.ListenPort)
						}
					}
				}

				if chain.Cycle {
					r.UpstreamBrokenReason = "转发链路存在环路"
				} else if chain.MissingTargetFwdID > 0 {
					if r.UpstreamBrokenReason == "" {
						r.UpstreamBrokenReason = "下游关联的转发规则已被删除"
					}
				} else if chain.DepthExceeded {
					if r.UpstreamBrokenReason == "" {
						r.UpstreamBrokenReason = "转发链路跳数超出上限"
					}
				} else if chain.TerminalInboundID > 0 {
					ib := inboundsByID[chain.TerminalInboundID]
					if ib == nil {
						if r.UpstreamBrokenReason == "" {
							r.UpstreamBrokenReason = "末端落地入站已被删除"
						}
					} else {
						r.TerminalInboundID = ib.Id
						r.TargetInboundRemark = ib.Remark
						if r.TargetInboundRemark == "" {
							r.TargetInboundRemark = ib.Tag
						}
						r.TargetInboundProtocol = string(ib.Protocol)
						termNID := localID
						if ib.NodeID != nil && *ib.NodeID > 0 {
							termNID = *ib.NodeID
						}
						r.TerminalNodeID = termNID
						termNode := nodesByID[termNID]
						if termNode != nil {
							r.TerminalNodeName = termNode.Name
							if r.UpstreamBrokenReason == "" {
								if !termNode.Enable {
									r.UpstreamBrokenReason = fmt.Sprintf("末端节点 %s 已停用", termNode.Name)
								} else if termNode.QuotaExceeded {
									r.UpstreamBrokenReason = fmt.Sprintf("末端节点 %s 月流量超额已暂停", termNode.Name)
								}
							}
						}
						if !ib.Enable && r.UpstreamBrokenReason == "" {
							r.UpstreamBrokenReason = fmt.Sprintf("末端落地入站 %s 已停用", r.TargetInboundRemark)
						}
						disp := landingDisplay(termNode, ib)
						if disp != "" {
							hopNames = append(hopNames, disp)
						}
						if isExternalRelay && !hasDownstreamSample {
							r.DownstreamUp = ib.Up
							r.DownstreamDown = ib.Down
							r.DownstreamSource = disp
							hasDownstreamSample = true
						}
					}
				} else {
					last := chain.Hops[len(chain.Hops)-1]
					if chain.TerminalExternalFwd != nil {
						if parsed, pErr := ParseExternalProxyURI(chain.TerminalExternalFwd.ExternalLink); pErr == nil {
							r.TerminalExternalProtocol = parsed.Protocol
						}
					}
					if strings.TrimSpace(last.Remark) != "" {
						hopNames = append(hopNames, strings.TrimSpace(last.Remark))
					} else if strings.TrimSpace(last.TargetHost) != "" && last.TargetPort > 0 {
						hopNames = append(hopNames, fmt.Sprintf("%s:%d", last.TargetHost, last.TargetPort))
					}
				}
			}
		} else {
			if strings.TrimSpace(r.ExternalLink) != "" {
				if parsed, pErr := ParseExternalProxyURI(r.ExternalLink); pErr == nil {
					r.TerminalExternalProtocol = parsed.Protocol
				}
			}
			if strings.TrimSpace(r.TargetHost) != "" && r.TargetPort > 0 {
				hopNames = append(hopNames, fmt.Sprintf("%s:%d", r.TargetHost, r.TargetPort))
			}
		}

		if len(hopNames) >= 2 {
			r.ChainDisplay = strings.Join(hopNames, " → ")
		}
	}
	return nil
}

func resolveForwardTargetEndpoint(tf *model.Forward, tfRelayNode *model.Node) (string, int, error) {
	if tf == nil {
		return "", 0, common.NewError("目标转发规则不存在")
	}
	if tf.ListenPort < 1 || tf.ListenPort > 65535 {
		return "", 0, common.NewError("目标转发监听端口无效")
	}
	host := ""
	if tfRelayNode != nil {
		host = tfRelayNode.EffectivePublicHost()
	}
	if host == "" {
		return "", 0, common.NewError("目标转发所在节点尚未配置对外连接地址（PublicHost / Address），请先完善该节点信息")
	}
	normHost, err := normalizeForwardTargetHost(host)
	if err != nil {
		return "", 0, err
	}
	return normHost, tf.ListenPort, nil
}

func validateForwardNoCycle(
	db *gorm.DB,
	candidateID int,
	candidateRelayNodeID int,
	targetInboundID *int,
	targetForwardID *int,
) error {
	const maxChainDepth = 16
	if candidateID > 0 && targetForwardID != nil && *targetForwardID == candidateID {
		return common.NewError("转发规则不能指向自身（检测到环形转发）")
	}

	var allFwds []model.Forward
	if err := db.Find(&allFwds).Error; err != nil {
		return err
	}
	fwdsByID := make(map[int]model.Forward, len(allFwds)+1)
	upstreamByTargetFwd := make(map[int][]int)
	for _, f := range allFwds {
		if candidateID > 0 && f.Id == candidateID {
			continue
		}
		fwdsByID[f.Id] = f
		if f.TargetForwardID != nil && *f.TargetForwardID > 0 {
			upstreamByTargetFwd[*f.TargetForwardID] = append(upstreamByTargetFwd[*f.TargetForwardID], f.Id)
		}
	}
	synID := candidateID
	if synID <= 0 {
		synID = -1
	}
	cand := model.Forward{
		Id:              synID,
		RelayNodeID:     candidateRelayNodeID,
		TargetInboundID: targetInboundID,
		TargetForwardID: targetForwardID,
	}
	fwdsByID[synID] = cand

	localID := database.LocalNodeID()
	resolveInboundNodeID := func(ibID int) int {
		if ibID <= 0 {
			return 0
		}
		var ib model.Inbound
		if err := db.Select("id", "node_id").Where("id = ?", ibID).First(&ib).Error; err != nil {
			return 0
		}
		if ib.NodeID != nil && *ib.NodeID > 0 {
			return *ib.NodeID
		}
		return localID
	}
	formatNodeChain := func(nodeIDs []int) string {
		if len(nodeIDs) == 0 {
			return ""
		}
		var nodes []model.Node
		nameByID := make(map[int]string, len(nodeIDs))
		if db.Select("id", "name").Where("id IN ?", nodeIDs).Find(&nodes).Error == nil {
			for _, n := range nodes {
				nameByID[n.Id] = strings.TrimSpace(n.Name)
			}
		}
		parts := make([]string, 0, len(nodeIDs))
		for _, nid := range nodeIDs {
			name := nameByID[nid]
			if name == "" {
				name = fmt.Sprintf("#%d", nid)
			}
			parts = append(parts, name)
		}
		return strings.Join(parts, " → ")
	}

	downstreamFwds := []int{synID}
	downstreamNodes := []int{candidateRelayNodeID}
	seenDownFwds := map[int]bool{synID: true}
	var terminalNodeID int

	curr := cand
	for depth := 0; ; depth++ {
		if depth >= maxChainDepth {
			return common.NewError("转发链路跳数超过上限（最多 16 跳），请检查是否存在环路")
		}
		if curr.TargetForwardID != nil && *curr.TargetForwardID > 0 {
			nextID := *curr.TargetForwardID
			if seenDownFwds[nextID] {
				nextFwd, ok := fwdsByID[nextID]
				if ok {
					downstreamNodes = append(downstreamNodes, nextFwd.RelayNodeID)
				}
				return common.NewError("检测到环形转发链路（", formatNodeChain(downstreamNodes), "），禁止创建循环转发")
			}
			nextFwd, ok := fwdsByID[nextID]
			if !ok {
				return common.NewError("目标转发规则不存在")
			}
			seenDownFwds[nextID] = true
			downstreamFwds = append(downstreamFwds, nextID)
			downstreamNodes = append(downstreamNodes, nextFwd.RelayNodeID)
			curr = nextFwd
			continue
		}
		if curr.TargetInboundID != nil && *curr.TargetInboundID > 0 {
			terminalNodeID = resolveInboundNodeID(*curr.TargetInboundID)
		}
		break
	}

	checkFullPathNodes := func(hopNodeIDs []int, termNID int) error {
		if len(hopNodeIDs) < 2 {
			return nil
		}
		fullNodes := make([]int, 0, len(hopNodeIDs)+1)
		fullNodes = append(fullNodes, hopNodeIDs...)
		if termNID > 0 {
			fullNodes = append(fullNodes, termNID)
		}
		seenNode := make(map[int]bool, len(fullNodes))
		for _, nid := range fullNodes {
			if nid <= 0 {
				continue
			}
			if seenNode[nid] {
				return common.NewError("检测到环形转发链路（", formatNodeChain(fullNodes), "），同一条多跳链路中不能重复经过同一节点")
			}
			seenNode[nid] = true
		}
		return nil
	}

	if err := checkFullPathNodes(downstreamNodes, terminalNodeID); err != nil {
		return err
	}

	if candidateID > 0 && len(upstreamByTargetFwd[candidateID]) > 0 {
		var walkUpstream func(currFwdID int, prefixFwds []int, prefixNodes []int) error
		walkUpstream = func(currFwdID int, prefixFwds []int, prefixNodes []int) error {
			if len(prefixFwds) > maxChainDepth {
				return common.NewError("转发链路跳数超过上限（最多 16 跳），请检查是否存在环路")
			}
			parents := upstreamByTargetFwd[currFwdID]
			if len(parents) == 0 {
				revNodes := slices.Clone(prefixNodes)
				slices.Reverse(revNodes)
				combinedNodes := append(revNodes, downstreamNodes...)
				return checkFullPathNodes(combinedNodes, terminalNodeID)
			}
			for _, pid := range parents {
				pFwd, ok := fwdsByID[pid]
				if !ok {
					continue
				}
				if seenDownFwds[pid] || slices.Contains(prefixFwds, pid) {
					revNodes := slices.Clone(append(prefixNodes, pFwd.RelayNodeID))
					slices.Reverse(revNodes)
					combinedNodes := append(revNodes, downstreamNodes...)
					return common.NewError("检测到环形转发链路（", formatNodeChain(combinedNodes), "），禁止创建循环转发")
				}
				if err := walkUpstream(pid, append(prefixFwds, pid), append(prefixNodes, pFwd.RelayNodeID)); err != nil {
					return err
				}
			}
			return nil
		}
		if err := walkUpstream(candidateID, nil, nil); err != nil {
			return err
		}
	}

	return nil
}

func (s *ForwardService) prepareForwardFields(in ForwardFormInput, existing *model.Forward, ignoreForwardID int) (*model.Forward, error) {
	db := database.GetDB()
	if in.RelayNodeID <= 0 {
		return nil, common.NewError("请选择中转节点")
	}
	var relayNode model.Node
	if err := db.Where("id = ?", in.RelayNodeID).First(&relayNode).Error; err != nil {
		return nil, common.NewError("中转节点不存在")
	}

	network := normalizeForwardNetwork(in.Network)
	var targetInboundID *int
	var targetForwardID *int
	targetHost := strings.TrimSpace(in.TargetHost)
	targetPort := in.TargetPort
	targetHostCustom := false
	externalLink := strings.TrimSpace(in.ExternalLink)

	hasTargetInbound := in.TargetInboundID != nil && *in.TargetInboundID > 0
	hasTargetForward := in.TargetForwardID != nil && *in.TargetForwardID > 0
	if hasTargetInbound && hasTargetForward {
		return nil, common.NewError("转发目标不能同时关联节点入站和已有转发规则")
	}

	if hasTargetInbound {
		externalLink = ""
		ibID := *in.TargetInboundID
		targetInboundID = &ibID
		var ib model.Inbound
		if err := db.Where("id = ?", ibID).First(&ib).Error; err != nil {
			return nil, common.NewError("目标落地入站不存在")
		}
		var landingNode *model.Node
		landingID := database.LocalNodeID()
		if ib.NodeID != nil && *ib.NodeID > 0 {
			landingID = *ib.NodeID
		}
		if landingID > 0 {
			var ln model.Node
			if err := db.Where("id = ?", landingID).First(&ln).Error; err == nil {
				landingNode = &ln
			}
		}
		autoHost, autoPort, epErr := resolveInboundTargetEndpoint(&ib, landingNode, in.RelayNodeID)
		if in.TargetHostCustom != nil && !*in.TargetHostCustom {
			if epErr != nil {
				return nil, epErr
			}
			targetHost = autoHost
			targetHostCustom = false
		} else if targetHost == "" {
			if epErr != nil {
				return nil, epErr
			}
			targetHost = autoHost
			targetHostCustom = false
		} else {
			normHost, hErr := normalizeForwardTargetHost(targetHost)
			if hErr != nil {
				return nil, hErr
			}
			targetHost = normHost
			if epErr != nil || !strings.EqualFold(targetHost, autoHost) || (in.TargetHostCustom != nil && *in.TargetHostCustom) {
				targetHostCustom = true
			}
		}
		if targetPort <= 0 {
			targetPort = autoPort
		}
	} else if hasTargetForward {
		externalLink = ""
		tfID := *in.TargetForwardID
		targetForwardID = &tfID
		var tf model.Forward
		if err := db.Where("id = ?", tfID).First(&tf).Error; err != nil {
			return nil, common.NewError("目标转发规则不存在")
		}
		var tfRelayNode *model.Node
		if tf.RelayNodeID > 0 {
			var rn model.Node
			if err := db.Where("id = ?", tf.RelayNodeID).First(&rn).Error; err == nil {
				tfRelayNode = &rn
			}
		}
		autoHost, autoPort, epErr := resolveForwardTargetEndpoint(&tf, tfRelayNode)
		if in.TargetHostCustom != nil && !*in.TargetHostCustom {
			if epErr != nil {
				return nil, epErr
			}
			targetHost = autoHost
			targetHostCustom = false
		} else if targetHost != "" && (epErr != nil || (in.TargetHostCustom != nil && *in.TargetHostCustom) || (existing == nil && !strings.EqualFold(targetHost, autoHost)) || (existing != nil && (existing.TargetHostCustom || targetHost != existing.TargetHost) && !strings.EqualFold(targetHost, autoHost))) {
			normHost, hErr := normalizeForwardTargetHost(targetHost)
			if hErr != nil {
				return nil, hErr
			}
			targetHost = normHost
			targetHostCustom = true
		} else if epErr == nil {
			targetHost = autoHost
			targetHostCustom = false
		} else {
			if targetHost == "" {
				return nil, epErr
			}
			normHost, hErr := normalizeForwardTargetHost(targetHost)
			if hErr != nil {
				return nil, hErr
			}
			targetHost = normHost
			targetHostCustom = true
		}
		if autoPort > 0 {
			targetPort = autoPort
		}
	} else {
		if externalLink != "" {
			parsedExt, extErr := ParseExternalProxyURI(externalLink)
			if extErr != nil {
				return nil, extErr
			}
			if targetHost == "" && parsedExt.Host != "" {
				targetHost = parsedExt.Host
			}
			if targetPort <= 0 && parsedExt.Port > 0 {
				targetPort = parsedExt.Port
			}
		}
		normHost, hErr := normalizeForwardTargetHost(targetHost)
		if hErr != nil {
			return nil, hErr
		}
		targetHost = normHost
	}

	candID := 0
	if existing != nil {
		candID = existing.Id
	}
	if err := validateForwardNoCycle(db, candID, in.RelayNodeID, targetInboundID, targetForwardID); err != nil {
		return nil, err
	}

	if targetPort < 1 || targetPort > 65535 {
		return nil, common.NewError("目标端口必须在 1–65535 之间")
	}

	var clientID *int
	if in.ClientID != nil && *in.ClientID > 0 {
		cid := *in.ClientID
		var cnt int64
		if err := db.Model(&model.ClientRecord{}).Where("id = ?", cid).Count(&cnt).Error; err != nil {
			return nil, err
		}
		if cnt == 0 {
			return nil, common.NewError("所选归属用户不存在")
		}
		clientID = &cid
	}

	listenPort := in.ListenPort
	if listenPort <= 0 {
		if relayNode.IsExternal() {
			return nil, common.NewError("自定义前置机必须填写已配置的转发监听端口（1–65535）")
		}
		allocated, allocErr := allocateForwardListenPort(in.RelayNodeID, network)
		if allocErr != nil {
			return nil, allocErr
		}
		listenPort = allocated
	} else {
		if listenPort < 1 || listenPort > 65535 {
			return nil, common.NewError("监听端口必须在 1–65535 之间")
		}
		conflict, cErr := checkForwardPortConflict(in.RelayNodeID, listenPort, network, ignoreForwardID)
		if cErr != nil {
			return nil, cErr
		}
		if conflict != nil {
			return nil, common.NewError(conflict.String())
		}
	}

	if targetInboundID != nil {
		var ib model.Inbound
		if db.Select("id", "port", "node_id").Where("id = ?", *targetInboundID).First(&ib).Error == nil {
			ibNodeID := database.LocalNodeID()
			if ib.NodeID != nil && *ib.NodeID > 0 {
				ibNodeID = *ib.NodeID
			}
			if ibNodeID == in.RelayNodeID && listenPort == ib.Port {
				return nil, common.NewError("中转监听端口不能与本节点目标入站端口相同")
			}
		}
	}

	enable := true
	forceDirectSub := false
	if existing != nil {
		enable = existing.Enable
		forceDirectSub = existing.ForceDirectSub
	}
	if in.Enable != nil {
		enable = *in.Enable
	}
	if in.ForceDirectSub != nil {
		forceDirectSub = *in.ForceDirectSub
	}
	totalBytes := max(int64(0), in.TotalBytes)
	expiryTime := max(int64(0), in.ExpiryTime)
	if relayNode.IsExternal() {
		totalBytes = 0
		expiryTime = 0
	}

	subSortIndex := 1
	if existing != nil {
		if existing.SubSortIndex == model.ForwardExplicitFirstSortIndex || existing.SubSortIndex >= 1 {
			subSortIndex = existing.SubSortIndex
		}
	}
	if in.SubSortIndex != nil {
		v := *in.SubSortIndex
		switch {
		case v <= 0:
			subSortIndex = 1
		case v == 1:
			if existing != nil && (existing.SubSortIndex == model.ForwardExplicitFirstSortIndex || existing.SubSortIndex > 1) {
				subSortIndex = model.ForwardExplicitFirstSortIndex
			} else {
				subSortIndex = 1
			}
		default:
			subSortIndex = v
		}
	}
	subRemark := strings.TrimSpace(in.SubRemark)

	xhttpSubRaw := ""
	var xhttpSubParsed *model.ForwardXhttpSubConfig
	if in.XhttpSubConfig != nil {
		var xErr error
		xhttpSubRaw, xhttpSubParsed, xErr = normalizeAndValidateForwardXhttpSubConfig(in.XhttpSubConfig)
		if xErr != nil {
			return nil, xErr
		}
	} else if existing != nil {
		xhttpSubRaw = existing.XhttpSubConfigRaw
		xhttpSubParsed = existing.ParsedXhttpSubConfig()
	}

	var up, down int64
	if existing != nil {
		up = existing.Up
		down = existing.Down
	}
	autoDisabled := false
	if !relayNode.IsExternal() {
		autoDisabled = shouldAutoDisableForward(totalBytes, up, down, expiryTime, time.Now().UnixMilli())
	}

	out := &model.Forward{
		RelayNodeID:       in.RelayNodeID,
		ListenPort:        listenPort,
		Network:           network,
		TargetInboundID:   targetInboundID,
		TargetForwardID:   targetForwardID,
		TargetHost:        targetHost,
		TargetPort:        targetPort,
		TargetHostCustom:  targetHostCustom,
		ExternalLink:      externalLink,
		XhttpSubConfigRaw: xhttpSubRaw,
		XhttpSubConfig:    xhttpSubParsed,
		SubRemark:         subRemark,
		SubSortIndex:      subSortIndex,
		Remark:            strings.TrimSpace(in.Remark),
		ClientID:          clientID,
		TotalBytes:        totalBytes,
		ExpiryTime:        expiryTime,
		Up:                up,
		Down:              down,
		Enable:            enable,
		ForceDirectSub:    forceDirectSub,
		AutoDisabled:      autoDisabled,
	}
	if existing != nil {
		out.Id = existing.Id
		out.CreatedAt = existing.CreatedAt
	}
	return out, nil
}

func (s *ForwardService) Create(ctx context.Context, in ForwardFormInput) (*model.Forward, error) {
	prepared, err := s.prepareForwardFields(in, nil, 0)
	if err != nil {
		return nil, err
	}
	wantEnable := prepared.Enable
	db := database.GetDB()
	nodeSvc := &NodeService{}
	var localMeta localBatchSyncMeta
	if err := db.Transaction(func(tx *gorm.DB) error {
		if createErr := tx.Create(prepared).Error; createErr != nil {
			return createErr
		}
		if !wantEnable {
			if uErr := tx.Model(&model.Forward{}).Where("id = ?", prepared.Id).Update("enable", false).Error; uErr != nil {
				return uErr
			}
			prepared.Enable = false
		}
		if prepared.IsActive() {
			rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, prepared.RelayNodeID)
			if mErr != nil {
				return mErr
			}
			localMeta.recordBump(rev)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if prepared.IsActive() {
		s.applyRelayInboundUpsertWithMeta(ctx, prepared.RelayNodeID, prepared, localMeta)
	}

	created, err := s.GetByID(prepared.Id)
	if err != nil {
		return nil, err
	}
	if prepared.IsActive() {
		BroadcastNodesAndForwardsIfConnected()
	} else {
		s.BroadcastForwardsIfConnected()
	}
	return created, nil
}

func forwardRuntimeNetwork(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "tcp", "udp", "tcp,udp":
		return v
	default:
		return "tcp,udp"
	}
}

func forwardRuntimeChanged(before, after *model.Forward) bool {
	if before == nil || after == nil {
		return true
	}
	wasActive := before.IsActive()
	nowActive := after.IsActive()
	if !wasActive && !nowActive {
		return false
	}
	if wasActive != nowActive {
		return true
	}
	if before.RelayNodeID != after.RelayNodeID {
		return true
	}
	return before.ListenPort != after.ListenPort ||
		forwardRuntimeNetwork(before.Network) != forwardRuntimeNetwork(after.Network) ||
		before.TargetHost != after.TargetHost ||
		before.TargetPort != after.TargetPort
}

func (s *ForwardService) Update(ctx context.Context, id int, in ForwardFormInput) (*model.Forward, error) {
	db := database.GetDB()
	var existing model.Forward
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		return nil, err
	}
	ignoreID := 0
	if in.RelayNodeID == existing.RelayNodeID {
		ignoreID = id
	}
	prepared, err := s.prepareForwardFields(in, &existing, ignoreID)
	if err != nil {
		return nil, err
	}

	oldRelayNodeID := existing.RelayNodeID
	wasActive := existing.IsActive()
	nowActive := prepared.IsActive()
	runtimeChanged := forwardRuntimeChanged(&existing, prepared)
	endpointChanged := oldRelayNodeID != prepared.RelayNodeID || existing.ListenPort != prepared.ListenPort
	nodeSvc := &NodeService{}
	var depCascade *forwardCascadePlan
	var localMeta localBatchSyncMeta

	if err := db.Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{
			"relay_node_id":      prepared.RelayNodeID,
			"listen_port":        prepared.ListenPort,
			"network":            prepared.Network,
			"target_inbound_id":  prepared.TargetInboundID,
			"target_forward_id":  prepared.TargetForwardID,
			"target_host":        prepared.TargetHost,
			"target_port":        prepared.TargetPort,
			"target_host_custom": prepared.TargetHostCustom,
			"external_link":      prepared.ExternalLink,
			"xhttp_sub_config":   prepared.XhttpSubConfigRaw,
			"sub_remark":         prepared.SubRemark,
			"sub_sort_index":     prepared.SubSortIndex,
			"remark":             prepared.Remark,
			"client_id":          prepared.ClientID,
			"total_bytes":        prepared.TotalBytes,
			"expiry_time":        prepared.ExpiryTime,
			"enable":             prepared.Enable,
			"force_direct_sub":   prepared.ForceDirectSub,
			"auto_disabled":      prepared.AutoDisabled,
			"updated_at":         time.Now().UnixMilli(),
		}
		if uErr := tx.Model(&model.Forward{}).Where("id = ?", id).Updates(updates).Error; uErr != nil {
			return uErr
		}
		if runtimeChanged {
			if oldRelayNodeID != prepared.RelayNodeID {
				if wasActive {
					rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, oldRelayNodeID)
					if mErr != nil {
						return mErr
					}
					localMeta.recordBump(rev)
				}
				if nowActive {
					rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, prepared.RelayNodeID)
					if mErr != nil {
						return mErr
					}
					localMeta.recordBump(rev)
				}
			} else {
				rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, prepared.RelayNodeID)
				if mErr != nil {
					return mErr
				}
				localMeta.recordBump(rev)
			}
		}
		if endpointChanged {
			plan, cErr := syncDependentForwardsEndpointTx(tx, id, prepared.RelayNodeID, prepared.ListenPort)
			if cErr != nil {
				return cErr
			}
			depCascade = plan
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if oldRelayNodeID != prepared.RelayNodeID {
		ClearForwardProbeHistory(id)
	}

	hasDepDirty := depCascade != nil && depCascade.hasDirty()
	if runtimeChanged || hasDepDirty {
		if oldRelayNodeID == prepared.RelayNodeID && !hasDepDirty {
			if nowActive && !wasActive {
				s.applyRelayInboundUpsertWithMeta(ctx, prepared.RelayNodeID, prepared, localMeta)
			} else if nowActive {
				s.applyRelayInboundUpdateWithMeta(ctx, prepared.RelayNodeID, existing.InboundTag(), prepared, localMeta)
			} else if wasActive {
				s.applyRelayInboundDeleteWithMeta(ctx, prepared.RelayNodeID, existing.InboundTag(), localMeta)
			}
		} else {
			dirtyRelays := make(map[int]struct{})
			var localOps []localRelayForwardOp
			localID := database.LocalNodeID()
			if runtimeChanged {
				if oldRelayNodeID != prepared.RelayNodeID {
					if wasActive {
						dirtyRelays[oldRelayNodeID] = struct{}{}
						if localID > 0 && oldRelayNodeID == localID {
							localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{delTag: existing.InboundTag()})
						}
					}
					if nowActive {
						dirtyRelays[prepared.RelayNodeID] = struct{}{}
						if localID > 0 && prepared.RelayNodeID == localID {
							prepCopy := *prepared
							localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{upsert: &prepCopy})
						}
					}
				} else {
					dirtyRelays[prepared.RelayNodeID] = struct{}{}
					if localID > 0 && prepared.RelayNodeID == localID {
						if nowActive {
							prepCopy := *prepared
							localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{upsert: &prepCopy})
						} else if wasActive {
							localOps = mergeLocalRelayOps(localOps, localRelayForwardOp{delTag: existing.InboundTag()})
						}
					}
				}
			}
			if depCascade != nil {
				for rid := range depCascade.dirtyRelays {
					dirtyRelays[rid] = struct{}{}
				}
				localOps = mergeLocalRelayOps(localOps, depCascade.localOps...)
				localMeta.merge(depCascade.localMeta)
			}
			s.syncBatchRelayChangesWithMeta(ctx, dirtyRelays, localOps, localMeta)
		}
	}

	updated, err := s.GetByID(id)
	if err != nil {
		return nil, err
	}
	if runtimeChanged || hasDepDirty {
		BroadcastNodesAndForwardsIfConnected()
	} else {
		s.BroadcastForwardsIfConnected()
	}
	return updated, nil
}

func (s *ForwardService) Delete(ctx context.Context, id int) error {
	db := database.GetDB()
	nodeSvc := &NodeService{}
	var existing model.Forward
	var wasActive bool
	var localMeta localBatchSyncMeta
	if err := db.Transaction(func(tx *gorm.DB) error {
		if fErr := tx.Where("id = ?", id).First(&existing).Error; fErr != nil {
			return fErr
		}
		wasActive = existing.IsActive()
		res := tx.Where("id = ? AND relay_node_id = ?", id, existing.RelayNodeID).Delete(&model.Forward{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return common.NewError("转发规则状态已并发变更，请重试")
		}
		if wasActive {
			rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, existing.RelayNodeID)
			if mErr != nil {
				return mErr
			}
			localMeta.recordBump(rev)
		}
		return nil
	}); err != nil {
		return err
	}
	ClearForwardProbeHistory(id)
	if wasActive {
		s.applyRelayInboundDeleteWithMeta(ctx, existing.RelayNodeID, existing.InboundTag(), localMeta)
		BroadcastNodesAndForwardsIfConnected()
	} else {
		s.BroadcastForwardsIfConnected()
	}
	return nil
}

func (s *ForwardService) SetEnable(ctx context.Context, id int, enable bool) (*model.Forward, error) {
	db := database.GetDB()
	nodeSvc := &NodeService{}
	var existing model.Forward
	var stateChanged bool
	var nowActive bool
	var changed bool
	var localMeta localBatchSyncMeta

	if err := db.Transaction(func(tx *gorm.DB) error {
		if fErr := tx.Where("id = ?", id).First(&existing).Error; fErr != nil {
			return fErr
		}
		if existing.Enable == enable {
			return nil
		}
		externalMap, extErr := loadExternalRelayNodeSet(tx, []int{existing.RelayNodeID})
		if extErr != nil {
			return extErr
		}
		wasActive := existing.IsActive()
		existing.Enable = enable
		if enable {
			if externalMap[existing.RelayNodeID] {
				existing.AutoDisabled = false
			} else {
				existing.AutoDisabled = shouldAutoDisableForward(existing.TotalBytes, existing.Up, existing.Down, existing.ExpiryTime, time.Now().UnixMilli())
			}
		}
		nowActive = existing.IsActive()
		stateChanged = wasActive != nowActive
		changed = true

		res := tx.Model(&model.Forward{}).Where("id = ? AND relay_node_id = ?", id, existing.RelayNodeID).Updates(map[string]any{
			"enable":        existing.Enable,
			"auto_disabled": existing.AutoDisabled,
			"updated_at":    time.Now().UnixMilli(),
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return common.NewError("转发规则状态已并发变更，请重试")
		}
		if stateChanged {
			rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, existing.RelayNodeID)
			if mErr != nil {
				return mErr
			}
			localMeta.recordBump(rev)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if !changed {
		return s.GetByID(id)
	}
	if stateChanged {
		if nowActive {
			s.applyRelayInboundUpsertWithMeta(ctx, existing.RelayNodeID, &existing, localMeta)
		} else {
			s.applyRelayInboundDeleteWithMeta(ctx, existing.RelayNodeID, existing.InboundTag(), localMeta)
		}
	}

	updated, err := s.GetByID(id)
	if err != nil {
		return nil, err
	}
	if stateChanged {
		BroadcastNodesAndForwardsIfConnected()
	} else {
		s.BroadcastForwardsIfConnected()
	}
	return updated, nil
}

func (s *ForwardService) ResetTraffic(ctx context.Context, id int) (*model.Forward, error) {
	db := database.GetDB()
	nodeSvc := &NodeService{}
	var existing model.Forward
	var wasActive bool
	var nowActive bool
	var stateChanged bool
	var localMeta localBatchSyncMeta

	if err := db.Transaction(func(tx *gorm.DB) error {
		if fErr := tx.Where("id = ?", id).First(&existing).Error; fErr != nil {
			return fErr
		}
		externalMap, extErr := loadExternalRelayNodeSet(tx, []int{existing.RelayNodeID})
		if extErr != nil {
			return extErr
		}
		wasActive = existing.IsActive()
		existing.Up = 0
		existing.Down = 0
		if externalMap[existing.RelayNodeID] {
			existing.AutoDisabled = false
		} else {
			existing.AutoDisabled = shouldAutoDisableForward(existing.TotalBytes, 0, 0, existing.ExpiryTime, time.Now().UnixMilli())
		}
		nowActive = existing.IsActive()
		stateChanged = wasActive != nowActive

		res := tx.Model(&model.Forward{}).Where("id = ? AND relay_node_id = ?", id, existing.RelayNodeID).Updates(map[string]any{
			"up":            int64(0),
			"down":          int64(0),
			"auto_disabled": existing.AutoDisabled,
			"updated_at":    time.Now().UnixMilli(),
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return common.NewError("转发规则状态已并发变更，请重试")
		}
		if stateChanged {
			rev, mErr := markNodeDirtyAndReadRevTx(tx, nodeSvc, existing.RelayNodeID)
			if mErr != nil {
				return mErr
			}
			localMeta.recordBump(rev)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if nowActive && !wasActive {
		s.applyRelayInboundUpsertWithMeta(ctx, existing.RelayNodeID, &existing, localMeta)
	}

	updated, err := s.GetByID(id)
	if err != nil {
		return nil, err
	}
	if stateChanged {
		BroadcastNodesAndForwardsIfConnected()
	} else {
		s.BroadcastForwardsIfConnected()
	}
	return updated, nil
}

func filterActiveShareClients(db *gorm.DB, records []model.ClientRecord, nowMs int64) ([]model.ClientRecord, error) {
	if len(records) == 0 {
		return nil, nil
	}
	emails := make([]string, 0, len(records))
	for _, rec := range records {
		if rec.Email != "" {
			emails = append(emails, rec.Email)
		}
	}
	trafficByEmail := make(map[string]*xray.ClientTraffic, len(records))
	if len(emails) > 0 {
		var rows []xray.ClientTraffic
		for _, batch := range chunkStrings(emails, sqlInChunk) {
			var page []xray.ClientTraffic
			if err := db.Where("email IN ?", batch).Find(&page).Error; err != nil {
				return nil, err
			}
			rows = append(rows, page...)
		}
		for i := range rows {
			trafficByEmail[strings.ToLower(rows[i].Email)] = &rows[i]
		}
	}
	overlayPtrs := make([]*xray.ClientTraffic, 0, len(records))
	foundByEmail := make(map[string]bool, len(records))
	for _, rec := range records {
		key := strings.ToLower(rec.Email)
		if existing, ok := trafficByEmail[key]; ok {
			foundByEmail[key] = true
			overlayPtrs = append(overlayPtrs, existing)
		} else {
			synth := &xray.ClientTraffic{Email: rec.Email}
			trafficByEmail[key] = synth
			overlayPtrs = append(overlayPtrs, synth)
		}
	}
	if err := overlayGlobalTrafficStrict(db, overlayPtrs); err != nil {
		return nil, err
	}

	activeRecords := make([]model.ClientRecord, 0, len(records))
	for _, rec := range records {
		key := strings.ToLower(rec.Email)
		ct := trafficByEmail[key]
		ctFound := foundByEmail[key]
		up := int64(0)
		down := int64(0)
		if ct != nil {
			up = ct.Up
			down = ct.Down
		}
		total := rec.TotalGB
		if total == 0 && ctFound && ct.Total > 0 {
			total = ct.Total
		}
		expiryMs := rec.ExpiryTime
		if ctFound && ct.ExpiryTime != 0 {
			expiryMs = ct.ExpiryTime
		}
		active := rec.Enable && (!ctFound || ct.Enable)
		if total > 0 && up+down >= total {
			active = false
		}
		if expiryMs > 0 && expiryMs <= nowMs {
			active = false
		}
		if active {
			activeRecords = append(activeRecords, rec)
		}
	}
	return activeRecords, nil
}

func validateShareChainHops(hops []model.Forward, nodesByID map[int]*model.Node, nowMs int64) ([]string, bool) {
	hopNames := make([]string, 0, len(hops))
	for _, h := range hops {
		hNode := nodesByID[h.RelayNodeID]
		if hNode == nil || !hNode.Enable || hNode.QuotaExceeded {
			return nil, false
		}
		if !h.Enable || h.AutoDisabled {
			return nil, false
		}
		if !hNode.IsExternal() && shouldAutoDisableForward(h.TotalBytes, h.Up, h.Down, h.ExpiryTime, nowMs) {
			return nil, false
		}
		if name := strings.TrimSpace(hNode.Name); name != "" {
			hopNames = append(hopNames, name)
		} else {
			hopNames = append(hopNames, fmt.Sprintf("#%d", h.RelayNodeID))
		}
	}
	return hopNames, true
}

func (s *ForwardService) GetShareLinks(id int, reqHost string) ([]ForwardShareLink, error) {
	db := database.GetDB()
	nowMs := time.Now().UnixMilli()
	var fwd model.Forward
	if err := db.Where("id = ?", id).First(&fwd).Error; err != nil {
		return nil, err
	}

	fwdsByID := map[int]*model.Forward{fwd.Id: &fwd}
	if err := loadMissingForwardChainHops(db, fwdsByID); err != nil {
		return nil, err
	}
	chain := walkForwardChain(&fwd, func(fid int) *model.Forward {
		return fwdsByID[fid]
	})
	if chain.Cycle || chain.DepthExceeded || chain.MissingTargetFwdID > 0 {
		return []ForwardShareLink{}, nil
	}

	hops := make([]model.Forward, len(chain.Hops))
	var scopedClientID *int
	for i, h := range chain.Hops {
		hops[i] = *h
		if h.ClientID != nil && *h.ClientID > 0 {
			if scopedClientID != nil && *scopedClientID != *h.ClientID {
				return []ForwardShareLink{}, nil
			}
			cid := *h.ClientID
			scopedClientID = &cid
		}
	}
	terminalInboundID := chain.TerminalInboundID
	var terminalExternalFwd *model.Forward
	if chain.TerminalExternalFwd != nil {
		termCopy := *chain.TerminalExternalFwd
		terminalExternalFwd = &termCopy
	}

	if terminalInboundID <= 0 && terminalExternalFwd == nil {
		return []ForwardShareLink{}, nil
	}

	var relayNode model.Node
	if err := db.Where("id = ?", fwd.RelayNodeID).First(&relayNode).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return []ForwardShareLink{}, nil
		}
		return nil, err
	}

	hopNodeIDs := make([]int, 0, len(hops)+1)
	for _, h := range hops {
		if h.RelayNodeID > 0 {
			hopNodeIDs = append(hopNodeIDs, h.RelayNodeID)
		}
	}

	webDomain, err := (&SettingService{}).GetWebDomain()
	if err != nil {
		return nil, err
	}
	fallbackHost := preferPublicSubHost(extractBareSubHost(reqHost), webDomain)
	relayHost := relayNode.EffectivePublicHost()
	if relayHost == "" && relayNode.IsLocal() {
		relayHost = fallbackHost
	}
	if relayHost == "" {
		return []ForwardShareLink{}, nil
	}

	if terminalExternalFwd != nil {
		nodesByID := make(map[int]*model.Node, len(hopNodeIDs))
		if len(hopNodeIDs) > 0 {
			var nodes []model.Node
			if err := db.Where("id IN ?", hopNodeIDs).Find(&nodes).Error; err != nil {
				return nil, err
			}
			for i := range nodes {
				nodesByID[nodes[i].Id] = &nodes[i]
			}
		}
		hopNames, ok := validateShareChainHops(hops, nodesByID, nowMs)
		if !ok {
			return []ForwardShareLink{}, nil
		}
		parsedExt, pErr := ParseExternalProxyURI(terminalExternalFwd.ExternalLink)
		if pErr != nil {
			return []ForwardShareLink{}, nil
		}
		remark := strings.TrimSpace(fwd.SubRemark)
		if remark == "" {
			termLabel := strings.TrimSpace(terminalExternalFwd.Remark)
			if termLabel == "" {
				termLabel = parsedExt.Remark
			}
			if termLabel == "" {
				termLabel = terminalExternalFwd.TargetHost
			}
			remark = composeExternalChainSubRemark(hopNames, termLabel)
		}
		chainXhttp := resolveChainXhttpSubConfig(hops)
		uri, rErr := RewriteExternalProxyURIWithXhttp(terminalExternalFwd.ExternalLink, relayHost, fwd.ListenPort, remark, chainXhttp)
		if rErr != nil || strings.TrimSpace(uri) == "" {
			return []ForwardShareLink{}, nil
		}
		ownerID := 0
		ownerLabel := "全部订阅用户（保持外部原凭据）"
		if scopedClientID != nil && *scopedClientID > 0 {
			ownerID = *scopedClientID
			var rec model.ClientRecord
			if err := db.Where("id = ?", ownerID).First(&rec).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return []ForwardShareLink{}, nil
				}
				return nil, err
			}
			active, _, stErr := evaluateClientSubState(db, &rec, nowMs)
			if stErr != nil {
				return nil, stErr
			}
			if !active {
				return []ForwardShareLink{}, nil
			}
			if rec.Email != "" {
				ownerLabel = rec.Email
			}
		}
		return []ForwardShareLink{
			{
				ClientID:    ownerID,
				ClientEmail: ownerLabel,
				Remark:      remark,
				Link:        uri,
			},
		}, nil
	}

	var ib model.Inbound
	if err := db.Where("id = ?", terminalInboundID).First(&ib).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return []ForwardShareLink{}, nil
		}
		return nil, err
	}
	if !ib.Enable {
		return []ForwardShareLink{}, nil
	}
	landingID := database.LocalNodeID()
	if ib.NodeID != nil && *ib.NodeID > 0 {
		landingID = *ib.NodeID
	}
	if landingID > 0 {
		hopNodeIDs = append(hopNodeIDs, landingID)
	}
	nodesByID := make(map[int]*model.Node, len(hopNodeIDs))
	if len(hopNodeIDs) > 0 {
		var nodes []model.Node
		if err := db.Where("id IN ?", hopNodeIDs).Find(&nodes).Error; err != nil {
			return nil, err
		}
		for i := range nodes {
			nodesByID[nodes[i].Id] = &nodes[i]
		}
	}
	hopNames, ok := validateShareChainHops(hops, nodesByID, nowMs)
	if !ok {
		return []ForwardShareLink{}, nil
	}
	landingNode := nodesByID[landingID]
	if ib.NodeID != nil && *ib.NodeID > 0 {
		if landingNode == nil || !landingNode.Enable || landingNode.QuotaExceeded {
			return []ForwardShareLink{}, nil
		}
	} else if landingNode != nil && landingNode.QuotaExceeded {
		return []ForwardShareLink{}, nil
	}
	remark := strings.TrimSpace(fwd.SubRemark)
	if remark == "" {
		remark = composeChainSubRemark(hopNames, landingNode, &ib)
	}

	var links []model.ClientInbound
	q := db.Where("inbound_id = ?", ib.Id)
	if scopedClientID != nil && *scopedClientID > 0 {
		q = q.Where("client_id = ?", *scopedClientID)
	}
	if err := q.Order("client_id ASC").Find(&links).Error; err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return []ForwardShareLink{}, nil
	}

	clientIDs := make([]int, 0, len(links))
	flowByClient := make(map[int]string, len(links))
	for _, ci := range links {
		clientIDs = append(clientIDs, ci.ClientId)
		flowByClient[ci.ClientId] = ci.FlowOverride
	}

	var records []model.ClientRecord
	if err := db.Where("id IN ? AND enable = ?", clientIDs, true).Order("id ASC").Find(&records).Error; err != nil {
		return nil, err
	}
	records, err = filterActiveShareClients(db, records, nowMs)
	if err != nil {
		return nil, err
	}

	inboundSvc := InboundService{}
	storedClients, _ := inboundSvc.GetClients(&ib)
	chainXhttp := resolveChainXhttpSubConfig(hops)

	out := make([]ForwardShareLink, 0, len(records))
	for _, rec := range records {
		client := *rec.ToClient()
		for _, sc := range storedClients {
			if strings.EqualFold(sc.Email, rec.Email) {
				if !sc.Enable {
					client.Enable = false
				}
				if sc.ID != "" {
					client.ID = sc.ID
				}
				if sc.Password != "" {
					client.Password = sc.Password
				}
				if sc.Auth != "" {
					client.Auth = sc.Auth
				}
				if sc.Flow != "" {
					client.Flow = sc.Flow
				}
				if sc.Security != "" {
					client.Security = sc.Security
				}
				break
			}
		}
		if !client.Enable {
			continue
		}
		if override := flowByClient[rec.Id]; override != "" {
			client.Flow = override
		}
		uri := buildRelaySubLinkForInboundWithXhttp(&ib, client, relayHost, fwd.ListenPort, remark, chainXhttp)
		if uri == "" {
			continue
		}
		out = append(out, ForwardShareLink{
			ClientID:    rec.Id,
			ClientEmail: rec.Email,
			Remark:      remark,
			Link:        uri,
		})
	}
	return out, nil
}
