import { queryOptions, useQuery } from '@tanstack/react-query'
import { APIError, jsonHeaders, requestJSON } from '@/lib/api-client/client'
import { queryClient } from '@/lib/query-client'

export interface RemoteAccessStatus { local: boolean; authenticated: boolean; lan_url?: string }

export const REMOTE_ACCESS_TIMEOUT_MS = 6_000

// Retain a scanned pairing token in memory across transient connectivity retries
// after scrubbing it from window.location.hash, clearing it once authenticated or
// rejected by the server (401).
let pendingPairToken: string | null = null
let activeProbeController: AbortController | null = null

function takePairToken(): string | null {
  const hash = new URLSearchParams(window.location.hash.slice(1))
  const token = hash.get('pair')
  if (token !== null) {
    hash.delete('pair')
    const remaining = hash.toString()
    window.history.replaceState(null, '', `${window.location.pathname}${window.location.search}${remaining ? `#${remaining}` : ''}`)
    pendingPairToken = token
  }
  return pendingPairToken
}

export function clearPendingPairToken() {
  pendingPairToken = null
}

/** Aborts a hung cold-start connectivity probe without triggering StrictMode query cancellation. */
export function abortRemoteAccessProbe() {
  activeProbeController?.abort(new DOMException('Connectivity changed', 'AbortError'))
  activeProbeController = null
}

// Authentication completes before the workbench mounts; omitting TanStack Query's
// unmount signal preserves query coalescing so React StrictMode never consumes a
// one-use connection link twice.
export const remoteAccessQuery = queryOptions({
  queryKey: ['remote-access'],
  staleTime: Infinity,
  retry: false,
  queryFn: async ({ client }): Promise<RemoteAccessStatus> => {
    const token = takePairToken()
    const probe = new AbortController()
    activeProbeController = probe
    try {
      // Retry only fast transport failures (status 0) once; never double a 6s timeout
      // or invalid-response failure, and never auto-replay a one-use pairing POST.
      const status = await client.fetchQuery({
        queryKey: ['remote-access-status'], staleTime: 0, gcTime: 0,
        retry: (failureCount, error) => failureCount < 1 && error instanceof APIError && error.status === 0,
        queryFn: () => requestJSON<RemoteAccessStatus>('/api/auth/status', {
          cache: 'no-store',
          signal: probe.signal,
          timeoutMs: REMOTE_ACCESS_TIMEOUT_MS,
        }),
      })
      if (status.authenticated || token === null) {
        pendingPairToken = null
        return status
      }
      try {
        const paired = await requestJSON<RemoteAccessStatus>('/api/auth/pair', {
          method: 'POST', headers: jsonHeaders, body: JSON.stringify({ token }),
          signal: probe.signal, timeoutMs: REMOTE_ACCESS_TIMEOUT_MS,
        })
        pendingPairToken = null
        return paired
      } catch (error) {
        if (error instanceof APIError && error.status === 401) pendingPairToken = null
        throw error
      }
    } finally {
      if (activeProbeController === probe) activeProbeController = null
    }
  },
})

/** Reuse the access check completed by RemoteAccessGate before mounting the workbench. */
export const useLocalAccess = () => useQuery(remoteAccessQuery).data?.local === true
/** Synchronous form for request guards outside React render scope. */
export const remoteAccessIsLocal = () => queryClient.getQueryData<RemoteAccessStatus>(remoteAccessQuery.queryKey)?.local === true

export async function loginRemoteAccess(username: string, password: string): Promise<RemoteAccessStatus> {
  const status = await requestJSON<RemoteAccessStatus>('/api/auth/login', { method: 'POST', headers: jsonHeaders, body: JSON.stringify({ username, password }) })
  pendingPairToken = null
  return status
}
export const createConnectionLink = (): Promise<{ url: string; expires_in: number }> => requestJSON('/api/auth/link', { method: 'POST' })
export async function logoutRemoteAccess(): Promise<void> {
  pendingPairToken = null
  await requestJSON('/api/auth/logout', { method: 'POST' })
  // Reload retires active streams and removes private in-memory query data.
  window.location.reload()
}
