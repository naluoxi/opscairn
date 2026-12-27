package agentsetup

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Compare decimal components by length first so 1.10.0 follows 1.9.0.
func newer(current, base string) bool {
	if !releaseVersion.MatchString(current) || !releaseVersion.MatchString(base) {
		return false
	}
	old := strings.Split(base, ".")
	for i, part := range strings.Split(current, ".") {
		if len(part) != len(old[i]) {
			return len(part) > len(old[i])
		}
		if part != old[i] {
			return part > old[i]
		}
	}
	return false
}

func TestSkillVersion(t *testing.T) {
	current, err := SkillVersion()
	if err != nil {
		t.Fatal(err)
	}
	for candidate, want := range map[string]bool{
		"1.10.0": true, "1.9.10": true, "2.0.0": true,
		"1.9.9": false, "1.8.10": false, "1.09.11": false, "v2": false, "": false,
	} {
		if newer(candidate, "1.9.9") != want {
			t.Errorf("unexpected comparison for %q", candidate)
		}
	}
	// GitHub checks out a merge of the PR onto its base. Outside PR CI the
	// source may have no Git history, so only check the embedded metadata.
	base := os.Getenv("OPSCAIRN_SKILLS_BASE")
	if base == "" {
		return
	}
	changed, err := exec.Command("git", "diff", "--name-only", "--end-of-options", base, "--", "skills/opscairn").Output()
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) == 0 {
		return
	}
	body, err := exec.Command("git", "show", "--end-of-options", base+":./"+skillPath).Output()
	if err != nil {
		t.Fatal(err)
	}
	old, err := metadataVersion(body)
	if err != nil {
		t.Fatal(err)
	}
	// The original, unversioned skill may be upgraded to any valid release.
	if old != "" && !newer(current, old) {
		t.Fatalf("bump SKILL.md metadata.version above %s for changes to:\n%s", old, changed)
	}
}
