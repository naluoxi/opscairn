package store

import (
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func assertConstraintError(t *testing.T, db *sql.DB, code, statement string, args ...any) {
	t.Helper()
	_, err := db.Exec(statement, args...)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("expected PostgreSQL %s, got %v", code, err)
	}
}

func TestCIInitialSchemaAccountsAndGrants(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	ciMigrate(t, db, files)
	ciCount(t, db, "SELECT count(*) FROM users", 0)
	ciCount(t, db, "SELECT count(*) FROM certificate_authority_lifecycle WHERE singleton AND phase='stable' AND active_ca_id IS NULL", 1)
	ciCount(t, db, "SELECT count(*) FROM monitor_alert_rules WHERE NOT enabled", 14)
	ciCount(t, db, "SELECT count(*) FROM public_monitor_settings WHERE singleton AND NOT enabled", 1)
	ciCount(t, db, `SELECT count(*) FROM information_schema.columns
WHERE table_schema=current_schema() AND table_name='users' AND column_name='nickname' AND ordinal_position=3`, 1)

	ciMustExec(t, db, `INSERT INTO users (id,username,nickname,password_hash) VALUES (1,'operator','维护员','fixture');
INSERT INTO hosts (id,name) VALUES (10,'host-a'),(20,'host-b');
INSERT INTO host_grants (user_id,host_id) VALUES (1,10);
INSERT INTO vnc_desktops (id,host_id,address,port,version) VALUES (101,20,'127.0.0.1',5900,gen_random_uuid())`)
	ciCount(t, db, `SELECT count(*) FROM host_grants WHERE user_id=1 AND host_id=10
AND NOT (agent_terminal OR vnc_desktop OR docker_view OR docker_logs OR docker_control OR rdp_desktop)`, 1)
	assertConstraintError(t, db, "23503", "INSERT INTO vnc_connection_grants (user_id,host_id,connection_id) VALUES (1,10,101)")
	assertConstraintError(t, db, "23514", "UPDATE users SET nickname=repeat('x',65) WHERE id=1")
	ciMustExec(t, db, "UPDATE users SET enabled=false WHERE id=1")
	ciCount(t, db, "SELECT count(*) FROM users WHERE id=1 AND username='operator' AND nickname='维护员' AND security_version=1", 1)

	ciMustExec(t, db, `INSERT INTO audit_logs (id,actor,action,detail) VALUES (1,'operator','example','{"version":1,"outcome":"succeeded"}')`)
	for _, invalid := range []string{`"text"`, `{}`, `{"version":0,"outcome":"unknown"}`, `{"version":1,"outcome":null}`, `{"version":1,"outcome":"invented"}`} {
		assertConstraintError(t, db, "23514", "INSERT INTO audit_logs (id,actor,action,detail) VALUES (2,'operator','example',$1::jsonb)", invalid)
	}
	if result := ciMigrate(t, db, files); result.Baseline || len(result.Applied) != 0 {
		t.Fatal("restart unexpectedly changed the account database")
	}
	ciCount(t, db, "SELECT count(*) FROM audit_logs WHERE id=1", 1)
}

func TestCIInitialSchemaPersonalStorage(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	ciMigrate(t, db, files)
	ciMustExec(t, db, `INSERT INTO users (id,username,password_hash) VALUES (1,'owner','fixture'),(2,'other','fixture');
INSERT INTO personal_spaces (user_id,capacity_bytes) VALUES (1,NULL),(2,2147483648);
INSERT INTO user_preferences (user_id) VALUES (1);
INSERT INTO user_appearance (user_id) VALUES (1)`)
	ciCount(t, db, "SELECT count(*) FROM personal_spaces WHERE user_id=1 AND capacity_bytes IS NULL", 1)
	for _, size := range []int64{0, 256<<20 - 1, 16<<40 + 1} {
		assertConstraintError(t, db, "23514", "UPDATE personal_spaces SET capacity_bytes=$1 WHERE user_id=2", size)
	}
	assertConstraintError(t, db, "23503", "INSERT INTO personal_spaces (user_id,capacity_bytes) VALUES (999,NULL)")
	assertConstraintError(t, db, "23503", "INSERT INTO user_preferences (user_id) VALUES (999)")
	ciCount(t, db, "SELECT count(*) FROM user_preferences WHERE user_id=1 AND terminal_font_family='hack' AND terminal_font_size=13 AND version=1", 1)
	for _, family := range []string{"fira-code", "jetbrains-mono", "hack"} {
		ciMustExec(t, db, "UPDATE user_preferences SET terminal_font_family=$1 WHERE user_id=1", family)
	}
	assertConstraintError(t, db, "23514", "UPDATE user_preferences SET terminal_font_family='arbitrary' WHERE user_id=1")
	assertConstraintError(t, db, "23514", "UPDATE user_preferences SET terminal_font_size=9 WHERE user_id=1")
	assertConstraintError(t, db, "23514", "UPDATE user_preferences SET terminal_font_size=33 WHERE user_id=1")
	assertConstraintError(t, db, "23514", "UPDATE user_preferences SET version=0 WHERE user_id=1")
	ciCount(t, db, `SELECT count(*) FROM user_appearance WHERE user_id=1 AND version=1 AND primary_color=''
AND page_mask_opacity=80 AND workspace_mask_opacity=80 AND terminal_mask_opacity=80
AND page_text_opacity=100 AND workspace_text_opacity=100 AND terminal_text_opacity=100`, 1)
	for _, color := range []string{"#ABCDEF", "red", "#abc", "#abcdef00"} {
		assertConstraintError(t, db, "23514", "UPDATE user_appearance SET primary_color=$1 WHERE user_id=1", color)
	}
	for _, prefix := range []string{"", "mobile_"} {
		for _, field := range []string{"page_mask_opacity", "workspace_mask_opacity", "terminal_mask_opacity", "page_text_opacity", "workspace_text_opacity", "terminal_text_opacity"} {
			assertConstraintError(t, db, "23514", "UPDATE user_appearance SET "+prefix+field+"=101 WHERE user_id=1")
		}
	}

	const addMedia = `INSERT INTO user_appearance_media (user_id,slot,id,media_type,width,height,data)
VALUES (1,$1,gen_random_uuid(),'image/png',1,1,decode(repeat('61',$2),'hex'))`
	for _, slot := range []string{"avatar", "page", "workspace", "terminal", "mobile_page", "mobile_workspace", "mobile_terminal"} {
		limit := 3 << 20
		if slot == "avatar" {
			limit = 1 << 20
		}
		ciMustExec(t, db, addMedia, slot, limit)
		assertConstraintError(t, db, "23514", "UPDATE user_appearance_media SET data=data || decode('61','hex') WHERE user_id=1 AND slot=$1", slot)
	}
	assertConstraintError(t, db, "23514", addMedia, "unknown_slot", 1)
	ciMustExec(t, db, "DELETE FROM user_appearance_media WHERE user_id=1 AND slot='mobile_page'")
	if result := ciMigrate(t, db, files); result.Baseline || len(result.Applied) != 0 {
		t.Fatal("restart unexpectedly changed personal settings")
	}
	ciCount(t, db, "SELECT count(*) FROM personal_spaces WHERE user_id=2 AND capacity_bytes=2147483648", 1)
	ciCount(t, db, "SELECT count(*) FROM user_appearance_media WHERE user_id=1 AND slot='page'", 1)
	ciCount(t, db, "SELECT count(*) FROM user_appearance_media WHERE user_id=1 AND slot='mobile_page'", 0)
	ciMustExec(t, db, "DELETE FROM users WHERE id=1")
	ciCount(t, db, "SELECT count(*) FROM user_preferences WHERE user_id=1", 0)
	ciCount(t, db, "SELECT count(*) FROM user_appearance WHERE user_id=1", 0)
	ciCount(t, db, "SELECT count(*) FROM user_appearance_media WHERE user_id=1", 0)
}
