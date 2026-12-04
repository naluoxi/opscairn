import type { DatabaseEngine, SQLResult } from '@/apis/databases'

function quoteName(name: string, mysql: boolean) {
  const delimiter = mysql ? '`' : '"'
  return delimiter + name.split(delimiter).join(delimiter + delimiter) + delimiter
}

function hex(bytes: Uint8Array) {
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')
}

function literal(engine: DatabaseEngine, dataType: string, value: string | null): string | undefined {
  const type = dataType.toLowerCase().replace(/ unsigned$/, '')
  const mysql = engine === 'mysql' || engine === 'mariadb'
  if (value === null) return 'NULL'
  if (/^(smallint|int|integer|bigint|tinyint|mediumint|int[248]|number|decimal|numeric|float[48]?|double( precision)?|real|binary_float|binary_double)$/.test(type)) {
    if (/^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:e[+-]?\d+)?$/i.test(value)) return value
    return undefined
  }
  if (type === 'boolean' || type === 'bool') {
    if (/^(t|true|1)$/i.test(value)) return 'TRUE'
    if (/^(f|false|0)$/i.test(value)) return 'FALSE'
    return undefined
  }
  if (engine === 'postgres' && type === 'bytea') {
    if (/^\\x(?:[\da-f]{2})*$/i.test(value)) return `decode('${value.slice(2)}','hex')`
    return undefined
  }
  if ((mysql || engine === 'oracle') && /^(binary|varbinary|(?:tiny|medium|long)?blob|raw|long raw)$/.test(type)) {
    if (!value.startsWith('base64:')) return undefined
    try {
      const bytes = Uint8Array.from(atob(value.slice(7)), (c) => c.charCodeAt(0))
      if (engine === 'oracle') return bytes.length && bytes.length <= 2000 ? `HEXTORAW('${hex(bytes)}')` : undefined
      return `X'${hex(bytes)}'`
    } catch {
      return undefined
    }
  }
  if (engine === 'oracle' && type === 'date') {
    if (/^\d{4}-\d\d-\d\d$/.test(value)) return `DATE '${value}'`
    if (/^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.0+)?$/.test(value)) {
      return `TO_DATE('${value.slice(0, 19)}','YYYY-MM-DD HH24:MI:SS')`
    }
    return undefined
  }
  if (engine === 'oracle' && type === 'timestamp') {
    return /^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)?$/.test(value) ? `TIMESTAMP '${value}'` : undefined
  }
  const textType = /^(char|nchar|bpchar|varchar|nvarchar|varchar2|nvarchar2|character( varying)?|(?:tiny|medium|long)?text|clob|nclob|uuid|jsonb?|enum|set|name)$/.test(type)
  if (!textType) {
    if (engine === 'oracle') return undefined
    if (type === 'date' && /^\d{4}-\d\d-\d\d$/.test(value)) return `'${value}'`
    if (/^(time|timetz)( (with|without) time zone)?$/.test(type) &&
        /^-?\d{2,3}:\d\d:\d\d(?:\.\d+)?(?:[+-]\d\d(?::?\d\d)?)?$/.test(value)) return `'${value}'`
    if (/^(timestamp|timestamptz|datetime)( (with|without) time zone)?$/.test(type) &&
        /^\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d(?::?\d\d)?)?$/.test(value)) return `'${value}'`
    return undefined
  }
  const quoted = value.replace(/'/g, "''")
  if (mysql && /[\\\x00-\x1f\x7f]/.test(value)) return `CONVERT(X'${hex(new TextEncoder().encode(value))}' USING utf8mb4)`
  if (value.includes('\0')) return undefined
  if (engine === 'postgres' && value.includes('\\')) return `E'${quoted.split('\\').join('\\\\')}'`
  if (engine === 'oracle' && (new TextEncoder().encode(value).length > 4000 || value === '')) return undefined
  return `'${quoted}'`
}

// Work exclusively from one returned result and its verified column origins.
// Row values remain strings to preserve decimals and integers beyond 2^53.
export function serializeInsertSQL(engine: DatabaseEngine, result: SQLResult): string | undefined {
  const target = result.insert_target
  if (!target || result.truncated || result.error_message || !result.rows.length ||
      !target.schema || !target.table || target.columns.length !== result.columns.length || !target.columns.length) return undefined
  const mysql = engine === 'mysql' || engine === 'mariadb'
  const names = target.columns.map((column) => quoteName(column.name, mysql)).join(', ')
  const prefix = `INSERT INTO ${quoteName(target.schema, mysql)}.${quoteName(target.table, mysql)} (${names}) VALUES`
  const lines: string[] = []
  for (const row of result.rows) {
    if (row.length !== target.columns.length) return undefined
    const values = row.map((value, i) => literal(engine, target.columns[i].type, value))
    if (values.some((value) => value === undefined)) return undefined
    lines.push(`${prefix} (${values.join(', ')});`)
  }
  return lines.join('\n') + '\n'
}
