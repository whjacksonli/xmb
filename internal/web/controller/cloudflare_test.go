package controller

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

func initCloudflareTestDB(t *testing.T, trustCF bool) {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	settingSvc := &service.SettingService{}
	all, err := settingSvc.GetAllSetting()
	if err != nil {
		t.Fatalf("GetAllSetting: %v", err)
	}
	all.TrustCloudflare = trustCF
	if err := settingSvc.UpdateAllSetting(all); err != nil {
		t.Fatalf("UpdateAllSetting: %v", err)
	}
}

func TestGetRemoteIpCloudflareTrust(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name       string
		trustCF    bool
		remoteAddr string
		cfHeader   string
		want       string
	}{
		{
			name:       "disabled ignores CF-Connecting-IP from CF IP",
			trustCF:    false,
			remoteAddr: "104.16.1.5:443",
			cfHeader:   "198.51.100.42",
			want:       "104.16.1.5",
		},
		{
			name:       "enabled honors CF-Connecting-IP from CF IPv4",
			trustCF:    true,
			remoteAddr: "104.16.1.5:443",
			cfHeader:   "198.51.100.42",
			want:       "198.51.100.42",
		},
		{
			name:       "enabled honors CF-Connecting-IP from CF IPv6",
			trustCF:    true,
			remoteAddr: "[2606:4700::1234]:443",
			cfHeader:   "2001:db8::99",
			want:       "2001:db8::99",
		},
		{
			name:       "enabled ignores spoofed CF-Connecting-IP from non-CF IP",
			trustCF:    true,
			remoteAddr: "203.0.113.10:12345",
			cfHeader:   "198.51.100.42",
			want:       "203.0.113.10",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			initCloudflareTestDB(t, tc.trustCF)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			c.Request.RemoteAddr = tc.remoteAddr
			if tc.cfHeader != "" {
				c.Request.Header.Set("CF-Connecting-IP", tc.cfHeader)
			}
			if got := getRemoteIp(c); got != tc.want {
				t.Fatalf("getRemoteIp = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsCloudflareRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name    string
		headers map[string]string
		want    bool
	}{
		{"none", nil, false},
		{"cf-ray", map[string]string{"CF-Ray": "8a1b2c3d-HKG"}, true},
		{"cf-connecting-ip", map[string]string{"CF-Connecting-IP": "198.51.100.1"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			for k, v := range tc.headers {
				c.Request.Header.Set(k, v)
			}
			if got := isCloudflareRequest(c); got != tc.want {
				t.Fatalf("isCloudflareRequest = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAgentWSProbeHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	hub := agenthub.NewHub(agenthub.Hooks{
		Authenticate: func(plainToken string) (*model.Node, error) {
			if plainToken == "valid-token" {
				return &model.Node{Id: 9, Name: "probe-node"}, nil
			}
			return nil, http.ErrNoCookie
		},
	})
	t.Cleanup(hub.Stop)

	ctrl := NewAgentWSController(hub)

	t.Run("valid token returns 204 without upgrading", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/xmb-agent/ws", nil)
		c.Request.Header.Set("Authorization", "Bearer valid-token")
		c.Request.Header.Set("X-XMB-Agent-Probe", "1")
		ctrl.HandleWS(c)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rec.Code)
		}
	})

	t.Run("invalid token returns 401", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/xmb-agent/ws", nil)
		c.Request.Header.Set("Authorization", "Bearer bad-token")
		c.Request.Header.Set("X-XMB-Agent-Probe", "1")
		ctrl.HandleWS(c)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})
}
