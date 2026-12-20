package jdbcworker

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Artifact refers to a complete, immutable installation selected by the backend.
// The connection-local downloader resolves its trusted catalog ID to these
// paths. Arbitrary POMs, plugins and model-supplied classpaths are not accepted.
type Artifact struct {
	Path   string
	SHA256 string
}

type Config struct {
	Java      string
	WorkerJar Artifact
}

// InstalledConfig reads the checksum shipped beside our worker, in the trusted
// application installation (not the writable driver volume). No JVM starts.
func InstalledConfig(java, jar string) (Config, error) {
	checksum, err := os.ReadFile(jar + ".sha256")
	if err != nil {
		return Config{}, ErrUnavailable
	}
	artifact := Artifact{Path: jar, SHA256: strings.TrimSpace(string(checksum))}
	if _, err := checkedArtifact(artifact); err != nil {
		return Config{}, err
	}
	if java == "" {
		java = "java"
	}
	if _, err := exec.LookPath(java); err != nil {
		return Config{}, ErrUnavailable
	}
	return Config{Java: java, WorkerJar: artifact}, nil
}

type reply struct {
	result Result
	err    error
}
type writeRequest struct {
	request *pending
	frame   []byte
	context context.Context
}

type pending struct {
	delivery   sync.Mutex
	abandoned  bool
	writeState atomic.Int32 // queued=0, writing=1, written=2, terminal=3, withdrawn=4
	header     wireHeader
	output     chan reply
	release    func()
}

type Process struct {
	command      *exec.Cmd
	input        io.WriteCloser
	output       io.ReadCloser
	generation   [16]byte
	next         atomic.Uint64
	retired      atomic.Uint64
	retireFailed atomic.Uint64
	mu           sync.Mutex
	pending      map[uint64]*pending
	dead         chan struct{}
	exited       chan struct{} // OS process has been reaped
	uses         int           // guarded by mu, as are draining and lastActivity
	draining     bool
	lastActivity time.Time
	ready        chan error
	once         sync.Once
	slots        chan struct{}
	controls     chan struct{}
	writes       chan writeRequest
	JavaVersion  string
	JavaArch     string
	loadMu       sync.Mutex
	loaded       map[string]string
}

func checkedArtifact(a Artifact) (string, error) {
	if !filepath.IsAbs(a.Path) || len(a.SHA256) != 64 {
		return "", ErrUnavailable
	}
	expected, err := hex.DecodeString(a.SHA256)
	if err != nil {
		return "", ErrUnavailable
	}
	f, err := os.Open(a.Path)
	if err != nil {
		return "", ErrUnavailable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", ErrUnavailable
	}
	digest := sha256.New()
	if _, err = io.Copy(digest, f); err != nil || !bytes.Equal(digest.Sum(nil), expected) {
		return "", ErrUnavailable
	}
	return a.Path, nil
}

// Start launches one JVM shared by its Sessions. There is deliberately no
// reconnect/restart path; replacing a lost Process cannot restore old handles.
func Start(ctx context.Context, config Config) (*Process, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	java := config.Java
	if java == "" {
		java = "java"
	}
	java, err := exec.LookPath(java)
	if err != nil {
		return nil, ErrUnavailable
	}
	worker, err := checkedArtifact(config.WorkerJar)
	if err != nil {
		return nil, err
	}
	p := &Process{
		pending: make(map[uint64]*pending), loaded: make(map[string]string),
		dead: make(chan struct{}), exited: make(chan struct{}), ready: make(chan error, 1),
		slots: make(chan struct{}, 4), controls: make(chan struct{}, 2), writes: make(chan writeRequest, 6),
		lastActivity: time.Now(),
	}
	if _, err = rand.Read(p.generation[:]); err != nil {
		return nil, ErrUnavailable
	}
	p.command = exec.Command(java, "-Xms16m", "-Xmx128m", "-XX:ReservedCodeCacheSize=32m", "-XX:MaxMetaspaceSize=64m", "-XX:+UseSerialGC", "-cp", worker, "io.github.naluoxi.opscairn.jdbc.Worker", hex.EncodeToString(p.generation[:]))
	// JDBC logging is not a public result channel. Neither raw stderr nor
	// private connection descriptors are included in returned process errors.
	p.command.Stderr = io.Discard
	p.input, err = p.command.StdinPipe()
	if err != nil {
		return nil, ErrUnavailable
	}
	p.output, err = p.command.StdoutPipe()
	if err != nil {
		p.input.Close()
		return nil, ErrUnavailable
	}
	if err = p.command.Start(); err != nil {
		p.input.Close()
		p.output.Close()
		return nil, ErrUnavailable
	}
	go func() {
		_ = p.command.Wait()
		p.fail()
		close(p.exited)
	}()
	go p.readLoop()
	go p.writeLoop()
	started := false
	defer func() {
		if !started {
			p.Close()
			<-p.exited
		}
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err = <-p.ready:
		if err != nil {
			return nil, err
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, ErrUnavailable
	}
	major, _ := strconv.Atoi(strings.SplitN(p.JavaVersion, ".", 2)[0])
	if major < 11 {
		return nil, ErrUnavailable
	}
	started = true
	return p, nil
}

func (p *Process) Close() { p.fail() }

func (p *Process) fail() {
	p.once.Do(func() {
		close(p.dead)
		_ = p.input.Close()
		if p.command != nil && p.command.Process != nil {
			_ = p.command.Process.Kill()
		}
		p.mu.Lock()
		waiting := p.pending
		p.pending = make(map[uint64]*pending)
		p.mu.Unlock()
		for _, request := range waiting {
			request.release()
			request.output <- reply{result: Result{Code: "jdbc_connection_lost", Known: false}, err: ErrLost}
		}
		select {
		case p.ready <- ErrUnavailable:
		default:
		}
	})
}

func (p *Process) readLoop() {
	defer func() {
		p.mu.Lock()
		draining := p.draining
		p.mu.Unlock()
		// During idle shutdown, let Wait observe the JVM's normal exit.
		// The idle watcher bounds the grace period after closing stdin.
		if !draining {
			p.fail()
		}
	}()
	initialized := false
	for {
		frame, err := readFrame(p.output)
		if err != nil {
			return
		}
		d := &decoder{Reader: bytes.NewReader(frame)}
		header := d.header()
		if d.err != nil || header.Generation != p.generation {
			return
		}
		if !initialized {
			if header.ID != 0 || header.Operation != opReady {
				return
			}
			p.JavaVersion = d.text(128)
			p.JavaArch = d.text(64)
			var rows, cell, result, request int32
			d.value(&rows)
			d.value(&cell)
			d.value(&result)
			d.value(&request)
			if rows != maxRows || cell != maxCellBytes || result != maxResultBytes || request != maxRequestBytes {
				d.err = ErrProtocol
			}
			if d.err != nil || d.Len() != 0 {
				return
			}
			initialized = true
			p.ready <- nil
			continue
		}
		p.mu.Lock()
		request, ok := p.pending[header.ID]
		if ok {
			delete(p.pending, header.ID)
			if header.Operation != opIdle {
				p.lastActivity = time.Now()
			}
		}
		p.mu.Unlock()
		if !ok {
			return
		}
		request.writeState.Store(3)
		result := decodeResult(d, header)
		if d.err != nil || header.Operation != request.header.Operation || request.header.Handle != 0 && header.Handle != request.header.Handle {
			request.release()
			request.output <- reply{err: ErrProtocol}
			return
		}
		request.release()
		request.delivery.Lock()
		connectionOperation := request.header.Operation >= opOpen && request.header.Operation <= opClose || request.header.Operation == opFetch || request.header.Operation == opCloseCursor
		retire := result.Handle != 0 && (request.abandoned && connectionOperation || request.header.Operation == opOpen && result.Code != "ok")
		request.output <- reply{result: result, err: result.failure()}
		request.delivery.Unlock()
		if retire {
			p.backgroundCleanup(func() { p.retire(request, result) })
		}
	}
}

func (p *Process) enqueue(ctx context.Context, operation byte, handle, revision uint64, body []byte, control bool) (*pending, error) {
	slots := p.slots
	if control {
		slots = p.controls
	}
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.dead:
		return nil, ErrLost
	}
	release := func() { <-slots }
	if ctx.Err() != nil {
		release()
		return nil, ctx.Err()
	}
	header := wireHeader{p.generation, p.next.Add(1), operation, handle, revision}
	message := &encoder{}
	message.header(header)
	_, _ = message.Write(body)
	if message.err != nil || message.Len() > maxRequestBytes {
		release()
		return nil, ErrProtocol
	}
	request := &pending{header: header, output: make(chan reply, 1), release: release}
	p.mu.Lock()
	select {
	case <-p.dead:
		p.mu.Unlock()
		release()
		return nil, ErrLost
	default:
	}
	if p.draining {
		p.mu.Unlock()
		release()
		return nil, ErrLost
	}
	p.pending[header.ID] = request
	p.mu.Unlock()
	// A single bounded FIFO writer preserves original-before-cancel ordering.
	// enqueue does not return until its frame is queued, so a cancellation can
	// never race ahead of the original frame as independent writer goroutines did.
	select {
	case p.writes <- writeRequest{request, message.Bytes(), ctx}:
	case <-ctx.Done():
		p.withdraw(request, ctx.Err())
		clear(message.Bytes())
		return request, nil
	case <-p.dead:
		clear(message.Bytes())
		return request, ErrLost
	}

	return request, nil
}

// withdraw atomically proves that no byte of this request has started writing.
// It works even when the FIFO writer is blocked by a preceding request. That
// distinction preserves the cleanup handle after a cancelled queued Close.
func (p *Process) withdraw(request *pending, cause error) bool {
	if !request.writeState.CompareAndSwap(0, 4) {
		return false
	}
	p.mu.Lock()
	current, ok := p.pending[request.header.ID]
	if ok && current == request {
		delete(p.pending, request.header.ID)
		if request.header.Operation != opIdle {
			p.lastActivity = time.Now()
		}
	} else {
		ok = false
	}
	p.mu.Unlock()
	if !ok {
		return false
	}
	request.release()
	request.output <- reply{result: Result{Code: "jdbc_not_dispatched", Known: true}, err: cause}
	return true
}

func (p *Process) writeLoop() {
	for {
		select {
		case <-p.dead:
			return
		case item := <-p.writes:
			if item.context.Err() != nil {
				p.withdraw(item.request, item.context.Err())
			}
			if !item.request.writeState.CompareAndSwap(0, 1) {
				clear(item.frame)
				continue
			}

			err := binary.Write(p.input, binary.BigEndian, uint32(len(item.frame)))
			if err == nil {
				_, err = p.input.Write(item.frame)
			}
			item.request.writeState.CompareAndSwap(1, 2)
			clear(item.frame)
			if err != nil {
				p.fail()
				return
			}
		}
	}
}

func (p *Process) control(operation byte, request *pending) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	body := &encoder{}
	body.value(request.header.ID)
	control, err := p.enqueue(ctx, operation, request.header.Handle, request.header.Revision, body.Bytes(), true)
	if err != nil {
		return
	}
	select {
	case <-control.output:
	case <-ctx.Done():
	case <-p.dead:
	}
}

// A late terminal reply still belongs to the old connection. Retiring that
// exact handle/revision reclaims abandoned opens and unknown sessions without
// replaying SQL or killing other connections in the shared JVM.
func (p *Process) retire(original *pending, terminal Result) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	body := &encoder{}
	body.value(original.header.ID)
	request, err := p.enqueue(ctx, opRetire, terminal.Handle, terminal.Revision, body.Bytes(), true)
	if err != nil {
		p.retireFailed.Add(1)
		return
	}
	select {
	case response := <-request.output:
		if response.err == nil {
			p.retired.Add(1)
		} else {
			p.retireFailed.Add(1)
		}
	case <-ctx.Done():
		p.retireFailed.Add(1)
	case <-p.dead:
		p.retireFailed.Add(1)
	}
}

func (p *Process) call(ctx context.Context, operation byte, handle, revision uint64, body []byte) (Result, error) {
	request, err := p.enqueue(ctx, operation, handle, revision, body, false)
	if err != nil {
		return Result{Code: "jdbc_not_dispatched", Known: true}, err
	}
	select {
	case response := <-request.output:
		return response.result, response.err
	case <-ctx.Done():
	}
	if p.withdraw(request, ctx.Err()) {
		response := <-request.output
		return response.result, response.err
	}
	// Cancellation uses a separate worker executor and the exact generation,
	// request, handle and revision. It never waits for the SQL connection lock.
	p.backgroundCleanup(func() { p.control(opCancel, request) })
	grace := time.NewTimer(3 * time.Second)
	defer grace.Stop()
	select {
	case response := <-request.output:
		return response.result, response.err
	case <-grace.C:
		if p.withdraw(request, ctx.Err()) {
			response := <-request.output
			return response.result, response.err
		}
		// Abort only this connection. A shared JVM is not killed to cancel one
		// request. The pending slot remains occupied until its actual terminal
		// reply or process loss, bounding abandoned operations and buffers.
		request.delivery.Lock()
		select {
		case response := <-request.output:
			request.delivery.Unlock()
			return response.result, response.err
		default:
			request.abandoned = true
		}
		request.delivery.Unlock()
		p.backgroundCleanup(func() { p.control(opAbort, request) })
		return Result{Code: "jdbc_connection_lost", Known: false}, ErrLost
	}
}
