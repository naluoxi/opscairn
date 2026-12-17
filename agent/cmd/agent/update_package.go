//go:build linux || darwin || windows

package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const maxPackageSize = 128 << 20

var (
	updateVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-rc\.(0|[1-9][0-9]*))?$`)
	errBadPackage = errors.New("invalid update package")
)

// Match the Panel's final/RC ordering without converting release components
// into machine integers (Linux armv7 uses 32-bit ints).
func isUpgrade(current, target string) bool {
	a, b := updateVersion.FindStringSubmatch(current), updateVersion.FindStringSubmatch(target)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i < len(a); i++ {
		if a[i] == b[i] {
			continue
		}
		if a[i] == "" || b[i] == "" {
			return b[i] == ""
		}
		return len(b[i]) > len(a[i]) || (len(b[i]) == len(a[i]) && b[i] > a[i])
	}
	return false
}

func digestOK(value string, size int) bool {
	if len(value) != 2*size || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validTarget(cmd *agentv1.UpdateCommand) bool {
	return cmd.Os == runtime.GOOS && cmd.Arch == packageArch && cmd.FromVersion == version &&
		isUpgrade(version, cmd.Version) && digestOK(cmd.Commit, 20) &&
		digestOK(cmd.Sha256, 32) && digestOK(cmd.BinarySha256, 32) &&
		cmd.Size > 0 && cmd.Size <= maxPackageSize && cmd.BinarySize > 0 && cmd.BinarySize <= maxPackageSize
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func downloadError(err error) string {
	if status.Code(err) == codes.DataLoss {
		return "checksum_mismatch"
	}
	return "download_interrupted"
}

func downloadUpdate(ctx context.Context, client agentv1.AgentChannelClient, target *agentv1.UpdateCommand, candidate string, progress func(int64)) string {
	dir := filepath.Dir(candidate)
	if !updateSpace(dir, uint64(target.Size+target.BinarySize)+(1<<20)) {
		return "insufficient_space"
	}
	archive, err := os.CreateTemp(dir, ".opscairn-download-*")
	if err != nil {
		return "storage_failed"
	}
	if runtime.GOOS == "windows" {
		defer os.Remove(archive.Name())
	}
	defer archive.Close()
	// An interrupted transfer is never resumed. Do not leave partial archives.
	if runtime.GOOS != "windows" {
		if err := os.Remove(archive.Name()); err != nil {
			return "storage_failed"
		}
	}
	stream, err := client.FetchAgentUpdate(ctx, &agentv1.UpdateFetch{TaskId: target.TaskId, Attempt: target.Attempt, Instance: target.Instance}, grpc.MaxCallRecvMsgSize(512<<10))
	if err != nil {
		return downloadError(err)
	}
	hash := sha256.New()
	writer := io.MultiWriter(archive, hash)
	var n int64
	last := time.Now()
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return downloadError(err)
		}
		if chunk.Offset != n || len(chunk.Data) == 0 || int64(len(chunk.Data)) > target.Size-n {
			return "invalid_package"
		}
		if _, err := writer.Write(chunk.Data); err != nil {
			return "storage_failed"
		}
		n += int64(len(chunk.Data))
		if time.Since(last) > time.Second {
			progress(n)
			last = time.Now()
		}
	}
	if n != target.Size || hex.EncodeToString(hash.Sum(nil)) != target.Sha256 {
		return "checksum_mismatch"
	}
	if _, err = archive.Seek(0, 0); err != nil {
		return "storage_failed"
	}
	if target.Os == "windows" {
		err = extractWindowsUpdate(archive, target, candidate)
	} else {
		err = extractUpdate(archive, target, candidate)
	}
	if err != nil {
		return "invalid_package"
	}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, check := range []struct{ flag, expected string }{{"--version", target.Version}, {"--build-commit", target.Commit}, {"--service-template-version", "2"}} {
		value, err := exec.CommandContext(probe, candidate, check.flag).Output()
		if err != nil || strings.TrimSpace(string(value)) != check.expected {
			return "build_mismatch"
		}
	}
	return ""
}

func extractUpdate(archive io.Reader, target *agentv1.UpdateCommand, candidate string) error {
	z, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer z.Close()
	// Never use an archive path as a destination. Allow only the three
	// regular files produced by scripts/ci/agent_package.py.
	limited := &io.LimitedReader{R: z, N: target.BinarySize + (16 << 20)}
	tr := tar.NewReader(limited)
	seen := map[string]bool{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || header.Typeflag != tar.TypeReg || seen[header.Name] {
			return errBadPackage
		}
		seen[header.Name] = true
		switch header.Name {
		case "LICENSE", "THIRD-PARTY-NOTICES.txt":
			continue
		case "opscairn-agent":
			if header.Size != target.BinarySize {
				return errBadPackage
			}
		default:
			return errBadPackage
		}
		if err := writeCandidate(tr, target, candidate); err != nil {
			return err
		}
	}
	if !seen["opscairn-agent"] || limited.N == 0 {
		return errBadPackage
	}
	// Consume bounded tar padding and make gzip verify its trailer.
	if n, err := io.Copy(io.Discard, io.LimitReader(z, 1<<20)); err != nil || n >= 1<<20 {
		return errBadPackage
	}
	return syncDirectory(filepath.Dir(candidate))
}

// Read only the executable from the pinned Windows bundle. Never run the
// packaged installer or resolve archive member names against the filesystem.
func extractWindowsUpdate(archive io.ReaderAt, target *agentv1.UpdateCommand, candidate string) error {
	z, err := zip.NewReader(archive, target.Size)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var binary *zip.File
	for _, file := range z.File {
		if seen[file.Name] || !file.Mode().IsRegular() {
			return errBadPackage
		}
		seen[file.Name] = true
		switch file.Name {
		case "install-agent.ps1", "LICENSE", "THIRD-PARTY-NOTICES.txt":
		case "opscairn-agent.exe":
			binary = file
		default:
			return errBadPackage
		}
	}
	if binary == nil || binary.UncompressedSize64 != uint64(target.BinarySize) {
		return errBadPackage
	}
	reader, err := binary.Open()
	if err != nil {
		return err
	}
	defer reader.Close()
	return writeCandidate(reader, target, candidate)
}

func writeCandidate(reader io.Reader, target *agentv1.UpdateCommand, candidate string) error {
	file, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0755)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, writeErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(reader, target.BinarySize+1))
	syncErr := file.Sync()
	closeErr := file.Close()
	if n != target.BinarySize || writeErr != nil || syncErr != nil || closeErr != nil || fmt.Sprintf("%x", hash.Sum(nil)) != target.BinarySha256 {
		return errBadPackage
	}
	return nil
}
