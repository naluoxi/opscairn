package dockermanager

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	"github.com/naluoxi/opscairn/proto/dockermanagement"
)

// Manager never accepts a caller-provided endpoint: only the Agent operator can
// configure this socket. A mounted socket works identically inside a container.
type Manager struct {
	Host string

	statusMu      sync.Mutex
	status        dockermanagement.Response
	statusExpires time.Time
}

const (
	availableStatusTTL = time.Minute
	missingStatusTTL   = 30 * time.Second
)

func (m *Manager) cachedStatus() (dockermanagement.Response, bool) {
	m.statusMu.Lock()
	defer m.statusMu.Unlock()
	return m.status, time.Now().Before(m.statusExpires)
}

func (m *Manager) rememberStatus(response dockermanagement.Response) dockermanagement.Response {
	now := time.Now()
	response.SampledAt = now.UTC().Format(time.RFC3339Nano)
	ttl := availableStatusTTL
	if response.Code == "socket_missing" {
		ttl = missingStatusTTL
	}
	m.statusMu.Lock()
	defer m.statusMu.Unlock()
	m.status = response
	m.statusExpires = now.Add(ttl)
	return response
}

func (m *Manager) observeListStatus(code string) {
	if code == "socket_missing" {
		m.rememberStatus(dockermanagement.Response{Code: code, Done: true})
		return
	}
	m.statusMu.Lock()
	defer m.statusMu.Unlock()
	if code != "" || m.status.Code == "socket_missing" {
		m.statusExpires = time.Time{}
	}
}

func clean(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
	runes := []rune(value)
	if len(runes) > 240 {
		return string(runes[:240])
	}
	return value
}

func socketHost(configured string) (string, string) {
	if runtime.GOOS == "darwin" {
		return darwinSocketHost(configured)
	}
	if runtime.GOOS != "linux" {
		return "", "unsupported"
	}
	if configured == "" {
		configured = "unix:///var/run/docker.sock"
	}
	if strings.HasPrefix(configured, "/") {
		configured = "unix://" + configured
	}
	if !strings.HasPrefix(configured, "unix:///") || strings.ContainsRune(configured, 0) {
		return "", "invalid_socket"
	}
	return checkSocketHost(configured)
}

func darwinSocketHost(configured string) (string, string) {
	const systemSocket = "unix:///var/run/docker.sock"
	home, err := os.UserHomeDir()
	userSocket := ""
	if err == nil && filepath.IsAbs(home) {
		userSocket = "unix://" + filepath.Join(home, ".docker", "run", "docker.sock")
	}
	if strings.HasPrefix(configured, "/") {
		configured = "unix://" + configured
	}
	switch configured {
	case "", systemSocket:
		if userSocket != "" {
			if host, code := checkSocketHost(userSocket); code != "socket_missing" {
				return host, code
			}
		}
		return checkSocketHost(systemSocket)
	case userSocket:
		return checkSocketHost(userSocket)
	default:
		return "", "invalid_socket"
	}
}

func checkSocketHost(configured string) (string, string) {
	filename := strings.TrimPrefix(configured, "unix://")
	info, err := os.Stat(filename)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return "", "permission_denied"
		}
		// A missing socket does not prove Docker is uninstalled or stopped.
		if errors.Is(err, os.ErrNotExist) {
			return "", "socket_missing"
		}
		return "", "unavailable"
	}
	if info.Mode()&os.ModeSocket == 0 {
		return "", "invalid_socket"
	}
	return configured, ""
}

func resultCode(err error, mutation bool) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, os.ErrPermission) {
		return "permission_denied"
	}
	if errdefs.IsNotFound(err) {
		return "not_found"
	}
	if errdefs.IsUnauthorized(err) || errdefs.IsPermissionDenied(err) {
		return "permission_denied"
	}
	if errdefs.IsConflict(err) {
		return "conflict"
	}
	if mutation {
		return "outcome_unknown"
	}
	return "unavailable"
}

func (m *Manager) Serve(ctx context.Context, connection net.Conn) {
	defer connection.Close()
	_ = connection.SetReadDeadline(time.Now().Add(10 * time.Second))
	var request dockermanagement.Request
	decoder := json.NewDecoder(io.LimitReader(connection, dockermanagement.MaxRequestBytes))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || !request.Valid() {
		return
	}
	_ = connection.SetReadDeadline(time.Time{})
	duration := 30 * time.Second
	if request.Operation == "logs" {
		duration = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { connection.Close() })
	defer stop()
	encoder := json.NewEncoder(connection)
	encoder.SetEscapeHTML(false)
	send := func(response dockermanagement.Response) error {
		if response.SampledAt == "" {
			response.SampledAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		_ = connection.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return encoder.Encode(response)
	}
	peerClosed := make(chan struct{})
	go func() { var ack [1]byte; _, _ = connection.Read(ack[:]); close(peerClosed); cancel() }()
	finish := func(response dockermanagement.Response) {
		if send(response) == nil {
			select {
			case <-peerClosed:
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}
	if request.Operation == "status" {
		if response, ok := m.cachedStatus(); ok {
			finish(response)
			return
		}
		finishStatus := finish
		finish = func(response dockermanagement.Response) {
			if response.Code == "" || response.Code == "socket_missing" {
				response = m.rememberStatus(response)
			}
			finishStatus(response)
		}
	}
	if request.Operation == "list" {
		finishList := finish
		finish = func(response dockermanagement.Response) {
			m.observeListStatus(response.Code)
			finishList(response)
		}
	}
	host, code := socketHost(m.Host)
	if code != "" {
		finish(dockermanagement.Response{Code: code, Done: true})
		return
	}
	// Keep the original dial errno: the SDK formats local EACCES without
	// preserving its error chain. Never classify permissions from error text.
	var dialMu sync.Mutex
	var dialErr error
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", strings.TrimPrefix(host, "unix://"))
		dialMu.Lock()
		dialErr = err
		dialMu.Unlock()
		return conn, err
	}
	api, err := client.New(client.WithHost(host), client.WithAPIVersionNegotiation(), client.WithDialContext(dial))
	if err != nil {
		finish(dockermanagement.Response{Code: "unavailable", Done: true})
		return
	}
	defer api.Close()
	response := dockermanagement.Response{Done: true}
	self := agentContainerID()
	switch request.Operation {
	case "status":
		version, e := api.ServerVersion(ctx, client.ServerVersionOptions{})
		err = e
		if e == nil {
			response.Version = clean(version.Version)
		}
	case "list", "query":
		options := client.ContainerListOptions{All: true, Limit: dockermanagement.MaxContainers + 1}
		if request.Operation == "query" && request.ID != "" {
			options.Filters = client.Filters{"id": {request.ID: true}}
		}
		items, e := api.ContainerList(ctx, options)
		err = e
		if e == nil {
			response.Truncated = len(items.Items) > dockermanagement.MaxContainers
			for i, item := range items.Items {
				if i == dockermanagement.MaxContainers {
					break
				}
				if !dockermanagement.ValidID(item.ID) || (request.Operation == "query" && request.ID != "" && item.ID != request.ID) {
					response.Code = "invalid_response"
					response.Containers = nil
					break
				}
				name := item.ID[:12]
				if len(item.Names) > 0 {
					name = strings.TrimPrefix(item.Names[0], "/")
				}
				health := "unknown"
				if item.Health != nil {
					health = string(item.Health.Status)
				} else if request.Operation == "list" {
					// Older Engines omit structured health in list responses.
					// Inspect only for this missing field; never infer health from text.
					inspected, inspectErr := api.ContainerInspect(ctx, item.ID, client.ContainerInspectOptions{})
					if inspectErr == nil && inspected.Container.State != nil {
						health = "not_configured"
						if inspected.Container.State.Health != nil {
							health = string(inspected.Container.State.Health.Status)
						}
					}
				}
				fact := dockermanagement.Container{ID: item.ID, Name: clean(name), State: string(item.State), Health: health}
				if request.Operation == "list" {
					fact.Image = clean(item.Image)
					fact.AgentSelf = self != "" && item.ID == self
				}
				response.Containers = append(response.Containers, fact)
			}
			if request.Operation == "query" && request.ID != "" && response.Code == "" {
				if len(response.Containers) != 1 {
					response.Code = "not_found"
				} else {
					response.Container = &response.Containers[0]
				}
				response.Containers = nil
			}
		}
	default:
		item, e := api.ContainerInspect(ctx, request.ID, client.ContainerInspectOptions{})
		if e != nil {
			err = e
			break
		}
		if item.Container.ID != request.ID {
			response.Code = "changed"
			break
		}
		if item.Container.Config == nil {
			response.Code = "invalid_response"
			break
		}
		state, health := "unknown", "not_configured"
		if item.Container.State != nil {
			state = string(item.Container.State.Status)
			if item.Container.State.Health != nil {
				health = string(item.Container.State.Health.Status)
			}
		}
		response.Container = &dockermanagement.Container{ID: request.ID, Name: clean(strings.TrimPrefix(item.Container.Name, "/")), Image: clean(item.Container.Config.Image), State: state, Health: health, AgentSelf: self != "" && request.ID == self}
		timeout := 10
		switch request.Operation {
		case "start":
			_, err = api.ContainerStart(ctx, request.ID, client.ContainerStartOptions{})
		case "stop":
			_, err = api.ContainerStop(ctx, request.ID, client.ContainerStopOptions{Timeout: &timeout})
		case "restart":
			_, err = api.ContainerRestart(ctx, request.ID, client.ContainerRestartOptions{Timeout: &timeout})
		case "logs":
			response.Container = nil
			var body io.ReadCloser
			body, err = api.ContainerLogs(ctx, request.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Timestamps: true, Tail: strconv.Itoa(request.Tail), Follow: request.Follow})
			if err != nil {
				break
			}
			defer body.Close()
			writer := &logWriter{send: send, remaining: dockermanagement.MaxLogBytes}
			if item.Container.Config.Tty {
				_, err = io.Copy(writer, body)
			} else {
				err = copyLogs(writer, body)
			}
			if errors.Is(err, errLogLimit) {
				response.Truncated = true
				err = nil
			}
		}
	}
	if err != nil && client.IsErrConnectionFailed(err) {
		dialMu.Lock()
		if errors.Is(dialErr, os.ErrPermission) {
			response.Code = "permission_denied"
		}
		dialMu.Unlock()
	}
	if response.Code == "" {
		response.Code = resultCode(err, request.Operation == "start" || request.Operation == "stop" || request.Operation == "restart")
	}
	finish(response)
}

var errLogLimit = errors.New("log limit")

type logWriter struct {
	mu        sync.Mutex
	send      func(dockermanagement.Response) error
	remaining int
}

func (w *logWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	original := len(data)
	for len(data) > 0 {
		if w.remaining == 0 {
			return original - len(data), errLogLimit
		}
		size := min(len(data), 16<<10, w.remaining)
		if err := w.send(dockermanagement.Response{Chunk: strings.ToValidUTF8(string(data[:size]), "�")}); err != nil {
			return original - len(data), err
		}
		w.remaining -= size
		data = data[size:]
	}
	return original, nil
}

// Decode Docker's multiplexed stdout/stderr frames without allocating a frame-sized
// buffer. Both raw framing and decoded output remain bounded.
func copyLogs(writer io.Writer, reader io.Reader) error {
	var header [8]byte
	for {
		_, err := io.ReadFull(reader, header[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		size := int64(binary.BigEndian.Uint32(header[4:]))
		if header[0] > 2 || header[1] != 0 || header[2] != 0 || header[3] != 0 {
			return errors.New("invalid log frame")
		}
		if size > dockermanagement.MaxLogBytes {
			return errLogLimit
		}
		if _, err := io.CopyN(writer, reader, size); err != nil {
			return err
		}
	}
}
