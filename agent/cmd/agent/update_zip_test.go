//go:build linux || darwin || windows

package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func TestUpdateZIP(t *testing.T) {
	const exe = "opscairn-agent.exe"
	const image = "fixture"
	for _, tc := range []struct {
		name    string
		entries []string
	}{
		{"valid", []string{exe, "install-agent.ps1", "LICENSE", "THIRD-PARTY-NOTICES.txt"}},
		{"missing", []string{"LICENSE"}},
		{"duplicate", []string{exe, exe}},
		{"traversal", []string{exe, "../extra"}},
		{"link", []string{exe}},
		{"checksum", []string{exe}},
		{"size", []string{exe}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := zip.NewWriter(&buf)
			for _, name := range tc.entries {
				h := &zip.FileHeader{Name: name, Method: zip.Deflate}
				if tc.name == "link" {
					h.SetMode(os.ModeSymlink | 0755)
				}
				f, err := w.CreateHeader(h)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = f.Write([]byte(image)); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			target := &agentv1.UpdateCommand{Size: int64(buf.Len()), BinarySize: int64(len(image)), BinarySha256: fmt.Sprintf("%x", sha256.Sum256([]byte(image)))}
			if tc.name == "checksum" {
				target.BinarySha256 = ""
			}
			if tc.name == "size" {
				target.BinarySize++
			}
			path := filepath.Join(t.TempDir(), "candidate.exe")
			err := extractWindowsUpdate(bytes.NewReader(buf.Bytes()), target, path)
			if tc.name == "valid" {
				if err != nil {
					t.Fatal(err)
				}
				if digest, err := fileDigest(path); err != nil || digest != target.BinarySha256 {
					t.Fatal("unexpected executable")
				}
			} else if err == nil {
				t.Fatal("accepted invalid archive")
			}
		})
	}
}
