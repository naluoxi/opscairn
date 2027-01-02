import { isAxiosError } from 'axios'
import { ref, onScopeDispose } from 'vue'
import { aiLibraryApi, type LibraryFile } from '@/apis/aiLibrary'
import { tr } from '@/i18n'
import { formError } from '@/utils/forms'
import { libraryErrors } from './chatErrors'

export function libraryError(error: unknown) {
  if (isAxiosError(error)) {
    const code = error.response?.data?.code
    if (Object.prototype.hasOwnProperty.call(libraryErrors, code)) return tr(libraryErrors[code])
    if (error.response?.status === 413) return tr('ai.library.tooLarge')
  }
  return formError(error)
}

export function inlineImage(type: string, size: number) {
  return ['image/png', 'image/jpeg', 'image/webp'].includes(type) && size <= 10 * 1024 * 1024
}

// Mirrors the server fallback until the next provider measurement.
export function visionEstimate(protocol: string, width = 0, height = 0, model = '') {
  if (!width || !height) return 2048
  if (protocol === 'anthropic') return Math.min(4096, Math.ceil(width * height / 750) + 16)
  const patches = Math.ceil(width / 32) * Math.ceil(height / 32)
  if (model.startsWith('gpt-6') && model.endsWith('-astra')) return 14 + Math.ceil(patches * 1.2)
  return 64 + Math.min(8192, Math.ceil(patches * 1.5))
}

interface DraftAttachment {
  width?: number
  height?: number
  name: string
  size: number
  type: string
  local?: File
  preview?: string
  id?: string
}

// Local files stay on this device until Send. Once uploaded, retries reuse the library ID.
export function useLibraryDraft() {
  const files = ref<DraftAttachment[]>([])
  const drag = ref(false)
  const progress = ref<{ file: DraftAttachment; percent: number }>()
  let controller: AbortController | undefined

  function add(local: File[], references: LibraryFile[] = []) {
    const fresh = references.filter(file => !files.value.some(item => file.id === item.id))
    if (local.length + fresh.length + files.value.length > 16) return tr('ai.library.countLimit')
    if (local.some(file => file.size > 1024 ** 3)) return tr('ai.library.tooLarge')
    for (const file of local) {
      files.value.push({
        name: file.name, size: file.size, type: file.type, local: file,
        preview: inlineImage(file.type, file.size) ? URL.createObjectURL(file) : undefined,
      })
      const item = files.value[files.value.length - 1]!
      if (item.preview && typeof Image !== 'undefined') {
        const image = new Image()
        image.onload = () => {
          item.width = image.naturalWidth
          item.height = image.naturalHeight
        }
        image.src = item.preview
      }
    }
    for (const file of fresh) files.value.push({
      name: file.name, size: file.size_bytes, type: file.media_type, id: file.id,
    })
    drag.value = false
  }

  function remove(index: number) {
    const [item] = files.value.splice(index, 1)
    if (item?.preview) URL.revokeObjectURL(item.preview)
  }
  function reset() {
    controller?.abort()
    while (files.value.length) remove(0)
    drag.value = false
  }
  onScopeDispose(reset)

  async function upload() {
    const active = new AbortController()
    controller = active
    try {
      for (const item of files.value) {
        if (item.id || !item.local) continue
        progress.value = { file: item, percent: 0 }
        const current = progress.value
        const saved = await aiLibraryApi.upload(item.local, active.signal, loaded => {
          if (progress.value === current)
            current.percent = Math.min(99, Math.floor(100 * loaded / Math.max(item.size, 1)))
        })
        active.signal.throwIfAborted()
        item.id = saved.id
        item.type = saved.media_type
        item.local = undefined
      }
    } finally {
      if (active === controller) {
        progress.value = undefined
        controller = undefined
      }
    }
  }
  return { files, add, remove, reset, upload, progress, cancel: () => controller?.abort(), drag }
}
