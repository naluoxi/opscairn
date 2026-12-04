package sshaccess

import (
	"io"
	"net"
	"testing"
)

func TestFileEnumerationReadBudget(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	go func() { _, _ = right.Write([]byte("abcdef")) }()
	limited := &fileReadLimit{Conn: left, remaining: 4}
	buffer := make([]byte, 10)
	if n, err := io.ReadFull(limited, buffer[:4]); err != nil || n != 4 || string(buffer[:4]) != "abcd" {
		t.Fatal("unexpected bounded read", n, err)
	}
	if _, err := limited.Read(buffer); err == nil {
		t.Fatal("enumeration continued beyond byte budget")
	}
}
