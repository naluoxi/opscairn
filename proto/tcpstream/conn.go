// Package tcpstream bridges independent bounded gRPC streams to net.Conn.
package tcpstream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

const ChunkSize = 32 * 1024
const HalfCloseCapability = "tcp-forward-half-close-v1"

type Stream interface {
	Send(*agentv1.TunnelFrame) error
	Recv() (*agentv1.TunnelFrame, error)
}

type Conn struct {
	read   net.Conn
	write  net.Conn
	input  net.Conn
	output net.Conn
	cancel context.CancelFunc
	done   chan struct{}
	sent   chan struct{}
	once   sync.Once
}

func New(ctx context.Context, cancel context.CancelFunc, stream Stream) *Conn {
	read, input := net.Pipe()
	output, write := net.Pipe()
	c := &Conn{read: read, write: write, input: input, output: output, cancel: cancel, done: make(chan struct{}), sent: make(chan struct{})}
	go func() {
		defer c.output.Close()
		buf := make([]byte, ChunkSize)
		for {
			n, err := c.output.Read(buf)
			if n > 0 {
				if sendErr := stream.Send(&agentv1.TunnelFrame{Data: append([]byte(nil), buf[:n]...)}); sendErr != nil {
					c.Close()
					return
				}
			}
			if err != nil {
				if err == io.EOF {
					if err := stream.Send(&agentv1.TunnelFrame{Eof: true}); err != nil {
						c.Close()
					} else {
						close(c.sent)
					}
				} else {
					c.Close()
				}
				return
			}
		}
	}()
	go func() {
		defer c.input.Close()
		for {
			frame, err := stream.Recv()
			if err != nil {
				c.Close()
				return
			}
			if frame.GetSessionId() != "" || frame.GetToken() != "" || frame.GetMountId() != "" || frame.GetOpened() {
				c.Close()
				return
			}
			if frame.GetEof() && len(frame.GetData()) == 0 {
				return
			}
			if frame.GetEof() || len(frame.GetData()) == 0 || len(frame.GetData()) > ChunkSize || frame.GetSessionId() != "" || frame.GetToken() != "" || frame.GetMountId() != "" || frame.GetOpened() {
				c.Close()
				return
			}
			if _, err := c.input.Write(frame.GetData()); err != nil {
				c.Close()
				return
			}
		}
	}()
	go func() {
		select {
		case <-ctx.Done():
			c.Close()
		case <-c.done:
		}
	}()
	return c
}

func (c *Conn) Read(p []byte) (int, error)  { return c.read.Read(p) }
func (c *Conn) Write(p []byte) (int, error) { return c.write.Write(p) }

// CloseWrite waits for the last data and EOF to reach the transport. A write
// to the pipe alone only means the transmit goroutine has accepted the bytes.
func (c *Conn) CloseWrite() error {
	if err := c.write.Close(); err != nil {
		return err
	}
	select {
	case <-c.sent:
		return nil
	case <-c.done:
		return net.ErrClosed
	}
}
func (c *Conn) CloseRead() error { return c.read.Close() }
func (c *Conn) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.read.Close()
		c.write.Close()
		c.input.Close()
		c.output.Close()
		c.cancel()
	})
	return nil
}
func (c *Conn) Done() <-chan struct{}              { return c.done }
func (c *Conn) LocalAddr() net.Addr                { return endpoint("panel-tunnel") }
func (c *Conn) RemoteAddr() net.Addr               { return endpoint("gateway-tunnel") }
func (c *Conn) SetReadDeadline(t time.Time) error  { return c.read.SetReadDeadline(t) }
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.write.SetWriteDeadline(t) }
func (c *Conn) SetDeadline(t time.Time) error {
	return errors.Join(c.SetReadDeadline(t), c.SetWriteDeadline(t))
}

type endpoint string

func (a endpoint) Network() string { return "tcp" }
func (a endpoint) String() string  { return string(a) }

// Relay preserves TCP half-close: the response can arrive after request EOF.
func Relay(a, b net.Conn) {
	var wg sync.WaitGroup
	for _, pair := range [][2]net.Conn{{a, b}, {b, a}} {
		wg.Add(1)
		go func(dst, src net.Conn) {
			defer wg.Done()
			_, err := io.Copy(dst, src)
			if err != nil {
				a.Close()
				b.Close()
				return
			}
			if half, ok := dst.(interface{ CloseWrite() error }); ok {
				_ = half.CloseWrite()
			} else {
				dst.Close()
			}
		}(pair[0], pair[1])
	}
	wg.Wait()
}

// FromConn adds local deadlines to transports such as SSH direct-tcpip whose
// native SetDeadline is unsupported. Buffering stays bounded by the pipe.
func FromConn(ctx context.Context, conn net.Conn) *Conn {
	ctx, cancel := context.WithCancel(ctx)
	return New(ctx, func() {
		cancel()
		conn.Close()
	}, &connStream{conn: conn})
}

type connStream struct{ conn net.Conn }

func (s *connStream) Send(frame *agentv1.TunnelFrame) error {
	if frame.GetEof() {
		if half, ok := s.conn.(interface{ CloseWrite() error }); ok {
			return half.CloseWrite()
		}
		return s.conn.Close()
	}
	_, err := io.Copy(s.conn, bytes.NewReader(frame.GetData()))
	return err
}

func (s *connStream) Recv() (*agentv1.TunnelFrame, error) {
	buf := make([]byte, ChunkSize)
	n, err := s.conn.Read(buf)
	if n > 0 {
		return &agentv1.TunnelFrame{Data: buf[:n]}, nil
	}
	if err == io.EOF {
		return &agentv1.TunnelFrame{Eof: true}, nil
	}
	return nil, err
}
