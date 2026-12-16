package service

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/util/common"
)

type ParsedExternalURI struct {
	Protocol string
	Host     string
	Port     int
	Remark   string
}

func decodeFlexibleBase64(s string) ([]byte, bool) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil, false
	}
	encodings := []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	}
	for _, enc := range encodings {
		if out, err := enc.DecodeString(trimmed); err == nil {
			return out, true
		}
	}
	padded := trimmed
	if rem := len(padded) % 4; rem != 0 {
		padded += strings.Repeat("=", 4-rem)
	}
	if out, err := base64.StdEncoding.DecodeString(padded); err == nil {
		return out, true
	}
	if out, err := base64.URLEncoding.DecodeString(padded); err == nil {
		return out, true
	}
	return nil, false
}

func splitHostPortStrict(hostPort string) (string, int, error) {
	h, pStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		return "", 0, common.NewError("外部代理链接缺少有效的地址与端口")
	}
	h = strings.TrimSpace(h)
	if h == "" {
		return "", 0, common.NewError("外部代理链接服务器地址不能为空")
	}
	port, pErr := strconv.Atoi(strings.TrimSpace(pStr))
	if pErr != nil || port < 1 || port > 65535 {
		return "", 0, common.NewError("外部代理链接端口必须在 1–65535 之间")
	}
	return h, port, nil
}

func ParseExternalProxyURI(raw string) (*ParsedExternalURI, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, common.NewError("外部代理链接不能为空")
	}
	if strings.ContainsAny(trimmed, "\r\n") {
		return nil, common.NewError("外部代理链接只能填写单条分享链接")
	}
	schemeIdx := strings.Index(trimmed, "://")
	if schemeIdx <= 0 {
		return nil, common.NewError("外部代理链接格式无效，需以 ss:// 或 vless:// 等协议开头")
	}
	scheme := strings.ToLower(trimmed[:schemeIdx])
	rest := trimmed[schemeIdx+3:]

	if scheme == "vmess" {
		body := rest
		if hashIdx := strings.IndexByte(body, '#'); hashIdx >= 0 {
			body = body[:hashIdx]
		}
		decoded, ok := decodeFlexibleBase64(body)
		if !ok {
			return nil, common.NewError("VMess 链接 Base64 解码失败")
		}
		var payload map[string]any
		if err := json.Unmarshal(decoded, &payload); err != nil {
			return nil, common.NewError("VMess 链接 JSON 解析失败")
		}
		idVal := strings.TrimSpace(subString(payload, "id", ""))
		if idVal == "" {
			return nil, common.NewError("VMess 链接缺少 UUID (id)")
		}
		host := strings.TrimSpace(subString(payload, "add", ""))
		if host == "" {
			return nil, common.NewError("VMess 链接缺少服务器地址 (add)")
		}
		port, okPort := subInt(payload["port"])
		if !okPort || port < 1 || port > 65535 {
			return nil, common.NewError("VMess 链接端口无效")
		}
		remark := strings.TrimSpace(subString(payload, "ps", ""))
		return &ParsedExternalURI{
			Protocol: "vmess",
			Host:     host,
			Port:     port,
			Remark:   remark,
		}, nil
	}

	protocol := ""
	switch scheme {
	case "vless":
		protocol = "vless"
	case "ss":
		protocol = "shadowsocks"
	case "trojan":
		protocol = "trojan"
	case "hysteria2", "hy2":
		protocol = "hysteria"
	case "socks":
		protocol = "socks"
	default:
		return nil, common.NewError("暂不支持该外部代理协议: ", scheme)
	}

	remark := ""
	beforeHash := rest
	if hashIdx := strings.IndexByte(rest, '#'); hashIdx >= 0 {
		beforeHash = rest[:hashIdx]
		if unescaped, uErr := url.PathUnescape(rest[hashIdx+1:]); uErr == nil {
			remark = strings.TrimSpace(unescaped)
		} else {
			remark = strings.TrimSpace(rest[hashIdx+1:])
		}
	}

	beforeQuery := beforeHash
	if qIdx := strings.IndexByte(beforeHash, '?'); qIdx >= 0 {
		beforeQuery = beforeHash[:qIdx]
	}

	authority := beforeQuery
	if slashIdx := strings.IndexByte(beforeQuery, '/'); slashIdx >= 0 {
		authority = beforeQuery[:slashIdx]
	}

	atIdx := strings.LastIndexByte(authority, '@')
	if atIdx < 0 {
		if scheme != "ss" {
			return nil, common.NewError("外部代理链接缺少凭据与服务器分隔符 @")
		}
		decoded, ok := decodeFlexibleBase64(authority)
		if !ok {
			return nil, common.NewError("Shadowsocks 链接解码失败")
		}
		decodedStr := strings.TrimSpace(string(decoded))
		innerAt := strings.LastIndexByte(decodedStr, '@')
		if innerAt <= 0 {
			return nil, common.NewError("Shadowsocks 链接缺少 method:password@host:port 结构")
		}
		creds := decodedStr[:innerAt]
		if !strings.Contains(creds, ":") {
			return nil, common.NewError("Shadowsocks 链接缺少加密方式与密码")
		}
		host, port, err := splitHostPortStrict(decodedStr[innerAt+1:])
		if err != nil {
			return nil, err
		}
		return &ParsedExternalURI{
			Protocol: protocol,
			Host:     host,
			Port:     port,
			Remark:   remark,
		}, nil
	}

	userinfo := authority[:atIdx]
	if strings.TrimSpace(userinfo) == "" && scheme != "socks" {
		return nil, common.NewError("外部代理链接缺少认证凭据")
	}
	host, port, err := splitHostPortStrict(authority[atIdx+1:])
	if err != nil {
		return nil, err
	}
	return &ParsedExternalURI{
		Protocol: protocol,
		Host:     host,
		Port:     port,
		Remark:   remark,
	}, nil
}

func RewriteExternalProxyURI(raw string, newAddress string, newPort int, newRemark string) (string, error) {
	cleanAddr := strings.TrimSpace(newAddress)
	if strings.HasPrefix(cleanAddr, "[") && strings.HasSuffix(cleanAddr, "]") {
		cleanAddr = cleanAddr[1 : len(cleanAddr)-1]
	}
	if cleanAddr == "" || newPort < 1 || newPort > 65535 {
		return "", common.NewError("替换入口地址或端口无效")
	}
	if _, err := ParseExternalProxyURI(raw); err != nil {
		return "", err
	}

	trimmed := strings.TrimSpace(raw)
	schemeIdx := strings.Index(trimmed, "://")
	schemeLower := strings.ToLower(trimmed[:schemeIdx])
	schemeOrig := trimmed[:schemeIdx]
	rest := trimmed[schemeIdx+3:]

	if schemeLower == "vmess" {
		body := rest
		if hashIdx := strings.IndexByte(body, '#'); hashIdx >= 0 {
			body = body[:hashIdx]
		}
		decoded, _ := decodeFlexibleBase64(body)
		var payload map[string]any
		if err := json.Unmarshal(decoded, &payload); err != nil {
			return "", err
		}
		payload["add"] = cleanAddr
		payload["port"] = newPort
		if strings.TrimSpace(newRemark) != "" {
			payload["ps"] = strings.TrimSpace(newRemark)
		}
		encodedJSON, err := json.Marshal(payload)
		if err != nil {
			return "", err
		}
		return "vmess://" + base64.StdEncoding.EncodeToString(encodedJSON), nil
	}

	beforeHash := rest
	origFragment := ""
	hasOrigHash := false
	if hashIdx := strings.IndexByte(rest, '#'); hashIdx >= 0 {
		beforeHash = rest[:hashIdx]
		origFragment = rest[hashIdx+1:]
		hasOrigHash = true
	}

	beforeQuery := beforeHash
	rawQueryWithQ := ""
	if qIdx := strings.IndexByte(beforeHash, '?'); qIdx >= 0 {
		beforeQuery = beforeHash[:qIdx]
		rawQueryWithQ = beforeHash[qIdx:]
	}

	authority := beforeQuery
	pathPart := ""
	if slashIdx := strings.IndexByte(beforeQuery, '/'); slashIdx >= 0 {
		authority = beforeQuery[:slashIdx]
		pathPart = beforeQuery[slashIdx:]
	}

	formattedHostPort := formatSubURLHost(cleanAddr) + ":" + strconv.Itoa(newPort)

	var rebuiltAuthority string
	atIdx := strings.LastIndexByte(authority, '@')
	if atIdx < 0 && schemeLower == "ss" {
		decoded, _ := decodeFlexibleBase64(authority)
		decodedStr := strings.TrimSpace(string(decoded))
		innerAt := strings.LastIndexByte(decodedStr, '@')
		creds := decodedStr[:innerAt]
		encodedCreds := base64.RawURLEncoding.EncodeToString([]byte(creds))
		rebuiltAuthority = encodedCreds + "@" + formattedHostPort
	} else {
		rawUserinfo := authority[:atIdx]
		rebuiltAuthority = rawUserinfo + "@" + formattedHostPort
	}

	var b strings.Builder
	b.WriteString(schemeOrig)
	b.WriteString("://")
	b.WriteString(rebuiltAuthority)
	b.WriteString(pathPart)
	b.WriteString(rawQueryWithQ)
	if strings.TrimSpace(newRemark) != "" {
		b.WriteByte('#')
		b.WriteString(encodeURIComponentStrict(strings.TrimSpace(newRemark)))
	} else if hasOrigHash && origFragment != "" {
		b.WriteByte('#')
		b.WriteString(origFragment)
	}
	return b.String(), nil
}
