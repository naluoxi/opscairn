// The generated model input is also a persisted diagnostic marker; keep its historical wire text.
export function diagnosticPrompt(eventID: string, timezone: string) {
  return `请对告警事件 ${eventID} 进行只读排障。先调用 alert_get_context 读取该事件及准确历史时间窗，保留绝对时间与时区，区分观察事实、推测及建议。我的显示时区是 ${timezone}。不自动执行修复。`
}

export function diagnosticEvent(prompt: string): string | undefined {
  const match = /^请对告警事件 ([1-9]\d{0,18}) .*?我的显示时区是 ([^。\s]+)。/.exec(prompt)
  return match && prompt === diagnosticPrompt(match[1]!, match[2]!) ? match[1] : undefined
}
