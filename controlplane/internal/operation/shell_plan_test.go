package operation

import (
	"reflect"
	"strings"
	"testing"
)

func TestPlanShellCommandLiteralOperands(t *testing.T) {
	for _, item := range []struct {
		command string
		want    shellCommandPlan
	}{
		{"cat /tmp/a", shellCommandPlan{Name: "cat", Paths: []string{"/tmp/a"}}},
		{"/bin/cat -ns -- '/tmp/a file' /tmp/b", shellCommandPlan{Name: "cat", Options: []string{"-n", "-s"}, Paths: []string{"/tmp/a file", "/tmp/b"}}},
		{"cat --show-all /tmp/a", shellCommandPlan{Name: "cat", Options: []string{"-A"}, Paths: []string{"/tmp/a"}}},
		{"grep error /tmp/log", shellCommandPlan{Name: "grep", Pattern: "error", Paths: []string{"/tmp/log"}}},
		{"/usr/bin/grep -inA3 -m 2 'error message' /tmp/a /tmp/b", shellCommandPlan{Name: "grep", Options: []string{"-i", "-n", "-A", "3", "-m", "2"}, Pattern: "error message", Paths: []string{"/tmp/a", "/tmp/b"}}},
		{"grep --fixed-strings --context=0 --regexp=-error /tmp/log", shellCommandPlan{Name: "grep", Options: []string{"-F", "-C", "0"}, Pattern: "-error", Paths: []string{"/tmp/log"}}},
		{"grep -e '' /tmp/log", shellCommandPlan{Name: "grep", Pattern: "", Paths: []string{"/tmp/log"}}},
		{"grep -- -error /tmp/log", shellCommandPlan{Name: "grep", Pattern: "-error", Paths: []string{"/tmp/log"}}},
		{"touch -amc /tmp/a", shellCommandPlan{Name: "touch", Options: []string{"-a", "-m", "-c"}, Paths: []string{"/tmp/a"}, Write: true}},
		{"mkdir --parents /tmp/link/../a", shellCommandPlan{Name: "mkdir", Options: []string{"-p"}, Paths: []string{"/tmp/link/../a"}, Write: true}},
		{"rm -rf /tmp/a /tmp/b", shellCommandPlan{Name: "rm", Options: []string{"-r", "-f"}, Paths: []string{"/tmp/a", "/tmp/b"}, Write: true, Delete: true}},
		{"/usr/bin/rm --recursive --force /tmp/a", shellCommandPlan{Name: "rm", Options: []string{"-r", "-f"}, Paths: []string{"/tmp/a"}, Write: true, Delete: true}},
		{"rmdir /tmp/a", shellCommandPlan{Name: "rmdir", Paths: []string{"/tmp/a"}, Write: true, Delete: true}},
		{"systemctl status nginx", shellCommandPlan{Name: "systemctl", Action: "status", Paths: []string{"nginx"}}},
		{"systemctl --no-pager --no-ask-password -l status nginx.service --lines=5", shellCommandPlan{Name: "systemctl", Action: "status", Options: []string{"--full", "--lines=5"}, Paths: []string{"nginx.service"}}},
		{"systemctl status -n 0 worker@one.service", shellCommandPlan{Name: "systemctl", Action: "status", Options: []string{"--lines=0"}, Paths: []string{"worker@one.service"}}},
		{"systemctl status", shellCommandPlan{Name: "systemctl", Action: "status"}},
	} {
		t.Run(item.command, func(t *testing.T) {
			got, ok := planShellCommand(item.command)
			if !ok || !reflect.DeepEqual(got, item.want) {
				t.Fatalf("plan=%+v accepted=%t want=%+v", got, ok, item.want)
			}
		})
	}
}

func TestPlanShellCommandRejectsUnboundedInputs(t *testing.T) {
	for _, command := range []string{
		"", "cat", "cat -", "cat /tmp/a -", "cat ''", "cat --help /tmp/a", "cat /tmp/a --number",
		"/tmp/cat /tmp/a", "env cat /tmp/a", "cat $HOME/file", "cat /tmp/*", "cat /tmp/a | grep error",
		"grep error", "grep error -", "grep -f /tmp/patterns /tmp/a", "grep --file=/tmp/patterns /tmp/a",
		"grep -r error /tmp/a", "grep --recursive error /tmp/a", "grep --pre=evil error /tmp/a",
		"grep -e one -e two /tmp/a", "grep --regexp=one --regexp=two /tmp/a",
		"grep -A -1 error /tmp/a", "grep --context=99999999999999999999 error /tmp/a", "grep -m error /tmp/a",
		"grep --color=always error /tmp/a", "grep -n", "grep --max-count", "grep --regexp",
		"touch -r /etc/shadow /tmp/a", "touch --reference=/etc/shadow /tmp/a", "touch -d tomorrow /tmp/a",
		"touch -h /tmp/a", "mkdir -m 777 /tmp/a", "mkdir -p", "mkdir /tmp/a -p",
		"rm --no-preserve-root -rf /tmp/a", "rm --preserve-root=all -rf /tmp/a", "rm -i /tmp/a", "rm -rf",
		"rm /tmp/a /tmp/b && true", "rmdir -p /tmp/a/b", "rmdir --parents /tmp/a/b",
		"systemctl restart nginx other.service", "systemctl --host=other status nginx", "systemctl status nginx --user",
		"systemctl -H other status nginx", "systemctl status --machine=other nginx", "systemctl status /tmp/unit",
		"systemctl status 'nginx*'", "systemctl status --root=/tmp nginx", "systemctl status -n -1 nginx",
	} {
		t.Run(command, func(t *testing.T) {
			if plan, ok := planShellCommand(command); ok {
				t.Fatalf("unbounded command accepted: %+v", plan)
			}
		})
	}
}

func TestPlanShellCommandOperandLimits(t *testing.T) {
	for _, name := range []string{"cat", "grep error", "touch", "mkdir", "rm -rf"} {
		limit := 16
		if name == "cat" || strings.HasPrefix(name, "grep") {
			limit = 6
		}
		command := name + strings.Repeat(" /tmp/a", limit)
		if _, ok := planShellCommand(command); !ok {
			t.Errorf("valid limit rejected: %s", name)
		}
		if _, ok := planShellCommand(command + " /tmp/extra"); ok {
			t.Errorf("unbounded operands accepted: %s", name)
		}
	}
}

func TestShellFilePlansModeDecisions(t *testing.T) {
	for _, command := range []string{
		"cat /tmp/a", "cat /etc/os-release", "grep error /tmp/log", "systemctl status nginx",
		"touch /tmp/a", "mkdir /tmp/a", "mkdir -p /tmp/a/b", "rm -rf /tmp/a", "rmdir /tmp/a",
	} {
		plan, ok := planShellCommand(command)
		if !ok {
			t.Fatalf("fixture did not produce a plan: %s", command)
		}
		facts := ShellReviewFacts{}
		if plan.Delete {
			facts.Targets = []ShellTargetReviewFact{{Path: plan.Paths[0], Fingerprint: strings.Repeat("a", 64), Owned: true}}
		}
		for _, mode := range []Mode{RequestApproval, ApproveForMe} {
			risk := shellRiskWithFacts(mode, command, "/workspace", facts)
			wantApproval := mode != FullAccess
			if risk.Denied || risk.Mandatory || risk.Approval != wantApproval {
				t.Errorf("%s %q: %+v wantApproval=%t", mode, command, risk, wantApproval)
			}
		}
	}
}

func TestShellFilePlansProtectedTargets(t *testing.T) {
	for _, command := range []string{
		"cat /etc/shadow", "cat /tmp/.ssh/../a", "grep error /proc/1/environ", "cat /tmp/a.key", "cat /tmp/.env.local",
		"touch /etc/sudoers", "touch /tmp/.git/../a", "mkdir /tmp/.aws/a",
		"rm -rf /", "rm -rf /tmp", "rm -rf .", "rm -rf ..", "rm -rf /workspace",
		"rm -rf /workspace/sub/..", "rmdir /workspace", "rm -rf /tmp/.git/../a",
	} {
		for _, mode := range []Mode{RequestApproval, ApproveForMe} {
			risk := shellRisk(mode, command, "/workspace")
			if !risk.Mandatory || risk.Denied && risk.Approval || !risk.Denied && (!risk.Approval || !risk.Review) {
				t.Errorf("%s %q bypassed target floor: %+v", mode, command, risk)
			}
		}
	}
}

func TestShellApplicationConfigNamesDoNotImplySecretsOrPlatformOwnership(t *testing.T) {
	for _, command := range []string{"touch /etc/a", "touch /etc/../tmp/a", "rm -rf /etc/a", "rm /tmp/config.yaml"} {
		for _, mode := range []Mode{RequestApproval, ApproveForMe} {
			risk := shellRisk(mode, command, "/workspace")
			if risk.Denied || risk.Mandatory || !risk.Approval || risk.Review != (mode != RequestApproval) {
				t.Errorf("application configuration became a hard platform boundary: %s %q %+v", mode, command, risk)
			}
		}
	}
	if risk := shellRisk(FullAccess, "cat /tmp/config.yaml", "/workspace"); risk.Denied || risk.Mandatory {
		t.Errorf("a generic filename was treated as the platform's own configuration: %+v", risk)
	}
}
