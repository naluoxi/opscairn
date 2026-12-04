import { formatDialect, postgresql, mysql, mariadb, plsql } from 'sql-formatter'
import { tokenizeSQL } from '@/sqlLexical'

export function formatSQLText(sql: string, options = { tabSize: 2, insertSpaces: true }, engine = 'postgres'): string {
  const tokens = tokenizeSQL(sql, engine)
  if (tokens.some((t) => t.unfinished && !t.text.startsWith('--') && !t.text.startsWith('#')))
    throw new Error('Incomplete SQL token')
  const formatted = formatDialect(sql, {
    dialect: engine === 'mysql' ? mysql : engine === 'mariadb' ? mariadb : engine === 'oracle' ? plsql : postgresql,
    tabWidth: options.tabSize,
    useTabs: !options.insertSpaces,
    keywordCase: 'preserve',
    linesBetweenQueries: 1,
  })
  const output = tokenizeSQL(formatted, engine)
  if (tokens.length !== output.length || tokens.some((t, i) => t.text !== output[i]?.text))
    throw new Error('Formatting would change SQL tokens')
  return formatted
}
