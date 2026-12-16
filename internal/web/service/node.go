package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/util/netsafe"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/web/runtime"
	"github.com/whjacksonli/xmb/v2/internal/web/websocket"
)

type NodeService struct{}

type NodeFormInput struct {
	Name          string `json:"name" form:"name"`
	Mode          string `json:"mode,omitempty" form:"mode"`
	Address       string `json:"address" form:"address"`
	PublicHost    string `json:"publicHost" form:"publicHost"`
	Role          string `json:"role" form:"role"`
	CountryCode   string `json:"countryCode" form:"countryCode"`
	Provider      string `json:"provider" form:"provider"`
	Remark        string `json:"remark" form:"remark"`
	SortOrder     int    `json:"sortOrder" form:"sortOrder"`
	QuotaBytes    int64  `json:"quotaBytes" form:"quotaBytes"`
	QuotaMode     string `json:"quotaMode" form:"quotaMode"`
	QuotaResetDay int    `json:"quotaResetDay" form:"quotaResetDay"`
	QuotaAction   string `json:"quotaAction" form:"quotaAction"`
	Enable        *bool  `json:"enable" form:"enable"`
}

func normalizeNodeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "relay":
		return "relay"
	case "both":
		return "both"
	default:
		return "landing"
	}
}

func normalizeQuotaMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "out", "up":
		return "out"
	case "down":
		return "down"
	case "max":
		return "max"
	default:
		return "both"
	}
}

func normalizeQuotaAction(action string) string {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "disable":
		return "disable"
	case "warn", "alert":
		return "alert"
	default:
		return "alert"
	}
}

func normalizeQuotaResetDay(day int) int {
	if day < 1 || day > 28 {
		return 1
	}
	return day
}

func normalizeCountryCode(cc string) string {
	cc = strings.ToUpper(strings.TrimSpace(cc))
	if len(cc) != 2 {
		return ""
	}
	for _, r := range cc {
		if r < 'A' || r > 'Z' {
			return ""
		}
	}
	return cc
}

func (s *NodeService) GetAll() ([]*model.Node, error) {
	db := database.GetDB()
	var nodes []*model.Node
	err := db.Model(model.Node{}).
		Order("CASE WHEN mode = 'local' THEN 0 ELSE 1 END ASC, sort_order ASC, id ASC").
		Find(&nodes).Error
	if err != nil || len(nodes) == 0 {
		return nodes, err
	}
	localID := database.LocalNodeID()
	xraySvc := XrayService{}
	for _, n := range nodes {
		if n.InboundTags == nil {
			n.InboundTags = []string{}
		}
		if n.Role == "" {
			n.Role = "landing"
		}
		if n.QuotaMode == "" {
			n.QuotaMode = "both"
		}
		if n.QuotaResetDay <= 0 {
			n.QuotaResetDay = 1
		}
		if n.QuotaAction == "" {
			n.QuotaAction = "alert"
		}
		if n.IsLocal() {
			n.Status = "online"
			n.XrayVersion = xraySvc.GetXrayVersion()
			if xraySvc.IsXrayRunning() {
				n.XrayState = "running"
				n.XrayError = ""
			} else {
				n.XrayState = "stop"
				n.XrayError = xraySvc.GetXrayResult()
			}
		} else if n.IsExternal() {
			n.Status = "manual"
			n.XrayVersion = ""
			n.XrayState = ""
			n.XrayError = ""
			n.ConfigDirty = false
		}
	}

	type inboundRow struct {
		Id     int
		NodeID *int  `gorm:"column:node_id"`
		Up     int64 `gorm:"column:up"`
		Down   int64 `gorm:"column:down"`
	}
	var inboundRows []inboundRow
	if err := db.Table("inbounds").
		Select("id, node_id, up, down").
		Scan(&inboundRows).Error; err != nil {
		return nodes, nil
	}
	inboundsByNode := make(map[int][]int, len(nodes))
	upByNode := make(map[int]int64, len(nodes))
	downByNode := make(map[int]int64, len(nodes))
	for _, row := range inboundRows {
		nid := localID
		if row.NodeID != nil && *row.NodeID > 0 {
			nid = *row.NodeID
		}
		if nid <= 0 {
			continue
		}
		inboundsByNode[nid] = append(inboundsByNode[nid], row.Id)
		upByNode[nid] += row.Up
		downByNode[nid] += row.Down
	}

	type forwardRow struct {
		Id          int
		RelayNodeID int   `gorm:"column:relay_node_id"`
		Up          int64 `gorm:"column:up"`
		Down        int64 `gorm:"column:down"`
	}
	var forwardRows []forwardRow
	forwardCountByNode := make(map[int]int, len(nodes))
	if err := db.Table("forwards").
		Select("id, relay_node_id, up, down").
		Scan(&forwardRows).Error; err == nil {
		for _, row := range forwardRows {
			if row.RelayNodeID <= 0 {
				continue
			}
			forwardCountByNode[row.RelayNodeID]++
			upByNode[row.RelayNodeID] += row.Up
			downByNode[row.RelayNodeID] += row.Down
		}
	}

	type clientCountRow struct {
		NodeID *int `gorm:"column:node_id"`
		Count  int  `gorm:"column:count"`
	}
	var clientCounts []clientCountRow
	if err := db.Raw(`
		SELECT inbounds.node_id AS node_id, COUNT(DISTINCT client_inbounds.client_id) AS count
		FROM inbounds
		JOIN client_inbounds ON client_inbounds.inbound_id = inbounds.id
		GROUP BY inbounds.node_id
	`).Scan(&clientCounts).Error; err == nil {
		countByNode := make(map[int]int, len(nodes))
		for _, row := range clientCounts {
			nid := localID
			if row.NodeID != nil && *row.NodeID > 0 {
				nid = *row.NodeID
			}
			if nid > 0 {
				countByNode[nid] += row.Count
			}
		}
		for _, n := range nodes {
			n.ClientCount = countByNode[n.Id]
		}
	}

	depletedByNode := make(map[int]int)
	disabledByNode := make(map[int]int)
	activeByNode := make(map[int]int)
	statuses, _ := s.nodeClientStatuses()
	seen := make(map[int]map[int]struct{}, len(nodes))
	for _, st := range statuses {
		nid := st.NodeID
		if nid <= 0 {
			nid = localID
		}
		if nid <= 0 {
			continue
		}
		clientsSeen := seen[nid]
		if clientsSeen == nil {
			clientsSeen = make(map[int]struct{})
			seen[nid] = clientsSeen
		}
		if _, dup := clientsSeen[st.ClientID]; dup {
			continue
		}
		clientsSeen[st.ClientID] = struct{}{}
		switch {
		case st.Depleted:
			depletedByNode[nid]++
		case st.Disabled:
			disabledByNode[nid]++
		default:
			activeByNode[nid]++
		}
	}
	onlineByGuid := s.onlineEmailsByGuid()
	selfGuid, _ := (&SettingService{}).GetPanelGuid()
	ambiguous := ambiguousNodeGuids(nodes, selfGuid)
	liveUpByNode, liveDownByNode := snapshotAgentNodeSpeeds()
	latestAgentTag, hasLatestAgent := MasterAgentReleaseTag()
	hub := agenthub.GetGlobal()
	for _, n := range nodes {
		if hasLatestAgent && n.IsAgent() {
			n.AgentLatest = strings.TrimPrefix(latestAgentTag, "v")
		}
		if n.IsAgent() && hub != nil {
			n.AgentE2E = hub.IsE2E(n.Id)
		}
		n.InboundCount = len(inboundsByNode[n.Id])
		n.ForwardCount = forwardCountByNode[n.Id]
		n.InboundUp = upByNode[n.Id]
		n.InboundDown = downByNode[n.Id]
		n.LiveUp = liveUpByNode[n.Id]
		n.LiveDown = liveDownByNode[n.Id]
		n.DepletedCount = depletedByNode[n.Id]
		n.DisabledCount = disabledByNode[n.Id]
		n.ActiveCount = activeByNode[n.Id]
		if n.IsLocal() {
			n.OnlineCount = len(onlineByGuid[selfGuid])
		} else {
			n.OnlineCount = len(onlineByGuid[effectiveNodeGuid(n, ambiguous)])
		}
	}

	return nodes, nil
}

type nodeClientStatus struct {
	InboundID int
	NodeID    int
	ClientID  int
	Depleted  bool
	Disabled  bool
}

func (s *NodeService) nodeClientStatuses() ([]nodeClientStatus, error) {
	type row struct {
		InboundID  int   `gorm:"column:inbound_id"`
		NodeID     int   `gorm:"column:node_id"`
		ClientID   int   `gorm:"column:client_id"`
		Enable     bool  `gorm:"column:enable"`
		Total      int64 `gorm:"column:total"`
		Up         int64 `gorm:"column:up"`
		Down       int64 `gorm:"column:down"`
		ExpiryTime int64 `gorm:"column:expiry_time"`
	}
	var rows []row
	if err := database.GetDB().Table("inbounds").
		Select("inbounds.id AS inbound_id, COALESCE(inbounds.node_id, 0) AS node_id, clients.id AS client_id, " +
			"clients.enable AS enable, ct.total AS total, ct.up AS up, ct.down AS down, ct.expiry_time AS expiry_time").
		Joins("JOIN client_inbounds ON client_inbounds.inbound_id = inbounds.id").
		Joins("JOIN clients ON clients.id = client_inbounds.client_id").
		Joins("LEFT JOIN client_traffics ct ON ct.email = clients.email").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	out := make([]nodeClientStatus, 0, len(rows))
	for _, r := range rows {
		st := nodeClientStatus{InboundID: r.InboundID, NodeID: r.NodeID, ClientID: r.ClientID}
		expired := r.ExpiryTime > 0 && r.ExpiryTime <= now
		exhausted := r.Total > 0 && r.Up+r.Down >= r.Total
		switch {
		case expired || exhausted:
			st.Depleted = true
		case !r.Enable:
			st.Disabled = true
		}
		out = append(out, st)
	}
	return out, nil
}

func (s *NodeService) onlineEmailsByGuid() map[string]map[string]struct{} {
	svc := InboundService{}
	byGuid := svc.GetOnlineClientsByGuid()
	out := make(map[string]map[string]struct{}, len(byGuid))
	for guid, emails := range byGuid {
		set := make(map[string]struct{}, len(emails))
		for _, email := range emails {
			set[email] = struct{}{}
		}
		out[guid] = set
	}
	return out
}

func effectiveNodeGuid(n *model.Node, ambiguous map[string]struct{}) string {
	if n.Guid == "" {
		return synthNodeGuid(n.Id)
	}
	if n.Id > 0 {
		if _, bad := ambiguous[n.Guid]; bad {
			return synthNodeGuid(n.Id)
		}
	}
	return n.Guid
}

func ambiguousNodeGuids(nodes []*model.Node, selfGuid string) map[string]struct{} {
	counts := make(map[string]int, len(nodes))
	for _, n := range nodes {
		if n.Id > 0 && n.Guid != "" {
			counts[n.Guid]++
		}
	}
	ambiguous := make(map[string]struct{})
	for guid, c := range counts {
		if c > 1 {
			ambiguous[guid] = struct{}{}
		}
	}
	if selfGuid != "" {
		if _, ok := counts[selfGuid]; ok {
			ambiguous[selfGuid] = struct{}{}
		}
	}
	return ambiguous
}

func effectiveNodeKey(node *model.Node) string {
	if node == nil {
		return ""
	}
	if node.Guid == "" {
		return synthNodeGuid(node.Id)
	}
	var sameGuid int64
	database.GetDB().Model(&model.Node{}).Where("guid = ?", node.Guid).Count(&sameGuid)
	masterGuid, _ := (&SettingService{}).GetPanelGuid()
	if sameGuid > 1 || node.Guid == masterGuid {
		return synthNodeGuid(node.Id)
	}
	return node.Guid
}

func (s *NodeService) GetById(id int) (*model.Node, error) {
	db := database.GetDB()
	n := &model.Node{}
	if err := db.Model(model.Node{}).Where("id = ?", id).First(n).Error; err != nil {
		return nil, err
	}
	if n.IsAgent() {
		if hub := agenthub.GetGlobal(); hub != nil {
			n.AgentE2E = hub.IsE2E(n.Id)
		}
	}
	return n, nil
}

func (s *NodeService) NodeExists(id int) (bool, error) {
	if id <= 0 {
		return false, nil
	}
	var count int64
	if err := database.GetDB().Model(model.Node{}).Where("id = ?", id).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func normalizeBasePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p = p + "/"
	}
	return p
}

func (s *NodeService) normalize(n *model.Node) error {
	n.Name = strings.TrimSpace(n.Name)
	n.ApiToken = strings.TrimSpace(n.ApiToken)
	n.Provider = strings.TrimSpace(n.Provider)
	n.CountryCode = normalizeCountryCode(n.CountryCode)
	n.Role = normalizeNodeRole(n.Role)
	n.QuotaMode = normalizeQuotaMode(n.QuotaMode)
	n.QuotaAction = normalizeQuotaAction(n.QuotaAction)
	n.QuotaResetDay = normalizeQuotaResetDay(n.QuotaResetDay)
	if n.QuotaBytes < 0 {
		n.QuotaBytes = 0
	}
	if strings.TrimSpace(n.PublicHost) != "" {
		ph, err := netsafe.NormalizeHost(n.PublicHost)
		if err != nil {
			return common.NewError(err.Error())
		}
		n.PublicHost = ph
	} else {
		n.PublicHost = ""
	}
	if n.Name == "" {
		return common.NewError("node name is required")
	}
	if n.Mode == "local" {
		if strings.TrimSpace(n.Address) != "" {
			addr, err := netsafe.NormalizeHost(n.Address)
			if err != nil {
				return common.NewError(err.Error())
			}
			n.Address = addr
		} else {
			n.Address = ""
		}
		if n.Port <= 0 {
			n.Port = 443
		}
		n.Scheme = "https"
		n.BasePath = "/"
		n.InboundSyncMode = "all"
		n.InboundTags = nil
		return nil
	}
	if n.IsExternal() {
		if n.PublicHost == "" && strings.TrimSpace(n.Address) != "" {
			ph, err := netsafe.NormalizeHost(n.Address)
			if err != nil {
				return common.NewError(err.Error())
			}
			n.PublicHost = ph
		}
		if n.PublicHost == "" {
			return common.NewError("自定义前置机必须填写对外连接地址（IP 或域名）")
		}
		n.Address = n.PublicHost
		n.QuotaBytes = 0
		n.QuotaExceeded = false
		n.Port = 443
		n.Scheme = "https"
		n.BasePath = "/"
		n.InboundSyncMode = "all"
		n.InboundTags = nil
		return nil
	}
	if strings.TrimSpace(n.Address) == "" && n.PublicHost != "" {
		n.Address = n.PublicHost
	}
	if strings.TrimSpace(n.Address) == "" && n.IsAgent() {
		n.Address = ""
	} else {
		addr, err := netsafe.NormalizeHost(n.Address)
		if err != nil {
			return common.NewError(err.Error())
		}
		n.Address = addr
	}
	if n.IsAgent() && n.Port <= 0 {
		n.Port = 443
	}
	if n.Port <= 0 || n.Port > 65535 {
		return common.NewError("node port must be 1-65535")
	}
	if n.Scheme != "http" && n.Scheme != "https" {
		n.Scheme = "https"
	}
	if n.TlsVerifyMode != "skip" && n.TlsVerifyMode != "pin" {
		n.TlsVerifyMode = "verify"
	}
	n.PinnedCertSha256 = strings.TrimSpace(n.PinnedCertSha256)
	if n.InboundSyncMode != "selected" {
		n.InboundSyncMode = "all"
		n.InboundTags = nil
	} else {
		seen := make(map[string]struct{}, len(n.InboundTags))
		tags := make([]string, 0, len(n.InboundTags))
		for _, tag := range n.InboundTags {
			tag = strings.TrimSpace(tag)
			if tag == "" {
				continue
			}
			if _, ok := seen[tag]; ok {
				continue
			}
			seen[tag] = struct{}{}
			tags = append(tags, tag)
		}
		n.InboundTags = tags
	}
	if n.TlsVerifyMode == "pin" {
		if _, err := agentproto.DecodeCertPin(n.PinnedCertSha256); err != nil {
			return common.NewError(err.Error())
		}
	}
	n.BasePath = normalizeBasePath(n.BasePath)
	return nil
}

func (s *NodeService) Create(n *model.Node) error {
	if err := s.normalize(n); err != nil {
		return err
	}
	db := database.GetDB()
	return db.Create(n).Error
}

func (s *NodeService) Update(id int, in *model.Node) error {
	if err := s.normalize(in); err != nil {
		return err
	}
	inboundTagsJSON, err := json.Marshal(in.InboundTags)
	if err != nil {
		return err
	}
	db := database.GetDB()
	existing := &model.Node{}
	if err := db.Where("id = ?", id).First(existing).Error; err != nil {
		return err
	}
	updates := map[string]any{
		"name":                  in.Name,
		"remark":                in.Remark,
		"scheme":                in.Scheme,
		"address":               in.Address,
		"port":                  in.Port,
		"base_path":             in.BasePath,
		"api_token":             in.ApiToken,
		"enable":                in.Enable,
		"allow_private_address": in.AllowPrivateAddress,
		"tls_verify_mode":       in.TlsVerifyMode,
		"pinned_cert_sha256":    in.PinnedCertSha256,
		"inbound_sync_mode":     in.InboundSyncMode,
		"inbound_tags":          string(inboundTagsJSON),
		"outbound_tag":          in.OutboundTag,
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(model.Node{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		return s.MarkNodeDirtyTx(tx, id)
	}); err != nil {
		return err
	}
	if mgr := runtime.GetManager(); mgr != nil {
		mgr.InvalidateNode(id)
	}
	return nil
}

func (s *NodeService) EnsureInboundTagAllowed(nodeID int, tag string) error {
	return s.EnsureInboundTagAllowedTx(database.GetDB(), nodeID, tag)
}

func (s *NodeService) EnsureInboundTagAllowedTx(tx *gorm.DB, nodeID int, tag string) error {
	tag = strings.TrimSpace(tag)
	if nodeID <= 0 || tag == "" {
		return nil
	}
	if tx == nil {
		tx = database.GetDB()
	}
	node := &model.Node{}
	if err := tx.Where("id = ?", nodeID).First(node).Error; err != nil {
		return err
	}
	if node.InboundSyncMode != "selected" {
		return nil
	}
	if slices.Contains(node.InboundTags, tag) {
		return nil
	}
	buf, err := json.Marshal(append(node.InboundTags, tag))
	if err != nil {
		return err
	}
	return tx.Model(model.Node{}).Where("id = ?", nodeID).
		Updates(map[string]any{"inbound_tags": string(buf)}).Error
}

func (s *NodeService) Delete(id int) error {
	return s.DeleteWithOptions(context.Background(), id, false)
}

func (s *NodeService) DeleteWithOptions(ctx context.Context, id int, cascade bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	db := database.GetDB()
	var guid string
	var n model.Node
	if err := db.Select("id, guid, mode").Where("id = ?", id).First(&n).Error; err == nil {
		if n.Mode == "local" {
			return common.NewError("无法删除主控本机节点")
		}
		guid = n.Guid
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}

	if !cascade {
		var attached int64
		if err := db.Model(&model.Inbound{}).Where("node_id = ?", id).Count(&attached).Error; err != nil {
			return err
		}
		if attached > 0 {
			return common.NewError(fmt.Sprintf("无法删除节点：该节点仍有 %d 个关联入站，请先删除入站或使用级联删除", attached))
		}
		var attachedForwards int64
		if err := db.Model(&model.Forward{}).Where("relay_node_id = ?", id).Count(&attachedForwards).Error; err != nil {
			return err
		}
		if attachedForwards > 0 {
			return common.NewError(fmt.Sprintf("无法删除节点：该中转节点仍有 %d 条转发规则，请先删除或迁移这些转发规则", attachedForwards))
		}
		var upstreamForwards int64
		if err := db.Table("forwards").
			Joins("JOIN inbounds ON inbounds.id = forwards.target_inbound_id").
			Where("inbounds.node_id = ?", id).
			Count(&upstreamForwards).Error; err != nil {
			return err
		}
		if upstreamForwards > 0 {
			return common.NewError(fmt.Sprintf("无法删除节点：仍有 %d 条上游转发规则指向该节点入站，请先删除转发或使用级联删除", upstreamForwards))
		}
	}

	localID := database.LocalNodeID()
	var deletedInboundIDs []int
	var deletedForwards []model.Forward
	dirtyUpstreamNodes := make(map[int]struct{})
	var localOps []localRelayForwardOp
	var localMeta localBatchSyncMeta

	if err := db.Transaction(func(tx *gorm.DB) error {
		if cascade {
			if err := tx.Model(&model.Inbound{}).Where("node_id = ?", id).Pluck("id", &deletedInboundIDs).Error; err != nil {
				return err
			}
			var seedForwards []model.Forward
			fq := tx.Where("relay_node_id = ?", id)
			if len(deletedInboundIDs) > 0 {
				fq = tx.Where("relay_node_id = ? OR target_inbound_id IN ?", id, deletedInboundIDs)
			}
			if err := fq.Find(&seedForwards).Error; err != nil {
				return err
			}
			collectedByID := make(map[int]model.Forward, len(seedForwards))
			frontier := make([]int, 0, len(seedForwards))
			for _, f := range seedForwards {
				collectedByID[f.Id] = f
				frontier = append(frontier, f.Id)
			}
			for round := 0; round < maxForwardChainHops && len(frontier) > 0; round++ {
				var parents []model.Forward
				if err := tx.Where("target_forward_id IN ?", frontier).Find(&parents).Error; err != nil {
					return err
				}
				nextFrontier := make([]int, 0, len(parents))
				for _, p := range parents {
					if _, seen := collectedByID[p.Id]; !seen {
						collectedByID[p.Id] = p
						nextFrontier = append(nextFrontier, p.Id)
					}
				}
				frontier = nextFrontier
			}
			if len(collectedByID) > 0 {
				forwardIDs := make([]int, 0, len(collectedByID))
				for _, f := range collectedByID {
					forwardIDs = append(forwardIDs, f.Id)
					deletedForwards = append(deletedForwards, f)
					if f.RelayNodeID > 0 && f.RelayNodeID != id {
						dirtyUpstreamNodes[f.RelayNodeID] = struct{}{}
						if localID > 0 && f.RelayNodeID == localID && f.IsActive() {
							localOps = append(localOps, localRelayForwardOp{delTag: f.InboundTag()})
						}
					}
				}
				if err := tx.Where("id IN ?", forwardIDs).Delete(&model.Forward{}).Error; err != nil {
					return err
				}
				for upstreamID := range dirtyUpstreamNodes {
					rev, err := markNodeDirtyAndReadRevTx(tx, s, upstreamID)
					if err != nil {
						return err
					}
					if localID > 0 && upstreamID == localID {
						localMeta.recordBump(rev)
					}
				}
			}
			if len(deletedInboundIDs) > 0 {
				if err := tx.Where("inbound_id IN ?", deletedInboundIDs).Delete(&model.ClientInbound{}).Error; err != nil {
					return err
				}
				if err := tx.Where("master_id IN ? OR child_id IN ?", deletedInboundIDs, deletedInboundIDs).Delete(&model.InboundFallback{}).Error; err != nil {
					return err
				}
				if err := tx.Where("id IN ?", deletedInboundIDs).Delete(&model.Inbound{}).Error; err != nil {
					return err
				}
			}
		}

		if err := tx.Where("node_id = ?", id).Delete(&model.NodeXraySetting{}).Error; err != nil {
			return err
		}
		if err := tx.Where("node_id = ?", id).Delete(&model.FirewallRule{}).Error; err != nil {
			return err
		}
		if err := tx.Where("node_id = ?", id).Delete(&model.NodeClientTraffic{}).Error; err != nil {
			return err
		}
		if err := tx.Where("id = ?", -id).Delete(&model.XrayTrafficReceipt{}).Error; err != nil {
			return err
		}
		guids := []string{synthNodeGuid(id)}
		if guid != "" {
			guids = append(guids, guid)
		}
		if err := tx.Where("node_guid IN ?", guids).Delete(&model.NodeClientIp{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&model.Node{}).Error
	}); err != nil {
		return err
	}

	for _, f := range deletedForwards {
		ClearForwardProbeHistory(f.Id)
	}
	if len(dirtyUpstreamNodes) > 0 || len(localOps) > 0 {
		(&ForwardService{}).syncBatchRelayChangesWithMeta(ctx, dirtyUpstreamNodes, localOps, localMeta)
	}

	clearAgentLiveTraffic(id)
	clearAgentOnlineUsers(id)
	(&InboundService{}).ClearNodeOnlineClients(id)
	if mgr := runtime.GetManager(); mgr != nil {
		mgr.InvalidateNode(id)
	}
	if hub := agenthub.GetGlobal(); hub != nil {
		hub.Disconnect(id, "node deleted")
	}
	if len(deletedInboundIDs) > 0 {
		websocket.BroadcastInvalidate(websocket.MessageTypeInbounds)
		websocket.BroadcastInvalidate(websocket.MessageTypeClients)
	}
	if len(deletedForwards) > 0 {
		BroadcastNodesAndForwardsIfConnected()
	} else {
		s.BroadcastNodesIfConnected()
	}
	return nil
}

func (s *NodeService) SetEnable(id int, enable bool) error {
	db := database.GetDB()
	var existing model.Node
	if err := db.Select("id, mode").Where("id = ?", id).First(&existing).Error; err != nil {
		return err
	}
	if existing.IsLocal() && !enable {
		return common.NewError("cannot disable local master node")
	}
	if err := db.Model(model.Node{}).Where("id = ?", id).Update("enable", enable).Error; err != nil {
		return err
	}
	if mgr := runtime.GetManager(); mgr != nil {
		mgr.InvalidateNode(id)
	}
	if !existing.IsExternal() {
		if hub := agenthub.GetGlobal(); hub != nil {
			if !enable {
				hub.Disconnect(id, "node disabled")
			} else {
				hub.TriggerSync(id)
			}
		}
	}
	s.BroadcastNodesIfConnected()
	return nil
}

var warnedDupGuid sync.Map

func (s *NodeService) warnOnDuplicateGuid(id int, guid string) {
	var clash int64
	database.GetDB().Model(&model.Node{}).Where("guid = ? AND id <> ?", guid, id).Count(&clash)
	masterGuid, _ := (&SettingService{}).GetPanelGuid()
	if clash == 0 && guid != masterGuid {
		warnedDupGuid.Delete(id)
		return
	}
	if prev, ok := warnedDupGuid.Load(id); ok && prev == guid {
		return
	}
	warnedDupGuid.Store(id, guid)
	logger.Warningf("node %d reports panelGuid %s already used by another node or the master", id, guid)
}

func (s *NodeService) MarkNodeDirty(id int) error {
	if err := s.MarkNodeDirtyTx(database.GetDB(), id); err != nil {
		return err
	}
	if hub := agenthub.GetGlobal(); hub != nil {
		hub.TriggerSync(id)
	}
	return nil
}

func (s *NodeService) MarkNodeDirtyTx(tx *gorm.DB, id int) error {
	if id <= 0 {
		return nil
	}
	if tx == nil {
		return errors.New("nil db transaction")
	}
	return tx.Model(model.Node{}).
		Where("id = ? AND COALESCE(mode, '') <> ?", id, "external").
		Updates(map[string]any{
			"config_dirty":    true,
			"config_dirty_at": time.Now().UnixMilli(),
			"config_rev":      gorm.Expr("COALESCE(config_rev, 0) + 1"),
		}).Error
}

func (s *NodeService) ClearNodeDirty(id int, dirtyAt int64) error {
	if id <= 0 {
		return nil
	}
	return database.GetDB().Model(model.Node{}).
		Where("id = ? AND config_dirty_at = ?", id, dirtyAt).
		Update("config_dirty", false).Error
}

func (s *NodeService) MarkNodeInboundsAdopted(id int) error {
	if id <= 0 {
		return nil
	}
	return database.GetDB().Model(model.Node{}).
		Where("id = ? AND inbounds_adopted_at = 0", id).
		Update("inbounds_adopted_at", time.Now().Unix()).Error
}

func (s *NodeService) NodeSyncState(id int) (enabled bool, status string, dirty bool, dirtyAt int64, err error) {
	if id <= 0 {
		return false, "", false, 0, errors.New("invalid node id")
	}
	var row model.Node
	err = database.GetDB().Model(model.Node{}).
		Select("enable", "status", "config_dirty", "config_dirty_at", "mode").
		Where("id = ?", id).
		First(&row).Error
	if err != nil {
		return false, "", false, 0, err
	}
	if row.Mode == "local" {
		return true, "online", false, 0, nil
	}
	if row.Mode == "external" {
		return row.Enable, "manual", false, 0, nil
	}
	return row.Enable, row.Status, row.ConfigDirty, row.ConfigDirtyAt, nil
}

func (s *NodeService) IsNodePending(id int) bool {
	enabled, status, _, _, err := s.NodeSyncState(id)
	if err != nil {
		return false
	}
	return !enabled || status != "online"
}

type NodeTopoPositionItem struct {
	Id    int      `json:"id" example:"1"`
	TopoX *float64 `json:"topoX,omitempty"`
	TopoY *float64 `json:"topoY,omitempty"`
}

func (s *NodeService) UpdateTopoPositions(positions []NodeTopoPositionItem, reset bool) error {
	db := database.GetDB()
	if reset {
		if err := db.Model(&model.Node{}).Where("1 = 1").Updates(map[string]any{
			"topo_x": nil,
			"topo_y": nil,
		}).Error; err != nil {
			return err
		}
		s.BroadcastNodesIfConnected()
		return nil
	}
	if len(positions) == 0 {
		return nil
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		for _, item := range positions {
			if item.Id <= 0 {
				continue
			}
			if err := tx.Model(&model.Node{}).Where("id = ?", item.Id).Updates(map[string]any{
				"topo_x": item.TopoX,
				"topo_y": item.TopoY,
			}).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	s.BroadcastNodesIfConnected()
	return nil
}
