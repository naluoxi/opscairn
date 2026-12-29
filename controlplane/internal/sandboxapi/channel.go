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
	out       chan *pb.Control
	ctx       context.Context
	close     context.CancelFunc
	calls     map[uint64]*pendingCall
	revision  uint64
	seen      time.Time
	resources workspace.Resources
}

func (s *Service) configureLocked(n *connection, c workspace.Config) {
	n.revision = s.sequence.Add(1)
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
	n := &connection{out: make(chan *pb.Control, 128), ctx: ctx, close: cancel, calls: make(map[uint64]*pendingCall), seen: time.Now()}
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
	s.configureLocked(n, current.Config)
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
			if _, err := s.db.ExecContext(ctx, "UPDATE ai_workspace_node SET last_seen_at=$1 WHERE identity=$2", seen, name); err != nil {
				return status.Error(codes.Unavailable, "node unavailable")
			}
		}
	}
}

func (s *Service) receive(n *connection, msg *pb.Event) bool {
	if data := msg.GetResourcesJson(); data != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if msg.Id != n.revision {
			return true
		}
		var r workspace.Resources
		if json.Unmarshal(data, &r) != nil {
			return false
		}
		n.seen, n.resources = time.Now(), r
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

func (s *Service) Available() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readyLocked()
}

func (s *Service) readyLocked() bool {
	return s.node != nil && s.node.ctx.Err() == nil && s.node.resources.Ready && time.Since(s.node.seen) < 30*time.Second
}

// The row lock orders admission against chat deletion. The queue receives
// the work before a tombstone can become eligible for dispatch.
func (s *Service) Execute(ctx context.Context, user, conversation idgen.ID, req workspace.Request, emit func(workspace.Output)) (workspace.Result, error) {
	var empty workspace.Result
	if user <= 0 || conversation <= 0 || req.WorkspaceID != "" || !strings.HasPrefix(req.Tool, "workspace_") || len(req.Data) > workspace.MaxFileBytes {
		return empty, authz.ErrDenied
	}
	if !s.Available() {
		return empty, ErrOffline
	}
	err := s.db.QueryRowContext(ctx, `INSERT INTO ai_workspace_volumes(workspace_id,conversation_id)
 SELECT $1,id FROM ai_conversations WHERE id=$2 AND user_id=$3 AND NOT archived
 ON CONFLICT(conversation_id) DO UPDATE SET conversation_id=EXCLUDED.conversation_id RETURNING workspace_id`,
		secrets.RandomHex(16), conversation, user).Scan(&req.WorkspaceID)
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
	return s.call(ctx, req, emit, tx)
}

func (s *Service) call(ctx context.Context, req workspace.Request, emit func(workspace.Output), lock *sql.Tx) (workspace.Result, error) {
	var result workspace.Result
	data, err := json.Marshal(req)
	if err != nil {
		return result, err
	}
	id := s.sequence.Add(1)
	call := &pendingCall{events: make(chan *pb.Event, 128), done: make(chan struct{})}
	s.mu.Lock()
	if !s.readyLocked() || ctx.Err() != nil {
		s.mu.Unlock()
		return result, ErrOffline
	}
	n := s.node
	n.calls[id] = call
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(n.calls, id)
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
	done := ctx.Done()
	var timeout <-chan time.Time
	for {
		select {
		case <-done:
			done = nil
			select {
			case n.out <- &pb.Control{Id: id, Body: &pb.Control_Cancel{Cancel: true}}:
			default:
				n.close()
			}
			timeout = time.After(15 * time.Second)
		case <-timeout:
			return result, ErrUnknown
		case <-n.ctx.Done():
			return result, ErrUnknown
		case msg := <-call.events:
			if output := msg.GetOutput(); output != nil {
				if emit != nil && (output.Stream == "stdout" || output.Stream == "stderr") {
					emit(workspace.Output{Stream: output.Stream, Text: string(output.Text)})
				}
				continue
			}
			raw := msg.GetResultJson()
			if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &result) != nil || len(result.Data) > workspace.MaxFileBytes {
				return workspace.Result{}, ErrUnknown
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
		if !s.Available() {
			continue
		}
		var id string
		err := s.db.QueryRowContext(ctx, `UPDATE ai_workspace_volumes SET retry_at=now()+interval '1 minute'
 WHERE workspace_id=(SELECT workspace_id FROM ai_workspace_volumes WHERE conversation_id IS NULL AND retry_at<=now()
 ORDER BY retry_at LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING workspace_id`).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			log.Print("[sandbox] workspace cleanup queue unavailable")
			continue
		}
		run, stop := context.WithTimeout(ctx, 45*time.Second)
		res, err := s.call(run, workspace.Request{WorkspaceID: id, Tool: "delete"}, nil, nil)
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
