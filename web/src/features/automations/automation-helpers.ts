import type { AgentChatProject, AgentChatProjectStatus, AgentChatProjectType } from '@/features/agent-chat/api'
import { modelProfileID, modelProfileLabel, modelProfilesWithDefault, selectableModelProfiles } from '@/features/settings/model-profiles'
import type { ModelProfileSettings, Settings } from '@/features/settings/types'
import type {
  AutomationActiveRun, AutomationExecutionTarget, AutomationRunRecord, AutomationTask,
  AutomationTaskTemplate, AutomationTaskUpdate, AutomationTriggerDefinition,
} from '@/lib/api'

type Translate = (key: string, options?: Record<string, unknown>) => string

/** Minimal Project identity needed by Automation configuration and catalogs. */
export interface AutomationProjectOption {
  id: string; name: string; path: string; type: AgentChatProjectType; status: AgentChatProjectStatus; current: boolean
}

const canonicalWorkspace = (v?: string) => (v || '').trim().replace(/\/+$/, '')

export const automationTaskKey = (task: AutomationTask) => task.catalog_id?.trim() || task.id?.trim() || ''
export const automationProjectTarget = (project: AutomationProjectOption): AutomationExecutionTarget =>
  ({ kind: 'workspace', project_id: project.id, workspace: project.path })
export const automationTaskProjectID = (task: Pick<AutomationTask, 'target'>) =>
  task.target?.kind === 'workspace' ? task.target.project_id?.trim() || '' : ''

export const automationProjectOptions = (projects: AgentChatProject[]): AutomationProjectOption[] =>
  projects.filter((p) => p.status !== 'archived').map(({ id, name, path, type, status, current }) => ({ id, name: name || path, path, type, status, current }))

export function defaultAutomationProject(projects: AutomationProjectOption[], activeProjectId: string) {
  const available = projects.filter((p) => p.status === 'available')
  return available.find((p) => p.id === activeProjectId) ?? available.find((p) => p.current) ?? available[0]
}

export function defaultAutomationTarget(project: { projectId: string; workspace: string }): NonNullable<AutomationTask['target']> {
  const projectId = project.projectId.trim()
  const workspace = project.workspace.trim()
  return { kind: 'workspace', project_id: projectId, ...(workspace ? { workspace } : {}) }
}

export const defaultScheduleTrigger = (schedule: AutomationTask['schedule']): AutomationTriggerDefinition =>
  ({ id: 'schedule', type: 'schedule', enabled: schedule.kind !== 'manual', notify_policy: 'silent', schedule })

function normalizeWorkspaceTarget(
  target: NonNullable<AutomationTask['target']>, fallback: NonNullable<AutomationTask['target']>,
): NonNullable<AutomationTask['target']> {
  if (target.kind !== 'workspace' || fallback.kind !== 'workspace') return target
  const sameProject = Boolean(target.project_id && target.project_id === fallback.project_id)
  const sameWorkspace = Boolean(target.workspace && fallback.workspace && canonicalWorkspace(target.workspace) === canonicalWorkspace(fallback.workspace))
  if (!sameProject && !sameWorkspace && (target.project_id || target.workspace)) return target
  return { kind: 'workspace', project_id: target.project_id || fallback.project_id, workspace: target.workspace || fallback.workspace }
}

export function normalizeAutomationTaskShape(task: AutomationTask, fallbackTarget: NonNullable<AutomationTask['target']>): AutomationTask {
  return {
    ...task,
    scope: 'workspace',
    target: task.target?.kind ? normalizeWorkspaceTarget(task.target, fallbackTarget) : fallbackTarget,
    session_strategy: task.session_strategy === 'per_task' ? 'per_task' : 'per_run',
  }
}

export function findAutomationTaskByTarget(tasks: AutomationTask[], taskID: string, workspace?: string, projectId?: string) {
  const targetProjectID = projectId?.trim() || ''
  const targetWorkspace = canonicalWorkspace(workspace)
  return tasks.find((task) => {
    if (task.id !== taskID && task.catalog_id !== taskID) return false
    if (targetProjectID) return task.target?.kind === 'workspace' && task.target.project_id === targetProjectID
    if (targetWorkspace) return task.target?.kind === 'workspace' && canonicalWorkspace(task.target.workspace) === targetWorkspace
    return false
  })
}

export const findAutomationTaskForRun = (tasks: AutomationTask[], run: AutomationRunRecord) =>
  findAutomationTaskByTarget(tasks, run.task_id, run.workspace, run.project_id)

export const isAutomationTaskRunning = (task: AutomationTask, activeRuns: AutomationActiveRun[]) =>
  activeRuns.some((active) => findAutomationTaskForRun([task], active.run) === task)

/** Strips server-owned run and watermark state before a configuration PATCH. */
export const automationTaskUpdate = ({ enabled, name, template, prompt, model_profile_id, schedule, triggers, session_strategy }: AutomationTask): AutomationTaskUpdate =>
  ({ enabled, name, template, prompt, model_profile_id, schedule, triggers, session_strategy })

export const automationTaskDraftSignature = (task: Partial<AutomationTask> | AutomationTaskUpdate) =>
  JSON.stringify(automationTaskUpdate(task as AutomationTask))

export function newAutomationTask(target: NonNullable<AutomationTask['target']>, name: string): AutomationTask {
  const schedule: AutomationTask['schedule'] = { kind: 'manual', hour: 9, minute: 0, weekday: 1, day_of_month: 1, every_hours: 6 }
  return { scope: 'workspace', target, enabled: false, name, template: 'custom_prompt', prompt: '', model_profile_id: '', schedule, triggers: [defaultScheduleTrigger(schedule)], session_strategy: 'per_run', recent_runs: [] }
}

export function newAutomationTaskFromTemplate(template: AutomationTaskTemplate, target: NonNullable<AutomationTask['target']>): AutomationTask {
  if (!template.target_kinds.includes(target.kind)) throw new Error(`Automation template ${template.id} does not support target ${target.kind}`)
  const defaults = structuredClone(template.defaults)
  return normalizeAutomationTaskShape({ ...newAutomationTask(target, defaults.name), ...defaults, scope: 'workspace', target, recent_runs: [] }, target)
}

export const cloneAutomationTask = (task: AutomationTask, fallbackTarget: NonNullable<AutomationTask['target']>) =>
  normalizeAutomationTaskShape(structuredClone(task), fallbackTarget)

export function upsertAutomationTask(tasks: AutomationTask[], task: AutomationTask) {
  const index = tasks.findIndex((item) => automationTaskKey(item) === automationTaskKey(task))
  if (index < 0) return [task, ...tasks]
  const next = tasks.slice()
  next[index] = task
  return next
}

function modelProfileLabels(settings: Settings | null, t: Translate) {
  const profiles = new Map<string, string>()
  selectableModelProfiles(settings ?? undefined).forEach((profile: ModelProfileSettings) => {
    const id = modelProfileID(profile)
    if (id) profiles.set(id, modelProfileLabel(profile))
  })
  if (modelProfilesWithDefault(settings ?? undefined).length === 0) profiles.set('default', t('automations.model.defaultModel'))
  return profiles
}

export function buildAutomationModelProfileOptions(settings: Settings | null, selectedID: string | undefined, t: Translate) {
  const labels = modelProfileLabels(settings, t)
  const selected = selectedID?.trim()
  if (selected && !labels.has(selected) && !modelProfilesWithDefault(settings ?? undefined).some((p) => modelProfileID(p) === selected)) {
    labels.set(selected, t('automations.model.unknownProfile', { id: selected }))
  }
  return Array.from(labels.entries()).map(([id, label]) => ({
    id, label: id === 'default' ? t('automations.model.defaultProfile', { label }) : t('automations.model.profile', { id, label }),
  }))
}

export function inheritedAutomationModelProfileLabel(settings: Settings | null, projectType: AgentChatProjectType, t: Translate) {
  const labels = modelProfileLabels(settings, t)
  const inheritedID = (projectType === 'book' ? settings?.agent_models?.ide?.profile_id : settings?.agent_models?.general?.profile_id)
    || settings?.agent_models?.default?.profile_id || 'default'
  return labels.get(inheritedID) || t('automations.model.unknownProfile', { id: inheritedID })
}
