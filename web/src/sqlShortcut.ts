import { tr } from '@/i18n'

import { onBeforeUnmount, onMounted, shallowRef } from 'vue'
import { settingsApi, type SQLEditorConfig } from '@/apis/settings'
import { formError } from '@/utils/forms'

export const sqlShortcut = shallowRef<SQLEditorConfig>({
  format_shortcut: { windows_linux: 'Ctrl+Alt+L', mac: 'Ctrl+Cmd+L' },
  version: '0',
})
export const sqlShortcutLoadError = shallowRef('')
let users = 0
let pending: Promise<SQLEditorConfig> | undefined
let channel: BroadcastChannel | undefined

export async function loadSQLShortcut() {
  if (!pending) {
    pending = settingsApi.sqlEditor().then((config) => {
      if (BigInt(config.version) >= BigInt(sqlShortcut.value.version)) sqlShortcut.value = config
      sqlShortcutLoadError.value = ''
      return config
    }).catch((cause) => {
      sqlShortcutLoadError.value = formError(cause, tr('database.sqlShortcutSettings.cannotReadKuaiJieJianSettings'))
      throw cause
    }).finally(() => { pending = undefined })
  }
  return pending
}

function refresh() {
  // Editors keep their current binding. Settings shows the read error.
  void loadSQLShortcut().catch(() => {})
}

export async function saveSQLShortcut(config: SQLEditorConfig) {
  const saved = await settingsApi.update('sql.editor.format_shortcut', {
    value: config.format_shortcut, version: config.version,
  })
  sqlShortcut.value = { format_shortcut: saved.value, version: saved.version }
  // Notify other workspace tabs to read the authenticated whitelist endpoint.
  channel?.postMessage('changed')
  return sqlShortcut.value
}

export function useSQLShortcut() {
  onMounted(() => {
    if (users++ === 0) {
      window.addEventListener('focus', refresh)
      if (typeof BroadcastChannel !== 'undefined') {
        channel = new BroadcastChannel('opscairn-sql-shortcut')
        channel.onmessage = refresh
      }
    }
    refresh()
  })
  onBeforeUnmount(() => {
    if (--users === 0) {
      window.removeEventListener('focus', refresh)
      channel?.close()
      channel = undefined
    }
  })
  return sqlShortcut
}

// Match the reserved primary-modifier bindings in systemsettings/sql_editor.go.
const reservedSQLShortcutKeys = new Set([
  'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H', 'I', 'J', 'K', 'L', 'N', 'O', 'P', 'R', 'S', 'T', 'U', 'V', 'W', 'X', 'Y', 'Z',
  'Shift+C', 'Shift+D', 'Shift+F', 'Shift+H', 'Shift+I', 'Shift+J', 'Shift+K', 'Shift+L', 'Shift+O', 'Shift+P', 'Shift+T', 'Shift+W', 'Shift+Z',
])

export function recordedSQLShortcut(event: KeyboardEvent, mac: boolean): string | undefined {
  const command = event.metaKey || event.getModifierState('OS')
  if (event.isComposing || (!mac && command) || (!event.ctrlKey && !command)) return
  // Monaco resolves browser key codes. In particular, Option can change
  // event.key to a symbol even when the editor receives a letter key code.
  const letter = event.keyCode >= 65 && event.keyCode <= 90
    ? String.fromCharCode(event.keyCode)
    : event.key.toUpperCase()
  if (!/^[A-Z]$/.test(letter)) return

  const primaryOnly = mac ? command && !event.ctrlKey : event.ctrlKey
  if (primaryOnly && !event.altKey && reservedSQLShortcutKeys.has(event.shiftKey ? `Shift+${letter}` : letter)) return

  const parts = []
  if (event.ctrlKey) parts.push('Ctrl')
  if (command) parts.push('Cmd')
  if (event.altKey) parts.push('Alt')
  if (event.shiftKey) parts.push('Shift')
  parts.push(letter)
  return parts.join('+')
}

// Stored Ctrl/Cmd describe physical keys, rather than Monaco's platform alias.
export function shortcutKeybinding(binding: string, mac: boolean, keys: {
  CtrlCmd: number; WinCtrl: number; Alt: number; Shift: number; KeyA: number
}) {
  const parts = binding.split('+')
  const letter = parts.pop() ?? ''
  if (!/^[A-Z]$/.test(letter)) return 0
  let code = keys.KeyA + letter.charCodeAt(0) - 65
  for (const part of parts) {
    if (part === 'Ctrl') code |= mac ? keys.WinCtrl : keys.CtrlCmd
    else if (part === 'Cmd' && mac) code |= keys.CtrlCmd
    else if (part === 'Alt') code |= keys.Alt
    else if (part === 'Shift') code |= keys.Shift
    else return 0
  }
  return code
}
