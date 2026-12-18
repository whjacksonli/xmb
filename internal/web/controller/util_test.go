package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/web/entity"
	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

func TestGetRemoteIpIgnoresForwardedHeadersFromUntrustedRemote(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Request.RemoteAddr = "203.0.113.10:12345"
	c.Request.Header.Set("X-Real-IP", "198.51.100.9")
	c.Request.Header.Set("X-Forwarded-For", "198.51.100.8")

	if got := getRemoteIp(c); got != "203.0.113.10" {
		t.Fatalf("remote IP = %q, want request remote address", got)
	}
}

func TestGetRemoteIpHonorsForwardedHeadersFromTrustedLoopbackProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Request.RemoteAddr = "127.0.0.1:12345"
	c.Request.Header.Set("X-Forwarded-For", "198.51.100.8, 127.0.0.1")

	if got := getRemoteIp(c); got != "198.51.100.8" {
		t.Fatalf("remote IP = %q, want forwarded client IP", got)
	}
}

func TestGetRemoteIpDistrustsRealIPThatContradictsForwardedFor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Request.RemoteAddr = "127.0.0.1:12345"
	c.Request.Header.Set("X-Forwarded-For", "203.0.113.5")
	c.Request.Header.Set("X-Real-IP", "198.51.100.1")

	if got := getRemoteIp(c); got != "127.0.0.1" {
		t.Fatalf("remote IP = %q, want the proxy address when the forwarded headers disagree", got)
	}
}

func TestGetRemoteIpReadsForwardedForFromTheProxyEnd(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Request.RemoteAddr = "127.0.0.1:12345"
	c.Request.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.5")

	if got := getRemoteIp(c); got != "203.0.113.5" {
		t.Fatalf("remote IP = %q, want the hop the trusted proxy appended", got)
	}
}

func TestResolveHostPrefersForwardedHostOverRealIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Request.Host = "panel.example.com:2053"
	c.Request.RemoteAddr = "127.0.0.1:12345"
	c.Request.Header.Set("X-Forwarded-Host", "sub.example.net:443")
	c.Request.Header.Set("X-Real-IP", "198.51.100.7")

	if got := resolveHost(c); got != "sub.example.net" {
		t.Fatalf("resolveHost = %q, want X-Forwarded-Host", got)
	}
}

func TestResolveHostIgnoresRealIPFromTrustedProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Request.Host = "panel.example.com:2053"
	c.Request.RemoteAddr = "127.0.0.1:12345"
	c.Request.Header.Set("X-Real-IP", "198.51.100.7")

	if got := resolveHost(c); got != "panel.example.com" {
		t.Fatalf("resolveHost = %q, want request host (not X-Real-IP)", got)
	}
}

func TestJsonMsgRedactsInternalDetailsLogsSafelyAndAvoidsBareSuccessCopy(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name      string
		prefix    string
		err       error
		wantMsg   string
		forbidden []string
	}{
		{
			name:    "safe validation error appended",
			prefix:  "保存失败",
			err:     errors.New("端口 443 已被占用"),
			wantMsg: "保存失败 (端口 443 已被占用)",
		},
		{
			name:      "WrapPublic exposes only public summary and redacts DSN from panel log buffer",
			prefix:    "保存失败",
			err:       common.WrapPublic("数据库连接异常", errors.New("pq: auth failed for postgres://dbuser:LogLeakCred55@127.0.0.1/xui")),
			wantMsg:   "保存失败 (数据库连接异常)",
			forbidden: []string{"LogLeakCred55", "postgres://", "pq:"},
		},
		{
			name:      "WrapInternal with failure prefix keeps clean failure message",
			prefix:    "读取节点失败",
			err:       common.WrapInternal(errors.New("open /etc/xmb/InternalKeyMarker44: permission denied")),
			wantMsg:   "读取节点失败",
			forbidden: []string{"InternalKeyMarker44", "/etc/xmb", "permission denied"},
		},
		{
			name:      "hidden internal error rewrites success-worded prefix into explicit failure message",
			prefix:    "Xray 更新成功",
			err:       errors.New("SQLITE_CORRUPT: disk image marker33 is malformed"),
			wantMsg:   "Xray 更新失败",
			forbidden: []string{"SQLITE_CORRUPT", "marker33", "成功"},
		},
		{
			name:      "hidden internal error rewrites action-completed prefix into explicit failure message",
			prefix:    "已开始更新面板",
			err:       common.WrapInternal(errors.New("open /etc/xmb/InternalUpdater99: permission denied")),
			wantMsg:   "更新面板失败",
			forbidden: []string{"InternalUpdater99", "/etc/xmb", "已开始"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := gin.New()
			engine.POST("/panel/api/nodes/update/:id", func(c *gin.Context) {
				jsonMsg(c, tc.prefix, tc.err)
			})
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/panel/api/nodes/update/99", nil)
			engine.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", w.Code)
			}
			var got entity.Msg
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			if got.Success {
				t.Fatalf("expected Success=false, got %+v", got)
			}
			if got.Msg != tc.wantMsg {
				t.Fatalf("Msg = %q, want %q", got.Msg, tc.wantMsg)
			}
			recentLogs := strings.Join(logger.GetLogs(1, "DEBUG"), "\n")
			if !strings.Contains(recentLogs, "/panel/api/nodes/update/:id") {
				t.Fatal("missing error log for the current request")
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(w.Body.String(), bad) {
					t.Fatalf("HTTP response leaked %q", bad)
				}
				if strings.Contains(recentLogs, bad) {
					t.Fatalf("panel log buffer leaked %q", bad)
				}
			}
		})
	}
}

func TestServerGetDbWrapsMissingFileWithoutLeakingPath(t *testing.T) {
	newHostTestDB(t)
	missingFolder := filepath.Join(t.TempDir(), "HiddenDbDirMarker22")
	t.Setenv("XMB_DB_FOLDER", missingFolder)

	svc := service.ServerService{}
	_, err := svc.GetDb()
	if err == nil {
		t.Fatal("expected GetDb to fail when sqlite file does not exist")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected errors.Is(err, os.ErrNotExist) = true, got %v", err)
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("expected errors.As(err, *os.PathError) = true, got %T", err)
	}

	gin.SetMode(gin.TestMode)
	srvCtrl := &ServerController{}
	engine := gin.New()
	engine.GET("/panel/api/server/getDb", srvCtrl.getDb)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/panel/api/server/getDb", nil)
	engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var msg entity.Msg
	if uErr := json.Unmarshal(w.Body.Bytes(), &msg); uErr != nil {
		t.Fatalf("decode response: %v", uErr)
	}
	if msg.Success {
		t.Fatalf("expected Success=false when DB file missing")
	}
	if !strings.Contains(msg.Msg, "读取数据库文件失败") {
		t.Fatalf("expected wrapped public summary in Msg, got %q", msg.Msg)
	}
	if strings.Contains(w.Body.String(), "HiddenDbDirMarker22") {
		t.Fatalf("HTTP response leaked internal DB directory path")
	}
	recentLogs := strings.Join(logger.GetLogs(1, "DEBUG"), "\n")
	if strings.Contains(recentLogs, "HiddenDbDirMarker22") {
		t.Fatalf("panel log buffer leaked internal DB directory path")
	}
}
