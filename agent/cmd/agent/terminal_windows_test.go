package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func TestWindowsTerminalPowerShell(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	manager := newTerminalManager()
	session, err := manager.open("powershell", "", 80, 24, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	messages := make(chan *agentv1.AgentMessage, 32)
	stop := make(chan struct{})
	defer close(stop)
	go manager.pump(session, messages, stop)
	if err := session.resize(95, 28); err != nil {
		t.Fatal(err)
	}
	if err := session.writeInput([]byte("Write-Output ('HOME_' + (Get-Location).Path); Write-Output ('SIZE_' + $Host.UI.RawUI.WindowSize.Width); Write-Output ('HISTORY_' + (Get-PSReadLineOption).HistorySaveStyle); exit 17\r")); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	timeout := time.After(15 * time.Second)
	for {
		select {
		case message := <-messages:
			if closed := message.GetTerminalClosed(); closed != nil {
				if closed.ExitCode != 17 {
					t.Fatalf("exit = %d, output %q", closed.ExitCode, output.String())
				}
				for _, marker := range []string{"HOME_" + filepath.Clean(home), "SIZE_95", "HISTORY_SaveNothing"} {
					if !strings.Contains(output.String(), marker) {
						t.Fatalf("missing %q in %q", marker, output.String())
					}
				}
				return
			}
			output.Write(message.GetTerminalOutput().GetData())
		case <-timeout:
			t.Fatalf("terminal did not exit, output %q", output.String())
		}
	}
}

func TestWindowsTerminalCloseWithUndrainedOutput(t *testing.T) {
	manager := newTerminalManager()
	session, err := manager.open("close", "cmd", 80, 24, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	messages := make(chan *agentv1.AgentMessage)
	stop := make(chan struct{})
	defer close(stop)
	go manager.pump(session, messages, stop)
	session.close()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case message := <-messages:
			if message.GetTerminalClosed() != nil {
				return
			}
		case <-timeout:
			t.Fatal("ConPTY hung on close")
		}
	}
}
