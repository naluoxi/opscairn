package tcpstream

import "testing"

func TestReverseAddr(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "0.0.0.0", "192.0.2.10", "::1", "::", "2001:db8::1"} {
		for _, port := range []int{1, 65535} {
			addr, err := ReverseAddr(address, port)
			if err != nil {
				t.Fatal(err)
			}
			wire := ReverseBind(addr).GetBind()
			if wire.GetAddress() != address || int(wire.GetPort()) != port {
				t.Fatalf("address changed in transit: %v", wire)
			}
		}
	}
	for _, address := range []string{"", "*", "localhost", "host.example", " 127.0.0.1", "127.0.0.1:80", "[::1]", "::ffff:127.0.0.1", "fe80::1%eth0", "255.255.255.255", "224.0.0.1", "ff02::1"} {
		if _, err := ReverseAddr(address, 80); err == nil {
			t.Errorf("invalid address accepted: %q", address)
		}
	}
	for _, port := range []int{-1, 0, 65536} {
		if _, err := ReverseAddr("127.0.0.1", port); err == nil {
			t.Errorf("invalid port accepted: %d", port)
		}
	}
}
