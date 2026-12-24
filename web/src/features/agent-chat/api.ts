import type { TimelineStreamEvent } from '@/lib/agent-ui'
import { fetchAPI, jsonHeaders, parseTimelineEventStream, requestJSON, responseAPIError } from '@/lib/api-client/client'
import { projectAPIPath } from '@/lib/api-client/project-scope'

export interface AgentChatSession {
  id: string; custom_agent_id?: string; title: string; created_at: string; updated_at: string
  message_count: number; running: boolean; active: boolean
}

export type AgentChatProjectType = 'book' | 'general' | 'agents'
export type AgentChatProjectStatus = 'available' | 'missing' | 'archived'

export interface AgentChatProject {
  id: string; type: AgentChatProjectType; path: string; name: string; status: AgentChatProjectStatus
  current: boolean; total: number; sessions: AgentChatSession[]; error?: string
}

export interface AgentChatHistoryItem { project_id: string; project_name: string; session: AgentChatSession; excerpt?: string }
export interface AgentChatHistoryPage { items: AgentChatHistoryItem[]; total: number; offset: number; has_more: boolean }
export interface AgentChatActivityBinding { project_id: string; session_id: string }
export interface AgentChatRunRequest { command_id: string; session_id: string; message: string; display_message?: string }
export interface HostDirectorySelection { path: string; canceled: boolean }

const projectsReadsInFlight = new Map<string, Promise<AgentChatProject[]>>()
export const AGENT_CHAT_PROJECT_UPDATED_EVENT = 'nova:agent-chat-project-updated'

const jsonReq = <T = void>(url: string, method: 'POST' | 'PATCH', body: unknown) =>
  requestJSON<T>(url, { method, headers: jsonHeaders, body: JSON.stringify(body) })

export function notifyAgentChatProjectUpdated(projectId: string) {
  if (typeof window !== 'undefined' && projectId.trim()) {
    window.dispatchEvent(new CustomEvent(AGENT_CHAT_PROJECT_UPDATED_EVENT, { detail: { projectId: projectId.trim() } }))
  }
}

/** Read all or one project's conversations without switching the open workspace. */
export function getAgentChatProjects(projectId = ''): Promise<AgentChatProject[]> {
  const id = projectId.trim()
  const inFlight = projectsReadsInFlight.get(id)
  if (inFlight) return inFlight
  const request = requestJSON<{ projects?: AgentChatProject[] }>(`/api/agent-chat/projects${id ? `?${new URLSearchParams({ project_id: id })}` : ''}`)
    .then((data) => (data.projects ?? []).map((p) => ({ ...p, sessions: p.sessions ?? [] })))
    .finally(() => { projectsReadsInFlight.delete(id) })
  projectsReadsInFlight.set(id, request)
  return request
}

export const getAgentChatActivity = (): Promise<AgentChatActivityBinding[]> =>
  requestJSON<{ bindings?: AgentChatActivityBinding[] }>('/api/agent-chat/activity').then((d) => d.bindings ?? [])

export function getAgentChatHistory(options: { query?: string; projectId?: string; offset?: number; limit?: number; signal?: AbortSignal } = {}): Promise<AgentChatHistoryPage> {
  const params = new URLSearchParams()
  if (options.query?.trim()) params.set('query', options.query.trim())
  if (options.projectId?.trim()) params.set('project_id', options.projectId.trim())
  if (options.offset) params.set('offset', String(options.offset))
  if (options.limit) params.set('limit', String(options.limit))
  return requestJSON<AgentChatHistoryPage>(`/api/agent-chat/history${params.size ? `?${params}` : ''}`, { signal: options.signal })
    .then((page) => ({ ...page, items: page.items ?? [] }))
}

export async function exportAgentChatMarkdown(projectId: string, sessionId: string): Promise<void> {
  const response = await fetchAPI(`${projectAPIPath(projectId, 'agent-chat/session/export')}?${new URLSearchParams({ session_id: sessionId })}`)
  if (!response.ok) throw await responseAPIError(response)
  const href = URL.createObjectURL(await response.blob())
  const link = Object.assign(document.createElement('a'), { href, download: `${sessionId}.md` })
  document.body.appendChild(link); link.click(); link.remove()
  window.setTimeout(() => URL.revokeObjectURL(href), 0)
}

export const createAgentChatSession = (projectId: string, title = '', customAgentId?: string) =>
  jsonReq<AgentChatSession>(projectAPIPath(projectId, 'agent-chat/sessions'), 'POST', { title, ...(customAgentId !== undefined ? { custom_agent_id: customAgentId } : {}) })

export const branchAgentChatSession = (projectId: string, sessionId: string, messageId: string, title = '') =>
  jsonReq<AgentChatSession>(projectAPIPath(projectId, 'agent-chat/sessions/branch'), 'POST', { session_id: sessionId, message_id: messageId, ...(title.trim() ? { title: title.trim() } : {}) })

export async function runAgentChatStream(projectId: string, request: AgentChatRunRequest): Promise<ReadableStream<TimelineStreamEvent>> {
  const response = await fetchAPI(projectAPIPath(projectId, 'agent-chat/chat'), { method: 'POST', headers: jsonHeaders, body: JSON.stringify(request) })
  if (!response.ok) throw await responseAPIError(response)
  if (!response.body) throw new Error('Project Agent response has no body')
  return parseTimelineEventStream(response.body)
}

export const renameAgentChatSession = (projectId: string, sessionId: string, title: string) =>
  jsonReq(projectAPIPath(projectId, 'agent-chat/sessions/rename'), 'POST', { session_id: sessionId, title })
export const deleteAgentChatSession = (projectId: string, sessionId: string) =>
  jsonReq(projectAPIPath(projectId, 'agent-chat/sessions/delete'), 'POST', { session_id: sessionId })
export const selectAgentChatProjectDirectory = (initialPath = ''): Promise<HostDirectorySelection> =>
  window.denovaDesktop ? window.denovaDesktop.chooseDirectory(initialPath) : requestJSON<HostDirectorySelection>('/api/host/dialogs/directory', { method: 'POST', headers: jsonHeaders, body: JSON.stringify({ initial_path: initialPath }), timeoutMs: 0 })
export const addAgentChatProject = (path: string) => jsonReq<AgentChatProject>('/api/agent-chat/projects', 'POST', { path })
export const renameAgentChatProject = (projectId: string, name: string) => jsonReq<AgentChatProject>(`/api/agent-chat/projects/${encodeURIComponent(projectId)}`, 'PATCH', { name })
export const relinkAgentChatProject = (projectId: string, path: string) => jsonReq<AgentChatProject>(`/api/agent-chat/projects/${encodeURIComponent(projectId)}`, 'PATCH', { path })
export const archiveAgentChatProject = (projectId: string): Promise<void> => requestJSON(`/api/agent-chat/projects/${encodeURIComponent(projectId)}`, { method: 'DELETE' }).then(() => undefined)
export const reorderAgentChatProjects = (projectIds: string[]) => jsonReq('/api/agent-chat/projects/reorder', 'POST', { project_ids: projectIds })
