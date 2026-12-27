package api

import (
	"io/fs"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/api/agentsetup"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
)

func (s *Server) registerAgentSetup(api *gin.RouterGroup) error {
	return fs.WalkDir(agentsetup.Files, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := agentsetup.Files.ReadFile(path)
		if err != nil {
			return err
		}
		route := "/agent-setup/" + path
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
