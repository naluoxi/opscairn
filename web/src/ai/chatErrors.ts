import { tr, type MessageKey } from '@/i18n'
import type { AITurn } from '@/apis/ai'

export const libraryErrors: Record<string, MessageKey> = {
  library_invalid: 'ai.library.invalid',
  library_quota: 'ai.library.full',
  library_too_large: 'ai.library.tooLarge',
}

const messages: Record<string, MessageKey> = {
  ...libraryErrors,
  invalid_arguments: 'ai.turnError.invalid',
  agent_updating: 'common.forms.agentUpdating',
  ai_unavailable: 'ai.turnError.unavailable',
  ai_busy: 'ai.turnError.busy',
  configuration_changed: 'ai.turnError.modelChanged',
  model_request_failed: 'ai.turnError.modelFailed',
  model_response_incomplete: 'ai.turnError.incomplete',
  model_proxy_failed: 'ai.turnError.proxyFailed',
  model_tool_call_incomplete: 'ai.turnError.toolCallIncomplete',
  ai_limit_exceeded: 'ai.turnError.limit',
  input_context_limit: 'ai.turnError.inputContext',
  compacted_context_limit: 'ai.turnError.compactedContext',
  tool_call_limit: 'ai.turnError.toolLimit',
  history_image_limit: 'ai.turnError.historyImages',
  history_images_unsupported: 'ai.turnError.imagesUnsupported',
  invalid_images: 'ai.turnError.invalidImages',
  invalid_reasoning: 'ai.turnError.reasoning',
  context_revoked: 'ai.fileUndo.yiWuQuanFangWenCiZiYuan',
  access_denied: 'navigation.router.forbidden',
  not_found: 'ai.turnError.notFound',
  outcome_unknown: 'common.status.unknown',
  execution_mode_changed: 'ai.aiChatView.shenPiFangShiYiBianAgainFaSong',
  panel_restarted: 'ai.turnError.restarted',
  turn_save_failed: 'ai.turnError.saveFailed',
  turn_failed: 'ai.turnError.failed',
}

export function chatErrorKey(code?: string, httpStatus?: number): MessageKey {
  if (code && Object.prototype.hasOwnProperty.call(messages, code)) return messages[code]
  return httpStatus ? 'ai.ai.requestFailed' : 'ai.aiChatView.duiHuaRequestFailed'
}

export function turnErrorText(turn: AITurn): string {
  if (turn.error_code === 'model_request_failed' && turn.error_http_status) {
    return tr('ai.turnError.modelHTTPFailed', { status: turn.error_http_status })
  }
  return tr(chatErrorKey(turn.error_code), { limit: turn.error_limit })
}

// Local stream diagnostics stay ordinary errors for the existing reconnect logic.
export class ChatDisplayError extends Error {
  constructor(readonly key: MessageKey) {
    super(tr(key))
  }
}
