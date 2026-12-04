const ordinaryMask = 0o777
const specialMask = 0o7000

export function formatPermissions(mode: number): string {
  return (mode & (ordinaryMask | specialMask)).toString(8).padStart(4, '0')
}

export function parsePermissions(value: string, original: number): number | undefined {
  if (!/^[0-7]{3,4}$/.test(value)) return undefined
  const mode = Number.parseInt(value, 8)
  const special = original & specialMask
  if (value.length === 4 && (mode & specialMask) !== special) return undefined
  return special | (mode & ordinaryMask)
}

export function permissionSpecialLabels(mode: number): string[] {
  return [
    { bit: 0o4000, label: 'setuid' },
    { bit: 0o2000, label: 'setgid' },
    { bit: 0o1000, label: 'sticky' },
  ].filter((item) => Boolean(mode & item.bit)).map((item) => item.label)
}
