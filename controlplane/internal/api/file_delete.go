package api

import (
	"context"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
)

func (s *Server) handleEndpointDelete(c *gin.Context) {
	var endpoint fileEndpoint
	if c.ShouldBindJSON(&endpoint) != nil || !validEndpoint(endpoint) || strings.Contains(path.Base(endpoint.Path), ":") {
		fileError(c, fileaccess.ErrInvalid)
		return
	}
	if endpoint.Kind == "personal" {
		stop := s.personalTransfer(c)
		defer stop()
	}
	select {
	case s.fileSlots <- struct{}{}:
		defer func() { <-s.fileSlots }()
	default:
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "文件操作并发已满"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Minute)
	defer cancel()
	if endpoint.Kind == "personal" {
		if !s.personalReady(c) {
			return
		}
		if !s.personalIntent(c, "remove", endpoint.Path) {
			return
		}
		err := s.removePersonalTree(ctx, c, endpoint.Path)
		if err = s.personalResult(c, "remove", endpoint.Path, err); err != nil {
			personalError(c, err)
			return
		}
	} else {
		service := &fileaccess.Service{Inventory: s.inventory, Hub: s.hub, SSH: s.ssh, Authz: s.authz, Audit: s.auth}
		var session *fileaccess.Session
		_, release, err := s.beginTargetSession(ctx, c, endpoint.Target.Host, endpoint.Target.Action(), endpoint.Target.Connection, func(lease context.Context) error {
			var err error
			session, err = service.Open(lease, actorFrom(c), endpoint.Target, "remove", endpoint.Path)
			return err
		})
		if err != nil {
			fileError(c, err)
			return
		}
		defer release()
		defer session.Close()
		if err := session.Finish("remove", endpoint.Path, session.RemoveTree(endpoint.Path)); err != nil {
			fileError(c, err)
			return
		}
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) removePersonalTree(ctx context.Context, c *gin.Context, filename string) error {
	transfer := endpointTransfer{server: s, actor: actorFrom(c)}
	source := fileEndpoint{Kind: "personal", Path: filename}
	directory, _, err := transfer.inspect(ctx, source)
	if err != nil {
		return err
	}
	items := []copyItem{{directory: directory}}
	for i := 0; i < len(items); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.Count(items[i].relative, "/") >= 63 {
			return fileaccess.ErrInvalid
		}
		if !items[i].directory {
			continue
		}
		children, err := transfer.list(ctx, endpointAt(source, items[i].relative))
		if err != nil {
			return err
		}
		for _, child := range children {
			if !fileaccess.ValidName(child.relative) {
				return fileaccess.ErrInvalid
			}
			child.relative = path.Join(items[i].relative, child.relative)
			items = append(items, child)
			if len(items) > fileaccess.MaxEntries {
				return fileaccess.ErrInvalid
			}
		}
	}
	for i := len(items) - 1; i >= 0; i-- {
		if err := s.personalSpace.Remove(ctx, actorFrom(c), path.Join(filename, items[i].relative)); err != nil {
			return err
		}
	}
	return nil
}
