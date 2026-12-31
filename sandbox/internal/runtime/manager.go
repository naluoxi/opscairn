// Package runtime manages the Sandbox node's durable workspace leases.
package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sync"
	"time"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

type Config struct {
	WorkspaceCIDRs []string          `json:"workspace_cidrs,omitempty"`
	ControlCIDRs   []string          `json:"control_cidrs,omitempty"`
	ControlHosts   []string          `json:"-"`
	Env            map[string]string `json:"env,omitempty"`
	Endpoint       string            `json:"endpoint"`
	APIKey         string            `json:"-"`
	Image          string            `json:"image"`
	VolumeSocket   string            `json:"volume_socket"`
}

type Manager struct {
	config Config
	conn   osb.ConnectionConfig
	sdk    *osb.SandboxManager
	path   string

	mu         sync.Mutex
	state      journal
	node       workspace.Resources
	docker     bool
	configured bool
	dispatches map[string]*dispatch
}

type dispatch struct {
	count   int
	deleted bool
}

type journal struct {
	Config     workspace.Config
	Workspaces map[string]*lease
}

// A lease is journaled before the first volume or sandbox request. The two
// random identifiers are independent. Never derive a volume name from input.
type lease struct {
	Instance string
	Revision string
	Sparse   bool
	Pinned   bool
	Volume   string
	GiB      int
	LastUsed time.Time
	Deleting bool
	// Prepared is durable before the first user operation. Once true, a
	// failed restart must never cause the volume to be treated as empty.
	Prepared bool
	// Provisioning covers timeouts and disconnects with an uncertain outcome.
	Provisioning bool
	ID           string

	// gate serializes lifecycle changes. Several executions may use a live
	// sandbox concurrently. mu protects the journal and counters.
	gate        leaseGate
	active      int
	cpu, memory int
	box         *box
	renewed     time.Time
	stopWarning time.Time
}

// Lifecycle operations can wait for Pod termination. A caller waiting on
// the same lease must be able to leave immediately when its task is cancelled.
type leaseGate struct {
	once sync.Once
	held chan struct{}
}

func (g *leaseGate) slot() chan struct{} {
	g.once.Do(func() { g.held = make(chan struct{}, 1) })
	return g.held
}

func (g *leaseGate) TryLock() bool {
	select {
	case g.slot() <- struct{}{}:
		return true
	default:
		return false
	}
}

func (g *leaseGate) LockContext(ctx context.Context) bool {
	select {
	case g.slot() <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (g *leaseGate) Unlock() { <-g.held }

var validID = regexp.MustCompile("^[a-f0-9]{32}$")

func randomID() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func New(config Config, stateDir string) (*Manager, error) {
	if !validEnvironment(config.Env) {
		return nil, errors.New("invalid Workspace environment")
	}
	config.Env = maps.Clone(config.Env)
	u, err := url.Parse(config.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || (u.Scheme != "https" && (u.Scheme != "http" || !(net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost"))) ||
		config.Image == "" || config.APIKey == "" || stateDir == "" {
		return nil, errors.New("invalid OpenSandbox configuration (HTTP requires loopback)")
	}
	if len(config.WorkspaceCIDRs)+len(config.ControlCIDRs) > 128 || !validCIDRs(config.WorkspaceCIDRs) || !validCIDRs(config.ControlCIDRs) {
		return nil, errors.New("invalid network configuration")
	}
	config.ControlHosts = append(config.ControlHosts, u.Hostname())
	if config.VolumeSocket == "" {
		config.VolumeSocket = "/run/opscairn-sandbox-volume.sock"
	}
	if !filepath.IsAbs(config.VolumeSocket) {
		return nil, errors.New("volume socket must be an absolute path")
	}
	conn := osb.ConnectionConfig{
		Domain: u.Host, Protocol: u.Scheme, APIKey: config.APIKey, DisableMetrics: true,
		EndpointCacheDisabled: true, RequestTimeout: 90 * time.Second,
		HTTPClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("OpenSandbox redirects are not allowed")
		}},
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	m := &Manager{dispatches: make(map[string]*dispatch), config: config, conn: conn, sdk: osb.NewSandboxManager(conn), path: filepath.Join(stateDir, "workspaces.json")}
	data, err := os.ReadFile(m.path)
	if errors.Is(err, os.ErrNotExist) {
		m.state = journal{Config: workspace.DefaultConfig(), Workspaces: make(map[string]*lease)}
	} else if err != nil {
		return nil, err
	} else if json.Unmarshal(data, &m.state) != nil || !m.state.Config.Valid() || m.state.Workspaces == nil {
		return nil, errors.New("invalid workspace journal")
	}
	volumes := make(map[string]bool)
	for id, l := range m.state.Workspaces {
		if l == nil || !validID.MatchString(id) || !validID.MatchString(l.Volume) || volumes[l.Volume] || l.GiB < 1 || l.GiB > 1024 || l.LastUsed.IsZero() {
			return nil, errors.New("invalid workspace lease")
		}
		volumes[l.Volume] = true
		if l.Instance == "" {
			l.Instance = randomID()
		}
		if l.Revision == "" {
			l.Revision = randomID()
		}
		if !validID.MatchString(l.Instance) || !validID.MatchString(l.Revision) {
			return nil, errors.New("invalid workspace version")
		}
	}
	return m, nil
}

func (m *Manager) saveLocked() error {
	data, err := json.Marshal(m.state)
	if err != nil {
		return err
	}
	tmp := m.path + ".pending"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(tmp, m.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(m.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (m *Manager) Configure(c workspace.Config) error {
	if !c.Valid() {
		return errors.New("invalid workspace configuration")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.configured && reflect.DeepEqual(c, m.state.Config) {
		return nil
	}
	previous := m.state.Config
	m.state.Config = c
	if err := m.saveLocked(); err != nil {
		m.state.Config = previous
		m.configured = false
		return err
	}
	m.configured = true
	return nil
}

func (m *Manager) Resources() workspace.Resources {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.resourcesLocked()
}

func (m *Manager) resourcesLocked() workspace.Resources {
	r := m.node
	for _, l := range m.state.Workspaces {
		r.Volumes++
		r.ReservedGiB += l.GiB
		if l.ID != "" || l.Provisioning {
			r.Running++
		}
		r.ActiveTasks += l.active
	}
	return r
}

type volumeStatus struct {
	Usage          map[string]int64 `json:"usage"`
	WorkspaceCIDRs []string         `json:"workspace_cidrs"`
	OK             bool             `json:"ok"`
	Full           bool             `json:"full"`
	Backend        string           `json:"backend"`
	TotalMiB       int              `json:"total_mib"`
	UsedMiB        int              `json:"used_mib"`
}

var (
	errVolume = errors.New("workspace storage is unavailable")
	errFull   = errors.New("insufficient disk capacity")
	errPolicy = errors.New("egress enforcement is unavailable")
)

func (m *Manager) volume(ctx context.Context, action string, l *lease) (volumeStatus, error) {
	request := map[string]any{"action": action}
	if l != nil {
		request["id"] = l.Volume
		request["gib"] = l.GiB
		request["sparse"] = l.Sparse
	}
	return m.volumeRequest(ctx, request)
}

func (m *Manager) volumeRequest(ctx context.Context, request map[string]any) (volumeStatus, error) {
	var s volumeStatus
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "unix", m.config.VolumeSocket)
	if err != nil {
		return s, errVolume
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(150 * time.Second))
	if json.NewEncoder(conn).Encode(request) != nil || json.NewDecoder(io.LimitReader(conn, 8192)).Decode(&s) != nil || !s.OK {
		if s.Full {
			return s, errFull
		}
		return s, errVolume
	}
	return s, nil
}

func (m *Manager) probe(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	storage, err := m.volume(ctx, "status", nil)
	// Keep the latest sample for diagnostics even when readiness is lost.
	m.mu.Lock()
	r := m.node
	m.mu.Unlock()
	r.Ready = false
	if err == nil {
		r.Backend = storage.Backend
		r.DiskTotalMiB, r.DiskUsedMiB = storage.TotalMiB, storage.UsedMiB
	}
	if v, e := cpu.PercentWithContext(ctx, 0, false); e == nil && len(v) > 0 {
		r.CPUPercent = v[0]
	}
	if v, e := mem.VirtualMemoryWithContext(ctx); e == nil {
		r.MemoryTotalMiB = int(v.Total >> 20)
		r.MemoryUsedMiB = int((v.Total - v.Available) >> 20)
	}
	if err == nil && (storage.Backend == "docker" || storage.Backend == "kubernetes") && m.config.validNetwork(storage.Backend == "docker") {
		_, err = m.sdk.ListSandboxInfos(ctx, osb.ListOptions{Metadata: map[string]string{"opscairn-volume": "probe"}, PageSize: 1})
		r.Ready = err == nil
	}
	m.mu.Lock()
	m.node = r
	if r.Ready {
		m.docker = storage.Backend == "docker"
	}
	m.mu.Unlock()
}

// Run is independent of the Panel connection. Renewals and cleanup continue
// during reconnects. A stopped connector leaves only short server-side TTLs.
func (m *Manager) Run(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		m.probe(ctx)
		m.sweep(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// A cold start may have an obsolete retention period. Wait for the first
// durable Panel configuration, then keep maintaining leases across reconnects.
func (m *Manager) expiredLocked(l *lease, now time.Time) bool {
	days := m.state.Config.RetentionDays
	return !l.Pinned && m.configured && l.active == 0 && days > 0 && now.Sub(l.LastUsed) >= time.Duration(days)*24*time.Hour
}

func (m *Manager) sweep(ctx context.Context, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, l := range m.state.Workspaces {
		if !l.Deleting && l.Prepared && !m.expiredLocked(l, now) && !l.Provisioning && l.ID == "" {
			continue
		}
		if !l.gate.TryLock() {
			continue
		}
		go func() {
			defer l.gate.Unlock()
			ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			if err := m.maintain(ctx, id, l, now); ctx.Err() == nil && l.warnMaintenance(err, now) {
				slog.Warn("Workspace maintenance pending", "workspace", id)
			}
		}()
	}
}

// Called under the lease gate. Allow normal asynchronous Pod shutdown, then
// surface prolonged waits periodically until the resource disappears.
func (l *lease) warnMaintenance(err error, now time.Time) bool {
	if !errors.Is(err, errTerminationPending) {
		l.stopWarning = time.Time{}
		return err != nil
	}
	if now.Before(l.stopWarning) {
		return false
	}
	warn := !l.stopWarning.IsZero()
	l.stopWarning = now.Add(2 * time.Minute)
	return warn
}

func (m *Manager) maintain(ctx context.Context, id string, l *lease, now time.Time) error {
	m.mu.Lock()
	c := m.state.Config
	elapsed := now.Sub(l.LastUsed)
	inactive := l.active == 0
	if l.Deleting || (inactive && !l.Prepared) || m.expiredLocked(l, now) {
		return m.removeLocked(ctx, id, l, false)
	}
	idle := inactive && (elapsed >= time.Duration(c.IdleMinutes)*time.Minute || (l.box != nil && !sameRuntimeNetwork(l.box.network, c.Network)))
	m.mu.Unlock()
	if l.box == nil || idle {
		return m.retire(ctx, id, l)
	}
	if now.Sub(l.renewed) > time.Minute {
		if err := m.verifyPolicy(ctx, l.box); err != nil {
			return m.retire(ctx, id, l)
		}
		if _, err := m.sdk.RenewSandbox(ctx, l.ID, leaseTTL); err != nil {
			return err
		}
		l.renewed = now
	}
	return nil
}

// Enter with m.mu held so the retention decision and deletion intent use
// the same settings. Release m.mu before any remote operation and on return.
func (m *Manager) removeLocked(ctx context.Context, id string, l *lease, waitForPod bool) error {
	if !l.Deleting {
		l.Deleting = true
		if err := m.saveLocked(); err != nil {
			l.Deleting = false
			m.mu.Unlock()
			return err
		}
	}
	active := l.active
	m.mu.Unlock()
	if active != 0 {
		return errors.New("workspace is busy")
	}
	// Interactive deletion, like release, should outlast normal Pod termination.
	// The sweeper and detached conversations already have a durable retry queue.
	retire := m.retire
	if waitForPod {
		retire = m.retireIdle
	}
	if err := retire(ctx, id, l); err != nil {
		return err
	}
	if _, err := m.volume(ctx, "delete", l); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.state.Workspaces, id)
	return m.saveLocked()
}

func failure(code, message string) workspace.Result {
	return workspace.Result{Code: "workspace_" + code, Message: message, ExitCode: -1}
}

// Track runs in stream order, before launching the worker. A delete can
// overtake earlier workers, but the Panel cannot enqueue new work after
// detaching the volume. Keep its tombstone only until those workers drain.
func (m *Manager) Track(req workspace.Request) func() {
	id := req.WorkspaceID
	m.mu.Lock()
	d := m.dispatches[id]
	if d == nil {
		d = &dispatch{}
		m.dispatches[id] = d
	}
	d.count++
	d.deleted = d.deleted || req.Tool == "delete"
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		d.count--
		if d.count == 0 {
			delete(m.dispatches, id)
		}
	}
}

func (m *Manager) Execute(ctx context.Context, req workspace.Request, emit func(workspace.Output)) (workspace.Result, error) {
	if req.Tool == "inventory" {
		return m.inventory(ctx, req), nil
	}
	if !validID.MatchString(req.WorkspaceID) || !validateRequest(req) {
		return failure("invalid_request", "Invalid Workspace tool arguments"), nil
	}
	id := req.WorkspaceID
	switch req.Tool {
	case "pin", "unpin", "release", "remove", "remove_pinned":
		return m.manage(ctx, req), nil
	}
	l, c, res := m.acquire(ctx, id, req.Tool == "delete", req.Instance)
	if l == nil {
		if ctx.Err() != nil {
			return workspace.Result{}, ctx.Err()
		}
		return res, nil
	}
	if req.Tool == "delete" {
		defer l.gate.Unlock()
		m.mu.Lock()
		if err := m.removeLocked(ctx, id, l, false); err != nil {
			return failure("cleanup_pending", "Workspace deletion pending"), nil
		}
		return workspace.Result{}, nil
	}
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		l.active--
		l.Revision = randomID()
		l.LastUsed = time.Now()
		if err := m.saveLocked(); err != nil {
			slog.Error("Failed to save workspace lease", "workspace", id)
		}
	}()
	b, err := m.start(ctx, id, l, c)
	l.gate.Unlock()
	if err != nil {
		switch {
		case errors.Is(err, errPolicy):
			return failure("network_policy", "Cannot verify Workspace network isolation"), nil
		case errors.Is(err, errFull):
			return failure("disk_limit", "Workspace disk capacity exceeded"), nil
		case errors.Is(err, errVolume):
			return failure("storage_unavailable", "Could not mount Workspace storage"), nil
		case ctx.Err() != nil:
			return workspace.Result{}, ctx.Err()
		default:
			var api *osb.APIError
			if errors.As(err, &api) {
				slog.Warn("OpenSandbox request failed", "workspace", id, "status", api.StatusCode)
			} else {
				slog.Warn("Workspace startup failed", "workspace", id)
			}
			return failure("unavailable", "OpenSandbox could not start this Workspace"), nil
		}
	}
	cmdCtx, cancel := context.WithTimeout(ctx, time.Duration(c.TaskTimeoutSeconds)*time.Second)
	defer cancel()
	return b.execute(cmdCtx, req, emit)
}

// acquire returns a lease with its lifecycle gate held. Never hold the
// manager lock while waiting on a gate or stopping an idle runtime.
func (m *Manager) acquire(ctx context.Context, id string, remove bool, instance string) (*lease, workspace.Config, workspace.Result) {
	for {
		m.mu.Lock()
		l := m.state.Workspaces[id]
		if instance != "" && (l == nil || !l.Prepared || l.Instance != instance) {
			m.mu.Unlock()
			return nil, workspace.Config{}, staleVolume()
		}
		if l == nil {
			if remove {
				m.mu.Unlock()
				return nil, workspace.Config{}, workspace.Result{}
			}
			l = &lease{Volume: randomID(), Instance: randomID(), Sparse: m.docker && m.state.Config.Sparse}
		}
		if !l.gate.TryLock() {
			m.mu.Unlock()
			if !l.gate.LockContext(ctx) {
				return nil, workspace.Config{}, workspace.Result{}
			}
			m.mu.Lock()
			if l != m.state.Workspaces[id] {
				m.mu.Unlock()
				l.gate.Unlock()
				if remove {
					return nil, workspace.Config{}, workspace.Result{}
				}
				return nil, workspace.Config{}, failure("unavailable", "Workspace has been removed")
			}
		}
		c := m.state.Config
		if remove {
			m.mu.Unlock()
			return l, c, workspace.Result{}
		}
		// Retire stale containers under the lifecycle gate before reserving
		// against the new limits. Never interrupt a task using the old policy.
		if l.box != nil && !sameRuntimeNetwork(l.box.network, c.Network) {
			busy := l.active != 0
			m.mu.Unlock()
			if busy || m.retireIdle(ctx, id, l) != nil {
				l.gate.Unlock()
				return nil, c, failure("unavailable", "Workspace network update pending")
			}
			l.gate.Unlock()
			continue
		}
		// Keep read-only recovery available under disk pressure.
		if l.Sparse && instance == "" && m.node.DiskTotalMiB > 0 && m.node.DiskTotalMiB-m.node.DiskUsedMiB < 512 {
			m.mu.Unlock()
			l.gate.Unlock()
			return nil, c, failure("disk_limit", "Insufficient node disk space")
		}
		res, pressure := m.reserveLocked(ctx, id, l, c)
		if res.Code == "" {
			m.mu.Unlock()
			return l, c, res
		}
		l.gate.Unlock()
		if !pressure {
			m.mu.Unlock()
			return nil, c, res
		}
		key, victim := m.oldestIdleLocked(l)
		if victim == nil {
			m.mu.Unlock()
			return nil, c, res
		}
		// Another admission may already be retiring this same container.
		// Recheck the budget after it finishes instead of evicting a second.
		if !victim.gate.TryLock() {
			m.mu.Unlock()
			if !victim.gate.LockContext(ctx) {
				return nil, c, res
			}
			victim.gate.Unlock()
			continue
		}
		m.mu.Unlock()
		err := m.retireIdle(ctx, key, victim)
		victim.gate.Unlock()
		if err != nil {
			return nil, c, res
		}
	}
}

func (m *Manager) oldestIdleLocked(target *lease) (string, *lease) {
	var key string
	var oldest *lease
	for id, l := range m.state.Workspaces {
		if l == target || l.active > 0 || l.Deleting || l.ID == "" && !l.Provisioning {
			continue
		}
		if oldest == nil || l.LastUsed.Before(oldest.LastUsed) {
			key, oldest = id, l
		}
	}
	return key, oldest
}

// Kubernetes may acknowledge deletion before its finalizers finish.
// Do not count the slot as free until the old runtime has disappeared.
func (m *Manager) retireIdle(ctx context.Context, id string, l *lease) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		if err := m.retire(ctx, id, l); !errors.Is(err, errTerminationPending) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// The second result indicates whether retiring an idle runtime could help.
func (m *Manager) reserveLocked(ctx context.Context, id string, l *lease, c workspace.Config) (workspace.Result, bool) {
	r := m.resourcesLocked()
	fresh := m.state.Workspaces[id] == nil
	if d := m.dispatches[id]; ctx.Err() != nil || !r.Ready || l.Deleting || d != nil && d.deleted {
		return failure("unavailable", "Workspace unavailable"), false
	}
	if r.ActiveTasks >= c.MaxConcurrent {
		return failure("concurrency_limit", "Workspace task limit reached"), false
	}
	if fresh && r.ReservedGiB+c.DiskGiB > c.TotalDiskGiB {
		return failure("disk_limit", "Workspace disk budget exceeded"), false
	}
	if l.box == nil {
		if m.docker {
			vcpu, mib := c.CPU, c.MemoryMiB
			requiredCPU, requiredMiB := vcpu, mib
			for _, other := range m.state.Workspaces {
				if other != l {
					vcpu += other.cpu
					mib += other.memory
					if other.active > 0 {
						requiredCPU += other.cpu
						requiredMiB += other.memory
					}
				}
			}
			if vcpu > runtime.NumCPU() || mib > r.MemoryTotalMiB {
				return failure("resource_limit", "Insufficient node CPU or memory"), requiredCPU <= runtime.NumCPU() && requiredMiB <= r.MemoryTotalMiB
			}
		}
		if l.ID == "" && !l.Provisioning && r.Running >= c.MaxConcurrent {
			return failure("concurrency_limit", "Workspace runtime limit reached"), true
		}
	}
	lastUsed, provisioning, revision := l.LastUsed, l.Provisioning, l.Revision
	if fresh {
		l.GiB = c.DiskGiB
		m.state.Workspaces[id] = l
	}
	// Invalidate an idle cleanup preview before work can survive a crash.
	l.Revision = randomID()
	l.LastUsed = time.Now()
	if l.box == nil {
		l.Provisioning = true
	}
	if m.saveLocked() != nil {
		l.LastUsed, l.Provisioning, l.Revision = lastUsed, provisioning, revision
		if fresh {
			delete(m.state.Workspaces, id)
		}
		return failure("storage_unavailable", "Could not persist Workspace allocation"), false
	}
	l.active++
	if l.box == nil {
		l.cpu, l.memory = c.CPU, c.MemoryMiB
	}
	return workspace.Result{}, false
}
