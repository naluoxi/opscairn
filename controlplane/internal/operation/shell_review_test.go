package operation

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestShellIndependentReviewAcceptsBoundedOperations(t *testing.T) {
	for _, command := range []string{
		"apt-get update",
		"apt-get install -y --no-install-recommends mariadb-server",
		"DEBIAN_FRONTEND=noninteractive apt-get install -y --download-only mariadb-server",
		"LANG=C.UTF-8 LC_ALL=C env DEBIAN_FRONTEND=noninteractive /usr/bin/apt-get install mariadb-server:amd64=1:11.8.6-1",
		"apt --version",
		"apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y mariadb-server",
		"uname -a | wc -l",
		"printf '%s\\n' hello | grep -F hello",
		"printf start; sleep 0.01; printf done",
		"(printf hello | wc -c) && { uname -s; whoami; }",
		"apt-get update 2>&1 && apt-get install -y mariadb-server",
	} {
		t.Run(command, func(t *testing.T) {
			facts := ShellReviewFacts{}
			risk := shellRiskWithFacts(ApproveForMe, command, "/tmp", facts)
			if risk.Denied || risk.Mandatory || !risk.Approval || !risk.Review {
				t.Fatalf("operation did not reach independent review: %+v", risk)
			}
			for _, mode := range []Mode{RequestApproval} {
				got := shellRiskWithFacts(mode, command, "/tmp", facts)
				if got.Denied || got.Mandatory || got.Approval != (mode == RequestApproval || strings.Contains(command, "apt") && !strings.Contains(command, "--version")) {
					t.Fatalf("controlled operation did not follow mode %s: %+v", mode, got)
				}
			}
		})
	}
}

func TestShellIndependentReviewPreservesHardBoundaries(t *testing.T) {
	for _, command := range []string{
		"apt-get update && rm -rf /",
		"apt-get update; touch /etc/review-boundary",
		"printf hello | cat /etc/shadow",
		"printf hello > /etc/review-boundary",
		"printf hello > /tmp/review-boundary",
		"PATH=/tmp apt-get install mariadb-server",
		"LD_PRELOAD=/tmp/hook.so apt-get install mariadb-server",
		"BASH_ENV=/tmp/hook apt-get install mariadb-server",
		"TZ=:/etc/shadow apt-get install mariadb-server",
		"DEBIAN_FRONTEND=$(touch /etc/review-boundary) apt-get install mariadb-server",
		"env -i DEBIAN_FRONTEND=noninteractive apt-get install mariadb-server",
		"env DEBIAN_FRONTEND=noninteractive env LC_ALL=C apt-get install mariadb-server",
		"apt-get -o DPkg::Pre-Invoke::='touch /etc/review-boundary' install mariadb-server",
		"apt-get install -oDPkg::Pre-Invoke::='touch /etc/review-boundary' mariadb-server",
		"apt-get -c /tmp/unknown-config install mariadb-server",
		"apt-get install --allow-unauthenticated mariadb-server",
		"apt-get install ./unknown.deb",
		"apt-get install https://example.invalid/unknown.deb",
		"apt-get install libc6-",
		"apt-get install libc6-:amd64",
		"apt-get install 'libc6-*'",
		"apt-get purge libc6",
		"apt-get autoremove",
		"apt-get dist-upgrade",
		"sh -c 'apt-get update; touch /etc/review-boundary'",
		"eval 'apt-get update'",
		". /tmp/unknown-script",
		"DEBIAN_FRONTEND=noninteractive",
		"export DEBIAN_FRONTEND=noninteractive; apt-get update",
		"printf -v PATH /tmp; apt-get update",
		"apt-get install mariadb-server &",
		"for x in one; do apt-get update; done",
		"unknown-program && apt-get update",
		"apt-get update | wc /etc/shadow",
		"ss -K",
		"ss --kill",
		"ss -lntpK",
		"ss -F /tmp/filter",
		"ip -batch /tmp/commands",
		"ip netns exec other id",
		"ip route flush table main",
		"ip route add default via 127.0.0.1",
		"sort -o /etc/probe-output",
		"sort --output=/tmp/probe-output",
		"sort -T /tmp",
		"sort --compress-program=unknown",
		"sort --files0-from=/tmp/input-list",
		"head /etc/shadow",
		"dpkg --remove mariadb-server",
		"dpkg --purge mariadb-server",
		"dpkg -i /tmp/unknown.deb",
	} {
		t.Run(command, func(t *testing.T) {
			for _, mode := range []Mode{RequestApproval, ApproveForMe} {
				risk := shellRisk(mode, command, "/tmp")
				if risk.Denied && risk.Approval || !risk.Denied && !risk.Approval {
					t.Fatalf("mode %s bypassed review or the explicit boundary: %+v", mode, risk)
				}
			}
		})
	}
}

// This is the exact 501-byte command from the user's observed approval record.
const observedShellProbe = `set -e
echo "== OS =="; cat /etc/os-release | head -5
echo "== ARCH/KERNEL =="; uname -m; uname -r
echo "== IPv4 =="; ip -4 -o addr show scope global
echo "== DEFAULT ROUTE =="; ip route show default
echo "== LISTEN 3306 =="; (ss -lntp 2>/dev/null | grep -E ':3306|:33060' || echo "no 3306/33060 listener")
echo "== EXISTING DB PKGS =="; (dpkg -l 2>/dev/null | grep -Ei 'mariadb|mysql' || echo "none installed")
echo "== DISK =="; df -h / /var 2>/dev/null | sort -u
echo "== MEM =="; free -m | head -2`

func TestShellIndependentReviewCompilesObservedProbe(t *testing.T) {
	if len(observedShellProbe) != 501 || fmt.Sprintf("%x", sha256.Sum256([]byte(observedShellProbe))) != "65ce84778d4e806800b1ec0a85a0751ca8cd6ca5a570741a25041f271e86cadb" {
		t.Fatal("regression no longer matches the observed command")
	}
	plan, ok := planReviewShellCommand(observedShellProbe, "/tmp")
	if !ok || !plan.Isolated || !plan.Guarded || !plan.ShellOptions || plan.DispatchCommand == "" || len(plan.DispatchCommand) > 64*1024 {
		t.Fatal("observed read-only probe did not compile with its physical guards and isolated shell options")
	}
	if risk := shellRisk(ApproveForMe, observedShellProbe, "/tmp"); risk.Mandatory || !risk.Approval || !risk.Review {
		t.Fatalf("observed probe still skipped the independent reviewer: %+v", risk)
	}
	for _, mode := range []Mode{RequestApproval} {
		if got := shellRisk(mode, observedShellProbe, "/tmp"); got.Denied || got.Mandatory || got.Approval != (mode == RequestApproval) {
			t.Fatalf("mode %s did not use compiled ordinary coverage: %+v", mode, got)
		}
	}
}

func TestShellIndependentReviewBoundsSyntaxWork(t *testing.T) {
	command := "apt-get update"
	for range 33 {
		command += "; apt-get update"
	}
	if risk := shellRisk(ApproveForMe, command, "/tmp"); risk.Mandatory || risk.Denied || !risk.Review {
		t.Fatal("static compiler limits withheld semantic review of the original command")
	}
}

func TestShellPackagePlanPreservesApplicationEnvironment(t *testing.T) {
	for _, request := range []string{
		"DEBIAN_FRONTEND=noninteractive LANG=C.UTF-8 apt-get install coreutils",
		"LANG=C.UTF-8 env DEBIAN_FRONTEND=noninteractive LC_ALL=C apt-get --download-only install coreutils",
	} {
		plan, ok := planReviewShellCommand(request, "/tmp")
		if !ok || !plan.Isolated || plan.DispatchCommand == "" {
			t.Fatalf("package request was not compiled: %q", request)
		}
		for _, expected := range []string{"DEBIAN_FRONTEND=noninteractive", "LANG=C.UTF-8", "apt-get"} {
			if !strings.Contains(plan.DispatchCommand, expected) {
				t.Errorf("approved command environment prefix was lost: %q missing=%q", request, expected)
			}
		}
		for _, unwanted := range []string{"env -i", "unset APT_CONFIG", "unset APT_LISTCHANGES_FRONTEND", "debian-archive-keyring"} {
			if strings.Contains(plan.DispatchCommand, unwanted) {
				t.Errorf("application configuration was replaced by platform defaults: %q marker=%q", request, unwanted)
			}
		}
	}
}
