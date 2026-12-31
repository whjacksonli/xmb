package service

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

var (
	subHostnameRegex = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)
	subUUIDRegex     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	subHex64Regex    = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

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

func buildRelaySubLinkForInbound(ib *model.Inbound, client model.Client, relayHost string, relayPort int, remark string) string {
	return buildRelaySubLinkForInboundWithXhttp(ib, client, relayHost, relayPort, remark, nil)
}

func buildRelaySubLinkForInboundWithXhttp(
	ib *model.Inbound,
	client model.Client,
	relayHost string,
	relayPort int,
	remark string,
	xhttpCfg *model.ForwardXhttpSubConfig,
) string {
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
	model.NormalizeXhttpExtra(stream)
	effHost := relayHost
	effPort := relayPort
	if xhttpCfg != nil && xhttpCfg.Enabled {
		stream, effHost, effPort = buildForwardXhttpStreamOverride(stream, xhttpCfg, relayHost, relayPort)
		client.Flow = ""
	}
	return buildSingleProtocolSubLink(ib, settings, stream, client, effHost, effPort, "same", remark, nil)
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
	model.NormalizeXhttpExtra(stream)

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
		extra["downloadSettings"] = normalizeSubDownloadSettings(dl, xhttp)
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
