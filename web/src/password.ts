import { tr } from '@/i18n'

export function passwordSizeError(value: string): string {
  const size = new TextEncoder().encode(value).length
  return size >= 12 && size <= 72 ? '' : tr('account.password.xinMiMaXuWei128ZiJie')
}
