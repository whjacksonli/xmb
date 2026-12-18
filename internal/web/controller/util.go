package controller

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/web/entity"
	"github.com/whjacksonli/xmb/v2/internal/web/service"

	"github.com/gin-gonic/gin"
)

func getRemoteIp(c *gin.Context) string {
	remoteIP, ok := extractTrustedIP(c.Request.RemoteAddr)
	if !ok {
		return "unknown"
	}

	if trustCloudflareEnabled() && isCloudflareIP(remoteIP) {
		if cfIP, hasCF := extractTrustedIP(c.GetHeader("CF-Connecting-IP")); hasCF {
			return cfIP
		}
		return remoteIP
	}

	if !isTrustedProxy(remoteIP) {
		return remoteIP
	}
	realIP, hasRealIP := extractTrustedIP(c.GetHeader("X-Real-IP"))
	forwardedIP, hasForwarded := forwardedForClient(c.GetHeader("X-Forwarded-For"))
	switch {
	case hasRealIP && hasForwarded && realIP != forwardedIP:
		return remoteIP
	case hasForwarded:
		return forwardedIP
	case hasRealIP:
		return realIP
	}
	return remoteIP
}

// Walk from the proxy end; client-supplied entries precede the trusted hops.
func forwardedForClient(xff string) (string, bool) {
	parts := strings.Split(xff, ",")
	client := ""
	for i := len(parts) - 1; i >= 0; i-- {
		ip, ok := extractTrustedIP(parts[i])
		if !ok {
			break
		}
		client = ip
		if !isTrustedProxy(ip) {
			break
		}
	}
	return client, client != ""
}

func isTrustedForwardedRequest(c *gin.Context) bool {
	remoteIP, ok := extractTrustedIP(c.Request.RemoteAddr)
	if !ok {
		return false
	}
	if trustCloudflareEnabled() && isCloudflareIP(remoteIP) {
		return true
	}
	return isTrustedProxy(remoteIP)
}

func isTrustedProxy(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}

	trusted := trustedProxyCIDRs()
	for value := range strings.SplitSeq(trusted, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(value); err == nil {
			if prefix.Contains(addr) {
				return true
			}
			continue
		}
		if proxyIP, err := netip.ParseAddr(value); err == nil && proxyIP.Unmap() == addr.Unmap() {
			return true
		}
	}
	return false
}

func trustedProxyCIDRs() (trusted string) {
	trusted = "127.0.0.1/32,::1/128"
	defer func() {
		_ = recover()
	}()
	settingService := service.SettingService{}
	if value, err := settingService.GetTrustedProxyCIDRs(); err == nil && strings.TrimSpace(value) != "" {
		trusted = value
	}
	return trusted
}

func extractTrustedIP(value string) (string, bool) {
	candidate := strings.TrimSpace(value)
	if candidate == "" {
		return "", false
	}

	if ip, ok := parseIPCandidate(candidate); ok {
		return ip.String(), true
	}

	if host, _, err := net.SplitHostPort(candidate); err == nil {
		if ip, ok := parseIPCandidate(host); ok {
			return ip.String(), true
		}
	}

	if strings.Count(candidate, ":") == 1 {
		if host, _, err := net.SplitHostPort(fmt.Sprintf("[%s]", candidate)); err == nil {
			if ip, ok := parseIPCandidate(host); ok {
				return ip.String(), true
			}
		}
	}

	return "", false
}

func parseIPCandidate(value string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

// jsonMsg sends a JSON response with a message and error status.
func jsonMsg(c *gin.Context, msg string, err error) {
	jsonMsgObj(c, msg, nil, err)
}

// jsonObj sends a JSON response with an object and error status.
func jsonObj(c *gin.Context, obj any, err error) {
	jsonMsgObj(c, "", obj, err)
}

func requestErrorContext(c *gin.Context) string {
	handler, loc := callerOutsideUtil()
	routePath := c.FullPath()
	if routePath == "" && c.Request != nil && c.Request.URL != nil {
		routePath = c.Request.URL.Path
	}
	return fmt.Sprintf("[%s %s handler=%s %s]", c.Request.Method, routePath, handler, loc)
}

func hasFailureCue(msg string) bool {
	for _, cue := range []string{"失败", "出错", "错误", "异常", "无效", "问题"} {
		if strings.Contains(msg, cue) {
			return true
		}
	}
	lower := strings.ToLower(msg)
	for _, cue := range []string{"fail", "error", "invalid", "wrong"} {
		if strings.Contains(lower, cue) {
			return true
		}
	}
	return false
}

func formatHiddenErrorMsg(msg string, failFallback string) string {
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(msg), "。"))
	if trimmed == "" {
		return failFallback
	}
	if hasFailureCue(trimmed) {
		return msg
	}
	if before, after, ok := strings.Cut(trimmed, "已成功"); ok {
		merged := strings.TrimSpace(before) + strings.TrimSpace(after)
		if merged != "" {
			return merged + failFallback
		}
	}
	if strings.Contains(trimmed, "成功") {
		return strings.ReplaceAll(trimmed, "成功", failFallback)
	}
	if rest, ok := strings.CutPrefix(trimmed, "已开始"); ok && strings.TrimSpace(rest) != "" {
		return strings.TrimSpace(rest) + failFallback
	}
	if rest, ok := strings.CutPrefix(trimmed, "已"); ok && strings.TrimSpace(rest) != "" {
		return strings.TrimSpace(rest) + failFallback
	}
	if before, after, ok := strings.Cut(trimmed, "已"); ok && strings.TrimSpace(after) != "" {
		return strings.TrimSpace(before) + strings.TrimSpace(after) + failFallback
	}
	return trimmed + failFallback
}

func callerOutsideUtil() (string, string) {
	var pcs [12]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		base := filepath.Base(frame.File)
		if base != "util.go" {
			name := frame.Function
			if idx := strings.LastIndex(name, "/"); idx >= 0 {
				name = name[idx+1:]
			}
			return name, fmt.Sprintf("%s:%d", base, frame.Line)
		}
		if !more {
			break
		}
	}
	return "unknown", "unknown"
}

// jsonMsgObj sends a JSON response with a message, object, and error status.
func jsonMsgObj(c *gin.Context, msg string, obj any, err error) {
	m := entity.Msg{
		Obj: obj,
	}
	if err == nil {
		m.Success = true
		if msg != "" {
			m.Msg = msg
		}
	} else {
		m.Success = false
		ctx := requestErrorContext(c)
		fail := I18nWeb(c, "fail")
		failFallback := fail
		if failFallback == "" {
			failFallback = I18nWeb(c, "somethingWentWrong")
		}
		if failFallback == "" {
			failFallback = "失败"
		}
		publicErr := common.PublicMessage(err)
		if publicErr != "" {
			if msg != "" {
				m.Msg = msg + " (" + publicErr + ")"
			} else {
				m.Msg = publicErr
			}
		} else if msg != "" {
			m.Msg = formatHiddenErrorMsg(msg, failFallback)
		} else {
			m.Msg = I18nWeb(c, "somethingWentWrong")
			if m.Msg == "" {
				m.Msg = failFallback
			}
		}
		logLabel := msg
		if publicErr == "" || logLabel == "" {
			logLabel = m.Msg
		}
		logger.Warningf("%s %s: %s", ctx, logLabel, common.SafeLogSummary(err))
	}
	c.JSON(http.StatusOK, m)
}

// pendingNodeObj returns a response object flagging that the save committed
// locally but a backing node was offline/disabled, so the change will be
// mirrored to the node once it reconnects. Returns nil when nothing is pending.
func pendingNodeObj(pending bool) any {
	if pending {
		return gin.H{"nodePending": true}
	}
	return nil
}

// pureJsonMsg sends a pure JSON message response with custom status code.
func pureJsonMsg(c *gin.Context, statusCode int, success bool, msg string) {
	c.JSON(statusCode, entity.Msg{
		Success: success,
		Msg:     msg,
	})
}

// isAjax checks if the request is an AJAX request.
func isAjax(c *gin.Context) bool {
	return c.GetHeader("X-Requested-With") == "XMLHttpRequest"
}

func bindJSONOrForm(c *gin.Context, dst any) error {
	ct := strings.ToLower(strings.TrimSpace(c.ContentType()))
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") || strings.HasPrefix(ct, "multipart/form-data") {
		return c.ShouldBind(dst)
	}
	return c.ShouldBindJSON(dst)
}
