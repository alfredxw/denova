import type { AgentUIMessage } from '@/lib/agent-ui'
import { fetchAPI, readErrorMessage, requestJSON, sendJSON } from './client'
import { projectAPIPath, projectResourceTarget, resourceTargetKey, type ResourceTarget } from './project-scope'
import type {
  AgentAskInteraction, AgentRunTrace, AutomationExecutionTarget, AutomationInboxItem, AutomationRunRecord,
  AutomationTask, AutomationTaskDefinition, AutomationTaskTemplate, AutomationTaskUpdate, AutomationTriggerEvidence,
  GlobalAgentRunTraceCatalog, SkillCreateMetadata, SkillDocument, SkillFileDocument, SkillPreferenceChange, SkillScope, SkillSnapshot,
} from './types'

export * from './types'
export * from './client'
export * from './project-scope'
export * from './workspace'
export * from './project-book'
export * from './project-files'
export * from './lore'
export * from './autosave-conflicts'
export * from './versions'
export * from './comments'
export * from './inline-edit'

// --- Chat & Agent Run Traces ---
export interface AgentRunTraceExportFile { filename: string; blob: Blob }
export type AgentCommandDelivery = 'follow_up' | 'steer'
export type AgentRuntimeQueueDelivery = AgentCommandDelivery | 'next_turn'
export type AgentQueuedCommandAction = 'steer_queued' | 'cancel_queued'
export type AgentRuntimeRecoveryActionKind = 'start_turn' | 'resume' | 'steer' | 'follow_up' | 'next_turn' | 'compact_context' | 'remove_compaction' | 'abort'
export interface AgentRuntimeRecoveryAction { action_id?: string; kind: AgentRuntimeRecoveryActionKind; command_id: string; operation_id: string }
export interface AgentRuntimeActiveOutput { operation_id: string; cycle: number; content: string; thinking: string; content_truncated?: boolean; thinking_truncated?: boolean }
export interface AgentRuntimeQueuedCommand { command_id: string; operation_id: string; delivery: AgentRuntimeQueueDelivery; message: string; message_truncated?: boolean; steer_requested?: boolean }
export interface AgentRuntimeOpenTool { call_id: string; name: string; operation_id: string; cycle: number }
export interface AgentRuntimeOperation { operation_id: string; command_id: string; status: 'succeeded' | 'failed' | 'aborted' | 'interrupted' | string; reason?: string; reason_truncated?: boolean }
export interface ActiveChatTask {
  active: boolean; status?: string; task_id?: string; stream_cursor?: number; cursor?: number
  phase?: 'idle' | 'running' | 'settling' | 'failed' | string
  recovery_paused?: boolean; runtime_recoverable?: boolean; stream_attached?: boolean
  recovery_actions?: AgentRuntimeRecoveryAction[]; active_operation_id?: string; active_cycle?: number
  active_output?: AgentRuntimeActiveOutput; queue?: AgentRuntimeQueuedCommand[]; open_tools?: AgentRuntimeOpenTool[]
  last_operation?: AgentRuntimeOperation; pending_ask?: AgentAskInteraction; pending_asks?: AgentAskInteraction[]; pending_interruption_id?: string
}
export interface AgentCommandReceipt { command_id: string; operation_id: string; cursor: number }
export interface AgentRuntimeRecoveryReceipt { task_id: string; status: string; stream_cursor: number; cursor: number; recovery_action: AgentRuntimeRecoveryAction }
export interface SessionMessagesPage { messages: AgentUIMessage[]; nextBefore: string; hasMore: boolean; total: number }

export const createAgentCommandID = () =>
  (typeof globalThis.crypto?.randomUUID === 'function' ? globalThis.crypto.randomUUID() : `agent-command-${Date.now()}-${Math.random().toString(36).slice(2)}`)
export function getGlobalAgentRunTraces(limit = 100, target?: { projectId: string; runId: string }): Promise<GlobalAgentRunTraceCatalog> {
  const q = new URLSearchParams({ limit: String(limit), ...(target ? { project_id: target.projectId, run_id: target.runId } : {}) })
  return requestJSON(`/api/agent-runs?${q}`)
}
export const getAgentRunTrace = (projectId: string, id: string) => requestJSON<AgentRunTrace>(projectAPIPath(projectId, `agent-runs/${encodeURIComponent(id)}`))
export async function exportAgentRunTrace(projectId: string, id: string): Promise<AgentRunTraceExportFile> {
  const res = await fetchAPI(projectAPIPath(projectId, `agent-runs/${encodeURIComponent(id)}/export`))
  if (!res.ok) throw new Error(await readErrorMessage(res))
  return { filename: `${id}.jsonl`, blob: await res.blob() }
}
export function downloadAgentRunTrace(file: AgentRunTraceExportFile) {
  const href = URL.createObjectURL(file.blob)
  const link = Object.assign(document.createElement('a'), { href, download: file.filename })
  document.body.appendChild(link); link.click(); link.remove(); URL.revokeObjectURL(href)
}

// --- Skills ---
export interface SkillSaveTarget { scope: SkillScope; name: string }
export type SkillCatalogTarget = ResourceTarget
export const projectSkillTarget = (projectId: string): SkillCatalogTarget => projectResourceTarget(projectId)
export const skillCatalogTargetKey = (target: SkillCatalogTarget): string => resourceTargetKey(target)
const skillsPath = (target: SkillCatalogTarget, suffix = '') => (target.kind === 'project' ? projectAPIPath(target.projectId, `skills${suffix}`) : `/api/skills${suffix}`)

export async function getSkills(target: SkillCatalogTarget): Promise<SkillSnapshot> {
  const d = await requestJSON<SkillSnapshot>(skillsPath(target))
  return { scopes: d.scopes || [], skills: d.skills || [], shared_enabled: d.shared_enabled ?? false }
}
export const setSkillPreference = (target: SkillCatalogTarget, change: SkillPreferenceChange) => sendJSON<SkillSnapshot>(skillsPath(target, '/preferences'), 'PATCH', change)
export async function getSkillDocument(target: SkillCatalogTarget, scope: SkillScope, name: string): Promise<SkillDocument> {
  const d = await requestJSON<SkillDocument>(`${skillsPath(target, '/document')}?${new URLSearchParams({ scope, name })}`)
  return { ...d, files: d.files || [] }
}
export const getSkillFileDocument = (target: SkillCatalogTarget, scope: SkillScope, name: string, path: string) =>
  requestJSON<SkillFileDocument>(`${skillsPath(target, '/file')}?${new URLSearchParams({ scope, name, path })}`)
export const createSkill = (target: SkillCatalogTarget, scope: SkillScope, name: string, description = '', agents: string[] = [], metadata: SkillCreateMetadata = {}) =>
  sendJSON<SkillDocument>(skillsPath(target), 'POST', { scope, name, description, agents, category: metadata.category, capabilities: metadata.capabilities })
export async function saveSkillDocument(catalogTarget: SkillCatalogTarget, scope: SkillScope, name: string, content: string, target?: SkillSaveTarget, baseRevision?: string): Promise<SkillDocument> {
  const d = await sendJSON<SkillDocument>(skillsPath(catalogTarget, '/document'), 'PUT', { scope, name, content, target_scope: target?.scope, target_name: target?.name, base_revision: baseRevision })
  return { ...d, files: d.files || [] }
}
export const saveSkillFileDocument = (target: SkillCatalogTarget, scope: SkillScope, name: string, path: string, content: string, baseRevision?: string) =>
  sendJSON<SkillFileDocument>(skillsPath(target, '/file'), 'PUT', { scope, name, path, content, base_revision: baseRevision })
export const deleteSkillDocument = async (target: SkillCatalogTarget, scope: SkillScope, name: string): Promise<void> => {
  await sendJSON(`${skillsPath(target, '/document')}?${new URLSearchParams({ scope, name })}`, 'DELETE')
}

// --- Automations ---
export interface AutomationProjectCatalog { project_id: string; tasks: AutomationTask[]; inbox: AutomationInboxItem[]; error?: string }
function automationProjectQuery(target: AutomationExecutionTarget): string {
  if (target.kind !== 'workspace' || (!target.project_id?.trim() && !target.workspace?.trim())) throw new Error('Automation requires a current Project')
  return new URLSearchParams({ ...(target.project_id ? { project_id: target.project_id } : {}), ...(target.workspace ? { workspace: target.workspace } : {}) }).toString()
}
export const getAutomationCatalog = async () => (await requestJSON<{ projects: AutomationProjectCatalog[] }>('/api/automations/catalog')).projects
export const getAutomationTemplates = async (locale: string) => (await requestJSON<{ templates: AutomationTaskTemplate[] }>(`/api/automations/templates?locale=${encodeURIComponent(locale)}`)).templates || []
export const createAutomation = (d: AutomationTaskDefinition) => sendJSON<AutomationTask>('/api/automations', 'POST', {
  scope: d.scope, target: d.target, enabled: d.enabled, name: d.name, template: d.template, prompt: d.prompt,
  model_profile_id: d.model_profile_id, schedule: d.schedule, triggers: d.triggers, session_strategy: d.session_strategy,
} satisfies AutomationTaskDefinition)
export const getAutomationInbox = async (target: AutomationExecutionTarget) => (await requestJSON<{ items: AutomationInboxItem[] }>(`/api/automations/inbox?${automationProjectQuery(target)}`)).items || []
export const checkAutomation = async (id: string) => (await sendJSON<{ items: AutomationInboxItem[] }>(`/api/automations/${encodeURIComponent(id)}/check`, 'POST', undefined, { timeoutMs: 0 })).items || []
export const dismissAutomationInboxItem = (id: string) => sendJSON<AutomationInboxItem>(`/api/automations/inbox/${encodeURIComponent(id)}/dismiss`, 'POST')
export const markAutomationInboxItemRead = (id: string) => sendJSON<AutomationInboxItem>(`/api/automations/inbox/${encodeURIComponent(id)}/read`, 'POST')
export const updateAutomation = (id: string, task: AutomationTaskUpdate) => sendJSON<AutomationTask>(`/api/automations/${encodeURIComponent(id)}`, 'PATCH', task)
export const deleteAutomation = async (id: string): Promise<void> => { await sendJSON(`/api/automations/${encodeURIComponent(id)}`, 'DELETE') }
export const startAutomationRun = async (id: string, commandId?: string, triggerEvidence: AutomationTriggerEvidence[] = []) =>
  (await sendJSON<{ run: AutomationRunRecord }>(`/api/automations/${encodeURIComponent(id)}/run`, 'POST', { command_id: commandId || '', trigger_evidence: triggerEvidence })).run
