package dbworkspace

import (
	"encoding/json"
	"math"
)

// SQLWriteBound is an actual uniqueness/input-cardinality bound, not a guessed
// small-table threshold or an EXPLAIN estimate.
type SQLWriteBound struct {
	TableOID   int64    `json:"table_oid"`
	Kind       string   `json:"kind"`
	MaxRows    int64    `json:"max_rows"`
	UniqueOID  int64    `json:"unique_index_oid,omitempty"`
	KeyColumns []string `json:"key_columns,omitempty"`
}

func (i *sqlCatalogInspector) writeBound(dml aiSQLDML) error {
	oid := i.resolved[dml.Target]
	if oid == 0 {
		return ErrConflict
	}
	bound := SQLWriteBound{TableOID: oid, Kind: dml.Kind}
	if dml.Kind == "InsertStmt" {
		if dml.ValueRows == 0 {
			i.unsupported("sql_write_range_unproven")
			return nil
		}
		bound.MaxRows = int64(dml.ValueRows)
		i.recordBound(bound)
		return nil
	}
	if truth, known := executionPredicateTruth(dml.Where, 0); known && !truth {
		i.recordBound(bound)
		return nil
	}
	restrictions := finiteSQLRestrictions(dml.Where, dml, 0)
	rows, err := i.tx.QueryContext(i.ctx, `SELECT x.indexrelid::bigint,
        pg_catalog.json_agg(a.attname ORDER BY k.ordinality)::text
        FROM pg_catalog.pg_index x
        CROSS JOIN LATERAL pg_catalog.unnest(x.indkey::smallint[]) WITH ORDINALITY k(attnum,ordinality)
        JOIN pg_catalog.pg_attribute a ON a.attrelid=x.indrelid AND a.attnum=k.attnum
        WHERE x.indrelid=$1::oid AND x.indisunique AND x.indisvalid AND x.indisready AND x.indimmediate
          AND x.indpred IS NULL AND x.indexprs IS NULL AND k.ordinality<=x.indnkeyatts
          AND NOT EXISTS(SELECT 1 FROM pg_catalog.unnest(x.indkey::smallint[]) WITH ORDINALITY q(attnum,ordinality)
            JOIN pg_catalog.pg_attribute b ON b.attrelid=x.indrelid AND b.attnum=q.attnum
            WHERE q.ordinality<=x.indnkeyatts AND x.indcollation[(q.ordinality-1)::integer]<>b.attcollation)
        GROUP BY x.indexrelid ORDER BY x.indexrelid`, oid)
	if err != nil {
		return err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var index int64
		var encoded string
		if err := rows.Scan(&index, &encoded); err != nil {
			return err
		}
		var columns []string
		if err := json.Unmarshal([]byte(encoded), &columns); err != nil {
			return err
		}
		maximum := int64(1)
		for _, column := range columns {
			count := restrictions[column]
			if count == 0 || maximum > math.MaxInt64/count {
				maximum = 0
				break
			}
			maximum *= count
		}
		if maximum == 0 || len(columns) == 0 {
			continue
		}
		if !found || maximum < bound.MaxRows {
			found = true
			bound.MaxRows, bound.UniqueOID, bound.KeyColumns = maximum, index, columns
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !found {
		i.unsupported("sql_write_range_unproven")
		return nil
	}
	i.recordBound(bound)
	return nil
}

func (i *sqlCatalogInspector) recordBound(bound SQLWriteBound) {
	i.facts.WriteBounds = append(i.facts.WriteBounds, bound)
	encoded, _ := json.Marshal(bound)
	i.parts = append(i.parts, "write_bound:"+string(encoded))
}

// A conjunction combines known restrictions; a disjunction keeps only columns
// restricted by every branch. Counts are upper bounds, so duplicates are safe.
func finiteSQLRestrictions(node any, target aiSQLDML, depth int) map[string]int64 {
	result := make(map[string]int64)
	if depth > 128 {
		return result
	}
	object, _ := node.(map[string]any)
	if boolean, ok := object["BoolExpr"].(map[string]any); ok {
		args, _ := boolean["args"].([]any)
		if boolean["boolop"] != "AND_EXPR" && boolean["boolop"] != "OR_EXPR" {
			return result
		}
		for index, arg := range args {
			child := finiteSQLRestrictions(arg, target, depth+1)
			if index == 0 {
				result = child
				continue
			}
			if boolean["boolop"] == "AND_EXPR" {
				for name, count := range child {
					if existing := result[name]; existing == 0 || count < existing {
						result[name] = count
					}
				}
			} else {
				for name, count := range result {
					other := child[name]
					if other == 0 || count > math.MaxInt64-other {
						delete(result, name)
					} else {
						result[name] = count + other
					}
				}
			}
		}
		return result
	}
	expression, _ := object["A_Expr"].(map[string]any)
	if executionPredicateOperator(expression) != "=" {
		return result
	}
	column := sqlTargetColumn(expression["lexpr"], target)
	literal := expression["rexpr"]
	if column == "" && expression["kind"] == "AEXPR_OP" {
		column = sqlTargetColumn(expression["rexpr"], target)
		literal = expression["lexpr"]
	}
	if column == "" {
		return result
	}
	if expression["kind"] == "AEXPR_OP" {
		if _, _, ok := executionPredicateLiteral(literal); ok {
			result[column] = 1
		}
	} else if expression["kind"] == "AEXPR_IN" {
		wrapper, _ := literal.(map[string]any)
		list, _ := wrapper["List"].(map[string]any)
		items, _ := list["items"].([]any)
		for _, item := range items {
			if _, _, ok := executionPredicateLiteral(item); !ok {
				return result
			}
		}
		if len(items) > 0 {
			result[column] = int64(len(items))
		}
	}
	return result
}

func sqlTargetColumn(node any, target aiSQLDML) string {
	wrapper, _ := node.(map[string]any)
	column, _ := wrapper["ColumnRef"].(map[string]any)
	fields, _ := column["fields"].([]any)
	var names []string
	for _, field := range fields {
		object, _ := field.(map[string]any)
		value, _ := object["String"].(map[string]any)
		name, _ := value["sval"].(string)
		if name == "" {
			return ""
		}
		names = append(names, name)
	}
	if len(names) == 1 {
		return names[0]
	}
	if len(names) == 2 && (names[0] == target.Target.Name || (target.Alias != "" && names[0] == target.Alias)) {
		return names[1]
	}
	if len(names) == 3 && names[0] == target.Target.Schema && names[1] == target.Target.Name {
		return names[2]
	}
	return ""
}
