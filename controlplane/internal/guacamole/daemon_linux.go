//go:build linux

package guacamole

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const DaemonAddress = "127.0.0.1:4822"

func StartDaemon(ctx context.Context) (func(), error) {
	lifetime, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(lifetime, "/usr/local/sbin/guacd", "-f", "-b", "127.0.0.1", "-l", "4822")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8", "HOME=/var/lib/guacd"}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}, Pdeathsig: syscall.SIGTERM}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		if lifetime.Err() == nil {
			log.Printf("[rdp] guacd stopped: %v", err)
		}
		close(exited)
	}()
	stop := func() {
		cancel()
		<-exited
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-timeout.C:
			stop()
			return nil, errors.New("guacd did not listen")
		case <-exited:
			cancel()
			return nil, errors.New("guacd exited before startup")
		case <-poll.C:
			conn, err := net.DialTimeout("tcp4", DaemonAddress, 50*time.Millisecond)
			if err == nil {
				conn.Close()
				return stop, nil
			}
		}
	}
}
