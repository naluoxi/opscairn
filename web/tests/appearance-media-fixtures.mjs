import assert from 'node:assert/strict'

// Generate actual encoded pixels with the acceptance browser. No image library,
// downloaded sample or local font is required. Lossy formats use color tolerances.
export async function canvasFixture(page, {
  type = 'image/png', width = 64, height = 64, transparent = false, noise = false,
} = {}) {
  const encoded = await page.evaluate(async ({ type, width, height, transparent, noise }) => {
    const canvas = document.createElement('canvas')
    canvas.width = width
    canvas.height = height
    const context = canvas.getContext('2d')
    const colors = ['rgb(232,24,24)', 'rgb(24,232,24)', 'rgb(24,24,232)', 'rgb(232,232,24)']
    if (noise) {
      const pixels = context.createImageData(width, height)
      let seed = 0x4f505343
      for (let index = 0; index < pixels.data.length; index += 4) {
        for (let channel = 0; channel < 3; channel++) {
          seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0
          pixels.data[index + channel] = seed >>> 24
        }
        pixels.data[index + 3] = 255
      }
      context.putImageData(pixels, 0, 0)
    } else {
      for (let y = 0; y < 2; y++) for (let x = 0; x < 2; x++) {
        context.fillStyle = colors[y * 2 + x]
        context.fillRect(x * width / 2, y * height / 2, width / 2, height / 2)
      }
      if (transparent) context.clearRect(0, 0, Math.max(1, width / 8), height)
    }
    const blob = await new Promise((resolve) => canvas.toBlob(resolve, type, 0.92))
    if (!blob || blob.type !== type) throw new Error('browser did not encode the requested media format')
    const base64 = await new Promise((resolve) => {
      const reader = new FileReader()
      reader.onload = () => resolve(reader.result.split(',')[1])
      reader.readAsDataURL(blob)
    })
    canvas.width = 1
    canvas.height = 1
    return { base64, type, width, height }
  }, { type, width, height, transparent, noise })
  const buffer = Buffer.from(encoded.base64, 'base64')
  if (type === 'image/png') assert.equal(buffer.subarray(0, 8).toString('hex'), '89504e470d0a1a0a')
  if (type === 'image/jpeg') assert.equal(buffer.subarray(0, 3).toString('hex'), 'ffd8ff')
  if (type === 'image/webp') {
    assert.equal(buffer.subarray(0, 4).toString(), 'RIFF')
    assert.equal(buffer.subarray(8, 12).toString(), 'WEBP')
  }
  return { buffer, mimeType: type, name: `fixture.${type.split('/')[1]}`, width, height }
}

// A minimal little-endian EXIF orientation IFD, inserted after JPEG SOI.
// The asymmetric color quadrants make all rotations and reflections observable.
export function withOrientation(jpeg, orientation) {
  assert.equal(jpeg.mimeType, 'image/jpeg')
  assert.ok(Number.isInteger(orientation) && orientation >= 1 && orientation <= 8)
  const exif = Buffer.alloc(36)
  exif[0] = 0xff
  exif[1] = 0xe1
  exif.writeUInt16BE(34, 2)
  exif.write('Exif\0\0', 4, 'binary')
  exif.write('II', 10)
  exif.writeUInt16LE(42, 12)
  exif.writeUInt32LE(8, 14)
  exif.writeUInt16LE(1, 18)
  exif.writeUInt16LE(0x0112, 20)
  exif.writeUInt16LE(3, 22)
  exif.writeUInt32LE(1, 24)
  exif.writeUInt16LE(orientation, 28)
  return { ...jpeg, buffer: Buffer.concat([jpeg.buffer.subarray(0, 2), exif, jpeg.buffer.subarray(2)]) }
}

export async function decodedPixels(page, buffer, mimeType) {
  return page.evaluate(async ({ base64, mimeType }) => {
    const bytes = Uint8Array.from(atob(base64), (character) => character.charCodeAt(0))
    const image = await createImageBitmap(new Blob([bytes], { type: mimeType }))
    const canvas = document.createElement('canvas')
    canvas.width = image.width
    canvas.height = image.height
    const context = canvas.getContext('2d')
    context.drawImage(image, 0, 0)
    const sample = (x, y) => [...context.getImageData(Math.floor(x), Math.floor(y), 1, 1).data]
    const pixels = [
      sample(image.width / 4, image.height / 4),
      sample(image.width * 3 / 4, image.height / 4),
      sample(image.width / 4, image.height * 3 / 4),
      sample(image.width * 3 / 4, image.height * 3 / 4),
    ]
    const result = { width: image.width, height: image.height, pixels, edgeAlpha: sample(0, image.height / 2)[3] }
    image.close()
    canvas.width = 1
    canvas.height = 1
    return result
  }, { base64: buffer.toString('base64'), mimeType })
}

export function assertQuadrants(actual, order = [0, 1, 2, 3], tolerance = 20) {
  const colors = [[232, 24, 24], [24, 232, 24], [24, 24, 232], [232, 232, 24]]
  for (let quadrant = 0; quadrant < 4; quadrant++) {
    for (let channel = 0; channel < 3; channel++) {
      assert.ok(Math.abs(actual.pixels[quadrant][channel] - colors[order[quadrant]][channel]) <= tolerance,
        'normalized image preserves the expected real pixel colors and orientation')
    }
    assert.equal(actual.pixels[quadrant][3], 255)
  }
}

export function rejectedFixtures(png) {
  const svg = '<svg xmlns="http://www.w3.org/2000/svg"><script>globalThis.appearanceMediaExecuted=true</script></svg>'
  const html = '<!doctype html><script>globalThis.appearanceMediaExecuted=true</script>'
  return [
    { buffer: Buffer.from(svg), mimeType: 'image/png', name: 'disguised-svg.png' },
    { buffer: Buffer.from(html), mimeType: 'image/png', name: 'disguised-html.png' },
    { buffer: Buffer.from('R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7', 'base64'), mimeType: 'image/gif', name: 'static.gif' },
    { buffer: png.buffer.subarray(0, 24), mimeType: 'image/png', name: 'truncated.png' },
    { buffer: Buffer.concat([png.buffer, Buffer.alloc(5 * 1024 * 1024 + 1 - png.buffer.length)]), mimeType: 'image/png', name: 'over-byte-limit.png' },
  ]
}
