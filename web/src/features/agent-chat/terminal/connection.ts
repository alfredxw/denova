const HEARTBEAT_INTERVAL_MS = 25_000

export type TerminalControlFrame =
  | { type: 'ready' }
  | { type: 'exit'; code: number; error: string }
  | { type: 'error'; error: string }
  | { type: 'pong' }

export interface TerminalConnectionHandlers {
  onOutput: (chunk: Uint8Array) => void
  onControl: (frame: TerminalControlFrame) => void
  onClosed: (origin: 'local' | 'remote') => void
}

/** Single-shot WebSocket client for one attached PTY session. */
export class TerminalConnection {
  private readonly encoder = new TextEncoder()
  private readonly handlers: TerminalConnectionHandlers
  private socket: WebSocket | null = null
  private heartbeatTimer: number | null = null
  private closedByClient = false
  private closeReported = false

  constructor(url: string, handlers: TerminalConnectionHandlers) {
    this.handlers = handlers
    const socket = new WebSocket(url)
    socket.binaryType = 'arraybuffer'
    socket.onopen = () => {
      this.stopHeartbeat()
      this.heartbeatTimer = window.setInterval(() => {
        if (this.isOpen()) this.socket?.send(JSON.stringify({ type: 'ping' }))
      }, HEARTBEAT_INTERVAL_MS)
    }
    socket.onmessage = (event) => {
      if (event.data instanceof ArrayBuffer) { this.handlers.onOutput(new Uint8Array(event.data)); return }
      if (typeof event.data === 'string') { const frame = parseControlFrame(event.data); if (frame) this.handlers.onControl(frame) }
    }
    socket.onerror = () => console.warn('[TerminalConnection] terminal socket error', { url })
    socket.onclose = () => this.reportClosed()
    this.socket = socket
  }

  send(data: string) { if (data && this.isOpen()) this.socket?.send(this.encoder.encode(data)) }
  resize(cols: number, rows: number) { if (this.isOpen()) this.socket?.send(JSON.stringify({ type: 'resize', cols, rows })) }

  close() {
    this.closedByClient = true
    this.stopHeartbeat()
    const socket = this.socket
    this.socket = null
    socket?.close()
    this.reportClosed()
  }

  private isOpen() { return this.socket?.readyState === WebSocket.OPEN }
  private stopHeartbeat() { if (this.heartbeatTimer !== null) { window.clearInterval(this.heartbeatTimer); this.heartbeatTimer = null } }
  private reportClosed() {
    if (this.closeReported) return
    this.closeReported = true
    this.stopHeartbeat()
    this.handlers.onClosed(this.closedByClient ? 'local' : 'remote')
  }
}

function parseControlFrame(payload: string): TerminalControlFrame | null {
  try {
    const parsed = JSON.parse(payload) as Record<string, unknown> | null
    if (!parsed || typeof parsed !== 'object') return null
    switch (parsed.type) {
      case 'ready': return { type: 'ready' }
      case 'pong': return { type: 'pong' }
      case 'exit': return { type: 'exit', code: typeof parsed.code === 'number' ? parsed.code : 0, error: typeof parsed.error === 'string' ? parsed.error : '' }
      case 'error': return { type: 'error', error: typeof parsed.error === 'string' ? parsed.error : '' }
      default: console.warn('[TerminalConnection] unknown control frame', { type: parsed.type }); return null
    }
  } catch (error) {
    console.warn('[TerminalConnection] unparsable control frame', { payload, error })
    return null
  }
}
