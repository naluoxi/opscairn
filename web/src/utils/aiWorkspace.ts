import { isAxiosError } from 'axios'
import { formError } from '@/utils/forms'
import { tr } from '@/i18n'
import type { WorkspaceRegistration } from '@/apis/aiWorkspace'
import { releaseTag } from '@/utils/agentDownload'

export function workspaceEndpoint(registration: WorkspaceRegistration, panel: URL) {
  return registration.grpc_endpoint || `${panel.hostname}:${registration.grpc_port}`
}

function validEndpoint(value: string) {
  const match = /^(?:[a-zA-Z\d.-]+|\[[a-fA-F\d:]+\]):([1-9]\d{0,4})$/.exec(value)
  if (!match || Number(match[1]) > 65535) return false
  try {
    return !!new URL(`https://${value}`).hostname
  } catch {
    return false
  }
}

// Registration secrets are entered at the terminal, never interpolated in the command.
export function workspaceInstallCommand(panelTag: string | undefined, panel: URL, upgrade: boolean, endpoint: string) {
  if (!/^https?:$/.test(panel.protocol) || !/^[a-zA-Z\d.:[\]-]+$/.test(panel.hostname)) return ''
  const grpc = endpoint.trim()
  if ((!upgrade || grpc) && !validEndpoint(grpc)) return ''
  const script = releaseTag(panelTag)
    ? `curl --disable -fsSL --proto '=https' 'https://github.com/naluoxi/opscairn/releases/download/${panelTag}/install-sandbox.sh' | sudo bash -s --`
    : 'sudo bash ./dist/sandbox/install-sandbox.sh --dir ./dist/sandbox'
  const mode = upgrade ? '--upgrade' : `--panel '${panel.origin}'`
  return `${script} ${mode}${grpc ? ` --grpc '${grpc}'` : ''} --prompt-token`
}

export function volumeError(error: unknown, mutation = false) {
  if (isAxiosError(error)) {
    switch (error.response?.data?.code) {
      case 'workspace_changed': return tr('settings.ws.changed')
      case 'workspace_busy': return tr('settings.ws.busy')
      case 'workspace_not_text': return tr('settings.ws.noPreview')
      case 'workspace_release_pending':
      case 'workspace_cleanup_pending': return tr('settings.ws.pending')
      case 'workspace_unavailable': return tr('settings.aiWorkspace.unavailable')
      case 'workspace_timeout':
      case 'workspace_cancelled':
      case 'workspace_outcome_unknown': return tr('common.forms.unknownOutcome')
    }
  }
  return formError(error, mutation ? tr('common.forms.unknownOutcome') : undefined)
}
