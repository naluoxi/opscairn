package sshexec

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestValidCommand(t *testing.T) {
	if !ValidCommand(strings.Repeat("x", MaxCommandBytes)) || !ValidCommand("printf '二进制'\n") {
		t.Fatal("valid command rejected")
	}
	for _, invalid := range []string{"", "  \n", "echo\x00x", "\xff", strings.Repeat("x", MaxCommandBytes+1)} {
		if ValidCommand(invalid) {
			t.Fatal("invalid command accepted")
		}
	}
}

func TestFrames(t *testing.T) {
	var wire bytes.Buffer
	for _, frame := range []struct {
		kind Kind
		size int
	}{{Start, MaxCommandBytes}, {StartShell, 0}, {Started, 0}, {Stdin, ChunkSize}, {InputEOF, 0}, {Consumed, 0}, {Stdout, 1}, {Stderr, ChunkSize}, {Exit, 4}} {
		data := bytes.Repeat([]byte{0xff}, frame.size)
		if err := Write(&wire, frame.kind, data); err != nil {
			t.Fatal(err)
		}
		kind, payload, err := Read(iotest.OneByteReader(&wire))
		if err != nil || kind != frame.kind || !bytes.Equal(data, payload) {
			t.Fatalf("frame %d failed: %v", frame.kind, err)
		}
	}
}

func TestRejectInvalidFrames(t *testing.T) {
	for _, frame := range []struct {
		kind Kind
		size uint32
	}{{Start, 0}, {StartShell, 1}, {Started, 1}, {Stdin, 0}, {InputEOF, 1}, {Consumed, 1}, {Stdout, ChunkSize + 1}, {Stderr, ^uint32(0)}, {Exit, 3}, {0xff, 0}} {
		wire := binary.BigEndian.AppendUint32([]byte{byte(frame.kind)}, frame.size)
		if _, _, err := Read(bytes.NewReader(wire)); !errors.Is(err, ErrProtocol) {
			t.Fatalf("invalid frame %d accepted: %v", frame.kind, err)
		}
	}
	if _, _, err := Read(bytes.NewReader([]byte{byte(Exit), 0, 0, 0, 4, 0})); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("truncated exit accepted")
	}
	if err := Write(io.Discard, Stdin, nil); !errors.Is(err, ErrProtocol) {
		t.Fatal("empty input frame sent")
	}
}
