package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

type Protocol string

const (
	VMESS       Protocol = "vmess"
	VLESS       Protocol = "vless"
	Tunnel      Protocol = "tunnel"
	HTTP        Protocol = "http"
	Trojan      Protocol = "trojan"
	Shadowsocks Protocol = "shadowsocks"
	Mixed       Protocol = "mixed"
	Hysteria    Protocol = "hysteria"
)

/* User represents a user account in the XMB panel. */
type User struct {
	Id         int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	LoginEpoch int64  `json:"-" gorm:"default:0"`
}

// Inbound represents an Xray inbound configuration with traffic statistics and settings.
type Inbound struct {
	Id                   int                  `json:"id" form:"id" gorm:"primaryKey;autoIncrement" example:"1"`                                                                                                     // Unique identifier
	UserId               int                  `json:"-"`                                                                                                                                                            // Associated user ID
	Up                   int64                `json:"up" form:"up"`                                                                                                                                                 // Upload traffic in bytes
	Down                 int64                `json:"down" form:"down"`                                                                                                                                             // Download traffic in bytes
	Total                int64                `json:"total" form:"total"`                                                                                                                                           // Total traffic limit in bytes
	Remark               string               `json:"remark" form:"remark" example:"VLESS-443"`                                                                                                                     // Human-readable remark
	SubSortIndex         int                  `json:"subSortIndex" form:"subSortIndex" gorm:"default:1" validate:"omitempty,gte=1" example:"1"`                                                                     // 1-based sort order of this inbound's links in subscription output only (lower first; ties by id)
	Enable               bool                 `json:"enable" form:"enable" gorm:"index:idx_enable_traffic_reset,priority:1" example:"true"`                                                                         // Whether the inbound is enabled
	ExpiryTime           int64                `json:"expiryTime" form:"expiryTime"`                                                                                                                                 // Expiration timestamp
	TrafficReset         string               `json:"trafficReset" form:"trafficReset" gorm:"default:never;index:idx_enable_traffic_reset,priority:2" validate:"omitempty,oneof=never hourly daily weekly monthly"` // Traffic reset schedule
	LastTrafficResetTime int64                `json:"lastTrafficResetTime" form:"lastTrafficResetTime" gorm:"default:0"`                                                                                            // Last traffic reset timestamp
	ClientStats          []xray.ClientTraffic `gorm:"foreignKey:InboundId;references:Id" json:"clientStats" form:"clientStats"`                                                                                     // Client traffic statistics

	// Xray configuration fields
	Listen            string   `json:"listen" form:"listen"`
	Port              int      `json:"port" form:"port" validate:"gte=0,lte=65535" example:"443"`
	Protocol          Protocol `json:"protocol" form:"protocol" validate:"required,oneof=vmess vless trojan shadowsocks hysteria http mixed tunnel tun" example:"vless"`
	Settings          string   `json:"settings" form:"settings"`
	StreamSettings    string   `json:"streamSettings" form:"streamSettings"`
	Tag               string   `json:"tag" form:"tag" gorm:"unique" example:"in-443-tcp"`
	Sniffing          string   `json:"sniffing" form:"sniffing"`
	NodeID            *int     `json:"nodeId,omitempty" form:"nodeId" gorm:"index"`
	ShareAddrStrategy string   `json:"shareAddrStrategy" form:"shareAddrStrategy" gorm:"column:share_addr_strategy;default:node" validate:"omitempty,oneof=node listen custom"`
	ShareAddr         string   `json:"shareAddr" form:"shareAddr" gorm:"column:share_addr"`
	ForceDirectSub    bool     `json:"forceDirectSub" form:"forceDirectSub" gorm:"column:force_direct_sub;default:false" example:"false"`

	// OriginNodeGuid is the panelGuid of the node that physically hosts this
	// inbound, propagated up across hops (#4983). Empty for an inbound that
	// lives on this panel's own xray; set to the originating node's GUID when
	// the inbound was synced from a node (kept as-is across further hops). Lets
	// the master attribute a deeply nested inbound to the real node instead of
	// the intermediate one it was fetched through.
	OriginNodeGuid string `json:"originNodeGuid,omitempty" form:"originNodeGuid" gorm:"column:origin_node_guid;index"`

	// FallbackParent is populated by the API layer when this inbound is
	// attached as a fallback child of a VLESS/Trojan TCP-TLS master.
	// The frontend uses it to rewrite client-share links so they advertise
	// the master's externally reachable endpoint instead of the child's
	// loopback listen. Not persisted.
	FallbackParent *FallbackParentInfo `json:"fallbackParent,omitempty" gorm:"-"`
}

// FallbackParentInfo carries everything the frontend needs to rewrite a
// child inbound's client link: where to connect (the master's address
// and port) and which path matched on the master's fallbacks array.
// The frontend already has the master inbound in its dbInbounds list,
// so we only ship identifiers + the match path here.
type FallbackParentInfo struct {
	MasterId int    `json:"masterId"`
	Path     string `json:"path,omitempty"`
}

// OutboundTraffics tracks traffic statistics for Xray outbound connections.
type OutboundTraffics struct {
	Id    int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Tag   string `json:"tag" form:"tag" gorm:"unique"`
	Up    int64  `json:"up" form:"up" gorm:"default:0"`
	Down  int64  `json:"down" form:"down" gorm:"default:0"`
	Total int64  `json:"total" form:"total" gorm:"default:0"`
}

// InboundClientIps stores IP addresses associated with inbound clients for access control.
type InboundClientIps struct {
	Id          int    `json:"id" gorm:"primaryKey;autoIncrement"`
	ClientEmail string `json:"clientEmail" form:"clientEmail" gorm:"unique"`
	Ips         string `json:"ips" form:"ips"`
}

// MarshalJSON emits the Ips column as a real JSON array instead of an escaped
// JSON-text string. Empty or unparseable storage renders as null so API
// consumers don't have to special-case the legacy double-encoded shape.
func (ic InboundClientIps) MarshalJSON() ([]byte, error) {
	type alias InboundClientIps
	return json.Marshal(struct {
		alias
		Ips json.RawMessage `json:"ips"`
	}{
		alias: alias(ic),
		Ips:   jsonStringFieldToRaw(ic.Ips),
	})
}

// UnmarshalJSON accepts ips as either a JSON array (modern shape) or a
// JSON-encoded string (legacy shape), normalising back to the JSON-text the
// column stores.
func (ic *InboundClientIps) UnmarshalJSON(data []byte) error {
	type alias InboundClientIps
	aux := struct {
		*alias
		Ips json.RawMessage `json:"ips"`
	}{
		alias: (*alias)(ic),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	ic.Ips = jsonStringFieldFromRaw(aux.Ips)
	return nil
}

// HistoryOfSeeders tracks which database seeders have been executed to prevent re-running.
type HistoryOfSeeders struct {
	Id         int    `json:"id" gorm:"primaryKey;autoIncrement"`
	SeederName string `json:"seederName"`
}

// ApiTokenUnixMillisecondsThreshold separates legacy millisecond timestamps
// from the seconds-based API token timestamp contract.
const ApiTokenUnixMillisecondsThreshold int64 = 100_000_000_000

type ApiToken struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Name      string `json:"name" gorm:"uniqueIndex;not null"`
	Token     string `json:"token" gorm:"not null"` // SHA-256 hash; the plaintext is shown only once at creation
	Enabled   bool   `json:"enabled" gorm:"default:true"`
	CreatedAt int64  `json:"createdAt" gorm:"autoCreateTime"`
}

// MarshalJSON emits settings, streamSettings, and sniffing as nested JSON
// objects rather than escaped strings, so API consumers don't need to JSON.parse
// a string inside a string. Empty fields render as null; fields whose stored
// text isn't valid JSON fall back to a JSON-encoded string so no data is lost.
func (i Inbound) MarshalJSON() ([]byte, error) {
	type alias Inbound
	return json.Marshal(struct {
		alias
		Settings       json.RawMessage `json:"settings"`
		StreamSettings json.RawMessage `json:"streamSettings"`
		Sniffing       json.RawMessage `json:"sniffing"`
	}{
		alias:          alias(i),
		Settings:       jsonStringFieldToRaw(i.Settings),
		StreamSettings: jsonStringFieldToRaw(i.StreamSettings),
		Sniffing:       jsonStringFieldToRaw(i.Sniffing),
	})
}

// UnmarshalJSON accepts settings, streamSettings, and sniffing as either a raw
// JSON object/array (the modern shape MarshalJSON emits) or a JSON-encoded
// string (the legacy shape). Either form is normalised back to the JSON-text
// string the DB column stores.
func (i *Inbound) UnmarshalJSON(data []byte) error {
	type alias Inbound
	aux := struct {
		*alias
		Settings       json.RawMessage `json:"settings"`
		StreamSettings json.RawMessage `json:"streamSettings"`
		Sniffing       json.RawMessage `json:"sniffing"`
	}{
		alias: (*alias)(i),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	i.Settings = jsonStringFieldFromRaw(aux.Settings)
	i.StreamSettings = jsonStringFieldFromRaw(aux.StreamSettings)
	i.Sniffing = jsonStringFieldFromRaw(aux.Sniffing)
	return nil
}

func jsonStringFieldToRaw(s string) json.RawMessage {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return json.RawMessage("null")
	}
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	b, _ := json.Marshal(s)
	return b
}

func jsonStringFieldFromRaw(r json.RawMessage) string {
	trimmed := bytes.TrimSpace(r)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
	}
	return string(trimmed)
}

func NormalizeXhttpExtra(stream map[string]any) bool {
	xh, _ := stream["xhttpSettings"].(map[string]any)
	raw, wrapped := xh["extra"]
	if !wrapped {
		return false
	}
	inner, ok := raw.(map[string]any)
	if !ok && raw != nil {
		return false
	}
	flat := make(map[string]any, len(inner)+3)
	for k, v := range inner {
		flat[k] = v
	}
	for _, k := range []string{"host", "path", "mode"} {
		delete(flat, k)
		if v, ok := xh[k]; ok {
			flat[k] = v
		}
	}
	stream["xhttpSettings"] = flat
	return true
}

/*
 * StripInboundXhttpClientFields removes xHTTP knobs that belong on the
 * client dialer and subscription share-link extras only. xray-core's XHTTP
 * inbound listener does not consume them; the panel still stores them on
 * the inbound row so buildXhttpExtra can push defaults to clients.
 */
func StripInboundXhttpClientFields(streamSettings string) (string, bool) {
	if streamSettings == "" {
		return streamSettings, false
	}
	var stream map[string]any
	if err := json.Unmarshal([]byte(streamSettings), &stream); err != nil {
		return streamSettings, false
	}
	if stream["network"] != "xhttp" {
		return streamSettings, false
	}
	changed := NormalizeXhttpExtra(stream)
	xhttp, ok := stream["xhttpSettings"].(map[string]any)
	if !ok {
		return streamSettings, false
	}
	clientOnly := []string{
		"xmux",
		"downloadSettings",
		"scMinPostsIntervalMs",
		"uplinkChunkSize",
		"noGRPCHeader",
	}
	for _, key := range clientOnly {
		if _, has := xhttp[key]; has {
			delete(xhttp, key)
			changed = true
		}
	}
	if !changed {
		return streamSettings, false
	}
	out, err := json.MarshalIndent(stream, "", "  ")
	if err != nil {
		return streamSettings, false
	}
	return string(out), true
}

// GenXrayInboundConfig generates an Xray inbound configuration from the Inbound model.
func (i *Inbound) GenXrayInboundConfig() *xray.InboundConfig {
	listen := i.Listen
	if listen == "" {
		listen = "0.0.0.0"
	}
	listen = fmt.Sprintf("\"%v\"", listen)
	protocol := string(i.Protocol)
	settings := i.Settings
	switch i.Protocol {
	case Shadowsocks:
		if healed, ok := HealShadowsocksClientMethods(settings); ok {
			settings = healed
		}
	case VMESS:
		if stripped, ok := StripVmessClientSecurity(settings); ok {
			settings = stripped
		}
	case VLESS:
		if stripped, ok := StripVlessInboundEncryption(settings); ok {
			settings = stripped
		}
	}
	streamSettings := i.StreamSettings
	if stripped, ok := StripInboundXhttpClientFields(streamSettings); ok {
		streamSettings = stripped
	}
	return &xray.InboundConfig{
		Listen:         json_util.RawMessage(listen),
		Port:           i.Port,
		Protocol:       protocol,
		Settings:       json_util.RawMessage(settings),
		StreamSettings: json_util.RawMessage(streamSettings),
		Tag:            i.Tag,
		Sniffing:       json_util.RawMessage(i.Sniffing),
	}
}

func StripVmessClientSecurity(settings string) (string, bool) {
	if settings == "" {
		return settings, false
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(settings), &parsed); err != nil {
		return settings, false
	}
	clients, ok := parsed["clients"].([]any)
	if !ok {
		return settings, false
	}
	changed := false
	for i := range clients {
		cm, ok := clients[i].(map[string]any)
		if !ok {
			continue
		}
		if _, has := cm["security"]; has {
			delete(cm, "security")
			clients[i] = cm
			changed = true
		}
	}
	if !changed {
		return settings, false
	}
	out, err := json.MarshalIndent(parsed, "", "  ")
	if err != nil {
		return settings, false
	}
	return string(out), true
}

func StripVlessInboundEncryption(settings string) (string, bool) {
	if settings == "" {
		return settings, false
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(settings), &top); err != nil {
		return settings, false
	}
	if _, has := top["encryption"]; !has {
		return settings, false
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(settings), &parsed); err != nil {
		return settings, false
	}
	delete(parsed, "encryption")
	out, err := json.MarshalIndent(parsed, "", "  ")
	if err != nil {
		return settings, false
	}
	return string(out), true
}

// ReplaceRemovedShadowsocksCipher maps ciphers that xray-core v26.7.11
// deleted ("none"/"plain" make the whole config fail with "unknown cipher
// method") to a still-supported replacement. Returns the replacement and
// true when the given method is one of the removed ciphers.
func ReplaceRemovedShadowsocksCipher(method string) (string, bool) {
	switch method {
	case "none", "plain":
		return "chacha20-ietf-poly1305", true
	}
	return method, false
}

// HealShadowsocksClientMethods normalises the `method` fields on a
// shadowsocks inbound's settings JSON before it leaves for xray-core:
//   - Ciphers removed upstream (none/plain): rewritten via
//     ReplaceRemovedShadowsocksCipher so one legacy row cannot prevent
//     xray from starting.
//   - Legacy ciphers (aes-*, chacha20-*): every client must carry a
//     per-user `method` matching the inbound's top-level method, otherwise
//     xray fails with "unsupported cipher method:".
//   - Shadowsocks 2022 (2022-blake3-*): xray's multi-user code rejects the
//     inbound with "users must have empty method" when a client carries
//     one — strip stale entries left over from a switch off a legacy
//     cipher.
//
// Returns the rewritten settings string and true when anything changed.
func HealShadowsocksClientMethods(settings string) (string, bool) {
	if settings == "" {
		return settings, false
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(settings), &parsed); err != nil {
		return settings, false
	}
	method, _ := parsed["method"].(string)
	changed := false
	if replacement, removed := ReplaceRemovedShadowsocksCipher(method); removed {
		method = replacement
		parsed["method"] = method
		changed = true
	}
	clients, ok := parsed["clients"].([]any)
	if !ok {
		if !changed {
			return settings, false
		}
		out, err := json.MarshalIndent(parsed, "", "  ")
		if err != nil {
			return settings, false
		}
		return string(out), true
	}
	is2022 := strings.HasPrefix(method, "2022-blake3-")
	for i := range clients {
		cm, ok := clients[i].(map[string]any)
		if !ok {
			continue
		}
		if is2022 {
			if _, hasKey := cm["method"]; hasKey {
				delete(cm, "method")
				clients[i] = cm
				changed = true
			}
			continue
		}
		if method == "" {
			continue
		}
		existing, _ := cm["method"].(string)
		if existing == method {
			continue
		}
		cm["method"] = method
		clients[i] = cm
		changed = true
	}
	if !changed {
		return settings, false
	}
	out, err := json.MarshalIndent(parsed, "", "  ")
	if err != nil {
		return settings, false
	}
	return string(out), true
}

/* Setting stores key-value configuration settings for the XMB panel. */
type Setting struct {
	Id    int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Key   string `json:"key" form:"key" gorm:"index:idx_settings_key"`
	Value string `json:"value" form:"value"`
}

/* Node represents a managed node in the XMB cluster (local master, xmb-agent, or external entry node). */
type Node struct {
	Id                  int      `json:"id" form:"id" gorm:"primaryKey;autoIncrement" example:"1"`
	Name                string   `json:"name" form:"name" gorm:"uniqueIndex" validate:"required" example:"de-fra-1"`
	Remark              string   `json:"remark" form:"remark"`
	Scheme              string   `json:"scheme" form:"scheme" validate:"omitempty,oneof=http https" example:"https"`
	Address             string   `json:"address" form:"address" validate:"required" example:"node1.example.com"`
	Port                int      `json:"port" form:"port" validate:"gte=1,lte=65535" example:"2053"`
	BasePath            string   `json:"basePath" form:"basePath" example:"/"`
	ApiToken            string   `json:"apiToken" form:"apiToken" example:"abcdef0123456789"`
	Enable              bool     `json:"enable" form:"enable" gorm:"default:true" example:"true"`
	AllowPrivateAddress bool     `json:"allowPrivateAddress" form:"allowPrivateAddress" gorm:"default:false"`
	TlsVerifyMode       string   `json:"tlsVerifyMode" form:"tlsVerifyMode" gorm:"column:tls_verify_mode;default:verify" validate:"omitempty,oneof=verify skip pin"`
	PinnedCertSha256    string   `json:"pinnedCertSha256" form:"pinnedCertSha256" gorm:"column:pinned_cert_sha256"`
	InboundSyncMode     string   `json:"inboundSyncMode" form:"inboundSyncMode" gorm:"column:inbound_sync_mode;default:all" validate:"omitempty,oneof=all selected"`
	InboundTags         []string `json:"inboundTags" form:"inboundTags" gorm:"serializer:json;column:inbound_tags"`
	OutboundTag         string   `json:"outboundTag" form:"outboundTag" gorm:"column:outbound_tag"`
	Mode                string   `json:"mode" form:"mode" gorm:"column:mode;default:''" example:"agent"`
	Role                string   `json:"role" form:"role" gorm:"column:role;default:landing" example:"landing"`
	CountryCode         string   `json:"countryCode" form:"countryCode" gorm:"column:country_code" example:"JP"`
	Provider            string   `json:"provider" form:"provider" gorm:"column:provider" example:"NetLab Global · AS4785"`
	PublicHost          string   `json:"publicHost" form:"publicHost" gorm:"column:public_host" example:"jp1.example.com"`
	SortOrder           int      `json:"sortOrder" form:"sortOrder" gorm:"column:sort_order;default:0" example:"0"`
	TopoX               *float64 `json:"topoX,omitempty" form:"topoX" gorm:"column:topo_x"`
	TopoY               *float64 `json:"topoY,omitempty" form:"topoY" gorm:"column:topo_y"`
	QuotaBytes          int64    `json:"quotaBytes" form:"quotaBytes" gorm:"column:quota_bytes;default:0"`
	QuotaMode           string   `json:"quotaMode" form:"quotaMode" gorm:"column:quota_mode;default:both"`
	QuotaResetDay       int      `json:"quotaResetDay" form:"quotaResetDay" gorm:"column:quota_reset_day;default:1"`
	QuotaAction         string   `json:"quotaAction" form:"quotaAction" gorm:"column:quota_action;default:alert"`
	PeriodUp            int64    `json:"periodUp" gorm:"column:period_up;default:0"`
	PeriodDown          int64    `json:"periodDown" gorm:"column:period_down;default:0"`
	PeriodStart         int64    `json:"periodStart" gorm:"column:period_start;default:0"`
	QuotaExceeded       bool     `json:"quotaExceeded" gorm:"column:quota_exceeded;default:false"`
	FwEnabled           bool     `json:"fwEnabled" form:"fwEnabled" gorm:"column:fw_enabled;default:false"`
	FwSshPort           int      `json:"fwSshPort" form:"fwSshPort" gorm:"column:fw_ssh_port;default:22"`
	FwSshPortCustom     bool     `json:"fwSshPortCustom" form:"fwSshPortCustom" gorm:"column:fw_ssh_port_custom;default:false"`
	FwSshEnabled        bool     `json:"fwSshEnabled" form:"fwSshEnabled" gorm:"column:fw_ssh_enabled;default:true"`
	FwAutoEnabled       bool     `json:"fwAutoEnabled" form:"fwAutoEnabled" gorm:"column:fw_auto_enabled;default:true"`
	FwCustomEnabled     bool     `json:"fwCustomEnabled" form:"fwCustomEnabled" gorm:"column:fw_custom_enabled;default:true"`
	FwAppliedHash       string   `json:"fwAppliedHash,omitempty" gorm:"column:fw_applied_hash"`
	AgentTokenHash      string   `json:"-" gorm:"column:agent_token_hash;index"`
	AgentTokenPrefix    string   `json:"agentTokenPrefix,omitempty" gorm:"column:agent_token_prefix" example:"xmbt_a1b2"`
	AgentVersion        string   `json:"agentVersion,omitempty" gorm:"column:agent_version" example:"2.0.3"`
	RemoteIP            string   `json:"remoteIp,omitempty" gorm:"column:remote_ip" example:"203.0.113.10"`
	ConfigRev           int64    `json:"configRev" gorm:"column:config_rev;default:0" example:"1"`
	AppliedRev          int64    `json:"appliedRev" gorm:"column:applied_rev;default:0" example:"1"`
	AgentUpgradeState   string   `json:"agentUpgradeState,omitempty" gorm:"column:agent_upgrade_state"`
	AgentUpgradeTarget  string   `json:"agentUpgradeTarget,omitempty" gorm:"column:agent_upgrade_target"`
	AgentUpgradeError   string   `json:"agentUpgradeError,omitempty" gorm:"column:agent_upgrade_error"`
	AgentUpgradeAt      int64    `json:"agentUpgradeAt,omitempty" gorm:"column:agent_upgrade_at;default:0"`
	ActiveMasterURL     string   `json:"activeMasterUrl,omitempty" gorm:"column:active_master_url"`
	EndpointSyncState   string   `json:"endpointSyncState,omitempty" gorm:"column:endpoint_sync_state"`
	EndpointSyncError   string   `json:"endpointSyncError,omitempty" gorm:"column:endpoint_sync_error"`

	/* Guid is the node's stable self-identifier learned from handshake or local panelGuid. */
	Guid string `json:"guid" gorm:"column:guid;index"`

	// Heartbeat-updated fields. UpdatedAt advances on every probe even when
	// the row is otherwise unchanged so the UI's "last seen" tooltip is
	// truthful without us having to read LastHeartbeat separately.
	Status          string  `json:"status" gorm:"default:unknown" example:"online"`
	LastHeartbeat   int64   `json:"lastHeartbeat" example:"1700000000"`
	LatencyMs       int     `json:"latencyMs" example:"42"`
	XrayVersion     string  `json:"xrayVersion" example:"25.10.31"`
	PanelVersion    string  `json:"panelVersion" gorm:"column:panel_version" example:"v3.x.x"`
	OS              string  `json:"os,omitempty" gorm:"column:os"`
	FirewallBackend string  `json:"firewallBackend,omitempty" gorm:"column:firewall_backend"`
	CpuPct          float64 `json:"-" gorm:"column:cpu_pct"`
	MemPct          float64 `json:"-" gorm:"column:mem_pct"`
	UptimeSecs      uint64  `json:"-" gorm:"column:uptime_secs"`
	NetUp           uint64  `json:"-" gorm:"column:net_up"`
	NetDown         uint64  `json:"-" gorm:"column:net_down"`
	LastError       string  `json:"lastError"`

	/* XrayState and XrayError record the observed Xray runtime status reported by the node. */
	XrayState string `json:"xrayState" gorm:"column:xray_state"`
	XrayError string `json:"xrayError" gorm:"column:xray_error"`

	ConfigDirty   bool  `json:"configDirty" gorm:"default:false"`
	ConfigDirtyAt int64 `json:"configDirtyAt"`

	// InboundsAdoptedAt records the first clean traffic sync that imported the
	// node's pre-existing inbounds; reconcile must not sweep remote tags before it.
	InboundsAdoptedAt int64 `json:"-" gorm:"column:inbounds_adopted_at;default:0"`

	InboundCount  int    `json:"inboundCount" gorm:"-" example:"5"`
	AgentLatest   string `json:"agentLatestVersion,omitempty" gorm:"-" example:"2.0.3"`
	AgentE2E      bool   `json:"agentE2e,omitempty" gorm:"-"`
	ForwardCount  int    `json:"forwardCount" gorm:"-" example:"2"`
	ClientCount   int    `json:"clientCount" gorm:"-" example:"27"`
	OnlineCount   int    `json:"onlineCount" gorm:"-" example:"3"`
	ActiveCount   int    `json:"activeCount" gorm:"-" example:"23"`
	DisabledCount int    `json:"disabledCount" gorm:"-" example:"3"`
	DepletedCount int    `json:"depletedCount" gorm:"-" example:"1"`
	InboundUp     int64  `json:"inboundUp" gorm:"-"`
	InboundDown   int64  `json:"inboundDown" gorm:"-"`
	LiveUp        int64  `json:"liveUp" gorm:"-"`
	LiveDown      int64  `json:"liveDown" gorm:"-"`

	ParentGuid string `json:"parentGuid,omitempty" gorm:"-"`
	Transitive bool   `json:"transitive,omitempty" gorm:"-"`

	CreatedAt int64 `json:"createdAt" gorm:"autoCreateTime:milli" example:"1700000000"`
	UpdatedAt int64 `json:"updatedAt" gorm:"autoUpdateTime:milli" example:"1700000000"`
}

type NodeXraySetting struct {
	NodeID    int    `json:"nodeId" gorm:"column:node_id;primaryKey;autoIncrement:false" example:"1"`
	Outbounds string `json:"outbounds" gorm:"column:outbounds;type:text"`
	Routing   string `json:"routing" gorm:"column:routing;type:text"`
	DNS       string `json:"dns" gorm:"column:dns;type:text"`
	UpdatedAt int64  `json:"updatedAt" gorm:"column:updated_at;autoUpdateTime:milli" example:"1700000000"`
}

func (s NodeXraySetting) MarshalJSON() ([]byte, error) {
	type alias NodeXraySetting
	return json.Marshal(struct {
		alias
		Outbounds json.RawMessage `json:"outbounds"`
		Routing   json.RawMessage `json:"routing"`
		DNS       json.RawMessage `json:"dns"`
	}{
		alias:     alias(s),
		Outbounds: jsonStringFieldToRaw(s.Outbounds),
		Routing:   jsonStringFieldToRaw(s.Routing),
		DNS:       jsonStringFieldToRaw(s.DNS),
	})
}

func (s *NodeXraySetting) UnmarshalJSON(data []byte) error {
	type alias NodeXraySetting
	aux := struct {
		*alias
		Outbounds json.RawMessage `json:"outbounds"`
		Routing   json.RawMessage `json:"routing"`
		DNS       json.RawMessage `json:"dns"`
	}{
		alias: (*alias)(s),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	s.Outbounds = jsonStringFieldFromRaw(aux.Outbounds)
	s.Routing = jsonStringFieldFromRaw(aux.Routing)
	s.DNS = jsonStringFieldFromRaw(aux.DNS)
	return nil
}

type FirewallRule struct {
	Id        int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement" example:"1"`
	NodeID    int    `json:"nodeId" form:"nodeId" gorm:"column:node_id;index" example:"1"`
	Action    string `json:"action" form:"action" gorm:"column:action;default:accept" example:"accept"`
	Proto     string `json:"proto" form:"proto" gorm:"column:proto;default:tcp" example:"tcp"`
	PortFrom  int    `json:"portFrom" form:"portFrom" gorm:"column:port_from" example:"8080"`
	PortTo    int    `json:"portTo" form:"portTo" gorm:"column:port_to" example:"8080"`
	Source    string `json:"source" form:"source" gorm:"column:source" example:""`
	Remark    string `json:"remark" form:"remark" gorm:"column:remark" example:"反代回源"`
	Enable    bool   `json:"enable" form:"enable" gorm:"column:enable;default:true" example:"true"`
	SortOrder int    `json:"sortOrder" form:"sortOrder" gorm:"column:sort_order;default:0" example:"0"`
	CreatedAt int64  `json:"createdAt" gorm:"autoCreateTime:milli" example:"1700000000"`
	UpdatedAt int64  `json:"updatedAt" gorm:"autoUpdateTime:milli" example:"1700000000"`
}

type ForwardProbeSample struct {
	LatencyMs int   `json:"latencyMs" example:"38"`
	OK        bool  `json:"ok" example:"true"`
	Timestamp int64 `json:"timestamp" example:"1700000000000"`
}

const ForwardExplicitFirstSortIndex = -1

type ForwardXhttpSubConfig struct {
	Enabled               bool   `json:"enabled" example:"true"`
	UplinkAddress         string `json:"uplinkAddress,omitempty" example:""`
	UplinkPort            int    `json:"uplinkPort,omitempty" example:"0"`
	UplinkMode            string `json:"uplinkMode,omitempty" example:"stream-up"`
	UplinkPath            string `json:"uplinkPath,omitempty" example:"/up"`
	UplinkHost            string `json:"uplinkHost,omitempty" example:""`
	UplinkXPaddingBytes   string `json:"uplinkXPaddingBytes,omitempty" example:"100-1000"`
	UplinkSecurity        string `json:"uplinkSecurity,omitempty" example:""`
	UplinkSNI             string `json:"uplinkSni,omitempty" example:""`
	UplinkFingerprint     string `json:"uplinkFingerprint,omitempty" example:""`
	UplinkAlpn            string `json:"uplinkAlpn,omitempty" example:""`
	UplinkPublicKey       string `json:"uplinkPublicKey,omitempty" example:""`
	UplinkShortId         string `json:"uplinkShortId,omitempty" example:""`
	UplinkSpiderX         string `json:"uplinkSpiderX,omitempty" example:""`
	DownlinkAddress       string `json:"downlinkAddress" example:"203.0.113.20"`
	DownlinkPort          int    `json:"downlinkPort" example:"443"`
	DownlinkPath          string `json:"downlinkPath,omitempty" example:"/xhttp"`
	DownlinkHost          string `json:"downlinkHost,omitempty" example:""`
	DownlinkXPaddingBytes string `json:"downlinkXPaddingBytes,omitempty" example:"100-1000"`
	DownlinkSecurity      string `json:"downlinkSecurity" example:"reality"`
	DownlinkSNI           string `json:"downlinkSni,omitempty" example:"www.cloudflare.com"`
	DownlinkFingerprint   string `json:"downlinkFingerprint,omitempty" example:"chrome"`
	DownlinkAlpn          string `json:"downlinkAlpn,omitempty" example:""`
	DownlinkPublicKey     string `json:"downlinkPublicKey,omitempty" example:""`
	DownlinkShortId       string `json:"downlinkShortId,omitempty" example:""`
	DownlinkSpiderX       string `json:"downlinkSpiderX,omitempty" example:"/"`
}

type Forward struct {
	Id                int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement" example:"1"`
	RelayNodeID       int    `json:"relayNodeId" form:"relayNodeId" gorm:"column:relay_node_id;index" example:"2"`
	ListenPort        int    `json:"listenPort" form:"listenPort" gorm:"column:listen_port" example:"30012"`
	Network           string `json:"network" form:"network" gorm:"column:network;default:tcp,udp" example:"tcp,udp"`
	TargetInboundID   *int   `json:"targetInboundId,omitempty" form:"targetInboundId" gorm:"column:target_inbound_id;index"`
	TargetForwardID   *int   `json:"targetForwardId,omitempty" form:"targetForwardId" gorm:"column:target_forward_id;index"`
	TargetHost        string `json:"targetHost" form:"targetHost" gorm:"column:target_host" example:"jp1.example.com"`
	TargetPort        int    `json:"targetPort" form:"targetPort" gorm:"column:target_port" example:"443"`
	TargetHostCustom  bool   `json:"targetHostCustom" form:"targetHostCustom" gorm:"column:target_host_custom;default:false" example:"false"`
	ExternalLink      string `json:"externalLink,omitempty" form:"externalLink" gorm:"column:external_link;type:text"`
	XhttpSubConfigRaw string `json:"-" gorm:"column:xhttp_sub_config;type:text"`
	SubRemark         string `json:"subRemark,omitempty" form:"subRemark" gorm:"column:sub_remark"`
	SubSortIndex      int    `json:"subSortIndex" form:"subSortIndex" gorm:"column:sub_sort_index;default:1" example:"1"`
	Remark            string `json:"remark" form:"remark" gorm:"column:remark" example:"专线转发"`
	ClientID          *int   `json:"clientId,omitempty" form:"clientId" gorm:"column:client_id;index"`
	TotalBytes        int64  `json:"totalBytes" form:"totalBytes" gorm:"column:total_bytes;default:0"`
	ExpiryTime        int64  `json:"expiryTime" form:"expiryTime" gorm:"column:expiry_time;default:0"`
	Up                int64  `json:"up" gorm:"column:up;default:0"`
	Down              int64  `json:"down" gorm:"column:down;default:0"`
	Enable            bool   `json:"enable" form:"enable" gorm:"column:enable;default:true" example:"true"`
	ForceDirectSub    bool   `json:"forceDirectSub" form:"forceDirectSub" gorm:"column:force_direct_sub;default:false" example:"false"`
	AutoDisabled      bool   `json:"autoDisabled" gorm:"column:auto_disabled;default:false"`
	CreatedAt         int64  `json:"createdAt" gorm:"column:created_at;autoCreateTime:milli" example:"1700000000"`
	UpdatedAt         int64  `json:"updatedAt" gorm:"column:updated_at;autoUpdateTime:milli" example:"1700000000"`

	Tag                      string                 `json:"tag" gorm:"-" example:"fwd-1"`
	RelayNodeName            string                 `json:"relayNodeName,omitempty" gorm:"-"`
	RelayNodeMode            string                 `json:"relayNodeMode,omitempty" gorm:"-"`
	RelayCountryCode         string                 `json:"relayCountryCode,omitempty" gorm:"-"`
	RelayPublicHost          string                 `json:"relayPublicHost,omitempty" gorm:"-"`
	LandingNodeID            int                    `json:"landingNodeId,omitempty" gorm:"-"`
	LandingNodeName          string                 `json:"landingNodeName,omitempty" gorm:"-"`
	LandingCountryCode       string                 `json:"landingCountryCode,omitempty" gorm:"-"`
	TargetInboundRemark      string                 `json:"targetInboundRemark,omitempty" gorm:"-"`
	TargetInboundProtocol    string                 `json:"targetInboundProtocol,omitempty" gorm:"-"`
	TargetForwardRemark      string                 `json:"targetForwardRemark,omitempty" gorm:"-"`
	TargetForwardListenPort  int                    `json:"targetForwardListenPort,omitempty" gorm:"-"`
	TerminalInboundID        int                    `json:"terminalInboundId,omitempty" gorm:"-"`
	TerminalNodeID           int                    `json:"terminalNodeId,omitempty" gorm:"-"`
	TerminalNodeName         string                 `json:"terminalNodeName,omitempty" gorm:"-"`
	TerminalExternalProtocol string                 `json:"terminalExternalProtocol,omitempty" gorm:"-"`
	DownstreamUp             int64                  `json:"downstreamUp,omitempty" gorm:"-"`
	DownstreamDown           int64                  `json:"downstreamDown,omitempty" gorm:"-"`
	DownstreamSource         string                 `json:"downstreamSource,omitempty" gorm:"-"`
	ChainDisplay             string                 `json:"chainDisplay,omitempty" gorm:"-"`
	UpstreamBrokenReason     string                 `json:"upstreamBrokenReason,omitempty" gorm:"-"`
	ClientEmail              string                 `json:"clientEmail,omitempty" gorm:"-"`
	LiveUp                   int64                  `json:"liveUp" gorm:"-"`
	LiveDown                 int64                  `json:"liveDown" gorm:"-"`
	LatencyMs                int                    `json:"latencyMs" gorm:"-"`
	LossPct                  int                    `json:"lossPct" gorm:"-"`
	ConsecutiveFails         int                    `json:"consecutiveFails" gorm:"-"`
	ProbeSamples             []ForwardProbeSample   `json:"probeSamples" gorm:"-"`
	XhttpSubConfig           *ForwardXhttpSubConfig `json:"xhttpSubConfig,omitempty" gorm:"-"`
}

func (Forward) TableName() string { return "forwards" }

func (f *Forward) ParsedXhttpSubConfig() *ForwardXhttpSubConfig {
	if f == nil {
		return nil
	}
	if f.XhttpSubConfig != nil {
		return f.XhttpSubConfig
	}
	raw := strings.TrimSpace(f.XhttpSubConfigRaw)
	if raw == "" {
		return nil
	}
	var cfg ForwardXhttpSubConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil
	}
	return &cfg
}

func (f *Forward) InboundTag() string {
	return fmt.Sprintf("fwd-%d", f.Id)
}

func (f *Forward) IsActive() bool {
	return f != nil && f.Enable && !f.AutoDisabled
}

func (f *Forward) GenXrayInboundConfig() *xray.InboundConfig {
	netVal := strings.ToLower(strings.TrimSpace(f.Network))
	switch netVal {
	case "tcp", "udp", "tcp,udp":
	default:
		netVal = "tcp,udp"
	}
	settingsMap := map[string]any{
		"address":        f.TargetHost,
		"port":           f.TargetPort,
		"network":        netVal,
		"rewriteAddress": f.TargetHost,
		"rewritePort":    f.TargetPort,
		"allowedNetwork": netVal,
	}
	rawSettings, _ := json.Marshal(settingsMap)
	return &xray.InboundConfig{
		Tag:      f.InboundTag(),
		Listen:   json_util.RawMessage(`"0.0.0.0"`),
		Port:     f.ListenPort,
		Protocol: string(Tunnel),
		Settings: json_util.RawMessage(rawSettings),
	}
}

func (n *Node) IsLocal() bool {
	return n != nil && n.Mode == "local"
}

func (n *Node) IsExternal() bool {
	return n != nil && n.Mode == "external"
}

func (n *Node) IsAgent() bool {
	return n != nil && n.Mode != "local" && n.Mode != "external" && (n.Mode == "agent" || n.AgentTokenHash != "")
}

func (n *Node) EffectivePublicHost() string {
	if n == nil {
		return ""
	}
	if h := strings.TrimSpace(n.PublicHost); h != "" {
		return h
	}
	if h := strings.TrimSpace(n.Address); h != "" {
		return h
	}
	return strings.TrimSpace(n.RemoteIP)
}

func (n *Node) PeriodTrafficUsed() int64 {
	if n == nil {
		return 0
	}
	up := max(int64(0), n.PeriodUp)
	down := max(int64(0), n.PeriodDown)
	switch strings.ToLower(strings.TrimSpace(n.QuotaMode)) {
	case "out", "up":
		return up
	case "down":
		return down
	case "max":
		return max(up, down)
	default:
		return up + down
	}
}

// NodeSummary is the read-only identity of a node as published one hop up: the
// view a panel exposes about the nodes it directly manages, so a master can
// surface transitive sub-nodes in a chained topology (#4983). Counts are
// computed by the consuming master from its own per-GUID data, never trusted
// from the child, so this carries identity/health only.
type NodeSummary struct {
	Guid          string `json:"guid"`
	ParentGuid    string `json:"parentGuid"`
	Name          string `json:"name"`
	Address       string `json:"address"`
	Scheme        string `json:"scheme"`
	Port          int    `json:"port"`
	Status        string `json:"status"`
	LastHeartbeat int64  `json:"lastHeartbeat"`
	LatencyMs     int    `json:"latencyMs"`
	PanelVersion  string `json:"panelVersion"`
	XrayVersion   string `json:"xrayVersion"`
	// XrayState/XrayError forwarded so masters can surface xray failure on transitive sub-nodes too.
	XrayState string `json:"xrayState"`
	XrayError string `json:"xrayError,omitempty"`
}

type ClientReverse struct {
	Tag string `json:"tag"`
}

// Client represents a client configuration for Xray inbounds with traffic limits and settings.
type Client struct {
	ID           string         `json:"id,omitempty"`       // Unique client identifier
	Security     string         `json:"security"`           // Security method (e.g., "auto", "aes-128-gcm")
	Password     string         `json:"password,omitempty"` // Client password
	Flow         string         `json:"flow,omitempty"`     // Flow control (XTLS)
	Reverse      *ClientReverse `json:"reverse,omitempty"`  // VLESS simple reverse proxy settings
	Auth         string         `json:"auth,omitempty"`     // Auth password (Hysteria)
	PrivateKey   string         `json:"privateKey,omitempty"`
	PublicKey    string         `json:"publicKey,omitempty"`
	AllowedIPs   []string       `json:"allowedIPs,omitempty"`
	PreSharedKey string         `json:"preSharedKey,omitempty"`
	KeepAlive    int            `json:"keepAlive,omitempty"`
	Secret       string         `json:"secret,omitempty" example:"ee1234567890abcdef1234567890abcd7777772e636c6f7564666c6172652e636f6d"`
	AdTag        string         `json:"adTag,omitempty" example:"0123456789abcdef0123456789abcdef"`
	Email        string         `json:"email"`                        // Client email identifier
	LimitIP      int            `json:"limitIp"`                      // IP limit for this client
	TotalGB      int64          `json:"totalGB" form:"totalGB"`       // Total traffic limit in GB
	ExpiryTime   int64          `json:"expiryTime" form:"expiryTime"` // Expiration timestamp
	Enable       bool           `json:"enable" form:"enable"`         // Whether the client is enabled
	TgID         int64          `json:"tgId" form:"tgId"`
	SubID        string         `json:"subId" form:"subId"`           // Subscription identifier
	Group        string         `json:"group,omitempty" form:"group"` // Logical grouping label
	Comment      string         `json:"comment" form:"comment"`       // Client comment
	Reset        int            `json:"reset" form:"reset"`           // Reset period in days
	CreatedAt    int64          `json:"created_at,omitempty"`         // Creation timestamp
	UpdatedAt    int64          `json:"updated_at,omitempty"`         // Last update timestamp
}

type ClientRecord struct {
	Id           int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Email        string `json:"email" gorm:"uniqueIndex;not null"`
	SubID        string `json:"subId" gorm:"index;column:sub_id"`
	UUID         string `json:"uuid" gorm:"column:uuid"`
	Password     string `json:"password"`
	Auth         string `json:"auth"`
	Flow         string `json:"flow"`
	Security     string `json:"security"`
	Reverse      string `json:"reverse" gorm:"column:reverse"`
	PrivateKey   string `json:"privateKey" gorm:"column:wg_private_key"`
	PublicKey    string `json:"publicKey" gorm:"column:wg_public_key"`
	AllowedIPs   string `json:"allowedIPs" gorm:"column:wg_allowed_ips"`
	PreSharedKey string `json:"preSharedKey" gorm:"column:wg_pre_shared_key"`
	KeepAlive    int    `json:"keepAlive" gorm:"column:wg_keep_alive;default:0"`
	Secret       string `json:"secret" gorm:"column:secret"`
	AdTag        string `json:"adTag" gorm:"column:ad_tag;default:''"`
	LimitIP      int    `json:"limitIp" gorm:"column:limit_ip"`
	TotalGB      int64  `json:"totalGB" gorm:"column:total_gb"`
	ExpiryTime   int64  `json:"expiryTime" gorm:"column:expiry_time"`
	Enable       bool   `json:"enable" gorm:"default:true"`
	// ManualDisabled is operator intent, not a quota/expiry lifecycle result.
	ManualDisabled bool   `json:"-" gorm:"column:manual_disabled;not null;default:false"`
	TgID           int64  `json:"tgId" gorm:"column:tg_id"`
	Group          string `json:"group" gorm:"column:group_name;default:'';index:idx_client_record_group"`
	Comment        string `json:"comment"`
	Reset          int    `json:"reset" gorm:"default:0"`
	SubItemOrder   string `json:"subItemOrder,omitempty" gorm:"column:sub_item_order;type:text;default:''"`
	CreatedAt      int64  `json:"createdAt" gorm:"autoCreateTime:milli"`
	UpdatedAt      int64  `json:"updatedAt" gorm:"autoUpdateTime:milli"`
}

func (ClientRecord) TableName() string { return "clients" }

// MarshalJSON emits the reverse column as a nested JSON object rather than an
// escaped JSON-text string, matching the same convention Inbound uses for its
// JSON-text columns. Empty storage renders as null.
func (r ClientRecord) MarshalJSON() ([]byte, error) {
	type alias ClientRecord
	return json.Marshal(struct {
		alias
		TgID    int64           `json:"-"`
		Group   string          `json:"-"`
		Reverse json.RawMessage `json:"reverse"`
	}{
		alias:   alias(r),
		TgID:    r.TgID,
		Group:   r.Group,
		Reverse: jsonStringFieldToRaw(r.Reverse),
	})
}

// UnmarshalJSON accepts reverse as either a JSON object (modern shape) or a
// JSON-encoded string (legacy shape).
func (r *ClientRecord) UnmarshalJSON(data []byte) error {
	type alias ClientRecord
	aux := struct {
		*alias
		Reverse json.RawMessage `json:"reverse"`
	}{
		alias: (*alias)(r),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	r.Reverse = jsonStringFieldFromRaw(aux.Reverse)
	return nil
}

type ClientInbound struct {
	ClientId     int    `json:"clientId" gorm:"primaryKey;column:client_id;index"`
	InboundId    int    `json:"inboundId" gorm:"primaryKey;column:inbound_id;index"`
	FlowOverride string `json:"flowOverride" gorm:"column:flow_override"`
	CreatedAt    int64  `json:"createdAt" gorm:"autoCreateTime:milli"`
}

func (ClientInbound) TableName() string { return "client_inbounds" }

type ClientExternalLink struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	ClientId  int    `json:"clientId" gorm:"index;column:client_id"`
	Kind      string `json:"kind" gorm:"column:kind"`
	Value     string `json:"value" gorm:"column:value"`
	Remark    string `json:"remark" gorm:"column:remark"`
	SortIndex int    `json:"sortIndex" gorm:"column:sort_index"`
	CreatedAt int64  `json:"createdAt" gorm:"autoCreateTime:milli"`
}

func (ClientExternalLink) TableName() string { return "client_external_links" }

const ExternalLinkKindLink = "link"

type InboundFallback struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	MasterId  int    `json:"masterId" gorm:"index;not null;column:master_id"`
	ChildId   int    `json:"childId" gorm:"index;not null;column:child_id"`
	Name      string `json:"name"`
	Alpn      string `json:"alpn"`
	Path      string `json:"path"`
	Dest      string `json:"dest"`
	Xver      int    `json:"xver"`
	SortOrder int    `json:"sortOrder" gorm:"default:0;column:sort_order"`
}

func (InboundFallback) TableName() string { return "inbound_fallbacks" }

func (c *Client) ToRecord() *ClientRecord {
	rec := &ClientRecord{
		Email:      c.Email,
		SubID:      c.SubID,
		UUID:       c.ID,
		Password:   c.Password,
		Auth:       c.Auth,
		Flow:       c.Flow,
		Security:   c.Security,
		LimitIP:    c.LimitIP,
		TotalGB:    c.TotalGB,
		ExpiryTime: c.ExpiryTime,
		Enable:     c.Enable,
		TgID:       c.TgID,
		Group:      c.Group,
		Comment:    c.Comment,
		Reset:      c.Reset,
		CreatedAt:  c.CreatedAt,
		UpdatedAt:  c.UpdatedAt,

		PrivateKey:   c.PrivateKey,
		PublicKey:    c.PublicKey,
		AllowedIPs:   strings.Join(c.AllowedIPs, ","),
		PreSharedKey: c.PreSharedKey,
		KeepAlive:    c.KeepAlive,
		Secret:       c.Secret,
		AdTag:        c.AdTag,
	}
	if c.Reverse != nil {
		if b, err := json.Marshal(c.Reverse); err == nil {
			rec.Reverse = string(b)
		}
	}
	return rec
}

func splitWireguardAllowedIPs(csv string) []string {
	if csv == "" {
		return nil
	}
	parts := strings.Split(csv, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (r *ClientRecord) ToClient() *Client {
	c := &Client{
		ID:         r.UUID,
		Email:      r.Email,
		SubID:      r.SubID,
		Password:   r.Password,
		Auth:       r.Auth,
		Flow:       r.Flow,
		Security:   r.Security,
		LimitIP:    r.LimitIP,
		TotalGB:    r.TotalGB,
		ExpiryTime: r.ExpiryTime,
		Enable:     r.Enable,
		TgID:       r.TgID,
		Group:      r.Group,
		Comment:    r.Comment,
		Reset:      r.Reset,
		CreatedAt:  r.CreatedAt,
		UpdatedAt:  r.UpdatedAt,

		PrivateKey:   r.PrivateKey,
		PublicKey:    r.PublicKey,
		AllowedIPs:   splitWireguardAllowedIPs(r.AllowedIPs),
		PreSharedKey: r.PreSharedKey,
		KeepAlive:    r.KeepAlive,
		Secret:       r.Secret,
		AdTag:        r.AdTag,
	}
	if r.Reverse != "" {
		var rev ClientReverse
		if err := json.Unmarshal([]byte(r.Reverse), &rev); err == nil {
			c.Reverse = &rev
		}
	}
	return c
}

type ClientMergeConflict struct {
	Field string
	Old   any
	New   any
	Kept  any
}

func MergeClientRecord(existing *ClientRecord, incoming *ClientRecord) []ClientMergeConflict {
	var conflicts []ClientMergeConflict
	keep := func(field string, oldV, newV, kept any) {
		conflicts = append(conflicts, ClientMergeConflict{Field: field, Old: oldV, New: newV, Kept: kept})
	}
	const redacted = "<redacted>"
	keepSecret := func(field string) {
		conflicts = append(conflicts, ClientMergeConflict{Field: field, Old: redacted, New: redacted, Kept: redacted})
	}

	incomingNewer := incoming.UpdatedAt > existing.UpdatedAt ||
		(incoming.UpdatedAt == existing.UpdatedAt && incoming.CreatedAt > existing.CreatedAt)

	if existing.UUID != incoming.UUID && incoming.UUID != "" {
		if incomingNewer || existing.UUID == "" {
			existing.UUID = incoming.UUID
		}
		keepSecret("uuid")
	}
	if existing.Password != incoming.Password && incoming.Password != "" {
		if incomingNewer || existing.Password == "" {
			existing.Password = incoming.Password
			keepSecret("password")
		}
	}
	if existing.Auth != incoming.Auth && incoming.Auth != "" {
		if incomingNewer || existing.Auth == "" {
			existing.Auth = incoming.Auth
			keepSecret("auth")
		}
	}
	if existing.Flow != incoming.Flow && incoming.Flow != "" {
		if incomingNewer || existing.Flow == "" {
			keep("flow", existing.Flow, incoming.Flow, incoming.Flow)
			existing.Flow = incoming.Flow
		}
	}
	if existing.Security != incoming.Security && incoming.Security != "" {
		if incomingNewer || existing.Security == "" {
			keep("security", existing.Security, incoming.Security, incoming.Security)
			existing.Security = incoming.Security
		}
	}
	if existing.SubID != incoming.SubID && incoming.SubID != "" {
		if incomingNewer || existing.SubID == "" {
			existing.SubID = incoming.SubID
			keepSecret("subId")
		}
	}
	if existing.TotalGB != incoming.TotalGB {
		picked := existing.TotalGB
		if existing.TotalGB == 0 || (incoming.TotalGB != 0 && incoming.TotalGB > existing.TotalGB) {
			picked = incoming.TotalGB
		}
		if picked != existing.TotalGB {
			keep("totalGB", existing.TotalGB, incoming.TotalGB, picked)
			existing.TotalGB = picked
		}
	}
	if existing.ExpiryTime != incoming.ExpiryTime {
		picked := existing.ExpiryTime
		if existing.ExpiryTime == 0 || (incoming.ExpiryTime != 0 && incoming.ExpiryTime > existing.ExpiryTime) {
			picked = incoming.ExpiryTime
		}
		if picked != existing.ExpiryTime {
			keep("expiryTime", existing.ExpiryTime, incoming.ExpiryTime, picked)
			existing.ExpiryTime = picked
		}
	}
	if existing.LimitIP != incoming.LimitIP && incoming.LimitIP != 0 {
		picked := existing.LimitIP
		if existing.LimitIP == 0 || incoming.LimitIP > existing.LimitIP {
			picked = incoming.LimitIP
		}
		if picked != existing.LimitIP {
			keep("limitIp", existing.LimitIP, incoming.LimitIP, picked)
			existing.LimitIP = picked
		}
	}
	if existing.TgID != incoming.TgID && incoming.TgID != 0 {
		if incomingNewer || existing.TgID == 0 {
			keep("tgId", existing.TgID, incoming.TgID, incoming.TgID)
			existing.TgID = incoming.TgID
		}
	}
	if existing.Reset != incoming.Reset && incoming.Reset != 0 {
		if incomingNewer || existing.Reset == 0 {
			keep("reset", existing.Reset, incoming.Reset, incoming.Reset)
			existing.Reset = incoming.Reset
		}
	}
	if existing.Reverse != incoming.Reverse && incoming.Reverse != "" {
		if incomingNewer || existing.Reverse == "" {
			keep("reverse", existing.Reverse, incoming.Reverse, incoming.Reverse)
			existing.Reverse = incoming.Reverse
		}
	}
	if existing.PrivateKey != incoming.PrivateKey && incoming.PrivateKey != "" {
		if incomingNewer || existing.PrivateKey == "" {
			existing.PrivateKey = incoming.PrivateKey
			keepSecret("privateKey")
		}
	}
	if existing.PublicKey != incoming.PublicKey && incoming.PublicKey != "" {
		if incomingNewer || existing.PublicKey == "" {
			existing.PublicKey = incoming.PublicKey
			keepSecret("publicKey")
		}
	}
	if existing.PreSharedKey != incoming.PreSharedKey && incoming.PreSharedKey != "" {
		if incomingNewer || existing.PreSharedKey == "" {
			existing.PreSharedKey = incoming.PreSharedKey
			keepSecret("preSharedKey")
		}
	}
	if existing.Secret != incoming.Secret && incoming.Secret != "" {
		if incomingNewer || existing.Secret == "" {
			existing.Secret = incoming.Secret
			keepSecret("secret")
		}
	}
	if existing.AllowedIPs != incoming.AllowedIPs && incoming.AllowedIPs != "" {
		if incomingNewer || existing.AllowedIPs == "" {
			keep("allowedIPs", existing.AllowedIPs, incoming.AllowedIPs, incoming.AllowedIPs)
			existing.AllowedIPs = incoming.AllowedIPs
		}
	}
	if existing.KeepAlive != incoming.KeepAlive && incoming.KeepAlive != 0 {
		if incomingNewer || existing.KeepAlive == 0 {
			keep("keepAlive", existing.KeepAlive, incoming.KeepAlive, incoming.KeepAlive)
			existing.KeepAlive = incoming.KeepAlive
		}
	}
	if existing.Comment != incoming.Comment && incoming.Comment != "" {
		if incomingNewer || existing.Comment == "" {
			keep("comment", existing.Comment, incoming.Comment, incoming.Comment)
			existing.Comment = incoming.Comment
		}
	}
	if existing.Group != incoming.Group && incoming.Group != "" {
		if incomingNewer || existing.Group == "" {
			keep("group", existing.Group, incoming.Group, incoming.Group)
			existing.Group = incoming.Group
		}
	}
	if existing.Enable != incoming.Enable {
		if incoming.Enable {
			if !existing.Enable {
				keep("enable", existing.Enable, incoming.Enable, true)
				existing.Enable = true
			}
		}
	}
	if incoming.CreatedAt != 0 && (existing.CreatedAt == 0 || incoming.CreatedAt < existing.CreatedAt) {
		existing.CreatedAt = incoming.CreatedAt
	}
	if incoming.UpdatedAt > existing.UpdatedAt {
		existing.UpdatedAt = incoming.UpdatedAt
	}
	return conflicts
}
