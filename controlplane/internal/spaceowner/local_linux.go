//go:build linux

package spaceowner

import (
	"context"
	"time"
)

const (
	internalSMBAddr = "127.0.0.1:1445"
	internalSMBPort = 1445
)

func StartLocal(ctx context.Context, dataDir string) (*Service, func(), error) {
	backend, err := NewDirectoryBackend(DirectoryConfig{
		DataDir: dataDir, RuntimeDir: "/run/opscairn-space",
		SMBPort: internalSMBPort, IsolatedRuntime: true,
	})
	if err != nil {
		return nil, nil, err
	}
	service, err := NewService(backend, internalSMBAddr)
	if err != nil {
		return nil, nil, err
	}
	lifetime, cancel := context.WithCancel(ctx)
	expiryDone := make(chan struct{})
	stop := func() {
		cancel()
		<-expiryDone
		cleanup, done := context.WithTimeout(context.Background(), 15*time.Second)
		defer done()
		_ = service.Close(cleanup)
		_ = backend.Close(cleanup)
	}
	if err := backend.Start(lifetime); err != nil {
		close(expiryDone)
		stop()
		return nil, nil, err
	}
	go func() {
		defer close(expiryDone)
		service.RunExpiry(lifetime)
	}()
	return service, stop, nil
}
