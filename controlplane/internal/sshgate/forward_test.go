package sshgate

import (
	"bytes"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// A remote SSH client can send EOF and CLOSE immediately after its last
// packet. Those bytes are still readable even after requests is closed.
type bufferedChannel struct {
	ssh.Channel
	data *bytes.Reader
}

func (c bufferedChannel) Read(b []byte) (int, error) { return c.data.Read(b) }
func (bufferedChannel) Write(b []byte) (int, error)  { return len(b), nil }
func (bufferedChannel) CloseWrite() error            { return nil }
func (bufferedChannel) Close() error                 { return nil }

type slowDestination struct {
	net.Conn
	started chan struct{}
	flushed chan struct{}
	once    sync.Once
}

func (d *slowDestination) Write(b []byte) (int, error) {
	d.once.Do(func() { close(d.started) })
	return d.Conn.Write(b)
}
func (d *slowDestination) CloseWrite() error {
	close(d.flushed)
	return nil
}

func TestRelayDrainsBufferedSSHDataAfterClose(t *testing.T) {
	body := bytes.Repeat([]byte("payload"), 1<<15)
	channel := bufferedChannel{data: bytes.NewReader(body)}
	requests := make(chan *ssh.Request)
	close(requests)
	src, dst := net.Pipe()
	defer src.Close()
	defer dst.Close()
	_ = dst.SetDeadline(time.Now().Add(3 * time.Second))
	remote := &slowDestination{Conn: src, started: make(chan struct{}), flushed: make(chan struct{})}
	finished := make(chan int64, 1)
	go func() {
		_, n, _, _ := new(peer).copyStream(t.Context(), channel, requests, remote)
		finished <- n
	}()
	select {
	case <-remote.started:
	case <-time.After(time.Second):
		t.Fatal("no data reached the destination")
	}
	out, err := io.ReadAll(dst)
	if err != nil || !bytes.Equal(out, body) {
		t.Fatalf("got %d of %d bytes: %v", len(out), len(body), err)
	}
	select {
	case n := <-finished:
		if n != int64(len(body)) {
			t.Fatalf("counted %d bytes", n)
		}
	case <-time.After(time.Second):
		t.Fatal("channel did not close")
	}
	select {
	case <-remote.flushed:
	default:
		t.Fatal("closed without flushing the final packet")
	}
}
