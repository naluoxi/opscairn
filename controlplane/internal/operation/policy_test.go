package operation

import (
	"bytes"
	"os/exec"
	"runtime"
	"slices"
	"testing"
)

func TestShellRiskFloorAppliesToAllModes(t *testing.T) {
	for _, mode := range []Mode{RequestApproval, ApproveForMe} {
		for _, command := range []string{
			"date -s 2026-01-01", "date 102400002026", "rm -rf /", "rm -fr /tmp", "/bin/rm -r -f .",
			"rm --no-preserve-root -rf /tmp/example", "touch ../.ssh/authorized_keys", "printf x > /etc/sudoers",
			"date +%F -s tomorrow", "date -u -s tomorrow", "date --set=tomorrow",
		} {
			risk := shellRisk(mode, command, "/tmp")
			if !risk.Mandatory || risk.Denied || !risk.Approval || !risk.Review || risk.Level != "high" {
				t.Errorf("%s lost the human final decision for %q: %+v", mode, command, risk)
			}
		}
		for _, command := range []string{
			"env rm -rf /tmp/example", "echo okay && rm -rf /tmp/example", "sh -c 'rm -rf /tmp/example'",
			"printf x > /etc/example", "touch /etc/example", "touch -r /tmp/reference /tmp/example",
			"python -c 'print(1)'", "$(echo rm) -rf /tmp/example", "printf -v PATH /tmp/bin", "printf '%n' PATH",
			"systemctl --no-pager status --host=other", "service nginx status", "echo\u00a0okay", "ls\v-la", `"l\s"`,
		} {
			risk := shellRisk(mode, command, "/tmp")
			if risk.Mandatory || risk.Denied || !risk.Approval || risk.Review != (mode != RequestApproval) {
				t.Errorf("%s blocked semantic review for %q: %+v", mode, command, risk)
			}
		}
	}
}

func TestShellRiskDistinguishesLiteralData(t *testing.T) {
	for _, command := range []string{
		"pwd", "ls -la", "/bin/ls -la", "/usr/bin/printf '%s' okay",
		"printf '%s' 'rm -rf /'", "printf '%s' '-v'", "printf -- '-v'", "printf '%%n'", "printf '%s' '%n'", "cd '/tmp/a directory'",
		"date +%F", "date -u +%FT%TZ", "/bin/date +%s",
		"systemctl --no-pager status", "/usr/bin/systemctl --no-pager status nginx.service",
	} {
		if risk := shellRisk(ApproveForMe, command, "/tmp"); !risk.Approval || !risk.Review || risk.Mandatory {
			t.Errorf("ordinary shell skipped independent review: %q %+v", command, risk)
		}
		if risk := shellRisk(RequestApproval, command, "/tmp"); !risk.Approval {
			t.Errorf("request mode skipped: %q", command)
		}
		if risk := shellRisk(FullAccess, command, "/tmp"); risk.Denied || risk.Approval {
			t.Errorf("known command blocked in full access: %q %+v", command, risk)
		}
	}
}

func TestLiteralCommandMatchesPOSIXWords(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell word comparison")
	}
	for _, command := range []string{
		"echo\u00a0okay", "echo\vokay", "echo\fokay", "echo\u2003okay",
		`"l\s"`, `printf '%s' "a\qb"`, `printf '%s' "a\\b"`,
		`printf '%s' "a\"b"`, `printf '%s' "\$HOME"`, "printf '%s' \"\\`literal\"",
		"\tprintf\t'%s' 'two words' ''", `printf '%s' a\ b`, `p''r"i"ntf '%s' okay`,
	} {
		args, literal := literalCommand(command)
		if !literal {
			t.Fatalf("bounded literal rejected: %q", command)
		}
		// Only set/printf run here: the fixture command names become argv data.
		output, err := exec.Command("/bin/sh", "-c", "set -- "+command+"; printf '%s\\000' \"$@\"").Output()
		if err != nil {
			t.Fatalf("parse %q: %v", command, err)
		}
		var expected []string
		for _, word := range bytes.Split(bytes.TrimSuffix(output, []byte{0}), []byte{0}) {
			expected = append(expected, string(word))
		}
		if !slices.Equal(args, expected) {
			t.Errorf("%q: policy=%q shell=%q", command, args, expected)
		}
	}
}

func TestShellRiskCodesDistinguishCauses(t *testing.T) {
	for _, item := range []struct {
		command string
		code    string
		high    bool
	}{
		{"rm --no-preserve-root -rf /tmp/example", "shell_delete", true},
		{"rm -rf /tmp", "shell_delete_scope", true},
		{"mkfs.ext4 /dev/example", "shell_disk_write", true},
		{"chmod 777 /tmp/example", "shell_permission_change", true},
		{"sudo id", "shell_identity_change", true},
		{"kill 42", "shell_process_control", true},
		{"reboot", "shell_system_control", true},
		{"mount /dev/example /mnt", "shell_mount_change", true},
		{"service example restart", "shell_service_control", false},
		{"date -s tomorrow", "shell_clock_change", true},
		{"printf -v PATH /tmp/bin", "shell_variable_assignment", false},
		{"printf '%n' PATH", "shell_variable_assignment", false},
		{"touch /etc/example", "shell_path_review_required", false},
		{"touch -r /tmp/reference /tmp/example", "shell_path_unresolved", false},
		{"python script.py", "shell_command_unrecognized", false},
		{"echo x > /tmp/example", "shell_syntax_unresolved", false},
		{"/tmp/program", "shell_executable_untrusted", false},
	} {
		for _, mode := range []Mode{RequestApproval, ApproveForMe} {
			risk := shellRisk(mode, item.command, "/tmp")
			if risk.Code != item.code || !policyCode(risk.Code) || risk.Mandatory != item.high || risk.Denied || !risk.Approval || risk.Review != (item.high || mode != RequestApproval) {
				t.Errorf("%s %q: %+v", mode, item.command, risk)
			}
		}
	}
	if policyCode("破坏性操作；拒绝执行") || policyCode("") {
		t.Fatal("legacy explanation accepted as a public code")
	}
}
