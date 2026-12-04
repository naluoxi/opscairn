// Widths are CSS pixels. Cap the influence of a single unusually large value
// in a wide result while leaving a one-column text plan room to breathe.
export function resultWidths(
  columns: string[],
  comments: string[] | undefined,
  rows: (string | null)[][],
  available: number,
  measure: (text: string) => number,
): number[] {
  const count = columns.length
  const cap = count === 1 ? Math.min(1060, Math.max(560, available - 44))
    : count <= 4 ? Math.min(520, available * 0.65)
    : Math.min(256, Math.max(144, available / Math.min(count, 7) * 1.4))
  return columns.map((name, i) => {
    const widths = rows.map(row => measure((row[i] ?? 'NULL').slice(0, 256)))
    widths.sort((a, b) => a - b)
    const max = widths[widths.length - 1] ?? 0
    const typical = widths[Math.floor((widths.length - 1) * 0.9)] ?? 0
    const value = count > 4 ? Math.min(max, typical + 48) : max
    const desired = 28 + Math.max(measure(name.slice(0, 256)), measure((comments?.[i] ?? '').slice(0, 256)), value)
    return Math.round(Math.max(58, Math.min(cap, desired)))
  })
}
