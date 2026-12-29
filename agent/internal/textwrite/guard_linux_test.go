package textwrite

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRewriteProtectsFileCapabilities(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// A version 2 file capability set granting no privileges.
	caps := make([]byte, 20)
	binary.LittleEndian.PutUint32(caps, 0x02000000)
	fd := int(f.Fd())
	if err := unix.Fsetxattr(fd, "security.capability", caps, 0); err != nil {
		t.Skipf("file capability fixture unavailable: %v", err)
	}
	if err := Rewrite(t.Context(), f, "", "new"); !errors.Is(err, ErrMetadata) {
		t.Fatalf("got %v, want metadata rejection", err)
	}
	got := make([]byte, len(caps))
	n, err := unix.Fgetxattr(fd, "security.capability", got)
	if err != nil || n != len(caps) || !bytes.Equal(caps, got) || verify(f, "") != nil {
		t.Fatal("file or capabilities changed", err)
	}
}
