package api

import "github.com/gin-gonic/gin"

func (s *Server) registerGatewayRoutes(group *gin.RouterGroup) {
	group.GET("/gateways", s.requireUserAdmin(), func(c *gin.Context) {
		if s.gateway == nil {
			c.JSON(503, gin.H{"error": "网关服务不可用"})
			return
		}
		choices, err := s.gateway.Choices(c.Request.Context(), actorFrom(c))
		if err != nil {
			c.JSON(500, gin.H{"error": "读取网关失败"})
			return
		}
		c.JSON(200, choices)
	})
}
