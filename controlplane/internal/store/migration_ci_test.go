package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

var ciQuiet = MigrateOptions{Logf: func(string, ...any) {}}

// Every case gets its own database in the disposable CI cluster. Never accept
// business DSNs: the mandatory entrypoint provisions this loopback database.
func ciMigrationDB(t *testing.T) (*sql.DB, *pgx.ConnConfig) {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("CI migration validation requires OPSCAIRN_TEST_DSN")
		}
		t.Skip("no temporary PostgreSQL configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || (cfg.Host != "127.0.0.1" && cfg.Host != "localhost") || cfg.Database != "opscairn_ci" {
		t.Fatal("migration CI requires the isolated loopback opscairn_ci database")
	}
	admin := stdlib.OpenDB(*cfg)
	if err := admin.Ping(); err != nil {
		t.Fatal("temporary PostgreSQL is unavailable")
	}
	name := "opscairn_ci_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE DATABASE " + quoteIdentifier(name) + " TEMPLATE template0"); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	cfg.Database = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() {
		db.Close()
		if _, err := admin.Exec("DROP DATABASE " + quoteIdentifier(name) + " WITH (FORCE)"); err != nil {
			t.Error("temporary database cleanup failed", err)
		}
		admin.Close()
	})
	return db, cfg
}

func ciMustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func ciCount(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("count = %d, want %d, error %v", got, want, err)
	}
}

func ciMigrate(t *testing.T, db *sql.DB, files fs.FS) *MigrateResult {
	t.Helper()
	result, err := Migrate(context.Background(), db, files, ciQuiet)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func ciLedger(t *testing.T, db *sql.DB, migrations []migration, sources func(int) string) {
	t.Helper()
	rows, err := db.Query("SELECT version,name,checksum,source FROM schema_migrations ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		var record migrationRecord
		if err := rows.Scan(&record.version, &record.name, &record.checksum, &record.source); err != nil {
			t.Fatal(err)
		}
		if i >= len(migrations) {
			t.Fatal("unexpected ledger version")
		}
		m := migrations[i]
		if record.version != m.version || record.name != m.name || record.checksum != m.checksum || record.source != sources(i) {
			t.Fatalf("ledger entry %d does not match committed migration and expected source", i)
		}
		i++
	}
	if rows.Err() != nil || i != len(migrations) {
		t.Fatalf("incomplete ledger: %d/%d: %v", i, len(migrations), rows.Err())
	}
}

func ciDump(t *testing.T, cfg *pgx.ConnConfig, data bool) string {
	t.Helper()
	bin := os.Getenv("OPSCAIRN_PG_BIN")
	if bin == "" {
		t.Fatal("OPSCAIRN_PG_BIN must point to the pinned PostgreSQL client")
	}
	args := []string{"--schema=public"}
	if data {
		args = append(args, "--data-only", "--exclude-table=public.schema_migrations")
	} else {
		args = append(args, "--schema-only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_dump"), args...)
	cmd.Env = append(os.Environ(), "PGHOST="+cfg.Host, fmt.Sprintf("PGPORT=%d", cfg.Port), "PGUSER="+cfg.User, "PGPASSWORD="+cfg.Password, "PGDATABASE="+cfg.Database, "PGSSLMODE=require")
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal("pinned pg_dump failed", err)
	}
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		// PostgreSQL 17's random psql restriction key is environment noise; no
		// owner, ACL, default, constraint, sequence or business SQL is removed.
		if strings.HasPrefix(line, "\\restrict ") || strings.HasPrefix(line, "\\unrestrict ") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func TestCIMigrationBaselineReplay(t *testing.T) {
	baseline, baselineCfg := ciMigrationDB(t)
	replay, replayCfg := ciMigrationDB(t)
	files := os.DirFS("../..")
	all, err := loadMigrations(files, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	for index, m := range all {
		if m.version != index {
			t.Fatalf("committed migration versions must cover a continuous prefix from zero: index %d version %d", index, m.version)
		}
	}
	if !ciMigrate(t, baseline, files).Baseline {
		t.Fatal("empty database did not use schema.sql")
	}
	// Deliberately omit schema/, forcing the real production executor to
	// replay every historical SQL file rather than applying the baseline twice.
	replayFS := fstest.MapFS{}
	for _, m := range all {
		raw, err := fs.ReadFile(files, "migrations/"+m.name+".sql")
		if err != nil {
			t.Fatal(err)
		}
		replayFS["migrations/"+m.name+".sql"] = &fstest.MapFile{Data: raw}
	}
	if ciMigrate(t, replay, replayFS).Baseline {
		t.Fatal("replay unexpectedly used baseline")
	}
	ciLedger(t, baseline, all, func(int) string { return "baseline" })
	ciLedger(t, replay, all, func(int) string { return "migration" })
	for _, data := range []bool{false, true} {
		left, right := ciDump(t, baselineCfg, data), ciDump(t, replayCfg, data)
		if left != right {
			dir := os.Getenv("OPSCAIRN_CI_REPORT_DIR")
			if dir != "" {
				os.MkdirAll(dir, 0o700)
				os.WriteFile(filepath.Join(dir, fmt.Sprintf("baseline-data-%t.sql", data)), []byte(left), 0o600)
				os.WriteFile(filepath.Join(dir, fmt.Sprintf("replay-data-%t.sql", data)), []byte(right), 0o600)
			}
			t.Fatalf("schema.sql and historical replay differ (data=%t); inspect CI dump reports", data)
		}
	}
	if len(ciMigrate(t, baseline, files).Applied) != 0 || len(ciMigrate(t, replay, files).Applied) != 0 {
		t.Fatal("repeat startup reapplied migration SQL")
	}
}

func TestCIMigrationRecentAuthenticationUpgrade(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	old := fstest.MapFS{}
	for _, name := range []string{"migrations/000_initial.sql", "migrations/001_numeric_metric_history.sql"} {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: data}
	}
	ciMigrate(t, db, old)
	ciMustExec(t, db, `INSERT INTO users(id,username,password_hash) VALUES(1,'legacy','fixture');
INSERT INTO sessions(id,user_id,expires_at) VALUES('existing',1,now()+interval '1 hour')`)
	ciMigrate(t, db, files)
	ciCount(t, db, "SELECT count(*) FROM sessions WHERE id='existing' AND revoked_at IS NULL AND strong_auth_at IS NULL AND strong_auth_method IS NULL", 1)
	ciCount(t, db, "SELECT count(*) FROM schema_migrations WHERE version=2 AND source='migration'", 1)
	if len(ciMigrate(t, db, files).Applied) != 0 {
		t.Fatal("repeat startup reapplied the migration")
	}
}

func TestCIMigrationTransportConnectionUpgrade(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	old := fstest.MapFS{}
	names, err := fs.Glob(files, "migrations/00[0-5]_*.sql")
	if err != nil || len(names) != 6 {
		t.Fatalf("pre-upgrade migrations: %v, %v", names, err)
	}
	for _, name := range names {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: data}
	}
	ciMigrate(t, db, old)
	ciMustExec(t, db, `INSERT INTO hosts(id,name) VALUES(1,'existing');
INSERT INTO agents(id,host_id,credential_hash) VALUES ('agent',1,'fixture');
INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,connections,net_sent_bytes)
VALUES (1,'agent',now(),1,2,3,0,18446744073709551615);
INSERT INTO agent_metric_rollups(agent_id,bucket_at,resolution,connections_count,connections_sum)
VALUES ('agent',now()-interval '2 days',60,2,7);
ALTER TABLE schema_migrations ADD CONSTRAINT reject_new_version CHECK (version < 6)`)
	// A failing ledger write must undo both ALTER TABLEs together.
	if _, err := Migrate(t.Context(), db, files, ciQuiet); err == nil {
		t.Fatal("migration accepted a failing ledger write")
	}
	ciCount(t, db, `SELECT count(*) FROM information_schema.columns WHERE table_schema='public'
AND table_name IN ('agent_metric_samples','agent_metric_rollups') AND column_name ~ '^(tcp|udp)_connections'`, 0)
	ciMustExec(t, db, "ALTER TABLE schema_migrations DROP CONSTRAINT reject_new_version")
	ciMigrate(t, db, files)
	ciCount(t, db, `SELECT count(*) FROM agent_metric_samples WHERE id=1 AND connections=0
AND net_sent_bytes=18446744073709551615 AND tcp_connections IS NULL AND udp_connections IS NULL`, 1)
	ciCount(t, db, `SELECT count(*) FROM agent_metric_rollups WHERE connections_count=2 AND connections_sum=7
AND tcp_connections_count IS NULL AND udp_connections_count IS NULL`, 1)
	if _, err := Migrate(t.Context(), db, old, ciQuiet); err == nil {
		t.Fatal("older migration set accepted the upgraded ledger")
	}
	if len(ciMigrate(t, db, files).Applied) != 0 {
		t.Fatal("repeat startup reapplied the migration")
	}
}

func TestCIMigrationNumericHistoryUpgrade(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	original, err := fs.ReadFile(files, "migrations/000_initial.sql")
	if err != nil {
		t.Fatal(err)
	}
	// v0.1.0 shipped this file as both its migration and its full schema.
	const releasedHash = "9f6b533c9893481cb98357748242a2cd7dc74eae6632df3560aeeb69aa850f3f"
	manifest, err := json.Marshal(baselineManifest{
		FormatVersion: 1, Version: 0, SchemaSHA256: releasedHash,
		Migrations: []baselineMigrationEntry{{Version: 0, Name: "000_initial", SHA256: releasedHash}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ciMigrate(t, db, fstest.MapFS{
		"migrations/000_initial.sql": {Data: original},
		"schema/schema.sql":          {Data: original},
		"schema/baseline.json":       {Data: manifest},
	})
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	ciMustExec(t, db, `INSERT INTO hosts(id,name) VALUES(1,'upgrade');
INSERT INTO agents(id,host_id,credential_hash) VALUES('old',1,'fixture');
UPDATE public_monitor_settings SET enabled=true;
INSERT INTO public_monitor_nodes(host_id,public_key,public_name,position) VALUES(1,'upgrade','node',0);
INSERT INTO agent_metric_latest(agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,uptime_seconds,details)
VALUES('old',now(),60,90,80,100,'{"system":{"os":"linux","cpu_model":"test CPU"}}')`)
	ciMustExec(t, db, `INSERT INTO agent_metrics(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,uptime_seconds,summary,details)
VALUES(1,'old',$1,20,30,60,99,'{"swap":0,"connections":4294967295,"net_send":22,"net_recv":11}',
'{"disks":[{"used":"40","total":"100"},{"used":"60","total":"300"}],"network_uplinks":{"recv_rate":0}}'),
(2,'old',$1::timestamptz+interval '1 second',60,90,80,100,'{"net_uplink_send":12,"net_uplink_recv":8}',NULL)`, base)
	ciMustExec(t, db, `INSERT INTO metric_rollups(agent_id,bucket_at,resolution,stats) VALUES('old',$1,60,
'{"cpu":{"sum":80,"min":20,"max":60,"count":2},"net_recv":{"sum":0,"min":0,"max":0,"count":1},
"disk":{"sum":100,"min":40,"max":60,"count":2},"partial_send":{"sum":9,"min":9,"max":9,"count":1}}')`, base.Add(-48*time.Hour))

	requireRollback := func(reason string) {
		t.Helper()
		if _, err := Migrate(t.Context(), db, files, ciQuiet); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected %q, got %v", reason, err)
		}
		ciCount(t, db, "SELECT count(*) FROM schema_migrations", 1)
		ciCount(t, db, "SELECT count(*) WHERE to_regclass('agent_metric_samples') IS NULL AND to_regclass('agent_metric_rollups') IS NULL", 1)
		ciCount(t, db, "SELECT count(*) FROM agent_metrics", 2)
		ciCount(t, db, "SELECT count(*) FROM metric_rollups", 1)
	}
	ciMustExec(t, db, `UPDATE metric_rollups SET stats=stats || '{"extra_metric":{"sum":1,"min":1,"max":1,"count":1}}'`)
	requireRollback("extra_metric")
	ciMustExec(t, db, "UPDATE metric_rollups SET stats=stats-'extra_metric'")
	ciMustExec(t, db, `UPDATE agent_metrics SET summary=summary || '{"processes":1.5}' WHERE id=2`)
	requireRollback("sample verification failed")
	ciMustExec(t, db, "UPDATE agent_metrics SET summary=summary-'processes' WHERE id=2")
	// A dependent object prevents the final DROP. The verified copy and its
	// ledger entry must roll back too, leaving the dependency and source intact.
	ciMustExec(t, db, "CREATE VIEW external_history AS SELECT id FROM agent_metrics")
	requireRollback("depend")
	ciMustExec(t, db, "DROP VIEW external_history")

	applied := ciMigrate(t, db, files).Applied
	if len(applied) == 0 || applied[0] != "001_numeric_metric_history" {
		t.Fatalf("unexpected upgrade sequence: %v", applied)
	}
	ciCount(t, db, "SELECT count(*) FROM schema_migrations WHERE version=0 AND source='baseline'", 1)
	ciCount(t, db, "SELECT count(*) FROM schema_migrations WHERE version=1 AND source='migration'", 1)
	ciCount(t, db, "SELECT count(*) WHERE to_regclass('agent_metrics') IS NULL AND to_regclass('metric_rollups') IS NULL", 1)
	ciCount(t, db, "SELECT count(*) FROM agent_metric_latest WHERE details->'system'->>'cpu_model'='test CPU' AND uptime_seconds=100", 1)
	ciCount(t, db, "SELECT count(*) FROM agent_metric_samples WHERE id=1 AND disk_mount=25 AND partial_recv=0 AND connections=4294967295 AND processes IS NULL AND tcp_connections IS NULL AND udp_connections IS NULL", 1)
	ciCount(t, db, "SELECT count(*) FROM agent_metric_rollups WHERE memory_count IS NULL AND disk_mount_count IS NULL AND net_recv_min=0 AND tcp_connections_count IS NULL AND udp_connections_count IS NULL", 1)
	ciCount(t, db, "SELECT count(*) FROM agent_metric_latest WHERE network_reported_at IS NULL AND network_counter_baseline IS NULL", 1)
	ciCount(t, db, "SELECT count(*) FROM agent_metric_samples WHERE net_sent_bytes IS NULL AND net_received_bytes IS NULL AND net_interval_start IS NULL", 2)
	ciCount(t, db, "SELECT count(*) FROM agent_metric_rollups WHERE net_sent_bytes IS NULL AND net_received_bytes IS NULL AND net_observation_count IS NULL AND net_interval_start IS NULL", 1)

	inv := inventory.NewStore(db, nil)
	recent, err := inv.History(t.Context(), 1, base, base.Add(time.Minute))
	if err != nil || len(recent) != 1 || recent[0].Values["cpu"] != 40 || recent[0].Samples["cpu"] != 2 ||
		recent[0].Minimum["cpu"] != 20 || recent[0].Maximum["cpu"] != 60 || recent[0].Values["disk"] != 70 ||
		recent[0].Values["net_recv"] != 11 || recent[0].Values["net_uplink_recv"] != 8 || recent[0].Samples["swap"] != 1 {
		t.Fatalf("converted raw samples: %+v, %v", recent, err)
	}
	old := base.Add(-48 * time.Hour)
	archived, err := inv.EventHistory(t.Context(), 1, "old", old, old.Add(time.Minute))
	if err != nil || len(archived) != 1 || archived[0].Samples["cpu"] != 2 || archived[0].Values["cpu"] != 40 ||
		archived[0].Minimum["cpu"] != 20 || archived[0].Maximum["cpu"] != 60 || archived[0].Samples["net_recv"] != 1 {
		t.Fatalf("converted archive: %+v, %v", archived, err)
	}
	for _, window := range []struct {
		start time.Time
		key   string
		rate  float64
	}{
		{base, "net_uplink_recv", 4}, {old, "net_uplink_send", 9},
	} {
		public, err := inv.PublicHistory(t.Context(), "upgrade", window.start, window.start.Add(time.Minute))
		if err != nil || len(public) != 1 || public[0].Values[window.key] != window.rate {
			t.Fatalf("converted public history: %+v, %v", public, err)
		}
		if _, present := public[0].Values["disk"]; present {
			t.Fatal("missing public mount was filled from the root disk")
		}
	}
	if len(ciMigrate(t, db, files).Applied) != 0 {
		t.Fatal("repeat startup reapplied a migration")
	}
}

func TestCIMigrationDetectsMissingMiddleVersion(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := fstest.MapFS{
		"migrations/000_initial.sql": {Data: []byte("CREATE TABLE probe (id integer PRIMARY KEY)")},
		"migrations/001_value.sql":   {Data: []byte("ALTER TABLE probe ADD COLUMN value text")},
		"migrations/002_seed.sql":    {Data: []byte("INSERT INTO probe (id,value) VALUES (1,'preserve')")},
	}
	ciMigrate(t, db, files)
	ciMustExec(t, db, "DELETE FROM schema_migrations WHERE version=1")
	if _, err := Migrate(context.Background(), db, files, ciQuiet); err == nil {
		t.Fatal("accepted a migration ledger with a missing middle version")
	}
	ciCount(t, db, "SELECT count(*) FROM schema_migrations", 2)
	ciCount(t, db, "SELECT count(*) FROM probe WHERE value='preserve'", 1)
}

func TestCIMigrationRejectsUnmanagedAndBadLedgers(t *testing.T) {
	for name, setup := range map[string]string{
		"unmanaged-table":     "CREATE TABLE unrelated (id integer)",
		"unmanaged-type":      "CREATE TYPE unrelated AS ENUM ('x')",
		"unmanaged-function":  "CREATE FUNCTION unrelated() RETURNS integer LANGUAGE sql AS 'SELECT 1'",
		"incompatible-ledger": "CREATE TABLE schema_migrations (version TEXT, name TEXT, applied_at TIMESTAMPTZ)",
		"partial-ledger":      "CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TIMESTAMPTZ NOT NULL, checksum TEXT NOT NULL)",
		"wrong-name":          "UPDATE schema_migrations SET name='wrong' WHERE version=0",
		"wrong-hash":          "UPDATE schema_migrations SET checksum=repeat('0',64) WHERE version=0",
	} {
		t.Run(name, func(t *testing.T) {
			db, _ := ciMigrationDB(t)
			files := os.DirFS("../..")
			if name == "wrong-name" || name == "wrong-hash" {
				ciMigrate(t, db, files)
			}
			ciMustExec(t, db, setup)
			if _, err := Migrate(context.Background(), db, files, ciQuiet); err == nil {
				t.Fatal("invalid database was accepted")
			}
		})
	}
}

func TestCIMigrationFailureRecoveryAndConcurrency(t *testing.T) {
	t.Run("sql-failure", func(t *testing.T) {
		db, _ := ciMigrationDB(t)
		files := fstest.MapFS{
			"migrations/000_probe.sql":  {Data: []byte("CREATE TABLE probe (id integer PRIMARY KEY)")},
			"migrations/001_change.sql": {Data: []byte("INSERT INTO probe VALUES (1); CREATE TABLE partial (id integer); SELECT 1/0")},
		}
		if _, err := Migrate(context.Background(), db, files, ciQuiet); err == nil {
			t.Fatal("SQL failure was ignored")
		}
		ciCount(t, db, "SELECT count(*) FROM probe", 0)
		ciCount(t, db, "SELECT count(*) FROM schema_migrations", 1)
		ciCount(t, db, "SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename='partial'", 0)
		files["migrations/001_change.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO probe VALUES (1)")}
		ciMigrate(t, db, files)
		ciCount(t, db, "SELECT count(*) FROM probe", 1)
	})
	t.Run("ledger-failure", func(t *testing.T) {
		db, _ := ciMigrationDB(t)
		files := fstest.MapFS{"migrations/000_probe.sql": {Data: []byte("CREATE TABLE probe (id integer PRIMARY KEY)")}}
		ciMigrate(t, db, files)
		// A future ledger-only CHECK injects a write failure without bypassing
		// the production ledger shape validation or modifying existing SQL.
		ciMustExec(t, db, "ALTER TABLE schema_migrations ADD CHECK (version < 1)")
		files["migrations/001_change.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO probe VALUES (1)")}
		if _, err := Migrate(context.Background(), db, files, ciQuiet); err == nil {
			t.Fatal("ledger failure was ignored")
		}
		ciCount(t, db, "SELECT count(*) FROM probe", 0)
		ciCount(t, db, "SELECT count(*) FROM schema_migrations", 1)
	})
	t.Run("ignore-error", func(t *testing.T) {
		db, _ := ciMigrationDB(t)
		files := fstest.MapFS{"migrations/000_probe.sql": {Data: []byte("-- ignore-error: division by zero\nCREATE TABLE partial (id integer); SELECT 1/0")}}
		ciMigrate(t, db, files)
		ciCount(t, db, "SELECT count(*) FROM schema_migrations", 1)
		ciCount(t, db, "SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename='partial'", 0)
	})
	t.Run("cancel-lock-and-concurrent-start", func(t *testing.T) {
		db, _ := ciMigrationDB(t)
		lock, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if _, err := lock.ExecContext(context.Background(), "SELECT pg_advisory_lock($1)", migrationLockID); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		if _, err := Migrate(ctx, db, os.DirFS("../.."), ciQuiet); err == nil {
			t.Fatal("lock wait ignored cancellation")
		}
		if _, err := lock.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", migrationLockID); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errorsCh := make(chan error, 3)
		for range 3 {
			wg.Go(func() {
				_, err := Migrate(context.Background(), db, os.DirFS("../.."), ciQuiet)
				errorsCh <- err
			})
		}
		wg.Wait()
		close(errorsCh)
		for err := range errorsCh {
			if err != nil {
				t.Fatal(err)
			}
		}
		all, err := loadMigrations(os.DirFS("../.."), func(string, ...any) {})
		if err != nil {
			t.Fatal(err)
		}
		ciCount(t, db, "SELECT count(*) FROM schema_migrations", len(all))
	})
}

func TestCIMigrationInitializationAndIsolation(t *testing.T) {
	t.Run("baseline-failure", func(t *testing.T) {
		db, _ := ciMigrationDB(t)
		files := integrityBaselineFS(t)
		original := append([]byte(nil), files["schema/schema.sql"].Data...)
		files["schema/schema.sql"] = &fstest.MapFile{Data: append(append([]byte(nil), original...), []byte("; SELECT 1/0")...)}
		var manifest integrityManifest
		if err := json.Unmarshal(files["schema/baseline.json"].Data, &manifest); err != nil {
			t.Fatal(err)
		}
		manifest.SchemaSHA256 = checksumSQL(files["schema/schema.sql"].Data)
		writeIntegrityManifest(t, files, manifest)
		if _, err := Migrate(context.Background(), db, files, ciQuiet); err == nil {
			t.Fatal("baseline initialization failure was ignored")
		}
		ciCount(t, db, "SELECT count(*) FROM pg_tables WHERE schemaname='public'", 0)
		files["schema/schema.sql"] = &fstest.MapFile{Data: original}
		manifest.SchemaSHA256 = checksumSQL(original)
		writeIntegrityManifest(t, files, manifest)
		ciMigrate(t, db, files)
		ciCount(t, db, "SELECT count(*) FROM integrity_probe WHERE value='original'", 1)
	})
	t.Run("other-schema-and-temp-shadow", func(t *testing.T) {
		db, _ := ciMigrationDB(t)
		db.SetMaxOpenConns(1)
		ciMustExec(t, db, "CREATE SCHEMA untouched; CREATE TABLE untouched.sentinel (id integer); INSERT INTO untouched.sentinel VALUES (42); CREATE TEMP TABLE users (dummy integer)")
		ciMigrate(t, db, os.DirFS("../.."))
		ciCount(t, db, "SELECT count(*) FROM untouched.sentinel WHERE id=42", 1)
		ciCount(t, db, "SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='users' AND column_name='username'", 1)
		ciCount(t, db, "SELECT count(*) FROM information_schema.tables WHERE table_schema='untouched'", 1)
	})
}

func TestCIMigrationInterruptedConnection(t *testing.T) {
	db, cfg := ciMigrationDB(t)
	files := fstest.MapFS{"migrations/000_probe.sql": {Data: []byte("CREATE TABLE probe (id integer PRIMARY KEY)")}}
	ciMigrate(t, db, files)
	files["migrations/001_slow.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO probe VALUES (1); SELECT pg_sleep(30) /* ci-interrupt */")}
	cfg = cfg.Copy()
	cfg.RuntimeParams["application_name"] = "opscairn-ci-interrupt"
	interrupted := stdlib.OpenDB(*cfg)
	defer interrupted.Close()
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := Migrate(ctx, interrupted, files, ciQuiet)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	var pid int
	for time.Now().Before(deadline) {
		err := db.QueryRow("SELECT pid FROM pg_stat_activity WHERE datname=current_database() AND application_name='opscairn-ci-interrupt' AND state='active' AND query LIKE '%ci-interrupt%' LIMIT 1").Scan(&pid)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("migration did not reach the interruption point")
	}
	ciMustExec(t, db, "SELECT pg_terminate_backend($1)", pid)
	if err := <-done; err == nil {
		t.Fatal("terminated migration reported success")
	}
	ciCount(t, db, "SELECT count(*) FROM probe", 0)
	ciCount(t, db, "SELECT count(*) FROM schema_migrations", 1)
	files["migrations/001_slow.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO probe VALUES (1)")}
	ciMigrate(t, db, files)
	ciCount(t, db, "SELECT count(*) FROM probe", 1)
}

func TestCIMigrationUnlockDropsDeadConnection(t *testing.T) {
	db, cfg := ciMigrationDB(t)
	db.SetMaxOpenConns(1)
	killer := stdlib.OpenDB(*cfg)
	defer killer.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var oldPID int
	if err := conn.QueryRowContext(context.Background(), "SELECT pg_backend_pid()").Scan(&oldPID); err != nil {
		t.Fatal(err)
	}
	ciMustExec(t, killer, "SELECT pg_terminate_backend($1)", oldPID)
	releaseMigrationLock(conn, func(string, ...any) {})
	conn.Close()
	var newPID int
	if err := db.QueryRow("SELECT pg_backend_pid()").Scan(&newPID); err != nil || newPID == oldPID {
		t.Fatalf("dead lock session was reused: old=%d new=%d error=%v", oldPID, newPID, err)
	}
	ciMigrate(t, db, os.DirFS("../.."))
}

func TestCIMigrationCommittedFiles(t *testing.T) {
	files := os.DirFS("../..")
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".sql") {
			count++
		}
	}
	all, err := loadMigrations(files, t.Errorf)
	if err != nil || len(all) != count {
		t.Fatalf("manifest cannot silently omit SQL files: loaded=%d files=%d error=%v", len(all), count, err)
	}
	for index, m := range all {
		if m.version != index {
			t.Fatalf("migration sequence is not continuous at %d", index)
		}
	}
	if baseline, err := loadBaseline(files, all); err != nil || baseline == nil {
		t.Fatalf("baseline must cover all committed SQL files: %v", err)
	}
}

func TestCIMigrationComparisonDetectsDrift(t *testing.T) {
	for _, drift := range []struct {
		name string
		sql  string
		data bool
	}{
		{"structure", "ALTER TABLE integrity_probe ADD COLUMN untracked integer", false},
		{"initial-data", "UPDATE integrity_probe SET value='drifted'", true},
	} {
		t.Run(drift.name, func(t *testing.T) {
			baseline, baselineCfg := ciMigrationDB(t)
			replay, replayCfg := ciMigrationDB(t)
			files := integrityBaselineFS(t)
			files["schema/schema.sql"].Data = append(files["schema/schema.sql"].Data, []byte(";"+drift.sql)...)
			manifest := readIntegrityManifest(t, files)
			manifest.SchemaSHA256 = checksumSQL(files["schema/schema.sql"].Data)
			writeIntegrityManifest(t, files, manifest)
			ciMigrate(t, baseline, files)
			replayFiles := fstest.MapFS{}
			for name, file := range files {
				if strings.HasPrefix(name, "migrations/") {
					replayFiles[name] = file
				}
			}
			ciMigrate(t, replay, replayFiles)
			if ciDump(t, baselineCfg, drift.data) == ciDump(t, replayCfg, drift.data) {
				t.Fatal("matching manifest hashes concealed actual database drift")
			}
		})
	}
}

func TestCIMigrationMemoryContent(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	old := fstest.MapFS{}
	names, err := fs.Glob(files, "migrations/00[0-6]_*.sql")
	if err != nil || len(names) != 7 {
		t.Fatalf("pre-upgrade migrations: %v, %v", names, err)
	}
	for _, name := range names {
		raw, err := fs.ReadFile(files, name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: raw}
	}
	ciMigrate(t, db, old)
	ciMustExec(t, db, `INSERT INTO users(id,username,password_hash,role) VALUES(1,'owner','unused','user');
INSERT INTO memory_entries(id,kind,owner_id,summary,body,source)
VALUES (1,'personal',1,'a',repeat('x',7998),'{}'),(2,'personal',1,'b',repeat('x',7999),'{}');
INSERT INTO memory_embedding_indexes(entry_id,entry_version,config_version,status,embedding,dimensions)
SELECT id,1,1,'ready','[1,0]',2 FROM memory_entries;
ALTER TABLE schema_migrations ADD CONSTRAINT reject_memory_version CHECK(version < 7)`)
	if _, err := Migrate(t.Context(), db, files, ciQuiet); err == nil {
		t.Fatal("expected ledger failure")
	}
	ciCount(t, db, "SELECT count(*) FROM memory_embedding_indexes WHERE status='ready'", 2)
	ciMustExec(t, db, "ALTER TABLE schema_migrations DROP CONSTRAINT reject_memory_version")
	ciMigrate(t, db, files)
	ciCount(t, db, "SELECT count(*) FROM memory_entries WHERE version=1 AND length(body)=7997+id", 2)
	ciCount(t, db, "SELECT count(*) FROM memory_embedding_indexes WHERE entry_id=1 AND status='ready'", 1)
	ciCount(t, db, "SELECT count(*) FROM memory_embedding_indexes WHERE entry_id=2 AND status='pending' AND embedding IS NULL", 1)
	ciMustExec(t, db, "UPDATE memory_entries SET summary=repeat('x',2048),body='' WHERE id=1")
	if _, err := db.Exec("UPDATE memory_entries SET summary=repeat('x',2049) WHERE id=1"); err == nil {
		t.Fatal("database accepted an oversized entry")
	}
	if len(ciMigrate(t, db, files).Applied) != 0 {
		t.Fatal("migration repeated on restart")
	}
}

func migrationsBefore(t *testing.T, files fs.FS, version int) fstest.MapFS {
	t.Helper()
	old := fstest.MapFS{}
	names, err := fs.Glob(files, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if name >= fmt.Sprintf("migrations/%03d_", version) {
			continue
		}
		raw, err := fs.ReadFile(files, name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: raw}
	}
	return old
}

func TestCIMigrationGrantNotes(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	ciMigrate(t, db, migrationsBefore(t, files, 19))
	ciMustExec(t, db, `INSERT INTO users(id,username,password_hash) VALUES(1,'legacy','fixture');
 INSERT INTO mcp_grants(id,user_id,security_version,client_id,client_name,scopes,all_resources,host_ids,database_ids,expires_at,issued_at)
 VALUES(1,1,0,'mcp_test','Legacy','monitor',true,'[]','[]',now()+interval '1 day',now());
 ALTER TABLE schema_migrations ADD CONSTRAINT reject_note_version CHECK(version < 19)`)
	if _, err := Migrate(t.Context(), db, files, ciQuiet); err == nil {
		t.Fatal("expected ledger failure")
	}
	ciCount(t, db, "SELECT count(*) FROM information_schema.columns WHERE table_name='mcp_grants' AND column_name='note'", 0)
	ciMustExec(t, db, "ALTER TABLE schema_migrations DROP CONSTRAINT reject_note_version")
	ciMigrate(t, db, files)
	ciCount(t, db, "SELECT count(*) FROM mcp_grants WHERE id=1 AND note='' AND scopes='monitor' AND revoked_at IS NULL AND issued_at IS NOT NULL", 1)
	ciMustExec(t, db, "UPDATE mcp_grants SET note=repeat('端',64)")
	if len(ciMigrate(t, db, files).Applied) != 0 {
		t.Fatal("migration repeated on restart")
	}
	ciCount(t, db, "SELECT count(*) FROM mcp_grants WHERE note=repeat('端',64)", 1)
}

func TestCIMigrationRetireMCPWeb(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	ciMigrate(t, db, migrationsBefore(t, files, 20))
	ciMustExec(t, db, `INSERT INTO users(id,username,password_hash) VALUES(1,'legacy','fixture');
 INSERT INTO mcp_grants(id,user_id,security_version,client_id,client_name,scopes,all_resources,host_ids,database_ids,expires_at,issued_at,note)
 SELECT id,1,0,'client','Legacy',scope,false,'["101"]','[]',now()+interval '1 day',now(),'keep'
 FROM (VALUES (1,'monitor web memory'),(2,'web'),(3,'web shell'),(4,'memory web'),(5,'monitor')) AS grants(id,scope);
 INSERT INTO mcp_web_contexts VALUES(1,'fixture'),(2,NULL);
 INSERT INTO mcp_oauth_tokens(token_hash,grant_id,kind,expires_at)
 VALUES ('fixture',1,'refresh',now()+interval '1 day');
 ALTER TABLE schema_migrations ADD CONSTRAINT reject_web_version CHECK(version < 20)`)
	if _, err := Migrate(t.Context(), db, files, ciQuiet); err == nil {
		t.Fatal("expected ledger failure")
	}
	ciCount(t, db, "SELECT count(*) FROM mcp_web_contexts", 2)
	ciCount(t, db, "SELECT count(*) FROM mcp_grants WHERE revoked_at IS NULL AND 'web'=ANY(string_to_array(scopes,' '))", 4)
	ciMustExec(t, db, "ALTER TABLE schema_migrations DROP CONSTRAINT reject_web_version")
	ciMigrate(t, db, files)
	ciCount(t, db, "SELECT count(*) FROM pg_class WHERE relname='mcp_web_contexts'", 0)
	ciCount(t, db, `SELECT count(*) FROM mcp_grants WHERE revoked_at IS NULL AND note='keep' AND NOT all_resources
 AND host_ids='["101"]' AND (id, scopes) IN ((1,'monitor memory'),(3,'shell'),(4,'memory'),(5,'monitor'))`, 4)
	ciCount(t, db, "SELECT count(*) FROM mcp_grants WHERE id=2 AND revoked_at IS NOT NULL", 1)
	ciCount(t, db, "SELECT count(*) FROM mcp_oauth_tokens WHERE grant_id=1 AND spent_at IS NULL", 1)
	if len(ciMigrate(t, db, files).Applied) != 0 {
		t.Fatal("migration repeated on restart")
	}
}

func TestCIMigrationUserAssetOrders(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	ciMigrate(t, db, migrationsBefore(t, files, 21))
	ciMustExec(t, db, `INSERT INTO users(id,username,password_hash) VALUES(1,'legacy','fixture');
 INSERT INTO user_preferences(user_id,version) VALUES(1,7);
 ALTER TABLE schema_migrations ADD CONSTRAINT reject_order_version CHECK(version < 21)`)
	if _, err := Migrate(t.Context(), db, files, ciQuiet); err == nil {
		t.Fatal("expected ledger failure")
	}
	ciCount(t, db, "SELECT count(*) FROM pg_class WHERE relname='user_asset_orders'", 0)
	ciMustExec(t, db, "ALTER TABLE schema_migrations DROP CONSTRAINT reject_order_version")
	ciMigrate(t, db, files)
	ciCount(t, db, "SELECT count(*) FROM user_preferences WHERE user_id=1 AND version=7", 1)
	ciCount(t, db, "SELECT count(*) FROM user_asset_orders", 0)
	ciMustExec(t, db, "INSERT INTO user_asset_orders VALUES(1,'hosts','{3,2}'),(1,'databases','{2,3}')")
	assertConstraintError(t, db, "23514", "INSERT INTO user_asset_orders VALUES(1,'invalid','{}')")
	if len(ciMigrate(t, db, files).Applied) != 0 {
		t.Fatal("migration repeated on restart")
	}
	ciCount(t, db, "SELECT count(*) FROM user_asset_orders WHERE kind='hosts' AND asset_ids='{3,2}'", 1)
	ciMustExec(t, db, "DELETE FROM users WHERE id=1")
	ciCount(t, db, "SELECT count(*) FROM user_asset_orders", 0)
}

func TestCIMigrationAuditOperationHistory(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	ciMigrate(t, db, migrationsBefore(t, files, 22))
	ciMustExec(t, db, `
 INSERT INTO users(id,username,password_hash) VALUES(7,'legacy','fixture');
 INSERT INTO ai_models(id,name,protocol,base_url,model,system_prompt,max_output_tokens,cache_mode,encrypted_key)
 VALUES(10,'fixture','responses','','','',100,'default','x');
 INSERT INTO ai_conversations(id,user_id,model_id,model_version,title) VALUES(11,7,10,1,'test');
 INSERT INTO ai_turns(id,conversation_id,user_id,input,status) VALUES(12,11,7,'','completed');
 INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments) VALUES(13,12,'call','test','completed','x');
 INSERT INTO execution_operations(id,user_id,session_hash,conversation_id,tool_id,action,encrypted_request,request_sha256,
 mode,policy_version,requires_approval,mandatory,reason,decision,status,expires_at)
 VALUES(14,7,'test',11,13,'read_file','x','test','request',1,false,false,'','allowed','completed',now());
 INSERT INTO audit_logs(id,actor,action,target,detail) VALUES
 (1,'legacy','ai.tool.start','12','{"version":1,"outcome":"dispatched","actor_id":"7","context":"tool=13"}'),
 (2,'legacy','execution.dispatched','14','{"version":1,"outcome":"dispatched","actor_id":"7"}'),
 (3,'legacy','execution.completed','14','{"version":1,"outcome":"succeeded","actor_id":"7"}'),
 (4,'legacy','ai.tool.finish','12','{"version":1,"outcome":"succeeded","actor_id":"7","context":"tool=13 status=completed"}'),
 (5,'legacy','execution.output.read','14','{"version":1,"outcome":"requested","actor_id":"7"}');
 CREATE TABLE original_audit AS SELECT * FROM audit_logs;
 ALTER TABLE schema_migrations ADD CONSTRAINT reject_audit_version CHECK(version < 22)`)
	if _, err := Migrate(t.Context(), db, files, ciQuiet); err == nil {
		t.Fatal("expected failed ledger write")
	}
	ciCount(t, db, `SELECT count(*) FROM pg_attribute WHERE attrelid='audit_logs'::regclass AND attname IN ('legacy_tool_id','operation_key','insert_xid')`, 0)
	ciMustExec(t, db, "ALTER TABLE schema_migrations DROP CONSTRAINT reject_audit_version")
	ciMigrate(t, db, files)
	ciMustExec(t, db, "DELETE FROM ai_tool_calls WHERE id=13")
	ciCount(t, db, "SELECT count(DISTINCT operation_key) FROM audit_logs", 2)
	ciCount(t, db, "SELECT count(*) FROM audit_logs WHERE operation_key='id:7/tool:13'", 4)
	ciCount(t, db, `SELECT count(*) FROM audit_logs JOIN original_audit USING(id,actor,action,target,detail,created_at)`, 5)
	ciCount(t, db, "SELECT count(*) FROM audit_logs WHERE insert_xid IS NULL", 5)
	ciMustExec(t, db, "INSERT INTO audit_logs(id,actor,action) VALUES(6,'new','ai.tool.start')")
	ciCount(t, db, "SELECT count(*) FROM audit_logs WHERE id=6 AND insert_xid::xid=xmin", 1)
	if len(ciMigrate(t, db, files).Applied) != 0 {
		t.Fatal("repeated audit migration")
	}
}

func TestCIMigrationWorkspaceNode(t *testing.T) {
	db, _ := ciMigrationDB(t)
	files := os.DirFS("../..")
	ciMigrate(t, db, migrationsBefore(t, files, 25))
	ciMustExec(t, db, `UPDATE ai_workspace_node SET identity='sandbox:fixture', key_hash='pin', settings='{"cpu":2}';
 INSERT INTO users(id,username,password_hash) VALUES(7,'legacy','fixture');
 INSERT INTO ai_models(id,name,protocol,base_url,model,system_prompt,max_output_tokens,cache_mode,encrypted_key)
 VALUES(10,'fixture','responses','','','',100,'default','x');
 INSERT INTO ai_conversations(id,user_id,model_id,model_version,title) VALUES(11,7,10,1,'test');
 INSERT INTO ai_workspace_volumes(workspace_id,conversation_id,retry_at) VALUES
 (repeat('a',32),11,'2025-01-01 UTC'),(repeat('b',32),NULL,'2025-01-02 UTC');
 ALTER TABLE schema_migrations ADD CONSTRAINT reject_node_version CHECK(version < 25)`)
	if _, err := Migrate(t.Context(), db, files, ciQuiet); err == nil {
		t.Fatal("expected ledger failure")
	}
	ciCount(t, db, "SELECT count(*) FROM information_schema.columns WHERE table_name='ai_workspace_node' AND column_name='trust_revision'", 0)
	ciMustExec(t, db, "ALTER TABLE schema_migrations DROP CONSTRAINT reject_node_version")
	ciMigrate(t, db, files)
	ciCount(t, db, `SELECT count(*) FROM ai_workspace_node WHERE identity='sandbox:fixture' AND key_hash='pin'
 AND settings='{"cpu":2}' AND config_revision=1 AND applied_revision IS NULL AND applied_settings IS NULL
 AND trust_revision=0 AND certificate_ca_id IS NULL AND certificate_not_after IS NULL`, 1)
	ciCount(t, db, `SELECT count(*) FROM ai_workspace_volumes WHERE pin_guard='' AND
 ((workspace_id=repeat('a',32) AND conversation_id=11 AND retry_at='2025-01-01 UTC') OR
 (workspace_id=repeat('b',32) AND conversation_id IS NULL AND retry_at='2025-01-02 UTC'))`, 2)
	ciMustExec(t, db, "UPDATE ai_workspace_volumes SET pin_guard='confirmed' WHERE conversation_id=11")
	ciMustExec(t, db, "UPDATE ai_workspace_node SET trust_revision=3, applied_revision=1, applied_settings=settings")
	if len(ciMigrate(t, db, files).Applied) != 0 {
		t.Fatal("migration repeated on restart")
	}
	ciCount(t, db, "SELECT count(*) FROM ai_workspace_node WHERE trust_revision=3 AND applied_revision=1 AND applied_settings=settings", 1)
	ciCount(t, db, "SELECT count(*) FROM ai_workspace_volumes WHERE conversation_id=11 AND pin_guard='confirmed'", 1)
}
