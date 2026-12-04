package api

import (
	"context"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

func (s *Server) registerDatabaseTransactions(db *gin.RouterGroup) {
	db.POST("/databases/:database_id/transactions", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		item, err := s.database.BeginTransaction(c.Request.Context(), actorFrom(c), token, id)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(201, item)
	})
	db.GET("/database-transactions/:transaction_id", func(c *gin.Context) {
		id, ok := resourceID(c, "transaction_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		item, err := s.database.TransactionStatus(c.Request.Context(), actorFrom(c), token, id)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, item)
	})
	for _, action := range []string{"commit", "rollback"} {
		db.POST("/database-transactions/:transaction_id/"+action, sameOriginMutation(), func(c *gin.Context) {
			id, ok := resourceID(c, "transaction_id")
			if !ok {
				return
			}
			var input struct {
				Revision  idgen.Long `json:"revision"`
				Confirmed bool       `json:"confirmed"`
			}
			if c.ShouldBindJSON(&input) != nil || !input.Confirmed || input.Revision <= 0 {
				c.JSON(400, gin.H{"error": "transaction confirmation required"})
				return
			}
			token, _ := c.Cookie(sessionCookie)
			item, err := s.database.EndTransaction(c.Request.Context(), actorFrom(c), token, id, action == "commit", input.Revision)
			if err != nil {
				databaseError(c, err)
				return
			}
			c.JSON(200, item)
		})
	}
	db.GET("/database-transactions/:transaction_id/connection", s.handleDatabaseTransactionConnection)
}

func (s *Server) handleDatabaseTransactionConnection(c *gin.Context) {
	id, ok := resourceID(c, "transaction_id")
	if !ok {
		return
	}
	token, _ := c.Cookie(sessionCookie)
	if _, err := s.database.TransactionStatus(c.Request.Context(), actorFrom(c), token, id); err != nil {
		databaseError(c, err)
		return
	}
	ws, err := websocket.Accept(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	attached, renew, detach, err := s.database.AttachTransaction(c.Request.Context(), actorFrom(c), token, id)
	if err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "transaction unavailable")
		return
	}
	defer detach()
	ctx, cancel := context.WithCancel(attached)
	defer cancel()
	ws.SetReadLimit(64)
	go func() {
		// Read processes native Pong frames. No client application messages are
		// accepted; tab visibility and JS timer throttling do not drive expiry.
		_, _, _ = ws.Read(ctx)
		cancel()
	}()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = ws.Close(websocket.StatusPolicyViolation, "transaction connection replaced or ended")
			return
		case <-ticker.C:
			pingCtx, stop := context.WithTimeout(ctx, 10*time.Second)
			err := ws.Ping(pingCtx)
			stop()
			if err != nil || !renew() {
				return
			}
		}
	}
}
