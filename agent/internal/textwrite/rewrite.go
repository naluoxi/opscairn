// Package textwrite rewrites bounded text on a verified, open file.
package textwrite

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
)

var (
	ErrChanged     = errors.New("text changed before writing")
	ErrMetadata    = errors.New("writing could change file privileges")
	ErrUnconfirmed = errors.New("text write outcome unknown")
)

var locks [64]sync.Mutex

// Lock coordinates Unix text reads and edits across Agent entry points, including
// aliases of the same file. External writers do not participate in these locks.
func Lock(dev, ino uint64) func() {
	mu := &locks[(dev^ino)%uint64(len(locks))]
	mu.Lock()
	return mu.Unlock
}

type target interface {
	io.ReaderAt
	io.WriteSeeker
	Truncate(int64) error
	Sync() error
}

// Rewrite requires a pinned, read/write handle opened without truncation.
// Callers also check the path binding and the resulting version before success.
func Rewrite(ctx context.Context, file *os.File, before, after string) error {
	return rewrite(ctx, file, before, after, func() error { return checkMetadata(file) })
}

func rewrite(ctx context.Context, file target, before, after string, check func() error) error {
	if err := verify(file, before); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if before == after {
		return nil
	}
	// Once the first mutation starts, finish even if the request is cancelled.
	partial, err := write(file, before, after)
	if err == nil {
		if verify(file, after) != nil {
			return ErrUnconfirmed
		}
		return nil
	}

	// Restore only a known partial result. Never blindly overwrite a change
	// made by another writer or retry a write whose outcome is uncertain.
	if verify(file, partial) != nil {
		return ErrUnconfirmed
	}
	if partial != before {
		if check() != nil {
			return ErrUnconfirmed
		}
		if _, restoreErr := write(file, partial, before); restoreErr != nil || verify(file, before) != nil {
			return ErrUnconfirmed
		}
	}
	return err
}

// write returns the expected contents at the point of failure.
func write(file target, before, after string) (string, error) {
	// Use the private descriptor's offset. WriteAt can discard the partial
	// byte count when an underlying write returns both progress and ENOSPC.
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return before, err
	}
	n, err := file.Write([]byte(after))
	if err == nil && n != len(after) {
		err = io.ErrShortWrite
	}
	if err == nil && n < len(before) {
		err = file.Truncate(int64(n))
	}
	if err != nil {
		return after[:n] + before[min(n, len(before)):], err
	}
	return after, file.Sync()
}

func verify(file io.ReaderAt, content string) error {
	buf := make([]byte, len(content)+1)
	n, err := file.ReadAt(buf, 0)
	if err != nil && err != io.EOF {
		return err
	}
	if n != len(content) || string(buf[:n]) != content {
		return ErrChanged
	}
	return nil
}
