//go:build linux || darwin

package shellsession

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func protocolShells(t *testing.T, test func(*testing.T, string)) {
	t.Helper()
	for _, shell := range []string{"/bin/sh", "/bin/dash"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			if _, err := os.Stat(shell); err != nil {
				t.Skipf("real %s is not installed", shell)
			}
			test(t, shell)
		})
	}
}

func TestShellInputAndControlDescriptorAreScopedToUserEval(t *testing.T) {
	protocolShells(t, func(t *testing.T, shell string) {
		directory, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		child := filepath.Join(directory, "child")
		if err := os.Mkdir(child, 0700); err != nil {
			t.Fatal(err)
		}
		session, err := openWithShell(context.Background(), directory, shell)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		command := "OC_LOCAL=kept; export OC_ENV=exported; kept_function() { printf function; }; cat; read ignored || :; printf forbidden >&3; printf visible; cd child"
		first, err := session.Execute(ctx, 1, command)
		if err != nil || !first.OutcomeKnown || !first.StatePreserved || first.ExitCode != 0 || first.CWD != child || first.Stdout != "visible" || first.Stderr == "" {
			t.Fatalf("user eval read the protocol or corrupted control FD: %+v %v", first, err)
		}
		second, err := session.Execute(ctx, 2, "printf '%s/%s/' \"$OC_LOCAL\" \"$OC_ENV\"; kept_function; printf '/%s' \"$PWD\"")
		if err != nil || !second.StatePreserved || second.Stdout != "kept/exported/function/"+child || second.CWD != child {
			t.Fatalf("stdin/FD protection replaced the original parent shell state: %+v %v", second, err)
		}
	})
}

func TestDashConditionalEvalActuallySuppressesErrexit(t *testing.T) {
	if _, err := os.Stat("/bin/dash"); err != nil {
		t.Skip("requires the real dash interpreter")
	}
	output, err := exec.Command("/bin/dash", "-c", "if eval 'set -e; false; printf continued'; then printf success; fi").CombinedOutput()
	if err != nil || string(output) != "continuedsuccess" {
		t.Fatalf("the original dash failure mode was not reproduced: %q %v", output, err)
	}
}

func TestShellNormalExitAndErrexitAreKnownWithoutReplay(t *testing.T) {
	protocolShells(t, func(t *testing.T, shell string) {
		for _, item := range []struct {
			name, command, output string
			code                  int
		}{
			{"errexit", "printf x >> once; set -e; printf before; false; printf continued", "before", 1},
			{"exit", "printf x >> once; printf before; exit 7; printf continued", "before", 7},
			{"exec", "printf x >> once; exec /bin/sh -c 'printf replaced; exit 9'", "replaced", 9},
		} {
			t.Run(item.name, func(t *testing.T) {
				directory := t.TempDir()
				session, err := openWithShell(context.Background(), directory, shell)
				if err != nil {
					t.Fatal(err)
				}
				defer session.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				result, err := session.Execute(ctx, 1, item.command)
				if err != nil || !result.OutcomeKnown || result.StatePreserved || result.ExitCode != item.code || result.Stdout != item.output {
					t.Fatalf("normal process exit was hidden or reported as an unknown retry: %+v %v", result, err)
				}
				previous, err := session.Execute(ctx, 1, item.command)
				if err != nil || !previous.OutcomeKnown || previous.ExitCode != item.code || previous.StatePreserved {
					t.Fatal("duplicate did not return the original exited-shell receipt", err)
				}
				content, err := os.ReadFile(filepath.Join(directory, "once"))
				if err != nil || string(content) != "x" {
					t.Fatal("a normal exit caused command replay")
				}
				if _, err := session.Execute(ctx, 2, "printf must-not-run"); !errors.Is(err, ErrLost) {
					t.Fatal("normal exit silently rebuilt the parent shell", err)
				}
			})
		}
	})
}

func TestShellPersistentErrexitAppliesToFollowingRequest(t *testing.T) {
	protocolShells(t, func(t *testing.T, shell string) {
		session, err := openWithShell(context.Background(), t.TempDir(), shell)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		if result, err := session.Execute(context.Background(), 1, "set -e"); err != nil || !result.StatePreserved {
			t.Fatal("could not set the parent shell's actual errexit option", err)
		}
		result, err := session.Execute(context.Background(), 2, "false; printf continued")
		if err != nil || !result.OutcomeKnown || result.ExitCode != 1 || result.StatePreserved || result.Stdout != "" {
			t.Fatalf("the following request ignored persistent errexit: %+v %v", result, err)
		}
	})
}

func TestShellSignalOrBrokenProtocolCannotClaimConfirmedSuccess(t *testing.T) {
	protocolShells(t, func(t *testing.T, shell string) {
		for _, command := range []string{"kill -TERM $$", "printf x >> once; command() { :; }; printf visible"} {
			t.Run(command, func(t *testing.T) {
				session, err := openWithShell(context.Background(), t.TempDir(), shell)
				if err != nil {
					t.Fatal(err)
				}
				defer session.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
				defer cancel()
				result, err := session.Execute(ctx, 1, command)
				if !errors.Is(err, ErrLost) || result.OutcomeKnown || result.StatePreserved || strings.Contains(result.Stdout, "continued") {
					t.Fatalf("signal or altered protocol claimed a reliable surviving session: %+v %v", result, err)
				}
			})
		}
	})
}
