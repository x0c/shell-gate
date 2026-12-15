import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import { WebLinksAddon } from '@xterm/addon-web-links'
import '@xterm/xterm/css/xterm.css'

declare global {
  interface Window {
    term?: Terminal
  }
}

const CMD_OUTPUT = 0x30 // '0'
const CMD_SET_TITLE = 0x31 // '1'
const CMD_SET_PREFS = 0x32 // '2'

const CMD_INPUT = 0x30 // '0'
const CMD_RESIZE = 0x31 // '1'

const encoder = new TextEncoder()
const decoder = new TextDecoder()

function encodeFrame(cmd: number, payload: string): Uint8Array<ArrayBuffer> {
  const bytes = encoder.encode(payload)
  const frame = new Uint8Array(bytes.length + 1)
  frame[0] = cmd
  frame.set(bytes, 1)
  return frame
}

function parseBoolParam(params: URLSearchParams, key: string): boolean {
  const val = params.get(key)
  return val === '1' || val === 'true'
}

function parseThemeParam(params: URLSearchParams): Record<string, string> {
  const fallback: Record<string, string> = {
    background: '#101216',
    foreground: '#e6edf3',
  }
  const raw = params.get('theme')
  if (!raw) return fallback
  try {
    const parsed = JSON.parse(raw) as unknown
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return fallback
    const out: Record<string, string> = {}
    for (const [key, value] of Object.entries(parsed as Record<string, unknown>)) {
      if (typeof value === 'string') out[key] = value
    }
    return Object.keys(out).length > 0 ? out : fallback
  } catch {
    return fallback
  }
}

function startTerminal(): void {
  const container = document.getElementById('terminal-container')
  if (!container) return

  const params = new URLSearchParams(window.location.search)
  const fontSizeParam = Number(params.get('fontSize'))
  const fontSize = Number.isFinite(fontSizeParam) && fontSizeParam >= 8 && fontSizeParam <= 48 ? fontSizeParam : 14
  const disableReconnect = parseBoolParam(params, 'disableReconnect')

  const term = new Terminal({
    fontSize,
    fontFamily: "'Cascadia Mono', 'JetBrains Mono', Menlo, Consolas, 'Liberation Mono', monospace",
    cursorBlink: true,
    scrollback: 5000,
    allowProposedApi: true,
    theme: parseThemeParam(params),
  })

  const fitAddon = new FitAddon()
  const webLinksAddon = new WebLinksAddon()
  term.loadAddon(fitAddon)
  term.loadAddon(webLinksAddon)
  term.open(container)
  window.term = term

  const fitSafe = () => {
    try {
      fitAddon.fit()
    } catch {
      // ignore layout transient errors
    }
  }
  fitSafe()

  let socket: WebSocket | null = null
  let resizeTimer: number | null = null
  let connecting = false
  let disposed = false
  let reconnectKeyHandler: ((ev: KeyboardEvent) => void) | null = null
  let observer: ResizeObserver | null = null

  const sendResize = (cols: number, rows: number) => {
    if (!socket || socket.readyState !== WebSocket.OPEN) return
    if (cols <= 0 || rows <= 0) return
    socket.send(encodeFrame(CMD_RESIZE, JSON.stringify({ columns: cols, rows })))
  }

  term.onData((data) => {
    if (!socket || socket.readyState !== WebSocket.OPEN) return
    socket.send(encodeFrame(CMD_INPUT, data))
  })

  term.onBinary((data) => {
    if (!socket || socket.readyState !== WebSocket.OPEN) return
    const frame = new Uint8Array(data.length + 1)
    frame[0] = CMD_INPUT
    for (let i = 0; i < data.length; i += 1) {
      frame[i + 1] = data.charCodeAt(i) & 0xff
    }
    socket.send(frame)
  })

  term.onResize(({ cols, rows }) => {
    sendResize(cols, rows)
  })

  term.onTitleChange((title) => {
    if (title) {
      document.title = title
    }
  })

  const scheduleFit = () => {
    if (resizeTimer !== null) window.clearTimeout(resizeTimer)
    resizeTimer = window.setTimeout(() => {
      resizeTimer = null
      fitSafe()
    }, 30)
  }

  if (typeof ResizeObserver !== 'undefined') {
    observer = new ResizeObserver(scheduleFit)
    observer.observe(container)
  }
  window.addEventListener('resize', scheduleFit)

  const cleanup = () => {
    if (disposed) return
    disposed = true
    if (resizeTimer !== null) {
      window.clearTimeout(resizeTimer)
      resizeTimer = null
    }
    if (reconnectKeyHandler) {
      window.removeEventListener('keydown', reconnectKeyHandler)
      reconnectKeyHandler = null
    }
    observer?.disconnect()
    observer = null
    window.removeEventListener('resize', scheduleFit)
    if (socket) {
      socket.onclose = null
      try {
        socket.close()
      } catch {
        // ignore close errors during unload
      }
      socket = null
    }
    term.dispose()
  }
  window.addEventListener('pagehide', cleanup, { once: true })

  const connect = async () => {
    if (disposed || connecting) return
    connecting = true
    if (socket) {
      socket.onclose = null
      try {
        socket.close()
      } catch {
        // ignore stale socket close errors
      }
      socket = null
    }
    let authToken = ''
    try {
      const resp = await fetch('./token', { credentials: 'same-origin' })
      if (resp.ok) {
        const data = (await resp.json()) as { token?: string }
        if (typeof data.token === 'string') {
          authToken = data.token
        }
      }
    } catch {
      // proceed with empty token
    }
    if (disposed) {
      connecting = false
      return
    }

    const wsUrl = new URL('./ws', window.location.href)
    wsUrl.protocol = wsUrl.protocol === 'https:' ? 'wss:' : 'ws:'
    wsUrl.search = window.location.search

    const ws = new WebSocket(wsUrl.toString(), ['tty'])
    ws.binaryType = 'arraybuffer'

    ws.onopen = () => {
      connecting = false
      if (disposed) {
        ws.close()
        return
      }
      fitSafe()
      const initMsg = JSON.stringify({
        AuthToken: authToken,
        columns: term.cols || 80,
        rows: term.rows || 24,
      })
      ws.send(encoder.encode(initMsg))
      socket = ws
      term.focus()
    }

    ws.onmessage = (event) => {
      const raw = event.data instanceof ArrayBuffer ? new Uint8Array(event.data) : encoder.encode(String(event.data))
      if (raw.length === 0) return
      const cmd = raw[0]
      const payload = raw.subarray(1)
      switch (cmd) {
        case CMD_OUTPUT:
          term.write(payload)
          break
        case CMD_SET_TITLE:
          document.title = decoder.decode(payload)
          break
        case CMD_SET_PREFS:
          try {
            const prefs = JSON.parse(decoder.decode(payload)) as Record<string, unknown>
            for (const [k, v] of Object.entries(prefs)) {
              if (k === 'fontSize' && typeof v === 'number') {
                term.options.fontSize = v
              } else if (k === 'fontFamily' && typeof v === 'string') {
                term.options.fontFamily = v
              } else if (k === 'theme' && v && typeof v === 'object') {
                term.options.theme = v as Record<string, string>
              }
            }
            fitSafe()
          } catch {
            // ignore malformed server preferences
          }
          break
      }
    }

    ws.onclose = () => {
      connecting = false
      if (socket === ws) {
        socket = null
      }
      if (!disposed && !disableReconnect) {
        term.write('\r\n\x1b[33m[shell-gate] Session closed. Press Enter to reconnect.\x1b[0m\r\n')
        const onKey = (ev: KeyboardEvent) => {
          if (ev.key === 'Enter' && !ev.isComposing) {
            window.removeEventListener('keydown', onKey)
            reconnectKeyHandler = null
            void connect()
          }
        }
        reconnectKeyHandler = onKey
        window.addEventListener('keydown', onKey)
      }
    }
  }

  void connect()
}

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', startTerminal, { once: true })
} else {
  startTerminal()
}
