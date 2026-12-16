package middleware

import (
	"net"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// DomainValidatorMiddleware returns a Gin middleware that validates the request domain.
// It extracts the host from the request, strips any port number, and compares it
// against the configured domain. Requests from unauthorized domains are rejected
// with HTTP 403 Forbidden status.
func DomainValidatorMiddleware(domain string) gin.HandlerFunc {
	return DomainValidatorWithAgentAllow(domain, nil, nil)
}

func DomainValidatorWithAgentAllow(domain string, agentWSPaths []string, extraAgentHosts func() []string) gin.HandlerFunc {
	domain = normalizeHost(domain)
	pathSet := make(map[string]struct{}, len(agentWSPaths))
	for _, p := range agentWSPaths {
		trimmed := strings.TrimSpace(p)
		if trimmed != "" {
			pathSet[trimmed] = struct{}{}
		}
	}
	return func(c *gin.Context) {
		reqHost := extractRequestHost(c.Request.Host)
		if reqHost == domain {
			c.Next()
			return
		}
		if len(pathSet) > 0 && extraAgentHosts != nil {
			if _, ok := pathSet[c.Request.URL.Path]; ok {
				for _, allowed := range extraAgentHosts() {
					if norm := normalizeHost(allowed); norm != "" && reqHost == norm {
						c.Next()
						return
					}
				}
			}
		}
		c.AbortWithStatus(http.StatusForbidden)
	}
}

func extractRequestHost(rawHost string) string {
	trimmed := strings.TrimSpace(rawHost)
	if trimmed == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		return normalizeHost(h)
	}
	return normalizeHost(strings.Trim(trimmed, "[]"))
}

func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}
