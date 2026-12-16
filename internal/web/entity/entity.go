package entity

import (
	"crypto/tls"
	"math"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/whjacksonli/xmb/v2/internal/util/common"
)

type Msg struct {
	Success bool   `json:"success"`
	Msg     string `json:"msg"`
	Obj     any    `json:"obj"`
}

type AllSetting struct {
	WebListen         string `json:"webListen" form:"webListen"`
	WebDomain         string `json:"webDomain" form:"webDomain"`
	WebPort           int    `json:"webPort" form:"webPort" validate:"gte=1,lte=65535"`
	WebCertFile       string `json:"webCertFile" form:"webCertFile"`
	WebKeyFile        string `json:"webKeyFile" form:"webKeyFile"`
	WebBasePath       string `json:"webBasePath" form:"webBasePath"`
	SessionMaxAge     int    `json:"sessionMaxAge" form:"sessionMaxAge" validate:"gte=1,lte=525600"`
	TrustedProxyCIDRs string `json:"trustedProxyCIDRs" form:"trustedProxyCIDRs"`
	PanelOutbound     string `json:"panelOutbound" form:"panelOutbound"`

	PageSize       int    `json:"pageSize" form:"pageSize" validate:"gte=0,lte=1000"`
	ExpireDiff     int    `json:"expireDiff" form:"expireDiff" validate:"gte=0"`
	TrafficDiff    int    `json:"trafficDiff" form:"trafficDiff" validate:"gte=0,lte=100"`
	RemarkTemplate string `json:"remarkTemplate" form:"remarkTemplate"`
	Datepicker     string `json:"datepicker" form:"datepicker"`

	TimeLocation    string `json:"timeLocation" form:"timeLocation"`
	TwoFactorEnable bool   `json:"twoFactorEnable" form:"twoFactorEnable"`
	TwoFactorToken  string `json:"twoFactorToken" form:"twoFactorToken"`

	ExternalTrafficInformEnable bool   `json:"externalTrafficInformEnable" form:"externalTrafficInformEnable"`
	ExternalTrafficInformURI    string `json:"externalTrafficInformURI" form:"externalTrafficInformURI"`
	RestartXrayOnClientDisable  bool   `json:"restartXrayOnClientDisable" form:"restartXrayOnClientDisable"`
	AgentAutoUpgrade            bool   `json:"agentAutoUpgrade" form:"agentAutoUpgrade"`

	SubPath          string `json:"subPath" form:"subPath"`
	SubNoPort        bool   `json:"subNoPort" form:"subNoPort"`
	SubURI           string `json:"subURI" form:"subURI"`
	PublicBaseURL    string `json:"publicBaseURL" form:"publicBaseURL"`
	AgentConnectMode string `json:"agentConnectMode" form:"agentConnectMode"`
	AgentDirectHost  string `json:"agentDirectHost" form:"agentDirectHost"`
	TrustCloudflare  bool   `json:"trustCloudflare" form:"trustCloudflare"`

	WarpUpdateInterval int `json:"warpUpdateInterval" form:"warpUpdateInterval" validate:"gte=0"`
}

type AllSettingView struct {
	AllSetting

	HasTwoFactorToken bool   `json:"hasTwoFactorToken"`
	HasApiToken       bool   `json:"hasApiToken"`
	HasWarpSecret     bool   `json:"hasWarpSecret"`
	MasterPublicKey   string `json:"masterPublicKey"`
}

func pathHasForbiddenChar(s string) bool {
	for _, r := range s {
		if r == '\\' || r == ' ' || r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func normalizeDomain(name, value string) (string, error) {
	domain := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	if domain == "" || net.ParseIP(domain) != nil {
		return domain, nil
	}
	if strings.ContainsAny(domain, ":/@[]?#\\") || strings.IndexFunc(domain, unicode.IsSpace) >= 0 {
		return "", common.NewErrorf("%s must be a bare host name without scheme, port or path: %s", name, value)
	}
	return domain, nil
}

func (s *AllSetting) CheckValid() error {
	for _, d := range []struct {
		name  string
		value *string
	}{
		{"web domain", &s.WebDomain},
		{"agent direct host", &s.AgentDirectHost},
	} {
		domain, err := normalizeDomain(d.name, *d.value)
		if err != nil {
			return err
		}
		*d.value = domain
	}

	if s.WebListen != "" {
		ip := net.ParseIP(s.WebListen)
		if ip == nil {
			return common.NewError("web listen is not valid ip:", s.WebListen)
		}
	}

	if s.WebPort <= 0 || s.WebPort > math.MaxUint16 {
		return common.NewError("web port is not a valid port:", s.WebPort)
	}

	if s.WebCertFile != "" || s.WebKeyFile != "" {
		_, err := tls.LoadX509KeyPair(s.WebCertFile, s.WebKeyFile)
		if err != nil {
			return common.NewErrorf("cert file <%v> or key file <%v> invalid: %v", s.WebCertFile, s.WebKeyFile, err)
		}
	}

	for _, p := range []struct {
		name  string
		value string
	}{
		{"web base path", s.WebBasePath},
	} {
		if pathHasForbiddenChar(p.value) {
			return common.NewError("URI path contains an invalid character:", p.name)
		}
	}

	if !strings.HasPrefix(s.WebBasePath, "/") {
		s.WebBasePath = "/" + s.WebBasePath
	}
	if !strings.HasSuffix(s.WebBasePath, "/") {
		s.WebBasePath += "/"
	}

	subPath := strings.Trim(strings.TrimSpace(s.SubPath), "/")
	if subPath == "" {
		subPath = "s"
	}
	if pathHasForbiddenChar(subPath) || strings.ContainsAny(subPath, ":?#@") {
		return common.NewError("URI path contains an invalid character: sub path")
	}
	s.SubPath = subPath

	subURI := strings.TrimSpace(s.SubURI)
	if subURI != "" {
		parsedSubURI, parseErr := url.Parse(subURI)
		if parseErr != nil ||
			(parsedSubURI.Scheme != "http" && parsedSubURI.Scheme != "https") ||
			parsedSubURI.Host == "" ||
			parsedSubURI.Hostname() == "" ||
			parsedSubURI.User != nil ||
			parsedSubURI.RawQuery != "" ||
			parsedSubURI.Fragment != "" {
			return common.NewError("自定义订阅基址需以 http:// 或 https:// 开头，且不能包含认证信息或查询参数:", subURI)
		}
		cleanSubURI := &url.URL{
			Scheme: parsedSubURI.Scheme,
			Host:   parsedSubURI.Host,
			Path:   strings.TrimRight(parsedSubURI.Path, "/"),
		}
		s.SubURI = strings.TrimRight(cleanSubURI.String(), "/")
	} else {
		s.SubURI = ""
	}

	publicBase := strings.TrimSpace(s.PublicBaseURL)
	if publicBase != "" {
		parsedBase, parseErr := url.Parse(publicBase)
		if parseErr != nil ||
			(parsedBase.Scheme != "http" && parsedBase.Scheme != "https") ||
			parsedBase.Host == "" ||
			parsedBase.Hostname() == "" ||
			parsedBase.User != nil ||
			parsedBase.RawQuery != "" ||
			parsedBase.Fragment != "" ||
			strings.TrimRight(parsedBase.Path, "/") != "" {
			return common.NewError("面板对外地址需为 http(s)://主机[:端口] 格式，不能包含路径、认证信息或查询参数:", publicBase)
		}
		cleanBase := &url.URL{
			Scheme: strings.ToLower(parsedBase.Scheme),
			Host:   parsedBase.Host,
		}
		s.PublicBaseURL = strings.TrimRight(cleanBase.String(), "/")
	} else {
		s.PublicBaseURL = ""
	}

	connectMode := strings.ToLower(strings.TrimSpace(s.AgentConnectMode))
	if connectMode == "" {
		connectMode = "direct"
	}
	if connectMode != "direct" && connectMode != "cdn" {
		return common.NewError("Agent 接入模式仅支持 direct 或 cdn:", s.AgentConnectMode)
	}
	if connectMode == "cdn" && s.PublicBaseURL == "" {
		return common.NewError("选择「经 CDN / 反代」模式前，请先填写面板对外地址（publicBaseURL）")
	}
	s.AgentConnectMode = connectMode

	for cidr := range strings.SplitSeq(s.TrustedProxyCIDRs, ",") {
		cidr = strings.TrimSpace(cidr)
		if cidr == "" {
			continue
		}
		if ip := net.ParseIP(cidr); ip != nil {
			continue
		}
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return common.NewError("trusted proxy CIDR is not valid:", cidr)
		}
	}

	_, err := time.LoadLocation(s.TimeLocation)
	if err != nil {
		return common.NewError("time location not exist:", s.TimeLocation)
	}

	return nil
}
