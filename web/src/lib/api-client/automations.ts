import { jsonHeaders, requestJSON } from './client'
import type {
  AutomationExecutionTarget,
  AutomationInboxItem,
  AutomationRunRecord,
  AutomationTask,
  AutomationTaskDefinition,
  AutomationTaskTemplate,
  AutomationTaskUpdate,
  AutomationTriggerEvidence,
} from './types'

export async function getAutomations(target: AutomationExecutionTarget): Promise<AutomationTask[]> {
  const data = await requestJSON<{ tasks: AutomationTask[] }>(`/api/automations?${automationProjectQuery(target)}`)
  return data.tasks || []
}

/** One read-only result per Project, including local failures. */
export interface AutomationProjectCatalog {
  project_id: string
  tasks: AutomationTask[]
  inbox: AutomationInboxItem[]
  error?: string
}

export async function getAutomationCatalog(): Promise<AutomationProjectCatalog[]> {
  const data = await requestJSON<{ projects: AutomationProjectCatalog[] }>('/api/automations/catalog')
  return data.projects
}

export async function getAutomationTemplates(locale: string): Promise<AutomationTaskTemplate[]> {
  const data = await requestJSON<{ templates: AutomationTaskTemplate[] }>(`/api/automations/templates?locale=${encodeURIComponent(locale)}`)
  return data.templates || []
}

export async function createAutomation(definition: AutomationTaskDefinition): Promise<AutomationTask> {
  return requestJSON('/api/automations', {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({
      scope: definition.scope,
      target: definition.target,
      enabled: definition.enabled,
      name: definition.name,
      template: definition.template,
      prompt: definition.prompt,
      model_profile_id: definition.model_profile_id,
      schedule: definition.schedule,
      triggers: definition.triggers,
      session_strategy: definition.session_strategy,
    } satisfies AutomationTaskDefinition),
  })
}

export async function getAutomationInbox(target: AutomationExecutionTarget): Promise<AutomationInboxItem[]> {
  const data = await requestJSON<{ items: AutomationInboxItem[] }>(`/api/automations/inbox?${automationProjectQuery(target)}`)
  return data.items || []
}

export async function checkAutomation(id: string): Promise<AutomationInboxItem[]> {
  const data = await requestJSON<{ items: AutomationInboxItem[] }>(`/api/automations/${encodeURIComponent(id)}/check`, { method: 'POST' })
  return data.items || []
}

export async function dismissAutomationInboxItem(id: string): Promise<AutomationInboxItem> {
  return requestJSON(`/api/automations/inbox/${encodeURIComponent(id)}/dismiss`, { method: 'POST' })
}

export async function markAutomationInboxItemRead(id: string): Promise<AutomationInboxItem> {
  return requestJSON(`/api/automations/inbox/${encodeURIComponent(id)}/read`, { method: 'POST' })
}

export async function updateAutomation(id: string, task: AutomationTaskUpdate): Promise<AutomationTask> {
  return requestJSON(`/api/automations/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: jsonHeaders,
    body: JSON.stringify(task),
  })
}

export async function deleteAutomation(id: string): Promise<void> {
  await requestJSON(`/api/automations/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export async function startAutomationRun(
  id: string,
  commandId?: string,
  triggerEvidence: AutomationTriggerEvidence[] = [],
): Promise<AutomationRunRecord> {
  const data = await requestJSON<{ run: AutomationRunRecord }>(`/api/automations/${encodeURIComponent(id)}/run`, {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ command_id: commandId || '', trigger_evidence: triggerEvidence }),
  })
  return data.run
}

function automationProjectQuery(target: AutomationExecutionTarget): string {
  if (target.kind !== 'workspace' || (!target.project_id?.trim() && !target.workspace?.trim())) {
    throw new Error('Automation requires a current Project')
  }
  const params = new URLSearchParams()
  if (target.project_id) params.set('project_id', target.project_id)
  if (target.workspace) params.set('workspace', target.workspace)
  return params.toString()
}
