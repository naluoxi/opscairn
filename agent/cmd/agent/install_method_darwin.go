package main

import (
	"os"
	"os/user"
	"path/filepath"
)

var (
	darwinLabel       = "cn.naluoxi.opscairn-agent"
	darwinSystemRoot  = "/Library/Application Support/OpsCairn Agent"
	darwinServiceUser = "_opscairn_agent"
)

func localInstallMethod(statePath string) string {
	if os.Getppid() != 1 || os.Getenv("XPC_SERVICE_NAME") != darwinLabel || os.Geteuid() == 0 {
		return ""
	}
	binary, err := os.Executable()
	if err != nil {
		return ""
	}
	if binary != darwinEntry(statePath) && binary != filepath.Join(filepath.Dir(statePath), "active-agent") &&
		binary != filepath.Join(filepath.Dir(statePath), ".opscairn-agent.candidate") {
		return ""
	}
	if darwinEntry(statePath) == filepath.Join(darwinSystemRoot, "opscairn-agent") &&
		statePath == filepath.Join(darwinSystemRoot, "state", "agent-state.json") {
		account, err := user.Current()
		if err == nil && account.Username == darwinServiceUser {
			return "darwin-launchdaemon"
		}
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return ""
	}
	root := filepath.Join(home, "Library", "Application Support", "OpsCairn Agent")
	if darwinEntry(statePath) != filepath.Join(root, "opscairn-agent") ||
		statePath != filepath.Join(root, "state", "agent-state.json") {
		return ""
	}
	return "darwin-launchd"
}
