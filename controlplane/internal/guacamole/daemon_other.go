//go:build !linux

package guacamole

import (
	"context"
	"errors"
)

const DaemonAddress = "127.0.0.1:4822"

func StartDaemon(context.Context) (func(), error) {
	return nil, errors.New("bundled guacd requires the Linux Panel image")
}
