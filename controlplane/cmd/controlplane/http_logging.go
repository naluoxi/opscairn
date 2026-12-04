package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

const requestIDHeader = "X-Request-ID"

type requestLogKey struct{}

type requestLog struct {
	id    string
	route string
}

// panelHTTPHandler must be installed before routes are registered. The outer
// handler also sees Gin's automatic redirects, which skip Gin middleware.
func panelHTTPHandler(engine *gin.Engine, cfg config.Server, accessOut, recoveryOut io.Writer) http.Handler {
	access := slog.New(slog.NewJSONHandler(accessOut, nil))
	recovery := slog.New(slog.NewJSONHandler(recoveryOut, nil))
	engine.Use(func(c *gin.Context) {
		entry := c.Request.Context().Value(requestLogKey{}).(*requestLog)
		if route := c.FullPath(); route != "" {
			entry.route = route
		}
	}, gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, _ any) {
		entry := c.Request.Context().Value(requestLogKey{}).(*requestLog)
		// Keep the stack and correlation ID without dumping the request or panic value.
		recovery.Error("http_panic", "request_id", entry.id, "stack", string(debug.Stack()))
		c.AbortWithStatus(http.StatusInternalServerError)
	}))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		entry := &requestLog{id: uuid.NewString(), route: "unmatched"}
		w.Header().Set(requestIDHeader, entry.id)
		response := &accessResponse{ResponseWriter: w}
		engine.ServeHTTP(response, r.WithContext(context.WithValue(r.Context(), requestLogKey{}, entry)))

		elapsed := time.Since(started)
		status := response.status
		if status == 0 {
			status = http.StatusOK
		}
		if !cfg.AccessLogAll && status < 400 {
			if elapsed < cfg.AccessLogSlowThreshold || status == http.StatusSwitchingProtocols {
				return
			}
			contentType, _, _ := strings.Cut(response.Header().Get("Content-Type"), ";")
			if strings.EqualFold(strings.TrimSpace(contentType), "text/event-stream") {
				return
			}
		}
		access.Info("http_request",
			"method", accessLogMethod(r.Method),
			"route", entry.route,
			"status", status,
			"duration_ms", float64(elapsed)/float64(time.Millisecond),
			"request_id", entry.id,
		)
	})
}

// Unknown methods are client-controlled strings.
func accessLogMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	default:
		return "OTHER"
	}
}

// accessResponse records only the final status and leaves the body unbuffered.
type accessResponse struct {
	http.ResponseWriter
	status int
}

func (w *accessResponse) WriteHeader(status int) {
	if w.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *accessResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *accessResponse) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *accessResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *accessResponse) CloseNotify() <-chan bool {
	return w.ResponseWriter.(http.CloseNotifier).CloseNotify()
}

func (w *accessResponse) Push(target string, opts *http.PushOptions) error {
	if pusher, ok := w.ResponseWriter.(http.Pusher); ok {
		return pusher.Push(target, opts)
	}
	return http.ErrNotSupported
}
