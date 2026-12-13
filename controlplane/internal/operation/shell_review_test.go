package operation

import "testing"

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

			risk := shellRisk(ApproveForMe, command, "/tmp")
			if risk.Denied || risk.Mandatory || !risk.Approval || !risk.Review {
				t.Fatalf("operation did not reach independent review: %+v", risk)
			}
			got := shellRisk(RequestApproval, command, "/tmp")
			if got.Denied || got.Mandatory || !got.Approval || got.Review {
				t.Fatalf("operation did not reach user approval: %+v", got)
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
