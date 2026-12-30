package workspace

import "testing"

func TestNetworkValidation(t *testing.T) {
	c := DefaultConfig()
	if !c.Valid() {
		t.Fatal("legacy settings")
	}
	n := &Network{Mode: "restricted", Rules: []Rule{{IP: "192.0.2.5", Protocol: "tcp", Ports: "7890"}}}
	c.Network = n
	for _, bad := range []string{"", "53", "1-100", "850-855", "08", "1,1", "2,1", "10-15,12", "2-1", "65536", "80; drop", "0", "-2", "3, 5"} {
		n.Rules[0].Ports = bad
		if c.Valid() {
			t.Errorf("accepted %q", bad)
		}
	}
	n.Rules[0].Ports = "7890,8000-8020"
	if !c.Valid() {
		t.Fatal("valid ports rejected")
	}
	for _, bad := range []string{"hostname", "192.0.2.1/32", "127.0.0.1", "::ffff:10.0.0.1", "::1", "fe80::1", "169.254.169.254", "ff02::1", "::", "224.1.2.3"} {
		n.Rules[0].IP = bad
		if c.Valid() {
			t.Errorf("accepted %q", bad)
		}
	}
	n.Rules[0].IP = "2001:db8::2"
	n.Mode = "offline"
	if c.Valid() {
		t.Fatal("offline exception")
	}
	n.Rules = nil
	n.Variables = []Variable{{Name: "A"}, {Name: "A"}}
	if c.Valid() {
		t.Fatal("duplicate variable")
	}
}
