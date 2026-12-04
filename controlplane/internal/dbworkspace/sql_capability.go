package dbworkspace

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

var ErrQueryCapability = errors.New("query capability unavailable; submit an explicit execute request")
var ErrSQLSecret = errors.New("SQL secret material cannot enter the model channel")
var ErrSQLBatch = errors.New("SQL batch has unresolved intermediate effects; submit separate execution requests")
var ErrSQLResourceScope = errors.New("native SQL capability lacks target resource authority")

// ExecutionSQLFacts contains backend facts, not user rows, function source, or
// model assertions. The fingerprint binds the original connection and catalog
// identities; it is checked again under relation locks before actual use.
type ExecutionSQLFacts struct {
	Fingerprint string           `json:"fingerprint"`
	Automatic   bool             `json:"automatic"`
	Code        string           `json:"code,omitempty"`
	Database    string           `json:"database"`
	Role        string           `json:"role"`
	Superuser   *bool            `json:"superuser,omitempty"`
	Objects     []SQLObjectFacts `json:"objects,omitempty"`
	BoundSQL    string           `json:"bound_sql,omitempty"`
	WriteBounds []SQLWriteBound  `json:"write_bounds,omitempty"`
}

type SQLObjectFacts struct {
	OID    int64  `json:"oid"`
	Schema string `json:"schema"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Owner  int64  `json:"owner"`
}

// Both sql.Tx and an explicitly owned transaction on sql.Conn keep catalog
// checks and relation locks on the execution connection.
type catalogTransaction interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type sqlCatalogInspector struct {
	ctx         context.Context
	tx          catalogTransaction
	facts       ExecutionSQLFacts
	role        int64
	parts       []string
	seen        map[int64]bool
	write       bool
	locking     bool
	strong      bool
	schemas     []string
	schema      string
	resolved    map[aiSQLName]int64
	bindings    map[aiSQLName]SQLObjectFacts
	unsafeBatch bool
}

func inspectSQLCatalog(ctx context.Context, tx catalogTransaction, statement string, locking bool) (facts ExecutionSQLFacts, err error) {
	plan, code := aiSQLPlanFor(statement, false)
	i := sqlCatalogInspector{ctx: ctx, tx: tx, facts: ExecutionSQLFacts{Automatic: plan.Supported && code == ""}, seen: make(map[int64]bool), resolved: make(map[aiSQLName]int64), bindings: make(map[aiSQLName]SQLObjectFacts), write: plan.Write, locking: locking}
	path, schemas, schema, restore, err := catalogSQLScope(ctx, tx)
	if err != nil {
		return i.facts, err
	}
	defer func() {
		if restoreErr := restore(); err == nil && restoreErr != nil {
			err = restoreErr
		}
	}()
	i.schemas, i.schema = schemas, schema
	classification, _ := ClassifyAIExecutionSQL(statement, false)
	i.strong = classification == "dangerous" && plan.Atomic && plan.Write
	var pid int
	var bypass, superuser bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.current_database(), current_user,
        r.oid::bigint, r.rolsuper, r.rolbypassrls, pg_catalog.pg_backend_pid()
        FROM pg_catalog.pg_roles r WHERE r.rolname=current_user`).Scan(&i.facts.Database, &i.facts.Role, &i.role, &superuser, &bypass, &pid); err != nil {
		return i.facts, err
	}
	i.facts.Superuser = &superuser
	i.parts = append(i.parts, fmt.Sprint("connection:", pid, ":", i.facts.Database, ":", i.role, ":", superuser, ":", bypass, ":", path), statement)
	if !i.facts.Automatic {
		i.unsupported("sql_capability_unavailable")
	}
	if err := i.plan(plan, 0); err != nil {
		return i.facts, err
	}
	for _, dml := range plan.DML {
		if err := i.writeBound(dml); err != nil {
			return i.facts, err
		}
	}
	// User-defined casts between core types can participate in otherwise ordinary
	// function/operator resolution. Do not mistake core argument names for proof.
	var customCast bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_cast
        WHERE castsource<16384 AND casttarget<16384 AND castfunc>=16384)`).Scan(&customCast); err != nil {
		return i.facts, err
	}
	if customCast {
		i.unsupported("sql_cast_untrusted")
	}
	i.parts = append(i.parts, fmt.Sprint("custom_cast:", customCast))
	if plan.Count > 1 && i.unsafeBatch {
		return i.facts, ErrSQLBatch
	}
	if plan.Atomic {
		bound, err := bindSQLTargets(statement, i.bindings, i.facts.Automatic)
		if err != nil {
			return i.facts, err
		}
		i.facts.BoundSQL = bound
		i.parts = append(i.parts, "bound:"+bound)
	}
	sort.Strings(i.parts)
	sort.Slice(i.facts.Objects, func(a, b int) bool { return i.facts.Objects[a].OID < i.facts.Objects[b].OID })
	encoded, _ := json.Marshal(i.parts)
	digest := sha256.Sum256(encoded)
	i.facts.Fingerprint = hex.EncodeToString(digest[:])
	return i.facts, nil
}

// Fixed backend SQL needs its own trusted resolution scope. Explicit function
// names alone do not constrain operators inherited from a user search_path.
// The original scope is captured without unqualified operators or user code and
// used explicitly for requested objects, then restored before user execution.
func catalogSQLScope(ctx context.Context, tx catalogTransaction) (string, []string, string, func() error, error) {
	var path, encoded string
	var schema sql.NullString
	if err := tx.QueryRowContext(ctx, "SHOW search_path").Scan(&path); err != nil {
		return "", nil, "", nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.array_to_json(pg_catalog.current_schemas(true))::pg_catalog.text,
        pg_catalog.current_schema()`).Scan(&encoded, &schema); err != nil {
		return "", nil, "", nil, err
	}
	var schemas []string
	if err := json.Unmarshal([]byte(encoded), &schemas); err != nil {
		return "", nil, "", nil, err
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path=pg_catalog"); err != nil {
		return "", nil, "", nil, err
	}
	restore := func() error {
		_, err := tx.ExecContext(ctx, `SELECT pg_catalog.set_config('search_path',$1,true)`, path)
		return err
	}
	return path, schemas, schema.String, restore, nil
}

func (i *sqlCatalogInspector) unsupported(code string) {
	i.facts.Automatic = false
	if code != "sql_capability_unavailable" {
		i.unsafeBatch = true
	}
	if i.facts.Code == "" {
		i.facts.Code = code
	}
}

func (i *sqlCatalogInspector) plan(plan aiSQLPlan, depth int) error {
	if depth > 12 || len(i.seen) > 64 {
		i.unsupported("sql_object_limit")
		return nil
	}
	if !plan.Supported {
		i.unsupported("sql_capability_unavailable")
	}
	for _, relation := range plan.Relations {
		if err := i.relation(relation, depth, plan.Inherits[relation], plan.Creates[relation], plan.Temporary[relation]); err != nil {
			return err
		}
	}
	for _, function := range plan.Functions {
		if err := i.callable(function, false); err != nil {
			return err
		}
	}
	for _, operator := range plan.Operators {
		if err := i.callable(operator, true); err != nil {
			return err
		}
	}
	for _, target := range plan.Types {
		var oid int64
		var trusted bool
		candidates := i.schemas
		if target.Schema != "" {
			candidates = []string{target.Schema}
		}
		found := false
		for _, namespace := range candidates {
			err := i.tx.QueryRowContext(i.ctx, `SELECT t.oid::bigint,
            t.oid<16384 AND n.nspname='pg_catalog' AND t.typtype='b' AND t.typinput<16384 AND t.typoutput<16384
            FROM pg_catalog.pg_type t JOIN pg_catalog.pg_namespace n ON n.oid=t.typnamespace
				WHERE t.oid=pg_catalog.to_regtype($1)`, sqlQuotedName(aiSQLName{namespace, target.Name})).Scan(&oid, &trusted)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			found = true
			break
		}
		i.parts = append(i.parts, fmt.Sprint("cast_type:", oid, ":", trusted))
		if !found || !trusted {
			i.unsupported("sql_type_untrusted")
		}
	}
	return nil
}

func sqlQuotedName(name aiSQLName) string {
	quote := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	if name.Schema != "" {
		return quote(name.Schema) + "." + quote(name.Name)
	}
	return quote(name.Name)
}

func (i *sqlCatalogInspector) relation(name aiSQLName, depth int, inherits, creating, temporary bool) error {
	var object SQLObjectFacts
	var rls, rules, subclass, trustedAM, allowed bool
	var options string
	var identity string
	resolved := name
	var tempNamespace int64
	if creating && temporary {
		var ownName sql.NullString
		if err := i.tx.QueryRowContext(i.ctx, `SELECT pg_catalog.pg_my_temp_schema()::bigint,
            (SELECT nspname::text FROM pg_catalog.pg_namespace WHERE oid=pg_catalog.pg_my_temp_schema())`).Scan(&tempNamespace, &ownName); err != nil {
			return err
		}
		if resolved.Schema != "" && resolved.Schema != "pg_temp" && resolved.Schema != ownName.String {
			return ErrConflict
		}
		resolved.Schema = "pg_temp"
	} else if resolved.Schema == "" {
		if creating {
			resolved.Schema = i.schema
		} else {
			for _, namespace := range i.schemas {
				var oid sql.NullInt64
				candidate := aiSQLName{namespace, name.Name}
				if err := i.tx.QueryRowContext(i.ctx, `SELECT pg_catalog.to_regclass($1)::bigint`, sqlQuotedName(candidate)).Scan(&oid); err != nil {
					return err
				}
				if oid.Valid {
					resolved = candidate
					break
				}
			}
		}
	}
	err := i.tx.QueryRowContext(i.ctx, `SELECT c.oid::bigint,n.nspname,c.relname,c.relkind::text,c.relowner::bigint,
        c.relrowsecurity,c.relhasrules,c.relhassubclass,
        COALESCE(a.oid<16384 AND a.amname='heap',false), pg_catalog.has_table_privilege(c.oid,'SELECT'), COALESCE(c.reloptions::text,''),
        pg_catalog.md5(ROW(c.relkind,c.relowner,c.relnamespace,c.relrowsecurity,c.relhasrules,c.relhassubclass,c.relam,c.reloptions)::text)
        FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
        LEFT JOIN pg_catalog.pg_am a ON a.oid=c.relam WHERE c.oid=pg_catalog.to_regclass($1)`, sqlQuotedName(resolved)).Scan(
		&object.OID, &object.Schema, &object.Name, &object.Kind, &object.Owner, &rls, &rules, &subclass, &trustedAM, &allowed, &options, &identity)
	if errors.Is(err, sql.ErrNoRows) && creating {
		var namespace int64
		kind := "new_relation"
		if temporary {
			namespace, kind = tempNamespace, "new_temporary_relation"
		} else {
			if err := i.tx.QueryRowContext(i.ctx, `SELECT pg_catalog.to_regnamespace($1)::bigint`, resolved.Schema).Scan(&namespace); err != nil {
				return err
			}
		}
		i.parts = append(i.parts, fmt.Sprint("new_relation:", namespace, ":", name))
		planned := SQLObjectFacts{Schema: resolved.Schema, Name: resolved.Name, Kind: kind, Owner: i.role}
		i.facts.Objects = append(i.facts.Objects, planned)
		i.bindings[name] = planned
		return nil
	}
	if err != nil {
		return err
	}
	i.resolved[name] = object.OID
	i.bindings[name] = object
	if i.seen[object.OID] {
		return nil
	}
	if sqlSecretRelation(object.Schema, object.Name) {
		return ErrSQLSecret
	}
	if i.strong && (subclass || (object.Kind != "r" && object.Kind != "v" && object.Kind != "m")) {
		// Cascading/inherited/index effects need their own complete target
		// manifest. A human click does not manufacture that execution guard.
		return ErrConflict
	}
	i.seen[object.OID] = true
	i.facts.Objects = append(i.facts.Objects, object)
	if i.locking && (object.Kind == "r" || object.Kind == "v" || object.Kind == "m") {
		// ACCESS SHARE is supported in READ ONLY and prevents replacement of the
		// checked relation/view. PostgreSQL also locks view relations recursively.
		mode := "ACCESS SHARE"
		if i.write {
			// Keep immediate uniqueness and its index identity valid while the
			// bounded DML runs, including against concurrent index maintenance.
			mode = "SHARE ROW EXCLUSIVE"
		}
		if i.strong {
			mode = "ACCESS EXCLUSIVE"
		}
		if _, err := i.tx.ExecContext(i.ctx, "LOCK TABLE "+sqlQuotedName(aiSQLName{object.Schema, object.Name})+" IN "+mode+" MODE"); err != nil {
			return err
		}
		var current int64
		var currentIdentity string
		if err := i.tx.QueryRowContext(i.ctx, `SELECT c.oid::bigint,
            pg_catalog.md5(ROW(c.relkind,c.relowner,c.relnamespace,c.relrowsecurity,c.relhasrules,c.relhassubclass,c.relam,c.reloptions)::text)
            FROM pg_catalog.pg_class c WHERE c.oid=pg_catalog.to_regclass($1)`, sqlQuotedName(resolved)).Scan(&current, &currentIdentity); err != nil {
			return err
		}
		if current != object.OID || currentIdentity != identity {
			return ErrConflict
		}
	}
	i.parts = append(i.parts, fmt.Sprint("relation:", object, ":", rls, ":", rules, ":", subclass, ":", trustedAM, ":", allowed, ":", options))
	if !allowed || rls || subclass || (object.Kind != "r" && object.Kind != "v" && object.Kind != "m") || ((object.Kind == "r" || object.Kind == "m") && !trustedAM) {
		i.unsupported("sql_relation_untrusted")
	}
	if depth > 0 && object.Kind == "r" && inherits {
		// A stored view is not rewritten at execution. Its base references
		// must already exclude future descendants in this initial capability.
		i.unsupported("sql_view_inheritance_unbound")
	}
	if err := i.columns(object); err != nil {
		return err
	}
	if object.Kind == "v" {
		if i.write || object.Owner != i.role {
			i.unsupported("sql_view_untrusted")
		}
		var definition string
		if err := i.tx.QueryRowContext(i.ctx, `SELECT pg_catalog.pg_get_viewdef($1::oid,false)`, object.OID).Scan(&definition); err != nil {
			return err
		}
		admission := ExecutionSQLAdmission(definition)
		if admission == "sql_secret_channel_required" {
			return ErrSQLSecret
		}
		if admission == "sql_resource_scope_unavailable" {
			return ErrSQLResourceScope
		}
		hash := sha256.Sum256([]byte(definition))
		i.parts = append(i.parts, fmt.Sprintf("view:%d:%x", object.OID, hash))
		plan, code := aiSQLPlanFor(definition, true)
		if code != "" {
			i.unsupported("sql_view_untrusted")
		}
		if err := i.plan(plan, depth+1); err != nil {
			return err
		}
		var unsafeDependency bool
		if err := i.tx.QueryRowContext(i.ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_depend d
            JOIN pg_catalog.pg_rewrite r ON r.oid=d.objid
            WHERE d.classid='pg_catalog.pg_rewrite'::pg_catalog.regclass AND r.ev_class=$1::oid
            AND ((d.refclassid='pg_catalog.pg_proc'::pg_catalog.regclass AND d.refobjid>=16384)
              OR (d.refclassid='pg_catalog.pg_type'::pg_catalog.regclass AND d.refobjid>=16384)))`, object.OID).Scan(&unsafeDependency); err != nil {
			return err
		}
		if unsafeDependency {
			i.unsupported("sql_view_untrusted")
		}
	} else if rules {
		i.unsupported("sql_rule_untrusted")
	}
	if i.write {
		var effects bool
		var effectsHash string
		if err := i.tx.QueryRowContext(i.ctx, `SELECT
            EXISTS(SELECT 1 FROM pg_catalog.pg_trigger WHERE tgrelid=$1::oid AND tgenabled<>'D')
            OR EXISTS(SELECT 1 FROM pg_catalog.pg_constraint WHERE conrelid=$1::oid AND contype NOT IN ('p','u','n')),
            pg_catalog.md5(COALESCE((SELECT pg_catalog.string_agg(t::text||p::text,',' ORDER BY t.oid)
                FROM pg_catalog.pg_trigger t JOIN pg_catalog.pg_proc p ON p.oid=t.tgfoid WHERE t.tgrelid=$1::oid),'')
                ||COALESCE((SELECT pg_catalog.string_agg(c::text,',' ORDER BY c.oid)
                FROM pg_catalog.pg_constraint c WHERE c.conrelid=$1::oid),''))`, object.OID).Scan(&effects, &effectsHash); err != nil {
			return err
		}
		i.parts = append(i.parts, fmt.Sprint("write_effects:", object.OID, ":", effects, ":", effectsHash))
		if effects {
			i.unsupported("sql_write_effect_unknown")
		}
	}
	return i.indexes(object)
}

func (i *sqlCatalogInspector) columns(object SQLObjectFacts) error {
	rows, err := i.tx.QueryContext(i.ctx, `SELECT a.attnum,a.attname,a.atttypid::bigint,a.atthasdef,a.attgenerated::text,a.attidentity::text,
        t.oid<16384 AND n.nspname='pg_catalog' AND t.typtype='b' AND t.typinput<16384 AND t.typoutput<16384 AND a.attcollation<16384,
        COALESCE((SELECT pg_catalog.md5(d.adbin::text) FROM pg_catalog.pg_attrdef d WHERE d.adrelid=a.attrelid AND d.adnum=a.attnum),'')
        FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_type t ON t.oid=a.atttypid
        JOIN pg_catalog.pg_namespace n ON n.oid=t.typnamespace
        WHERE a.attrelid=$1::oid AND a.attnum>0 AND NOT a.attisdropped ORDER BY a.attnum`, object.OID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var number int
		var name, generated, identity, defaultHash string
		var oid int64
		var defaults, trusted bool
		if err := rows.Scan(&number, &name, &oid, &defaults, &generated, &identity, &trusted, &defaultHash); err != nil {
			return err
		}
		i.parts = append(i.parts, fmt.Sprint("column:", object.OID, ":", number, ":", name, ":", oid, ":", defaults, ":", generated, ":", identity, ":", trusted, ":", defaultHash))
		if !trusted || (i.write && (defaults || generated != "" || identity != "")) {
			i.unsupported("sql_column_effect_unknown")
		}
	}
	return rows.Err()
}

func (i *sqlCatalogInspector) indexes(object SQLObjectFacts) error {
	rows, err := i.tx.QueryContext(i.ctx, `SELECT x.indexrelid::bigint, x.indclass::text, pg_catalog.md5(x::text||COALESCE(c.reloptions::text,'')),
        x.indexprs IS NULL AND x.indpred IS NULL AND a.oid<16384
        AND NOT EXISTS(SELECT 1 FROM pg_catalog.unnest(x.indclass::oid[]) k(oid)
            JOIN pg_catalog.pg_opclass o ON o.oid=k.oid JOIN pg_catalog.pg_namespace n ON n.oid=o.opcnamespace
            WHERE o.oid>=16384 OR n.nspname<>'pg_catalog')
        FROM pg_catalog.pg_index x JOIN pg_catalog.pg_class c ON c.oid=x.indexrelid
        JOIN pg_catalog.pg_am a ON a.oid=c.relam WHERE x.indrelid=$1::oid ORDER BY x.indexrelid`, object.OID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var oid int64
		var classes, definitionHash string
		var trusted bool
		if err := rows.Scan(&oid, &classes, &definitionHash, &trusted); err != nil {
			return err
		}
		i.parts = append(i.parts, fmt.Sprint("index:", object.OID, ":", oid, ":", classes, ":", trusted, ":", definitionHash))
		if !trusted {
			i.unsupported("sql_index_untrusted")
		}
	}
	return rows.Err()
}

func (i *sqlCatalogInspector) callable(name aiSQLName, operator bool) error {
	query := `SELECT p.oid::bigint,n.nspname,pg_catalog.md5(p::text),
        p.oid<16384 AND n.nspname='pg_catalog' AND l.lanname IN ('internal','c') AND NOT p.prosecdef AND pg_catalog.has_function_privilege(p.oid,'EXECUTE')
        FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
        JOIN pg_catalog.pg_language l ON l.oid=p.prolang
        WHERE p.proname=$1 AND (($2<>'' AND n.nspname=$2) OR ($2='' AND n.nspname=ANY($3::pg_catalog.text[]))) ORDER BY p.oid`
	if operator {
		query = `SELECT o.oid::bigint,n.nspname,pg_catalog.md5(o::text||p::text),
            o.oid<16384 AND p.oid<16384 AND n.nspname='pg_catalog' AND l.lanname IN ('internal','c') AND NOT p.prosecdef AND pg_catalog.has_function_privilege(p.oid,'EXECUTE')
            FROM pg_catalog.pg_operator o JOIN pg_catalog.pg_namespace n ON n.oid=o.oprnamespace
            JOIN pg_catalog.pg_proc p ON p.oid=o.oprcode JOIN pg_catalog.pg_language l ON l.oid=p.prolang
            WHERE o.oprname=$1 AND (($2<>'' AND n.nspname=$2) OR ($2='' AND n.nspname=ANY($3::pg_catalog.text[]))) ORDER BY o.oid`
	}
	rows, err := i.tx.QueryContext(i.ctx, query, name.Name, name.Schema, i.schemas)
	if err != nil {
		return err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		found = true
		var oid int64
		var namespace, sourceHash string
		var trusted bool
		if err := rows.Scan(&oid, &namespace, &sourceHash, &trusted); err != nil {
			return err
		}
		i.parts = append(i.parts, fmt.Sprint("callable:", operator, ":", name, ":", oid, ":", namespace, ":", sourceHash, ":", trusted))
		if !trusted {
			i.unsupported("sql_callable_untrusted")
		}
	}
	if !found {
		i.unsupported("sql_callable_unresolved")
	}
	return rows.Err()
}
