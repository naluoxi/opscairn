type RGB = readonly [number, number, number]

function rgb(hex: string): RGB {
  return [parseInt(hex.slice(1, 3), 16), parseInt(hex.slice(3, 5), 16), parseInt(hex.slice(5, 7), 16)]
}

function hex(color: RGB): string {
  return `#${color.map((value) => Math.round(value).toString(16).padStart(2, '0')).join('')}`
}

function mix(color: RGB, target: RGB, weight: number): RGB {
  return [
    color[0] * (1 - weight) + target[0] * weight,
    color[1] * (1 - weight) + target[1] * weight,
    color[2] * (1 - weight) + target[2] * weight,
  ]
}

function luminance(color: RGB): number {
  const channels = color.map((value) => {
    const channel = value / 255
    return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4
  })
  return channels[0]! * 0.2126 + channels[1]! * 0.7152 + channels[2]! * 0.0722
}

function contrast(left: RGB, right: RGB): number {
  const values = [luminance(left), luminance(right)].sort((a, b) => a - b)
  return (values[1]! + 0.05) / (values[0]! + 0.05)
}

function textAccent(color: RGB, background: RGB): RGB {
  if (contrast(color, background) >= 4.5) return color
  const target: RGB = luminance(background) > 0.5 ? [0, 0, 0] : [255, 255, 255]
  for (let step = 1; step <= 20; step++) {
    const candidate = mix(color, target, step / 20)
    if (contrast(candidate, background) >= 4.5) return candidate
  }
  return target
}

export function personalPrimaryVariables(value: string, dark: boolean): Record<string, string> {
  if (!/^#[0-9a-f]{6}$/i.test(value)) return {}
  const color = rgb(value)
  const background: RGB = dark ? [25, 25, 25] : [255, 255, 255]
  const accent = textAccent(color, background)
  const darkTarget: RGB = dark ? [255, 255, 255] : [0, 0, 0]
  const foreground = luminance(color) > 0.179 ? '#111111' : '#ffffff'
  const hoverTarget: RGB = foreground === '#111111' ? [0, 0, 0] : [255, 255, 255]
  const hover = mix(color, hoverTarget, 0.15)
  const active = mix(color, hoverTarget, 0.25)
  const variables: Record<string, string> = {
    '--oc-primary': hex(accent),
    '--oc-selected': hex(mix(accent, background, 0.9)),
    '--el-color-primary': hex(accent),
    '--el-color-primary-rgb': accent.map(Math.round).join(', '),
    '--el-color-primary-dark-2': hex(mix(accent, darkTarget, 0.2)),
    '--personal-primary-fill': hex(color),
    '--personal-primary-hover-fill': hex(hover),
    '--personal-primary-active-fill': hex(active),
    '--personal-primary-foreground': foreground,
    '--personal-primary-hover-foreground': luminance(hover) > 0.179 ? '#111111' : '#ffffff',
    '--personal-primary-active-foreground': luminance(active) > 0.179 ? '#111111' : '#ffffff',
  }
  // Near-white or near-black fills can blend into the current page surface.
  if (contrast(color, background) < 1.5) {
    variables['--personal-primary-edge'] = hex(mix(accent, background, 0.55))
  }
  for (let step = 1; step <= 9; step++) variables[`--el-color-primary-light-${step}`] = hex(mix(accent, background, step / 10))
  return variables
}
