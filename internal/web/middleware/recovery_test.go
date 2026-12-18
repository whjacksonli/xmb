package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/entity"
)

func TestRecoveryMiddlewarePreventsStackAndSecretLeakage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(RecoveryMiddleware())
	engine.GET("/panel/api/nodes/boom/:token", func(_ *gin.Context) {
		panic("postgres://dbuser:PanicCredMarker88@127.0.0.1:5432/xui")
	})
	engine.GET("/panel/page-boom", func(_ *gin.Context) {
		panic("internal pointer deref at /srv/xmb/internal/PanicFileMarker77.go:42")
	})

	t.Run("API route returns 500 JSON Msg and keeps panel log buffer free of panic payload and stack", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/panel/api/nodes/boom/RouteSecretParam66", nil)
		engine.ServeHTTP(w, req)

		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
		raw := w.Body.String()
		for _, forbidden := range []string{"PanicCredMarker88", "RouteSecretParam66", "postgres://", "goroutine", ".go:"} {
			if strings.Contains(raw, forbidden) {
				t.Fatalf("API panic response leaked %q", forbidden)
			}
		}
		var msg entity.Msg
		if err := json.Unmarshal(w.Body.Bytes(), &msg); err != nil {
			t.Fatalf("decode JSON response: %v", err)
		}
		if msg.Success || msg.Msg != "服务器内部错误" {
			t.Fatalf("unexpected recovery envelope: %+v", msg)
		}

		recentLogs := strings.Join(logger.GetLogs(1, "DEBUG"), "\n")
		if !strings.Contains(recentLogs, "/panel/api/nodes/boom/:token") || !strings.Contains(recentLogs, "panic_type=string") {
			t.Fatalf("expected route template and panic_type in log buffer, got:\n%s", recentLogs)
		}
		for _, forbidden := range []string{"PanicCredMarker88", "RouteSecretParam66", "postgres://", "goroutine"} {
			if strings.Contains(recentLogs, forbidden) {
				t.Fatalf("panel log buffer leaked %q", forbidden)
			}
		}
	})

	t.Run("non-API route returns bare 500 without leaking panic message to client or panel log buffer", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/panel/page-boom", nil)
		engine.ServeHTTP(w, req)

		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
		if strings.Contains(w.Body.String(), "PanicFileMarker77") {
			t.Fatalf("non-API panic response leaked internal path")
		}
		recentLogs := strings.Join(logger.GetLogs(1, "DEBUG"), "\n")
		if strings.Contains(recentLogs, "PanicFileMarker77") {
			t.Fatalf("panel log buffer leaked raw panic value")
		}
	})
}
