//go:build !windows && !darwin

package smartcollector

import (
	"context"
	"os/exec"
)

func findSmartctl() (string, error) { return exec.LookPath("smartctl") }

func validWindowsDisk(string) bool                   { return false }
func windowsDiskPower(string) string                 { return "unknown" }
func windowsDisks(context.Context) ([]device, error) { return nil, exec.ErrNotFound }
