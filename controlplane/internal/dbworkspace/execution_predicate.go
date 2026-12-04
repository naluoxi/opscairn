package dbworkspace

import (
	"encoding/json"
	"reflect"
)

// This is a conservative syntax subset, not a cardinality or schema/type proof.
// Ordinary comparisons can still match every stored row and activate triggers.
// Unsupported predicates must not become ordinary writes by falling through.
func executionPredicateSupported(node any, depth int) bool {
	if depth > 128 {
		return false
	}
	if _, known := executionPredicateTruth(node, depth); known {
		return true
	}
	object, ok := node.(map[string]any)
	if !ok {
		return false
	}
	if expression, ok := object["BoolExpr"].(map[string]any); ok {
		args, ok := expression["args"].([]any)
		if !ok || len(args) == 0 {
			return false
		}
		if expression["boolop"] == "OR_EXPR" {
			_, _, supported := executionPredicateFinite(node, depth+1)
			return supported
		}
		if expression["boolop"] != "AND_EXPR" {
			return false
		}
		for _, arg := range args {
			if !executionPredicateSupported(arg, depth+1) {
				return false
			}
		}
		return true
	}
	expression, ok := object["A_Expr"].(map[string]any)
	if !ok {
		return false
	}
	if expression["kind"] == "AEXPR_IN" {
		_, _, supported := executionPredicateFinite(node, depth+1)
		return supported
	}
	if expression["kind"] == "AEXPR_BETWEEN" {
		_, column := executionPredicateColumn(expression["lexpr"])
		list, _ := expression["rexpr"].(map[string]any)
		values, _ := list["List"].(map[string]any)
		items, _ := values["items"].([]any)
		if !column || len(items) != 2 {
			return false
		}
		for _, item := range items {
			kind, _, literal := executionPredicateLiteral(item)
			if !literal || kind == "boolval" {
				return false
			}
		}
		return true
	}
	if expression["kind"] != "AEXPR_OP" {
		return false
	}
	operator := executionPredicateOperator(expression)
	switch operator {
	case "=", "<>", "!=", "<", "<=", ">", ">=":
		literal := expression["rexpr"]
		_, column := executionPredicateColumn(expression["lexpr"])
		if !column {
			_, column = executionPredicateColumn(expression["rexpr"])
			literal = expression["lexpr"]
		}
		kind, _, scalar := executionPredicateLiteral(literal)
		return column && scalar && (kind != "boolval" || operator == "=" || operator == "<>" || operator == "!=")
	}
	return false
}

// An OR accepts only a finite equality/IN union on the same column. Allowing
// arbitrary ranges or inequalities here would admit complementary predicates.
func executionPredicateFinite(node any, depth int) (column string, booleans uint8, supported bool) {
	if depth > 128 {
		return "", 0, false
	}
	if truth, known := executionPredicateTruth(node, depth); known {
		return "", 0, !truth
	}
	object, ok := node.(map[string]any)
	if !ok {
		return "", 0, false
	}
	if expression, ok := object["BoolExpr"].(map[string]any); ok {
		args, ok := expression["args"].([]any)
		if !ok || len(args) == 0 || expression["boolop"] != "OR_EXPR" {
			return "", 0, false
		}
		for _, arg := range args {
			childColumn, childBooleans, childOK := executionPredicateFinite(arg, depth+1)
			if !childOK || (column != "" && childColumn != "" && column != childColumn) {
				return "", 0, false
			}
			if childColumn != "" {
				column = childColumn
			}
			booleans |= childBooleans
		}
		return column, booleans, booleans != 3
	}
	expression, ok := object["A_Expr"].(map[string]any)
	if !ok || executionPredicateOperator(expression) != "=" {
		return "", 0, false
	}
	var items []any
	switch expression["kind"] {
	case "AEXPR_OP":
		column, ok = executionPredicateColumn(expression["lexpr"])
		literal := expression["rexpr"]
		if !ok {
			column, ok = executionPredicateColumn(expression["rexpr"])
			literal = expression["lexpr"]
		}
		items = []any{literal}
	case "AEXPR_IN":
		column, ok = executionPredicateColumn(expression["lexpr"])
		list, _ := expression["rexpr"].(map[string]any)
		values, _ := list["List"].(map[string]any)
		items, _ = values["items"].([]any)
	default:
		return "", 0, false
	}
	if !ok || len(items) == 0 {
		return "", 0, false
	}
	for _, item := range items {
		_, boolean, scalar := executionPredicateLiteral(item)
		if !scalar {
			return "", 0, false
		}
		booleans |= boolean
	}
	return column, booleans, booleans != 3
}

func executionPredicateColumn(node any) (string, bool) {
	object, _ := node.(map[string]any)
	column, _ := object["ColumnRef"].(map[string]any)
	fields, _ := column["fields"].([]any)
	if len(fields) == 0 {
		return "", false
	}
	for _, field := range fields {
		object, _ := field.(map[string]any)
		value, _ := object["String"].(map[string]any)
		if name, _ := value["sval"].(string); name == "" {
			return "", false
		}
	}
	encoded, err := json.Marshal(fields)
	return string(encoded), err == nil
}

func executionPredicateLiteral(node any) (kind string, boolean uint8, scalar bool) {
	object, _ := node.(map[string]any)
	constant, _ := object["A_Const"].(map[string]any)
	for _, kind := range []string{"ival", "fval", "sval", "boolval"} {
		if value, ok := constant[kind]; ok {
			if kind == "boolval" {
				value, _ := value.(map[string]any)
				if truth, _ := value["boolval"].(bool); truth {
					return kind, 1, true
				}
				return kind, 2, true
			}
			return kind, 0, true
		}
	}
	return "", 0, false
}

func executionPredicateOperator(expression map[string]any) string {
	names, _ := expression["name"].([]any)
	if len(names) != 1 {
		return ""
	}
	name, _ := names[0].(map[string]any)
	operator, _ := name["String"].(map[string]any)
	value, _ := operator["sval"].(string)
	return value
}

// This recognizes a bounded set of constant predicates, not a proof that an
// arbitrary WHERE limits affected rows. It says nothing about trigger effects.
func executionPredicateTruth(node any, depth int) (bool, bool) {
	if depth > 128 {
		return false, false
	}
	object, ok := node.(map[string]any)
	if !ok {
		return false, false
	}
	if constant, ok := object["A_Const"].(map[string]any); ok {
		if value, ok := constant["boolval"].(map[string]any); ok {
			truth, _ := value["boolval"].(bool)
			return truth, true
		}
	}
	if expression, ok := object["BoolExpr"].(map[string]any); ok {
		args, ok := expression["args"].([]any)
		if !ok || len(args) == 0 {
			return false, false
		}
		switch expression["boolop"] {
		case "NOT_EXPR":
			if len(args) == 1 {
				truth, known := executionPredicateTruth(args[0], depth+1)
				return !truth, known
			}
		case "AND_EXPR", "OR_EXPR":
			conjunction := expression["boolop"] == "AND_EXPR"
			allKnown := true
			for _, arg := range args {
				truth, known := executionPredicateTruth(arg, depth+1)
				if known && truth != conjunction {
					return truth, true
				}
				allKnown = allKnown && known
			}
			return conjunction, allKnown
		}
	}
	expression, ok := object["A_Expr"].(map[string]any)
	if !ok || expression["kind"] != "AEXPR_OP" {
		return false, false
	}
	names, ok := expression["name"].([]any)
	if !ok || len(names) != 1 {
		return false, false
	}
	name, ok := names[0].(map[string]any)
	if !ok {
		return false, false
	}
	operator, ok := name["String"].(map[string]any)
	if !ok {
		return false, false
	}
	if executionIdenticalConstants(expression["lexpr"], expression["rexpr"]) {
		switch operator["sval"] {
		case "=", "<=", ">=":
			return true, true
		case "<>", "!=", "<", ">":
			return false, true
		}
	}
	left, leftKnown := executionIntegerConstant(expression["lexpr"])
	right, rightKnown := executionIntegerConstant(expression["rexpr"])
	if !leftKnown || !rightKnown {
		return false, false
	}
	switch operator["sval"] {
	case "=":
		return left == right, true
	case "<>", "!=":
		return left != right, true
	case "<":
		return left < right, true
	case "<=":
		return left <= right, true
	case ">":
		return left > right, true
	case ">=":
		return left >= right, true
	}
	return false, false
}

func executionIdenticalConstants(left, right any) bool {
	leftNode, leftOK := left.(map[string]any)
	rightNode, rightOK := right.(map[string]any)
	if !leftOK || !rightOK {
		return false
	}
	leftValue, leftOK := leftNode["A_Const"].(map[string]any)
	rightValue, rightOK := rightNode["A_Const"].(map[string]any)
	if !leftOK || !rightOK {
		return false
	}
	for _, kind := range []string{"ival", "fval", "sval", "boolval"} {
		if value, ok := leftValue[kind]; ok {
			return reflect.DeepEqual(value, rightValue[kind])
		}
	}
	return false
}

func executionIntegerConstant(node any) (int64, bool) {
	object, ok := node.(map[string]any)
	if !ok {
		return 0, false
	}
	constant, ok := object["A_Const"].(map[string]any)
	if !ok {
		return 0, false
	}
	integer, ok := constant["ival"].(map[string]any)
	if !ok {
		return 0, false
	}
	// The parser represents integer literals as int32. Protobuf JSON omits
	// the field for zero; larger numeric literals use a different AST node.
	value, _ := integer["ival"].(float64)
	return int64(value), true
}
