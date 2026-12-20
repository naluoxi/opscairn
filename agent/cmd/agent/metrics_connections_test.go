//go:build darwin || windows || linux

package main

import (
	"context"
	"testing"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/proto"
)

func TestConnectionCountPresence(t *testing.T) {
	for _, original := range []*agentv1.HostDetails{
		{ConnectionCount: proto.Uint32(6)},
		{TcpConnectionCount: proto.Uint32(0)},
		{UdpConnectionCount: proto.Uint32(0)},
		{TcpConnectionCount: proto.Uint32(9), UdpConnectionCount: proto.Uint32(12)},
		{},
	} {
		wire, err := proto.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		var decoded agentv1.HostDetails
		if err := proto.Unmarshal(wire, &decoded); err != nil || !proto.Equal(original, &decoded) {
			t.Fatalf("lost optional connection count: %v, %v", &decoded, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var counter connectionCounter
	for _, protocol := range []string{"tcp", "udp"} {
		if counter.count(ctx, protocol) != nil {
			t.Fatalf("%s measurement should be unavailable after cancellation", protocol)
		}
	}
}

func BenchmarkConnectionCounts(b *testing.B) {
	var counter connectionCounter
	for b.Loop() {
		for _, protocol := range []string{"tcp", "udp"} {
			if counter.count(b.Context(), protocol) == nil {
				b.Fatalf("%s count unavailable", protocol)
			}
		}
	}
}
