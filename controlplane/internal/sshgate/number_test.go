package sshgate

import "testing"

func TestLoginNumbers(t *testing.T) {
	for raw, want := range map[string]string{
		"alex": "alex", "a.b-c_2+2": "a.b-c_2+002", "alex+1+2": "alex+001+02",
		"alex+0008+009": "alex+008+09", "alex+999+99": "alex+999+99",
		"alex+1000+100": "alex+1000+100", "alex+9223372036854775807+1": "alex+9223372036854775807+01",
	} {
		login, err := ParseLogin(raw)
		if err != nil || login.String() != want {
			t.Errorf("parse %q: %v, %v", raw, login, err)
		}
		if back, err := ParseLogin(want); err != nil || back != login {
			t.Errorf("round trip %q: %v", raw, back)
		}
	}
	for _, raw := range []string{"", "+1+2", "alex+", "alex+0", "alex+00+1", "alex+-3", "alex+1+0", "alex++1", "alex+1+2+3", "alex+1+", "alex+0x12", "alex+ 1", "alex+1_2", "alex+1+9223372036854775808", "alex+1+ssh", "alex@x+1"} {
		if _, err := ParseLogin(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
