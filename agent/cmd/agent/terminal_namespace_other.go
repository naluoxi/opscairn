//go:build !linux

package main

import (
	"os"
	"os/exec"
)

func configureTerminalNamespace(*exec.Cmd) bool { return false }
func namespaceUnavailable(error) bool           { return false }

func (*terminalSession) mountNamespace() (*os.File, error) { return nil, nil }
