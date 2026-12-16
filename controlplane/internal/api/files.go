package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) registerFileRoutes(group *gin.RouterGroup) {
	group.POST("/files/delete", sameOriginMutation(), s.handleEndpointDelete)
	group.POST("/files/transfer", sameOriginMutation(), s.handleEndpointTransfer)
	group.GET("/hosts/:host_id/files", s.handleFiles)
	group.POST("/hosts/:host_id/files/probe", sameOriginMutation(), s.handleFiles)
	group.GET("/hosts/:host_id/files/download", s.handleFiles)
	group.GET("/hosts/:host_id/files/text", s.handleFiles)
	group.GET("/hosts/:host_id/files/attributes", s.handleFiles)
	group.PUT("/hosts/:host_id/files/text", fileUploadOrigin(), s.handleFiles)
	group.GET("/hosts/:host_id/files/move-attributes", s.handleFiles)
	group.POST("/hosts/:host_id/files/move", sameOriginMutation(), s.handleFiles)
	group.POST("/hosts/:host_id/files/rename", sameOriginMutation(), s.handleFiles)
	group.POST("/hosts/:host_id/files/chmod", sameOriginMutation(), s.handleFiles)
	group.POST("/hosts/:host_id/files/upload", fileUploadOrigin(), s.handleFiles)
	group.POST("/hosts/:host_id/files/uploads/:upload_id/confirm", sameOriginMutation(), s.handleFileUploadDecision)
	group.DELETE("/hosts/:host_id/files/uploads/:upload_id", sameOriginMutation(), s.handleFileUploadDecision)
	group.POST("/hosts/:host_id/files/transfer", sameOriginMutation(), s.handleSpaceAssetTransfer)
	group.POST("/hosts/:host_id/files/mkdir", sameOriginMutation(), s.handleFiles)
}

// Uploads have their own body limit; the JSON mutation middleware is intentionally
// not used because it limits all request bodies to 128 KiB.
func fileUploadOrigin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if origin := c.GetHeader("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, c.Request.Host) {
				c.AbortWithStatusJSON(403, gin.H{"error": "不允许跨来源上传"})
				return
			}
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, fileaccess.MaxSize)
	}
}

func fileError(c *gin.Context, err error) {
	status, message, code := fileErrorDetail(err)
	if code == "agent_updating" && strings.HasSuffix(c.FullPath(), "/download") && c.GetHeader("Sec-Fetch-Mode") == "navigate" {
		c.String(status, "%s", message)
		return
	}
	if code != "" {
		c.JSON(status, gin.H{"error": message, "code": code})
		return
	}
	c.JSON(status, gin.H{"error": message})
}

func fileErrorDetail(err error) (int, string, string) {
	if errors.Is(err, auth.ErrAuditUnavailable) {
		return 503, auth.ErrAuditUnavailable.Error(), "audit_unavailable"
	}
	if errors.Is(err, fileaccess.ErrUnconfirmed) || errors.Is(err, fileaccess.ErrResultAudit) {
		return http.StatusBadRequest, err.Error(), "outcome_unknown"
	}
	if errors.Is(err, agentapi.ErrAgentUpdating) {
		return 503, agentapi.ErrAgentUpdating.Error(), "agent_updating"
	}
	status := http.StatusBadRequest
	if errors.Is(err, authz.ErrDenied) || os.IsPermission(err) {
		status = http.StatusForbidden
	} else if errors.Is(err, fileaccess.ErrExists) || errors.Is(err, fileaccess.ErrNameExists) || errors.Is(err, fileaccess.ErrChanged) {
		status = http.StatusConflict
	}
	// Avoid forwarding remote filesystem/server errors which may contain details
	// outside the requested path. Known platform errors retain actionable wording.
	message := "文件访问失败，请检查路径、系统权限与连接状态；传输中断后请刷新核实"
	if errors.Is(err, fileaccess.ErrNameExists) || errors.Is(err, fileaccess.ErrChanged) || errors.Is(err, fileaccess.ErrText) || errors.Is(err, fileaccess.ErrUnsupported) || errors.Is(err, fileaccess.ErrMetadata) || errors.Is(err, fileaccess.ErrCrossDevice) || errors.Is(err, fileaccess.ErrUnconfirmed) || errors.Is(err, fileaccess.ErrResultAudit) || errors.Is(err, fileaccess.ErrCopyPublishUnsupported) {
		message = err.Error()
	}
	if os.IsPermission(err) {
		message = "远端账号无权执行此文件操作"
	}
	if errors.Is(err, fileaccess.ErrTextUnsupported) {
		message = err.Error()
	}
	if errors.Is(err, fileaccess.ErrExists) || errors.Is(err, fileaccess.ErrInvalid) || errors.Is(err, fileaccess.ErrUnavailable) || errors.Is(err, authz.ErrDenied) {
		message = err.Error()
	}
	return status, message, ""
}

func fileTarget(c *gin.Context) (fileaccess.Target, bool) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return fileaccess.Target{}, false
	}
	target := fileaccess.Target{Host: host, Agent: c.Query("agent_id")}
	if raw := c.Query("connection_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			fileError(c, fileaccess.ErrInvalid)
			return fileaccess.Target{}, false
		}
		target.Connection = idgen.ID(id)
	}
	if (target.Connection > 0) == (target.Agent != "") {
		fileError(c, fileaccess.ErrInvalid)
		return fileaccess.Target{}, false
	}
	return target, true
}

func (s *Server) handleFiles(c *gin.Context) {
	target, ok := fileTarget(c)
	if !ok {
		return
	}
	host := target.Host
	// A submitted Agent identity must actually belong to this asset.
	if target.Agent != "" {
		actual, err := s.inventory.HostIDByAgent(c.Request.Context(), target.Agent)
		if err != nil || actual != host {
			fileError(c, authz.ErrDenied)
			return
		}
	}
	allowed, err := target.Allowed(c.Request.Context(), s.authz, actorFrom(c))
	if err != nil || !allowed {
		fileError(c, authz.ErrDenied)
		return
	}
	retained := false
	select {
	case s.fileSlots <- struct{}{}:
		defer func() {
			if !retained {
				<-s.fileSlots
			}
		}()
	default:
		c.JSON(429, gin.H{"error": "文件操作并发已满，请稍后再试"})
		return
	}
	operation := "list"
	if strings.HasSuffix(c.FullPath(), "/probe") {
		operation = "probe"
	} else if strings.HasSuffix(c.FullPath(), "/text") {
		operation = "read_text"
		if c.Request.Method == http.MethodPut {
			operation = "save_text"
		}
	} else if strings.HasSuffix(c.FullPath(), "/move-attributes") {
		operation = "move_attributes"
	} else if strings.HasSuffix(c.FullPath(), "/move") {
		operation = "move"
	} else if strings.HasSuffix(c.FullPath(), "/attributes") {
		operation = "attributes"
	} else if strings.HasSuffix(c.FullPath(), "/rename") {
		operation = "rename"
	} else if strings.HasSuffix(c.FullPath(), "/chmod") {
		operation = "chmod"
	} else if strings.HasSuffix(c.FullPath(), "/mkdir") {
		operation = "mkdir"
	} else if c.Request.Method == http.MethodPost {
		operation = "upload"
	} else if strings.HasSuffix(c.FullPath(), "/download") {
		operation = "download"
	}
	filename := c.Query("path")
	if operation == "probe" {
		filename = ""
	} else if len(filename) > 4096 || strings.ContainsRune(filename, 0) || operation != "list" && filename == "" {
		fileError(c, fileaccess.ErrInvalid)
		return
	}
	if operation == "upload" && (c.Request.ContentLength < 0 || c.Request.ContentLength > fileaccess.MaxSize || (c.Query("overwrite") != "" && c.Query("overwrite") != "true")) {
		fileError(c, fileaccess.ErrInvalid)
		return
	}
	var newName, version, content, destination string
	var mode uint32
	if operation == "move" {
		var request struct {
			Destination string `json:"destination"`
			Version     string `json:"version"`
		}
		if c.ShouldBindJSON(&request) != nil || request.Version == "" || len(request.Version) > 8192 || len(request.Destination) > 4096 || !path.IsAbs(request.Destination) || strings.ContainsRune(request.Destination, 0) || !fileaccess.ValidName(path.Base(request.Destination)) {
			fileError(c, fileaccess.ErrInvalid)
			return
		}
		destination, version = request.Destination, request.Version
		target = target.WithChange(destination, "")
	}
	if operation == "rename" || operation == "chmod" {
		var request struct {
			Name        string  `json:"name"`
			Version     string  `json:"version"`
			Permissions *uint32 `json:"permissions"`
		}
		if c.ShouldBindJSON(&request) != nil || request.Version == "" || len(request.Version) > 8192 || operation == "rename" && !fileaccess.ValidName(request.Name) || operation == "chmod" && (request.Permissions == nil || *request.Permissions > 07777) {
			fileError(c, fileaccess.ErrInvalid)
			return
		}
		newName, version = request.Name, request.Version
		if request.Permissions != nil {
			mode = *request.Permissions
		}
	}
	if operation == "save_text" {
		version = c.GetHeader("If-Match")
		if version == "" || len(version) > 8192 || c.Request.ContentLength > fileaccess.MaxTextSize {
			fileError(c, fileaccess.ErrInvalid)
			return
		}
		data, err := io.ReadAll(io.LimitReader(c.Request.Body, fileaccess.MaxTextSize+1))
		if err != nil || int64(len(data)) > fileaccess.MaxTextSize {
			fileError(c, fileaccess.ErrText)
			return
		}
		content = string(data)
	}
	if operation == "mkdir" {
		var request struct {
			Name string `json:"name"`
		}
		if c.ShouldBindJSON(&request) != nil || !fileaccess.ValidName(request.Name) {
			fileError(c, fileaccess.ErrInvalid)
			return
		}
		filename = path.Join(filename, request.Name)
		if len(filename) > 4096 {
			fileError(c, fileaccess.ErrInvalid)
			return
		}
	}
	if operation == "rename" {
		target = target.WithChange(path.Join(path.Dir(filename), newName), "")
	}
	if operation == "chmod" {
		target = target.WithChange("", fmt.Sprintf("%04o", mode))
	}
	budget := 30 * time.Minute
	if operation == "probe" {
		budget = 8 * time.Second
	} else if operation != "upload" && operation != "download" {
		budget = 20 * time.Second
	}
	parent := c.Request.Context()
	if operation == "upload" && target.Connection > 0 {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	requestBody := c.Request.Body
	stopOnHTTP := func() { cancel() }
	if operation == "upload" && target.Connection > 0 {
		// Keep the authorized transport alive long enough to clean a partial stage
		// after an HTTP body interruption. Revocation still cancels the lease itself.
		stopOnHTTP = func() { _ = requestBody.Close() }
	}
	stopHTTP := context.AfterFunc(c.Request.Context(), stopOnHTTP)
	defer func() {
		stopHTTP()
		if !retained {
			cancel()
		}
	}()
	service := &fileaccess.Service{Inventory: s.inventory, Hub: s.hub, SSH: s.ssh, Authz: s.authz, Audit: s.auth}
	var session *fileaccess.Session
	lease, release, err := s.beginTargetSession(ctx, c, host, target.Action(), target.Connection, func(lease context.Context) error {
		var openErr error
		session, openErr = service.Open(lease, actorFrom(c), target, operation, filename)
		return openErr
	})
	if err != nil {
		fileError(c, err)
		return
	}
	defer func() {
		if !retained {
			release()
			session.Close()
		}
	}()
	if operation == "probe" {
		if err := session.Finish(operation, "", lease.Err()); err != nil {
			fileError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
		return
	}
	rawWriter := c.Writer.(interface{ Unwrap() http.ResponseWriter }).Unwrap()
	responseControl := http.NewResponseController(rawWriter)
	body := c.Request.Body
	stopBody := context.AfterFunc(lease, func() {
		_ = responseControl.SetReadDeadline(time.Now())
		_ = responseControl.SetWriteDeadline(time.Now())
		body.Close()
	})
	defer stopBody()
	finish := func(operationErr error) error { return session.Finish(operation, filename, operationErr) }
	if operation == "list" {
		listing, err := session.List(filename)
		if err = finish(err); err != nil {
			fileError(c, err)
			return
		}
		listing.MoveSupported = target.Connection == 0 && s.hub.NativeMoveSupport(target.Agent)
		c.JSON(200, listing)
		return
	}
	if operation == "move_attributes" {
		attributes, err := session.MoveAttributes(filename)
		if err = finish(err); err != nil {
			fileError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(200, attributes)
		return
	}
	if operation == "move" {
		moved, err := session.Move(filename, destination, version)
		if err = finish(err); err != nil {
			fileError(c, err)
			return
		}
		c.JSON(200, gin.H{"path": moved})
		return
	}
	if operation == "attributes" || operation == "chmod" {
		var attributes *fileaccess.Attributes
		var err error
		if operation == "attributes" {
			attributes, err = session.Attributes(filename)
		} else {
			attributes, err = session.Chmod(filename, version, mode)
		}
		if err = finish(err); err != nil {
			fileError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(200, attributes)
		return
	}
	if operation == "rename" {
		destination, err := session.Rename(filename, newName, version)
		if err = finish(err); err != nil {
			fileError(c, err)
			return
		}
		c.JSON(200, gin.H{"path": destination})
		return
	}
	if operation == "save_text" {
		text, err := session.SaveText(filename, version, content)
		if err = finish(err); err != nil {
			fileError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(200, text)
		return
	}
	if operation == "read_text" {
		text, err := session.ReadText(filename)
		if err = finish(err); err != nil {
			fileError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(200, text)
		return
	}
	if operation == "mkdir" {
		if err := finish(session.Mkdir(filename)); err != nil {
			fileError(c, err)
			return
		}
		c.JSON(200, gin.H{"path": filename})
		return
	}
	if operation == "upload" {
		if target.Connection > 0 {
			n, prepared, err := session.StageUpload(filename, c.Request.Body, c.Request.ContentLength, c.Query("overwrite") == "true")
			if err != nil || prepared == nil {
				if err = finish(err); err != nil {
					fileError(c, err)
					return
				}
				c.JSON(200, gin.H{"bytes": strconv.FormatInt(n, 10)})
				return
			}
			if !stopHTTP() || lease.Err() != nil {
				_ = prepared.Cancel()
				fileError(c, finish(context.Canceled))
				return
			}
			cleanup := func(reason error) error {
				timer := time.AfterFunc(5*time.Second, session.Close)
				cleanupErr := prepared.Cancel()
				timer.Stop()
				outcome := finish(reason)
				session.Close()
				release()
				cancel()
				<-s.fileSlots
				if outcome != nil && !errors.Is(outcome, reason) {
					return outcome
				}
				if cleanupErr != nil {
					return cleanupErr
				}
				return reason
			}
			entry := s.keepFileUpload(c, target, prepared, lease, cleanup)
			retained = true
			c.Header("Cache-Control", "no-store")
			c.JSON(202, entry.response())
			return
		}
		n, err := session.Upload(filename, c.Request.Body, c.Request.ContentLength, c.Query("overwrite") == "true", c.GetHeader("If-Match"))
		if err = finish(err); err != nil {
			fileError(c, err)
			return
		}
		c.JSON(200, gin.H{"bytes": strconv.FormatInt(n, 10)})
		return
	}
	file, info, err := session.Download(filename)
	if err != nil {
		fileError(c, finish(err))
		return
	}
	defer file.Close()
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(filename)}))
	c.Header("Content-Type", "application/octet-stream")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Length", strconv.FormatInt(info.Size(), 10))
	_, err = io.CopyN(c.Writer, file, info.Size())
	if err := finish(err); err != nil {
		log.Printf("[files] download failed or audit incomplete host=%d", host)
	}
}
