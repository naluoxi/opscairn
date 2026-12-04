package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const uploadConfirmationTTL = 5 * time.Minute

type pendingFileUpload struct {
	mu        sync.Mutex
	id        string
	revision  string
	actor     idgen.ID
	login     [32]byte
	target    fileaccess.Target
	prepared  *fileaccess.StagedUpload
	expires   time.Time
	done      bool
	timer     *time.Timer
	stopLease func() bool
	finish    func(error) error
}

type uploadConfirmation struct {
	ID          string                    `json:"id"`
	Revision    string                    `json:"revision"`
	Path        string                    `json:"path"`
	Original    fileaccess.FileProperties `json:"original"`
	Replacement fileaccess.FileProperties `json:"replacement"`
	ExpiresAt   time.Time                 `json:"expires_at"`
}

func (p *pendingFileUpload) response() gin.H {
	original, replacement := p.prepared.Properties()
	return gin.H{"confirmation": uploadConfirmation{ID: p.id, Revision: p.revision, Path: p.prepared.Path, Original: original, Replacement: replacement, ExpiresAt: p.expires}}
}

func (s *Server) keepFileUpload(c *gin.Context, target fileaccess.Target, prepared *fileaccess.StagedUpload, lease context.Context, finish func(error) error) *pendingFileUpload {
	cookie, _ := c.Cookie(sessionCookie)
	expires := time.Now().Add(uploadConfirmationTTL)
	if deadline, ok := lease.Deadline(); ok && deadline.Before(expires) {
		expires = deadline
	}
	entry := &pendingFileUpload{id: uuid.NewString(), revision: uuid.NewString(), actor: actorFrom(c).ID, login: sha256.Sum256([]byte(cookie)), target: target, prepared: prepared, expires: expires, finish: finish}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	s.fileUploadsMu.Lock()
	if s.fileUploads == nil {
		s.fileUploads = make(map[string]*pendingFileUpload)
	}
	s.fileUploads[entry.id] = entry
	s.fileUploadsMu.Unlock()
	// The entry keeps its existing file slot, authorized lease and SFTP transport.
	// It is bounded by the original request budget and a five-minute decision TTL.
	entry.timer = time.AfterFunc(time.Until(expires), func() { s.closeFileUpload(entry, context.DeadlineExceeded) })
	entry.stopLease = context.AfterFunc(lease, func() { s.closeFileUpload(entry, context.Canceled) })
	return entry
}

func (s *Server) finishFileUploadLocked(entry *pendingFileUpload, reason error) error {
	if entry.done {
		return errors.New("上传确认已结束")
	}
	entry.done = true
	if entry.timer != nil {
		entry.timer.Stop()
	}
	if entry.stopLease != nil {
		entry.stopLease()
	}
	s.fileUploadsMu.Lock()
	delete(s.fileUploads, entry.id)
	s.fileUploadsMu.Unlock()
	return entry.finish(reason)
}

func (s *Server) closeFileUpload(entry *pendingFileUpload, reason error) {
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if !entry.done {
		_ = s.finishFileUploadLocked(entry, reason)
	}
}

func (s *Server) handleFileUploadDecision(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	s.fileUploadsMu.Lock()
	entry := s.fileUploads[c.Param("upload_id")]
	s.fileUploadsMu.Unlock()
	if entry == nil {
		c.JSON(410, gin.H{"error": "上传确认已过期或已结束，请重新上传"})
		return
	}
	cookie, _ := c.Cookie(sessionCookie)
	login := sha256.Sum256([]byte(cookie))
	if entry.actor != actorFrom(c).ID || entry.target.Host != host || subtle.ConstantTimeCompare(entry.login[:], login[:]) != 1 {
		fileError(c, authz.ErrDenied)
		return
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.done || !time.Now().Before(entry.expires) {
		if !entry.done {
			_ = s.finishFileUploadLocked(entry, context.DeadlineExceeded)
		}
		c.JSON(410, gin.H{"error": "上传确认已过期或已结束，请重新上传"})
		return
	}
	allowed, err := entry.target.Allowed(c.Request.Context(), s.authz, actorFrom(c))
	if err != nil || !allowed {
		_ = s.finishFileUploadLocked(entry, authz.ErrDenied)
		fileError(c, authz.ErrDenied)
		return
	}
	if c.Request.Method == http.MethodDelete {
		if err := s.finishFileUploadLocked(entry, context.Canceled); err != nil && !errors.Is(err, context.Canceled) {
			fileError(c, err)
			return
		}
		c.Status(204)
		return
	}
	var request struct {
		Revision string `json:"revision"`
	}
	if c.ShouldBindJSON(&request) != nil || request.Revision == "" {
		fileError(c, fileaccess.ErrInvalid)
		return
	}
	// An old decision never authorizes a newly measured attribute difference.
	changed, err := entry.prepared.Verify()
	if err != nil {
		_ = s.finishFileUploadLocked(entry, err)
		fileError(c, err)
		return
	}
	if changed || request.Revision != entry.revision {
		entry.revision = uuid.NewString()
		c.JSON(202, entry.response())
		return
	}
	if err := entry.prepared.RecordConfirmation(); err != nil {
		_ = s.finishFileUploadLocked(entry, err)
		fileError(c, err)
		return
	}
	changed, err = entry.prepared.Commit()
	if changed && err == nil {
		entry.revision = uuid.NewString()
		c.JSON(202, entry.response())
		return
	}
	if finishErr := s.finishFileUploadLocked(entry, err); finishErr != nil {
		fileError(c, finishErr)
		return
	}
	c.JSON(200, gin.H{"bytes": strconv.FormatInt(entry.prepared.Size(), 10)})
}
