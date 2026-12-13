package operation

import "testing"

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
		if risk := shellRisk(ApproveForMe, command, "/tmp"); !risk.Review || risk.Mandatory || risk.Denied {
			t.Errorf("expected independent review: %q %+v", command, risk)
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
			if risk := shellRisk(ApproveForMe, command, "/tmp"); !risk.Review || risk.Mandatory || risk.Denied {
				t.Errorf("expected independent review: %q %+v", command, risk)
			}
		})
	}
	for _, command := range []string{
		"mariadbd --version=custom", "mariadbd -Vcustom", "mariadbd --version --initialize",
		"mysqld -v", "unknown-program --version", "/opt/mariadbd --version",
	} {
		if risk := shellRisk(ApproveForMe, command, "/tmp"); !risk.Review || risk.Mandatory || risk.Denied {
			t.Errorf("expected independent review: %q %+v", command, risk)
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
			risk := shellRisk(ApproveForMe, command, "/tmp")
			if risk.Denied || risk.Mandatory || !risk.Review || !risk.Approval {
				t.Fatalf("package metadata query skipped ordinary independent review: %+v", risk)
			}
		})
	}
}
