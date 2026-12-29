package textwrite

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
)

var errDisk = errors.New("simulated disk error")

// Keep real file semantics and inject faults at individual mutation boundaries.
type faultyFile struct {
	*os.File
	fault  string
	writes int
	cancel context.CancelFunc
}

func (f *faultyFile) Write(p []byte) (int, error) {
	f.writes++
	if f.writes == 1 {
		switch f.fault {
		case "short", "external", "restore":
			n, err := f.File.Write(p[:2])
			if err != nil {
				return n, err
			}
			if f.fault == "external" {
				if _, err := f.File.WriteAt([]byte("other"), 0); err != nil {
					return n, err
				}
			}
			return n, errDisk
		case "cancel":
			f.cancel()
		}
	} else if f.fault == "restore" {
		return 0, errDisk
	}
	return f.File.Write(p)
}

func (f *faultyFile) Truncate(n int64) error {
	if f.fault == "truncate" && f.writes == 1 {
		return errDisk
	}
	return f.File.Truncate(n)
}

func (f *faultyFile) Sync() error {
	if f.writes == 1 {
		switch f.fault {
		case "sync":
			return errDisk
		case "verification":
			_, err := f.File.WriteAt([]byte("other"), 0)
			return err
		}
	}
	return f.File.Sync()
}

func TestRewriteFailureBoundaries(t *testing.T) {
	for _, tc := range []struct {
		fault, content, want string
		err                  error
		writes               int
	}{
		{"short", "new content", "start", errDisk, 2},
		{"truncate", "x", "start", errDisk, 2},
		{"sync", "", "start", errDisk, 2},
		{"sync", "longer than before", "start", errDisk, 2},
		{"restore", "new", "neart", ErrUnconfirmed, 2},
		{"external", "new", "other", ErrUnconfirmed, 1},
		{"verification", "new", "other", ErrUnconfirmed, 1},
		{"cancel", "end", "end", nil, 1},
		{"deadline", "end", "start", context.DeadlineExceeded, 0},
		{"stale", "end", "start", ErrChanged, 0},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "text")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if _, err := file.WriteString("start"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.fault == "deadline" {
				expired, stop := context.WithTimeout(ctx, 0)
				defer stop()
				ctx = expired
			}
			before := "start"
			if tc.fault == "stale" {
				before = "star"
			}
			f := &faultyFile{File: file, fault: tc.fault, cancel: cancel}
			err = rewrite(ctx, f, before, tc.content, func() error { return nil })
			if !errors.Is(err, tc.err) || f.writes != tc.writes {
				t.Fatalf("got %v after %d writes, want %v after %d", err, f.writes, tc.err, tc.writes)
			}
			got, err := io.ReadAll(io.NewSectionReader(file, 0, 1024))
			if err != nil || string(got) != tc.want {
				t.Fatalf("contents %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}
