import stringWidth from 'string-width'

function field(value: string | null) {
  if (value === null) return 'NULL'
  // Keep one logical record per line, including literal markers and control characters.
  if (value === '' || value === 'NULL' || value.endsWith(' ') || /["\\|\u0000-\u001f\u007f-\u009f\u2028-\u202e\u2066-\u2069]/u.test(value)) {
    return JSON.stringify(value).replace(/[\u007f-\u009f\u2028-\u202e\u2066-\u2069]/gu,
      char => '\\u' + char.charCodeAt(0).toString(16).padStart(4, '0'))
  }
  return value
}

function cell(value: string | null) {
  const text = field(value)
  return { text, width: /^[\x20-\x7e]*$/.test(text) ? text.length : stringWidth(text) }
}

export function formatResultText(columns: string[], rows: (string | null)[][]): string {
  if (!columns.length) return ''
  const header = columns.map(cell)
  const records = rows.map(row => row.map(cell))
  const widths = header.map(c => c.width)
  for (const row of records) {
    row.forEach((c, i) => { widths[i] = Math.max(widths[i], c.width) })
  }

  // A single 64 KiB cell could otherwise add tens of MiB of spaces to a page.
  // Use the CLI record layout if rectangular padding alone exceeds 1 MiB.
  const last = columns.length - 1
  let padding = 0
  for (const row of records) {
    for (let i = 0; i < last; i++) padding += widths[i] - row[i].width
  }
  if (padding > 1024 * 1024) {
    return records.map((row, i) => [
      `-[ ${i + 1} ]-`,
      ...row.map((c, j) => header[j].text + ' | ' + c.text),
    ].join('\n')).join('\n\n')
  }

  const line = (row: typeof header) => row.map((c, i) =>
    i === last ? c.text : c.text + ' '.repeat(widths[i] - c.width),
  ).join(' | ')
  return [line(header), widths.map(w => '-'.repeat(w)).join('-+-'), ...records.map(line)].join('\n')
}
