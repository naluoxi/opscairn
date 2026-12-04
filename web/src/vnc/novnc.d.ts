declare module '@novnc/novnc' {
  export interface VNCClient extends EventTarget {
    scaleViewport: boolean
    resizeSession: boolean
    focus(): void
    disconnect(): void
    sendCredentials(credentials: { password: string }): void
    clipboardPasteFrom(text: string): void
    sendKey(keysym: number, code: string, down?: boolean): void
  }

  type Constructor = new (target: HTMLElement, channel: string | WebSocket) => VNCClient
  const RFB: Constructor
  export default RFB
}
