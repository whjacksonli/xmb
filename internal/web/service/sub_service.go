package service

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

type SubResult struct {
	Body     string
	UserInfo string
	Email    string
}

type SubPreviewItem struct {
	Key      string   `json:"key" example:"fwd:3"`
	Kind     string   `json:"kind" example:"forward"`
	Protocol string   `json:"protocol" example:"vless"`
	Remark   string   `json:"remark" example:"前置HK → 跳板SG → 落地JP"`
	Address  string   `json:"address" example:"1.2.3.4"`
	Port     int      `json:"port" example:"10001"`
	Link     string   `json:"link" example:"vless://..."`
	Links    []string `json:"links"`
}

type SubOrderSaveInput struct {
	Keys        []string `json:"keys"`
	ApplyGlobal bool     `json:"applyGlobal,omitempty"`
}

type SubService struct{}

func evaluateClientSubState(db *gorm.DB, rec *model.ClientRecord, nowMs int64) (bool, string, error) {
	var ct xray.ClientTraffic
	ctFound := false
	if err := db.Where("email = ?", rec.Email).First(&ct).Error; err == nil {
		ctFound = true
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return false, "", err
	} else {
		ct.Email = rec.Email
	}
	if err := overlayGlobalTrafficStrict(db, []*xray.ClientTraffic{&ct}); err != nil {
		return false, "", err
	}

	up := ct.Up
	down := ct.Down
	total := rec.TotalGB
	if total == 0 && ctFound && ct.Total > 0 {
		total = ct.Total
	}
	expiryMs := rec.ExpiryTime
	if ctFound && ct.ExpiryTime != 0 {
		expiryMs = ct.ExpiryTime
	}

	var userInfo string
	if expiryMs > 0 {
		userInfo = fmt.Sprintf("upload=%d; download=%d; total=%d; expire=%d", up, down, total, expiryMs/1000)
	} else {
		userInfo = fmt.Sprintf("upload=%d; download=%d; total=%d", up, down, total)
	}

	active := rec.Enable && (!ctFound || ct.Enable)
	if total > 0 && up+down >= total {
		active = false
	}
	if expiryMs > 0 && expiryMs <= nowMs {
		active = false
	}
	return active, userInfo, nil
}

func (s *SubService) Resolve(subID string, reqHost string) (*SubResult, error) {
	trimmed := strings.TrimSpace(subID)
	if trimmed == "" || len(trimmed) > 128 || hasForbiddenClientChar(trimmed) {
		return nil, gorm.ErrRecordNotFound
	}

	db := database.GetDB()
	var rec model.ClientRecord
	if err := db.Where("sub_id = ?", trimmed).First(&rec).Error; err != nil {
		return nil, err
	}

	active, userInfo, err := evaluateClientSubState(db, &rec, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if !active {
		return &SubResult{
			Body:     "",
			UserInfo: userInfo,
			Email:    rec.Email,
		}, nil
	}

	items, err := s.resolveSubItems(&rec, reqHost)
	if err != nil {
		return nil, err
	}

	uris := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		for _, u := range item.Links {
			u = strings.TrimSpace(u)
			if u == "" {
				continue
			}
			if _, dup := seen[u]; dup {
				continue
			}
			seen[u] = struct{}{}
			uris = append(uris, u)
		}
	}

	encoded := ""
	if len(uris) > 0 {
		encoded = base64.StdEncoding.EncodeToString([]byte(strings.Join(uris, "\n")))
	}
	return &SubResult{
		Body:     encoded,
		UserInfo: userInfo,
		Email:    rec.Email,
	}, nil
}

func composeExternalChainSubRemark(hopNames []string, terminalLabel string) string {
	parts := make([]string, 0, len(hopNames)+1)
	for _, raw := range hopNames {
		rName := strings.TrimSpace(raw)
		if rName == "" {
			rName = "中转"
		}
		parts = append(parts, rName)
	}
	tName := strings.TrimSpace(terminalLabel)
	if tName != "" && (len(parts) == 0 || parts[len(parts)-1] != tName) {
		parts = append(parts, tName)
	}
	return strings.Join(parts, " → ")
}

func (s *SubService) PreviewByEmail(email string, reqHost string) ([]SubPreviewItem, error) {
	clean := strings.TrimSpace(email)
	if clean == "" {
		return nil, common.NewError("用户标识不能为空")
	}
	rec, err := (&ClientService{}).GetRecordByEmail(nil, clean)
	if err != nil {
		return nil, err
	}
	active, _, err := evaluateClientSubState(database.GetDB(), rec, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if !active {
		return []SubPreviewItem{}, nil
	}
	return s.resolveSubItems(rec, reqHost)
}

func (s *SubService) resolveSubItems(rec *model.ClientRecord, reqHost string) ([]SubPreviewItem, error) {
	db := database.GetDB()
	nowMs := time.Now().UnixMilli()

	var linksTable []model.ClientInbound
	if err := db.Where("client_id = ?", rec.Id).Find(&linksTable).Error; err != nil {
		return nil, err
	}

	inboundIDs := make([]int, 0, len(linksTable))
	flowByInbound := make(map[int]string, len(linksTable))
	for _, ci := range linksTable {
		inboundIDs = append(inboundIDs, ci.InboundId)
		flowByInbound[ci.InboundId] = ci.FlowOverride
	}

	var inbounds []*model.Inbound
	if len(inboundIDs) > 0 {
		if err := db.Where("id IN ? AND enable = ?", inboundIDs, true).
			Order("sub_sort_index ASC, id ASC").
			Find(&inbounds).Error; err != nil {
			return nil, err
		}
	}

	localID := database.LocalNodeID()
	nodeIDSet := make(map[int]struct{})
	if localID > 0 {
		nodeIDSet[localID] = struct{}{}
	}
	activeInboundSet := make(map[int]bool, len(inbounds))
	for _, ib := range inbounds {
		activeInboundSet[ib.Id] = true
		if ib.NodeID != nil && *ib.NodeID > 0 {
			nodeIDSet[*ib.NodeID] = struct{}{}
		}
	}

	type resolvedSubForwardChain struct {
		entry             model.Forward
		hops              []model.Forward
		terminalInboundID int
		terminalExternal  *model.Forward
	}

	var candidateForwards []model.Forward
	if err := db.Where("(target_inbound_id IS NOT NULL OR target_forward_id IS NOT NULL OR COALESCE(external_link, '') <> '') AND (client_id IS NULL OR client_id <= 0 OR client_id = ?)",
		rec.Id).
		Order("sub_sort_index ASC, id ASC").
		Find(&candidateForwards).Error; err != nil {
		return nil, err
	}

	candByID := make(map[int]*model.Forward, len(candidateForwards))
	for i := range candidateForwards {
		candByID[candidateForwards[i].Id] = &candidateForwards[i]
	}

	hasConfiguredForward := make(map[int]bool, len(inbounds))
	hasApplicableUpstream := make(map[int]bool, len(candidateForwards))
	chainsByInbound := make(map[int][]resolvedSubForwardChain, len(inbounds))
	var externalChains []resolvedSubForwardChain

	for i := range candidateForwards {
		fwd := candidateForwards[i]
		chain := walkForwardChain(&fwd, func(fid int) *model.Forward {
			return candByID[fid]
		})
		if chain.Cycle || chain.DepthExceeded || chain.MissingTargetFwdID > 0 {
			continue
		}
		terminalIB := 0
		if chain.TerminalInboundID > 0 && activeInboundSet[chain.TerminalInboundID] {
			terminalIB = chain.TerminalInboundID
		}
		var terminalExt *model.Forward
		if chain.TerminalInboundID == 0 && chain.TerminalExternalFwd != nil {
			termCopy := *chain.TerminalExternalFwd
			terminalExt = &termCopy
		}
		if terminalIB <= 0 && terminalExt == nil {
			continue
		}
		hops := make([]model.Forward, len(chain.Hops))
		for j, h := range chain.Hops {
			hops[j] = *h
			if h.RelayNodeID > 0 {
				nodeIDSet[h.RelayNodeID] = struct{}{}
			}
			if j > 0 {
				hasApplicableUpstream[h.Id] = true
			}
		}
		if terminalIB > 0 {
			hasConfiguredForward[terminalIB] = true
			chainsByInbound[terminalIB] = append(chainsByInbound[terminalIB], resolvedSubForwardChain{
				entry:             fwd,
				hops:              hops,
				terminalInboundID: terminalIB,
			})
		} else if terminalExt != nil {
			externalChains = append(externalChains, resolvedSubForwardChain{
				entry:            fwd,
				hops:             hops,
				terminalExternal: terminalExt,
			})
		}
	}

	nodesByID := make(map[int]*model.Node, len(nodeIDSet))
	if len(nodeIDSet) > 0 {
		nodeIDs := make([]int, 0, len(nodeIDSet))
		for id := range nodeIDSet {
			nodeIDs = append(nodeIDs, id)
		}
		var nodes []model.Node
		if err := db.Where("id IN ?", nodeIDs).Find(&nodes).Error; err != nil {
			return nil, err
		}
		for i := range nodes {
			nodesByID[nodes[i].Id] = &nodes[i]
		}
	}

	webDomain, err := (&SettingService{}).GetWebDomain()
	if err != nil {
		return nil, err
	}
	fallbackHost := preferPublicSubHost(extractBareSubHost(reqHost), webDomain)
	inboundSvc := InboundService{}

	candidates := make([]sortableSubCandidate, 0, len(inbounds)+len(externalChains)+4)
	seq := 0

	validateChainHops := func(hops []model.Forward) ([]string, bool) {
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
			hopNames = append(hopNames, hNode.Name)
		}
		return hopNames, true
	}

	for _, ib := range inbounds {
		var node *model.Node
		hostOverride := ""
		if ib.NodeID != nil && *ib.NodeID > 0 {
			node = nodesByID[*ib.NodeID]
			if node == nil || !node.Enable || node.QuotaExceeded {
				continue
			}
			hostOverride = node.EffectivePublicHost()
		} else if localID > 0 {
			node = nodesByID[localID]
			if node != nil && node.QuotaExceeded {
				continue
			}
			if node != nil {
				hostOverride = node.EffectivePublicHost()
			}
		}

		client := *rec.ToClient()
		if storedClients, cErr := inboundSvc.GetClients(ib); cErr == nil {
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
					if sc.PrivateKey != "" {
						client.PrivateKey = sc.PrivateKey
					}
					if len(sc.AllowedIPs) > 0 {
						client.AllowedIPs = sc.AllowedIPs
					}
					break
				}
			}
		}
		if !client.Enable {
			continue
		}
		if override, hasOverride := flowByInbound[ib.Id]; hasOverride && override != "" {
			client.Flow = override
		}

		ibSort := max(1, ib.SubSortIndex)

		if !hasConfiguredForward[ib.Id] || ib.ForceDirectSub {
			remark := strings.TrimSpace(ib.Remark)
			if remark == "" {
				if node != nil && strings.TrimSpace(node.Name) != "" {
					remark = strings.TrimSpace(node.Name) + "-" + ib.Tag
				} else {
					remark = ib.Tag
				}
			}

			built := buildSubLinksForInbound(ib, client, remark, hostOverride, fallbackHost)
			cleanLinks := make([]string, 0, len(built))
			for _, lk := range built {
				if t := strings.TrimSpace(lk); t != "" {
					cleanLinks = append(cleanLinks, t)
				}
			}
			if len(cleanLinks) > 0 {
				shareHost := resolveSubShareHost(ib.Listen, ib.ShareAddr, ib.ShareAddrStrategy, hostOverride, fallbackHost)
				seq++
				candidates = append(candidates, sortableSubCandidate{
					item: SubPreviewItem{
						Key:      fmt.Sprintf("ib:%d", ib.Id),
						Kind:     "inbound",
						Protocol: string(ib.Protocol),
						Remark:   remark,
						Address:  shareHost,
						Port:     ib.Port,
						Link:     cleanLinks[0],
						Links:    cleanLinks,
					},
					tier:       0,
					sortIndex:  ibSort,
					subRank:    0,
					tieBreakID: seq,
				})
			}
			if !hasConfiguredForward[ib.Id] {
				continue
			}
		}

		for _, chain := range chainsByInbound[ib.Id] {
			if hasApplicableUpstream[chain.entry.Id] && !chain.entry.ForceDirectSub {
				continue
			}
			hopNames, ok := validateChainHops(chain.hops)
			if !ok {
				continue
			}
			relayNode := nodesByID[chain.entry.RelayNodeID]
			relayHost := relayNode.EffectivePublicHost()
			if relayHost == "" && relayNode.IsLocal() {
				relayHost = fallbackHost
			}
			if relayHost == "" {
				continue
			}
			fwdRemark := strings.TrimSpace(chain.entry.SubRemark)
			if fwdRemark == "" {
				fwdRemark = composeChainSubRemark(hopNames, node, ib)
			}
			chainXhttp := resolveChainXhttpSubConfig(chain.hops)
			relayLink := strings.TrimSpace(buildRelaySubLinkForInboundWithXhttp(ib, client, relayHost, chain.entry.ListenPort, fwdRemark, chainXhttp))
			if relayLink == "" {
				continue
			}
			effSort := ibSort
			subRank := 1
			if explicitRank, explicitSubRank, ok := resolveForwardGlobalSort(chain.entry.SubSortIndex); ok {
				effSort = explicitRank
				subRank = explicitSubRank
			}
			seq++
			candidates = append(candidates, sortableSubCandidate{
				item: SubPreviewItem{
					Key:      fmt.Sprintf("fwd:%d", chain.entry.Id),
					Kind:     "forward",
					Protocol: string(ib.Protocol),
					Remark:   fwdRemark,
					Address:  relayHost,
					Port:     chain.entry.ListenPort,
					Link:     relayLink,
					Links:    []string{relayLink},
				},
				tier:       0,
				sortIndex:  effSort,
				subRank:    subRank,
				tieBreakID: seq,
			})
		}
	}

	for _, chain := range externalChains {
		if hasApplicableUpstream[chain.entry.Id] && !chain.entry.ForceDirectSub {
			continue
		}
		if chain.terminalExternal == nil {
			continue
		}
		hopNames, ok := validateChainHops(chain.hops)
		if !ok {
			continue
		}
		relayNode := nodesByID[chain.entry.RelayNodeID]
		relayHost := relayNode.EffectivePublicHost()
		if relayHost == "" && relayNode.IsLocal() {
			relayHost = fallbackHost
		}
		if relayHost == "" {
			continue
		}
		parsedExt, pErr := ParseExternalProxyURI(chain.terminalExternal.ExternalLink)
		if pErr != nil {
			continue
		}
		fwdRemark := strings.TrimSpace(chain.entry.SubRemark)
		if fwdRemark == "" {
			termLabel := strings.TrimSpace(chain.terminalExternal.Remark)
			if termLabel == "" {
				termLabel = parsedExt.Remark
			}
			if termLabel == "" {
				termLabel = chain.terminalExternal.TargetHost
			}
			fwdRemark = composeExternalChainSubRemark(hopNames, termLabel)
		}
		chainXhttp := resolveChainXhttpSubConfig(chain.hops)
		rewritten, rErr := RewriteExternalProxyURIWithXhttp(chain.terminalExternal.ExternalLink, relayHost, chain.entry.ListenPort, fwdRemark, chainXhttp)
		if rErr != nil || strings.TrimSpace(rewritten) == "" {
			continue
		}
		effSort := 1
		subRank := 2
		if explicitRank, explicitSubRank, ok := resolveForwardGlobalSort(chain.entry.SubSortIndex); ok {
			effSort = explicitRank
			subRank = explicitSubRank
		}
		seq++
		candidates = append(candidates, sortableSubCandidate{
			item: SubPreviewItem{
				Key:      fmt.Sprintf("fwd:%d", chain.entry.Id),
				Kind:     "external_forward",
				Protocol: parsedExt.Protocol,
				Remark:   fwdRemark,
				Address:  relayHost,
				Port:     chain.entry.ListenPort,
				Link:     rewritten,
				Links:    []string{rewritten},
			},
			tier:       0,
			sortIndex:  effSort,
			subRank:    subRank,
			tieBreakID: seq,
		})
	}

	var extLinks []model.ClientExternalLink
	if err := db.Where("client_id = ? AND kind = ?", rec.Id, model.ExternalLinkKindLink).
		Order("sort_index ASC, id ASC").
		Find(&extLinks).Error; err != nil {
		return nil, err
	}
	for _, ext := range extLinks {
		val := strings.TrimSpace(ext.Value)
		if val == "" {
			continue
		}
		proto := "external"
		addr := ""
		port := 0
		dispRemark := strings.TrimSpace(ext.Remark)
		finalURI := val
		if parsed, pErr := ParseExternalProxyURI(val); pErr == nil {
			proto = parsed.Protocol
			addr = parsed.Host
			port = parsed.Port
			if dispRemark == "" {
				dispRemark = parsed.Remark
			} else if rewritten, rErr := RewriteExternalProxyURI(val, parsed.Host, parsed.Port, dispRemark); rErr == nil {
				finalURI = rewritten
			}
		}
		if dispRemark == "" {
			if addr != "" && port > 0 {
				dispRemark = fmt.Sprintf("%s:%d", addr, port)
			} else {
				dispRemark = "自定义外部节点"
			}
		}
		seq++
		candidates = append(candidates, sortableSubCandidate{
			item: SubPreviewItem{
				Key:      externalLinkItemKey(val),
				Kind:     "client_link",
				Protocol: proto,
				Remark:   dispRemark,
				Address:  addr,
				Port:     port,
				Link:     finalURI,
				Links:    []string{finalURI},
			},
			tier:       1,
			sortIndex:  ext.SortIndex,
			subRank:    0,
			tieBreakID: seq,
		})
	}

	return orderSubPreviewCandidates(candidates, rec.SubItemOrder), nil
}

func composeChainSubRemark(hopNames []string, landingNode *model.Node, ib *model.Inbound) string {
	parts := make([]string, 0, len(hopNames)+1)
	for _, raw := range hopNames {
		rName := strings.TrimSpace(raw)
		if rName == "" {
			rName = "中转"
		}
		parts = append(parts, rName)
	}
	lName := ""
	if landingNode != nil && strings.TrimSpace(landingNode.Name) != "" {
		lName = strings.TrimSpace(landingNode.Name)
	} else if ib != nil && strings.TrimSpace(ib.Remark) != "" {
		lName = strings.TrimSpace(ib.Remark)
	} else if ib != nil {
		lName = ib.Tag
	}
	if lName != "" {
		parts = append(parts, lName)
	}
	return strings.Join(parts, " → ")
}

func IsSubNotFound(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}
