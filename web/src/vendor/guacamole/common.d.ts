export interface Tunnel {
  onerror: ((status: Status) => void) | null
  onstatechange: ((state: number) => void) | null
  oninstruction: ((opcode: string, parameters: string[]) => void) | null
  disconnect(): void
}
export interface Status { code: number; message: string }
export interface Display {
  getElement(): HTMLElement
  getWidth(): number
  getHeight(): number
  scale(value: number): void
  onresize: ((width: number, height: number) => void) | null
}
export interface Stream {
  sendAck(message: string, code: number): void
}
export interface Client {
  connect(data: string): void
  disconnect(): void
  getDisplay(): Display
  onstatechange: ((state: number) => void) | null
  onerror: ((status: Status) => void) | null
  onclipboard: ((stream: Stream, mimetype: string) => void) | null
  sendKeyEvent(pressed: 0 | 1, keysym: number): void
  sendMouseState(state: unknown, scale?: boolean): void
  sendSize(width: number, height: number): void
  createClipboardStream(mimetype: string): Stream
}
export interface Keyboard {
  onkeydown: ((keysym: number) => boolean | void) | null
  onkeyup: ((keysym: number) => void) | null
  reset(): void
}
export interface Mouse {
  onmousedown: ((state: unknown) => void) | null
  onmouseup: ((state: unknown) => void) | null
  onmousemove: ((state: unknown) => void) | null
}
export interface StringReader {
  ontext: ((text: string) => void) | null
  onend: (() => void) | null
}
export interface StringWriter { sendText(text: string): void; sendEnd(): void }
declare const Guacamole: {
  Tunnel: { State: { CLOSED: 2 } }
  Client: new(tunnel: Tunnel) => Client
  WebSocketTunnel: new(url: string) => Tunnel
  Keyboard: new(element: HTMLElement) => Keyboard
  Mouse: { new(element: HTMLElement): Mouse; Touchscreen: new(element: HTMLElement) => Mouse }
  StringReader: new(stream: Stream) => StringReader
  StringWriter: new(stream: Stream) => StringWriter
}
export default Guacamole
