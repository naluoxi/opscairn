package main

import (
	"context"
	"net"
	"testing"
	"testing/synctest"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc"
)

func TestReverseControlLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		var lease reverseControlLease
		defer lease.close()
		lease.renew(parent)
		original := lease.ctx
		for range 4 {
			time.Sleep(tcpstream.ReverseRenewInterval)
			lease.renew(parent)
		}
		if original != lease.ctx || original.Err() != nil {
			t.Fatal("valid control traffic interrupted the lease")
		}
		time.Sleep(tcpstream.ReverseLease)
		synctest.Wait()
		if original.Err() == nil {
			t.Fatal("listener outlived stalled Connect stream")
		}
		lease.renew(parent)
		if lease.ctx == original || lease.ctx.Err() != nil {
			t.Fatal("renewal revived the expired generation")
		}
		cancel()
		if lease.ctx.Err() == nil {
			t.Fatal("disconnect preserved listener lease")
		}
	})
}

// The simulated Panel authorizes one bind but never acknowledges READY.
type stalledReverseClient struct {
	agentv1.AgentChannelClient
	endpoint *net.TCPAddr
	ready    chan struct{}
}

func (c *stalledReverseClient) ReverseListen(ctx context.Context, _ ...grpc.CallOption) (agentv1.AgentChannel_ReverseListenClient, error) {
	return &stalledReverseStream{ctx: ctx, client: c}, nil
}

type stalledReverseStream struct {
	agentv1.AgentChannel_ReverseListenClient
	ctx    context.Context
	client *stalledReverseClient
}

func (s *stalledReverseStream) Send(frame *agentv1.ReverseListenRequest) error {
	if frame.GetState() == agentv1.ReverseListenRequest_SIGNAL_READY {
		close(s.client.ready)
	}
	return nil
}

func (s *stalledReverseStream) Recv() (*agentv1.ReverseListenResponse, error) {
	if addr := s.client.endpoint; addr != nil {
		s.client.endpoint = nil
		return tcpstream.ReverseBind(addr), nil
	}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func TestReverseListenerExpiresWithoutReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().(*net.TCPAddr)
		ln.Close()
		client := &stalledReverseClient{endpoint: addr, ready: make(chan struct{})}
		done := make(chan struct{})
		ticket := &agentv1.ReverseTicket{SessionId: "fixture", Token: "fixture"}
		go func() {
			defer close(done)
			runReverseListener(t.Context(), client, ticket, make(chan struct{}, 1))
		}()
		select {
		case <-client.ready:
		case <-done:
			t.Fatal("Agent failed to bind")
		}
		if probe, err := net.Listen("tcp4", addr.String()); err == nil {
			probe.Close()
			t.Fatal("reported READY without a listening socket")
		}
		start := time.Now()
		<-done
		if time.Since(start) != tcpstream.ReverseLease {
			t.Fatal("unexpected lease duration")
		}
		probe, err := net.Listen("tcp4", addr.String())
		if err != nil {
			t.Fatal("expired listener retained the port")
		}
		probe.Close()
	})
}

func TestReverseAcceptSharesSocketBudget(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	slots := make(chan struct{}, 1)
	slots <- struct{}{}
	incoming := make(chan net.Conn)
	go acceptReverse(ctx, ln, slots, incoming)
	dial := func() net.Conn {
		c, err := net.DialTimeout("tcp4", ln.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	refused := dial()
	refused.SetReadDeadline(time.Now().Add(time.Second))
	if n, err := refused.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatal("socket admitted without a slot")
	} else if e, ok := err.(net.Error); ok && e.Timeout() {
		t.Fatal("over-budget socket remained open")
	}
	<-slots
	accepted := dial()
	select {
	case conn := <-incoming:
		if conn == nil || conn.RemoteAddr().String() != accepted.LocalAddr().String() || len(slots) != 1 {
			t.Fatal("socket budget did not recover")
		}
		conn.Close()
		<-slots
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
