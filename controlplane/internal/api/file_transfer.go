package api

import (
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"sync/atomic"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
)

type spaceAssetCopy struct {
	Direction string `json:"direction"`
	SpacePath string `json:"space_path"`
	AssetPath string `json:"asset_path"`
}

// The host-scoped route binds one asset connection. The personal endpoint
// has no owner selector: the transfer resolves it from the authenticated user.
func (r spaceAssetCopy) endpoints(target fileaccess.Target) (endpointCopy, error) {
	space := fileEndpoint{Kind: "personal", Path: r.SpacePath}
	asset := fileEndpoint{Kind: "asset", Path: r.AssetPath, Target: target}
	if !validEndpoint(space) || !validEndpoint(asset) {
		return endpointCopy{}, fileaccess.ErrInvalid
	}
	switch r.Direction {
	case fileaccess.SpaceToAsset:
		return endpointCopy{Source: space, Destination: asset}, nil
	case fileaccess.AssetToSpace:
		return endpointCopy{Source: asset, Destination: space}, nil
	default:
		return endpointCopy{}, fileaccess.ErrInvalid
	}
}

var errCopySize = errors.New("单文件最大支持 1 GiB")

func validCopyPath(filename string) bool {
	return strings.HasPrefix(filename, "/") && path.Clean(filename) == filename &&
		len(filename) <= 4096 && !strings.ContainsAny(filename, "\x00\\") && fileaccess.ValidName(path.Base(filename))
}

type copyProgress struct {
	total  atomic.Int64
	loaded atomic.Int64
}

// For a known-length Owner request the HTTP transport stops at Content-Length.
// Validate EOF before returning the final chunk, so the destination never sees
// a complete body when the source has grown or reading it failed.
type copyReader struct {
	ctx       context.Context
	source    io.Reader
	progress  *copyProgress
	remaining int64
}

func (r *copyReader) end() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	var extra [1]byte
	if n, err := io.ReadFull(r.source, extra[:]); n != 0 || err != io.EOF {
		return fileaccess.ErrChanged
	}
	return nil
}

func (r *copyReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n, err := r.source.Read(p[:min(int64(len(p)), r.remaining)])
	if err != nil && (err != io.EOF || int64(n) != r.remaining) {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return n, err
	}
	if int64(n) == r.remaining && err != io.EOF {
		if err := r.end(); err != nil {
			return 0, err
		}
	}
	r.remaining -= int64(n)
	r.progress.loaded.Add(int64(n))
	return n, nil
}

type copyEvent struct {
	State   string   `json:"state"`
	Loaded  int64    `json:"loaded"`
	Total   int64    `json:"total"`
	Error   string   `json:"error,omitempty"`
	Code    string   `json:"code,omitempty"`
	Skipped []string `json:"skipped,omitempty"`
}

func (s *Server) handleSpaceAssetTransfer(c *gin.Context) {
	target, ok := fileTarget(c)
	if !ok {
		return
	}
	var req spaceAssetCopy
	if c.ShouldBindJSON(&req) != nil {
		fileError(c, fileaccess.ErrInvalid)
		return
	}
	endpoints, err := req.endpoints(target)
	if err != nil {
		fileError(c, err)
		return
	}
	s.serveEndpointTransfer(c, endpoints)
}
