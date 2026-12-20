package main

import (
	"os"
	"os/user"
	"path/filepath"
)

const (
	darwinLabel       = "io.github.naluoxi.opscairn.agent"
	legacyDarwinLabel = "cn.naluoxi.opscairn-agent"
)

var (
	darwinSystemRoot  = "/Library/Application Support/OpsCairn Agent"
	darwinServiceUser = "_opscairn_agent"
)

// Remote updates keep the existing launchd job and its original entry.
func darwinServiceLabel(label string) bool {
	return label == darwinLabel || label == legacyDarwinLabel
}

func localInstallMethod(statePath string) string {
	if os.Getppid() != 1 || !darwinServiceLabel(os.Getenv("XPC_SERVICE_NAME")) || os.Geteuid() == 0 {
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
