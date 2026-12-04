export function selectResultRow(
  selected: Set<number>, row: number, anchor: number, range: boolean, toggle: boolean,
) {
  const next = toggle ? new Set(selected) : new Set<number>()
  if (range && anchor >= 0) {
    for (let index = Math.min(anchor, row); index <= Math.max(anchor, row); index++) next.add(index)
  } else if (toggle && next.has(row)) {
    next.delete(row)
  } else {
    next.add(row)
  }
  return next
}

export function copyResultRows(columns: string[], rows: (string | null)[][], headers: boolean) {
  const field = (value: string | null) => {
    if (value === null) return '\\N'
    if (value === '' || value === '\\N' || /["\t\r\n]/.test(value)) return '"' + value.replace(/"/g, '""') + '"'
    return value
  }
  return (headers ? [columns, ...rows] : rows).map(row => row.map(field).join('\t')).join('\r\n')
}
