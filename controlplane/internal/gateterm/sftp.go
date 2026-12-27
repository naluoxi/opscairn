package gateterm

import (
	"encoding/binary"
	"io"
	"sync"

	"github.com/naluoxi/opscairn/proto/tcpstream"
)

// The Agent's SFTP server can stop its response writer on input EOF while
// replies are still queued. SFTP v3 sends one reply per request (including
// INIT). Forward EOF only after the last complete reply reaches the gateway.
type agentFiles struct {
	*tcpstream.Conn
	mu                sync.Mutex
	requests, replies sftpPackets
	inputEOF          bool
}

func (f *agentFiles) Write(p []byte) (int, error) {
	n, err := f.Conn.Write(p)
	f.mu.Lock()
	f.requests.add(p[:n])
	f.mu.Unlock()
	return n, err
}

func (f *agentFiles) CloseWrite() error {
	f.mu.Lock()
	f.inputEOF = true
	drained := f.requests.count == f.replies.count
	f.mu.Unlock()
	if drained {
		return f.Conn.CloseWrite()
	}
	return nil // Read will forward EOF when the outstanding replies arrive.
}

func (f *agentFiles) Read(p []byte) (int, error) {
	n, err := f.Conn.Read(p)
	f.mu.Lock()
	f.replies.add(p[:n])
	drained := f.inputEOF && f.requests.count == f.replies.count
	complete := drained && f.requests.atBoundary() && f.replies.atBoundary()
	f.mu.Unlock()
	if err == io.EOF && !complete {
		return n, io.ErrUnexpectedEOF
	}
	if n > 0 && err == nil && drained {
		err = f.Conn.CloseWrite()
	}
	return n, err
}

func (f *agentFiles) CopyOutput(stdout, _ io.Writer) (uint32, error) {
	_, err := io.Copy(stdout, f)
	return 0, err
}

// SSH and gRPC can split or combine packets arbitrarily. Retain only the
// four-byte length prefix and skip the payload without buffering it.
type sftpPackets struct {
	header [4]byte
	have   int
	left   uint64
	count  uint64
}

func (s *sftpPackets) atBoundary() bool { return s.have == 0 && s.left == 0 }

func (s *sftpPackets) add(p []byte) {
	for len(p) > 0 {
		if s.left == 0 {
			n := copy(s.header[s.have:], p)
			s.have += n
			p = p[n:]
			if s.have < len(s.header) {
				return
			}
			s.left = uint64(binary.BigEndian.Uint32(s.header[:]))
			s.have = 0
		}
		n := min(s.left, uint64(len(p)))
		s.left -= n
		p = p[n:]
		if s.left == 0 {
			s.count++
		}
	}
}
