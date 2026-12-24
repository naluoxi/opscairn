package gateterm

import "testing"

func TestDestinationUsesOnlyTheAuthorizedIP(t *testing.T) {
	for input, expected := range map[string]string{
		"localhost": "127.0.0.1", "::ffff:127.0.0.1": "127.0.0.1", "::1": "::1",
		"10.12.0.7": "10.12.0.7", "fd00:0:0::1": "fd00::1",
	} {
		if got, err := Destination(input, 5432); err != nil || got != expected {
			t.Errorf("Destination(%q) = %q, %v", input, got, err)
		}
	}
	for _, input := range []string{
		"", "localhost.", "db.internal", "127.1", "127.0.0.1:8080", "[::1]", "::1%lo", "0.0.0.0", "::",
		"169.254.169.254", "::ffff:169.254.169.254", "fe80::1", "224.0.0.1", "ff02::1", "255.255.255.255",
	} {
		if _, err := Destination(input, 5432); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	for _, port := range []int{-1, 0, 65536} {
		if _, err := Destination("127.0.0.1", port); err == nil {
			t.Errorf("accepted port %d", port)
		}
	}
}
