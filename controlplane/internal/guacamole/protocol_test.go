package guacamole

import (
	"bytes"
	"strings"
	"testing"
)

func TestWireBoundaries(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, "name", "终端🧠"); err != nil {
		t.Fatal(err)
	}
	in, err := NewReader(&b).Read()
	if err != nil || len(in) != 2 || in[1] != "终端🧠" {
		t.Fatalf("Unicode roundtrip failed: %v", err)
	}
	for _, bad := range []string{".x;", "999999999.x;", "2097153.x;", "1.x:...", "1.x,1.\xff;"} {
		if _, err := NewReader(strings.NewReader(bad)).Read(); err == nil {
			t.Fatal("accepted malformed instruction")
		}
	}
}

func TestBrowserCannotReconfigureOrOpenFiles(t *testing.T) {
	for _, opcode := range []string{"connect", "select", "argv", "file", "put", "get", "pipe", "audio", "video"} {
		var f ClientFilter
		if f.Validate(Instruction{opcode, "/other-user"}) == nil {
			t.Fatalf("accepted %s", opcode)
		}
	}
	var f ClientFilter
	for _, in := range []Instruction{{"clipboard", "0", "text/plain"}, {"blob", "0", "aGk="}, {"end", "0"}, {"key", "65507", "1"}, {"mouse", "20", "30", "0"}} {
		if err := f.Validate(in); err != nil {
			t.Fatalf("rejected valid input: %v", err)
		}
	}
	if f.Validate(Instruction{"blob", "7", "aGk="}) == nil {
		t.Fatal("accepted unallocated stream")
	}
	if f.Validate(Instruction{"clipboard", "0", "application/octet-stream"}) == nil {
		t.Fatal("accepted non-text clipboard")
	}
}

func TestKeyStateUsesProtocolIntegers(t *testing.T) {
	var filter ClientFilter
	for _, state := range []string{"0", "1"} {
		if err := filter.Validate(Instruction{"key", "65", state}); err != nil {
			t.Fatal("rejected protocol key state")
		}
	}
	for _, state := range []string{"true", "false", "2", "-1"} {
		if filter.Validate(Instruction{"key", "65", state}) == nil {
			t.Fatal("accepted non-protocol key state")
		}
	}
}
