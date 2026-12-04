// Match PostgreSQL CSV semantics: unquoted empty fields are NULL, while an
// empty string is quoted. Keep every non-null value as text, without coercion.
export function serializeCSV(columns: string[], rows: (string | null)[][]): string {
  const field = (value: string | null) => value === null
    ? ''
    : `"${value.replace(/"/g, '""')}"`
  return [columns, ...rows]
    .map((row) => row.map(field).join(','))
    .join('\r\n') + '\r\n'
}

// Quoting CSV does not stop spreadsheet formula evaluation. Detect common
// prefixes for an explicit warning; never rewrite the original field value.
export function hasCSVFormula(columns: string[], rows: (string | null)[][]): boolean {
  const formula = (value: string | null) => value !== null
    && /^(?:[\t\r\n]|\s*[=+\-@])/u.test(value)
  return columns.some(formula) || rows.some((row) => row.some(formula))
}
