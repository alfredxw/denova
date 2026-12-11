import type { TimelineStreamEvent } from '@/lib/agent-ui'
import { fetchAPI, jsonHeaders, parseTimelineEventStream, requestJSON, responseAPIError } from '@/lib/api-client/client'
import { projectAPIPath } from '@/lib/api-client/project-scope'

export interface AgentChatSession {
  id: string
  custom_agent_id?: string
  title: string
  created_at: string
  updated_at: string
  message_count: number
  /** This exact conversation has a task running; other conversations remain available. */
  running: boolean
  active: boolean
}

export type AgentChatProjectType = 'book' | 'general' | 'agents'
export type AgentChatProjectStatus = 'available' | 'missing' | 'archived'

/** One user-managed Project with its conversations. */
export interface AgentChatProject {
  id: string
  type: AgentChatProjectType
  path: string
  name: string
  status: AgentChatProjectStatus
  /** Marks the workspace the backend currently has open. */
  current: boolean
  /** Conversation count before the backend truncated the list. */
  total: number
  sessions: AgentChatSession[]
  /** Per-project read failure; one broken book must not blank the tree. */
  error?: string
}

export interface AgentChatHistoryItem {
  project_id: string
  project_name: string
  session: AgentChatSession
  excerpt?: string
}

export interface AgentChatHistoryPage {
  items: AgentChatHistoryItem[]
  total: number
  offset: number
  has_more: boolean
}

export interface AgentChatActivityBinding {
  project_id: string
  session_id: string
}

export interface AgentChatRunRequest {
  command_id: string
  session_id: string
  message: string
  display_message?: string
}

export interface HostDirectorySelection {
  path: string
  canceled: boolean
}

const projectsReadsInFlight = new Map<string, Promise<AgentChatProject[]>>()
export const AGENT_CHAT_PROJECT_UPDATED_EVENT = 'nova:agent-chat-project-updated'

export function notifyAgentChatProjectUpdated(projectId: string) {
  if (typeof window === 'undefined' || !projectId.trim()) return
  window.dispatchEvent(new CustomEvent(AGENT_CHAT_PROJECT_UPDATED_EVENT, { detail: { projectId: projectId.trim() } }))
}

/** Read all or one project's conversations without switching the open workspace. */
export function getAgentChatProjects(projectId = ''): Promise<AgentChatProject[]> {
  const id = projectId.trim()
  const inFlight = projectsReadsInFlight.get(id)
  if (inFlight) return inFlight
  const suffix = id ? `?${new URLSearchParams({ project_id: id })}` : ''
  const request = requestJSON<{ projects?: AgentChatProject[] }>(`/api/agent-chat/projects${suffix}`)
    .then((data) =>
      (data.projects ?? []).map((project) => ({
        ...project,
        sessions: project.sessions ?? [],
      })),
    )
    .finally(() => {
      projectsReadsInFlight.delete(id)
    })
  projectsReadsInFlight.set(id, request)
  return request
}

/** Read only running conversation identities; no project or journal metadata is scanned. */
export function getAgentChatActivity(): Promise<AgentChatActivityBinding[]> {
  return requestJSON<{ bindings?: AgentChatActivityBinding[] }>('/api/agent-chat/activity').then((data) => data.bindings ?? [])
}

/** Search titles and saved visible messages without switching the foreground workspace. */
export function getAgentChatHistory(
  options: {
    query?: string
    projectId?: string
    offset?: number
    limit?: number
    signal?: AbortSignal
  } = {},
): Promise<AgentChatHistoryPage> {
  const params = new URLSearchParams()
  const query = options.query?.trim()
  const projectId = options.projectId?.trim()
  if (query) params.set('query', query)
  if (projectId) params.set('project_id', projectId)
  if (options.offset) params.set('offset', String(options.offset))
  if (options.limit) params.set('limit', String(options.limit))
  const suffix = params.size > 0 ? `?${params.toString()}` : ''
  return requestJSON<AgentChatHistoryPage>(`/api/agent-chat/history${suffix}`, {
    signal: options.signal,
  }).then((page) => ({ ...page, items: page.items ?? [] }))
}

/** Downloads the saved visible transcript without opening or switching its session. */
export async function exportAgentChatMarkdown(projectId: string, sessionId: string): Promise<void> {
  const params = new URLSearchParams({ session_id: sessionId })
  const response = await fetchAPI(`${projectAPIPath(projectId, 'agent-chat/session/export')}?${params}`)
  if (!response.ok) throw await responseAPIError(response)
  const href = URL.createObjectURL(await response.blob())
  const link = document.createElement('a')
  link.href = href
  link.download = `${sessionId}.md`
  document.body.appendChild(link)
  link.click()
  link.remove()
  window.setTimeout(() => URL.revokeObjectURL(href), 0)
}

/** Create a conversation inside any project, open or not. */
export async function createAgentChatSession(
  projectId: string,
  title = '',
  customAgentId?: string,
): Promise<AgentChatSession> {
  return requestJSON<AgentChatSession>(projectAPIPath(projectId, 'agent-chat/sessions'), {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({
      title,
      ...(customAgentId !== undefined ? { custom_agent_id: customAgentId } : {}),
    }),
  })
}

/** Create a new independent conversation branching from one completed canonical reply. */
export async function branchAgentChatSession(
  projectId: string,
  sessionId: string,
  messageId: string,
  title = '',
): Promise<AgentChatSession> {
  return requestJSON<AgentChatSession>(projectAPIPath(projectId, 'agent-chat/sessions/branch'), {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({
      session_id: sessionId,
      message_id: messageId,
      ...(title.trim() ? { title: title.trim() } : {}),
    }),
  })
}

/** Start a turn in a Project Agent conversation and return its typed timeline stream. */
export async function runAgentChatStream(projectId: string, request: AgentChatRunRequest): Promise<ReadableStream<TimelineStreamEvent>> {
  const response = await fetchAPI(projectAPIPath(projectId, 'agent-chat/chat'), {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify(request),
  })
  if (!response.ok) throw await responseAPIError(response)
  if (!response.body) throw new Error('Project Agent response has no body')
  return parseTimelineEventStream(response.body)
}

export async function renameAgentChatSession(projectId: string, sessionId: string, title: string): Promise<void> {
  await requestJSON(projectAPIPath(projectId, 'agent-chat/sessions/rename'), {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({
      session_id: sessionId,
      title,
    }),
  })
}

export async function deleteAgentChatSession(projectId: string, sessionId: string): Promise<void> {
  await requestJSON(projectAPIPath(projectId, 'agent-chat/sessions/delete'), {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ session_id: sessionId }),
  })
}

/** Open the folder chooser on the machine running Denova. */
export async function selectAgentChatProjectDirectory(initialPath = ''): Promise<HostDirectorySelection> {
  if (window.denovaDesktop) return window.denovaDesktop.chooseDirectory(initialPath)
  return requestJSON<HostDirectorySelection>('/api/host/dialogs/directory', {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ initial_path: initialPath }),
  })
}

/** Register a folder; the backend derives its name and Book/General behavior. */
export async function addAgentChatProject(path: string): Promise<AgentChatProject> {
  return requestJSON<AgentChatProject>('/api/agent-chat/projects', {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ path }),
  })
}

export async function renameAgentChatProject(projectId: string, name: string): Promise<AgentChatProject> {
  return requestJSON<AgentChatProject>(`/api/agent-chat/projects/${encodeURIComponent(projectId)}`, {
    method: 'PATCH',
    headers: jsonHeaders,
    body: JSON.stringify({ name }),
  })
}

export async function relinkAgentChatProject(projectId: string, path: string): Promise<AgentChatProject> {
  return requestJSON<AgentChatProject>(`/api/agent-chat/projects/${encodeURIComponent(projectId)}`, {
    method: 'PATCH',
    headers: jsonHeaders,
    body: JSON.stringify({ path }),
  })
}

export async function archiveAgentChatProject(projectId: string): Promise<void> {
  await requestJSON(`/api/agent-chat/projects/${encodeURIComponent(projectId)}`, { method: 'DELETE' })
}

export async function reorderAgentChatProjects(projectIds: string[]): Promise<void> {
  await requestJSON('/api/agent-chat/projects/reorder', {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ project_ids: projectIds }),
  })
}
