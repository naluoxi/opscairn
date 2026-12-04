//go:build !linux && !darwin && !windows

package shellsession

import (
	"context"
	"errors"

	"github.com/naluoxi/opscairn/proto/execution"
)

var ErrUnsupported = errors.New("persistent execution shells currently require Linux, macOS, or Windows")

type Session struct{}

func Open(context.Context, string) (*Session, error) {
	return nil, ErrUnsupported
}

func (*Session) Execute(context.Context, uint64, string) (execution.Result, error) {
	return execution.Result{ExitCode: -1, Notice: ErrUnsupported.Error()}, ErrUnsupported
}

func (*Session) ID() string { return "" }

func (*Session) Lookup(uint64) (execution.Result, error) {
	return execution.Result{}, ErrUnsupported
}

func (*Session) Snapshot(uint64) (execution.Result, error) {
	return execution.Result{}, ErrUnsupported
}

func (*Session) CloseAndWait(context.Context) error { return ErrUnsupported }

func (*Session) Close() {}
