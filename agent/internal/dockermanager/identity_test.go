package dockermanager

import (
	"strings"
	"testing"
)

func TestContainerIdentityRequiresConsistentMountEvidence(t *testing.T) {
	id := strings.Repeat("a", 64)
	mount := func(id, target string) string {
		return "1 2 0:1 /var/lib/docker/containers/" + id + "/" + target + " /etc/" + target + " ro - ext4 /dev/test rw\n"
	}
	good := mount(id, "hosts") + mount(id, "hostname")
	if got := containerIDFromMounts(good); got != id {
		t.Fatal("Docker identity not recognized", got)
	}
	for _, data := range []string{
		"",
		mount(id, "hosts"),
		mount(id, "hosts") + mount(id, "hosts"),
		mount("short", "hosts") + mount("short", "hostname"),
		mount(id, "hosts") + mount(strings.Repeat("b", 64), "hostname"),
		strings.ReplaceAll(good, "/containers/", "/unrelated/"),
	} {
		if got := containerIDFromMounts(data); got != "" {
			t.Fatal("unproven identity recognized", got)
		}
	}
}
