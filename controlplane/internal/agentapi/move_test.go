package agentapi

import "testing"

func TestMoveCapabilityRequiresCurrentNativeAgent(t *testing.T) {
	for _, test := range []struct {
		name                      string
		files, native, move, want bool
	}{
		{"legacy", true, true, false, false},
		{"text-only-windows", true, false, false, false},
		{"missing-native", true, false, true, false},
		{"missing-files", false, true, true, false},
		{"current-linux", true, true, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			hub := NewHub()
			hub.conns["agent"] = &agentConn{filesCapable: test.files, nativeFilesCapable: test.native, nativeMoveCapable: test.move}
			if hub.NativeMoveSupport("agent") != test.want {
				t.Fatal("unexpected move admission")
			}
			if hub.NativeMoveSupport("absent") {
				t.Fatal("offline agent admitted")
			}
		})
	}
}
