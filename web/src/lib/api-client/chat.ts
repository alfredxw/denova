import { fetchAPI, readErrorMessage, requestJSON } from './client'
import type { AgentAskInteraction, AgentRunTrace, GlobalAgentRunTraceCatalog } from './types'
import type { AgentUIMessage } from '@/lib/agent-ui'
import { projectAPIPath } from './project-scope'

export interface AgentRunTraceExportFile {
  filename: string
  blob: Blob
}

export type AgentCommandDelivery = 'follow_up' | 'steer'
export type AgentRuntimeQueueDelivery = AgentCommandDelivery | 'next_turn'
export type AgentQueuedCommandAction = 'steer_queued' | 'cancel_queued'

export type AgentRuntimeRecoveryActionKind =
  'start_turn' | 'resume' | 'steer' | 'follow_up' | 'next_turn' | 'compact_context' | 'remove_compaction' | 'abort'

/** Public, payload-free identity selected from the server recovery projection. */
export interface AgentRuntimeRecoveryAction {
  /** Opaque authority for one current public Agent recovery action. Attach-only actions omit it. */
  action_id?: string
  kind: AgentRuntimeRecoveryActionKind
  command_id: string
  operation_id: string
}

export interface AgentRuntimeActiveOutput {
  operation_id: string
  cycle: number
  content: string
  thinking: string
  content_truncated?: boolean
  thinking_truncated?: boolean
}

export interface AgentRuntimeQueuedCommand {
  command_id: string
  operation_id: string
  delivery: AgentRuntimeQueueDelivery
  message: string
  message_truncated?: boolean
  steer_requested?: boolean
}

export interface AgentRuntimeOpenTool {
  call_id: string
  name: string
  operation_id: string
  cycle: number
}

export interface AgentRuntimeOperation {
  operation_id: string
  command_id: string
  status: 'succeeded' | 'failed' | 'aborted' | 'interrupted' | string
  reason?: string
  reason_truncated?: boolean
}

export interface ActiveChatTask {
  active: boolean
  status?: string
  /** Exact backend display-stream identity. */
  task_id?: string
  /** Diagnostic-only latest server display cursor. Recovery uses only a checkpoint cursor delivered by the stream. */
  stream_cursor?: number
  /** Durable Agent Runtime journal cursor. Never use this as SSE `after`. */
  cursor?: number
  phase?: 'idle' | 'running' | 'settling' | 'failed' | string
  recovery_paused?: boolean
  runtime_recoverable?: boolean
  stream_attached?: boolean
  recovery_actions?: AgentRuntimeRecoveryAction[]
  active_operation_id?: string
  active_cycle?: number
  active_output?: AgentRuntimeActiveOutput
  queue?: AgentRuntimeQueuedCommand[]
  open_tools?: AgentRuntimeOpenTool[]
  last_operation?: AgentRuntimeOperation
  /** Durable interaction shown even when the display stream must be reattached. */
  pending_ask?: AgentAskInteraction
  pending_asks?: AgentAskInteraction[]
  /** Exact durable pause checkpoint available to the next idle turn. */
  pending_interruption_id?: string
}

export interface AgentCommandReceipt {
  command_id: string
  operation_id: string
  cursor: number
}

export interface AgentRuntimeRecoveryReceipt {
  task_id: string
  status: string
  stream_cursor: number
  cursor: number
  recovery_action: AgentRuntimeRecoveryAction
}

/** Generate the idempotency key reused by one logical command submission. */
export function createAgentCommandID(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') return globalThis.crypto.randomUUID()
  return `agent-command-${Date.now()}-${Math.random().toString(36).slice(2)}`
}

export const DEFAULT_SESSION_MESSAGE_PAGE_SIZE = 100

export interface SessionMessagesPage {
  messages: AgentUIMessage[]
  nextBefore: string
  hasMore: boolean
  total: number
}

export function getGlobalAgentRunTraces(limit = 100, target?: { projectId: string; runId: string }): Promise<GlobalAgentRunTraceCatalog> {
  const query = new URLSearchParams({ limit: String(limit) })
  if (target) {
    query.set('project_id', target.projectId)
    query.set('run_id', target.runId)
  }
  return requestJSON(`/api/agent-runs?${query}`)
}

export async function getAgentRunTrace(projectId: string, id: string): Promise<AgentRunTrace> {
  return requestJSON(projectAPIPath(projectId, `agent-runs/${encodeURIComponent(id)}`))
}

export async function exportAgentRunTrace(projectId: string, id: string): Promise<AgentRunTraceExportFile> {
  const res = await fetchAPI(projectAPIPath(projectId, `agent-runs/${encodeURIComponent(id)}/export`))
  if (!res.ok) throw new Error(await readErrorMessage(res))
  return {
    filename: `${id}.jsonl`,
    blob: await res.blob(),
  }
}

export function downloadAgentRunTrace(file: AgentRunTraceExportFile) {
  const href = URL.createObjectURL(file.blob)
  const link = document.createElement('a')
  link.href = href
  link.download = file.filename
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(href)
}
