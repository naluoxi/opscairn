//go:build !linux

package spaceowner

import "context"

func StartLocal(context.Context, string) (*Service, func(), error) {
	return nil, nil, ErrUnavailable
}
