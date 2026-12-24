// Package sshexec defines one non-interactive SSH command on an authenticated
// Execution stream. A stream carries exactly one Start and one terminal Exit.
// Data is binary. InputEOF closes only stdin, leaving the RPC open for output
// and cancellation, including when a program never reads its stdin.
package sshexec

import (
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	Capability      = "ssh-exec-v1"
	MaxCommandBytes = 64 * 1024
	// One packet including the header fits in one tcpstream chunk.
	ChunkSize = 32*1024 - 5
	// At most this many unacknowledged stdin chunks can be in flight. The
	// Agent must keep receiving cancellation even if the child stops reading.
	InputWindow = 8
)

func ValidCommand(command string) bool {
	return len(command) <= MaxCommandBytes && utf8.ValidString(command) &&
		!strings.ContainsRune(command, 0) && strings.TrimSpace(command) != ""
}

type Kind byte

const (
	Start      Kind = 1
	Started    Kind = 2
	Stdin      Kind = 3
	InputEOF   Kind = 4
	Consumed   Kind = 5
	Stdout     Kind = 6
	Stderr     Kind = 7
	Exit       Kind = 8
	StartShell Kind = 9
)

var ErrProtocol = errors.New("invalid SSH exec frame")

func (kind Kind) validSize(n int) bool {
	switch kind {
	case Start:
		return n > 0 && n <= MaxCommandBytes
	case StartShell, Started, InputEOF, Consumed:
		return n == 0
	case Stdin, Stdout, Stderr:
		return n > 0 && n <= ChunkSize
	case Exit:
		return n == 4
	}
	return false
}

// Write sends a one-byte type, big-endian payload size and payload together.
// A short or failed write terminates the exchange. Never retry a command.
func Write(w io.Writer, kind Kind, data []byte) error {
	if !kind.validSize(len(data)) {
		return ErrProtocol
	}
	packet := make([]byte, 5+len(data))
	packet[0] = byte(kind)
	binary.BigEndian.PutUint32(packet[1:5], uint32(len(data)))
	copy(packet[5:], data)
	n, err := w.Write(packet)
	if err == nil && n != len(packet) {
		return io.ErrShortWrite
	}
	return err
}

func Read(r io.Reader) (Kind, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	kind, n := Kind(h[0]), int(binary.BigEndian.Uint32(h[1:]))
	if !kind.validSize(n) {
		return 0, nil, ErrProtocol
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return 0, nil, err
	}
	return kind, data, nil
}
