export function clamp(value: number, min: number, max: number) {
  return Math.max(min, Math.min(max, value))
}

export function drawerShadow(progress: number) {
  const t = clamp(progress / 0.2, 0, 1)
  return t * t * (3 - 2 * t)
}

export function dragPosition(position: number, width: number) {
  const edge = clamp(position, 0, width)
  const over = position - edge
  const cap = 24
  return edge + Math.sign(over) * cap * (1 - 1 / (1 + Math.abs(over) * 0.42 / cap))
}

type MotionSample = { x: number; v: number }

function springAt(offset: number, velocity: number, omega: number, time: number): MotionSample {
  const k = velocity + omega * offset
  const decay = Math.exp(-omega * time)
  return {
    x: (offset + k * time) * decay,
    v: (velocity - omega * k * time) * decay,
  }
}

function edgeSpringAt(offset: number, velocity: number, time: number): MotionSample {
  const scale = 0.54
  const transition = 22
  const phase = time / 24
  const fade = Math.exp(-phase)
  // Add 30 ms to the spring's clock while preserving its contact velocity and peak travel.
  const stretch = time - 30 * (1 - (1 + phase) * fade)
  const warp = scale * stretch - (1 - scale) * transition * Math.expm1(-stretch / transition)
  const rate = (scale + (1 - scale) * Math.exp(-stretch / transition)) * (1 - 1.25 * phase * fade)
  const sample = springAt(offset, velocity, 0.043, warp)
  return { x: sample.x, v: sample.v * rate }
}

export function releaseMotion(from: number, end: number, speed: number, ballistic: boolean) {
  const offset = from - end
  const velocity = clamp(speed, -2.35, 2.35)
  const direction = Math.sign(end - from)
  const distance = Math.abs(offset)
  const outward = end === 0 ? -1 : 1
  if (offset * outward > 0 || (offset === 0 && velocity * outward > 0)) {
    return (time: number): MotionSample => {
      const sample = edgeSpringAt(offset, velocity, time)
      return { x: end + sample.x, v: sample.v }
    }
  }

  // Friction hands off to the edge spring only if the drawer reaches the anchor with speed left.
  const tau = 110
  const toward = direction * velocity
  const impact = ballistic && direction === outward && toward > 0 ? toward - distance / tau : 0
  if (impact > 0.07) {
    const hit = -tau * Math.log1p(-distance / (toward * tau))
    const impactVelocity = direction * impact
    return (time: number): MotionSample => {
      if (time >= hit) {
        const sample = edgeSpringAt(0, impactVelocity, time - hit)
        return { x: end + sample.x, v: sample.v }
      }
      return {
        x: from - velocity * tau * Math.expm1(-time / tau),
        v: velocity * Math.exp(-time / tau),
      }
    }
  }

  const omega = 0.019 + 0.004 * clamp(toward, 0, 1)
  const approachSpeed = toward > omega * distance ? direction * omega * distance : velocity
  return (time: number): MotionSample => {
    const sample = springAt(offset, approachSpeed, omega, time)
    return { x: end + sample.x, v: sample.v }
  }
}

export function motionSettled({ x, v }: MotionSample, end: number) {
  return Math.abs(x - end) < 0.45 && Math.abs(v) < 0.014
}

type PositionSample = { x: number; at: number }

export function releaseVelocity(samples: readonly PositionSample[], at: number) {
  const latest = samples[samples.length - 1]
  if (!latest || at < latest.at || at - latest.at > 85) return 0
  const first = samples.find(sample => latest.at - sample.at <= 90 && latest.at - sample.at >= 12)
  return first ? (latest.x - first.x) / (latest.at - first.at) : 0
}
