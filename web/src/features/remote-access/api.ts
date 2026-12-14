import { queryOptions, useQuery } from '@tanstack/react-query'
import { jsonHeaders, requestJSON } from '@/lib/api-client/client'
import { queryClient } from '@/lib/query-client'

export interface RemoteAccessStatus { local: boolean; authenticated: boolean; lan_url?: string }

// Authentication completes before the workbench mounts; query coalescing also
// prevents React StrictMode from consuming a one-use connection link twice.
export const remoteAccessQuery = queryOptions({
  queryKey: ['remote-access'],
  staleTime: Infinity,
  retry: false,
  queryFn: async ({ client }): Promise<RemoteAccessStatus> => {
    const hash = new URLSearchParams(window.location.hash.slice(1))
    const token = hash.get('pair')
    if (token !== null) {
      hash.delete('pair')
      const remaining = hash.toString()
      window.history.replaceState(null, '', `${window.location.pathname}${window.location.search}${remaining ? `#${remaining}` : ''}`)
    }
    // Reuse normal query retry for the status read only; never replay a one-use pairing POST.
    const status = await client.fetchQuery({
      queryKey: ['remote-access-status'], staleTime: 0, gcTime: 0,
      queryFn: () => requestJSON<RemoteAccessStatus>('/api/auth/status', { cache: 'no-store' }),
    })
    if (status.authenticated || token === null) return status
    return requestJSON('/api/auth/pair', { method: 'POST', headers: jsonHeaders, body: JSON.stringify({ token }) })
  },
})

/** Reuse the access check completed by RemoteAccessGate before mounting the workbench. */
export const useLocalAccess = () => useQuery(remoteAccessQuery).data?.local === true
/** Synchronous form for request guards outside React render scope. */
export const remoteAccessIsLocal = () => queryClient.getQueryData<RemoteAccessStatus>(remoteAccessQuery.queryKey)?.local === true

export const loginRemoteAccess = (username: string, password: string): Promise<RemoteAccessStatus> =>
  requestJSON('/api/auth/login', { method: 'POST', headers: jsonHeaders, body: JSON.stringify({ username, password }) })
export const createConnectionLink = (): Promise<{ url: string; expires_in: number }> => requestJSON('/api/auth/link', { method: 'POST' })
export async function logoutRemoteAccess(): Promise<void> {
  await requestJSON('/api/auth/logout', { method: 'POST' })
  // Reload retires active streams and removes private in-memory query data.
  window.location.reload()
}
