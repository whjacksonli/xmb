package service

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
)

func splitCleanCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func validateRealityShortIdValue(raw string, label string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 16 || len(trimmed)%2 != 0 {
		return "", common.NewError(label, " 必须为偶数位十六进制字符串（最多 16 个字符）")
	}
	if _, err := hex.DecodeString(trimmed); err != nil {
		return "", common.NewError(label, " 必须为偶数位十六进制字符串（最多 16 个字符）")
	}
	return strings.ToLower(trimmed), nil
}

func validateRealityPubKeyValue(raw string, label string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	decoded, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil || len(decoded) != 32 {
		return "", common.NewError(label, " 需填写有效的 32 字节 Base64URL 公钥（43 字符）")
	}
	return trimmed, nil
}

func normalizeAndValidateForwardXhttpSubConfig(in *model.ForwardXhttpSubConfig) (string, *model.ForwardXhttpSubConfig, error) {
	if in == nil || !in.Enabled {
		return "", nil, nil
	}

	dlAddr, err := normalizeForwardTargetHost(in.DownlinkAddress)
	if err != nil {
		return "", nil, common.NewError("XHTTP 下行连接地址无效: ", err.Error())
	}
	if in.DownlinkPort < 1 || in.DownlinkPort > 65535 {
		return "", nil, common.NewError("XHTTP 下行端口必须在 1–65535 之间")
	}

	dlSec := strings.ToLower(strings.TrimSpace(in.DownlinkSecurity))
	if dlSec == "" {
		dlSec = "reality"
	}
	switch dlSec {
	case "reality", "tls", "none":
	default:
		return "", nil, common.NewError("XHTTP 下行安全模式仅支持 reality、tls 或 none")
	}

	dlPubKey := ""
	dlShortID := ""
	dlFp := strings.ToLower(strings.TrimSpace(in.DownlinkFingerprint))
	switch dlSec {
	case "reality":
		dlPubKey, err = validateRealityPubKeyValue(in.DownlinkPublicKey, "XHTTP 下行 REALITY 公钥")
		if err != nil {
			return "", nil, err
		}
		dlShortID, err = validateRealityShortIdValue(in.DownlinkShortId, "XHTTP 下行 REALITY ShortId")
		if err != nil {
			return "", nil, err
		}
		if dlFp == "" {
			dlFp = "chrome"
		}
		if err := checkXhttpDownloadFingerprint(map[string]any{"fingerprint": dlFp}, "realitySettings", false); err != nil {
			return "", nil, common.NewError("XHTTP 下行 REALITY 指纹无效")
		}
	case "tls":
		if dlFp != "" {
			if err := checkXhttpDownloadFingerprint(map[string]any{"fingerprint": dlFp}, "tlsSettings", true); err != nil {
				return "", nil, common.NewError("XHTTP 下行 TLS 指纹无效")
			}
		}
	}

	upAddr := ""
	if strings.TrimSpace(in.UplinkAddress) != "" {
		upAddr, err = normalizeForwardTargetHost(in.UplinkAddress)
		if err != nil {
			return "", nil, common.NewError("XHTTP 上行覆盖地址无效: ", err.Error())
		}
	}
	upPort := 0
	if in.UplinkPort != 0 {
		if in.UplinkPort < 1 || in.UplinkPort > 65535 {
			return "", nil, common.NewError("XHTTP 上行覆盖端口必须在 1–65535 之间")
		}
		upPort = in.UplinkPort
	}

	upMode := strings.ToLower(strings.TrimSpace(in.UplinkMode))
	switch upMode {
	case "", "auto", "packet-up", "stream-up":
	case "stream-one":
		return "", nil, common.NewError("XHTTP 上下行分离不支持 stream-one 模式，请选择 stream-up、packet-up 或 auto")
	default:
		return "", nil, common.NewError("XHTTP 上行传输模式无效")
	}

	upSec := strings.ToLower(strings.TrimSpace(in.UplinkSecurity))
	switch upSec {
	case "", "reality", "tls", "none":
	default:
		return "", nil, common.NewError("XHTTP 上行安全模式仅支持留空继承、reality、tls 或 none")
	}

	upPubKey := ""
	if strings.TrimSpace(in.UplinkPublicKey) != "" {
		upPubKey, err = validateRealityPubKeyValue(in.UplinkPublicKey, "XHTTP 上行 REALITY 公钥")
		if err != nil {
			return "", nil, err
		}
	}
	upShortID := ""
	if strings.TrimSpace(in.UplinkShortId) != "" {
		upShortID, err = validateRealityShortIdValue(in.UplinkShortId, "XHTTP 上行 REALITY ShortId")
		if err != nil {
			return "", nil, err
		}
	}
	upFp := strings.ToLower(strings.TrimSpace(in.UplinkFingerprint))
	if upFp != "" {
		allowUnsafe := upSec == "tls"
		if err := checkXhttpDownloadFingerprint(map[string]any{"fingerprint": upFp}, "uplink", allowUnsafe); err != nil {
			return "", nil, common.NewError("XHTTP 上行浏览器指纹无效")
		}
	}

	dlSpider := strings.TrimSpace(in.DownlinkSpiderX)
	if dlSpider != "" && !strings.HasPrefix(dlSpider, "/") {
		return "", nil, common.NewError("XHTTP 下行 SpiderX 必须以 / 开头")
	}
	upSpider := strings.TrimSpace(in.UplinkSpiderX)
	if upSpider != "" && !strings.HasPrefix(upSpider, "/") {
		return "", nil, common.NewError("XHTTP 上行 SpiderX 必须以 / 开头")
	}

	clean := &model.ForwardXhttpSubConfig{
		Enabled:               true,
		UplinkAddress:         upAddr,
		UplinkPort:            upPort,
		UplinkMode:            upMode,
		UplinkPath:            strings.TrimSpace(in.UplinkPath),
		UplinkHost:            strings.TrimSpace(in.UplinkHost),
		UplinkXPaddingBytes:   strings.TrimSpace(in.UplinkXPaddingBytes),
		UplinkSecurity:        upSec,
		UplinkSNI:             strings.TrimSpace(in.UplinkSNI),
		UplinkFingerprint:     upFp,
		UplinkAlpn:            strings.Join(splitCleanCSV(in.UplinkAlpn), ","),
		UplinkPublicKey:       upPubKey,
		UplinkShortId:         upShortID,
		UplinkSpiderX:         upSpider,
		DownlinkAddress:       dlAddr,
		DownlinkPort:          in.DownlinkPort,
		DownlinkPath:          strings.TrimSpace(in.DownlinkPath),
		DownlinkHost:          strings.TrimSpace(in.DownlinkHost),
		DownlinkXPaddingBytes: strings.TrimSpace(in.DownlinkXPaddingBytes),
		DownlinkSecurity:      dlSec,
		DownlinkSNI:           strings.TrimSpace(in.DownlinkSNI),
		DownlinkFingerprint:   dlFp,
		DownlinkAlpn:          strings.Join(splitCleanCSV(in.DownlinkAlpn), ","),
		DownlinkPublicKey:     dlPubKey,
		DownlinkShortId:       dlShortID,
		DownlinkSpiderX:       dlSpider,
	}

	encoded, err := json.Marshal(clean)
	if err != nil {
		return "", nil, err
	}
	return string(encoded), clean, nil
}

func resolveChainXhttpSubConfig(hops []model.Forward) *model.ForwardXhttpSubConfig {
	for i := range hops {
		cfg := hops[i].ParsedXhttpSubConfig()
		if cfg == nil || !cfg.Enabled {
			continue
		}
		cloned := *cfg
		if i > 0 {
			cloned.UplinkAddress = ""
			cloned.UplinkPort = 0
		}
		return &cloned
	}
	return nil
}

func buildForwardDownloadSettingsMap(cfg *model.ForwardXhttpSubConfig, uplinkXhttp map[string]any) map[string]any {
	dlPath := strings.TrimSpace(cfg.DownlinkPath)
	if dlPath == "" {
		dlPath = subString(uplinkXhttp, "path", "/")
	}
	if dlPath == "" {
		dlPath = "/"
	}
	dlPadding := strings.TrimSpace(cfg.DownlinkXPaddingBytes)
	if dlPadding == "" {
		dlPadding = strings.TrimSpace(subString(uplinkXhttp, "xPaddingBytes", ""))
	}
	dlXh := map[string]any{
		"path": dlPath,
	}
	if h := strings.TrimSpace(cfg.DownlinkHost); h != "" {
		dlXh["host"] = h
	}
	if dlPadding != "" {
		dlXh["xPaddingBytes"] = dlPadding
	}
	dlMap := map[string]any{
		"address":       cfg.DownlinkAddress,
		"port":          cfg.DownlinkPort,
		"network":       "xhttp",
		"security":      cfg.DownlinkSecurity,
		"xhttpSettings": dlXh,
	}
	switch cfg.DownlinkSecurity {
	case "reality":
		rl := map[string]any{
			"serverName":  cfg.DownlinkSNI,
			"fingerprint": subFirstNonEmpty(cfg.DownlinkFingerprint, "chrome"),
			"publicKey":   cfg.DownlinkPublicKey,
			"shortId":     cfg.DownlinkShortId,
		}
		if spx := strings.TrimSpace(cfg.DownlinkSpiderX); spx != "" {
			rl["spiderX"] = spx
		}
		dlMap["realitySettings"] = rl
	case "tls":
		tlsObj := map[string]any{
			"serverName": cfg.DownlinkSNI,
		}
		if cfg.DownlinkFingerprint != "" {
			tlsObj["fingerprint"] = cfg.DownlinkFingerprint
		}
		if alpn := splitCleanCSV(cfg.DownlinkAlpn); len(alpn) > 0 {
			tlsObj["alpn"] = alpn
		}
		dlMap["tlsSettings"] = tlsObj
	}
	return dlMap
}

func cloneShallowMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return maps.Clone(m)
}

func buildForwardXhttpStreamOverride(
	baseStream map[string]any,
	cfg *model.ForwardXhttpSubConfig,
	defaultHost string,
	defaultPort int,
) (map[string]any, string, int) {
	stream := cloneShallowMap(baseStream)
	model.NormalizeXhttpExtra(stream)
	stream["network"] = "xhttp"

	effHost := defaultHost
	if strings.TrimSpace(cfg.UplinkAddress) != "" {
		effHost = strings.TrimSpace(cfg.UplinkAddress)
	}
	effPort := defaultPort
	if cfg.UplinkPort > 0 {
		effPort = cfg.UplinkPort
	}

	xh := cloneShallowMap(subMap(stream["xhttpSettings"]))
	curMode := subString(xh, "mode", "")
	if cfg.UplinkMode != "" {
		xh["mode"] = cfg.UplinkMode
	} else if curMode == "" || curMode == "stream-one" {
		xh["mode"] = "stream-up"
	}
	if cfg.UplinkPath != "" {
		xh["path"] = cfg.UplinkPath
	} else if subString(xh, "path", "") == "" {
		xh["path"] = "/"
	}
	if cfg.UplinkHost != "" {
		xh["host"] = cfg.UplinkHost
	}
	if cfg.UplinkXPaddingBytes != "" {
		xh["xPaddingBytes"] = cfg.UplinkXPaddingBytes
	}

	upSec := subString(stream, "security", "none")
	if cfg.UplinkSecurity != "" {
		upSec = cfg.UplinkSecurity
		stream["security"] = upSec
	}
	switch upSec {
	case "reality":
		rl := cloneShallowMap(subMap(stream["realitySettings"]))
		rInner := cloneShallowMap(subMap(rl["settings"]))
		if cfg.UplinkPublicKey != "" {
			rInner["publicKey"] = cfg.UplinkPublicKey
			rl["publicKey"] = cfg.UplinkPublicKey
		}
		if cfg.UplinkFingerprint != "" {
			rInner["fingerprint"] = cfg.UplinkFingerprint
			rl["fingerprint"] = cfg.UplinkFingerprint
		}
		if cfg.UplinkSNI != "" {
			rInner["serverName"] = cfg.UplinkSNI
			rl["serverNames"] = []string{cfg.UplinkSNI}
		}
		if cfg.UplinkShortId != "" {
			rl["shortIds"] = []string{cfg.UplinkShortId}
		}
		if cfg.UplinkSpiderX != "" {
			rInner["spiderX"] = cfg.UplinkSpiderX
			rl["spiderX"] = cfg.UplinkSpiderX
		}
		rl["settings"] = rInner
		stream["realitySettings"] = rl
	case "tls":
		tlsMap := cloneShallowMap(subMap(stream["tlsSettings"]))
		tlsInner := cloneShallowMap(subMap(tlsMap["settings"]))
		if cfg.UplinkSNI != "" {
			tlsMap["serverName"] = cfg.UplinkSNI
		}
		if cfg.UplinkFingerprint != "" {
			tlsInner["fingerprint"] = cfg.UplinkFingerprint
			tlsMap["fingerprint"] = cfg.UplinkFingerprint
		}
		if alpn := splitCleanCSV(cfg.UplinkAlpn); len(alpn) > 0 {
			tlsMap["alpn"] = alpn
		}
		tlsMap["settings"] = tlsInner
		stream["tlsSettings"] = tlsMap
	}

	xh["downloadSettings"] = buildForwardDownloadSettingsMap(cfg, xh)
	stream["xhttpSettings"] = xh
	return stream, effHost, effPort
}

func RewriteExternalProxyURIWithXhttp(
	raw string,
	newAddress string,
	newPort int,
	newRemark string,
	cfg *model.ForwardXhttpSubConfig,
) (string, error) {
	effAddr := newAddress
	effPort := newPort
	if cfg != nil && cfg.Enabled {
		if strings.TrimSpace(cfg.UplinkAddress) != "" {
			effAddr = strings.TrimSpace(cfg.UplinkAddress)
		}
		if cfg.UplinkPort > 0 {
			effPort = cfg.UplinkPort
		}
	}
	rewritten, err := RewriteExternalProxyURI(raw, effAddr, effPort, newRemark)
	if err != nil || cfg == nil || !cfg.Enabled {
		return rewritten, err
	}

	schemeIdx := strings.Index(rewritten, "://")
	if schemeIdx <= 0 {
		return rewritten, nil
	}
	scheme := strings.ToLower(rewritten[:schemeIdx])
	if scheme != "vless" && scheme != "trojan" {
		return rewritten, nil
	}

	rest := rewritten[schemeIdx+3:]
	fragment := ""
	hasFrag := false
	if hashIdx := strings.IndexByte(rest, '#'); hashIdx >= 0 {
		fragment = rest[hashIdx+1:]
		rest = rest[:hashIdx]
		hasFrag = true
	}

	head := rest
	rawQuery := ""
	if qIdx := strings.IndexByte(rest, '?'); qIdx >= 0 {
		head = rest[:qIdx]
		rawQuery = rest[qIdx+1:]
	}
	params, err := url.ParseQuery(rawQuery)
	if err != nil {
		return rewritten, nil
	}

	params.Set("type", "xhttp")
	params.Del("flow")

	extraObj := map[string]any{}
	if rawExtra := params.Get("extra"); rawExtra != "" {
		_ = json.Unmarshal([]byte(rawExtra), &extraObj)
		if extraObj == nil {
			extraObj = map[string]any{}
		}
	}

	curMode := params.Get("mode")
	if cfg.UplinkMode != "" {
		curMode = cfg.UplinkMode
	} else if curMode == "" || curMode == "stream-one" {
		curMode = "stream-up"
	}
	params.Set("mode", curMode)
	extraObj["mode"] = curMode

	curPath := params.Get("path")
	if cfg.UplinkPath != "" {
		curPath = cfg.UplinkPath
	} else if curPath == "" {
		curPath = "/"
	}
	params.Set("path", curPath)

	if cfg.UplinkHost != "" {
		params.Set("host", cfg.UplinkHost)
	}

	curPad := subFirstNonEmpty(cfg.UplinkXPaddingBytes, params.Get("x_padding_bytes"), subString(extraObj, "xPaddingBytes", ""))
	if curPad != "" {
		params.Set("x_padding_bytes", curPad)
		extraObj["xPaddingBytes"] = curPad
	}

	upSec := params.Get("security")
	if cfg.UplinkSecurity != "" {
		upSec = cfg.UplinkSecurity
		params.Set("security", upSec)
		if upSec != "reality" {
			params.Del("pbk")
			params.Del("sid")
			params.Del("spx")
			params.Del("pqv")
		}
		if upSec != "tls" {
			params.Del("alpn")
			params.Del("pcs")
			params.Del("vcn")
			params.Del("ech")
		}
		if upSec == "none" {
			params.Del("sni")
			params.Del("fp")
		}
	}
	switch upSec {
	case "reality":
		if cfg.UplinkPublicKey != "" {
			params.Set("pbk", cfg.UplinkPublicKey)
		}
		if cfg.UplinkSNI != "" {
			params.Set("sni", cfg.UplinkSNI)
		}
		if cfg.UplinkShortId != "" {
			params.Set("sid", cfg.UplinkShortId)
		}
		if cfg.UplinkFingerprint != "" {
			params.Set("fp", cfg.UplinkFingerprint)
		}
		if cfg.UplinkSpiderX != "" {
			params.Set("spx", cfg.UplinkSpiderX)
		}
	case "tls":
		if cfg.UplinkSNI != "" {
			params.Set("sni", cfg.UplinkSNI)
		}
		if cfg.UplinkFingerprint != "" {
			params.Set("fp", cfg.UplinkFingerprint)
		}
		if cfg.UplinkAlpn != "" {
			params.Set("alpn", cfg.UplinkAlpn)
		}
	}

	synthUplinkXh := map[string]any{
		"path":          curPath,
		"xPaddingBytes": curPad,
	}
	extraObj["downloadSettings"] = buildForwardDownloadSettingsMap(cfg, synthUplinkXh)
	if extraBytes, mErr := json.Marshal(extraObj); mErr == nil {
		params.Set("extra", string(extraBytes))
	}

	var b strings.Builder
	b.WriteString(rewritten[:schemeIdx])
	b.WriteString("://")
	b.WriteString(head)
	if q := params.Encode(); q != "" {
		b.WriteByte('?')
		b.WriteString(q)
	}
	if hasFrag && fragment != "" {
		b.WriteByte('#')
		b.WriteString(fragment)
	}
	return b.String(), nil
}

func normalizeSubDownloadSettings(dl map[string]any, parentXhttp map[string]any) map[string]any {
	if len(dl) == 0 {
		return dl
	}
	out := cloneShallowMap(dl)
	parentPad := strings.TrimSpace(subString(parentXhttp, "xPaddingBytes", ""))
	if xh := subMap(out["xhttpSettings"]); xh != nil {
		xhCopy := cloneShallowMap(xh)
		if strings.TrimSpace(subString(xhCopy, "xPaddingBytes", "")) == "" && parentPad != "" {
			xhCopy["xPaddingBytes"] = parentPad
		}
		out["xhttpSettings"] = xhCopy
	}
	if rl := subMap(out["realitySettings"]); rl != nil {
		rlCopy := cloneShallowMap(rl)
		pub := subFirstNonEmpty(subString(rlCopy, "publicKey", ""), subString(rlCopy, "password", ""))
		if pub != "" {
			rlCopy["publicKey"] = pub
		}
		out["realitySettings"] = rlCopy
	}
	return out
}
