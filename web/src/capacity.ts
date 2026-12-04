export const capacityUnits = { B: 1n, MiB: 1024n ** 2n, GiB: 1024n ** 3n, TiB: 1024n ** 4n }
export type CapacityUnit = keyof typeof capacityUnits

export interface CapacityDraft {
  amount: string
  unit: CapacityUnit
}

export function parseCapacity(amount: string, unit: CapacityUnit): string | undefined {
  if (!/^\d+(?:\.\d{1,6})?$/.test(amount)) return
  const [whole, fraction = ''] = amount.split('.')
  const scale = 10n ** BigInt(fraction.length)
  const value = BigInt(whole + fraction) * capacityUnits[unit]
  if (value <= 0n || value % scale !== 0n) return
  return String(value / scale)
}

export function capacityDraft(value: string): CapacityDraft {
  const capacity = BigInt(value)
  const unit = (['TiB', 'GiB', 'MiB'] as const).find((item) => capacity > 0n && capacity % capacityUnits[item] === 0n) ?? 'B'
  return { amount: String(capacity / capacityUnits[unit]), unit }
}

export function capacitySettingDirty(setting: { value: string; version: string } | undefined, draft: CapacityDraft): boolean {
  if (!setting) return false
  return setting.version === '0' || parseCapacity(draft.amount, draft.unit) !== setting.value
}
