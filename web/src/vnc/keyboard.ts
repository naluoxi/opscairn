// X11 keysyms and DOM codes for the keys offered by the shortcut toolbar.
export interface VNCKey {
  name: string
  keysym: number
  code: string
}

export const modifiers: VNCKey[] = [
  { name: 'Ctrl', keysym: 0xffe3, code: 'ControlLeft' },
  { name: 'Alt', keysym: 0xffe9, code: 'AltLeft' },
  { name: 'Shift', keysym: 0xffe1, code: 'ShiftLeft' },
  { name: 'Super', keysym: 0xffeb, code: 'MetaLeft' },
]

export const shortcutKeys: VNCKey[] = [
  { name: 'Tab', keysym: 0xff09, code: 'Tab' },
  { name: 'Delete', keysym: 0xffff, code: 'Delete' },
  { name: 'Escape', keysym: 0xff1b, code: 'Escape' },
  { name: 'Enter', keysym: 0xff0d, code: 'Enter' },
  { name: 'Space', keysym: 0x20, code: 'Space' },
  { name: 'Backspace', keysym: 0xff08, code: 'Backspace' },
  ...['Left', 'Up', 'Right', 'Down'].map((name, i) => ({
    name: `Arrow${name}`, keysym: 0xff51 + i, code: `Arrow${name}`,
  })),
  ...Array.from('ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789', (name) => ({
    name, keysym: name.toLowerCase().charCodeAt(0), code: /^[A-Z]$/.test(name) ? `Key${name}` : `Digit${name}`,
  })),
  ...Array.from({ length: 12 }, (_, i) => ({
    name: `F${i + 1}`, keysym: 0xffbe + i, code: `F${i + 1}`,
  })),
]
