package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestUpdateOrder(t *testing.T) {
	for _, pair := range []struct {
		from, to string
		want     bool
	}{
		{"v0.1.2-rc.9", "v0.1.2-rc.10", true},
		{"v0.1.2-rc.10", "v0.1.2", true},
		{"v0.1.2", "v0.1.2-rc.10", false},
		{"v0.1.2", "v0.1.3-rc.1", true},
		{"v0.1.2", "v0.1.2", false},
		{"v0.1.2", "v0.1.01", false},
		{"v0.1.2", "v0.1.3-dev", false},
		{"v0.1.2", "v0.1.4294967296", true},
	} {
		if isUpgrade(pair.from, pair.to) != pair.want {
			t.Errorf("unexpected ordering of %s and %s", pair.from, pair.to)
		}
	}
}

func updateArchive(t *testing.T, names ...string) ([]byte, *agentv1.UpdateCommand) {
	t.Helper()
	var buf bytes.Buffer
	program := []byte(`#!/bin/sh
case "$1" in
 --version) echo v1.0.1 ;;
 --build-commit) echo 1234567890123456789012345678901234567890 ;;
 --service-template-version) echo 2 ;;
 *) exit 1 ;;
esac
`)
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	for _, name := range names {
		header := &tar.Header{Name: name, Typeflag: tar.TypeReg, Size: int64(len(program))}
		if name == "link" {
			header.Name = "opscairn-agent"
			header.Typeflag = tar.TypeSymlink
			header.Linkname = "target"
			header.Size = 0
		}
		if err := w.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(program[:header.Size]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := &agentv1.UpdateCommand{
		Version: "v1.0.1", Commit: "1234567890123456789012345678901234567890",
		BinarySha256: fmt.Sprintf("%x", sha256.Sum256(program)), BinarySize: int64(len(program)),
		Sha256: fmt.Sprintf("%x", sha256.Sum256(buf.Bytes())), Size: int64(buf.Len()),
	}
	return buf.Bytes(), cmd
}

func TestUpdateArchiveRejectsInvalidEntries(t *testing.T) {
	for _, names := range [][]string{{"LICENSE"}, {"../opscairn-agent"}, {"link"}, {"opscairn-agent", "opscairn-agent"}, {"opscairn-agent", "unknown"}} {
		data, cmd := updateArchive(t, names...)
		if err := extractUpdate(bytes.NewReader(data), cmd, filepath.Join(t.TempDir(), "candidate")); err == nil {
			t.Errorf("accepted %v", names)
		}
	}
	data, cmd := updateArchive(t, "opscairn-agent")
	for _, n := range []int{1, len(data) - 1} {
		if err := extractUpdate(bytes.NewReader(data[:n]), cmd, filepath.Join(t.TempDir(), "candidate")); err == nil {
			t.Errorf("accepted truncated package size %d", n)
		}
	}
	path := filepath.Join(t.TempDir(), "candidate")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := extractUpdate(bytes.NewReader(data), cmd, path); err == nil {
		t.Fatal("overwrote existing candidate")
	}
}

type testUpdateClient struct {
	agentv1.AgentChannelClient
	terminalErr error
	chunks      []*agentv1.UpdateChunk
}

type testUpdateStream struct {
	grpc.ClientStream
	terminalErr error
	chunks      []*agentv1.UpdateChunk
}

func (c testUpdateClient) FetchAgentUpdate(context.Context, *agentv1.UpdateFetch, ...grpc.CallOption) (agentv1.AgentChannel_FetchAgentUpdateClient, error) {
	return &testUpdateStream{chunks: c.chunks, terminalErr: c.terminalErr}, nil
}
func (s *testUpdateStream) Recv() (*agentv1.UpdateChunk, error) {
	if len(s.chunks) == 0 {
		if s.terminalErr != nil {
			return nil, s.terminalErr
		}
		return nil, io.EOF
	}
	c := s.chunks[0]
	s.chunks = s.chunks[1:]
	return c, nil
}

func TestUpdateDownloadValidation(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{
		{"loss", "checksum_mismatch"},
		{"offline", "download_interrupted"},
		{"valid", ""},
		{"offset", "invalid_package"},
		{"truncated", "checksum_mismatch"},
		{"bad_archive", "checksum_mismatch"},
		{"bad_binary", "invalid_package"},
		{"bad_size", "invalid_package"},
		{"bad_version", "build_mismatch"},
		{"bad_commit", "build_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, target := updateArchive(t, "opscairn-agent", "LICENSE", "THIRD-PARTY-NOTICES.txt")
			client := testUpdateClient{chunks: []*agentv1.UpdateChunk{{Data: data[:10]}, {Offset: 10, Data: data[10:]}}}
			switch tc.name {
			case "loss":
				client.terminalErr = status.Error(codes.DataLoss, "short archive")
			case "offline":
				client.terminalErr = status.Error(codes.Unavailable, "offline")
			case "offset":
				client.chunks[1].Offset++
			case "truncated":
				client.chunks = client.chunks[:1]
			case "bad_archive":
				data[0]++
			case "bad_binary":
				target.BinarySha256 = target.Sha256
			case "bad_size":
				target.BinarySize++
			case "bad_version":
				target.Version = "v1.0.2"
			case "bad_commit":
				target.Commit = "other"
			}
			candidate := filepath.Join(t.TempDir(), "candidate")
			if reason := downloadUpdate(t.Context(), client, target, candidate, func(int64) {}); reason != tc.reason {
				t.Fatalf("got %q, want %q", reason, tc.reason)
			}
		})
	}
}
