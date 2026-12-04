package shellsession

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
	"golang.org/x/sys/windows"
)

func TestPowerShellSession(t *testing.T) {
	cwd := t.TempDir()
	nested := filepath.Join(cwd, "状态 [test]")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	a, err := Open(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	first := `Set-Location -LiteralPath '状态 [test]'; $marker = '保留'; function Read-Mark { $marker }; [Console]::WriteLine($PID)`
	result, err := a.Execute(ctx, 1, first)
	if err != nil || !result.StatePreserved || !result.OutcomeKnown || result.ExitCode != 0 || result.CWD != nested {
		t.Fatalf("first command: %+v, %v", result, err)
	}
	pid := strings.TrimSpace(result.Stdout)
	command := `Read-Mark; [Console]::WriteLine($PID); [Console]::Error.WriteLine('错误流')`
	result, err = a.Execute(ctx, 2, command)
	if err != nil || result.CWD != nested || result.ExitCode != 0 ||
		strings.TrimSpace(result.Stdout) != "保留\r\n"+pid || strings.TrimSpace(result.Stderr) != "错误流" {
		t.Fatalf("continuation: %+v, %v", result, err)
	}
	previous, err := a.Execute(ctx, 2, command)
	if err != nil || previous != result {
		t.Fatalf("cached result: %+v, %v", previous, err)
	}
	if _, err := a.Execute(ctx, 2, "Write-Output changed"); !errors.Is(err, ErrOrder) {
		t.Fatalf("changed replay: %v", err)
	}
	other, err := b.Execute(ctx, 1, `[Console]::WriteLine($PID); $null -eq $marker`)
	if err != nil || other.CWD != cwd || strings.TrimSpace(other.Stdout) == pid+"\r\nTrue" || !strings.HasSuffix(strings.TrimSpace(other.Stdout), "\r\nTrue") {
		t.Fatalf("other session: %+v, %v", other, err)
	}
	result, err = a.Execute(ctx, 3, `& "$env:SystemRoot\System32\cmd.exe" /d /c 'exit 9'`)
	if err != nil || result.ExitCode != 9 || !result.StatePreserved {
		t.Fatalf("native exit: %+v, %v", result, err)
	}
	result, err = a.Execute(ctx, 4, `throw 'test failure'`)
	if err != nil || result.ExitCode != 1 || !result.StatePreserved || !strings.Contains(result.Stderr, "test failure") {
		t.Fatalf("PowerShell error: %+v, %v", result, err)
	}
	result, err = a.Execute(ctx, 5, `Write-Error 'non-terminating failure'`)
	if err != nil || result.ExitCode != 1 || !result.StatePreserved || !strings.Contains(result.Stderr, "non-terminating failure") {
		t.Fatalf("non-terminating PowerShell error: %+v, %v", result, err)
	}
	result, err = a.Execute(ctx, 6, `exit 7`)
	if err != nil || result.ExitCode != 7 || !result.OutcomeKnown || result.StatePreserved {
		t.Fatalf("shell exit: %+v, %v", result, err)
	}
	if err := b.CloseAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Execute(ctx, 2, "Write-Output closed"); !errors.Is(err, ErrLost) {
		t.Fatalf("closed session: %v", err)
	}
}

func TestPowerShellCancellationClosesJob(t *testing.T) {
	lifetime, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	s, err := Open(lifetime, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(lifetime)
	defer cancel()
	done := make(chan execution.Result, 1)
	go func() {
		result, _ := s.Execute(ctx, 1, `
$child = Start-Process -FilePath "$PSHOME\powershell.exe" -ArgumentList '-NoProfile','-NonInteractive','-Command','Start-Sleep -Seconds 120' -WindowStyle Hidden -PassThru
[Console]::WriteLine($child.Id)
Start-Sleep -Seconds 120
`)
		done <- result
	}()
	var child windows.Handle
	for child == 0 {
		select {
		case <-lifetime.Done():
			t.Fatal("did not observe the child process")
		case <-time.After(25 * time.Millisecond):
		}
		snapshot, err := s.Snapshot(1)
		if errors.Is(err, ErrBusy) {
			pid, err := strconv.ParseUint(strings.TrimSpace(snapshot.Stdout), 10, 32)
			if err == nil {
				child, err = windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	defer windows.CloseHandle(child)
	cancel()
	select {
	case result := <-done:
		if result.OutcomeKnown || result.StatePreserved || strings.TrimSpace(result.Stdout) == "" {
			t.Fatalf("cancelled result: %+v", result)
		}
	case <-lifetime.Done():
		t.Fatal("cancellation did not complete")
	}
	if status, err := windows.WaitForSingleObject(child, 5000); err != nil || status != windows.WAIT_OBJECT_0 {
		t.Fatalf("child was still running: status=%d err=%v", status, err)
	}
}
