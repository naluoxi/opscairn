package ailibrary

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
)

func TestLibraryCiphertext(t *testing.T) {
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	s := New(nil, nil, vault, t.TempDir())
	data := bytes.Repeat([]byte("temporary fixture bytes"), 100000)
	f := File{ID: 2, owner: 1, Name: "../file.bin", Size: int64(len(data))}
	if err = s.encrypt(t.Context(), &f, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if f.Name != "workspace-2.bin" {
		t.Fatal(f.Name)
	}
	name := filepath.Join(s.root, f.object+".enc")
	ciphertext, err := os.ReadFile(name)
	if err != nil || bytes.Contains(ciphertext, data[:128]) || len(ciphertext) <= len(data) {
		t.Fatal("missing ciphertext", err)
	}
	other := f
	other.owner = 3
	if _, err = s.Reader(other); err == nil {
		t.Fatal("unexpected owner")
	}
	other = f
	other.ID = 3
	if _, err = s.Reader(other); err == nil {
		t.Fatal("unexpected file")
	}
	for _, length := range []int{len(ciphertext) - 1, 1 << 20, len(ciphertext)} {
		modified := bytes.Clone(ciphertext[:length])
		if length == len(ciphertext) {
			modified[1<<20] ^= 1
		}
		if err = os.WriteFile(name, modified, 0600); err != nil {
			t.Fatal(err)
		}
		r, err := s.Reader(f)
		if err == nil {
			_, err = io.Copy(io.Discard, r)
			r.Close()
		}
		if err == nil {
			t.Fatal("modified stream accepted")
		}
	}
}

func TestLibraryInterruptedWrite(t *testing.T) {
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	s := New(nil, nil, vault, t.TempDir())
	for _, size := range []int64{0, 1, 2} {
		ctx, cancel := context.WithCancel(t.Context())
		want := ErrInvalid
		if size == 1 {
			cancel()
			want = context.Canceled
		}
		err := s.encrypt(ctx, &File{Size: size}, bytes.NewReader([]byte{1}))
		cancel()
		if !errors.Is(err, want) {
			t.Fatal(size, err)
		}
		if files, err := os.ReadDir(s.root); err != nil || len(files) > 0 {
			t.Fatal("partial object", err)
		}
	}
}

func TestLibraryReaderAuthenticatesBeforeDownload(t *testing.T) {
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	s := New(nil, nil, vault, t.TempDir())
	for _, size := range []int{0, 1, 2 << 20} {
		f := File{ID: 1, owner: 42, Name: "test", Size: int64(size)}
		original := bytes.Repeat([]byte("x"), size)
		if err := s.encrypt(t.Context(), &f, bytes.NewReader(original)); err != nil {
			t.Fatal(err)
		}
		r, err := s.Reader(f)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil || !bytes.Equal(data, original) {
			t.Fatalf("size %d: %v", size, err)
		}
		path := filepath.Join(s.root, f.object+".enc")
		cipher, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		cipher[len(cipher)/4] ^= 1
		if err := os.WriteFile(path, cipher, 0600); err != nil {
			t.Fatal(err)
		}
		if r, err := s.Reader(f); err == nil {
			r.Close()
			t.Fatalf("accepted damaged first segment for size %d", size)
		}
	}
}
