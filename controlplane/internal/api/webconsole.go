package api

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// 正式 Web 产物内嵌（D109）。
//
// web/dist 在构建前由 scripts/ci/web_assets.py 同步到本包的 webconsole/
// 子目录：//go:embed 的模式不能包含 ".."，产物只能放在包内（与 migrations
// 的嵌入同理）。开发阶段该目录只有 .gitkeep，控制端继续只提供零构建
// dashboard，Vue 页面仍由 Vite 提供。
//
//go:embed all:webconsole
var webConsoleFiles embed.FS

// embeddedConsole 返回嵌入了构建产物的根目录；只有占位文件时返回 nil。
var embeddedConsole = sync.OnceValue(func() fs.FS {
	root, err := fs.Sub(webConsoleFiles, "webconsole")
	if err != nil {
		return nil
	}
	info, err := fs.Stat(root, "index.html")
	if err != nil || info.IsDir() {
		return nil
	}
	return root
})

// consoleContentTypes 固定构建产物的 Content-Type。不依赖系统 mime.types：
// 精简镜像里可能不存在该文件，而 .js 必须以 JavaScript 类型返回。
var consoleContentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".ico":         "image/x-icon",
	".webmanifest": "application/manifest+json",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".txt":         "text/plain; charset=utf-8",
}

// WithWebConsole 在启动装配阶段注入构建产物根目录；传 nil 表示按无产物
// 处理并退回零构建 dashboard。测试也用它替换真实嵌入产物。
func (s *Server) WithWebConsole(root fs.FS) *Server {
	s.webConsole = root
	s.webConsoleSet = true
	return s
}

// console 返回当前生效的构建产物根目录；未注入时为嵌入产物。
func (s *Server) console() fs.FS {
	if s.webConsoleSet {
		return s.webConsole
	}
	return embeddedConsole()
}

// handleRoot 提供 Web Console 首页。内嵌产物缺失时退回零构建 dashboard，
// 保持开发阶段与未打包二进制的既有行为。
func (s *Server) handleRoot(c *gin.Context) {
	if s.serveConsoleIndex(c) {
		return
	}
	s.handleDashboard(c)
}

// serveConsoleAsset 处理非 /api 的页面与静态资源请求，返回是否已写出响应。
// 未匹配时由调用方决定后续行为。
func (s *Server) serveConsoleAsset(c *gin.Context) bool {
	if s.console() == nil {
		return false
	}
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		return false
	}
	raw := c.Request.URL.Path
	for _, segment := range strings.Split(raw, "/") {
		// 回退前拒绝任何上跳路径，避免把穿越尝试当作页面路径处理。
		if segment == ".." {
			return false
		}
	}
	name := strings.TrimPrefix(path.Clean("/"+raw), "/")
	if section, key, _ := strings.Cut(name, "/"); section == "status" {
		s.publicMonitorPage(c, key)
		return true
	}
	if name == "" || name == "." {
		return s.serveConsoleIndex(c)
	}
	// 以斜杠结尾的请求是目录，构建产物没有目录页；精确 /assets 不带
	// 斜杠，仍按页面处理，避免与构建资源目录冲突。
	if strings.HasSuffix(raw, "/") {
		return false
	}
	if content, ok := s.readConsoleFile(name); ok {
		s.writeConsoleFile(c, name, content)
		return true
	}
	// 带扩展名的缺失资源保持 404：把 HTML 当作 JS／CSS／字体返回只会
	// 制造难以定位的加载错误。
	if path.Ext(name) != "" {
		return false
	}
	return s.serveConsoleIndex(c)
}

// serveConsoleIndex 返回构建产物入口页面，用于首页与 History 回退。
func (s *Server) serveConsoleIndex(c *gin.Context) bool {
	content, ok := s.readConsoleFile("index.html")
	if !ok {
		return false
	}
	s.writeConsoleFile(c, "index.html", content)
	return true
}

// readConsoleFile 读取嵌入产物中的普通文件，目录与越界名称一律视为缺失。
func (s *Server) readConsoleFile(name string) ([]byte, bool) {
	root := s.console()
	if root == nil || !fs.ValidPath(name) {
		return nil, false
	}
	info, err := fs.Stat(root, name)
	if err != nil || info.IsDir() {
		return nil, false
	}
	content, err := fs.ReadFile(root, name)
	if err != nil {
		return nil, false
	}
	return content, true
}

// 构建产物的缓存语义。带内容哈希的 assets/ 文件名不可变，可长期缓存；
// 入口页面与其它非哈希文件每次回源校验，否则新版本发布后仍会引用旧哈希。
const (
	immutableCacheControl = "public, max-age=31536000, immutable"
	entryCacheControl     = "no-cache"
)

// writeConsoleFile 写出构建产物文件。
func (s *Server) writeConsoleFile(c *gin.Context, name string, content []byte) {
	contentType, ok := consoleContentTypes[strings.ToLower(path.Ext(name))]
	if !ok {
		contentType = "application/octet-stream"
	}
	if strings.HasPrefix(name, "assets/") {
		c.Header("Cache-Control", immutableCacheControl)
	} else {
		c.Header("Cache-Control", entryCacheControl)
	}
	c.Data(http.StatusOK, contentType, content)
}
