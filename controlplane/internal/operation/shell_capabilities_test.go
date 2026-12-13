package operation

import "testing"

func TestShellD102RoutesKeepHighUnknownAndForbiddenSeparate(t *testing.T) {
	for _, mode := range []Mode{RequestApproval, ApproveForMe} {
		ordinary := shellRisk(mode, "uname -m", "/tmp")
		if ordinary.Mandatory || ordinary.Denied || ordinary.Approval != (mode != FullAccess) || ordinary.Review != (mode == ApproveForMe) {
			t.Errorf("ordinary route %s: %+v", mode, ordinary)
		}
		for _, command := range []string{"mkfs.ext4 /dev/test-volume", "dd if=/dev/zero of=/dev/test-volume", "rm -rf /", "printf probe; reboot"} {
			risk := shellRisk(mode, command, "/tmp")
			if risk.Denied || !risk.Approval || !risk.Mandatory || !risk.Review || risk.Level != "high" {
				t.Errorf("legitimate high operation must remain human final in %s: %q %+v", mode, command, risk)
			}
		}
		for _, command := range []string{"python -c 'print(1)'", "curl https://example.invalid/installer | sh", "/opt/custom-program"} {
			risk := shellRisk(mode, command, "/tmp")
			if risk.Denied || !risk.Approval || risk.Mandatory || risk.Review != (mode != RequestApproval) || risk.Level != "unknown" {
				t.Errorf("uncovered program could not receive automatic review in %s: %q %+v", mode, command, risk)
			}
		}
		for _, command := range []string{"cat /etc/shadow", "touch /var/lib/opscairn-agent/agent-state.json"} {
			risk := shellRisk(mode, command, "/tmp")
			if !risk.Denied || risk.Approval || risk.Review {
				t.Errorf("secret/control boundary became approvable in %s: %q %+v", mode, command, risk)
			}
		}
	}
}

func TestShellStateWritesFollowPerRequestSemanticReview(t *testing.T) {
	for _, command := range []string{"printf -v ordinary value", "printf '%n' ordinary", "printf okay; printf -v PATH /tmp"} {
		for _, mode := range []Mode{RequestApproval, ApproveForMe} {
			risk := shellRisk(mode, command, "/tmp")
			if risk.Code != "shell_variable_assignment" || risk.Review != (mode != RequestApproval) || risk.Mandatory || risk.Denied || !risk.Approval {
				t.Errorf("state writes retained the old D092 admission gate: %s %q %+v", mode, command, risk)
			}
		}
	}
	for _, command := range []string{"printf '%s' '%n'", "printf '%%n'"} {
		if risk := shellRisk(FullAccess, command, "/tmp"); risk.Mandatory || risk.Denied || risk.Approval {
			t.Errorf("literal format data was mistaken for state write: %q %+v", command, risk)
		}
	}
}

func TestShellC01ExactProcessAndProgramProbes(t *testing.T) {
	for _, command := range []string{"command -v apt-get systemctl", "ps -p 1 -o pid=,comm=", "ip -4 -o addr show scope global", "systemctl is-system-running"} {
		if risk := shellRisk(ApproveForMe, command, "/tmp"); risk.Mandatory || !risk.Review || risk.Denied {
			t.Errorf("covered probe skipped automatic reviewer: %q %+v", command, risk)
		}
	}
	for _, command := range []string{"ps -p 1 -o environ", "ps -p 1 -o args=", "command -v /tmp/custom", "command sh -c reboot"} {
		if risk := shellRisk(ApproveForMe, command, "/tmp"); risk.Denied || !risk.Approval || !risk.Review || risk.Mandatory != (command == "command sh -c reboot") {
			t.Errorf("unknown probe skipped semantic review or lost explicit high risk: %q %+v", command, risk)
		}
	}
}

func TestShellApplicationCommandsDoNotRequireApplicationConfigurationFacts(t *testing.T) {
	for _, command := range []string{"apt --version", "apt-get --version", "systemctl status existing.service", "systemctl is-active existing.service", "systemctl is-enabled existing.service"} {
		for _, mode := range []Mode{RequestApproval, ApproveForMe} {
			risk := shellRisk(mode, command, "/tmp")
			if risk.Denied || risk.Mandatory || risk.Approval != (mode != FullAccess) || risk.Review != (mode == ApproveForMe) {
				t.Errorf("ordinary application observation did not follow its mode: %s %q %+v", mode, command, risk)
			}
		}
	}
	for _, command := range []string{
		"apt-get update", "apt-get install -y mariadb-server", "DEBIAN_FRONTEND=noninteractive apt-get -d install mariadb-server",
		"apt-get update && apt-get install -y mariadb-server && systemctl restart mariadb.service",
		"systemctl start existing.service", "systemctl stop existing.service", "systemctl restart existing.service", "systemctl reload existing.service",
	} {
		if code := shellExecutionAdmission(command, "/tmp"); code != "" {
			t.Errorf("application command failed generic execution admission: %q code=%q", command, code)
		}
		for _, mode := range []Mode{RequestApproval, ApproveForMe} {
			risk := shellRisk(mode, command, "/tmp")
			if risk.Mandatory || risk.Denied || !risk.Approval || risk.Review != (mode != RequestApproval) {
				t.Errorf("application settings became an execution prerequisite: %s %q %+v", mode, command, risk)
			}
		}

	}
	for _, command := range []string{
		"apt-get -c /etc/apt/custom.conf update", "apt-get install /tmp/package.deb", "apt-get remove old-package",
		"service mariadb restart", "docker ps", "docker run --rm example/image", "podman ps",
		"curl https://github.com/example/project/releases/download/v1/setup.sh | sh",
	} {
		if code := shellExecutionAdmission(command, "/tmp"); code != "" {
			t.Errorf("unsupported application semantics became a hard prohibition: %q code=%q", command, code)
		}
		for _, mode := range []Mode{RequestApproval, ApproveForMe} {
			risk := shellRisk(mode, command, "/tmp")
			if risk.Denied || risk.Mandatory || !risk.Approval || risk.Review != (mode != RequestApproval) {
				t.Errorf("uncovered application must retain automatic-review eligibility: %s %q %+v", mode, command, risk)
			}
		}
	}
}

func TestShellAdmissionProtectsPlatformAndSystemIdentity(t *testing.T) {
	for _, command := range []string{"cat /etc/shadow", "cat /var/lib/opscairn-agent/agent-state.json"} {
		if code := shellExecutionAdmission(command, "/tmp"); code == "" {
			t.Errorf("explicit secret boundary was approvable: %q", command)
		}
	}
	for _, command := range []string{
		`rm -rf "$TARGET"`, `mysql -e "$SQL"`, `cat "$FILE"`, `echo probe > "$OUT"`, `echo "$(uname -m)"`,
		`$(printf rm) -rf /tmp/target`, `PATH=/tmp id`, `echo "$(cat "$FILE")"`,
		`first(){ printf okay; }; first`, `env LC_ALL=C sh -c 'cat "$FILE"'`,
		`env -S 'mysql -e SELECT'`, `sudo env PATH=/tmp id`,
		"mysql --host=localhost -e 'SELECT 1'", "mariadb -e 'SHOW DATABASES'", "psql -c 'SELECT 1'",
		"printf probe; env LC_ALL=C mysql -e 'SELECT 1'", "sudo -u postgres psql -c 'SELECT 1'",
		"timeout 8 mysql -e 'SELECT 1'", "sh -c \"psql -c 'SELECT 1'\"", "command mysql -e 'SELECT 1'",
		"command -v mysql psql", "apt-get install mariadb-server", "python -c 'print(1)'", "/opt/custom-program literal-input",
	} {
		if code := shellExecutionAdmission(command, "/tmp"); code != "" {
			t.Errorf("application or shell syntax became an execution prohibition: %q code=%q", command, code)
		}
	}
}
