import request from '@/utils/request'

export const desktopMediaSlots = ['avatar', 'page', 'workspace', 'terminal'] as const
export const mobileMediaSlots = ['mobile_page', 'mobile_workspace', 'mobile_terminal'] as const
export const mediaSlots = [...desktopMediaSlots, ...mobileMediaSlots] as const
export type MediaSlot = typeof mediaSlots[number]
type DesktopMediaSlot = typeof desktopMediaSlots[number]
type MobileMediaSlot = typeof mobileMediaSlots[number]
type MediaSlots<T> = Record<DesktopMediaSlot, T> & Partial<Record<MobileMediaSlot, T>>

export interface AppearanceMedia {
  id: string
  url: string
  media_type: string
  width: number
  height: number
  size_bytes: number
}

export interface AppearanceOpacities {
  page_mask_opacity: number
  workspace_mask_opacity: number
  terminal_mask_opacity: number
  page_text_opacity: number
  workspace_text_opacity: number
  terminal_text_opacity: number
}

export interface PersonalAppearance extends AppearanceOpacities {
  version: string
  primary_color: string
  mobile?: AppearanceOpacities
  media: MediaSlots<AppearanceMedia | null>
}

export interface AppearanceSettings extends Omit<PersonalAppearance, 'media'> {
  media: MediaSlots<'keep' | 'remove' | 'replace'>
}

export function defaultPersonalAppearance(version = '0', supportsMobile = true): PersonalAppearance {
  const opacities: AppearanceOpacities = {
    page_mask_opacity: 80, workspace_mask_opacity: 80, terminal_mask_opacity: 80,
    page_text_opacity: 100, workspace_text_opacity: 100, terminal_text_opacity: 100,
  }
  const media: PersonalAppearance['media'] = { avatar: null, page: null, workspace: null, terminal: null }
  if (supportsMobile) {
    for (const slot of mobileMediaSlots) media[slot] = null
  }
  return { version, primary_color: '', ...opacities, ...(supportsMobile ? { mobile: { ...opacities } } : {}), media }
}

export const appearanceApi = {
  get: (signal?: AbortSignal) => request<PersonalAppearance>({
    url: '/api/account/appearance', signal,
  }),
  update: (settings: AppearanceSettings, files: Partial<Record<MediaSlot, File>>, signal?: AbortSignal) => {
    const data = new FormData()
    data.append('settings', JSON.stringify(settings))
    for (const slot of mediaSlots) {
      const file = files[slot]
      if (settings.media[slot] === 'replace' && file) data.append(slot, file)
    }
    return request<PersonalAppearance>({
      url: '/api/account/appearance', method: 'PUT', data, signal,
    })
  },
  media: (url: string, signal?: AbortSignal) => request<Blob>({
    url, responseType: 'blob', signal,
  }),
}
