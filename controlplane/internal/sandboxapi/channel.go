package sandboxapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type pendingCall struct {
	events chan *pb.Event
	done   chan struct{}
}

type connection struct {
	identity       string
	out            chan *pb.Control
	ctx            context.Context
	close          context.CancelFunc
	calls          map[uint64]*pendingCall
	revision       uint64
	configRevision idgen.Long
	acknowledged   bool
	draining       bool
	seen           time.Time
	resources      workspace.Resources
}

func (s *Service) configureLocked(n *connection, c workspace.Config, revision idgen.Long) {
	n.revision = s.sequence.Add(1)
	n.configRevision = revision
	n.acknowledged = false
	n.resources.Ready = false
	data, _ := json.Marshal(c)
	select {
	case n.out <- &pb.Control{Id: n.revision, Body: &pb.Control_ConfigureJson{ConfigureJson: data}}:
	default:
		n.close()
	}
}

func (s *Service) Connect(stream pb.SandboxChannel_ConnectServer) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	p, ok := peer.FromContext(ctx)
	denied := status.Error(codes.Unauthenticated, "invalid sandbox identity")
	if !ok {
		return denied
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 || len(info.State.PeerCertificates) == 0 {
		return denied
	}
	leaf := info.State.PeerCertificates[0]
	name := leaf.Subject.CommonName
	if !strings.HasPrefix(name, workspace.IdentityPrefix) || s.authorities.ValidateClient(ctx, leaf, time.Now()) != nil {
		return denied
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	h := first.GetHello()
	if h == nil || h.Version == "" || len(h.Version) > 100 || h.Protocol > 65535 {
		return status.Error(codes.InvalidArgument, "invalid handshake")
	}
	n := &connection{identity: name, out: make(chan *pb.Control, 128), ctx: ctx, close: cancel, calls: make(map[uint64]*pendingCall), seen: time.Now()}
	s.update.Lock()
	result, err := s.db.ExecContext(ctx, `UPDATE ai_workspace_node SET version=$1,protocol=$2,last_seen_at=now()
 WHERE singleton AND identity=$3 AND key_hash=$4`, h.Version, h.Protocol, name, secrets.Hash(string(leaf.RawSubjectPublicKeyInfo)))
	if err != nil {
		s.update.Unlock()
		return status.Error(codes.Internal, "handshake unavailable")
	}
	if count, _ := result.RowsAffected(); count != 1 {
		s.update.Unlock()
		return denied
	}
	if h.Protocol != workspace.Protocol {
		s.update.Unlock()
		return status.Error(codes.FailedPrecondition, "unsupported sandbox protocol")
	}
	current, err := s.load(ctx)
	if err != nil {
		s.update.Unlock()
		return status.Error(codes.Internal, "settings unavailable")
	}
	s.mu.Lock()
	if s.node != nil {
		s.node.close()
	}
	s.node = n
	s.configureLocked(n, current.Config, current.ConfigRevision)
	s.mu.Unlock()
	s.update.Unlock()
	log.Printf("[sandbox] connector connected version=%q protocol=%d", h.Version, h.Protocol)
	defer func() {
		s.mu.Lock()
		if s.node == n {
			s.node = nil
		}
		s.mu.Unlock()
		log.Print("[sandbox] connector disconnected")
	}()
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-n.out:
				if stream.Send(msg) != nil {
					return
				}
			}
		}
	}()
	go func() {
		defer cancel()
		for {
			msg, err := stream.Recv()
			if err != nil {
				return
			}
			if !s.receive(n, msg) {
				return
			}
		}
	}()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now := <-tick.C:
			s.mu.Lock()
			seen := n.seen
			s.mu.Unlock()
			if now.Sub(seen) > 45*time.Second || s.authorities.ValidateClient(ctx, leaf, now) != nil {
				return denied
			}
			updated, err := s.db.ExecContext(ctx, "UPDATE ai_workspace_node SET last_seen_at=$1 WHERE identity=$2", seen, name)
			if err != nil {
				return status.Error(codes.Unavailable, "node unavailable")
			}
			if count, _ := updated.RowsAffected(); count != 1 {
				return denied
			}
		}
	}
}

// Called under s.mu. A queued Send does not prove that the result reached
// its caller. Wait for every admitted call before agreeing to reconnect.
func (n *connection) confirmDrainLocked() {
	if !n.draining || len(n.calls) != 0 {
		return
	}
	select {
	case n.out <- &pb.Control{Body: &pb.Control_Drained{Drained: true}}:
	default:
		n.close()
	}
}

func (s *Service) receive(n *connection, msg *pb.Event) bool {
	if msg.GetDrain() {
		s.mu.Lock()
		defer s.mu.Unlock()
		n.draining = true
		n.resources.Ready = false
		n.confirmDrainLocked()
		return true
	}
	if data := msg.GetResourcesJson(); data != nil {
		var r workspace.Resources
		if json.Unmarshal(data, &r) != nil {
			return false
		}
		s.resources(n, msg.Id, r)
		return true
	}
	s.mu.Lock()
	call := n.calls[msg.Id]
	s.mu.Unlock()
	if call == nil {
		return true
	}
	// Backpressure from bursty command output must not disconnect other
	// callers. The receiver can release a cancelled call without the lock.
	select {
	case call.events <- msg:
	case <-call.done:
	case <-n.ctx.Done():
		return false
	}
	return true
}

// Only a heartbeat for the current policy confirms a durable local write.
// Keep database I/O outside the lock used to admit and cancel jobs.
func (s *Service) resources(n *connection, id uint64, r workspace.Resources) {
	s.mu.Lock()
	if id != n.revision {
		s.mu.Unlock()
		return
	}
	ack := !r.ConfigPending && !n.acknowledged
	revision := n.configRevision
	s.mu.Unlock()
	var err error
	if ack {
		ctx, cancel := context.WithTimeout(n.ctx, 5*time.Second)
		defer cancel()
		_, err = s.db.ExecContext(ctx, `UPDATE ai_workspace_node
 SET applied_revision=config_revision,applied_settings=settings
 WHERE singleton AND config_revision=$1 AND identity=$2 AND applied_revision IS DISTINCT FROM config_revision`, revision, n.identity)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != n.revision {
		return
	}
	// On storage failure retry the receipt on the next heartbeat. Keep
	// existing jobs running but don't admit new work until it succeeds.
	n.acknowledged = !r.ConfigPending && err == nil
	if n.draining || !n.acknowledged {
		r.Ready = false
	}
	n.seen, n.resources = time.Now(), r
}

func (s *Service) readyNode() *connection {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.readyLocked() {
		return nil
	}
	return s.node
}

func (s *Service) Available() bool {
	return s.readyNode() != nil
}

func (s *Service) readyLocked() bool {
	return s.node != nil && !s.node.draining && s.node.ctx.Err() == nil && s.node.resources.Ready && time.Since(s.node.seen) < 30*time.Second
}

// The row lock orders admission against chat deletion. The queue receives
// the work before a tombstone can become eligible for dispatch.
func (s *Service) Execute(ctx context.Context, user, conversation idgen.ID, req workspace.Request, emit func(workspace.Output)) (workspace.Result, error) {
	var empty workspace.Result
	if user <= 0 || conversation <= 0 || req.WorkspaceID != "" || !strings.HasPrefix(req.Tool, "workspace_") || !req.ValidTransfer() {
		return empty, authz.ErrDenied
	}
	node := s.readyNode()
	if node == nil {
		return empty, ErrOffline
	}
	// Lock the enrollment until the mapping is durable. A concurrent
	// revocation must either remove this mapping or preclude its creation.
	err := s.db.QueryRowContext(ctx, `WITH current_node AS (
 SELECT identity FROM ai_workspace_node WHERE identity=$4 FOR SHARE)
 INSERT INTO ai_workspace_volumes(workspace_id,conversation_id)
 SELECT $1,id FROM ai_conversations CROSS JOIN current_node WHERE id=$2 AND user_id=$3 AND NOT archived
 ON CONFLICT(conversation_id) DO UPDATE SET conversation_id=EXCLUDED.conversation_id RETURNING workspace_id`,
		secrets.RandomHex(16), conversation, user, node.identity).Scan(&req.WorkspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, authz.ErrDenied
	}
	if err != nil {
		return empty, err
	}
	// Make the mapping durable before allowing any remote side effect.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	var locked string
	err = tx.QueryRowContext(ctx, "SELECT workspace_id FROM ai_workspace_volumes WHERE workspace_id=$1 AND conversation_id=$2 FOR SHARE", req.WorkspaceID, conversation).Scan(&locked)
	if err != nil {
		return empty, authz.ErrDenied
	}
	return s.call(ctx, node, req, emit, tx)
}

func (s *Service) call(ctx context.Context, n *connection, req workspace.Request, emit func(workspace.Output), lock *sql.Tx) (workspace.Result, error) {
	var result workspace.Result
	data, err := json.Marshal(req)
	if err != nil {
		return result, err
	}
	id := s.sequence.Add(1)
	eventBuffer := 128
	if req.Import != nil || req.Export != nil {
		// Files use one block in flight, unlike bursty shell output.
		eventBuffer = 1
	}
	call := &pendingCall{events: make(chan *pb.Event, eventBuffer), done: make(chan struct{})}
	s.mu.Lock()
	if s.node != n || !s.readyLocked() || ctx.Err() != nil {
		s.mu.Unlock()
		return result, ErrOffline
	}
	n.calls[id] = call
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(n.calls, id)
		n.confirmDrainLocked()
		s.mu.Unlock()
		close(call.done)
	}()
	select {
	case n.out <- &pb.Control{Id: id, Body: &pb.Control_RequestJson{RequestJson: data}}:
	case <-ctx.Done():
		return result, ctx.Err()
	case <-n.ctx.Done():
		return result, ErrOffline
	}
	if lock != nil {
		// Release the read lock immediately after enqueue, not on task completion.
		_ = lock.Rollback()
	}
	// A receiver releases a partial file on failure. Do not leave the
	// Connector waiting for a response if the source or destination fails.
	cancelCall := func() {
		select {
		case n.out <- &pb.Control{Id: id, Body: &pb.Control_Cancel{Cancel: true}}:
		default:
			n.close()
		}
	}
	reply := func(frame *pb.Control) error {
		select {
		case n.out <- frame:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-n.ctx.Done():
			return ErrUnknown
		}
	}
	var transferred, size int64
	var started bool
	done := ctx.Done()
	var timeout <-chan time.Time
	for {
		select {
		case <-done:
			done = nil
			cancelCall()
			timeout = time.After(15 * time.Second)
		case <-timeout:
			return result, ErrUnknown
		case <-n.ctx.Done():
			return result, ErrUnknown
		case msg := <-call.events:
			if msg.GetPullImport() {
				if timeout != nil {
					continue
				}
				if req.Import == nil || started && transferred >= req.Size {
					cancelCall()
					return result, ErrUnknown
				}
				data, err := req.Import(ctx)
				if err != nil || int64(len(data)) != min(workspace.TransferChunk, req.Size-transferred) {
					cancelCall()
					return workspace.Result{Code: "workspace_file_access", Message: "Could not read the source file"}, nil
				}
				started = true
				transferred += int64(len(data))
				if err = reply(&pb.Control{Id: id, Body: &pb.Control_ImportData{ImportData: data}}); err != nil {
					cancelCall()
					return result, err
				}
				continue
			}
			if chunk := msg.GetExportChunk(); chunk != nil {
				if timeout != nil {
					continue
				}
				if req.Export == nil || chunk.Size < 0 || chunk.Size > req.Limit || started && (chunk.Size != size || transferred >= size) || int64(len(chunk.Data)) != min(workspace.TransferChunk, chunk.Size-transferred) {
					cancelCall()
					return result, ErrUnknown
				}
				started = true
				size = chunk.Size
				if err = req.Export(ctx, size, chunk.Data); err != nil {
					cancelCall()
					return result, err
				}
				transferred += int64(len(chunk.Data))
				if err = reply(&pb.Control{Id: id, Body: &pb.Control_ExportAck{ExportAck: true}}); err != nil {
					cancelCall()
					return result, err
				}
				continue
			}
			if output := msg.GetOutput(); output != nil {
				if emit != nil && (output.Stream == "stdout" || output.Stream == "stderr") {
					emit(workspace.Output{Stream: output.Stream, Text: string(output.Text)})
				}
				continue
			}
			raw := msg.GetResultJson()
			if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &result) != nil {
				return workspace.Result{}, ErrUnknown
			}
			if result.Code == "" && (req.Import != nil && (!started || transferred != req.Size) || req.Export != nil && (!started || transferred != size)) {
				return result, ErrUnknown
			}
			return result, nil
		}
	}
}

// Only the idempotent deletion of an already detached volume can be retried.
func (s *Service) Cleanup(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		node := s.readyNode()
		if node == nil {
			continue
		}
		var id string
		err := s.db.QueryRowContext(ctx, `UPDATE ai_workspace_volumes SET retry_at=now()+interval '1 minute'
 WHERE workspace_id=(SELECT workspace_id FROM ai_workspace_volumes WHERE conversation_id IS NULL AND retry_at<=now()
 AND EXISTS(SELECT 1 FROM ai_workspace_node WHERE identity=$1)
 ORDER BY retry_at LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING workspace_id`, node.identity).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			log.Print("[sandbox] workspace cleanup queue unavailable")
			continue
		}
		run, stop := context.WithTimeout(ctx, 45*time.Second)
		res, err := s.call(run, node, workspace.Request{WorkspaceID: id, Tool: "delete"}, nil, nil)
		stop()
		if err != nil || res.Code != "" {
			log.Print("[sandbox] workspace cleanup pending")
			continue
		}
		if _, err = s.db.ExecContext(ctx, "DELETE FROM ai_workspace_volumes WHERE workspace_id=$1 AND conversation_id IS NULL", id); err != nil {
			log.Print("[sandbox] workspace cleanup confirmation pending")
		}
	}
}
