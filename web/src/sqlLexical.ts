export interface SQLToken {
  text: string
  start: number
  end: number
  depth: number
  kind: 'word' | 'quoted' | 'other' | 'literal'
  unfinished?: boolean
}

// Shared lexical boundaries for completion and conservative formatting checks.
// This is not a SQL syntax validator.
export function tokenizeSQL(sql: string, engine = 'postgres'): SQLToken[] {
  const tokens: SQLToken[] = []
  const mysql = engine === 'mysql' || engine === 'mariadb'
  let depth = 0
  for (let i = 0; i < sql.length;) {
    if (/\s/u.test(sql[i]!)) {
      i++
      continue
    }
    const start = i
    const oracleQuote = engine === 'oracle' ? sql.slice(i).match(/^(?:nq|q)'(.)/isu) : null
    let kind: SQLToken['kind'] = 'other'
    let unfinished = false
    if ((sql.startsWith('--', i) && (!mysql || /[\s\x00-\x1f]/u.test(sql[i + 2] ?? '\n')))
      || (mysql && sql[i] === '#')) {
      i = sql.indexOf('\n', i) < 0 ? sql.length : sql.indexOf('\n', i)
      kind = 'literal'
      unfinished = true
    } else if (sql.startsWith('/*', i)) {
      i += 2
      let nesting = 1
      while (i < sql.length && nesting) {
        if (engine === 'postgres' && sql.startsWith('/*', i)) {
          nesting++
          i += 2
        } else if (sql.startsWith('*/', i)) {
          nesting--
          i += 2
        } else {
          i++
        }
      }
      kind = 'literal'
      unfinished = nesting > 0
    } else if (oracleQuote) {
      const open = oracleQuote[1]!
      const close = ({ '[': ']', '{': '}', '(': ')', '<': '>' } as Record<string, string>)[open] ?? open
      const end = sql.indexOf(close + "'", i + oracleQuote[0].length)
      i = end < 0 ? sql.length : end + 2
      kind = 'literal'
      unfinished = end < 0
    } else if (sql[i] === "'" || sql[i] === '"' || (mysql && sql[i] === '`')) {
      const delimiter = sql[i++]!
      kind = delimiter === '`' || (!mysql && delimiter === '"') ? 'quoted' : 'literal'
      const escapes = mysql && delimiter !== '`' || engine === 'postgres' && delimiter === "'" && /e/i.test(sql[start - 1] ?? '')
        && (start < 2 || !/[\p{L}\p{N}_$]/u.test(sql[start - 2]!))
      let closed = false
      while (i < sql.length) {
        if (sql[i] === delimiter) {
          i++
          if (sql[i] !== delimiter) {
            closed = true
            break
          }
        } else if (escapes && sql[i] === '\\') {
          i++
        }
        i++
      }
      unfinished = !closed
    } else if (engine === 'postgres' && sql[i] === '$' && /^\$(?:[a-z_][\w$]*?)?\$/i.test(sql.slice(i))) {
      const delimiter = sql.slice(i).match(/^\$(?:[a-z_][\w$]*?)?\$/i)![0]
      const end = sql.indexOf(delimiter, i + delimiter.length)
      i = end < 0 ? sql.length : end + delimiter.length
      kind = 'literal'
      unfinished = end < 0
    } else if (/[\p{L}_]/u.test(sql[i]!)) {
      while (i < sql.length && /[\p{L}\p{N}_$]/u.test(sql[i]!)) i++
      kind = 'word'
    } else i++
    if (sql[start] === ')') depth = Math.max(0, depth - 1)
    tokens.push({ text: sql.slice(start, i), start, end: i, depth, kind, unfinished })
    if (sql[start] === '(') depth++
  }
  return tokens
}
