// Use calendar days so a daylight saving change cannot shift local midnight.
export function grantDate(days: number, today = new Date()) {
  return new Date(today.getFullYear(), today.getMonth(), today.getDate() + days)
}

export function validExpiry(value: Date, limit: string, after?: string) {
  const time = value?.getTime()
  return time > Date.now() && time <= Date.parse(limit) && (!after || time > Date.parse(after))
}

export function expiryOptions(limit: string, after?: string) {
  const today = new Date()
  // The server supplies the calendar-year limit, including its leap-day clamp.
  const end = grantDate(0, new Date(limit))
  return [30, 90, 180, 0].map(days => {
    const date = days ? grantDate(days, today) : end
    return { days, date, disabled: !validExpiry(date, limit, after) }
  })
}
