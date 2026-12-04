package dbworkspace

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestMySQL57RealAuthenticationAndDialect(t *testing.T) {
	for _, target := range []struct{ variable, username string }{
		{"OPSCAIRN_MYSQL57_TEST_PRIVATE", "opscairn_test"},
		{"OPSCAIRN_MYSQL57_SHA256_TEST_PRIVATE", "opscairn_sha256_test"},
	} {
		t.Run(target.username, func(t *testing.T) {
			file := os.Getenv(target.variable)
			if file == "" {
				t.Skip("designated CT161 MySQL 5.7 account not selected")
			}
			payload, err := os.ReadFile(file)
			if err != nil {
				t.Fatal("dedicated 5.7 credential unavailable")
			}
			var secret struct{ Username, Password, Database string }
			err = json.Unmarshal(payload, &secret)
			clear(payload)
			if err != nil || secret.Username != target.username || secret.Database != "opscairn_acceptance" {
				t.Fatal("not the dedicated 5.7 test account")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			c := Connection{Engine: "mysql", Address: "127.0.0.1", Port: 13309, Database: secret.Database, Username: secret.Username, TLSMode: "require"}
			db, err := (&Service{}).openMySQL(ctx, c, secret.Password)
			if err != nil {
				t.Fatal("5.7 connector unavailable")
			}
			defer db.Close()
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal("5.7 TLS authentication failed")
			}
			defer conn.Close()
			settings, err := mysqlSessionSettings(ctx, conn)
			if err != nil || settings.ServerVersion != "5.7.44" || !settings.Automatic || settings.DefaultReadOnly {
				t.Fatal("5.7 session/version metadata mismatch")
			}
			var name, tlsVersion string
			if err := conn.QueryRowContext(ctx, "SHOW SESSION STATUS LIKE 'Ssl_version'").Scan(&name, &tlsVersion); err != nil || tlsVersion != "TLSv1.2" {
				t.Fatal("5.7 connection did not negotiate the configured TLS 1.2")
			}
			for _, statement := range []string{"WITH n AS (SELECT 1) SELECT * FROM n", "SELECT ROW_NUMBER() OVER ()"} {
				parts, err := mysqlStatements(statement)
				if err != nil || len(parts) != 1 {
					t.Fatal("parser cannot represent compatibility probe")
				}
				budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
				result, err := mysqlResult(ctx, conn, parts[0], &budget)
				if err == nil || result.ErrorCode != "MYSQL-1064" {
					t.Fatal("5.7 unsupported syntax was reported as supported")
				}
			}
			var one int
			if err := conn.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil || one != 1 {
				t.Fatal("native syntax error replaced or lost the original connection")
			}
			for _, mode := range []string{"disable", "verify-full"} {
				c.TLSMode = mode
				negative, err := (&Service{}).openMySQL(ctx, c, secret.Password)
				if err != nil {
					t.Fatal("negative transport connector unavailable")
				}
				err = negative.PingContext(ctx)
				negative.Close()
				if err == nil {
					t.Fatal("5.7 accepted plaintext or an untrusted certificate")
				}
			}
			t.Log("actual 5.7.44 authenticated with TLSv1.2; plaintext/untrusted certificate rejected; CTE/window native 1064 preserved")
		})
	}
}
