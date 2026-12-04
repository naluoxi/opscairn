package dbworkspace

func oracleMetadata(kind, schema, table string) (query string, args []any) {
	switch kind {
	case "schemas":
		query = `SELECT * FROM (SELECT DISTINCT OWNER AS "name" FROM SYS.ALL_OBJECTS
            WHERE OBJECT_TYPE IN ('TABLE','VIEW') AND OWNER NOT IN ('SYS','SYSTEM') ORDER BY OWNER) WHERE ROWNUM<=501`
	case "tables":
		owner := ""
		if schema != "" {
			owner = " AND OWNER=:1"
			args = []any{schema}
		}
		query = `SELECT * FROM (SELECT OWNER AS "schema",OBJECT_NAME AS "name",
            CASE OBJECT_TYPE WHEN 'TABLE' THEN 'BASE TABLE' ELSE 'VIEW' END AS "type"
            FROM SYS.ALL_OBJECTS WHERE OBJECT_TYPE IN ('TABLE','VIEW') AND OWNER NOT IN ('SYS','SYSTEM')` + owner + `
            ORDER BY OWNER,OBJECT_NAME) WHERE ROWNUM<=501`
	case "columns":
		query = `SELECT c.COLUMN_NAME AS "name",c.DATA_TYPE AS "type",CASE c.NULLABLE WHEN 'Y' THEN 'YES' ELSE 'NO' END AS "nullable",
            c.DATA_DEFAULT AS "default",m.COMMENTS AS "comment"
            FROM SYS.ALL_TAB_COLUMNS c LEFT JOIN SYS.ALL_COL_COMMENTS m
            ON m.OWNER=c.OWNER AND m.TABLE_NAME=c.TABLE_NAME AND m.COLUMN_NAME=c.COLUMN_NAME
            WHERE c.OWNER=:1 AND c.TABLE_NAME=:2 ORDER BY c.COLUMN_ID`
		args = []any{schema, table}
	case "indexes":
		query = `SELECT i.INDEX_NAME AS "name",i.UNIQUENESS||' '||i.INDEX_TYPE||' ('||
            LISTAGG(c.COLUMN_NAME,', ') WITHIN GROUP (ORDER BY c.COLUMN_POSITION)||')' AS "definition"
            FROM SYS.ALL_INDEXES i JOIN SYS.ALL_IND_COLUMNS c ON c.INDEX_OWNER=i.OWNER AND c.INDEX_NAME=i.INDEX_NAME
            WHERE i.TABLE_OWNER=:1 AND i.TABLE_NAME=:2 GROUP BY i.INDEX_NAME,i.UNIQUENESS,i.INDEX_TYPE ORDER BY i.INDEX_NAME`
		args = []any{schema, table}
	}
	return query, args
}
