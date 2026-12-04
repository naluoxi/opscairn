package dbworkspace

import (
	"reflect"
	"strings"
	"testing"
)

func TestOracleMetadataTablesSchemaBinding(t *testing.T) {
	query, args := oracleMetadata("tables", "APP", "")
	if !strings.Contains(query, "AND OWNER=:1") || !strings.Contains(query, "ROWNUM<=501") || !reflect.DeepEqual(args, []any{"APP"}) {
		t.Fatal("schema-scoped Oracle metadata lost its binding or original row cap")
	}
	quoted := `Mixed'"Schema`
	other, otherArgs := oracleMetadata("tables", quoted, "")
	if other != query || !reflect.DeepEqual(otherArgs, []any{quoted}) {
		t.Fatal("schema identity was interpolated into catalog SQL")
	}
	legacy, legacyArgs := oracleMetadata("tables", "", "")
	if strings.Contains(legacy, "OWNER=:1") || len(legacyArgs) != 0 || !strings.Contains(legacy, "ROWNUM<=501") {
		t.Fatal("unscoped metadata compatibility or original row cap changed")
	}
}
