export function matchingChatCommands<T extends { name: string }>(commands: readonly T[], input: string): T[] {
  if (!input.startsWith('/')) return []
  return commands.filter(command => command.name.startsWith(input))
}

export function moveCommandSelection(current: number, direction: 1 | -1, count: number) {
  return count ? (current + direction + count) % count : 0
}
