package operation

import "testing"

const observedMariaDBInstallCommand = `export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq mariadb-server mariadb-client 2>&1 | tail -n 20; echo "=== EXIT:$? ==="; mariadbd --version 2>/dev/null || mysqld --version 2>/dev/null`

const observedLatestShellProbe = `cat /etc/os-release; echo "---"; uname -a; echo "---"; ps -p 1 -o comm=; echo "---"; ip -o -4 addr show; echo "---"; ip route; echo "---"; df -h / ; echo "---"; command -v mariadbd mysqld mariadb mysql 2>/dev/null; echo "---"; dpkg -l | grep -i -E 'mariadb|mysql' | head -20`

const observedShellProbe = `set -e
echo "== OS =="; cat /etc/os-release | head -5
echo "== ARCH/KERNEL =="; uname -m; uname -r
echo "== IPv4 =="; ip -4 -o addr show scope global
echo "== DEFAULT ROUTE =="; ip route show default
echo "== LISTEN 3306 =="; (ss -lntp 2>/dev/null | grep -E ':3306|:33060' || echo "no 3306/33060 listener")
echo "== EXISTING DB PKGS =="; (dpkg -l 2>/dev/null | grep -Ei 'mariadb|mysql' || echo "none installed")
echo "== DISK =="; df -h / /var 2>/dev/null | sort -u
echo "== MEM =="; free -m | head -2`

func TestShellApplicationPipelinesFollowMode(t *testing.T) {
	for _, command := range []string{
		observedMariaDBInstallCommand, observedLatestShellProbe, observedShellProbe,
		"apt-get -s install mariadb-server", "systemctl --full status mariadb", "unknown-program | tail -n12",
		"false; echo \"=== EXIT:$? ===\"", "cat <<EOF\n$TOKEN\nEOF\n",
	} {
		for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
			risk := routingContractRisk(mode, command)
			if risk.Denied || risk.Mandatory || risk.Approval != (mode != FullAccess) || risk.Review != (mode == ApproveForMe) {
				t.Errorf("%s %q: %+v", mode, command, risk)
			}
		}
	}
}
