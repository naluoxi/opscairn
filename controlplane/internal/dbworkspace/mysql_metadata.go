package dbworkspace

func mysqlMetadata(kind, schema, table string) (query string, args []any) {
	switch kind {
	case "schemas":
		query = `SELECT SCHEMA_NAME AS name FROM information_schema.SCHEMATA
            WHERE SCHEMA_NAME NOT IN ('information_schema','performance_schema','mysql','sys')
            ORDER BY SCHEMA_NAME LIMIT 501`
	case "tables":
		query = `SELECT TABLE_SCHEMA AS 'schema',TABLE_NAME AS name,TABLE_TYPE AS type
            FROM information_schema.TABLES
            WHERE TABLE_SCHEMA NOT IN ('information_schema','performance_schema','mysql','sys')
            ORDER BY TABLE_SCHEMA,TABLE_NAME LIMIT 501`
	case "columns":
		query = `SELECT COLUMN_NAME AS name,COLUMN_TYPE AS type,IS_NULLABLE AS nullable,
            COLUMN_DEFAULT AS 'default',COLUMN_COMMENT AS comment FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA=? AND TABLE_NAME=? ORDER BY ORDINAL_POSITION`
		args = []any{schema, table}
	case "indexes":
		query = `SELECT INDEX_NAME AS name,
            CONCAT(IF(MIN(NON_UNIQUE)=0,'UNIQUE ','index '),MIN(INDEX_TYPE),' (',
            GROUP_CONCAT(CONCAT(COLUMN_NAME,
            IF(SUB_PART IS NULL,'',CONCAT('(',SUB_PART,')'))) ORDER BY SEQ_IN_INDEX SEPARATOR ', '),')') AS definition
            FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=? AND TABLE_NAME=?
            GROUP BY INDEX_NAME ORDER BY INDEX_NAME`
		args = []any{schema, table}
	}
	return query, args
}
