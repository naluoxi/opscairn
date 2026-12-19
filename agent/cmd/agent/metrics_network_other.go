//go:build !linux && !windows && !darwin

package main

import (
	"context"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func newNetworkSampler(context.Context) (func(*agentv1.HostDetails), func()) {
	return nil, func() {}
}

func connectionCount(context.Context, string) *uint32 {
	return nil
}
