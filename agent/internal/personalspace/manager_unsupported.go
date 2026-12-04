//go:build !linux && !darwin

package personalspace

import "context"

func newBackend(context.Context, Options) (backend, error) { return nil, nil }
