import { afterEach, expect, it, vi } from 'vitest'

const terminal = vi.hoisted(() => ({
  cols: 80,
  rows: 24,
  onResize: undefined as ((dims: { cols: number; rows: number }) => void) | undefined,
}))

vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    get cols() { return terminal.cols }
    get rows() { return terminal.rows }
    loadAddon() {}
    open() {}
    onData() {}
    onBinary() {}
    onTitleChange() {}
    focus() {}
    onResize(cb: typeof terminal.onResize) { terminal.onResize = cb }
  },
}))
vi.mock('@xterm/addon-fit', () => ({
  FitAddon: class {
    fit() {
      if (!terminal.onResize) return
      terminal.cols = 112
      terminal.rows = 32
      terminal.onResize({ cols: terminal.cols, rows: terminal.rows })
    }
  },
}))
vi.mock('@xterm/addon-web-links', () => ({ WebLinksAddon: class {} }))

class Socket {
  static OPEN = 1
  static current: Socket | undefined
  readyState = 0
  onopen?: () => void
  frames: string[] = []

  constructor() { Socket.current = this }
  send(frame: Uint8Array) { this.frames.push(new TextDecoder().decode(frame)) }
  open() {
    this.readyState = Socket.OPEN
    this.onopen?.()
  }
}

afterEach(() => {
  vi.unstubAllGlobals()
  document.body.textContent = ''
})

it('initializes the session before forwarding a synchronous resize', async () => {
  document.body.innerHTML = '<div id="terminal-container"></div>'
  vi.stubGlobal('WebSocket', Socket)
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: true, json: async () => ({ token: '' }) }))
  await import('./pty-terminal')
  await vi.waitFor(() => expect(Socket.current).toBeDefined())

  const socket = Socket.current!
  socket.open()
  expect(socket.frames).toEqual([JSON.stringify({ AuthToken: '', columns: 112, rows: 32 })])

  terminal.onResize?.({ cols: 120, rows: 35 })
  expect(socket.frames[1]).toBe(`1${JSON.stringify({ columns: 120, rows: 35 })}`)
})
