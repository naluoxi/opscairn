package dbworkspace

import (
	pgquery "github.com/pganalyze/pg_query_go/v6"
	"github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// bindSQLObjects makes the checked relation/core-call identities explicit.
// ONLY is equivalent for the checked, descendant-free base relations and is a
// runtime guard against descendants added after the catalog check.
func bindSQLTargets(statement string, bindings map[aiSQLName]SQLObjectFacts, core bool) (string, error) {
	encoded, err := parser.ParseToProtobuf(statement)
	if err != nil {
		return "", err
	}
	var tree pgquery.ParseResult
	if err := proto.Unmarshal(encoded, &tree); err != nil {
		return "", err
	}
	insertTargets := make(map[*pgquery.RangeVar]bool)
	err = visitSQLMessage(tree.ProtoReflect(), func(message protoreflect.Message) error {
		switch node := message.Interface().(type) {
		case *pgquery.InsertStmt:
			insertTargets[node.Relation] = true
		case *pgquery.RangeVar:
			found, ok := bindings[aiSQLName{node.Schemaname, node.Relname}]
			if !ok {
				return ErrConflict
			}
			node.Schemaname = found.Schema
			if (found.Kind == "r" || found.Kind == "m") && !insertTargets[node] {
				node.Inh = false
			}
		case *pgquery.FuncCall:
			if core {
				node.Funcname = qualifyCoreName(node.Funcname)
			}
		case *pgquery.TypeName:
			if core {
				node.Names = qualifyCoreName(node.Names)
			}
		case *pgquery.A_Expr:
			if core && node.Kind == pgquery.A_Expr_Kind_AEXPR_OP {
				node.Name = qualifyCoreName(node.Name)
			}
		case *pgquery.DropStmt:
			for _, object := range node.Objects {
				list := object.GetList()
				if list == nil || len(list.Items) == 0 || len(list.Items) > 2 {
					continue
				}
				name := list.Items[len(list.Items)-1].GetString_().GetSval()
				schema := ""
				if len(list.Items) == 2 {
					schema = list.Items[0].GetString_().GetSval()
				}
				target, ok := bindings[aiSQLName{schema, name}]
				if !ok {
					return ErrConflict
				}
				list.Items = []*pgquery.Node{
					{Node: &pgquery.Node_String_{String_: &pgquery.String{Sval: target.Schema}}},
					{Node: &pgquery.Node_String_{String_: &pgquery.String{Sval: target.Name}}},
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	encoded, err = proto.Marshal(&tree)
	if err != nil {
		return "", err
	}
	return parser.DeparseFromProtobuf(encoded)
}

func qualifyCoreName(nodes []*pgquery.Node) []*pgquery.Node {
	if len(nodes) != 1 {
		return nodes
	}
	schema := &pgquery.Node{Node: &pgquery.Node_String_{String_: &pgquery.String{Sval: "pg_catalog"}}}
	return append([]*pgquery.Node{schema}, nodes...)
}

func visitSQLMessage(message protoreflect.Message, visit func(protoreflect.Message) error) error {
	if err := visit(message); err != nil {
		return err
	}
	var failure error
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.IsList() && field.Message() != nil {
			list := value.List()
			for index := 0; index < list.Len(); index++ {
				if err := visitSQLMessage(list.Get(index).Message(), visit); err != nil {
					failure = err
					return false
				}
			}
		} else if field.Message() != nil {
			failure = visitSQLMessage(value.Message(), visit)
		}
		return failure == nil
	})
	return failure
}
