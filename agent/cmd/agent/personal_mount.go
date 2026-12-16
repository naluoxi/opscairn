package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	mountmanager "github.com/naluoxi/opscairn/agent/internal/personalspace"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/personalspace"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

type personalMountSession struct {
	ctx       context.Context
	cancel    context.CancelFunc
	manager   *mountmanager.Manager
	terminals *terminalManager
	client    agentv1.AgentChannelClient
	slots     chan struct{}
	out       chan<- *agentv1.AgentMessage
	pending   atomic.Int32
	commands  chan *agentv1.PersonalMountCommand
	done      chan struct{}
}

func newPersonalMountSession(ctx context.Context, manager *mountmanager.Manager, client agentv1.AgentChannelClient, slots chan struct{}, out chan<- *agentv1.AgentMessage) *personalMountSession {
	lifetime, cancel := context.WithCancel(ctx)
	s := &personalMountSession{ctx: lifetime, cancel: cancel, manager: manager, client: client, slots: slots, out: out, commands: make(chan *agentv1.PersonalMountCommand, 8), done: make(chan struct{})}
	go s.run()
	return s
}
func (s *personalMountSession) enqueue(cmd *agentv1.PersonalMountCommand) {
	s.pending.Add(1)
	select {
	case s.commands <- cmd:
		return
	case <-s.ctx.Done():
	default:
		s.report(cmd.GetRequestId(), personalspace.Status{ID: cmd.GetMountId(), State: "failed", Code: "command_queue_full"})
	}
	s.pending.Add(-1)
}
func (s *personalMountSession) close() {
	s.cancel()
	select {
	case <-s.done:
	case <-time.After(25 * time.Second):
	}
	if s.manager != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		s.manager.StopAll(ctx)
	}
}
func (s *personalMountSession) report(request string, st personalspace.Status) {
	msg := &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_PersonalMountStatus{PersonalMountStatus: &agentv1.PersonalMountStatus{RequestId: request, MountId: st.ID, State: st.State, Path: st.Path, Code: st.Code, ExpiresAtUnix: st.ExpiresAtUnix}}}
	select {
	case s.out <- msg:
	case <-s.ctx.Done():
	}
}
func (s *personalMountSession) run() {
	defer close(s.done)
	known := map[string]string{}
	last := map[string]personalspace.Status{}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
			if s.manager != nil {
				for id := range known {
					st := s.manager.Status(id)
					if st != last[id] {
						last[id] = st
						s.report("", st)
						if st.State == "unmounted" {
							delete(known, id)
							delete(last, id)
						}
					}
				}
			}
		case cmd := <-s.commands:
			st := personalspace.Status{ID: cmd.GetMountId(), State: "failed", Code: "invalid_mount_command"}
			if !personalspace.ValidID(cmd.GetRequestId()) || !personalspace.ValidID(cmd.GetMountId()) || len(cmd.GetToken()) != 48 {
				s.report(cmd.GetRequestId(), st)
				s.pending.Add(-1)
				continue
			}
			if _, err := hex.DecodeString(cmd.Token); err != nil {
				s.report(cmd.RequestId, st)
				s.pending.Add(-1)
				continue
			}
			if s.manager == nil {
				st.Code = "unsupported_platform"
				s.report(cmd.RequestId, st)
				s.pending.Add(-1)
				continue
			}
			token, exists := known[cmd.MountId]
			if cmd.Action != agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP && exists && subtle.ConstantTimeCompare([]byte(token), []byte(cmd.Token)) != 1 {
				st.Code = "mount_token_mismatch"
				s.report(cmd.RequestId, st)
				s.pending.Add(-1)
				continue
			}
			commandCtx, cancel := context.WithTimeout(s.ctx, 22*time.Second)
			switch cmd.Action {
			case agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_START:
				if !exists && len(known) >= 32 {
					st.Code = "mount_limit"
					break
				}
				if cmd.LeaseSeconds == 0 || time.Duration(cmd.LeaseSeconds)*time.Second > personalspace.MaxLease {
					st.Code = "invalid_expiry"
					break
				}
				m := personalspace.Mount{ID: cmd.MountId, Share: cmd.Share, Username: cmd.Username, Password: cmd.Password, ExpiresAtUnix: time.Now().Unix() + int64(cmd.LeaseSeconds)}
				var namespace *os.File
				if cmd.TerminalSessionId != "" {
					if s.terminals == nil || !personalspace.ValidID(cmd.TerminalSessionId) {
						st.Code = "invalid_terminal_session"
						break
					}
					terminal, ok := s.terminals.get(cmd.TerminalSessionId)
					if !ok {
						st.Code = "terminal_session_ended"
						break
					}
					var err error
					namespace, err = terminal.mountNamespace()
					if err != nil {
						st.Code = "mount_namespace_unavailable"
						break
					}
				}
				known[cmd.MountId] = cmd.Token
				id, mountToken := cmd.MountId, cmd.Token
				st = s.manager.StartInNamespace(commandCtx, m, func(flowCtx context.Context) (net.Conn, error) { return s.dial(flowCtx, id, mountToken) }, namespace)
				if namespace != nil {
					_ = namespace.Close()
				}
			case agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_RENEW:
				if !exists {
					st.Code = "mount_not_found"
					break
				}
				if cmd.LeaseSeconds == 0 || time.Duration(cmd.LeaseSeconds)*time.Second > personalspace.MaxLease {
					st.Code = "invalid_expiry"
					break
				}
				st = s.manager.Renew(commandCtx, cmd.MountId, time.Now().Unix()+int64(cmd.LeaseSeconds))
			case agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP:
				st = s.manager.Stop(commandCtx, cmd.MountId)
			case agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STATUS:
				st = s.manager.Status(cmd.MountId)
			}
			cancel()
			last[cmd.MountId] = st
			s.report(cmd.RequestId, st)
			if st.State == "unmounted" {
				delete(known, cmd.MountId)
				delete(last, cmd.MountId)
			}
			s.pending.Add(-1)
		}
	}
}

type personalFlowConn struct {
	*tcpstream.Conn
	once    sync.Once
	release func()
}

func (c *personalFlowConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
func (s *personalMountSession) dial(flowCtx context.Context, id, token string) (net.Conn, error) {
	select {
	case s.slots <- struct{}{}:
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	default:
		return nil, errors.New("flow_limit")
	}
	release := func() { <-s.slots }
	success := false
	defer func() {
		if !success {
			release()
		}
	}()
	ctx, cancel := context.WithCancel(s.ctx)
	stopFlow := context.AfterFunc(flowCtx, cancel)
	cleanup := func() {
		stopFlow()
		cancel()
	}
	timer := time.AfterFunc(10*time.Second, cancel)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		timer.Stop()
		cleanup()
		return nil, err
	}
	stream, err := s.client.SpaceTunnel(ctx)
	if err != nil {
		timer.Stop()
		cleanup()
		return nil, err
	}
	if err = stream.Send(&agentv1.TunnelFrame{SessionId: hex.EncodeToString(nonce[:]), Token: token, MountId: id, Opened: true}); err != nil {
		timer.Stop()
		cleanup()
		return nil, err
	}
	ack, err := stream.Recv()
	timer.Stop()
	if err != nil {
		cleanup()
		return nil, err
	}
	if !ack.GetOpened() || ack.GetEof() || len(ack.GetData()) != 0 || ack.GetMountId() != "" || ack.GetSessionId() != "" || ack.GetToken() != "" {
		cleanup()
		return nil, errors.New("invalid_flow_admission")
	}
	conn := tcpstream.New(ctx, cleanup, stream)
	wrapped := &personalFlowConn{Conn: conn, release: release}
	success = true
	go func() {
		<-conn.Done()
		wrapped.Close()
	}()
	return wrapped, nil
}
