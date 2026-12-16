package service

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

// ClientSlim is the row-shape used by the clients page. It drops fields the
// table never reads (UUID, password, auth, flow, security, reverse, tgId)
// so the list payload stays compact even when the panel manages thousands
// of clients. Modals that need the full record still call /get/:email.
type ClientSlim struct {
	Email      string              `json:"email"`
	SubID      string              `json:"subId,omitempty"`
	Enable     bool                `json:"enable"`
	TotalGB    int64               `json:"totalGB"`
	ExpiryTime int64               `json:"expiryTime"`
	LimitIP    int                 `json:"limitIp"`
	Reset      int                 `json:"reset"`
	Comment    string              `json:"comment,omitempty"`
	InboundIds []int               `json:"inboundIds"`
	Traffic    *xray.ClientTraffic `json:"traffic,omitempty"`
	CreatedAt  int64               `json:"createdAt"`
	UpdatedAt  int64               `json:"updatedAt"`
}

// ClientPageParams are the query params accepted by /panel/api/clients/list/paged.
// All fields are optional — the empty value means "no filter" / defaults.
//
// Filter / Protocol / Inbound accept either a single value or a comma-separated
// list; matching is OR within a field and AND across fields. The numeric range
// fields treat 0 as "unset" on the lower bound and 0 (or negative) as
// "unbounded" on the upper bound.
type ClientPageParams struct {
	Page     int    `form:"page"`
	PageSize int    `form:"pageSize"`
	Search   string `form:"search"`
	Filter   string `form:"filter"`
	Protocol string `form:"protocol"`
	Inbound  string `form:"inbound"`
	Sort     string `form:"sort"`
	Order    string `form:"order"`

	ExpiryFrom  int64  `form:"expiryFrom"`
	ExpiryTo    int64  `form:"expiryTo"`
	UsageFrom   int64  `form:"usageFrom"`
	UsageTo     int64  `form:"usageTo"`
	AutoRenew   string `form:"autoRenew"`
	HasComment  string `form:"hasComment"`
	OmitSummary bool   `form:"omitSummary"`
}

// ClientPageResponse is the shape returned by ListPaged. `Total` is the
// row count in the DB; `Filtered` is the count after Search/Filter/Protocol
// were applied, before pagination. The page contains at most PageSize items.
// Summary is computed across the full DB row set so dashboard counters
// on the clients page stay stable as the user paginates/filters.
type ClientPageResponse struct {
	Items    []ClientSlim   `json:"items"`
	Total    int            `json:"total"`
	Filtered int            `json:"filtered"`
	Page     int            `json:"page"`
	PageSize int            `json:"pageSize"`
	Summary  ClientsSummary `json:"summary"`
}

// ClientsSummary collects per-bucket counts plus the matching email lists so
// the clients page can render the dashboard stat cards and their hover
// popovers without shipping the full client array.
type ClientsSummary struct {
	Total    int      `json:"total"`
	Active   int      `json:"active"`
	Online   []string `json:"online"`
	Depleted []string `json:"depleted"`
	Expiring []string `json:"expiring"`
	Deactive []string `json:"deactive"`
}

const (
	clientPageDefaultSize = 25
	clientPageMaxSize     = 200
)

// ListPaged loads every client (with traffic + attachments) into memory,
// applies the requested filter / search / protocol predicates, sorts, and
// returns the requested page along with total and filtered counts. The DB
// query itself is unchanged from List(); the win is that the response
// only carries 25-ish slim rows over the wire instead of all 2000 full
// records, which on real panels was the dominant cost.
func (s *ClientService) ListPaged(inboundSvc *InboundService, settingSvc *SettingService, params ClientPageParams) (*ClientPageResponse, error) {
	pageSize := params.PageSize
	if pageSize <= 0 {
		pageSize = clientPageDefaultSize
	}
	if pageSize > clientPageMaxSize {
		pageSize = clientPageMaxSize
	}
	page := params.Page
	if page <= 0 {
		page = 1
	}

	var onlines []string
	if inboundSvc != nil {
		onlines = inboundSvc.GetOnlineClients()
	}
	onlineSet := make(map[string]struct{}, len(onlines))
	for _, e := range onlines {
		onlineSet[e] = struct{}{}
	}

	var expireDiffMs, trafficDiffBytes int64
	if settingSvc != nil {
		if v, err := settingSvc.GetExpireDiff(); err == nil {
			expireDiffMs = int64(v) * 86400000
		}
		if v, err := settingSvc.GetTrafficDiff(); err == nil {
			trafficDiffBytes = int64(v) * 1073741824
		}
	}

	nowMs := time.Now().UnixMilli()
	db := database.GetDB()
	if canSQLPageClients(db, params, len(onlines)) {
		return s.listPagedSQL(db, page, pageSize, params, onlines, onlineSet, nowMs, expireDiffMs, trafficDiffBytes)
	}
	return s.listPagedInMemory(inboundSvc, page, pageSize, params, onlineSet, nowMs, expireDiffMs, trafficDiffBytes)
}

func canSQLPageClients(db *gorm.DB, params ClientPageParams, onlineCount int) bool {
	if db == nil || hasGlobalTraffic(db) {
		return false
	}
	if onlineCount > sqlInChunk && slices.Contains(parseCSVStrings(params.Filter), "online") {
		return false
	}
	switch strings.TrimSpace(params.Sort) {
	case "", "email", "enable", "createdAt", "updatedAt":
		return true
	default:
		return false
	}
}

func (s *ClientService) listPagedSQL(
	db *gorm.DB,
	page int,
	pageSize int,
	params ClientPageParams,
	onlines []string,
	onlineSet map[string]struct{},
	nowMs int64,
	expireDiffMs int64,
	trafficDiffBytes int64,
) (*ClientPageResponse, error) {
	var (
		summary ClientsSummary
		total   int
	)
	if params.OmitSummary {
		var totalRows int64
		if err := db.Model(&model.ClientRecord{}).Count(&totalRows).Error; err != nil {
			return nil, err
		}
		total = int(totalRows)
		summary = ClientsSummary{
			Total:    total,
			Online:   []string{},
			Depleted: []string{},
			Expiring: []string{},
			Deactive: []string{},
		}
	} else {
		var err error
		summary, err = queryClientsSummarySQL(db, onlineSet, nowMs, expireDiffMs, trafficDiffBytes)
		if err != nil {
			return nil, err
		}
		total = summary.Total
	}

	if total == 0 {
		return &ClientPageResponse{
			Items:    []ClientSlim{},
			Total:    0,
			Filtered: 0,
			Page:     page,
			PageSize: pageSize,
			Summary:  summary,
		}, nil
	}

	protocols := parseCSVStrings(params.Protocol)
	var protoInboundIDs []int
	if len(protocols) > 0 {
		var ibRows []struct {
			ID       int    `gorm:"column:id"`
			Protocol string `gorm:"column:protocol"`
		}
		if err := db.Table("inbounds").Select("id, protocol").Scan(&ibRows).Error; err != nil {
			return nil, err
		}
		for _, r := range ibRows {
			if slices.Contains(protocols, strings.ToLower(strings.TrimSpace(r.Protocol))) {
				protoInboundIDs = append(protoInboundIDs, r.ID)
			}
		}
		if len(protoInboundIDs) == 0 {
			return &ClientPageResponse{
				Items:    []ClientSlim{},
				Total:    total,
				Filtered: 0,
				Page:     page,
				PageSize: pageSize,
				Summary:  summary,
			}, nil
		}
	}

	baseQ, impossible := buildClientPageFilterQuerySQL(db, params, protoInboundIDs, onlines, nowMs, expireDiffMs, trafficDiffBytes)
	if impossible {
		return &ClientPageResponse{
			Items:    []ClientSlim{},
			Total:    total,
			Filtered: 0,
			Page:     page,
			PageSize: pageSize,
			Summary:  summary,
		}, nil
	}

	var filteredCount64 int64
	if err := baseQ.Session(&gorm.Session{}).Count(&filteredCount64).Error; err != nil {
		return nil, err
	}
	filteredCount := int(filteredCount64)
	start := (page - 1) * pageSize
	if filteredCount == 0 || start >= filteredCount {
		return &ClientPageResponse{
			Items:    []ClientSlim{},
			Total:    total,
			Filtered: filteredCount,
			Page:     page,
			PageSize: pageSize,
			Summary:  summary,
		}, nil
	}

	var pageRecords []clientPageRecordRow
	orderedQ := applyClientPageSortSQL(baseQ.Session(&gorm.Session{}), params.Sort, params.Order)
	if err := orderedQ.
		Select("clients.id, clients.email, clients.sub_id, clients.enable, clients.total_gb, clients.expiry_time, clients.limit_ip, clients.reset, clients.comment, clients.created_at, clients.updated_at").
		Offset(start).
		Limit(pageSize).
		Scan(&pageRecords).Error; err != nil {
		return nil, err
	}

	items, err := hydrateClientSlimPageSQL(db, pageRecords)
	if err != nil {
		return nil, err
	}

	return &ClientPageResponse{
		Items:    items,
		Total:    total,
		Filtered: filteredCount,
		Page:     page,
		PageSize: pageSize,
		Summary:  summary,
	}, nil
}

func queryClientsSummarySQL(db *gorm.DB, onlineSet map[string]struct{}, nowMs, expireDiffMs, trafficDiffBytes int64) (ClientsSummary, error) {
	type summaryRow struct {
		Email      string `gorm:"column:email"`
		Enable     bool   `gorm:"column:enable"`
		TotalGB    int64  `gorm:"column:total_gb"`
		ExpiryTime int64  `gorm:"column:expiry_time"`
		Up         int64  `gorm:"column:up"`
		Down       int64  `gorm:"column:down"`
	}
	var rows []summaryRow
	if err := db.Table("clients").
		Select("clients.email, clients.enable, clients.total_gb, clients.expiry_time, COALESCE(ct.up, 0) AS up, COALESCE(ct.down, 0) AS down").
		Joins("LEFT JOIN client_traffics ct ON ct.email = clients.email").
		Order("clients.id ASC").
		Scan(&rows).Error; err != nil {
		return ClientsSummary{}, err
	}
	s := ClientsSummary{
		Total:    len(rows),
		Online:   []string{},
		Depleted: []string{},
		Expiring: []string{},
		Deactive: []string{},
	}
	for _, r := range rows {
		used := r.Up + r.Down
		exhausted := r.TotalGB > 0 && used >= r.TotalGB
		expired := r.ExpiryTime > 0 && r.ExpiryTime <= nowMs
		if r.Enable {
			if _, ok := onlineSet[r.Email]; ok {
				s.Online = append(s.Online, r.Email)
			}
		}
		if exhausted || expired {
			s.Depleted = append(s.Depleted, r.Email)
			continue
		}
		if !r.Enable {
			s.Deactive = append(s.Deactive, r.Email)
			continue
		}
		nearExpiry := r.ExpiryTime > 0 && r.ExpiryTime-nowMs < expireDiffMs
		nearLimit := r.TotalGB > 0 && r.TotalGB-used < trafficDiffBytes
		if nearExpiry || nearLimit {
			s.Expiring = append(s.Expiring, r.Email)
		} else {
			s.Active++
		}
	}
	return s, nil
}

func escapeSQLLike(raw string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(raw)
}

func buildClientPageFilterQuerySQL(
	db *gorm.DB,
	params ClientPageParams,
	protoInboundIDs []int,
	onlines []string,
	nowMs int64,
	expireDiffMs int64,
	trafficDiffBytes int64,
) (*gorm.DB, bool) {
	buckets := parseCSVStrings(params.Filter)
	inboundIDs := parseCSVInts(params.Inbound)
	needTrafficJoin := params.UsageFrom > 0 || params.UsageTo > 0
	for _, b := range buckets {
		if b == "depleted" || b == "active" || b == "expiring" {
			needTrafficJoin = true
			break
		}
	}

	q := db.Table("clients")
	if needTrafficJoin {
		q = q.Joins("LEFT JOIN client_traffics ct ON ct.email = clients.email")
	}

	needle := strings.ToLower(strings.TrimSpace(params.Search))
	if needle != "" {
		likeVal := "%" + escapeSQLLike(needle) + "%"
		q = q.Where(
			`(LOWER(clients.email) LIKE ? ESCAPE '\' OR LOWER(COALESCE(clients.sub_id, '')) LIKE ? ESCAPE '\' OR LOWER(COALESCE(clients.comment, '')) LIKE ? ESCAPE '\' OR LOWER(COALESCE(clients.uuid, '')) LIKE ? ESCAPE '\' OR LOWER(COALESCE(clients.password, '')) LIKE ? ESCAPE '\' OR LOWER(COALESCE(clients.auth, '')) LIKE ? ESCAPE '\' OR (clients.tg_id <> 0 AND CAST(clients.tg_id AS TEXT) LIKE ? ESCAPE '\'))`,
			likeVal, likeVal, likeVal, likeVal, likeVal, likeVal, likeVal,
		)
	}

	if len(protoInboundIDs) > 0 {
		q = q.Where("EXISTS (SELECT 1 FROM client_inbounds cip WHERE cip.client_id = clients.id AND cip.inbound_id IN ?)", protoInboundIDs)
	}
	if len(inboundIDs) > 0 {
		q = q.Where("EXISTS (SELECT 1 FROM client_inbounds cii WHERE cii.client_id = clients.id AND cii.inbound_id IN ?)", inboundIDs)
	}

	if len(buckets) > 0 {
		usedExpr := "(COALESCE(ct.up, 0) + COALESCE(ct.down, 0))"
		exhaustedExpr := "(clients.total_gb > 0 AND " + usedExpr + " >= clients.total_gb)"
		expiredExpr := "(clients.expiry_time > 0 AND clients.expiry_time <= ?)"

		var clauses []string
		var args []any
		for _, b := range buckets {
			switch b {
			case "online":
				if len(onlines) > 0 {
					clauses = append(clauses, "(clients.enable = ? AND clients.email IN ?)")
					args = append(args, true, onlines)
				}
			case "depleted":
				clauses = append(clauses, "("+exhaustedExpr+" OR "+expiredExpr+")")
				args = append(args, nowMs)
			case "deactive", "disabled":
				clauses = append(clauses, "(clients.enable = ?)")
				args = append(args, false)
			case "active":
				clauses = append(clauses, "(clients.enable = ? AND NOT "+exhaustedExpr+" AND NOT "+expiredExpr+")")
				args = append(args, true, nowMs)
			case "expiring":
				clauses = append(clauses, "(clients.enable = ? AND NOT "+exhaustedExpr+" AND NOT "+expiredExpr+" AND ((clients.expiry_time > 0 AND clients.expiry_time - ? < ?) OR (clients.total_gb > 0 AND clients.total_gb - "+usedExpr+" < ?)))")
				args = append(args, true, nowMs, nowMs, expireDiffMs, trafficDiffBytes)
			}
		}
		if len(clauses) == 0 {
			return q, true
		}
		q = q.Where("("+strings.Join(clauses, " OR ")+")", args...)
	}

	if params.ExpiryFrom > 0 || params.ExpiryTo > 0 {
		q = q.Where("clients.expiry_time > 0")
		if params.ExpiryFrom > 0 {
			q = q.Where("clients.expiry_time >= ?", params.ExpiryFrom)
		}
		if params.ExpiryTo > 0 {
			q = q.Where("clients.expiry_time <= ?", params.ExpiryTo)
		}
	}

	if params.UsageFrom > 0 {
		q = q.Where("(COALESCE(ct.up, 0) + COALESCE(ct.down, 0)) >= ?", params.UsageFrom)
	}
	if params.UsageTo > 0 {
		q = q.Where("(COALESCE(ct.up, 0) + COALESCE(ct.down, 0)) <= ?", params.UsageTo)
	}

	switch strings.ToLower(strings.TrimSpace(params.AutoRenew)) {
	case "on":
		q = q.Where("clients.reset > 0")
	case "off":
		q = q.Where("clients.reset <= 0")
	}

	switch strings.ToLower(strings.TrimSpace(params.HasComment)) {
	case "yes":
		q = q.Where("TRIM(COALESCE(clients.comment, '')) <> ''")
	case "no":
		q = q.Where("TRIM(COALESCE(clients.comment, '')) = ''")
	}

	return q, false
}

func applyClientPageSortSQL(q *gorm.DB, sortKey, order string) *gorm.DB {
	desc := order == "descend"
	dir := "ASC"
	if desc {
		dir = "DESC"
	}
	switch strings.TrimSpace(sortKey) {
	case "email":
		return q.Order("LOWER(clients.email) " + dir + ", clients.id ASC")
	case "enable":
		if desc {
			return q.Order("CASE WHEN clients.enable THEN 1 ELSE 0 END DESC, clients.id ASC")
		}
		return q.Order("CASE WHEN clients.enable THEN 1 ELSE 0 END ASC, clients.id ASC")
	case "createdAt":
		return q.Order("clients.created_at " + dir + ", clients.id " + dir)
	case "updatedAt":
		return q.Order("clients.updated_at " + dir + ", clients.id " + dir)
	default:
		return q.Order("clients.id ASC")
	}
}

type clientPageRecordRow struct {
	ID         int    `gorm:"column:id"`
	Email      string `gorm:"column:email"`
	SubID      string `gorm:"column:sub_id"`
	Enable     bool   `gorm:"column:enable"`
	TotalGB    int64  `gorm:"column:total_gb"`
	ExpiryTime int64  `gorm:"column:expiry_time"`
	LimitIP    int    `gorm:"column:limit_ip"`
	Reset      int    `gorm:"column:reset"`
	Comment    string `gorm:"column:comment"`
	CreatedAt  int64  `gorm:"column:created_at"`
	UpdatedAt  int64  `gorm:"column:updated_at"`
}

func hydrateClientSlimPageSQL(db *gorm.DB, pageRecords []clientPageRecordRow) ([]ClientSlim, error) {
	if len(pageRecords) == 0 {
		return []ClientSlim{}, nil
	}
	ids := make([]int, 0, len(pageRecords))
	emails := make([]string, 0, len(pageRecords))
	for _, r := range pageRecords {
		ids = append(ids, r.ID)
		if r.Email != "" {
			emails = append(emails, r.Email)
		}
	}

	attachments := make(map[int][]int, len(pageRecords))
	var links []model.ClientInbound
	if err := db.Where("client_id IN ?", ids).Order("inbound_id ASC").Find(&links).Error; err != nil {
		return nil, err
	}
	for _, l := range links {
		attachments[l.ClientId] = append(attachments[l.ClientId], l.InboundId)
	}

	trafficByEmail := make(map[string]*xray.ClientTraffic, len(emails))
	if len(emails) > 0 {
		var stats []xray.ClientTraffic
		if err := db.Where("email IN ?", emails).Find(&stats).Error; err != nil {
			return nil, err
		}
		for i := range stats {
			trafficByEmail[stats[i].Email] = &stats[i]
		}
	}

	items := make([]ClientSlim, 0, len(pageRecords))
	for _, r := range pageRecords {
		items = append(items, ClientSlim{
			Email:      r.Email,
			SubID:      r.SubID,
			Enable:     r.Enable,
			TotalGB:    r.TotalGB,
			ExpiryTime: r.ExpiryTime,
			LimitIP:    r.LimitIP,
			Reset:      r.Reset,
			Comment:    r.Comment,
			InboundIds: attachments[r.ID],
			Traffic:    trafficByEmail[r.Email],
			CreatedAt:  r.CreatedAt,
			UpdatedAt:  r.UpdatedAt,
		})
	}
	return items, nil
}

func (s *ClientService) listPagedInMemory(
	inboundSvc *InboundService,
	page int,
	pageSize int,
	params ClientPageParams,
	onlineSet map[string]struct{},
	nowMs int64,
	expireDiffMs int64,
	trafficDiffBytes int64,
) (*ClientPageResponse, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	total := len(all)

	protocols := parseCSVStrings(params.Protocol)
	inboundIDs := parseCSVInts(params.Inbound)
	buckets := parseCSVStrings(params.Filter)

	var protocolByInbound map[int]string
	if len(protocols) > 0 && inboundSvc != nil {
		inbounds, err := inboundSvc.GetAllInbounds()
		if err == nil {
			protocolByInbound = make(map[int]string, len(inbounds))
			for _, ib := range inbounds {
				protocolByInbound[ib.Id] = string(ib.Protocol)
			}
		}
	}

	summary := ClientsSummary{
		Total:    total,
		Online:   []string{},
		Depleted: []string{},
		Expiring: []string{},
		Deactive: []string{},
	}
	if !params.OmitSummary {
		summary = buildClientsSummary(all, onlineSet, nowMs, expireDiffMs, trafficDiffBytes)
	}

	needle := strings.ToLower(strings.TrimSpace(params.Search))

	filtered := make([]ClientWithAttachments, 0, len(all))
	for _, c := range all {
		if needle != "" && !clientMatchesSearch(c, needle) {
			continue
		}
		if len(protocols) > 0 && !clientMatchesAnyProtocol(c, protocols, protocolByInbound) {
			continue
		}
		if len(inboundIDs) > 0 && !clientMatchesAnyInbound(c, inboundIDs) {
			continue
		}
		if len(buckets) > 0 && !clientMatchesAnyBucket(c, buckets, onlineSet, nowMs, expireDiffMs, trafficDiffBytes) {
			continue
		}
		if !clientMatchesExpiryRange(c, params.ExpiryFrom, params.ExpiryTo) {
			continue
		}
		if !clientMatchesUsageRange(c, params.UsageFrom, params.UsageTo) {
			continue
		}
		if !clientMatchesAutoRenew(c, params.AutoRenew) {
			continue
		}
		if !clientMatchesHasComment(c, params.HasComment) {
			continue
		}
		filtered = append(filtered, c)
	}

	sortClients(filtered, params.Sort, params.Order)

	filteredCount := len(filtered)
	start := (page - 1) * pageSize
	end := start + pageSize
	if start > filteredCount {
		start = filteredCount
	}
	if end > filteredCount {
		end = filteredCount
	}
	pageRows := filtered[start:end]

	items := make([]ClientSlim, 0, len(pageRows))
	for _, c := range pageRows {
		items = append(items, toClientSlim(c))
	}

	return &ClientPageResponse{
		Items:    items,
		Total:    total,
		Filtered: filteredCount,
		Page:     page,
		PageSize: pageSize,
		Summary:  summary,
	}, nil
}

func buildClientsSummary(all []ClientWithAttachments, onlineSet map[string]struct{}, nowMs, expireDiffMs, trafficDiffBytes int64) ClientsSummary {
	s := ClientsSummary{
		Total:    len(all),
		Online:   []string{},
		Depleted: []string{},
		Expiring: []string{},
		Deactive: []string{},
	}
	for _, c := range all {
		used := int64(0)
		if c.Traffic != nil {
			used = c.Traffic.Up + c.Traffic.Down
		}
		exhausted := c.TotalGB > 0 && used >= c.TotalGB
		expired := c.ExpiryTime > 0 && c.ExpiryTime <= nowMs
		if c.Enable {
			if _, ok := onlineSet[c.Email]; ok {
				s.Online = append(s.Online, c.Email)
			}
		}
		if exhausted || expired {
			s.Depleted = append(s.Depleted, c.Email)
			continue
		}
		if !c.Enable {
			s.Deactive = append(s.Deactive, c.Email)
			continue
		}
		nearExpiry := c.ExpiryTime > 0 && c.ExpiryTime-nowMs < expireDiffMs
		nearLimit := c.TotalGB > 0 && c.TotalGB-used < trafficDiffBytes
		if nearExpiry || nearLimit {
			s.Expiring = append(s.Expiring, c.Email)
		} else {
			s.Active++
		}
	}
	return s
}

func toClientSlim(c ClientWithAttachments) ClientSlim {
	return ClientSlim{
		Email:      c.Email,
		SubID:      c.SubID,
		Enable:     c.Enable,
		TotalGB:    c.TotalGB,
		ExpiryTime: c.ExpiryTime,
		LimitIP:    c.LimitIP,
		Reset:      c.Reset,
		Comment:    c.Comment,
		InboundIds: c.InboundIds,
		Traffic:    c.Traffic,
		CreatedAt:  c.CreatedAt,
		UpdatedAt:  c.UpdatedAt,
	}
}

func clientMatchesSearch(c ClientWithAttachments, needle string) bool {
	if needle == "" {
		return true
	}
	candidates := [...]string{c.Email, c.SubID, c.Comment, c.UUID, c.Password, c.Auth}
	for _, v := range candidates {
		if v != "" && strings.Contains(strings.ToLower(v), needle) {
			return true
		}
	}
	if c.TgID != 0 && strings.Contains(strconv.FormatInt(c.TgID, 10), needle) {
		return true
	}
	return false
}

// parseCSVStrings splits a comma-separated list, trims/lower-cases each item,
// and drops blanks. Returns nil when the input has no usable entries — the
// caller can then skip the predicate entirely.
func parseCSVStrings(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		s := strings.ToLower(strings.TrimSpace(p))
		if s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// parseCSVInts is parseCSVStrings for positive integer IDs; non-numeric or
// non-positive entries are silently dropped.
func parseCSVInts(raw string) []int {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" {
			continue
		}
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func clientMatchesAnyProtocol(c ClientWithAttachments, protocols []string, byInbound map[int]string) bool {
	for _, id := range c.InboundIds {
		p := byInbound[id]
		if p == "" {
			continue
		}
		if slices.Contains(protocols, strings.ToLower(p)) {
			return true
		}
	}
	return false
}

func clientMatchesAnyInbound(c ClientWithAttachments, inboundIds []int) bool {
	for _, id := range c.InboundIds {
		if slices.Contains(inboundIds, id) {
			return true
		}
	}
	return false
}

func clientMatchesAnyBucket(c ClientWithAttachments, buckets []string, onlineSet map[string]struct{}, nowMs, expireDiffMs, trafficDiffBytes int64) bool {
	for _, b := range buckets {
		if clientMatchesBucket(c, b, onlineSet, nowMs, expireDiffMs, trafficDiffBytes) {
			return true
		}
	}
	return false
}

func clientMatchesExpiryRange(c ClientWithAttachments, fromMs, toMs int64) bool {
	if fromMs <= 0 && toMs <= 0 {
		return true
	}
	// expiryTime of 0 means "never expires"; treat it as outside any bounded
	// range so users filtering by date see only clients with concrete expiries.
	if c.ExpiryTime == 0 {
		return false
	}
	// Negative expiry is the "delayed start" sentinel; same treatment as never.
	if c.ExpiryTime < 0 {
		return false
	}
	if fromMs > 0 && c.ExpiryTime < fromMs {
		return false
	}
	if toMs > 0 && c.ExpiryTime > toMs {
		return false
	}
	return true
}

func clientMatchesUsageRange(c ClientWithAttachments, fromBytes, toBytes int64) bool {
	if fromBytes <= 0 && toBytes <= 0 {
		return true
	}
	used := int64(0)
	if c.Traffic != nil {
		used = c.Traffic.Up + c.Traffic.Down
	}
	if fromBytes > 0 && used < fromBytes {
		return false
	}
	if toBytes > 0 && used > toBytes {
		return false
	}
	return true
}

func clientMatchesAutoRenew(c ClientWithAttachments, mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "on":
		return c.Reset > 0
	case "off":
		return c.Reset <= 0
	}
	return true
}

func clientMatchesHasComment(c ClientWithAttachments, mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "yes":
		return strings.TrimSpace(c.Comment) != ""
	case "no":
		return strings.TrimSpace(c.Comment) == ""
	}
	return true
}

func clientMatchesBucket(c ClientWithAttachments, bucket string, onlineSet map[string]struct{}, nowMs, expireDiffMs, trafficDiffBytes int64) bool {
	if bucket == "" {
		return true
	}
	used := int64(0)
	if c.Traffic != nil {
		used = c.Traffic.Up + c.Traffic.Down
	}
	exhausted := c.TotalGB > 0 && used >= c.TotalGB
	expired := c.ExpiryTime > 0 && c.ExpiryTime <= nowMs
	switch bucket {
	case "online":
		if onlineSet == nil {
			return false
		}
		_, ok := onlineSet[c.Email]
		return ok && c.Enable
	case "depleted":
		return exhausted || expired
	case "deactive", "disabled":
		return !c.Enable
	case "active":
		return c.Enable && !exhausted && !expired
	case "expiring":
		if !c.Enable || exhausted || expired {
			return false
		}
		nearExpiry := c.ExpiryTime > 0 && c.ExpiryTime-nowMs < expireDiffMs
		nearLimit := c.TotalGB > 0 && c.TotalGB-used < trafficDiffBytes
		return nearExpiry || nearLimit
	default:
		return false
	}
}

func sortClients(rows []ClientWithAttachments, sortKey, order string) {
	if sortKey == "" {
		return
	}
	desc := order == "descend"
	less := func(i, j int) bool {
		a, b := rows[i], rows[j]
		switch sortKey {
		case "enable":
			if a.Enable == b.Enable {
				return false
			}
			return !a.Enable && b.Enable
		case "email":
			return strings.ToLower(a.Email) < strings.ToLower(b.Email)
		case "inboundIds":
			return len(a.InboundIds) < len(b.InboundIds)
		case "traffic":
			ua := int64(0)
			if a.Traffic != nil {
				ua = a.Traffic.Up + a.Traffic.Down
			}
			ub := int64(0)
			if b.Traffic != nil {
				ub = b.Traffic.Up + b.Traffic.Down
			}
			return ua < ub
		case "remaining":
			ra := int64(1<<62 - 1)
			if a.TotalGB > 0 {
				used := int64(0)
				if a.Traffic != nil {
					used = a.Traffic.Up + a.Traffic.Down
				}
				ra = a.TotalGB - used
			}
			rb := int64(1<<62 - 1)
			if b.TotalGB > 0 {
				used := int64(0)
				if b.Traffic != nil {
					used = b.Traffic.Up + b.Traffic.Down
				}
				rb = b.TotalGB - used
			}
			return ra < rb
		case "expiryTime":
			ea := int64(1<<62 - 1)
			if a.ExpiryTime > 0 {
				ea = a.ExpiryTime
			}
			eb := int64(1<<62 - 1)
			if b.ExpiryTime > 0 {
				eb = b.ExpiryTime
			}
			return ea < eb
		case "createdAt":
			if a.CreatedAt == b.CreatedAt {
				return a.Id < b.Id
			}
			return a.CreatedAt < b.CreatedAt
		case "updatedAt":
			if a.UpdatedAt == b.UpdatedAt {
				return a.Id < b.Id
			}
			return a.UpdatedAt < b.UpdatedAt
		case "lastOnline":
			la := int64(0)
			if a.Traffic != nil {
				la = a.Traffic.LastOnline
			}
			lb := int64(0)
			if b.Traffic != nil {
				lb = b.Traffic.LastOnline
			}
			if la == lb {
				return a.Id < b.Id
			}
			return la < lb
		}
		return false
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if desc {
			return less(j, i)
		}
		return less(i, j)
	})
}
