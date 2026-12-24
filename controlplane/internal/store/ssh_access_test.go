package store

import (
	"database/sql"
	"os"
	"testing"
	"testing/fstest"
)

const insertSSHRoute = `INSERT INTO ssh_connections(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm,created_at)
VALUES ($1,$2,'label','127.0.0.1',22,'test',1,'pin','ssh-ed25519','2020-02-01')`

func TestSSHAccessNumberUpgrade(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	all, err := loadMigrations(files, t.Errorf)
	if err != nil {
		t.Fatal(err)
	}
	old := fstest.MapFS{}
	for _, m := range all {
		if m.version >= 13 {
			break
		}
		old["migrations/"+m.name+".sql"] = &fstest.MapFile{Data: []byte(m.sql)}
	}
	ciMigrate(t, db, old)
	ciMustExec(t, db, `INSERT INTO hosts(id,name,created_at) VALUES (3,'other','2020-01-02'),(2,'backup','2020-01-02'),(8,'nas','2020-01-01');
 INSERT INTO credentials(id,kind,ciphertext) VALUES(1,'ssh_password','fixture');
 INSERT INTO agents(id,host_id,credential_hash,created_at,revoked_at) VALUES
 ('retired',8,'a','2020-01-01','2020-03-01'), ('new',8,'b','2020-03-02',NULL)`)
	ciMustExec(t, db, insertSSHRoute, 55, 8)
	ciMustExec(t, db, insertSSHRoute, 50, 8)
	ciMustExec(t, db, insertSSHRoute, 51, 2)
	ciMigrate(t, db, files)
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE access_number=1 AND connection_number=1 AND binding='new'", 1)
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE host_id=8 AND connection_number=2 AND ssh_connection_id=50", 1)
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE access_number=2 AND connection_number=1 AND ssh_connection_id=51", 1)
	ciMustExec(t, db, "DELETE FROM ssh_connections WHERE id=55")
	ciMustExec(t, db, insertSSHRoute, 56, 8)
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE access_number=1 AND connection_number=4 AND ssh_connection_id=56", 1)
	ciMustExec(t, db, `UPDATE agents SET revoked_at=now() WHERE id='new';
 INSERT INTO hosts(id,name) VALUES(6,'another')`)
	ciCount(t, db, "SELECT count(*) FROM hosts WHERE id=6 AND access_number=4", 1)
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE host_id=8 AND ssh_connection_id IS NULL", 0)
	ciMustExec(t, db, "INSERT INTO agents(id,host_id,credential_hash) VALUES('replacement',8,'c')")
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE host_id=8 AND connection_number=1 AND binding='replacement'", 1)
	ciMustExec(t, db, "INSERT INTO agents(id,host_id,credential_hash) VALUES('conflict',8,'d')")
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE host_id=8 AND connection_number=1 AND binding IS NULL", 1)
	ciMustExec(t, db, "UPDATE hosts SET removed_at=now() WHERE id=8")
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE host_id=8", 0)
	ciMustExec(t, db, "INSERT INTO hosts (id,name) VALUES (9,'nas')")
	ciCount(t, db, "SELECT count(*) FROM hosts WHERE id=9 AND access_number=5", 1)
	assertConstraintError(t, db, "23503", "UPDATE ssh_access_routes SET host_id=3 WHERE ssh_connection_id=51")
}

func TestSSHAccessNumberConcurrency(t *testing.T) {
	db, _ := ciMigrationDB(t)
	ciMigrate(t, db, os.DirFS("../.."))
	ciMustExec(t, db, `INSERT INTO hosts(id,name) VALUES(1,'a');
 INSERT INTO credentials(id,kind,ciphertext) VALUES(1,'ssh_password','fixture')`)
	db.SetMaxOpenConns(6)
	const total = 16
	done := make(chan error, total)
	for i := range total {
		go func() {
			if i == 0 {
				_, err := db.Exec("INSERT INTO agents(id,host_id,credential_hash) VALUES('agent',1,'a')")
				done <- err
				return
			}
			_, err := db.Exec(insertSSHRoute, i, 1)
			done <- err
		}()
	}
	for range total {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	ciCount(t, db, "SELECT count(DISTINCT connection_number) FROM ssh_access_routes WHERE host_id=1", total)
	ciCount(t, db, "SELECT next_connection_number FROM ssh_access_counters WHERE host_id=1", total+1)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(insertSSHRoute, 100, 1); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	ciCount(t, db, "SELECT next_connection_number FROM ssh_access_counters WHERE host_id=1", total+1)
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE ssh_connection_id=100", 0)
	ciCount(t, db, "SELECT count(*) FROM ssh_access_targets WHERE binding='agent'", 1)
}

// The SSH service locks the audit name before inserting the connection.
// Both transactions must be able to commit without upgrading the host lock.
func TestSSHAccessNumberSharedHostLocks(t *testing.T) {
	db, _ := ciMigrationDB(t)
	ciMigrate(t, db, os.DirFS("../.."))
	ciMustExec(t, db, `INSERT INTO hosts(id,name) VALUES(1,'a');
 INSERT INTO credentials(id,kind,ciphertext) VALUES(1,'ssh_password','fixture')`)
	begin := func() *sql.Tx {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		var name string
		if err = tx.QueryRow("SELECT name FROM hosts WHERE id=1 AND removed_at IS NULL FOR SHARE").Scan(&name); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	first, second := begin(), begin()
	done := make(chan error, 2)
	insert := func(tx *sql.Tx, id int) {
		if _, err := tx.Exec(insertSSHRoute, id, 1); err != nil {
			_ = tx.Rollback()
			done <- err
			return
		}
		done <- tx.Commit()
	}
	go insert(first, 1)
	go insert(second, 2)
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	ciCount(t, db, "SELECT count(*) FROM ssh_access_routes WHERE host_id=1", 2)
}

func TestSSHAccountAccessUpgrade(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	all, err := loadMigrations(files, t.Errorf)
	if err != nil {
		t.Fatal(err)
	}
	old := fstest.MapFS{}
	for _, m := range all {
		if m.version >= 18 {
			break
		}
		old["migrations/"+m.name+".sql"] = &fstest.MapFile{Data: []byte(m.sql)}
	}
	ciMigrate(t, db, old)
	ciMustExec(t, db, `INSERT INTO users(id,username,role,password_hash) VALUES (1,'old-admin','admin','fixture'),(2,'old-user','user','fixture');
 INSERT INTO sessions(id,user_id,expires_at) VALUES('web',2,now()+interval '1 hour');
 INSERT INTO ssh_gateway_sessions(id,user_id,source_ip,method,fingerprint) VALUES(gen_random_uuid(),2,'127.0.0.1','publickey','fixture')`)
	ciMigrate(t, db, files)
	ciMustExec(t, db, "INSERT INTO users(id,username,password_hash) VALUES (3,'new-user','fixture')")
	ciCount(t, db, "SELECT count(*) FROM users WHERE NOT ssh_access_enabled AND enabled AND security_version=0", 3)
	ciCount(t, db, "SELECT count(*) FROM ssh_gateway_sessions", 0)
	ciCount(t, db, "SELECT count(*) FROM sessions WHERE id='web' AND revoked_at IS NULL", 1)
}
