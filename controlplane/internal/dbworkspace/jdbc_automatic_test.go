package dbworkspace

import (
	"context"
	"testing"
)

func TestJDBCAutomaticRejectsUnmanagedControlBeforeOpening(t *testing.T) {
	for _, test := range []struct {
		engine string
		sql    string
		read   bool
	}{
		{"mysql", "UPDATE items SET value=1; SET autocommit=0", false},
		{"mariadb", "START TRANSACTION; UPDATE items SET value=1", false},
		{"mysql", "SELECT 1; UPDATE items SET value=1", true},
		{"oracle", "UPDATE items SET value=1; COMMIT", false},
		{"oracle", "BEGIN NULL; END;", false},
		{"oracle", "SELECT 1 FROM dual; EXECUTE IMMEDIATE 'DELETE FROM items'", false},
	} {
		t.Run(test.engine+"/"+test.sql, func(t *testing.T) {
			var service *Service
			var result Result
			count := 0
			status := service.executeJDBCAutomatic(context.Background(), Connection{Engine: test.engine}, 1, preparedSQL{SQL: test.sql, ReadOnly: test.read}, &result, &count)
			if status != "expired" || count != 0 {
				t.Fatal("unmanaged transaction/procedural SQL reached the connector", status, count)
			}
		})
	}
}
