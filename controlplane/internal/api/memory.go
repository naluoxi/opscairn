package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
)

func (s *Server) WithMemory(service *memory.Service) *Server {
	s.memory = service
	return s
}

func memoryError(c *gin.Context, err error) {
	status, message, code := http.StatusServiceUnavailable, "记忆服务暂不可用", "unavailable"
	switch {
	case errors.Is(err, memory.ErrInvalid):
		status, message, code = http.StatusBadRequest, "记忆参数无效", "invalid"
	case errors.Is(err, memory.ErrDenied):
		status, message, code = http.StatusForbidden, "无权访问或维护这条记忆", "denied"
	case errors.Is(err, memory.ErrNotFound):
		status, message, code = http.StatusNotFound, "记忆不存在或不可访问", "not_found"
	case errors.Is(err, memory.ErrConflict):
		status, message, code = http.StatusConflict, "记忆已变化，请重新读取后修改", "conflict"
	case errors.Is(err, auth.ErrAuditUnavailable):
		message, code = "记忆变更未完成审计", "audit_unavailable"
	case errors.Is(err, memory.ErrOutcomeUnknown):
		message, code = "请刷新查看最新记忆", "outcome_unknown"
	case errors.Is(err, memory.ErrEmbeddingDisabled):
		status, message, code = http.StatusConflict, err.Error(), "embedding_disabled"
	}
	c.JSON(status, gin.H{"error": message, "code": code})
}

func decodeMemoryBody(c *gin.Context, target any) bool {
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil || !utf8.Valid(raw) {
		memoryError(c, memory.ErrInvalid)
		return false
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(new(any)) != io.EOF {
		memoryError(c, memory.ErrInvalid)
		return false
	}
	return true
}

func memoryID(c *gin.Context) (idgen.ID, bool) {
	return parseMemoryID(c, c.Param("id"))
}

func parseMemoryID(c *gin.Context, raw string) (idgen.ID, bool) {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 || strconv.FormatInt(value, 10) != raw {
		memoryError(c, memory.ErrInvalid)
		return 0, false
	}
	return idgen.ID(value), true
}

func memorySource(c *gin.Context) (memory.Source, bool) {
	key := c.GetHeader("Idempotency-Key")
	if key == "" || len(key) > 128 || strings.ContainsAny(key, "\r\n\t ") {
		memoryError(c, memory.ErrInvalid)
		return memory.Source{}, false
	}
	return memory.Source{Kind: "manual", RequestID: key}, true
}

func (s *Server) registerMemoryRoutes(group *gin.RouterGroup) {
	routes := group.Group("/memories", func(c *gin.Context) {
		if s.memory == nil || s.authDisabled {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "记忆服务未启用", "code": "unavailable"})
			return
		}
		c.Header("Cache-Control", "private, no-store")
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128*1024)
	})
	routes.GET("", s.handleMemoryList)
	routes.GET("/:id", s.handleMemoryRead)
	routes.GET("/:id/history", s.handleMemoryHistory)
	routes.GET("/:id/readers", s.handleMemoryReaders)
	routes.POST("", sameOriginMutation(), s.handleMemoryCreate)
	routes.PUT("/:id", sameOriginMutation(), s.handleMemoryUpdate)
	routes.DELETE("/:id", sameOriginMutation(), s.handleMemoryDelete)
	routes.POST("/:id/restore", sameOriginMutation(), s.handleMemoryRestore)
	routes.PUT("/:id/readers", sameOriginMutation(), s.handleMemorySetReaders)
	routes.POST("/:id/embedding/:operation", sameOriginMutation(), s.handleMemoryEmbedding)
	routes.GET("/embeddings/status", s.handleMemoryEmbeddingStatus)
	routes.GET("/embeddings/rebuild/:batch/failures", s.handleMemoryRebuildFailures)
	routes.POST("/embeddings/rebuild/:batch/targets/:id", sameOriginMutation(), s.handleMemoryRebuildTarget)
	routes.POST("/embeddings/rebuild", sameOriginMutation(), s.handleMemoryEmbeddingRebuild)
}

func (s *Server) handleMemoryEmbeddingStatus(c *gin.Context) {
	status, err := s.memory.EmbeddingStatus(c.Request.Context(), actorFrom(c))
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, status)
}

func (s *Server) handleMemoryRebuildFailures(c *gin.Context) {
	batch, ok := parseMemoryID(c, c.Param("batch"))
	if !ok {
		return
	}
	var after idgen.ID
	if cursor := c.Query("after"); cursor != "" {
		after, ok = parseMemoryID(c, cursor)
		if !ok {
			return
		}
	}
	page, err := s.memory.RebuildFailures(c.Request.Context(), actorFrom(c), batch, after)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

func (s *Server) handleMemoryRebuildTarget(c *gin.Context) {
	batch, ok := parseMemoryID(c, c.Param("batch"))
	if !ok {
		return
	}
	id, ok := memoryID(c)
	if !ok {
		return
	}
	receipt, err := s.memory.RetryRebuildTarget(c.Request.Context(), actorFrom(c), id, batch)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, receipt)
}

func (s *Server) handleMemoryEmbedding(c *gin.Context) {
	id, ok := memoryID(c)
	if !ok {
		return
	}
	operation := c.Param("operation")
	if operation != "retry" && operation != "rebuild" {
		memoryError(c, memory.ErrInvalid)
		return
	}
	s.queueMemoryEmbeddings(c, id, operation == "retry")
}

func (s *Server) handleMemoryEmbeddingRebuild(c *gin.Context) {
	s.queueMemoryEmbeddings(c, 0, false)
}

func (s *Server) queueMemoryEmbeddings(c *gin.Context, id idgen.ID, retry bool) {
	receipt, err := s.memory.QueueEmbedding(c.Request.Context(), actorFrom(c), id, retry)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, receipt)
}

func (s *Server) handleMemoryList(c *gin.Context) {
	options := memory.ListOptions{Kind: c.Query("kind"), Query: c.Query("query")}
	if value := c.Query("host_id"); value != "" {
		host, err := strconv.ParseInt(value, 10, 64)
		if err != nil || host <= 0 || strconv.FormatInt(host, 10) != value {
			memoryError(c, memory.ErrInvalid)
			return
		}
		options.HostID = idgen.ID(host)
	}
	for key, target := range map[string]*int{"offset": &options.Offset, "limit": &options.Limit} {
		if value := c.Query(key); value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 0 {
				memoryError(c, memory.ErrInvalid)
				return
			}
			*target = parsed
		}
	}
	if value := c.Query("include_deleted"); value != "" {
		if value != "true" && value != "false" {
			memoryError(c, memory.ErrInvalid)
			return
		}
		options.IncludeDeleted = value == "true"
	}
	page, err := s.memory.List(c.Request.Context(), actorFrom(c), options)
	if err != nil {
		memoryError(c, err)
		return
	}
	for i := range page.Items {
		page.Items[i] = page.Items[i].Unified()
	}
	c.JSON(http.StatusOK, page)
}

func (s *Server) handleMemoryRead(c *gin.Context) {
	id, ok := memoryID(c)
	if !ok {
		return
	}
	entry, err := s.memory.Get(c.Request.Context(), actorFrom(c), id)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, entry.Unified())
}

func (s *Server) handleMemoryCreate(c *gin.Context) {
	s.saveMemory(c, false)
}

func (s *Server) handleMemoryUpdate(c *gin.Context) {
	s.saveMemory(c, true)
}

func (s *Server) saveMemory(c *gin.Context, update bool) {
	var input struct {
		Version        idgen.Long `json:"version"`
		Kind           string     `json:"kind"`
		HostID         idgen.ID   `json:"host_id"`
		RelatedHostIDs []idgen.ID `json:"related_host_ids"`
		Content        string     `json:"content"`
		FactType       string     `json:"fact_type"`
	}
	if !decodeMemoryBody(c, &input) {
		return
	}
	value := memory.SaveInput{Version: input.Version, Kind: input.Kind, HostID: input.HostID,
		RelatedHostIDs: input.RelatedHostIDs, Content: input.Content, FactType: input.FactType}
	if update {
		id, ok := memoryID(c)
		if !ok {
			return
		}
		value.ID = id
	} else if input.Version != 0 {
		memoryError(c, memory.ErrInvalid)
		return
	}
	source, ok := memorySource(c)
	if !ok {
		return
	}
	result, err := s.memory.Save(c.Request.Context(), actorFrom(c), value, source)
	if err != nil {
		memoryError(c, err)
		return
	}
	result.Entry = result.Entry.Unified()
	c.JSON(http.StatusOK, result)
}

func (s *Server) handleMemoryDelete(c *gin.Context) {
	id, ok := memoryID(c)
	if !ok {
		return
	}
	var input struct {
		Version idgen.Long `json:"version"`
	}
	if !decodeMemoryBody(c, &input) {
		return
	}
	source, ok := memorySource(c)
	if !ok {
		return
	}
	result, err := s.memory.Delete(c.Request.Context(), actorFrom(c), id, input.Version, source)
	if err != nil {
		memoryError(c, err)
		return
	}
	result.Entry = result.Entry.Unified()
	c.JSON(http.StatusOK, result)
}

func (s *Server) handleMemoryRestore(c *gin.Context) {
	id, ok := memoryID(c)
	if !ok {
		return
	}
	var input struct {
		Version  idgen.Long `json:"version"`
		Revision idgen.Long `json:"revision"`
	}
	if !decodeMemoryBody(c, &input) {
		return
	}
	source, ok := memorySource(c)
	if !ok {
		return
	}
	result, err := s.memory.Restore(c.Request.Context(), actorFrom(c), id, input.Version, input.Revision, source)
	if err != nil {
		memoryError(c, err)
		return
	}
	result.Entry = result.Entry.Unified()
	c.JSON(http.StatusOK, result)
}

func (s *Server) handleMemoryHistory(c *gin.Context) {
	id, ok := memoryID(c)
	if !ok {
		return
	}
	items, err := s.memory.History(c.Request.Context(), actorFrom(c), id)
	if err != nil {
		memoryError(c, err)
		return
	}
	for i := range items {
		items[i].Entry = items[i].Entry.Unified()
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (s *Server) handleMemoryReaders(c *gin.Context) {
	id, ok := memoryID(c)
	if !ok {
		return
	}
	readers, err := s.memory.Readers(c.Request.Context(), actorFrom(c), id)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user_ids": readers})
}

func (s *Server) handleMemorySetReaders(c *gin.Context) {
	id, ok := memoryID(c)
	if !ok {
		return
	}
	var input struct {
		Version idgen.Long `json:"version"`
		UserIDs []idgen.ID `json:"user_ids"`
	}
	if !decodeMemoryBody(c, &input) {
		return
	}
	entry, err := s.memory.SetReaders(c.Request.Context(), actorFrom(c), id, input.Version, input.UserIDs)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, entry.Unified())
}
