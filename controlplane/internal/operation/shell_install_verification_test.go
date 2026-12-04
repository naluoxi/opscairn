package operation

import (
	"strings"
	"testing"
)

func TestShellDatabaseProgramVersionQueriesDoNotAccessEndpoints(t *testing.T) {
	for _, program := range []string{
		"mysql", "mariadb", "mysqladmin", "mariadb-admin", "mysqldump", "mariadb-dump",
		"psql", "pg_dump", "pg_dumpall", "pg_restore", "mariadbd", "mysqld",
	} {
		for _, flag := range []string{"--version", "-V"} {
			command := program + " " + flag
			t.Run(command, func(t *testing.T) {
				if code := shellExecutionAdmission(command, "/tmp"); code != "" {
					t.Fatalf("a local program version was treated as a database connection: %q", code)
				}
				plan, covered := planReviewShellCommand(command, "/tmp")
				if !covered || !plan.Isolated || plan.DispatchCommand == "" {
					t.Fatal("local program version query lost ordinary probe coverage")
				}
				for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
					risk := shellRisk(mode, command, "/tmp")
					if risk.Denied || risk.Mandatory || risk.Approval != (mode != FullAccess) || risk.Review != (mode == ApproveForMe) {
						t.Fatalf("version query changed ordinary mode routing in %s: %+v", mode, risk)
					}
				}
			})
		}
	}
	for _, command := range []string{"/usr/bin/mysql --version", "/usr/sbin/mariadbd --version", "/sbin/mysqld -V"} {
		if code := shellExecutionAdmission(command, "/tmp"); code != "" {
			t.Errorf("standard local version path lost admission: %q code=%q", command, code)
		}
		if _, covered := planReviewShellCommand(command, "/tmp"); !covered {
			t.Errorf("standard local version path lost probe coverage: %q", command)
		}
	}
}

func TestShellDatabaseConnectionsAndMixedOptionsRemainReviewable(t *testing.T) {
	for _, command := range []string{
		"mysql", "mariadb", "mysql -v", "mysql --print-defaults",
		"mysql --version -h 192.0.2.1", "mysql -h 192.0.2.1 --version",
		"mysql -V -e 'SELECT 1'", "mysql --version --defaults-file=/tmp/options.cnf",
		"mariadb --version --protocol=TCP", "mysqladmin --version ping", "mysqladmin ping",
		"mariadb-admin status", "pg_dump --version database", "pg_restore --version archive",
		"mysql --version; mysql -e 'SELECT 1'", "/opt/mysql --version",
	} {
		t.Run(command, func(t *testing.T) {
			if code := shellExecutionAdmission(command, "/tmp"); code != "" {
				t.Fatalf("database application name became an admission rule: code=%q", code)
			}
			if _, covered := planReviewShellCommand(command, "/tmp"); covered {
				t.Fatal("database connection or mixed options gained the known-ordinary fast path")
			}
		})
	}
	for _, command := range []string{
		"mariadbd --version=custom", "mariadbd -Vcustom", "mariadbd --version --initialize",
		"mysqld -v", "unknown-program --version", "/opt/mariadbd --version",
	} {
		if _, covered := planReviewShellCommand(command, "/tmp"); covered {
			t.Errorf("a version-like argument expanded ordinary program coverage: %q", command)
		}
	}
}

const observedMariaDBPackageVerification = `dpkg-query -W -f='${Package}\t${Version}\t${Status}\n' mariadb-server mariadb-client mariadb-server-core mariadb-client-core`

func TestShellPackageMetadataQueriesKeepLiteralFormatting(t *testing.T) {
	for _, command := range []string{
		observedMariaDBPackageVerification,
		`dpkg-query -f='${binary:Package} ${Version}\n' -W dpkg`,
		`dpkg-query --show --showformat='${Package}\t${Version}\n' 'mariadb*'`,
		`dpkg-query -W -f '${Package}\n' mariadb-server`,
		`dpkg-query --show --showformat '${Status}\n' --no-pager mariadb-server`,
		"dpkg-query -W mariadb-server", "dpkg-query --status mariadb-server",
		"dpkg-query --list 'mariadb*'", "dpkg -l mariadb-server",
	} {
		t.Run(command, func(t *testing.T) {
			if code := shellExecutionAdmission(command, "/tmp"); code != "" {
				t.Fatalf("literal metadata format was treated as a Shell expansion: %q", code)
			}
			plan, covered := planReviewShellCommand(command, "/tmp")
			if !covered || !plan.Isolated || plan.DispatchCommand == "" {
				t.Fatal("package metadata query lost ordinary probe coverage")
			}
			if strings.Contains(command, "${Package}") && !strings.Contains(plan.DispatchCommand, "${Package}") {
				t.Fatal("metadata format was replaced or expanded during preparation")
			}
			risk := shellRisk(ApproveForMe, command, "/tmp")
			if risk.Denied || risk.Mandatory || !risk.Review || !risk.Approval {
				t.Fatalf("package metadata query skipped ordinary independent review: %+v", risk)
			}
		})
	}
}

func TestShellPackageMetadataQueriesDoNotEnableAlternativeInputsOrShellExpansions(t *testing.T) {
	for _, command := range []string{
		"dpkg-query --admindir=/etc -W mariadb-server", "dpkg-query --root=/tmp -W mariadb-server",
		"dpkg-query --control-show mariadb-server postinst", "dpkg-query -W /etc/shadow",
		"dpkg-query -W -f", "dpkg-query -W -s mariadb-server", "dpkg-query --status -f fixed mariadb-server",
		`dpkg-query -W -f="${Package}" mariadb-server`, `dpkg-query -W -f="$(id)" mariadb-server`,
		"dpkg --install /tmp/package.deb",
	} {
		t.Run(command, func(t *testing.T) {
			if _, covered := planReviewShellCommand(command, "/tmp"); covered {
				t.Fatal("metadata query support admitted an alternate input or Shell expansion")
			}
		})
	}
}

func TestShellSystemctlFullStatusRemainsAnOrdinaryRead(t *testing.T) {
	command := "systemctl status mariadb --no-pager -l 2>&1 | head -25"
	if code := shellExecutionAdmission(command, "/tmp"); code != "" {
		t.Fatalf("full status display lost admission: %q", code)
	}
	plan, covered := planReviewShellCommand(command, "/tmp")
	if !covered || !plan.Isolated || !plan.Guarded || !strings.Contains(plan.DispatchCommand, "--full") {
		t.Fatal("full status display lost its ordinary noninteractive plan")
	}
	if risk := shellRisk(ApproveForMe, command, "/tmp"); risk.Denied || risk.Mandatory || !risk.Approval || !risk.Review {
		t.Fatalf("full status display skipped ordinary independent review: %+v", risk)
	}
	for _, command := range []string{"systemctl status mariadb --host=other", "systemctl status mariadb --force", "systemctl restart mariadb -l"} {
		if _, covered := planReviewShellCommand(command, "/tmp"); covered {
			t.Errorf("full status display support admitted an unrelated option or mutation: %q", command)
		}
	}
}
