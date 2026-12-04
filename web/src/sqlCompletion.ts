import { tokenizeSQL as tokenize, type SQLToken as Token } from '@/sqlLexical'

export interface SQLTable {
  schema: string
  name: string
}

export interface SQLColumn {
  name: string
  type: string
}

export interface SQLSuggestion {
  label: string
  insertText: string
  detail: string
  kind: 'schema' | 'table' | 'column' | 'keyword'
}

const identifier = (token?: Token) => token?.kind === 'word' || token?.kind === 'quoted'
const keyword = (token: Token | undefined, words: string[]) => token?.kind === 'word'
  && words.includes(token.text.toUpperCase())

const clauses = [
  'WHERE', 'GROUP', 'ORDER', 'HAVING', 'LIMIT', 'OFFSET', 'UNION', 'EXCEPT',
  'INTERSECT', 'RETURNING', 'SET', 'VALUES', 'WINDOW', 'FOR', 'FETCH',
]
const aliasStops = [
  ...clauses, 'JOIN', 'LEFT', 'RIGHT', 'FULL', 'INNER', 'OUTER', 'CROSS',
  'NATURAL', 'ON', 'USING', 'TABLESAMPLE',
]
const sqlKeywords = [
  'SELECT', 'FROM', 'WHERE', 'JOIN', 'LEFT', 'RIGHT', 'FULL', 'INNER', 'OUTER', 'CROSS',
  'ON', 'USING', 'AS', 'AND', 'OR', 'NOT', 'NULL', 'IS', 'IN', 'EXISTS', 'BETWEEN',
  'LIKE', 'ILIKE', 'DISTINCT', 'GROUP', 'BY', 'HAVING', 'ORDER', 'ASC', 'DESC',
  'LIMIT', 'OFFSET', 'WITH', 'UNION', 'ALL', 'CASE', 'WHEN', 'THEN', 'ELSE', 'END',
  'INSERT', 'INTO', 'VALUES', 'UPDATE', 'SET', 'DELETE', 'RETURNING', 'CREATE', 'TABLE',
  'ALTER', 'DROP', 'BEGIN', 'COMMIT', 'ROLLBACK',
]

export async function completeSQL(
  sql: string,
  offset: number,
  catalog: { schemas: string[]; tables: SQLTable[]; engine?: string },
  loadColumns: (table: SQLTable) => Promise<SQLColumn[]>,
  cancelled: () => boolean = () => false,
) {
  const mysql = catalog.engine === 'mysql' || catalog.engine === 'mariadb'
  const delimiter = mysql ? '`' : '"'
  const quote = (name: string) => delimiter + name.split(delimiter).join(delimiter + delimiter) + delimiter
  const nameOf = (token: Token) => token.kind === 'quoted'
    ? token.text.slice(1, -1).split(delimiter + delimiter).join(delimiter)
    : mysql ? token.text : catalog.engine === 'oracle' ? token.text.toUpperCase() : token.text.toLowerCase()
  const tokens = tokenize(sql, catalog.engine)
  const empty = { start: offset, end: offset, suggestions: [] as SQLSuggestion[] }
  if (tokens.some((t) => t.kind === 'literal' && t.start < offset
    && (offset < t.end || (t.unfinished && offset === t.end)))) return empty
  const left = tokens.reduce((last, t, i) => t.text === ';' && t.depth === 0 && t.end <= offset ? i : last, -1)
  const right = tokens.findIndex((t) => t.text === ';' && t.depth === 0 && t.start >= offset)
  const statement = tokens.slice(left + 1, right < 0 ? undefined : right)
  const current = statement.find((t) => identifier(t) && t.start < offset && offset <= t.end)
  const start = current?.start ?? offset
  const end = current?.end ?? offset
  const before = statement.filter((t) => t.end <= start && t.kind !== 'literal')
  if (keyword(before[before.length - 1], ['AS'])) return empty
  const qualifiers: string[] = []
  let index = before.length - 1
  while (before[index]?.text === '.' && identifier(before[index - 1])) {
    qualifiers.unshift(nameOf(before[index - 1]!))
    index -= 2
  }
  const suggestions: SQLSuggestion[] = []
  const addTable = (table: SQLTable, qualified: boolean) => suggestions.push({
    label: qualified ? `${table.schema}.${table.name}` : table.name,
    insertText: qualified ? `${quote(table.schema)}.${quote(table.name)}` : quote(table.name),
    detail: `${table.schema}.${table.name}`,
    kind: 'table',
  })
  const sources: { table: SQLTable; alias: string }[] = []
  // CTE/subquery scope is intentionally not inferred. Catalog completion stays
  // available, but ambiguous sources never turn into guessed column candidates.
  const complex = statement.some((t) => keyword(t, ['WITH']) || (t.depth > 0 && keyword(t, ['SELECT', 'VALUES'])))
  let from = false
  if (!complex) {
    for (let i = 0; i < statement.length; i++) {
      const token = statement[i]!
      if (token.depth !== 0) continue
      if (keyword(token, clauses)) from = false
      const source = keyword(token, ['FROM', 'JOIN', 'UPDATE', 'INTO']) || (from && token.text === ',')
      if (!source) continue
      from = true
      let position = i + 1
      if (keyword(statement[position], ['ONLY'])) position++
      const first = statement[position]
      if (!identifier(first)) continue
      const names = [nameOf(first!)]
      position++
      if (statement[position]?.text === '.' && identifier(statement[position + 1])) {
        names.push(nameOf(statement[position + 1]!))
        position += 2
      }
      if (statement[position]?.text === '(') continue
      const matches = catalog.tables.filter((table) => names.length === 2
        ? table.schema === names[0] && table.name === names[1]
        : table.name === names[0])
      if (matches.length !== 1) continue
      if (keyword(statement[position], ['AS'])) position++
      const aliasToken = identifier(statement[position]) && !keyword(statement[position], aliasStops)
        ? statement[position] : undefined
      if (aliasToken && aliasToken.start < offset && offset <= aliasToken.end) return empty
      const alias = aliasToken ? nameOf(aliasToken) : matches[0]!.name
      sources.push({ table: matches[0]!, alias })
    }
  }
  const relationContext = keyword(before[index], ['FROM', 'JOIN', 'UPDATE', 'INTO'])
  const bindings = qualifiers.length
    ? sources.filter(({ table, alias }) => qualifiers.length === 1
      ? alias === qualifiers[0] : table.schema === qualifiers[0] && table.name === qualifiers[1])
    : sources
  if (!bindings.length || relationContext) {
    if (!qualifiers.length) {
      for (const schema of catalog.schemas) suggestions.push({
        label: schema,
        insertText: quote(schema),
        detail: 'schema',
        kind: 'schema',
      })
      for (const table of catalog.tables) addTable(table, true)
    } else if (qualifiers.length === 1 && catalog.schemas.includes(qualifiers[0]!)) {
      for (const table of catalog.tables.filter((t) => t.schema === qualifiers[0])) addTable(table, false)
    }
  }
  if (!relationContext) {
    for (const binding of bindings.slice(0, 8)) {
      if (cancelled()) return empty
      const columns = await loadColumns(binding.table)
      for (const column of columns) suggestions.push({
        label: column.name,
        insertText: !qualifiers.length && bindings.length > 1
          ? `${quote(binding.alias)}.${quote(column.name)}` : quote(column.name),
        detail: `${binding.alias} · ${binding.table.schema}.${binding.table.name} · ${column.type}`,
        kind: 'column',
      })
    }
  }
  if (!qualifiers.length && current?.kind !== 'quoted') {
    const prefix = sql.slice(start, offset)
    const keywords = mysql ? sqlKeywords.filter((word) => !['ILIKE', 'RETURNING', 'FULL'].includes(word))
      : catalog.engine === 'oracle' ? sqlKeywords.filter((word) => !['ILIKE', 'LIMIT'].includes(word)) : sqlKeywords
    for (const word of keywords) suggestions.push({
      label: word,
      insertText: !prefix || prefix === prefix.toUpperCase() ? word
        : prefix === prefix.toLowerCase() ? word.toLowerCase()
          : word.toLowerCase().startsWith(prefix.toLowerCase())
            ? prefix + word.slice(prefix.length).toLowerCase() : word,
      detail: 'SQL',
      kind: 'keyword',
    })
  }
  return cancelled() ? empty : { start, end, suggestions }
}
