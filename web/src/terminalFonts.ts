export const terminalFonts = {
  hack: { name: 'Hack Nerd Font Mono', family: '"Hack Nerd Font Mono", "PingFang SC", "Microsoft YaHei", monospace' },
  'fira-code': { name: 'Fira Code', family: '"Fira Code", "PingFang SC", "Microsoft YaHei", monospace' },
  'jetbrains-mono': { name: 'JetBrains Mono', family: '"JetBrains Mono", "PingFang SC", "Microsoft YaHei", monospace' },
} as const

export type TerminalFontFamily = keyof typeof terminalFonts
