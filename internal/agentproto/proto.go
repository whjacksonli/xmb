package agentproto

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/nftfw"
	"github.com/whjacksonli/xmb/v2/internal/realityscan"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

const (
	ProtocolVersion              = 2
	MinCompatibleProtocolVersion = 2

	KindHello      = "hello"
	KindHeartbeat  = "heartbeat"
	KindRequest    = "req"
	KindResponse   = "resp"
	KindTraffic    = "traffic"
	KindTrafficAck = "traffic_ack"
	KindClientIPs  = "client_ips"
	KindProbe      = "probe"
	KindAuthInit   = "auth_init"
	KindAuthResp   = "auth_resp"

	MethodSyncConfig            = "sync_config"
	MethodAddInbound            = "add_inbound"
	MethodDelInbound            = "del_inbound"
	MethodUpdateInbound         = "update_inbound"
	MethodAddUser               = "add_user"
	MethodRemoveUser            = "remove_user"
	MethodUpdateUser            = "update_user"
	MethodDropUsers             = "drop_users"
	MethodKickUsers             = "kick_users"
	MethodUpgradeXray           = "upgrade_xray"
	MethodUpgradeAgent          = "upgrade_agent"
	MethodRestartXray           = "restart_xray"
	MethodListTags              = "list_tags"
	MethodTestConfig            = "test_config"
	MethodTestOutbound          = "test_outbound"
	MethodScanReality           = "scan_reality"
	MethodTailLog               = "tail_log"
	MethodApplyFirewall         = "apply_firewall"
	MethodConfirmFirewall       = "confirm_firewall"
	MethodRollbackFirewall      = "rollback_firewall"
	MethodGetFirewall           = "get_firewall"
	MethodUpdateMasterEndpoints = "update_master_endpoints"
)

type Envelope struct {
	Version int             `json:"v"`
	Kind    string          `json:"kind"`
	ID      string          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	OK      bool            `json:"ok,omitempty"`
	Error   string          `json:"error,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type HelloPayload struct {
	NodeGuid        string   `json:"nodeGuid"`
	AgentVersion    string   `json:"agentVersion"`
	XrayVersion     string   `json:"xrayVersion"`
	XrayState       string   `json:"xrayState"`
	XrayError       string   `json:"xrayError,omitempty"`
	AppliedRev      int64    `json:"appliedRev"`
	InboundTags     []string `json:"inboundTags,omitempty"`
	OS              string   `json:"os,omitempty"`
	FirewallBackend string   `json:"firewallBackend,omitempty"`
	FirewallHash    string   `json:"firewallHash,omitempty"`
	SSHPort         int      `json:"sshPort,omitempty"`
	UpgradeError    string   `json:"upgradeError,omitempty"`
	ActiveMasterURL string   `json:"activeMasterUrl,omitempty"`
}

type HeartbeatPayload struct {
	NodeGuid        string   `json:"nodeGuid"`
	AgentVersion    string   `json:"agentVersion"`
	XrayVersion     string   `json:"xrayVersion"`
	XrayState       string   `json:"xrayState"`
	XrayError       string   `json:"xrayError,omitempty"`
	AppliedRev      int64    `json:"appliedRev"`
	InboundTags     []string `json:"inboundTags,omitempty"`
	OS              string   `json:"os,omitempty"`
	FirewallBackend string   `json:"firewallBackend,omitempty"`
	FirewallHash    string   `json:"firewallHash,omitempty"`
	SSHPort         int      `json:"sshPort,omitempty"`
	ActiveMasterURL string   `json:"activeMasterUrl,omitempty"`
}

type ProbeTarget struct {
	ForwardID int    `json:"forwardId"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
}

type ProbeResultItem struct {
	ForwardID int  `json:"forwardId"`
	LatencyMs int  `json:"latencyMs"`
	OK        bool `json:"ok"`
}

type SyncConfigRequest struct {
	ConfigRev int64         `json:"configRev"`
	Config    *xray.Config  `json:"config"`
	Probes    []ProbeTarget `json:"probes,omitempty"`
}

type SyncConfigResult struct {
	AppliedRev  int64    `json:"appliedRev"`
	InboundTags []string `json:"inboundTags,omitempty"`
	XrayState   string   `json:"xrayState"`
	XrayError   string   `json:"xrayError,omitempty"`
}

type InboundMutationRequest struct {
	ConfigRev int64               `json:"configRev,omitempty"`
	Inbound   *xray.InboundConfig `json:"inbound"`
	Probes    *[]ProbeTarget      `json:"probes,omitempty"`
}

type DelInboundRequest struct {
	ConfigRev int64          `json:"configRev,omitempty"`
	Tag       string         `json:"tag"`
	Probes    *[]ProbeTarget `json:"probes,omitempty"`
}

type UpdateInboundRequest struct {
	ConfigRev int64               `json:"configRev,omitempty"`
	OldTag    string              `json:"oldTag"`
	Enable    bool                `json:"enable"`
	Inbound   *xray.InboundConfig `json:"inbound,omitempty"`
	Probes    *[]ProbeTarget      `json:"probes,omitempty"`
}

type AddUserRequest struct {
	ConfigRev int64          `json:"configRev,omitempty"`
	Protocol  string         `json:"protocol"`
	Tag       string         `json:"tag"`
	User      map[string]any `json:"user"`
}

type RemoveUserRequest struct {
	ConfigRev int64  `json:"configRev,omitempty"`
	Tag       string `json:"tag"`
	Email     string `json:"email"`
}

type UpdateUserRequest struct {
	ConfigRev int64          `json:"configRev,omitempty"`
	Protocol  string         `json:"protocol"`
	Tag       string         `json:"tag"`
	OldEmail  string         `json:"oldEmail"`
	Enable    bool           `json:"enable"`
	User      map[string]any `json:"user,omitempty"`
}

type MutationResult struct {
	AppliedRev int64 `json:"appliedRev"`
}

type ListTagsResult struct {
	Tags       []string `json:"tags"`
	AppliedRev int64    `json:"appliedRev"`
}

type TrafficSamplePayload struct {
	SampleUUID     string                `json:"sampleUuid,omitempty"`
	NodeGuid       string                `json:"nodeGuid,omitempty"`
	Traffics       []*xray.Traffic       `json:"traffics,omitempty"`
	ClientTraffics []*xray.ClientTraffic `json:"clientTraffics,omitempty"`
	OnlineUsers    []xray.OnlineUser     `json:"onlineUsers,omitempty"`
}

type TrafficAckPayload struct {
	SampleUUID string `json:"sampleUuid"`
}

type DropUsersRequest struct {
	ConfigRev    int64    `json:"configRev,omitempty"`
	Tag          string   `json:"tag"`
	Emails       []string `json:"emails"`
	DropSessions bool     `json:"dropSessions,omitempty"`
}

type KickUsersRequest struct {
	Emails    []string `json:"emails"`
	BannedIPs []string `json:"bannedIps,omitempty"`
}

type UpgradeXrayRequest struct {
	Version string `json:"version"`
}

type UpgradeXrayResult struct {
	XrayVersion string `json:"xrayVersion"`
	XrayState   string `json:"xrayState"`
	XrayError   string `json:"xrayError,omitempty"`
}

type UpgradeAgentRequest struct {
	Version string `json:"version"`
	Repo    string `json:"repo,omitempty"`
}

type UpgradeAgentResult struct {
	FromVersion string `json:"fromVersion"`
	ToVersion   string `json:"toVersion"`
	Restarting  bool   `json:"restarting"`
}

type MasterEndpoint struct {
	MasterURL             string `json:"masterUrl"`
	CertSha256            string `json:"certSha256,omitempty"`
	InsecureSkipTLSVerify bool   `json:"insecureSkipTlsVerify,omitempty"`
}

type UpdateMasterEndpointsRequest struct {
	MasterURL             string           `json:"masterUrl"`
	CertSha256            string           `json:"certSha256,omitempty"`
	MasterKey             string           `json:"masterKey,omitempty"`
	InsecureSkipTLSVerify bool             `json:"insecureSkipTlsVerify,omitempty"`
	Fallbacks             []MasterEndpoint `json:"fallbacks,omitempty"`
}

type UpdateMasterEndpointsResult struct {
	ActiveMasterURL string `json:"activeMasterUrl"`
	Reconnecting    bool   `json:"reconnecting"`
}

func IsCompatibleProtocolVersion(v int) bool {
	return v >= MinCompatibleProtocolVersion && v <= ProtocolVersion
}

type TestConfigRequest struct {
	Config *xray.Config `json:"config"`
}

type TestConfigResult struct {
	OK     bool   `json:"ok"`
	Output string `json:"output,omitempty"`
}

type TestOutboundRequest struct {
	Outbound     json.RawMessage `json:"outbound"`
	AllOutbounds json.RawMessage `json:"allOutbounds,omitempty"`
	URL          string          `json:"url,omitempty"`
	TimeoutMs    int             `json:"timeoutMs,omitempty"`
}

type TestOutboundResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs,omitempty"`
	Status    int    `json:"status,omitempty"`
	EgressIP  string `json:"egressIp,omitempty"`
	Country   string `json:"country,omitempty"`
	Error     string `json:"error,omitempty"`
}

type ScanRealityRequest struct {
	Targets   []string `json:"targets,omitempty"`
	Port      int      `json:"port,omitempty"`
	TimeoutMs int      `json:"timeoutMs,omitempty"`
}

type ScanRealityResult struct {
	Results []*realityscan.RealityScanResult `json:"results"`
}

type TailLogRequest struct {
	Kind  string `json:"kind,omitempty"`
	Lines int    `json:"lines,omitempty"`
}

type TailLogResult struct {
	Lines []string `json:"lines"`
}

type ApplyFirewallRequest struct {
	Ruleset      string `json:"ruleset"`
	Hash         string `json:"hash"`
	Enabled      bool   `json:"enabled"`
	RollbackSecs int    `json:"rollbackSecs,omitempty"`
	DisableUFW   bool   `json:"disableUfw,omitempty"`
}

type ApplyFirewallResult = nftfw.ApplyResult

type ConfirmFirewallRequest struct {
	Hash string `json:"hash"`
}

type ConfirmFirewallResult = nftfw.ConfirmResult

type RollbackFirewallResult = nftfw.RollbackResult

type GetFirewallResult = nftfw.StatusSnapshot

func HashToken(plain string) string {
	trimmed := strings.TrimSpace(plain)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:])
}

func MatchTokenHash(plain, expectedHexHash string) bool {
	if plain == "" || expectedHexHash == "" {
		return false
	}
	got := HashToken(plain)
	if len(got) != len(expectedHexHash) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expectedHexHash)) == 1
}

func GenerateToken() (plain string, prefix string, hash string, err error) {
	buf := make([]byte, 24)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", err
	}
	plain = "xmbt_" + hex.EncodeToString(buf)
	prefix = plain[:12]
	hash = HashToken(plain)
	return plain, prefix, hash, nil
}

func MarshalEnvelope(kind, id, method string, ok bool, errMsg string, payload any) ([]byte, error) {
	var raw json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	env := Envelope{
		Version: ProtocolVersion,
		Kind:    kind,
		ID:      id,
		Method:  method,
		OK:      ok,
		Error:   errMsg,
		Payload: raw,
	}
	return json.Marshal(env)
}
