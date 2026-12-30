package runtime

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
	"github.com/naluoxi/opscairn/sandbox/internal/egress"
)

const leaseTTL = 5 * time.Minute

var errTerminationPending = errors.New("sandbox termination pending")

const (
	execdHeader        = "X-EXECD-ACCESS-TOKEN"
	gatewayRequired    = "secureAccess is currently supported only for Kubernetes sandboxes exposed through ingress.mode='gateway'. Configure ingress gateway mode or disable secureAccess."
	serverManagedToken = "Environment variable 'EXECD_ACCESS_TOKEN' cannot be set in create request when execd.auth_signing_key_file is enabled; execd access tokens are managed by the server."
)

// These two pinned 1.3.1 validation failures occur before workload creation.
// Never replay an ambiguous create, even if the response is another HTTP 400.
func rejectedOption(err error, message string) bool {
	var api *osb.APIError
	return errors.As(err, &api) && api.StatusCode == http.StatusBadRequest &&
		api.Response.Code == "SANDBOX::INVALID_PARAMETER" && api.Response.Message == message
}

func create(ctx context.Context, conn osb.ConnectionConfig, opts osb.SandboxCreateOptions, docker bool) (*osb.Sandbox, error) {
	opts.SecureAccess = !docker
	s, err := osb.CreateSandbox(ctx, conn, opts)
	if docker || !rejectedOption(err, gatewayRequired) {
		return s, err
	}
	// Direct Kubernetes endpoints have no gateway token. A server without
	// execd signing must never create an unauthenticated command listener.
	// Supply a one-time verifier without retaining access to its secret.
	opts.SecureAccess = false
	opts.Env["EXECD_ACCESS_TOKEN"] = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(randomID()+randomID())))
	s, err = osb.CreateSandbox(ctx, conn, opts)
	if !rejectedOption(err, serverManagedToken) {
		return s, err
	}
	delete(opts.Env, "EXECD_ACCESS_TOKEN")
	return osb.CreateSandbox(ctx, conn, opts)
}

func authenticatedHeader(headers map[string]string, header string) bool {
	var token, gateway string
	for k, v := range headers {
		if strings.EqualFold(k, "OPEN-SANDBOX-API-KEY") {
			return false
		}
		if strings.EqualFold(k, "OpenSandbox-Secure-Access") {
			gateway = v
		}
		if strings.EqualFold(k, header) {
			token = v
		}
	}
	// Without execd signing, 1.3.1 copies the gateway bearer token into
	// the Pod's environment. Never execute user code in that configuration.
	return strings.TrimSpace(token) != "" && token != gateway
}

type box struct {
	*osb.Sandbox
	execd   *osb.ExecdClient
	pool    []string
	network *workspace.Network
}

func owner(id string, l *lease) map[string]string {
	return map[string]string{"opscairn-volume": l.Volume, "opscairn-workspace": id}
}

func owns(id string, l *lease, info *osb.SandboxInfo) bool {
	return info != nil && info.ID != "" && info.Metadata["opscairn-volume"] == l.Volume && info.Metadata["opscairn-workspace"] == id
}

func missing(err error) bool {
	var api *osb.APIError
	return errors.As(err, &api) && api.StatusCode == http.StatusNotFound
}

// The upstream server deletes only claims it creates on that same call.
// Provision outside the sandbox lifetime and explicitly disable both defaults.
func options(image, id string, l *lease, c workspace.Config) osb.SandboxCreateOptions {
	seconds := int(leaseTTL.Seconds())
	no := false
	return osb.SandboxCreateOptions{
		Image: image, Metadata: owner(id, l), TimeoutSeconds: &seconds, ReadyTimeout: 90 * time.Second,
		ResourceLimits: osb.ResourceLimits{"cpu": fmt.Sprint(c.CPU), "memory": fmt.Sprintf("%dMi", c.MemoryMiB)},
		// execd captures foreground streams in temporary files. Keep them on
		// bounded tmpfs. Each unprivileged command sets its own TMPDIR on disk.
		Env: map[string]string{"TMPDIR": "/dev/shm"},
		Volumes: []osb.Volume{{Name: "workspace", MountPath: "/workspace", PVC: &osb.PVC{
			ClaimName: "opscairn-" + l.Volume, CreateIfNotExists: &no, DeleteOnSandboxTermination: &no,
		}}},
	}
}

// retire also handles a lost Create response. A filtered result alone is not
// sufficient authority to delete. Verify both ownership markers before kill.
func (m *Manager) retire(ctx context.Context, id string, l *lease) error {
	if !l.Provisioning && l.ID == "" {
		return nil
	}
	if err := m.stopOwned(ctx, id, l); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	l.box = nil
	l.ID = ""
	l.Provisioning = false
	l.cpu, l.memory = 0, 0
	return m.saveLocked()
}

func (m *Manager) stopOwned(ctx context.Context, id string, l *lease) error {
	if l.ID != "" {
		if err := m.stop(ctx, id, l, l.ID); err != nil {
			return err
		}
	}
	if !l.Provisioning {
		return nil
	}
	results, err := m.sdk.ListSandboxInfos(ctx, osb.ListOptions{Metadata: owner(id, l), PageSize: 100})
	if err != nil {
		return err
	}
	for _, item := range results.Items {
		if !owns(id, l, &item) {
			return errors.New("sandbox ownership mismatch")
		}
		if err := m.stop(ctx, id, l, item.ID); err != nil {
			return err
		}
	}
	if results.Pagination.HasNextPage {
		return errors.New("additional owned sandboxes pending removal")
	}
	return nil
}

func (m *Manager) stop(ctx context.Context, id string, l *lease, sandboxID string) error {
	s, err := m.sdk.GetSandboxInfo(ctx, sandboxID)
	if missing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !owns(id, l, s) || s.ID != sandboxID {
		return errors.New("sandbox ownership mismatch")
	}
	// In 1.3.1 BatchSandbox reports this pair when deletionTimestamp
	// is set. Wait for the finalizers without issuing another DELETE.
	if s.Status.State == osb.StateStopping && s.Status.Reason == "DELETING" {
		return errTerminationPending
	}
	if err := m.sdk.KillSandbox(ctx, sandboxID); err != nil && !missing(err) {
		return err
	}
	// Kubernetes termination can be asynchronous. Never attach a new runtime
	// until the old one disappears, even for a ReadWriteOnce claim.
	_, err = m.sdk.GetSandboxInfo(ctx, sandboxID)
	if missing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return errTerminationPending
}

func (m *Manager) start(ctx context.Context, id string, l *lease, c workspace.Config) (*box, error) {
	if l.box != nil {
		info, err := l.box.GetInfo(ctx)
		if err == nil && owns(id, l, info) && info.ID == l.ID && info.Status.State == osb.StateRunning {
			if err := m.verifyPolicy(ctx, l.box); err != nil {
				return nil, err
			}
			return l.box, nil
		}
		if err != nil && !missing(err) {
			return nil, err
		}
		m.mu.Lock()
		if l.active > 1 {
			m.mu.Unlock()
			return nil, errors.New("workspace is busy")
		}
		l.box = nil
		l.Provisioning = true
		l.cpu, l.memory = c.CPU, c.MemoryMiB
		err = m.saveLocked()
		m.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	if err := m.stopOwned(ctx, id, l); err != nil {
		return nil, err
	}
	storage, err := m.volume(ctx, "ensure", l)
	if err != nil {
		return nil, err
	}
	opts := options(m.config.Image, id, l, c)
	conn := m.conn
	// Docker provisions the image and waits for the egress sidecar before
	// acknowledging the create. Its readiness budget exceeds the SDK default.
	conn.RequestTimeout = 3 * time.Minute
	m.mu.Lock()
	docker := m.docker
	m.mu.Unlock()
	pool := m.config.WorkspaceCIDRs
	if docker {
		pool = storage.WorkspaceCIDRs
	}
	opts.NetworkPolicy, err = m.networkPolicy(ctx, pool)
	if err != nil {
		return nil, err
	}
	basePolicy := opts.NetworkPolicy
	opts.NetworkPolicy = egress.Request(basePolicy, c.Network)
	applyEnvironment(opts.Env, m.config.Env, docker)
	if c.Network != nil {
		presets := map[string]string{}
		for _, v := range c.Network.Variables {
			presets[v.Name] = v.Value
		}
		applyEnvironment(opts.Env, presets, docker)
	}
	if docker {
		// Docker does not support secureAccess in 1.3.1. Use the execd verifier
		// and a one-time, per-runtime secret. The workload sees only the hash.
		token := randomID() + randomID()
		opts.Env["EXECD_ACCESS_TOKEN"] = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(token)))
		conn.Headers = map[string]string{execdHeader: token}
	}
	s, err := create(ctx, conn, opts, docker)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	l.ID = s.ID()
	l.Provisioning = false
	err = m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	sidecar, err := s.GetEndpoint(ctx, osb.DefaultEgressPort)
	if err != nil || !coversEndpoint(ctx, basePolicy, sidecar.Endpoint) || !authenticatedHeader(sidecar.Headers, "OPENSANDBOX-EGRESS-AUTH") {
		return nil, errPolicy
	}
	b := &box{Sandbox: s, pool: pool, network: c.Network}
	if err := m.verifyPolicy(ctx, b); err != nil {
		return nil, err
	}
	ep, err := s.GetEndpoint(ctx, osb.DefaultExecdPort)
	if err != nil {
		return nil, err
	}
	if !coversEndpoint(ctx, basePolicy, ep.Endpoint) {
		return nil, errPolicy
	}
	base := ep.Endpoint
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = conn.Protocol + "://" + base
	}
	headers := ep.Headers
	if docker {
		headers = conn.Headers
	} else if !authenticatedHeader(headers, execdHeader) {
		return nil, errors.New("OpenSandbox endpoint authentication unavailable")
	}
	b.execd = osb.NewExecdClient(base, "", osb.WithHeaders(headers), osb.WithHTTPClient(conn.HTTPClient))
	setup, err := s.RunCommandWithOpts(ctx, command(ctx, "/bin/mkdir", "-p", "--", "/workspace/.tmp"), nil)
	if err != nil || setup.ExitCode == nil || *setup.ExitCode != 0 {
		return nil, errVolume
	}
	// Startup may still fail after mounting a fresh volume. Until this
	// checkpoint no user operation has been dispatched to it, so maintenance
	// can safely reclaim the allocation even after a crash.
	m.mu.Lock()
	defer m.mu.Unlock()
	if !l.Prepared {
		l.Prepared = true
		if err := m.saveLocked(); err != nil {
			l.Prepared = false
			return nil, err
		}
	}
	l.box = b
	l.renewed = time.Now()
	return b, nil
}
