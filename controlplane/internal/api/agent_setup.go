package api

import (
	"embed"
	"io/fs"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
)

// These are the only public setup materials. Read the embedded files when
// registering routes, never a path or a remote template supplied by a client.
//
// Icons are the 128px light and dark PNGs from assets/brand/opscairn-b.
//
//go:embed agentsetup/icons/opscairn-light.png agentsetup/icons/opscairn-dark.png
//go:embed agentsetup/prompt.md agentsetup/skills/opscairn/SKILL.md agentsetup/skills/opscairn/references/*.md
var setupFiles embed.FS

func (s *Server) registerAgentSetup(api *gin.RouterGroup) error {
	return fs.WalkDir(setupFiles, "agentsetup", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := setupFiles.ReadFile(path)
		if err != nil {
			return err
		}
		route := "/agent-setup/" + strings.TrimPrefix(path, "agentsetup/")
		api.GET(route, s.oauthEndpoint(0, func(c *gin.Context, v oauth.Settings) {
			c.Header("X-Content-Type-Options", "nosniff")
			c.Header("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			if strings.HasSuffix(path, ".png") {
				c.Data(200, "image/png", body)
				return
			}
			// Only the validated admin-configured origin can appear in the
			// instructions. Skills are portable across Panel instances.
			content := strings.ReplaceAll(string(body), "{{ORIGIN}}", v.Origin)
			c.Data(200, "text/markdown; charset=utf-8", []byte(content))
		}))
		return nil
	})
}
