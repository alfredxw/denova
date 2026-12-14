import { requestJSON, sendJSON } from './client'
import type {
  AutomationExecutionTarget, AutomationInboxItem, AutomationRunRecord, AutomationTask,
  AutomationTaskDefinition, AutomationTaskTemplate, AutomationTaskUpdate, AutomationTriggerEvidence,
} from './types'

/** One read-only result per Project, including local failures. */
export interface AutomationProjectCatalog { project_id: string; tasks: AutomationTask[]; inbox: AutomationInboxItem[]; error?: string }

function automationProjectQuery(target: AutomationExecutionTarget): string {
  if (target.kind !== 'workspace' || (!target.project_id?.trim() && !target.workspace?.trim())) throw new Error('Automation requires a current Project')
  const params = new URLSearchParams()
  if (target.project_id) params.set('project_id', target.project_id)
  if (target.workspace) params.set('workspace', target.workspace)
  return params.toString()
}

export const getAutomationCatalog = async () => (await requestJSON<{ projects: AutomationProjectCatalog[] }>('/api/automations/catalog')).projects
export const getAutomationTemplates = async (locale: string) =>
  (await requestJSON<{ templates: AutomationTaskTemplate[] }>(`/api/automations/templates?locale=${encodeURIComponent(locale)}`)).templates || []

export function createAutomation(d: AutomationTaskDefinition): Promise<AutomationTask> {
  return sendJSON('/api/automations', 'POST', {
    scope: d.scope, target: d.target, enabled: d.enabled, name: d.name, template: d.template,
    prompt: d.prompt, model_profile_id: d.model_profile_id, schedule: d.schedule, triggers: d.triggers, session_strategy: d.session_strategy,
  } satisfies AutomationTaskDefinition)
}

export const getAutomationInbox = async (target: AutomationExecutionTarget) =>
  (await requestJSON<{ items: AutomationInboxItem[] }>(`/api/automations/inbox?${automationProjectQuery(target)}`)).items || []
export const checkAutomation = async (id: string) =>
  (await sendJSON<{ items: AutomationInboxItem[] }>(`/api/automations/${encodeURIComponent(id)}/check`, 'POST')).items || []
export const dismissAutomationInboxItem = (id: string) => sendJSON<AutomationInboxItem>(`/api/automations/inbox/${encodeURIComponent(id)}/dismiss`, 'POST')
export const markAutomationInboxItemRead = (id: string) => sendJSON<AutomationInboxItem>(`/api/automations/inbox/${encodeURIComponent(id)}/read`, 'POST')
export const updateAutomation = (id: string, task: AutomationTaskUpdate) => sendJSON<AutomationTask>(`/api/automations/${encodeURIComponent(id)}`, 'PATCH', task)
export const deleteAutomation = async (id: string): Promise<void> => { await sendJSON(`/api/automations/${encodeURIComponent(id)}`, 'DELETE') }
export const startAutomationRun = async (id: string, commandId?: string, triggerEvidence: AutomationTriggerEvidence[] = []) =>
  (await sendJSON<{ run: AutomationRunRecord }>(`/api/automations/${encodeURIComponent(id)}/run`, 'POST', { command_id: commandId || '', trigger_evidence: triggerEvidence })).run
