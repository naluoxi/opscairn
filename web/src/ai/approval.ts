import type { AITurn, ExecutionApproval } from '@/apis/ai'

export function automaticReviewPending(operation: ExecutionApproval) {
  return operation.status === 'prepared' && operation.decision === 'pending' &&
    (operation.review?.status || operation.review_status) === 'reviewing' &&
    operation.review?.purpose !== 'advice' && !operation.mandatory
}

export function humanDecisionPending(operation: ExecutionApproval) {
  return operation.status === 'prepared' && operation.decision === 'pending' &&
    !automaticReviewPending(operation)
}

export function turnApprovals(turn: AITurn, operations: ExecutionApproval[]) {
  const ids = new Set(turn.tools?.map(tool => tool.id))
  const active: ExecutionApproval[] = []
  const history: ExecutionApproval[] = []
  const tools: ExecutionApproval[] = []
  for (const operation of [...operations].reverse()) {
    if (!ids.has(operation.tool_id)) continue
    if (automaticReviewPending(operation)) {
      tools.push(operation)
    } else if (
      operation.decision === 'pending' && operation.status === 'prepared' ||
      operation.status === 'unknown'
    ) {
      active.push(operation)
    } else if (
      operation.decision !== 'pending' ||
      ['completed', 'failed', 'cancelled'].includes(operation.status)
    ) {
      tools.push(operation)
    } else if (operation.review || operation.review_status) {
      if (turn.status === 'completed') history.push(operation)
      else active.push(operation)
    }
  }
  return { active, history, tools }
}
