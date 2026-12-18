package middleware

import (
	"errors"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/entity"
)

func RecoveryMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if recoveredErr, ok := recovered.(error); ok && isBrokenPipeError(recoveredErr) {
				_ = c.Error(recoveredErr)
				c.Abort()
				return
			}
			method := ""
			if c.Request != nil {
				method = c.Request.Method
			}
			routeTemplate := c.FullPath()
			if routeTemplate == "" {
				routeTemplate = "<unmatched>"
			}
			logger.Errorf("http handler panic [%s %s]: panic_type=%T", method, routeTemplate, recovered)
			if c.Writer.Written() {
				c.Abort()
				return
			}
			if expectsJSONErrorResponse(c) {
				c.AbortWithStatusJSON(http.StatusInternalServerError, entity.Msg{
					Success: false,
					Msg:     "服务器内部错误",
				})
				return
			}
			c.AbortWithStatus(http.StatusInternalServerError)
		}()
		c.Next()
	}
}

func isBrokenPipeError(err error) bool {
	var netErr *net.OpError
	if !errors.As(err, &netErr) {
		return false
	}
	var sysErr *os.SyscallError
	if !errors.As(netErr, &sysErr) {
		return false
	}
	lower := strings.ToLower(sysErr.Error())
	return strings.Contains(lower, "broken pipe") || strings.Contains(lower, "connection reset by peer")
}

func expectsJSONErrorResponse(c *gin.Context) bool {
	if c.Request != nil && c.Request.URL != nil && strings.Contains(c.Request.URL.Path, "/panel/api/") {
		return true
	}
	if c.GetHeader("X-Requested-With") == "XMLHttpRequest" {
		return true
	}
	return strings.Contains(strings.ToLower(c.GetHeader("Accept")), "application/json")
}
