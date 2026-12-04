package smartcollector

import (
	"context"
	"os/exec"
)

func findSmartctl() (string, error) {
	for _, path := range []string{"/opt/homebrew/bin/smartctl", "/usr/local/bin/smartctl"} {
		if binary, err := exec.LookPath(path); err == nil {
			return binary, nil
		}
	}
	return exec.LookPath("smartctl")
}

func validWindowsDisk(string) bool                   { return false }
func windowsDiskPower(string) string                 { return "unknown" }
func windowsDisks(context.Context) ([]device, error) { return nil, exec.ErrNotFound }
