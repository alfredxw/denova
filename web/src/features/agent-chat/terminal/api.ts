import { jsonHeaders, requestJSON } from '@/lib/api-client/client'
import { projectAPIPath } from '@/lib/api-client/project-scope'
import type { TerminalCommandProfile } from '../types'

export interface TerminalSessionInfo {
  id: string
  owner_tab_id: string
  profile_id: string
  title: string
  command: string
  args: string[]
  cwd: string
  project_id: string
  workspace: string
  cols: number
  rows: number
  created_at: string
  attached: number
  exited: boolean
  exit_code: number
  exit_error?: string
  token: string
}

export interface TerminalRuntimeStatus {
  enabled: boolean
  shell: string
  commands: TerminalCommandProfile[]
  default_cwd: string
  max_sessions: number
  scrollback_kb: number
  sessions: TerminalSessionInfo[]
}

export interface CreateTerminalSessionRequest {
  owner_tab_id: string
  profile_id: string
  title?: string
  cols: number
  rows: number
}

export const getTerminalRuntimeStatus = () => requestJSON<TerminalRuntimeStatus>('/api/terminal/sessions')

export const createTerminalSession = (projectId: string, request: CreateTerminalSessionRequest) =>
  requestJSON<TerminalSessionInfo>(projectAPIPath(projectId, 'terminal/sessions'), { method: 'POST', headers: jsonHeaders, body: JSON.stringify(request) })

export const closeTerminalSession = (id: string): Promise<void> =>
  requestJSON(`/api/terminal/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' }).then(() => undefined)

export function terminalAttachURL(id: string, token: string): string {
  const origin = window.denovaDesktop?.backendOrigin || window.location.origin
  return `${origin.replace(/^http/, 'ws')}/api/terminal/sessions/${encodeURIComponent(id)}/attach?token=${encodeURIComponent(token)}`
}
