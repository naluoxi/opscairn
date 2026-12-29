//go:build linux || darwin || windows

package filemanager

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/filemanagement"
)

func TestSaveTextLostResponseRequiresFreshVersion(t *testing.T) {
	name := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(name, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.ToSlash(name)
	if runtime.GOOS == "windows" {
		path = "/" + path
	}
	manager := New()
	read := filemanagement.Request{Operation: "read_text", Path: path}
	before, err := manager.Handle(t.Context(), read)
	if err != nil {
		t.Fatal(err)
	}
	save := filemanagement.Request{Operation: "save_text", Path: path, Version: before.Version, Content: "new value"}
	client, server := net.Pipe()
	defer server.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		manager.Serve(t.Context(), server)
	}()
	// Deliver the whole request and disconnect without receiving the result.
	if err := json.NewEncoder(client).Encode(save); err != nil {
		t.Fatal(err)
	}
	client.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("save stalled after disconnect")
	}
	after, err := manager.Handle(t.Context(), read)
	if err != nil || after.Content != save.Content || after.Version == before.Version {
		t.Fatal("could not verify the completed save", err)
	}
	if _, err := manager.Handle(t.Context(), save); !errors.Is(err, errChanged) {
		t.Fatal("accepted an obsolete version", err)
	}
}
