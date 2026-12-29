// Package filemanager implements bounded native operations for the human file
// panel. It is not an AI tool or a shell command dispatcher.
package filemanager

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/agent/internal/textwrite"
	"github.com/naluoxi/opscairn/proto/filemanagement"
)

type pathLock struct {
	token      chan struct{}
	references int
}

type Manager struct {
	mu    sync.Mutex
	paths map[string]*pathLock
}

func New() *Manager { return &Manager{paths: make(map[string]*pathLock)} }

// Only mutations from this Manager to the same canonical path are serialized.
// External writers, another Agent process and SSH clients do not take this lock.
func (m *Manager) lock(ctx context.Context, path string) (func(), error) {
	m.mu.Lock()
	entry := m.paths[path]
	if entry == nil {
		entry = &pathLock{token: make(chan struct{}, 1)}
		m.paths[path] = entry
	}
	entry.references++
	m.mu.Unlock()
	releaseReference := func() {
		m.mu.Lock()
		entry.references--
		if entry.references == 0 {
			delete(m.paths, path)
		}
		m.mu.Unlock()
	}
	select {
	case entry.token <- struct{}{}:
		return func() { <-entry.token; releaseReference() }, nil
	case <-ctx.Done():
		releaseReference()
		return nil, ctx.Err()
	}
}

type operationError string

func (e operationError) Error() string { return string(e) }

var (
	errInvalid     = operationError("invalid")
	errChanged     = operationError("changed")
	errUnsupported = operationError("unsupported")
	errMetadata    = operationError("metadata")
	errText        = operationError("invalid_text")
)

func textSaveError(err error) error {
	switch {
	case errors.Is(err, textwrite.ErrUnconfirmed):
		return operationError("unconfirmed")
	case errors.Is(err, textwrite.ErrChanged):
		return errChanged
	case errors.Is(err, textwrite.ErrMetadata):
		return errMetadata
	default:
		return err
	}
}

// One JSON line is followed by raw bytes only for upload. Reading through the
// same buffered reader preserves bytes prefetched alongside a short header.
func readRequest(reader *bufio.Reader) (filemanagement.Request, error) {
	var header bytes.Buffer
	var request filemanagement.Request
	for {
		fragment, err := reader.ReadSlice('\n')
		if header.Len()+len(fragment) > filemanagement.MaxMessageBytes {
			return request, errInvalid
		}
		header.Write(fragment)
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return request, err
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(header.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return request, err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return request, errInvalid
	}
	return request, nil
}

func (m *Manager) Serve(ctx context.Context, connection net.Conn) {
	reader := bufio.NewReaderSize(connection, 32<<10)
	request, err := readRequest(reader)
	if err != nil {
		return
	}
	encoder := json.NewEncoder(connection)
	encoder.SetEscapeHTML(false)
	var response filemanagement.Response
	if request.Operation == "upload" {
		response, err = m.upload(ctx, request, reader, func() error {
			return encoder.Encode(filemanagement.Response{Ready: true})
		})
	} else {
		response, err = m.Handle(ctx, request)
	}
	if err != nil {
		response = filemanagement.Response{Error: errorCode(err)}
	}
	if encoder.Encode(response) != nil {
		return
	}
	// Acknowledgement releases this stream only. A lost result never retries a write.
	_ = connection.SetReadDeadline(time.Now().Add(5 * time.Second))
	var ack [1]byte
	_, _ = io.ReadFull(reader, ack[:])
}

func typedError(err error) string {
	var code operationError
	if errors.As(err, &code) {
		return string(code)
	}
	return "operation_failed"
}
