const STORAGE_PREFIX = 'nova.writingAgent.activeSession.v1:'
const storageKey = (projectId: string, scope: string) =>
  scope.trim() ? `${STORAGE_PREFIX}${encodeURIComponent(scope.trim())}:${projectId}` : `${STORAGE_PREFIX}${projectId}`

export const readAgentChatActiveSession = (projectId: string, preferenceScope = '') =>
  (typeof window === 'undefined' ? '' : window.localStorage.getItem(storageKey(projectId, preferenceScope)) || '')

export function writeAgentChatActiveSession(projectId: string, sessionId: string, preferenceScope = '') {
  if (typeof window !== 'undefined') window.localStorage.setItem(storageKey(projectId, preferenceScope), sessionId)
}
