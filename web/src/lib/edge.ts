import type { Edge } from '../types'

export const EDGE_PREF_KEY = 'shellgate_edge'
export const PROBE_TIMEOUT_MS = 3000

export async function probeEdge(origin: string, timeoutMs = PROBE_TIMEOUT_MS): Promise<number | null> {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), timeoutMs)
  const started = performance.now()
  try {
    const response = await fetch(`${origin}/api/edge-probe`, {
      method: 'GET',
      mode: 'cors',
      cache: 'no-store',
      credentials: 'omit',
      signal: controller.signal,
    })
    if (!response.ok) return null
    return performance.now() - started
  } catch {
    return null
  } finally {
    clearTimeout(timer)
  }
}

export function validEdgeOrigin(edge: Pick<Edge, 'host' | 'origin'>): string | null {
  const raw = edge.origin || `https://${edge.host}`
  try {
    const parsed = new URL(raw)
    if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') return null
    if (parsed.username || parsed.password || parsed.pathname !== '/' || parsed.search || parsed.hash) return null
    return parsed.origin
  } catch {
    return null
  }
}

export async function chooseEdge(edges: Edge[], preferred: string | null): Promise<string | null> {
  const preferredEdge = preferred ? edges.find((edge) => edge.host === preferred) : undefined
  if (preferredEdge) {
    const origin = validEdgeOrigin(preferredEdge)
    if (origin && (await probeEdge(origin)) !== null) return preferredEdge.host
  }
  const candidates = edges.filter((edge) => edge.host !== preferredEdge?.host)
  const results = await Promise.all(
    candidates.map(async (edge) => {
      const origin = validEdgeOrigin(edge)
      return {
        host: edge.host,
        ms: origin ? await probeEdge(origin) : null,
      }
    }),
  )
  let best: { host: string; ms: number } | null = null
  for (const result of results) {
    if (result.ms !== null && (!best || result.ms < best.ms)) best = { host: result.host, ms: result.ms }
  }
  return best?.host ?? null
}
