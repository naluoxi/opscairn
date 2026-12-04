package personalspace

import "testing"

func TestDarwinMountPath(t *testing.T) {
	const id = "6f6c1c5f-7515-4bbe-a505-eb8727ac9332"
	for _, test := range []struct {
		path string
		ok   bool
	}{
		{"/Users/Example User/state/personal-space-mounts/" + id, true},
		{"/private/var/state/personal-space-mounts/" + id, true},
		{"personal-space-mounts/" + id, false},
		{"/mnt/opscairn/" + id, false},
		{"/tmp/../tmp/personal-space-mounts/" + id, false},
		{"/private/tmp/personal-space-mounts/" + id + "/", false},
		{"/private/tmp/personal-space-mounts/different-lease-id", false},
		{"/private/tmp/\nescape/personal-space-mounts/" + id, false},
	} {
		if got := ValidDarwinPath(test.path, id); got != test.ok {
			t.Errorf("ValidDarwinPath(%q, id) = %v, want %v", test.path, got, test.ok)
		}
	}
}
