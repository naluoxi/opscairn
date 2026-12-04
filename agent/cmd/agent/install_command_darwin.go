package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// runServiceInstaller runs the verified Agent itself with dropped credentials.
// The installation script uses this for enrollment and offline identity checks.
func runServiceInstaller(args []string) int {
	if os.Geteuid() != 0 || len(args) < 4 || !filepath.IsAbs(args[2]) {
		return 1
	}
	uid, uidErr := strconv.ParseUint(args[0], 10, 32)
	gid, gidErr := strconv.ParseUint(args[1], 10, 32)
	if uidErr != nil || gidErr != nil || uid == 0 || gid == 0 {
		return 1
	}
	executable, err := os.Executable()
	if err != nil {
		return 1
	}
	cmd := exec.Command(executable, args[3:]...)
	cmd.Dir = "/"
	cmd.Env = []string{"HOME=" + args[2], "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)},
	}
	if cmd.Run() != nil {
		return 1
	}
	return 0
}
