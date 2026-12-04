package dbworkspace

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/jackc/pgx/v5/stdlib"
)

// ControlledSQLSetting covers literal settings of this managed session only.
// Its admission must not itself run a query and consume SET TRANSACTION's
// first-query position. Role/security/server settings are outside this subset.
func ControlledSQLSetting(statement string) bool {
	roots, err := aiSQLRoots(statement)
	if err != nil || len(roots) != 1 {
		return false
	}
	body, _ := roots[0]["VariableSetStmt"].(map[string]any)
	name, _ := body["name"].(string)
	args, _ := body["args"].([]any)
	if body["kind"] == "VAR_SET_MULTI" && (name == "TRANSACTION" || name == "SESSION CHARACTERISTICS") {
		if len(args) == 0 {
			return false
		}
		for _, arg := range args {
			wrapper, _ := arg.(map[string]any)
			option, _ := wrapper["DefElem"].(map[string]any)
			key, _ := option["defname"].(string)
			value, _ := option["arg"].(map[string]any)
			constant, _ := value["A_Const"].(map[string]any)
			switch key {
			case "transaction_isolation":
				stringValue, _ := constant["sval"].(map[string]any)
				text, _ := stringValue["sval"].(string)
				if text != "serializable" && text != "repeatable read" && text != "read committed" && text != "read uncommitted" {
					return false
				}
			case "transaction_read_only", "transaction_deferrable":
				integer, ok := constant["ival"].(map[string]any)
				if !ok {
					return false
				}
				if value, _ := integer["ival"].(float64); value != 0 && value != 1 {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	if body["kind"] != "VAR_SET_VALUE" || len(args) == 0 {
		return false
	}
	switch name {
	case "application_name", "search_path", "timezone", "statement_timeout", "lock_timeout", "idle_in_transaction_session_timeout":
	default:
		return false
	}
	for _, arg := range args {
		if _, _, literal := executionPredicateLiteral(arg); !literal {
			return false
		}
	}
	return true
}

func (s *executionDatabaseSession) settingFacts(statement string) (ExecutionSQLFacts, error) {
	facts := ExecutionSQLFacts{Automatic: true, BoundSQL: statement}
	err := s.conn.Raw(func(raw any) error {
		if original, ok := raw.(*jdbcPostgresConn); ok {
			if !original.valid() {
				return ErrRemote
			}
			encoded := fmt.Sprintf("session-setting:%d:%d:%c:%s", original.pid, s.revision, original.state, statement)
			hash := sha256.Sum256([]byte(encoded))
			facts.Fingerprint = hex.EncodeToString(hash[:])
			return nil
		}
		driver, ok := raw.(*stdlib.Conn)
		if !ok {
			return ErrInvalid
		}
		wire := driver.Conn().PgConn()
		encoded := fmt.Sprintf("session-setting:%d:%d:%c:%s", wire.PID(), s.revision, wire.TxStatus(), statement)
		hash := sha256.Sum256([]byte(encoded))
		facts.Fingerprint = hex.EncodeToString(hash[:])
		return nil
	})
	return facts, err
}
