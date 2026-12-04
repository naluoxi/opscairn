package oracleworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var ErrProcess = errors.New("oracle native worker unavailable or outcome unknown")

// Profile is operator-installed configuration, never an executable/library path
// accepted from a web or model request. Replacing a profile creates new workers;
// existing physical sessions must be invalidated by the connection owner.
type Profile struct {
	Worker        string
	LibraryDir    string
	ClientVersion string
	ConfigDir     string
}

// Call owns exactly one process and one physical connection. It does not retry,
// substitute another profile or fall back to Thin after any failure.
func Call(ctx context.Context, profile Profile, request OpenRequest) (Response, error) {
	var response Response
	if runtime.GOOS != "linux" || !filepath.IsAbs(profile.Worker) || !filepath.IsAbs(profile.LibraryDir) || profile.ClientVersion == "" || request.TimeoutMS < 1 || request.TimeoutMS > 30000 {
		return response, ErrProcess
	}
	// Cover stdin, native library loading, authentication and SQL together.
	// A driver deadline alone starts too late and cannot stop a hung loader.
	ctx, cancel := context.WithTimeout(ctx, time.Duration(request.TimeoutMS)*time.Millisecond)
	defer cancel()
	request.Protocol, request.LibraryDir, request.ClientVersion = ProtocolVersion, profile.LibraryDir, profile.ClientVersion
	request.ConfigDir = profile.ConfigDir
	payload, err := json.Marshal(request)
	if err != nil || len(payload) > 96*1024 {
		return response, ErrProcess
	}
	defer clear(payload)
	cmd := exec.CommandContext(ctx, profile.Worker)
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(payload)
	// No credential, SQL, profile switch or inherited Oracle configuration in
	// argv/environment. LD_LIBRARY_PATH belongs only to this immutable child.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8", "LD_LIBRARY_PATH=" + profile.LibraryDir}
	output := &boundedOutput{limit: 4 * 1024 * 1024}
	cmd.Stdout, cmd.Stderr = output, io.Discard
	if err := cmd.Run(); err != nil || ctx.Err() != nil {
		return response, ErrProcess
	}
	decoder := json.NewDecoder(bytes.NewReader(output.Bytes()))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&response) != nil || decoder.Decode(new(any)) != io.EOF || response.Protocol != ProtocolVersion {
		return Response{}, ErrProcess
	}
	if response.ErrorCode != "" {
		return response, ErrProcess
	}
	root, err := filepath.EvalSymlinks(profile.LibraryDir)
	if err != nil {
		return Response{}, ErrProcess
	}
	actual, err := filepath.EvalSymlinks(response.LoadedLibrary)
	if err != nil || response.ClientVersion != profile.ClientVersion || !strings.HasPrefix(actual, root+string(os.PathSeparator)) {
		return Response{}, ErrProcess
	}
	return response, nil
}

type boundedOutput struct {
	bytes.Buffer
	limit int
}

func (b *boundedOutput) Write(data []byte) (int, error) {
	if len(data) > b.limit-b.Len() {
		return 0, ErrProcess
	}
	return b.Buffer.Write(data)
}
