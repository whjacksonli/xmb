package web

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/web/controller"
	"github.com/whjacksonli/xmb/v2/internal/web/entity"
	"github.com/whjacksonli/xmb/v2/internal/web/locale"
)

func collectBackendI18nKeys(t *testing.T, root string) []string {
	t.Helper()

	fset := token.NewFileSet()
	keySet := make(map[string]struct{})

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}

		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			isTarget := false
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				isTarget = fn.Name == "I18nWeb"
			case *ast.SelectorExpr:
				if ident, ok := fn.X.(*ast.Ident); ok && ident.Name == "locale" && fn.Sel.Name == "I18n" {
					isTarget = true
				}
			}
			if !isTarget {
				return true
			}
			lit, ok := call.Args[1].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				t.Errorf("%s: non-literal i18n key passed to %v", path, call.Fun)
				return true
			}
			unquoted, uErr := strconv.Unquote(lit.Value)
			if uErr != nil {
				t.Errorf("%s: unquote %s: %v", path, lit.Value, uErr)
				return true
			}
			keySet[unquoted] = struct{}{}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}

	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func TestAllBackendI18nKeysResolveInZhCN(t *testing.T) {
	if err := locale.InitLocalizer(i18nFS); err != nil {
		t.Fatalf("InitLocalizer: %v", err)
	}

	keys := collectBackendI18nKeys(t, ".")
	if len(keys) < 50 {
		t.Fatalf("expected at least 50 backend i18n keys, found %d", len(keys))
	}

	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			got := locale.I18n(locale.Web, key)
			if strings.TrimSpace(got) == "" || got == key {
				t.Fatalf("locale.I18n(Web, %q) = %q, want non-empty localized message", key, got)
			}
		})
	}

	expected := map[string]string{
		"get":                                   "获取",
		"pages.index.geofileUpdatePopover":      "地理文件更新成功",
		"pages.index.getConfigError":            "检索配置文件时出错",
		"pages.index.getDatabaseError":          "检索数据库时出错",
		"pages.index.importDatabaseError":       "导入数据库时出错",
		"pages.index.importDatabaseSuccess":     "数据库导入成功",
		"pages.index.panelUpdateStartedPopover": "已开始更新面板",
		"pages.index.readDatabaseError":         "读取数据库时出错",
		"pages.index.updateChannelChanged":      "更新通道已切换",
		"pages.index.xraySwitchVersionPopover":  "Xray 更新成功",
	}
	for key, want := range expected {
		if got := locale.I18n(locale.Web, key); got != want {
			t.Fatalf("locale.I18n(Web, %q) = %q, want %q", key, got, want)
		}
	}
}

func TestLocalizedControllerResponsesUseZhCN(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := locale.InitLocalizer(i18nFS); err != nil {
		t.Fatalf("InitLocalizer: %v", err)
	}
	if err := database.InitDB(filepath.Join(t.TempDir(), "xmb.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	engine := gin.New()
	engine.Use(locale.LocalizerMiddleware())
	controller.NewServerController(engine.Group("/panel/api/server"))
	controller.NewInboundController(engine.Group("/panel/api/inbounds"))

	cases := []struct {
		name        string
		method      string
		target      string
		form        url.Values
		wantSuccess bool
		wantPrefix  string
	}{
		{
			name:        "setUpdateChannel returns localized success message",
			method:      http.MethodPost,
			target:      "/panel/api/server/setUpdateChannel",
			form:        url.Values{"dev": {"true"}},
			wantSuccess: true,
			wantPrefix:  "更新通道已切换",
		},
		{
			name:        "updateGeofile invalid filename uses localized prefix",
			method:      http.MethodPost,
			target:      "/panel/api/server/updateGeofile/..invalid",
			wantSuccess: false,
			wantPrefix:  "地理文件更新成功 (",
		},
		{
			name:        "importDB missing upload uses readDatabaseError message",
			method:      http.MethodPost,
			target:      "/panel/api/server/importDB",
			wantSuccess: false,
			wantPrefix:  "读取数据库时出错 (",
		},
		{
			name:        "getNodeInbounds invalid id uses get message",
			method:      http.MethodGet,
			target:      "/panel/api/inbounds/node/0",
			wantSuccess: false,
			wantPrefix:  "获取 (invalid node id)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var req *http.Request
			if tc.form != nil {
				req = httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			} else {
				req = httptest.NewRequest(tc.method, tc.target, nil)
			}
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
			}
			var msg entity.Msg
			if err := json.Unmarshal(w.Body.Bytes(), &msg); err != nil {
				t.Fatalf("decode response: %v; body=%s", err, w.Body.String())
			}
			if msg.Success != tc.wantSuccess {
				t.Fatalf("Success = %v, want %v; msg=%q", msg.Success, tc.wantSuccess, msg.Msg)
			}
			if !strings.HasPrefix(msg.Msg, tc.wantPrefix) {
				t.Fatalf("Msg = %q, want prefix %q", msg.Msg, tc.wantPrefix)
			}
		})
	}
}
