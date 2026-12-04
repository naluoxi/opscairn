package jdbcworker

import (
	"context"
	"os"
	"time"
)

// The OS releases this advisory lock when a process exits. A stale lock file
// therefore cannot block reuse after a crash. The release directory is still
// published only by the existing final atomic rename.
func acquireInstallLock(ctx context.Context, path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			file.Close()
			return nil, err
		}
		unlock, err := tryInstallLock(file)
		if err != nil {
			file.Close()
			return nil, err
		}
		if unlock != nil {
			return func() { unlock(); file.Close() }, nil
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			file.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
