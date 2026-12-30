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

interface DraftAttachment {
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
