package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	serviceRuntime = "/run/opscairn-agent"
	trialMarker    = serviceRuntime + "/trial"
	stopMarker     = serviceRuntime + "/stop-requested"
)

func updateLockPath() string {
	if _, err := os.Stat("/run"); os.IsNotExist(err) {
		return "/var/run/opscairn-agent-install.lock"
	}
	return "/run/opscairn-agent-install.lock"
}

func pidfile(method string) string {
	switch method {
	case "linux-sysvinit", "linux-busybox-init":
		return serviceRuntime + "/agent.pid"
	case "linux-openrc":
		return "/run/opscairn-agent.pid"
	default:
		return ""
	}
}

func pidMatches(path string, pid int) bool {
	raw, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(raw)) == strconv.Itoa(pid)
}

func markTrial(method string) error {
	if method != "linux-sysvinit" && method != "linux-busybox-init" {
		return nil
	}
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return err
	}
	i := strings.LastIndexByte(string(stat), ')')
	fields := strings.Fields(string(stat[i+1:]))
	if i < 0 || len(fields) < 20 {
		return errors.New("invalid process stat")
	}
	return atomicIdentityFile(trialMarker, fmt.Appendf(nil, "%d %s\n", os.Getpid(), fields[19]))
}

func recoverService(method string, parent int) {
	path := pidfile(method)
	// systemd and procd own respawn and registration.
	if path == "" {
		os.Exit(0)
	}
	// Do not race an operator starting, stopping, upgrading or removing the
	// service. Both locks close on exec before the replacement Agent starts.
	installer, err := updateLock(updateLockPath(), 0)
	if err != nil {
		os.Exit(0)
	}
	defer installer.Close()
	if method != "linux-openrc" {
		service, err := updateLock(filepath.Join(serviceRuntime, "service.lock"), 0)
		if err != nil {
			os.Exit(0)
		}
		defer service.Close()
	}
	if !pidMatches(path, parent) {
		os.Exit(0)
	}
	if _, err := os.Lstat(stopMarker); !os.IsNotExist(err) {
		os.Exit(0)
	}
	// Only recover the installed sibling. The executable may have been
	// renamed if the trial failed after committing its directory entry.
	exe, err := os.Executable()
	if err != nil {
		os.Exit(1)
	}
	live := filepath.Join(filepath.Dir(exe), "opscairn-agent")
	if filepath.Dir(filepath.Dir(live)) != "/usr/local/lib/opscairn-agent" {
		os.Exit(1)
	}
	if err := atomicIdentityFile(path, fmt.Appendf(nil, "%d\n", os.Getpid())); err != nil {
		os.Exit(1)
	}
	if _, err := os.Lstat(stopMarker); !os.IsNotExist(err) || !pidMatches(path, os.Getpid()) {
		os.Exit(0)
	}
	unix.Exec(live, append([]string{live}, os.Args[4:]...), os.Environ())
	os.Exit(1)
}

func guardAccountOK() bool { return os.Geteuid() == 0 }

func platformStartup() {}
