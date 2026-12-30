const minute = 60_000
const kib = 1024
const mib = 1024 * kib

export const demoStartedAt = Date.now()
export const dashboardBucketWidth = 5 * minute
export const lastStagingSample = demoStartedAt - 120 * minute

const anchor = Math.floor(demoStartedAt / dashboardBucketWidth) * dashboardBucketWidth

type Interval = { start: number; end: number }
type Transfer = Interval & { rate: number }
type Direction = { idle: number; transfers: Transfer[] }
type Profile = { sent: Direction; received: Direction }

function transfer(minutesAgo: number, duration: number, mibPerSecond: number): Transfer {
  const start = anchor - minutesAgo * minute
  return { start, end: start + duration * minute, rate: mibPerSecond * mib }
}

function imagePull(minutesAgo: number): Transfer[] {
  return [
    transfer(minutesAgo, 0.9, 11),
    transfer(minutesAgo - 1.35, 1.1, 30),
    transfer(minutesAgo - 3.05, 1.45, 18),
    transfer(minutesAgo - 4.85, 1.2, 25),
  ]
}

const profiles: Record<string, Profile> = {
  '1': {
    sent: { idle: 16 * kib, transfers: [transfer(1085, 15, 2.4), transfer(155, 14, 1.6)] },
    received: { idle: 38 * kib, transfers: [transfer(1240, 9, 4.5), transfer(605, 2, 17), transfer(292, 1.5, 14)] },
  },
  '2': {
    sent: { idle: 24 * kib, transfers: [transfer(1080, 30, 3.4), transfer(460, 17, 3.2)] },
    received: { idle: 13 * kib, transfers: [transfer(675, 23, 4.1), transfer(275, 12, 2.8)] },
  },
  '3': {
    sent: { idle: 29 * kib, transfers: [
      transfer(945, 11, 3.8), transfer(258, 19, 5),
      // A report upload negotiates, transfers the file, then retries the final chunk.
      transfer(36, 0.75, 2.4), transfer(35.25, 8.5, 7.6), transfer(26, 2.25, 5.8),
    ] },
    received: { idle: 58 * kib, transfers: [
      transfer(847, 13, 6), ...imagePull(484),
      transfer(52, 1.25, 27), ...imagePull(16),
    ] },
  },
  '4': {
    sent: { idle: 45 * kib, transfers: [transfer(876, 21, 3), transfer(418, 38, 4.5), transfer(110, 8, 3.5)] },
    received: { idle: 30 * kib, transfers: [transfer(944, 28, 4.1), transfer(205, 24, 4.8)] },
  },
  '5': {
    sent: { idle: 9 * kib, transfers: [transfer(1000, 4, 1.9)] },
    received: { idle: 17 * kib, transfers: [transfer(1190, 8, 3.2), transfer(337, 6, 5.3)] },
  },
}

const collectorGap = { start: anchor - 780 * minute, end: anchor - 750 * minute }
const reportGap = { start: anchor - 22 * minute, end: anchor - 19 * minute }
const storageGap = { start: demoStartedAt - 40 * minute, end: demoStartedAt - 32 * minute }
const transferWaves = [{ seconds: 7, fraction: 0.075 }, { seconds: 2.9, fraction: 0.035 }]

function gaps(hostID: string) {
  if (hostID === '3') return [collectorGap, reportGap]
  if (hostID === '4') return [collectorGap, storageGap]
  return [collectorGap]
}

function rateAt(direction: Direction, at: number, phase: number) {
  const seconds = (at - anchor) / 1000
  const idle = direction.idle * (1 + 0.22 * Math.sin(seconds / 53 + phase) + 0.07 * Math.sin(seconds / 17))
  const active = direction.transfers.reduce((rate, item) => {
    if (at < item.start || at >= item.end) return rate
    const elapsed = (at - item.start) / 1000
    const variation = transferWaves.reduce((sum, wave) => sum + wave.fraction * Math.sin(elapsed / wave.seconds), 0)
    return rate + item.rate * (1 + variation)
  }, 0)
  return Math.round(idle + active)
}

function counterAt(direction: Direction, at: number, phase: number) {
  const seconds = (at - anchor) / 1000
  const idle = direction.idle * (seconds - 0.22 * 53 * Math.cos(seconds / 53 + phase) - 0.07 * 17 * Math.cos(seconds / 17))
  const transferred = direction.transfers.reduce((bytes, item) => {
    const elapsed = Math.max(0, Math.min(at, item.end) - item.start) / 1000
    const variation = transferWaves.reduce((sum, wave) =>
      sum + wave.fraction * wave.seconds * (1 - Math.cos(elapsed / wave.seconds)), 0)
    return bytes + item.rate * (elapsed + variation)
  }, 0)
  return Math.round(idle + transferred)
}

export function demoNetworkRates(hostID: string, at: number) {
  const profile = profiles[hostID]
  if (!profile || (hostID === '5' && at > lastStagingSample) || gaps(hostID).some(gap => at >= gap.start && at < gap.end)) return
  return { send_rate: rateAt(profile.sent, at, Number(hostID)), recv_rate: rateAt(profile.received, at, Number(hostID)) }
}

export function demoNetworkCounters(hostID: string, at: number, uptimeSeconds: number) {
  const profile = profiles[hostID]
  if (!profile) return
  const boot = demoStartedAt - uptimeSeconds * 1000
  const phase = Number(hostID)
  return {
    bytes_sent: String(counterAt(profile.sent, at, phase) - counterAt(profile.sent, boot, phase)),
    bytes_recv: String(counterAt(profile.received, at, phase) - counterAt(profile.received, boot, phase)),
  }
}

export function demoNetworkInterval(hostID: string, start: number, end: number) {
  const profile = profiles[hostID]
  const until = hostID === '5' ? Math.min(end, lastStagingSample) : end
  if (!profile || until <= start) return

  let cursor = start
  const observed: Interval[] = []
  for (const gap of gaps(hostID)) {
    if (gap.end <= cursor || gap.start >= until) continue
    if (cursor < gap.start) observed.push({ start: cursor, end: gap.start })
    cursor = gap.end
  }
  if (cursor < until) observed.push({ start: cursor, end: until })
  if (!observed.length) return

  const phase = Number(hostID)
  let duration = 0
  let sent = 0
  let received = 0
  // Read byte differences from the same counters at every resolution.
  for (const interval of observed) {
    duration += interval.end - interval.start
    sent += counterAt(profile.sent, interval.end, phase) - counterAt(profile.sent, interval.start, phase)
    received += counterAt(profile.received, interval.end, phase) - counterAt(profile.received, interval.start, phase)
  }
  return { duration, sent, received, start: observed[0].start, complete: duration === end - start }
}

// Sample the same counters as the mean. Aggregate simultaneous observations
// before taking the peak, including for the multi-host dashboard.
export function demoNetworkExtrema(ids: string[], start: number, end: number) {
  const minimum = { net_uplink_send: Infinity, net_uplink_recv: Infinity }
  const maximum = { net_uplink_send: 0, net_uplink_recv: 0 }
  let samples = 0
  for (let at = start; at < end; at += 3000) {
    let send = 0
    let recv = 0
    let observed = false
    for (const id of ids) {
      const part = demoNetworkInterval(id, at, Math.min(end, at + 3000))
      if (!part) continue
      observed = true
      send += 1000 * part.sent / part.duration
      recv += 1000 * part.received / part.duration
    }
    if (!observed) continue
    samples++
    minimum.net_uplink_send = Math.min(minimum.net_uplink_send, send)
    minimum.net_uplink_recv = Math.min(minimum.net_uplink_recv, recv)
    maximum.net_uplink_send = Math.max(maximum.net_uplink_send, send)
    maximum.net_uplink_recv = Math.max(maximum.net_uplink_recv, recv)
  }
  return { minimum, maximum, samples }
}
