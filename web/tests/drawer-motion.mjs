import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { dragPosition, drawerShadow, motionSettled, releaseMotion, releaseVelocity } =
    await server.ssrLoadModule('/src/utils/drawerMotion.ts')
  const width = 320
  const near = (actual, expected, tolerance) =>
    assert.ok(Math.abs(actual - expected) < tolerance, `${actual} differs from ${expected}`)

  assert.equal(dragPosition(145, width), 145)
  near(-dragPosition(-30, width), dragPosition(width + 30, width) - width, 1e-9)
  assert.ok(dragPosition(-1e6, width) > -24)
  assert.equal(drawerShadow(0), 0)
  assert.ok(drawerShadow(0.01) < 0.01)
  near(drawerShadow(0.1), 0.5, 1e-9)
  assert.equal(drawerShadow(0.2), 1)

  const positions = [{ x: 53, at: 0 }, { x: 77, at: 20 }, { x: 83, at: 30 }]
  assert.equal(releaseVelocity(positions, 50), 1)
  assert.equal(releaseVelocity(positions, 116), 0)
  assert.equal(releaseVelocity(positions.slice(1), 30), 0)

  // The two endpoints have mirrored slow releases and mirrored ballistic impacts.
  for (const end of [0, width]) {
    const outward = end === 0 ? -1 : 1
    const slow = releaseMotion(end - outward * 105, end, outward * 0.1, false)
    let remaining = 106
    for (let t = 0; t <= 700; t++) {
      const distance = (end - slow(t).x) * outward
      assert.ok(distance >= 0 && distance <= remaining)
      remaining = distance
    }
    assert.ok(motionSettled(slow(700), end))

    const speed = 0.9
    const distance = 30
    const hit = -110 * Math.log1p(-distance / (speed * 110))
    const fast = releaseMotion(end - outward * distance, end, outward * speed, true)
    const epsilon = 0.0001
    let peak = 0
    near(fast(hit).x, end, 1e-9)
    near(fast(hit).v, outward * (speed - distance / 110), 1e-9)
    near(fast(hit - epsilon).v, fast(hit + epsilon).v, 0.0001)
    near((fast(hit + epsilon).x - fast(hit - epsilon).x) / (2 * epsilon), fast(hit).v, 0.0001)
    for (let t = hit; t <= 450; t++) peak = Math.max(peak, (fast(t).x - end) * outward)
    assert.ok(peak > 4 && peak < 8)
    assert.ok(motionSettled(fast(450), end))

    const stretched = end + outward * 8
    const releaseStretch = releaseMotion(stretched, end, 0, false)
    assert.deepEqual(releaseStretch(0), { x: stretched, v: 0 })
    assert.ok(motionSettled(releaseStretch(450), end))
  }

  // The v4 spring clock used the same stiffness and eased rate, with no extra 30 ms.
  const impactSpeed = 1.4
  function v4AtEdge(time) {
    const clock = 0.54 * time - 0.46 * 22 * Math.expm1(-time / 22)
    const rate = 0.54 + 0.46 * Math.exp(-time / 22)
    const decay = Math.exp(-0.043 * clock)
    return {
      x: width + impactSpeed * clock * decay,
      v: impactSpeed * (1 - 0.043 * clock) * decay * rate,
    }
  }
  function measureBounce(motion) {
    let peak = 0
    for (let tick = 0; tick <= 5000; tick++) {
      const time = tick / 10
      const sample = motion(time)
      peak = Math.max(peak, sample.x - width)
      if (motionSettled(sample, width)) return { time, peak }
    }
    assert.fail('edge bounce should settle within 500 ms')
  }
  const v4 = measureBounce(v4AtEdge)
  const v5 = measureBounce(releaseMotion(width, width, impactSpeed, true))
  near(v5.peak, v4.peak, 0.001)
  near(v5.time - v4.time, 30, 1)
  console.log(`Drawer motion checks passed (v4/v5: ${v4.time}/${v5.time} ms, peak ${v5.peak.toFixed(3)} px)`)
} finally {
  await server.close()
}
