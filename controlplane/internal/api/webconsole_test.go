package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

// consoleFixture 构造最小的构建产物：入口页面与两个带哈希的资源。
func consoleFixture() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html><div id=\"app\"></div>")},
		"assets/index-abc.js":  {Data: []byte("console.log('console')")},
		"assets/index-abc.css": {Data: []byte("body{margin:0}")},
		"assets/font.woff2":    {Data: []byte("wOF2")},
	}
}

func consoleServer(t *testing.T, root fstest.MapFS) *gin.Engine {
	t.Helper()
	return newConsoleEngine(t, root, false)
}

// newConsoleEngine 构造只挂路由的引擎；authDisabled 为 true 时受保护接口
// 会以 dev 身份继续处理，因此认证断言必须用 false。
func newConsoleEngine(t *testing.T, root fstest.MapFS, authDisabled bool) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	server := NewServer(nil, 0, agentapi.NewHub(), nil, authz.AllowAll{}, authDisabled, 0, false)
	if root == nil {
		server.WithWebConsole(nil)
	} else {
		server.WithWebConsole(root)
	}
	engine := gin.New()
	server.Register(engine)
	return engine
}

func serveGet(engine *gin.Engine, path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response
}

// TestEmbeddedWebConsoleServesStaticAssets 覆盖内嵌产物的静态资源与缓存头。
func TestEmbeddedWebConsoleServesStaticAssets(t *testing.T) {
	engine := consoleServer(t, consoleFixture())
	for _, testCase := range []struct {
		path        string
		contentType string
		body        string
	}{
		{"/assets/index-abc.js", "text/javascript; charset=utf-8", "console.log('console')"},
		{"/assets/index-abc.css", "text/css; charset=utf-8", "body{margin:0}"},
		{"/assets/font.woff2", "font/woff2", "wOF2"},
	} {
		response := serveGet(engine, testCase.path)
		if response.Code != http.StatusOK {
			t.Fatalf("%s 应 200，得到 %d", testCase.path, response.Code)
		}
		if got := response.Header().Get("Content-Type"); got != testCase.contentType {
			t.Errorf("%s Content-Type 应为 %q，得到 %q", testCase.path, testCase.contentType, got)
		}
		if got := response.Header().Get("Cache-Control"); got != immutableCacheControl {
			t.Errorf("%s 应长期缓存带哈希资源，得到 %q", testCase.path, got)
		}
		if response.Body.String() != testCase.body {
			t.Errorf("%s 正文不符: %q", testCase.path, response.Body.String())
		}
	}
}

// TestEmbeddedWebConsoleHistoryFallback 覆盖首页、深层页面回退与入口页缓存语义。
// 入口页必须每次回源校验：新版本发布后它才会引用新的哈希文件名。
func TestEmbeddedWebConsoleHistoryFallback(t *testing.T) {
	engine := consoleServer(t, consoleFixture())
	for _, path := range []string{"/", "/dashboard", "/assets", "/workspace", "/workspace/database/1", "/monitoring/1"} {
		response := serveGet(engine, path)
		if response.Code != http.StatusOK {
			t.Fatalf("%s 应回退到入口页面并 200，得到 %d", path, response.Code)
		}
		if got := response.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Errorf("%s Content-Type 应为 HTML，得到 %q", path, got)
		}
		if got := response.Header().Get("Cache-Control"); got != entryCacheControl {
			t.Errorf("%s 入口页面应按 %q 回源校验，得到 %q", path, entryCacheControl, got)
		}
		if !strings.Contains(response.Body.String(), `id="app"`) {
			t.Errorf("%s 应返回构建产物入口页面，得到 %q", path, response.Body.String())
		}
	}
}

// TestEmbeddedWebConsoleKeepsAPIBoundary 保证内嵌不吞掉 API 与缺失资源。
func TestEmbeddedWebConsoleKeepsAPIBoundary(t *testing.T) {
	engine := consoleServer(t, consoleFixture())
	for _, path := range []string{"/api", "/api/not-found", "/api/hosts/not-a-route"} {
		response := serveGet(engine, path)
		var body map[string]string
		if response.Code != http.StatusNotFound ||
			!strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") ||
			json.Unmarshal(response.Body.Bytes(), &body) != nil || body["error"] == "" {
			t.Fatalf("未知 API 必须保持 JSON 404: %s (%d %s)", path, response.Code, response.Body.String())
		}
	}
	// 受保护接口仍然要求认证，不能因静态回退提前返回页面。
	engine = newConsoleEngine(t, consoleFixture(), false)
	response := serveGet(engine, "/api/hosts")
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("/api/hosts 应保留认证要求，得到 %d", response.Code)
	}
	// 带扩展名的缺失资源与目录请求保持 404，不返回入口页面。
	for _, path := range []string{"/assets/missing-hash.js", "/assets/", "/favicon.ico"} {
		response = serveGet(engine, path)
		if response.Code != http.StatusNotFound {
			t.Fatalf("缺失资源 %s 应 404，得到 %d", path, response.Code)
		}
	}
}

// TestWebConsoleWithoutArtifactsKeepsDashboard 覆盖未打包产物的开发形态。
func TestWebConsoleWithoutArtifactsKeepsDashboard(t *testing.T) {
	engine := newConsoleEngine(t, nil, false)
	response := serveGet(engine, "/")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "主机总览") {
		t.Fatalf("无产物时首页应保留零构建 dashboard，得到 %d", response.Code)
	}
	for _, path := range []string{"/dashboard", "/workspace/database/1", "/assets/index-abc.js"} {
		if response := serveGet(engine, path); response.Code != http.StatusNotFound {
			t.Fatalf("无产物时 %s 不应回退，得到 %d", path, response.Code)
		}
	}
	if response := serveGet(engine, "/api/not-found"); response.Code != http.StatusNotFound ||
		!strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("无产物时未知 API 仍需 JSON 404，得到 %d", response.Code)
	}
}

// TestWebConsoleRejectsTraversal 保证页面回退不吞掉路径穿越尝试。
func TestWebConsoleRejectsTraversal(t *testing.T) {
	engine := consoleServer(t, consoleFixture())
	for _, path := range []string{"/../index.html", "/assets/../../secret.js"} {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.URL.Path = path
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		if response.Code != http.StatusNotFound {
			t.Fatalf("穿越路径 %s 应 404，得到 %d", path, response.Code)
		}
	}
}
