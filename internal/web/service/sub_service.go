package service

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

var (
	subHostnameRegex = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)
	subUUIDRegex     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	subHex64Regex    = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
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

type subExternalProxy struct {
	ForceTLS             string
	Dest                 string
	Port                 int
	Remark               string
	SNI                  string
	Fingerprint          string
	ALPN                 []string
	PinnedPeerCertSha256 []string
	VerifyPeerCertByName string
	ECHConfigList        string
	VlessRoute           string
}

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

func externalLinkItemKey(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return "ext:" + hex.EncodeToString(sum[:6])
}

func parseStoredSubItemOrder(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var keys []string
	if err := json.Unmarshal([]byte(trimmed), &keys); err != nil {
		return nil
	}
	out := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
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

func encodeForwardGlobalSortRank(rank int) int {
	if rank <= 1 {
		return model.ForwardExplicitFirstSortIndex
	}
	return rank
}

func resolveForwardGlobalSort(stored int) (int, int, bool) {
	if stored == model.ForwardExplicitFirstSortIndex {
		return 1, -1, true
	}
	if stored > 1 {
		return stored, 0, true
	}
	return 0, 0, false
}

func (s *SubService) SaveOrderByEmail(email string, in SubOrderSaveInput) error {
	clean := strings.TrimSpace(email)
	if clean == "" {
		return common.NewError("用户标识不能为空")
	}
	rec, err := (&ClientService{}).GetRecordByEmail(nil, clean)
	if err != nil {
		return err
	}
	deduped := make([]string, 0, len(in.Keys))
	seen := make(map[string]struct{}, len(in.Keys))
	for _, k := range in.Keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		deduped = append(deduped, k)
	}
	orderJSON := ""
	if len(deduped) > 0 {
		raw, mErr := json.Marshal(deduped)
		if mErr != nil {
			return mErr
		}
		orderJSON = string(raw)
	}

	db := database.GetDB()
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.ClientRecord{}).Where("id = ?", rec.Id).Update("sub_item_order", orderJSON).Error; err != nil {
			return err
		}
		if !in.ApplyGlobal || len(deduped) == 0 {
			return nil
		}
		var extRows []model.ClientExternalLink
		if err := tx.Where("client_id = ? AND kind = ?", rec.Id, model.ExternalLinkKindLink).Find(&extRows).Error; err != nil {
			return err
		}
		extIDByKey := make(map[string]int, len(extRows))
		for _, row := range extRows {
			extIDByKey[externalLinkItemKey(row.Value)] = row.Id
		}

		globalRank := 0
		extRank := 0
		for _, k := range deduped {
			if after, ok := strings.CutPrefix(k, "ib:"); ok {
				ibID, convErr := strconv.Atoi(after)
				if convErr == nil && ibID > 0 {
					globalRank++
					if uErr := tx.Model(&model.Inbound{}).Where("id = ?", ibID).Update("sub_sort_index", globalRank).Error; uErr != nil {
						return uErr
					}
				}
			} else if after, ok := strings.CutPrefix(k, "fwd:"); ok {
				fwdID, convErr := strconv.Atoi(after)
				if convErr == nil && fwdID > 0 {
					globalRank++
					if uErr := tx.Model(&model.Forward{}).Where("id = ?", fwdID).Update("sub_sort_index", encodeForwardGlobalSortRank(globalRank)).Error; uErr != nil {
						return uErr
					}
				}
			} else if extID, ok := extIDByKey[k]; ok && extID > 0 {
				if uErr := tx.Model(&model.ClientExternalLink{}).Where("id = ?", extID).Update("sort_index", extRank).Error; uErr != nil {
					return uErr
				}
				extRank++
			}
		}
		return nil
	})
}

type sortableSubCandidate struct {
	item       SubPreviewItem
	tier       int
	sortIndex  int
	subRank    int
	tieBreakID int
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
			relayLink := strings.TrimSpace(buildRelaySubLinkForInbound(ib, client, relayHost, chain.entry.ListenPort, fwdRemark))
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
		rewritten, rErr := RewriteExternalProxyURI(chain.terminalExternal.ExternalLink, relayHost, chain.entry.ListenPort, fwdRemark)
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

	slices.SortStableFunc(candidates, func(a, b sortableSubCandidate) int {
		if a.tier != b.tier {
			return a.tier - b.tier
		}
		if a.sortIndex != b.sortIndex {
			return a.sortIndex - b.sortIndex
		}
		if a.subRank != b.subRank {
			return a.subRank - b.subRank
		}
		return a.tieBreakID - b.tieBreakID
	})

	customOrder := parseStoredSubItemOrder(rec.SubItemOrder)
	if len(customOrder) > 0 {
		ordered := make([]SubPreviewItem, 0, len(candidates))
		usedIdx := make([]bool, len(candidates))
		for _, k := range customOrder {
			for i := range candidates {
				if !usedIdx[i] && candidates[i].item.Key == k {
					ordered = append(ordered, candidates[i].item)
					usedIdx[i] = true
				}
			}
		}
		for i := range candidates {
			if !usedIdx[i] {
				ordered = append(ordered, candidates[i].item)
			}
		}
		return ordered, nil
	}

	out := make([]SubPreviewItem, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, c.item)
	}
	return out, nil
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

func buildRelaySubLinkForInbound(ib *model.Inbound, client model.Client, relayHost string, relayPort int, remark string) string {
	if ib == nil || relayHost == "" || relayPort < 1 || relayPort > 65535 {
		return ""
	}
	var settings map[string]any
	_ = json.Unmarshal([]byte(ib.Settings), &settings)
	if settings == nil {
		settings = map[string]any{}
	}
	var stream map[string]any
	_ = json.Unmarshal([]byte(ib.StreamSettings), &stream)
	if stream == nil {
		stream = map[string]any{}
	}
	return buildSingleProtocolSubLink(ib, settings, stream, client, relayHost, relayPort, "same", remark, nil)
}

func buildSubLinksForInbound(ib *model.Inbound, client model.Client, remark, hostOverride, fallbackHost string) []string {
	if ib == nil {
		return nil
	}
	addr := resolveSubShareHost(ib.Listen, ib.ShareAddr, ib.ShareAddrStrategy, hostOverride, fallbackHost)
	if addr == "" {
		return nil
	}

	var settings map[string]any
	_ = json.Unmarshal([]byte(ib.Settings), &settings)
	if settings == nil {
		settings = map[string]any{}
	}

	var stream map[string]any
	_ = json.Unmarshal([]byte(ib.StreamSettings), &stream)
	if stream == nil {
		stream = map[string]any{}
	}

	externals := parseSubExternalProxies(stream["externalProxy"])
	composeRemark := func(epRemark string) string {
		epRemark = strings.TrimSpace(epRemark)
		if remark != "" && epRemark != "" {
			return remark + "-" + epRemark
		}
		if epRemark != "" {
			return epRemark
		}
		return remark
	}

	if len(externals) == 0 {
		r := composeRemark("")
		link := buildSingleProtocolSubLink(ib, settings, stream, client, addr, ib.Port, "same", r, nil)
		if link == "" {
			return nil
		}
		return []string{link}
	}

	out := make([]string, 0, len(externals))
	for i := range externals {
		ep := &externals[i]
		targetHost := strings.TrimSpace(ep.Dest)
		if targetHost == "" {
			targetHost = addr
		}
		targetPort := ep.Port
		if targetPort <= 0 {
			targetPort = ib.Port
		}
		forceTLS := ep.ForceTLS
		if forceTLS == "" {
			forceTLS = "same"
		}
		r := composeRemark(ep.Remark)
		if link := buildSingleProtocolSubLink(ib, settings, stream, client, targetHost, targetPort, forceTLS, r, ep); link != "" {
			out = append(out, link)
		}
	}
	return out
}

func buildSingleProtocolSubLink(
	ib *model.Inbound,
	settings map[string]any,
	stream map[string]any,
	client model.Client,
	address string,
	port int,
	forceTLS string,
	remark string,
	ep *subExternalProxy,
) string {
	clientKey := client.SubID
	if clientKey == "" {
		clientKey = client.Email
	}
	switch ib.Protocol {
	case model.VLESS:
		return buildVlessSubLink(ib, settings, stream, client, clientKey, address, port, forceTLS, remark, ep)
	case model.VMESS:
		return buildVmessSubLink(settings, stream, client, address, port, forceTLS, remark, ep)
	case model.Trojan:
		return buildTrojanSubLink(stream, client, clientKey, address, port, forceTLS, remark, ep)
	case model.Shadowsocks:
		return buildShadowsocksSubLink(settings, stream, client, address, port, forceTLS, remark, ep)
	case model.Hysteria:
		return buildHysteriaSubLink(settings, stream, client, address, port, remark, ep)
	default:
		return ""
	}
}

func buildVlessSubLink(
	ib *model.Inbound,
	settings map[string]any,
	stream map[string]any,
	client model.Client,
	clientKey string,
	address string,
	port int,
	forceTLS string,
	remark string,
	ep *subExternalProxy,
) string {
	if client.ID == "" {
		return ""
	}
	network := subString(stream, "network", "tcp")
	streamSec := subString(stream, "security", "none")
	security := streamSec
	if forceTLS != "" && forceTLS != "same" {
		security = forceTLS
	}

	params := url.Values{}
	params.Set("type", network)
	params.Set("encryption", subString(settings, "encryption", "none"))

	writeSubNetworkParams(network, stream, params)
	applySubFinalMaskParams(stream["finalmask"], params)

	switch security {
	case "tls":
		params.Set("security", "tls")
		if streamSec == "tls" {
			writeSubTLSParams(stream, params, true)
		}
		applySubExternalProxyTLSParams(ep, params, security)
	case "reality":
		params.Set("security", "reality")
		if streamSec == "reality" {
			writeSubRealityParams(stream, params, clientKey)
		}
	default:
		params.Set("security", "none")
	}

	if client.Flow != "" && inboundCanEnableTlsFlow("vless", ib.StreamSettings, ib.Settings) {
		params.Set("flow", client.Flow)
	}

	route := ""
	if ep != nil {
		route = ep.VlessRoute
	}
	uid := applySubVlessRoute(client.ID, route)
	return buildProxyURI("vless", url.PathEscape(uid), address, port, params, remark)
}

func buildVmessSubLink(
	_ map[string]any,
	stream map[string]any,
	client model.Client,
	address string,
	port int,
	forceTLS string,
	remark string,
	ep *subExternalProxy,
) string {
	if client.ID == "" {
		return ""
	}
	network := subString(stream, "network", "tcp")
	streamSec := subString(stream, "security", "none")
	tlsVal := streamSec
	if forceTLS != "" && forceTLS != "same" {
		tlsVal = forceTLS
	}
	scy := client.Security
	if scy == "" {
		scy = "auto"
	}

	obj := map[string]any{
		"v":    "2",
		"ps":   remark,
		"add":  address,
		"port": port,
		"id":   client.ID,
		"scy":  scy,
		"net":  network,
		"tls":  tlsVal,
	}

	switch network {
	case "tcp":
		tcp := subMap(stream["tcpSettings"])
		header := subMap(tcp["header"])
		hType := subString(header, "type", "none")
		obj["type"] = hType
		if hType == "http" {
			req := subMap(header["request"])
			resp := subMap(header["response"])
			if paths := subStringSlice(req["path"]); len(paths) > 0 {
				obj["path"] = strings.Join(paths, ",")
			}
			host := subHeaderValue(resp["headers"], "host")
			if host == "" {
				host = subHeaderValue(req["headers"], "host")
			}
			if host != "" {
				obj["host"] = host
			}
		}
	case "kcp":
		kcp := subMap(stream["kcpSettings"])
		if mtu, ok := subInt(kcp["mtu"]); ok {
			obj["mtu"] = mtu
		}
		if tti, ok := subInt(kcp["tti"]); ok {
			obj["tti"] = tti
		}
	case "ws":
		ws := subMap(stream["wsSettings"])
		obj["path"] = subString(ws, "path", "/")
		host := subString(ws, "host", "")
		if host == "" {
			host = subHeaderValue(ws["headers"], "host")
		}
		obj["host"] = host
	case "grpc":
		grpcCfg := subMap(stream["grpcSettings"])
		obj["path"] = subString(grpcCfg, "serviceName", "")
		obj["authority"] = subString(grpcCfg, "authority", "")
		if subBool(grpcCfg["multiMode"]) {
			obj["type"] = "multi"
		}
	case "httpupgrade":
		hu := subMap(stream["httpupgradeSettings"])
		obj["path"] = subString(hu, "path", "/")
		host := subString(hu, "host", "")
		if host == "" {
			host = subHeaderValue(hu["headers"], "host")
		}
		obj["host"] = host
	case "xhttp":
		xhttp := subMap(stream["xhttpSettings"])
		obj["path"] = subString(xhttp, "path", "/")
		host := subString(xhttp, "host", "")
		if host == "" {
			host = subHeaderValue(xhttp["headers"], "host")
		}
		obj["host"] = host
		obj["type"] = subString(xhttp, "mode", "auto")
		if pad := subString(xhttp, "xPaddingBytes", ""); pad != "" {
			obj["x_padding_bytes"] = pad
		}
		if extra := buildSubXhttpExtra(xhttp); len(extra) > 0 {
			for k, v := range extra {
				obj[k] = v
			}
		}
	}

	if fm := serializeSubFinalMask(stream["finalmask"]); fm != "" {
		obj["fm"] = fm
	}

	if tlsVal == "tls" && streamSec == "tls" {
		tlsMap := subMap(stream["tlsSettings"])
		tlsInner := subMap(tlsMap["settings"])
		if sni := subString(tlsMap, "serverName", ""); sni != "" {
			obj["sni"] = sni
		}
		if fp := subFirstNonEmpty(subString(tlsInner, "fingerprint", ""), subString(tlsMap, "fingerprint", "")); fp != "" {
			obj["fp"] = fp
		}
		if alpn := subStringSlice(tlsMap["alpn"]); len(alpn) > 0 {
			obj["alpn"] = strings.Join(alpn, ",")
		}
		if ech := subString(tlsInner, "echConfigList", ""); ech != "" {
			obj["ech"] = ech
		}
		if vcn := subString(tlsInner, "verifyPeerCertByName", ""); vcn != "" {
			obj["vcn"] = vcn
		}
		if pins := subStringSlice(tlsInner["pinnedPeerCertSha256"]); len(pins) > 0 {
			obj["pcs"] = strings.Join(pins, ",")
		}
	}

	if ep != nil && tlsVal == "tls" {
		sni := ep.SNI
		if sni == "" {
			sni = ep.Dest
		}
		if sni != "" {
			obj["sni"] = sni
		}
		if ep.Fingerprint != "" {
			obj["fp"] = ep.Fingerprint
		}
		if len(ep.ALPN) > 0 {
			obj["alpn"] = strings.Join(ep.ALPN, ",")
		}
		if len(ep.PinnedPeerCertSha256) > 0 {
			obj["pcs"] = strings.Join(ep.PinnedPeerCertSha256, ",")
		}
		if ep.VerifyPeerCertByName != "" {
			obj["vcn"] = ep.VerifyPeerCertByName
		}
		if ep.ECHConfigList != "" {
			obj["ech"] = ep.ECHConfigList
		}
	}

	raw, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return ""
	}
	return "vmess://" + base64.StdEncoding.EncodeToString(raw)
}

func buildTrojanSubLink(
	stream map[string]any,
	client model.Client,
	clientKey string,
	address string,
	port int,
	forceTLS string,
	remark string,
	ep *subExternalProxy,
) string {
	if client.Password == "" {
		return ""
	}
	network := subString(stream, "network", "tcp")
	streamSec := subString(stream, "security", "none")
	security := streamSec
	if forceTLS != "" && forceTLS != "same" {
		security = forceTLS
	}

	params := url.Values{}
	params.Set("type", network)
	writeSubNetworkParams(network, stream, params)
	applySubFinalMaskParams(stream["finalmask"], params)

	switch security {
	case "tls":
		params.Set("security", "tls")
		if streamSec == "tls" {
			writeSubTLSParams(stream, params, false)
		}
		applySubExternalProxyTLSParams(ep, params, security)
	case "reality":
		params.Set("security", "reality")
		if streamSec == "reality" {
			writeSubRealityParams(stream, params, clientKey)
		}
	default:
		params.Set("security", "none")
	}

	return buildProxyURI("trojan", url.PathEscape(client.Password), address, port, params, remark)
}

func buildShadowsocksSubLink(
	settings map[string]any,
	stream map[string]any,
	client model.Client,
	address string,
	port int,
	forceTLS string,
	remark string,
	ep *subExternalProxy,
) string {
	method := subString(settings, "method", "")
	if method == "" {
		return ""
	}
	network := subString(stream, "network", "tcp")
	streamSec := subString(stream, "security", "none")
	security := streamSec
	if forceTLS != "" && forceTLS != "same" {
		security = forceTLS
	}

	params := url.Values{}
	params.Set("type", network)
	writeSubNetworkParams(network, stream, params)
	applySubFinalMaskParams(stream["finalmask"], params)

	if security == "tls" {
		params.Set("security", "tls")
		if streamSec == "tls" {
			writeSubTLSParams(stream, params, false)
		}
		applySubExternalProxyTLSParams(ep, params, security)
	}

	if network == "tcp" && params.Get("headerType") == "http" {
		host := params.Get("host")
		params.Del("type")
		params.Del("headerType")
		params.Del("host")
		params.Del("path")
		params.Set("plugin", "obfs-local;obfs=http;obfs-host="+host)
	}

	isSS2022 := strings.HasPrefix(method, "2022")
	isMultiUser := method != "2022-blake3-chacha20-poly1305"
	passwords := make([]string, 0, 2)
	if isSS2022 {
		passwords = append(passwords, subString(settings, "password", ""))
	}
	if isMultiUser {
		passwords = append(passwords, client.Password)
	}

	if isSS2022 {
		parts := make([]string, 0, 1+len(passwords))
		parts = append(parts, url.PathEscape(method))
		for _, pw := range passwords {
			parts = append(parts, url.PathEscape(pw))
		}
		userinfo := strings.Join(parts, ":")
		return buildProxyURI("ss", userinfo, address, port, params, remark)
	}

	rawUser := method + ":" + strings.Join(passwords, ":")
	userinfo := base64.RawURLEncoding.EncodeToString([]byte(rawUser))
	return buildProxyURI("ss", userinfo, address, port, params, remark)
}

func buildHysteriaSubLink(
	settings map[string]any,
	stream map[string]any,
	client model.Client,
	address string,
	port int,
	remark string,
	ep *subExternalProxy,
) string {
	if subString(stream, "security", "") != "tls" || client.Auth == "" {
		return ""
	}
	scheme := "hysteria"
	if ver, ok := subInt(settings["version"]); !ok || ver == 2 {
		scheme = "hysteria2"
	}

	params := url.Values{}
	params.Set("security", "tls")

	tlsMap := subMap(stream["tlsSettings"])
	tlsInner := subMap(tlsMap["settings"])
	if fp := subFirstNonEmpty(subString(tlsInner, "fingerprint", ""), subString(tlsMap, "fingerprint", "")); fp != "" {
		params.Set("fp", fp)
	}
	if alpn := subStringSlice(tlsMap["alpn"]); len(alpn) > 0 {
		params.Set("alpn", strings.Join(alpn, ","))
	}
	if ech := subString(tlsInner, "echConfigList", ""); ech != "" {
		params.Set("ech", ech)
	}
	if sni := subString(tlsMap, "serverName", ""); sni != "" {
		params.Set("sni", sni)
	}
	if vcn := subString(tlsInner, "verifyPeerCertByName", ""); vcn != "" {
		params.Set("vcn", vcn)
	}
	if pins := subStringSlice(tlsInner["pinnedPeerCertSha256"]); len(pins) > 0 {
		hexPins := make([]string, 0, len(pins))
		for _, pin := range pins {
			hexPins = append(hexPins, hysteriaSubPinHex(pin))
		}
		params.Set("pinSHA256", strings.Join(hexPins, ","))
	}
	if ep != nil && len(ep.PinnedPeerCertSha256) > 0 {
		hexPins := make([]string, 0, len(ep.PinnedPeerCertSha256))
		for _, pin := range ep.PinnedPeerCertSha256 {
			if pin != "" {
				hexPins = append(hexPins, hysteriaSubPinHex(pin))
			}
		}
		if len(hexPins) > 0 {
			params.Set("pinSHA256", strings.Join(hexPins, ","))
		}
	}

	fmMap := subMap(stream["finalmask"])
	if udpMasks, ok := fmMap["udp"].([]any); ok {
		for _, rawMask := range udpMasks {
			m := subMap(rawMask)
			if subString(m, "type", "") == "salamander" {
				mSettings := subMap(m["settings"])
				if obfsPw := subString(mSettings, "password", ""); obfsPw != "" {
					params.Set("obfs", "salamander")
					params.Set("obfs-password", obfsPw)
					break
				}
			}
		}
	}
	applySubFinalMaskParams(stream["finalmask"], params)

	quicParams := subMap(fmMap["quicParams"])
	udpHop := subMap(quicParams["udpHop"])
	if hopPorts := strings.TrimSpace(subString(udpHop, "ports", "")); hopPorts != "" {
		params.Set("mport", hopPorts)
	}

	return buildProxyURI(scheme, url.PathEscape(client.Auth), address, port, params, remark)
}

func buildProxyURI(scheme, userinfo, address string, port int, params url.Values, remark string) string {
	var b strings.Builder
	b.WriteString(scheme)
	b.WriteString("://")
	if userinfo != "" {
		b.WriteString(userinfo)
		b.WriteByte('@')
	}
	b.WriteString(formatSubURLHost(address))
	b.WriteByte(':')
	b.WriteString(strconv.Itoa(port))
	if q := params.Encode(); q != "" {
		b.WriteByte('?')
		b.WriteString(q)
	}
	if remark != "" {
		b.WriteByte('#')
		b.WriteString(encodeURIComponentStrict(remark))
	}
	return b.String()
}

func encodeURIComponentStrict(s string) string {
	escaped := url.QueryEscape(s)
	return strings.ReplaceAll(escaped, "+", "%20")
}

func writeSubNetworkParams(network string, stream map[string]any, params url.Values) {
	switch network {
	case "tcp":
		tcp := subMap(stream["tcpSettings"])
		header := subMap(tcp["header"])
		if subString(header, "type", "") == "http" {
			req := subMap(header["request"])
			resp := subMap(header["response"])
			if req != nil {
				paths := subStringSlice(req["path"])
				params.Set("path", strings.Join(paths, ","))
				host := subHeaderValue(resp["headers"], "host")
				if host == "" {
					host = subHeaderValue(req["headers"], "host")
				}
				if host != "" {
					params.Set("host", host)
				}
				params.Set("headerType", "http")
			}
		}
	case "kcp":
		kcp := subMap(stream["kcpSettings"])
		if mtu, ok := subInt(kcp["mtu"]); ok {
			params.Set("mtu", strconv.Itoa(mtu))
		}
		if tti, ok := subInt(kcp["tti"]); ok {
			params.Set("tti", strconv.Itoa(tti))
		}
	case "ws":
		ws := subMap(stream["wsSettings"])
		params.Set("path", subString(ws, "path", "/"))
		host := subString(ws, "host", "")
		if host == "" {
			host = subHeaderValue(ws["headers"], "host")
		}
		params.Set("host", host)
	case "grpc":
		grpcCfg := subMap(stream["grpcSettings"])
		params.Set("serviceName", subString(grpcCfg, "serviceName", ""))
		params.Set("authority", subString(grpcCfg, "authority", ""))
		if subBool(grpcCfg["multiMode"]) {
			params.Set("mode", "multi")
		}
	case "httpupgrade":
		hu := subMap(stream["httpupgradeSettings"])
		params.Set("path", subString(hu, "path", "/"))
		host := subString(hu, "host", "")
		if host == "" {
			host = subHeaderValue(hu["headers"], "host")
		}
		params.Set("host", host)
	case "xhttp":
		xhttp := subMap(stream["xhttpSettings"])
		if xhttp != nil {
			params.Set("path", subString(xhttp, "path", "/"))
			host := subString(xhttp, "host", "")
			if host == "" {
				host = subHeaderValue(xhttp["headers"], "host")
			}
			params.Set("host", host)
			params.Set("mode", subString(xhttp, "mode", "auto"))
			if pad := subString(xhttp, "xPaddingBytes", ""); pad != "" {
				params.Set("x_padding_bytes", pad)
			}
			if extra := buildSubXhttpExtra(xhttp); len(extra) > 0 {
				if raw, err := json.Marshal(extra); err == nil {
					params.Set("extra", string(raw))
				}
			}
		}
	}
}

func writeSubTLSParams(stream map[string]any, params url.Values, alwaysEmitEmptyFpAlpn bool) {
	tlsMap := subMap(stream["tlsSettings"])
	tlsInner := subMap(tlsMap["settings"])
	fp := subFirstNonEmpty(subString(tlsInner, "fingerprint", ""), subString(tlsMap, "fingerprint", ""))
	alpn := strings.Join(subStringSlice(tlsMap["alpn"]), ",")
	if alwaysEmitEmptyFpAlpn || fp != "" {
		params.Set("fp", fp)
	}
	if alwaysEmitEmptyFpAlpn || alpn != "" {
		params.Set("alpn", alpn)
	}
	if ech := subString(tlsInner, "echConfigList", ""); ech != "" {
		params.Set("ech", ech)
	}
	if sni := subString(tlsMap, "serverName", ""); sni != "" {
		params.Set("sni", sni)
	}
	if vcn := subString(tlsInner, "verifyPeerCertByName", ""); vcn != "" {
		params.Set("vcn", vcn)
	}
	if pins := subStringSlice(tlsInner["pinnedPeerCertSha256"]); len(pins) > 0 {
		params.Set("pcs", strings.Join(pins, ","))
	}
}

func writeSubRealityParams(stream map[string]any, params url.Values, clientKey string) {
	reality := subMap(stream["realitySettings"])
	rInner := subMap(reality["settings"])

	pbk := subFirstNonEmpty(subString(rInner, "publicKey", ""), subString(reality, "publicKey", ""))
	fp := subFirstNonEmpty(subString(rInner, "fingerprint", ""), subString(reality, "fingerprint", ""))
	params.Set("pbk", pbk)
	params.Set("fp", fp)

	sni := subString(rInner, "serverName", "")
	if sni == "" {
		if names := subStringSlice(reality["serverNames"]); len(names) > 0 {
			sni = names[0]
		}
	}
	if sni == "" {
		target := subFirstNonEmpty(subString(reality, "target", ""), subString(reality, "dest", ""))
		if target != "" {
			if h, _, err := net.SplitHostPort(target); err == nil {
				sni = h
			} else if idx := strings.IndexByte(target, ':'); idx > 0 {
				sni = target[:idx]
			}
		}
	}
	if sni != "" {
		params.Set("sni", sni)
	}

	if sids := subStringSlice(reality["shortIds"]); len(sids) > 0 {
		params.Set("sid", sids[0])
	}
	spiderSeed := subFirstNonEmpty(subString(rInner, "spiderX", ""), subString(reality, "spiderX", ""))
	if spx := deriveSubSpiderX(spiderSeed, clientKey); spx != "" {
		params.Set("spx", spx)
	}
	if pqv := subFirstNonEmpty(subString(rInner, "mldsa65Verify", ""), subString(reality, "mldsa65Verify", "")); pqv != "" {
		params.Set("pqv", pqv)
	}
}

func applySubExternalProxyTLSParams(ep *subExternalProxy, params url.Values, security string) {
	if ep == nil || security != "tls" {
		return
	}
	sni := ep.SNI
	if sni == "" {
		sni = ep.Dest
	}
	if sni != "" {
		params.Set("sni", sni)
	}
	if ep.Fingerprint != "" {
		params.Set("fp", ep.Fingerprint)
	}
	if len(ep.ALPN) > 0 {
		params.Set("alpn", strings.Join(ep.ALPN, ","))
	}
	if len(ep.PinnedPeerCertSha256) > 0 {
		params.Set("pcs", strings.Join(ep.PinnedPeerCertSha256, ","))
	}
	if ep.VerifyPeerCertByName != "" {
		params.Set("vcn", ep.VerifyPeerCertByName)
	}
	if ep.ECHConfigList != "" {
		params.Set("ech", ep.ECHConfigList)
	}
}

func buildSubXhttpExtra(xhttp map[string]any) map[string]any {
	if len(xhttp) == 0 {
		return nil
	}
	extra := map[string]any{}
	if mode := subString(xhttp, "mode", ""); mode != "" {
		extra["mode"] = mode
	}
	if pad := subString(xhttp, "xPaddingBytes", ""); pad != "" {
		extra["xPaddingBytes"] = pad
	}
	if subBool(xhttp["xPaddingObfsMode"]) {
		extra["xPaddingObfsMode"] = true
		for _, k := range []string{"xPaddingKey", "xPaddingHeader", "xPaddingPlacement", "xPaddingMethod"} {
			if v := subString(xhttp, k, ""); v != "" {
				extra[k] = v
			}
		}
	}
	coreDefaults := map[string]string{
		"scMaxEachPostBytes":   "1000000",
		"scMinPostsIntervalMs": "30",
	}
	for _, k := range []string{
		"uplinkHTTPMethod",
		"sessionIDPlacement",
		"sessionIDKey",
		"sessionIDTable",
		"sessionIDLength",
		"seqPlacement",
		"seqKey",
		"uplinkDataPlacement",
		"uplinkDataKey",
		"scMaxEachPostBytes",
		"scMinPostsIntervalMs",
	} {
		v := subString(xhttp, k, "")
		if v != "" && v != coreDefaults[k] {
			extra[k] = v
		}
	}
	if xmux := subMap(xhttp["xmux"]); len(xmux) > 0 {
		extra["xmux"] = xmux
	}
	if dl := subMap(xhttp["downloadSettings"]); len(dl) > 0 {
		extra["downloadSettings"] = dl
	}
	if subBool(xhttp["noGRPCHeader"]) {
		extra["noGRPCHeader"] = true
	}
	if chunk := subString(xhttp, "uplinkChunkSize", ""); chunk != "" && chunk != "0" {
		extra["uplinkChunkSize"] = chunk
	}
	if hdrs := subMap(xhttp["headers"]); len(hdrs) > 0 {
		clean := map[string]string{}
		for k, rawV := range hdrs {
			if strings.EqualFold(k, "host") {
				continue
			}
			if sv, ok := rawV.(string); ok {
				clean[k] = sv
			}
		}
		if len(clean) > 0 {
			extra["headers"] = clean
		}
	}
	if len(extra) == 0 {
		return nil
	}
	return extra
}

func applySubFinalMaskParams(finalmask any, params url.Values) {
	if fm := serializeSubFinalMask(finalmask); fm != "" {
		params.Set("fm", fm)
	}
}

func serializeSubFinalMask(finalmask any) string {
	if !hasShareableSubFinalMask(finalmask) {
		return ""
	}
	raw, err := json.Marshal(finalmask)
	if err != nil {
		return ""
	}
	return string(raw)
}

func hasShareableSubFinalMask(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case string:
		return x != ""
	case []any:
		for _, elem := range x {
			if hasShareableSubFinalMask(elem) {
				return true
			}
		}
		return false
	case map[string]any:
		for _, val := range x {
			if hasShareableSubFinalMask(val) {
				return true
			}
		}
		return false
	default:
		return true
	}
}

func deriveSubSpiderX(seed, clientKey string) string {
	if seed == "" && clientKey == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(seed + "|" + clientKey))
	return "/" + hex.EncodeToString(sum[:])[:15]
}

func applySubVlessRoute(id, route string) string {
	r := strings.TrimSpace(route)
	if r == "" {
		return id
	}
	n, err := strconv.Atoi(r)
	if err != nil || n < 0 || n > 65535 {
		return id
	}
	if !subUUIDRegex.MatchString(id) {
		return id
	}
	return fmt.Sprintf("%s%04x%s", id[:14], n, id[18:])
}

func hysteriaSubPinHex(pin string) string {
	stripped := strings.ReplaceAll(strings.TrimSpace(pin), ":", "")
	if subHex64Regex.MatchString(stripped) {
		return strings.ToLower(stripped)
	}
	std := strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimSpace(pin))
	raw, err := base64.StdEncoding.DecodeString(std)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(std, "="))
		if err != nil {
			return pin
		}
	}
	if len(raw) != 32 {
		return pin
	}
	return hex.EncodeToString(raw)
}

func formatSubURLHost(address string) string {
	bare := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(address), "["), "]")
	if strings.Contains(bare, ":") {
		return "[" + bare + "]"
	}
	return bare
}

func extractBareSubHost(reqHost string) string {
	trimmed := strings.TrimSpace(reqHost)
	if trimmed == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(trimmed, "[]")
}

func isLoopbackSubHost(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	return h == "localhost" || h == "::1" || strings.HasPrefix(h, "127.")
}

func preferPublicSubHost(reqBareHost, webDomain string) string {
	wd := strings.TrimSpace(webDomain)
	if wd != "" && (reqBareHost == "" || isLoopbackSubHost(reqBareHost)) {
		return wd
	}
	return reqBareHost
}

func normalizeSubShareHost(host string) string {
	h := strings.TrimSpace(host)
	if h == "" || strings.Contains(h, "://") || strings.HasPrefix(h, "//") || strings.ContainsAny(h, "/?#@") {
		return ""
	}
	bare := strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if ip := net.ParseIP(bare); ip != nil {
		if ip.To4() != nil {
			return ip.String()
		}
		return "[" + ip.String() + "]"
	}
	if subHostnameRegex.MatchString(h) {
		return h
	}
	return ""
}

func isShareableSubListen(listen string) string {
	trimmed := strings.TrimSpace(listen)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "@") {
		return ""
	}
	norm := normalizeSubShareHost(trimmed)
	if norm == "" {
		return ""
	}
	bare := strings.ToLower(strings.Trim(norm, "[]"))
	if bare == "0.0.0.0" || bare == "::" || bare == "::0" || isLoopbackSubHost(bare) {
		return ""
	}
	return norm
}

func resolveSubShareHost(listen, shareAddr, strategy, hostOverride, fallbackHost string) string {
	nodeAddr := normalizeSubShareHost(hostOverride)
	listenAddr := isShareableSubListen(listen)
	customAddr := normalizeSubShareHost(shareAddr)
	fallbackAddr := normalizeSubShareHost(fallbackHost)
	if fallbackAddr == "" {
		fallbackAddr = strings.TrimSpace(fallbackHost)
	}
	switch strategy {
	case "listen":
		return subFirstNonEmpty(listenAddr, nodeAddr, fallbackAddr)
	case "custom":
		return subFirstNonEmpty(customAddr, nodeAddr, listenAddr, fallbackAddr)
	default:
		return subFirstNonEmpty(nodeAddr, listenAddr, fallbackAddr)
	}
}

func parseSubExternalProxies(raw any) []subExternalProxy {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]subExternalProxy, 0, len(arr))
	for _, elem := range arr {
		m := subMap(elem)
		if len(m) == 0 {
			continue
		}
		port, _ := subInt(m["port"])
		out = append(out, subExternalProxy{
			ForceTLS:             subString(m, "forceTls", "same"),
			Dest:                 subString(m, "dest", ""),
			Port:                 port,
			Remark:               subString(m, "remark", ""),
			SNI:                  subString(m, "sni", ""),
			Fingerprint:          subString(m, "fingerprint", ""),
			ALPN:                 subStringSlice(m["alpn"]),
			PinnedPeerCertSha256: subStringSlice(m["pinnedPeerCertSha256"]),
			VerifyPeerCertByName: subString(m, "verifyPeerCertByName", ""),
			ECHConfigList:        subString(m, "echConfigList", ""),
			VlessRoute:           subString(m, "vlessRoute", ""),
		})
	}
	return out
}

func subMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func subString(m map[string]any, key, def string) string {
	if m == nil {
		return def
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return def
}

func subBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func subInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func subStringSlice(v any) []string {
	switch arr := v.(type) {
	case []string:
		out := make([]string, 0, len(arr))
		for _, s := range arr {
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func subHeaderValue(headers any, targetKey string) string {
	switch h := headers.(type) {
	case map[string]any:
		for k, rawV := range h {
			if !strings.EqualFold(k, targetKey) {
				continue
			}
			switch v := rawV.(type) {
			case string:
				return v
			case []any:
				if len(v) > 0 {
					if s, ok := v[0].(string); ok {
						return s
					}
				}
			}
		}
	}
	return ""
}

func subFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func IsSubNotFound(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}
