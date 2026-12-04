package dbworkspace

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/wasilibs/go-pgquery/parser"
)

// SQLStep describes syntax only. Each dispatched SQL/transaction action still
// passes the existing authorization, immutable preparation and audit paths.
type SQLStep struct {
	SQL          string `json:"sql"`
	Kind         string `json:"kind"`
	Message      string `json:"message,omitempty"`
	JoinWithNext string `json:"join_with_next,omitempty"`
}

type SQLPlan struct {
	Steps       []SQLStep `json:"steps"`
	HasControls bool      `json:"has_controls"`
}

func planSQL(statement string) SQLPlan {
	fallback := SQLPlan{Steps: []SQLStep{{SQL: statement, Kind: "sql"}}}
	encoded, err := parser.ParseToJSON(statement)
	if err != nil {
		// Let PostgreSQL return its actual diagnostic through the result path.
		return fallback
	}
	var tree struct {
		Statements []struct {
			Statement map[string]json.RawMessage `json:"stmt"`
			Location  int                        `json:"stmt_location"`
			Length    int                        `json:"stmt_len"`
		} `json:"stmts"`
	}
	if json.Unmarshal([]byte(encoded), &tree) != nil || len(tree.Statements) == 0 {
		return fallback
	}
	plan := SQLPlan{}
	for _, raw := range tree.Statements {
		end := len(statement)
		if raw.Length > 0 {
			end = raw.Location + raw.Length
		}
		if raw.Location < 0 || end > len(statement) || raw.Location >= end {
			return fallback
		}
		step := SQLStep{SQL: statement[raw.Location:end], Kind: "sql"}
		if control, ok := raw.Statement["TransactionStmt"]; ok {
			plan.HasControls = true
			var transaction struct {
				Kind    string            `json:"kind"`
				Options []json.RawMessage `json:"options"`
				Chain   bool              `json:"chain"`
			}
			if json.Unmarshal(control, &transaction) == nil && len(transaction.Options) == 0 && !transaction.Chain {
				switch transaction.Kind {
				case "TRANS_STMT_BEGIN", "TRANS_STMT_START":
					step.Kind = "begin"
				case "TRANS_STMT_COMMIT":
					step.Kind = "commit"
				case "TRANS_STMT_ROLLBACK":
					step.Kind = "rollback"
				}
			}
			if step.Kind == "sql" {
				step.Kind = "unsupported"
				step.Message = "当前工作台尚不支持此事务控制选项；支持普通 BEGIN / START TRANSACTION、COMMIT / END、ROLLBACK / ABORT。后续语句未执行。"
			}
		}
		plan.Steps = append(plan.Steps, step)
	}
	return plan
}

func (s *Service) PlanSQL(ctx context.Context, actor *auth.User, id idgen.ID, statement string) (SQLPlan, error) {
	if strings.TrimSpace(statement) == "" || len(statement) > 64*1024 || !utf8.ValidString(statement) || strings.ContainsRune(statement, 0) {
		return SQLPlan{}, ErrInvalid
	}
	c, err := s.connection(ctx, actor, id, false)
	if err != nil {
		return SQLPlan{}, err
	}
	if c.Access == authz.DatabaseReadOnly {
		return planReadOnlyBatch(c, statement)
	}
	if isMySQL(c.Engine) {
		return mysqlPlan(statement)
	}
	if c.Engine == "oracle" {
		return oraclePlan(statement)
	}
	if err := postgresWorkspaceAdmission(c, statement); err != nil {
		return SQLPlan{}, err
	}
	plan := planSQL(statement)
	if len(plan.Steps) > MaxReadStatements {
		return SQLPlan{}, ErrInvalid
	}
	return plan, nil
}

func plainControl(statement, kind string) bool {
	plan := planSQL(statement)
	return plan.HasControls && len(plan.Steps) == 1 && plan.Steps[0].Kind == kind
}
