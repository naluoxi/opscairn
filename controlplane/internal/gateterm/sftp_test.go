package gateterm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

type fileStream struct {
	ctx            context.Context
	sent, received chan *agentv1.TunnelFrame
}

func (s fileStream) Send(frame *agentv1.TunnelFrame) error {
	s.sent <- frame
	return nil
}

func (s fileStream) Recv() (*agentv1.TunnelFrame, error) {
	select {
	case frame := <-s.received:
		return frame, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

func newFileSession(t *testing.T) (*agentFiles, fileStream) {
	ctx, cancel := context.WithCancel(t.Context())
	stream := fileStream{ctx, make(chan *agentv1.TunnelFrame, 8), make(chan *agentv1.TunnelFrame, 8)}
	files := &agentFiles{Conn: tcpstream.New(ctx, cancel, stream)}
	t.Cleanup(func() { files.Close() })
	return files, stream
}

func TestSFTPDrainsRepliesBeforeEOF(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		files, stream := newFileSession(t)
		var output bytes.Buffer
		done := make(chan error, 1)
		go func() {
			_, err := files.CopyOutput(&output, io.Discard)
			done <- err
		}()
		// Split a length prefix and coalesce the end of the first request
		// with the second one. Neither a Write nor a tunnel frame is a packet.
		requests := []byte{
			0, 0, 0, 5, 1, 0, 0, 0, 3, // INIT
			0, 0, 0, 22, 5, 0, 0, 0, 1, 0, 0, 0, 1, 'h', // READ
			0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 3,
		}
		for _, part := range [][]byte{requests[:2], requests[2:]} {
			if _, err := files.Write(part); err != nil || !bytes.Equal((<-stream.sent).Data, part) {
				t.Fatal("request changed", err)
			}
		}
		if err := files.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		replies := []byte{
			0, 0, 0, 5, 2, 0, 0, 0, 3, // VERSION
			0, 0, 0, 12, 103, 0, 0, 0, 1, 0, 0, 0, 3, 'a', 'b', 'c', // DATA
		}
		for _, part := range [][]byte{replies[:1], replies[1 : len(replies)-3]} {
			stream.received <- &agentv1.TunnelFrame{Data: part}
			synctest.Wait()
			if len(stream.sent) != 0 {
				t.Fatal("forwarded EOF before final payload")
			}
		}
		stream.received <- &agentv1.TunnelFrame{Data: replies[len(replies)-3:]}
		if !(<-stream.sent).Eof {
			t.Fatal("missing agent EOF")
		}
		stream.received <- &agentv1.TunnelFrame{Eof: true}
		if err := <-done; err != nil || !bytes.Equal(output.Bytes(), replies) {
			t.Fatal("incomplete SFTP response", err)
		}
	})
}

func TestSFTPCloseAfterReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		files, stream := newFileSession(t)
		if _, err := files.Write([]byte{0, 0, 0, 5, 1, 0, 0, 0, 3}); err != nil {
			t.Fatal(err)
		}
		<-stream.sent
		stream.received <- &agentv1.TunnelFrame{Data: []byte{0, 0, 0, 5, 2, 0, 0, 0, 3}}
		if _, err := io.ReadFull(files, make([]byte, 9)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(stream.sent) != 0 {
			t.Fatal("matching reply counts ended an open session")
		}
		if err := files.CloseWrite(); err != nil || !(<-stream.sent).Eof {
			t.Fatal("missing EOF after replies drained", err)
		}
	})
}

func TestSFTPInterruptedReply(t *testing.T) {
	for _, abort := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			files, stream := newFileSession(t)
			if _, err := files.Write([]byte{0, 0, 0, 5, 1, 0, 0, 0, 3}); err != nil {
				t.Fatal(err)
			}
			if err := files.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			stream.received <- &agentv1.TunnelFrame{Data: []byte{0, 0, 0, 5, 2}}
			done := make(chan error, 1)
			go func() {
				_, err := files.CopyOutput(io.Discard, io.Discard)
				done <- err
			}()
			synctest.Wait()
			if abort {
				files.Close()
			} else {
				stream.received <- &agentv1.TunnelFrame{Eof: true}
			}
			if err := <-done; err == nil || (!abort && !errors.Is(err, io.ErrUnexpectedEOF)) {
				t.Fatalf("abort=%v: incomplete reply returned %v", abort, err)
			}
		})
	}
}
