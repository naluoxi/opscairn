package dbworkspace

import (
	"context"
	"errors"
	"testing"
)

func TestOracleNativeDriverRetired(t *testing.T) {
	for _, mode := range []string{"thin", "thick"} {
		db, err := (&Service{}).open(context.Background(), Connection{Engine: "oracle", OracleMode: mode})
		if db != nil || !errors.Is(err, ErrQueryCapability) {
			t.Fatalf("retired Oracle %s path opened or accessed credentials: %v", mode, err)
		}
	}
	db, err := (&Service{}).open(context.Background(), Connection{Engine: "oracle", JDBCDriverID: "oracle-23.26.3.0.0"})
	if db != nil || !errors.Is(err, ErrJDBCAdmission) {
		t.Fatalf("JDBC admission gate changed: %v", err)
	}
}
