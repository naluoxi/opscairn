package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func TestPanelHTTPAccessLogs(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(fmt.Sprintf("all=%t", all), func(t *testing.T) {
			var access, recovery bytes.Buffer
			cfg := config.Default().Server
			cfg.AccessLogAll = all
			cfg.AccessLogSlowThreshold = 100 * time.Millisecond
			engine := gin.New()
			handler := panelHTTPHandler(engine, cfg, &access, &recovery)
			engine.GET("/api/hosts", func(c *gin.Context) { c.Status(http.StatusOK) })
			engine.GET("/api/hosts/:id/smart", func(c *gin.Context) {
				time.Sleep(2 * cfg.AccessLogSlowThreshold)
				c.Status(http.StatusOK)
			})
			engine.GET("/api/auth/github/callback", func(c *gin.Context) {
				c.Redirect(http.StatusFound, "/login")
			})
			engine.POST("/api/fail/:id", func(c *gin.Context) {
				raw, err := c.GetRawData()
				if err != nil {
					t.Error(err)
				}
				panic(string(raw))
			})

			for _, tc := range []struct {
				method, path, route string
				status              int
				alwaysLog           bool
			}{
				{"GET", "/api/hosts", "/api/hosts", 200, false},
				{"GET", "/api/hosts/private-id/smart?key=private-query", "/api/hosts/:id/smart", 200, true},
				{"GET", "/api/private-id?key=private-query", "unmatched", 404, true},
				{"private-method", "/api/private-id", "unmatched", 404, true},
				{"GET", "/api/hosts/?key=private-query", "unmatched", 301, false},
				{"GET", "/api/auth/github/callback?code=private-query", "/api/auth/github/callback", 302, false},
				{"POST", "/api/fail/private-id?key=private-query", "/api/fail/:id", 500, true},
			} {
				t.Run(tc.method+" "+tc.route, func(t *testing.T) {
					access.Reset()
					recovery.Reset()
					req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("private-body"))
					req.Header.Set("Cookie", "private-cookie")
					req.Header.Set("Authorization", "private-authorization")
					req.Header.Set(requestIDHeader, "private-header")
					req.RemoteAddr = "192.0.2.20:1234"
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					if rec.Code != tc.status {
						t.Fatalf("HTTP status = %d, want %d", rec.Code, tc.status)
					}
					id := rec.Header().Get(requestIDHeader)
					if _, err := uuid.Parse(id); err != nil {
						t.Fatalf("request ID is not a generated UUID: %q", id)
					}
					if all || tc.alwaysLog {
						fields := accessLogFields(t, &access)
						method := tc.method
						if method == "private-method" {
							method = "OTHER"
						}
						if fields["method"] != method || fields["route"] != tc.route ||
							fields["status"] != float64(tc.status) || fields["request_id"] != id {
							t.Fatalf("unexpected access log: %s", &access)
						}
						if tc.status == 200 && tc.alwaysLog && fields["duration_ms"].(float64) < 100 {
							t.Fatal("slow request duration was not recorded")
						}
					} else if access.Len() != 0 {
						t.Fatalf("unexpected access log: %s", &access)
					}
					if tc.status == 500 {
						var fields map[string]any
						if err := json.Unmarshal(recovery.Bytes(), &fields); err != nil {
							t.Fatal(err)
						}
						if fields["msg"] != "http_panic" || fields["request_id"] != id || fields["stack"] == "" {
							t.Fatal("recovery lost the stack or request ID")
						}
					}
					for _, secret := range []string{"private-", "192.0.2.20", "Cookie", "Authorization"} {
						if strings.Contains(access.String(), secret) || strings.Contains(recovery.String(), secret) {
							t.Fatalf("request data appeared in logs: %q", secret)
						}
					}
				})
			}
		})
	}
}

func TestPanelHTTPStreamingAccessLogs(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(fmt.Sprintf("all=%t", all), func(t *testing.T) {
			var access, recovery bytes.Buffer
			cfg := config.Default().Server
			cfg.AccessLogAll = all
			cfg.AccessLogSlowThreshold = 25 * time.Millisecond
			engine := gin.New()
			handler := panelHTTPHandler(engine, cfg, &access, &recovery)
			readyToClose := make(chan struct{})
			engine.GET("/events", func(c *gin.Context) {
				c.Header("Content-Type", "text/event-stream; charset=utf-8")
				controller := http.NewResponseController(c.Writer)
				if err := controller.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
					t.Error(err)
				}
				_, _ = fmt.Fprint(c.Writer, "data: fixture\n\n")
				if err := controller.Flush(); err != nil {
					t.Error(err)
				}
				select {
				case <-readyToClose:
				case <-c.Request.Context().Done():
				}
			})
			engine.GET("/ws", func(c *gin.Context) {
				conn, err := websocket.Accept(c.Writer, c.Request, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.CloseNow()
				_ = conn.Write(c.Request.Context(), websocket.MessageText, []byte("fixture"))
				time.Sleep(2 * cfg.AccessLogSlowThreshold)
			})
			finished := make(chan struct{}, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(w, r)
				finished <- struct{}{}
			}))
			defer server.Close()
			defer close(readyToClose)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/events", nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if frame, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil || frame != "data: fixture\n" {
				t.Fatalf("SSE did not flush before the handler finished: %q, %v", frame, err)
			}
			time.Sleep(2 * cfg.AccessLogSlowThreshold)
			// Cancel this request to let the server return while leaving the fixture
			// channel available as a cleanup path for a failing test.
			res.Body.Close()
			assertStreamLog(t, ctx, finished, &access, all, "/events", 200, res.Header.Get(requestIDHeader))

			conn, upgrade, err := websocket.Dial(ctx, server.URL+"/ws", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			if _, data, err := conn.Read(ctx); err != nil || string(data) != "fixture" {
				t.Fatalf("WebSocket frame = %q, %v", data, err)
			}
			assertStreamLog(t, ctx, finished, &access, all, "/ws", 101, upgrade.Header.Get(requestIDHeader))
			if recovery.Len() != 0 {
				t.Fatalf("stream panicked: %s", &recovery)
			}
		})
	}
}

func assertStreamLog(t *testing.T, ctx context.Context, finished <-chan struct{}, access *bytes.Buffer, all bool, route string, status int, id string) {
	t.Helper()
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("stream handler did not finish")
	}
	if !all {
		if access.Len() != 0 {
			t.Fatalf("stream lifetime was classified as a slow request: %s", access)
		}
		return
	}
	fields := accessLogFields(t, access)
	if fields["route"] != route || fields["status"] != float64(status) || id == "" || fields["request_id"] != id ||
		fields["duration_ms"].(float64) < 25 {
		t.Fatalf("unexpected stream access log: %s", access)
	}
	access.Reset()
}

func accessLogFields(t *testing.T, access *bytes.Buffer) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(access.Bytes(), &fields); err != nil {
		t.Fatalf("expected one JSON access log: %v (%s)", err, access)
	}
	ts, ok := fields["time"].(string)
	if !ok {
		t.Fatal("access log has no timestamp")
	}
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		t.Fatal(err)
	}
	if fields["msg"] != "http_request" || len(fields) != 8 {
		t.Fatalf("unexpected access log fields: %s", access)
	}
	return fields
}
