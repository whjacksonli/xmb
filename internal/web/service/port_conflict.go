package service

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
)

type transportBits uint8

const (
	transportTCP transportBits = 1 << iota
	transportUDP
)

func inboundTransports(protocol model.Protocol, streamSettings, settings string) transportBits {
	// protocols that ignore streamSettings entirely.
	switch protocol {
	case model.Hysteria:
		return transportUDP
	}

	var bits transportBits

	// peek at streamSettings.network to spot udp-based transports.
	// parse errors are non-fatal: missing or weird streamSettings just
	// keeps the default tcp bit below.
	network := ""
	if streamSettings != "" {
		var ss map[string]any
		if json.Unmarshal([]byte(streamSettings), &ss) == nil {
			if n, _ := ss["network"].(string); n != "" {
				network = n
			}
		}
	}
	switch network {
	case "kcp", "quic":
		bits |= transportUDP
	default:
		bits |= transportTCP
	}

	// a few protocols carry their L4 choice in settings instead of (or in
	// addition to) streamSettings: SS / Tunnel via a CSV field that wins
	// outright, Mixed via an additive udp boolean.
	switch protocol {
	case model.Shadowsocks, model.Tunnel:
		key := "network"
		if protocol == model.Tunnel {
			key = "allowedNetwork"
		}
		if n, ok := settingsField(settings, key).(string); ok && n != "" {
			bits = 0
			for part := range strings.SplitSeq(n, ",") {
				switch strings.TrimSpace(part) {
				case "tcp":
					bits |= transportTCP
				case "udp":
					bits |= transportUDP
				}
			}
		}
	case model.Mixed:
		if udpOn, _ := settingsField(settings, "udp").(bool); udpOn {
			bits |= transportUDP
		}
	}

	// safety net: never return zero, even if every parse failed.
	if bits == 0 {
		bits = transportTCP
	}
	return bits
}

type bindAddr struct {
	listen string
	v6only bool
}

var loopbackBind = bindAddr{listen: "127.0.0.1"}

func inboundBindAddr(ib *model.Inbound) bindAddr {
	return bindAddr{listen: ib.Listen, v6only: streamV6Only(ib.StreamSettings)}
}

func streamV6Only(streamSettings string) bool {
	if !strings.Contains(streamSettings, "v6only") {
		return false
	}
	var stream struct {
		Sockopt struct {
			V6Only bool `json:"v6only"`
		} `json:"sockopt"`
	}
	_ = json.Unmarshal([]byte(streamSettings), &stream)
	return stream.Sockopt.V6Only
}

func bindAddrOverlaps(a, b bindAddr) bool {
	if a.listen == b.listen {
		return true
	}
	familiesA, wildcardA, okA := bindFamilies(a)
	familiesB, wildcardB, okB := bindFamilies(b)
	if !okA || !okB {
		return wildcardA || wildcardB
	}
	return (wildcardA || wildcardB) && familiesA&familiesB != 0
}

type addrFamily uint8

const (
	familyIPv4 addrFamily = 1 << iota
	familyIPv6
)

func bindFamilies(a bindAddr) (families addrFamily, wildcard, ok bool) {
	if isAnyListen(a.listen) {
		if a.v6only {
			return familyIPv6, true, true
		}
		return familyIPv4 | familyIPv6, true, true
	}
	ip := net.ParseIP(a.listen)
	if ip == nil {
		return 0, false, false
	}
	if ip.To4() != nil {
		return familyIPv4, false, true
	}
	return familyIPv6, false, true
}

func listenOverlaps(a, b string) bool {
	return bindAddrOverlaps(bindAddr{listen: a}, bindAddr{listen: b})
}

func isAnyListen(s string) bool {
	return s == "" || s == "0.0.0.0" || s == "::" || s == "::0"
}

type portConflictDetail struct {
	InboundID     int
	ForwardID     int
	Remark        string
	Tag           string
	Listen        string
	Port          int
	PanelListener string
	Transports    transportBits
}

func inboundLabel(remark, tag string, id int) string {
	name := remark
	if name == "" {
		name = tag
	}
	switch {
	case name == "":
		return fmt.Sprintf("#%d", id)
	case id > 0:
		return fmt.Sprintf("'%s' (#%d)", name, id)
	}
	return fmt.Sprintf("'%s'", name)
}

func listenLabel(listen string) string {
	if isAnyListen(listen) {
		return "*"
	}
	return listen
}

func (d *portConflictDetail) String() string {
	id := d.InboundID
	if d.ForwardID > 0 {
		id = d.ForwardID
	}
	name := inboundLabel(d.Remark, d.Tag, id)
	listen := listenLabel(d.Listen)
	if d.PanelListener != "" {
		return fmt.Sprintf("port %d (%s) already used by this panel's own %s on %s",
			d.Port, transportTagSuffix(d.Transports), d.PanelListener, listen)
	}
	if d.ForwardID > 0 {
		return fmt.Sprintf("port %d (%s) already used by forward %s on %s",
			d.Port, transportTagSuffix(d.Transports), name, listen)
	}
	return fmt.Sprintf("port %d (%s) already used by inbound %s on %s",
		d.Port, transportTagSuffix(d.Transports), name, listen)
}

func forwardNetworkBits(network string) transportBits {
	var bits transportBits
	for part := range strings.SplitSeq(strings.ToLower(strings.TrimSpace(network)), ",") {
		switch strings.TrimSpace(part) {
		case "tcp":
			bits |= transportTCP
		case "udp":
			bits |= transportUDP
		}
	}
	if bits == 0 {
		bits = transportTCP | transportUDP
	}
	return bits
}

func effectiveConflictNodeID(nodeID *int) int {
	if isLocalInboundNode(nodeID) {
		return database.LocalNodeID()
	}
	return *nodeID
}

// defaultXrayAPIPort is the loopback port of the internal Xray API inbound
// (tag "api") seeded into the config template. Used as a fallback when the
// template can't be parsed.
const defaultXrayAPIPort = 62789

// reservedAPIPort returns the port of the internal Xray API inbound declared
// in the config template, falling back to defaultXrayAPIPort.
func reservedAPIPort() int {
	tmpl, err := (&SettingService{}).GetXrayConfigTemplate()
	if err != nil || tmpl == "" {
		return defaultXrayAPIPort
	}
	var parsed struct {
		Inbounds []struct {
			Port int    `json:"port"`
			Tag  string `json:"tag"`
		} `json:"inbounds"`
	}
	if json.Unmarshal([]byte(tmpl), &parsed) != nil {
		return defaultXrayAPIPort
	}
	for _, in := range parsed.Inbounds {
		if in.Tag == "api" && in.Port > 0 {
			return in.Port
		}
	}
	return defaultXrayAPIPort
}

func (s *InboundService) checkPortConflict(inbound *model.Inbound, ignoreId int) (*portConflictDetail, error) {
	newBits := inboundTransports(inbound.Protocol, inbound.StreamSettings, inbound.Settings)

	// The internal Xray API inbound (tag "api", loopback TCP) isn't a DB row,
	// so a local user inbound reusing its port would leave Xray binding the
	// port twice (#5304). Nodes run their own Xray, so this only applies to
	// the local panel.
	if isLocalInboundNode(inbound.NodeID) && inbound.Port == reservedAPIPort() &&
		newBits&transportTCP != 0 && bindAddrOverlaps(loopbackBind, inboundBindAddr(inbound)) {
		return &portConflictDetail{
			Tag:        "api",
			Listen:     "127.0.0.1",
			Port:       inbound.Port,
			Transports: transportTCP,
		}, nil
	}

	listeners, err := livePanelListeners()
	if err != nil {
		return nil, err
	}
	if held := panelListenerClaiming(listeners, inbound); held != nil {
		return held.conflict(), nil
	}

	db := database.GetDB()

	var candidates []*model.Inbound
	q := db.Model(model.Inbound{}).Where("port = ?", inbound.Port)
	if ignoreId > 0 {
		q = q.Where("id != ?", ignoreId)
	}
	if err := q.Find(&candidates).Error; err != nil {
		return nil, err
	}

	for _, c := range candidates {
		if !sameNode(c.NodeID, inbound.NodeID) {
			continue
		}
		if !bindAddrOverlaps(inboundBindAddr(c), inboundBindAddr(inbound)) {
			continue
		}
		existingBits := inboundTransports(c.Protocol, c.StreamSettings, c.Settings)
		shared := existingBits & newBits
		if shared == 0 {
			continue
		}
		return &portConflictDetail{
			InboundID:  c.Id,
			Remark:     c.Remark,
			Tag:        c.Tag,
			Listen:     c.Listen,
			Port:       c.Port,
			Transports: shared,
		}, nil
	}

	targetNodeID := effectiveConflictNodeID(inbound.NodeID)
	if targetNodeID > 0 {
		var forwards []model.Forward
		if err := db.Model(&model.Forward{}).
			Where("relay_node_id = ? AND listen_port = ?", targetNodeID, inbound.Port).
			Find(&forwards).Error; err != nil {
			return nil, err
		}
		for _, fwd := range forwards {
			if !bindAddrOverlaps(bindAddr{listen: "0.0.0.0"}, inboundBindAddr(inbound)) {
				continue
			}
			shared := forwardNetworkBits(fwd.Network) & newBits
			if shared == 0 {
				continue
			}
			return &portConflictDetail{
				ForwardID:  fwd.Id,
				Remark:     fwd.Remark,
				Tag:        fwd.InboundTag(),
				Listen:     "0.0.0.0",
				Port:       fwd.ListenPort,
				Transports: shared,
			}, nil
		}
	}
	return nil, nil
}

func checkForwardPortConflict(relayNodeID int, listenPort int, network string, ignoreForwardID int) (*portConflictDetail, error) {
	newBits := forwardNetworkBits(network)
	localID := database.LocalNodeID()
	isLocal := localID > 0 && relayNodeID == localID
	fwdBind := bindAddr{listen: "0.0.0.0"}

	if isLocal && listenPort == reservedAPIPort() && newBits&transportTCP != 0 {
		return &portConflictDetail{
			Tag:        "api",
			Listen:     "127.0.0.1",
			Port:       listenPort,
			Transports: transportTCP,
		}, nil
	}

	if isLocal {
		listeners, err := livePanelListeners()
		if err != nil {
			return nil, err
		}
		nid := relayNodeID
		synth := &model.Inbound{
			NodeID:   &nid,
			Listen:   "0.0.0.0",
			Port:     listenPort,
			Protocol: model.Tunnel,
			Settings: fmt.Sprintf(`{"allowedNetwork":%q}`, network),
		}
		if held := panelListenerClaiming(listeners, synth); held != nil {
			return held.conflict(), nil
		}
	}

	db := database.GetDB()
	nidPtr := &relayNodeID

	var candidates []*model.Inbound
	if err := db.Model(&model.Inbound{}).Where("port = ?", listenPort).Find(&candidates).Error; err != nil {
		return nil, err
	}
	for _, c := range candidates {
		if !sameNode(c.NodeID, nidPtr) {
			continue
		}
		if !bindAddrOverlaps(inboundBindAddr(c), fwdBind) {
			continue
		}
		existingBits := inboundTransports(c.Protocol, c.StreamSettings, c.Settings)
		shared := existingBits & newBits
		if shared == 0 {
			continue
		}
		return &portConflictDetail{
			InboundID:  c.Id,
			Remark:     c.Remark,
			Tag:        c.Tag,
			Listen:     c.Listen,
			Port:       c.Port,
			Transports: shared,
		}, nil
	}

	var forwards []model.Forward
	fq := db.Model(&model.Forward{}).Where("relay_node_id = ? AND listen_port = ?", relayNodeID, listenPort)
	if ignoreForwardID > 0 {
		fq = fq.Where("id != ?", ignoreForwardID)
	}
	if err := fq.Find(&forwards).Error; err != nil {
		return nil, err
	}
	for _, fwd := range forwards {
		shared := forwardNetworkBits(fwd.Network) & newBits
		if shared == 0 {
			continue
		}
		return &portConflictDetail{
			ForwardID:  fwd.Id,
			Remark:     fwd.Remark,
			Tag:        fwd.InboundTag(),
			Listen:     "0.0.0.0",
			Port:       fwd.ListenPort,
			Transports: shared,
		}, nil
	}
	return nil, nil
}

func allocateForwardListenPort(relayNodeID int, network string) (int, error) {
	for port := 30000; port <= 49999; port++ {
		conflict, err := checkForwardPortConflict(relayNodeID, port, network, 0)
		if err != nil {
			return 0, err
		}
		if conflict == nil {
			return port, nil
		}
	}
	return 0, common.NewError("当前中转节点在 30000–49999 范围内无空闲端口，请手动指定监听端口")
}

func sameNode(a, b *int) bool {
	if isLocalInboundNode(a) && isLocalInboundNode(b) {
		return true
	}
	if isLocalInboundNode(a) || isLocalInboundNode(b) {
		return false
	}
	return *a == *b
}

func baseInboundTag(port int) string {
	return fmt.Sprintf("in-%v", port)
}

func transportTagSuffix(b transportBits) string {
	switch b {
	case transportTCP:
		return "tcp"
	case transportUDP:
		return "udp"
	case transportTCP | transportUDP:
		return "tcpudp"
	}
	return "any"
}

func nodeTagPrefix(nodeID *int) string {
	if isLocalInboundNode(nodeID) {
		return ""
	}
	return fmt.Sprintf("n%d-", *nodeID)
}

func composeInboundTag(port int, nodeID *int, bits transportBits) string {
	return nodeTagPrefix(nodeID) + baseInboundTag(port) + "-" + transportTagSuffix(bits)
}

func isAutoGeneratedTag(tag string, port int, nodeID *int, bits transportBits) bool {
	base := composeInboundTag(port, nodeID, bits)
	if tag == base {
		return true
	}
	suffix, ok := strings.CutPrefix(tag, base+"-")
	if !ok || suffix == "" {
		return false
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (s *InboundService) generateInboundTag(inbound *model.Inbound, ignoreId int) (string, error) {
	bits := inboundTransports(inbound.Protocol, inbound.StreamSettings, inbound.Settings)
	candidate := composeInboundTag(inbound.Port, inbound.NodeID, bits)
	exists, err := s.tagExists(candidate, ignoreId)
	if err != nil {
		return "", err
	}
	if !exists {
		return candidate, nil
	}

	for i := 2; i < 100; i++ {
		c := fmt.Sprintf("%s-%d", candidate, i)
		exists, err = s.tagExists(c, ignoreId)
		if err != nil {
			return "", err
		}
		if !exists {
			return c, nil
		}
	}
	return "", common.NewError("could not pick a unique inbound tag for port:", inbound.Port)
}

func (s *InboundService) resolveInboundTag(inbound *model.Inbound, ignoreId int) (string, error) {
	if inbound.Tag != "" {
		taken, err := s.tagExists(inbound.Tag, ignoreId)
		if err != nil {
			return "", err
		}
		if !taken {
			return inbound.Tag, nil
		}
	}
	return s.generateInboundTag(inbound, ignoreId)
}

func (s *InboundService) tagExists(tag string, ignoreId int) (bool, error) {
	db := database.GetDB()
	q := db.Model(model.Inbound{}).Where("tag = ?", tag)
	if ignoreId > 0 {
		q = q.Where("id != ?", ignoreId)
	}
	var count int64
	if err := q.Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}
