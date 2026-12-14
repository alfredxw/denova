import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Bell, Check, Clock3, FileText, Inbox, Loader2, Play, Plus, RefreshCw, Route, Settings2, Trash2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { EmptyState } from '@/components/common/EmptyState'
import { FormField } from '@/components/forms/form-field'
import { FormSectionHeader } from '@/components/forms/form-section-header'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { useResponsiveAgentOpen } from '@/components/layout/resource-workspace'
import { ResourceDirectory } from '@/components/resource-directory/ResourceDirectory'
import type { ResourceDirectorySection } from '@/components/resource-directory/types'
import { ResourceManagerShell } from '@/components/resource-manager/ResourceManagerShell'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { getAgentChatProjects, type AgentChatProjectStatus, type AgentChatProjectType } from '@/features/agent-chat/api'
import { requestAgentChatSessionNavigation } from '@/features/agent-chat/session-navigation'
import { isProjectChangeForProject, workspaceChangePaths, type WorkspaceChangeEvent } from '@/features/changes/types'
import { fetchProjectSettings } from '@/features/settings/api'
import { modelProfileID, modelProfileLabel, modelProfilesWithDefault, selectableModelProfiles } from '@/features/settings/model-profiles'
import type { Settings } from '@/features/settings/types'
import { useAutoSave } from '@/hooks/useAutoSave'
import {
  checkAutomation, createAgentCommandID, createAutomation, deleteAutomation, dismissAutomationInboxItem,
  getAutomationCatalog, getAutomationInbox, getAutomationTemplates, markAutomationInboxItemRead,
  startAutomationRun, updateAutomation, type AutomationActiveRun, type AutomationExecutionTarget,
  type AutomationInboxItem, type AutomationNotifyPolicy, type AutomationRunRecord, type AutomationTask,
  type AutomationTaskTemplate, type AutomationTaskUpdate, type AutomationTriggerDefinition, type AutomationTriggerType,
} from '@/lib/api'
import { AUTOMATION_NAVIGATION_EVENT, consumeAutomationNavigation, type AutomationNavigationTarget } from './automation-navigation'

interface ProjectOption { id: string; name: string; path: string; type: AgentChatProjectType; status: AgentChatProjectStatus; current: boolean }
type TaskTarget = NonNullable<AutomationTask['target']>
type SelectOpt = { key?: string; value: string; label: string; disabled?: boolean }

const UNASSIGNED: TaskTarget = { kind: 'workspace', project_id: '' }
const FIELD_CLS = 'nova-field w-full min-w-0 rounded-[var(--nova-radius)] border text-xs'
const CONFIG_CLS = `min-h-7 ${FIELD_CLS}`
const CARD_CLS = 'rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)]'
const TRIGGER_TYPES: AutomationTriggerType[] = ['schedule', 'chapter_batch', 'semantic']
const SCHEDULE_KINDS = [
  ['manual', 'automations.schedule.manual'], ['daily', 'automations.schedule.daily'],
  ['weekly', 'automations.schedule.weekly'], ['monthly', 'automations.schedule.monthly'],
  ['every_hours', 'automations.schedule.everyHours'],
] as const

const canonWs = (v?: string) => (v || '').trim().replace(/\/+$/, '')
const taskKey = (task: AutomationTask) => task.catalog_id?.trim() || task.id?.trim() || ''
const taskProjectID = (task: Pick<AutomationTask, 'target'>) => task.target?.kind === 'workspace' ? task.target.project_id?.trim() || '' : ''
const projectTarget = (p: ProjectOption): AutomationExecutionTarget => ({ kind: 'workspace', project_id: p.id, workspace: p.path })
const isTaskFile = (p: string) => { const n = p.replaceAll('\\', '/').toLowerCase(); return n === 'automations/tasks.json' || n.endsWith('/automations/tasks.json') }
const defaultSchedTrigger = (schedule: AutomationTask['schedule']): AutomationTriggerDefinition => ({ id: 'schedule', type: 'schedule', enabled: schedule.kind !== 'manual', notify_policy: 'silent', schedule })
const defaultPolicy = (type: AutomationTriggerType): AutomationNotifyPolicy => type === 'schedule' ? 'silent' : 'inbox'
const taskUpdate = ({ enabled, name, template, prompt, model_profile_id, schedule, triggers, session_strategy }: AutomationTask): AutomationTaskUpdate => ({ enabled, name, template, prompt, model_profile_id, schedule, triggers, session_strategy })
const taskSig = (task: Partial<AutomationTask> | AutomationTaskUpdate) => JSON.stringify(taskUpdate(task as AutomationTask))
const upsertTask = (list: AutomationTask[], item: AutomationTask) => list.some((c) => taskKey(c) === taskKey(item)) ? list.map((c) => taskKey(c) === taskKey(item) ? item : c) : [item, ...list]
const findTaskByTarget = (tasks: AutomationTask[], taskID: string, workspace?: string, projectId?: string) => {
  const pid = projectId?.trim() || '', ws = canonWs(workspace)
  return tasks.find((t) => (t.id === taskID || t.catalog_id === taskID) && t.target?.kind === 'workspace' && (pid ? t.target.project_id === pid : Boolean(ws && canonWs(t.target.workspace) === ws)))
}
const isTaskRunning = (task: AutomationTask, runs: AutomationActiveRun[]) => runs.some(({ run }) => findTaskByTarget([task], run.task_id, run.workspace, run.project_id) === task)

function normalizeTask(task: AutomationTask, fallback: TaskTarget): AutomationTask {
  let target = fallback
  if (task.target?.kind) {
    const t = task.target
    const same = t.kind === 'workspace' && fallback.kind === 'workspace' && ((t.project_id && t.project_id === fallback.project_id) || (t.workspace && fallback.workspace && canonWs(t.workspace) === canonWs(fallback.workspace)))
    target = t.kind !== 'workspace' || fallback.kind !== 'workspace' || (!same && (t.project_id || t.workspace)) ? t : { kind: 'workspace', project_id: t.project_id || fallback.project_id, workspace: t.workspace || fallback.workspace }
  }
  return { ...task, scope: 'workspace', target, session_strategy: task.session_strategy === 'per_task' ? 'per_task' : 'per_run' }
}

function newTask(target: TaskTarget, name: string): AutomationTask {
  const schedule: AutomationTask['schedule'] = { kind: 'manual', hour: 9, minute: 0, weekday: 1, day_of_month: 1, every_hours: 6 }
  return { scope: 'workspace', target, enabled: false, name, template: 'custom_prompt', prompt: '', model_profile_id: '', schedule, triggers: [defaultSchedTrigger(schedule)], session_strategy: 'per_run', recent_runs: [] }
}

function normalizeTrigger(tr: AutomationTriggerDefinition, fallback: AutomationTask['schedule']): AutomationTriggerDefinition {
  const policy = tr.notify_policy === 'silent' || tr.notify_policy === 'inbox' ? tr.notify_policy : defaultPolicy(tr.type)
  return { ...tr, notify_policy: policy, schedule: tr.type === 'schedule' ? (tr.schedule || fallback) : undefined, chapter_batch_size: tr.type === 'chapter_batch' || tr.type === 'semantic' ? (tr.chapter_batch_size || 5) : undefined }
}

function OptionSelect({ value, onChange, ariaLabel, placeholder, disabled, className = FIELD_CLS, options }: {
  value: string; onChange: (v: string) => void; ariaLabel: string; placeholder?: string; disabled?: boolean; className?: string; options: SelectOpt[]
}) {
  return <Select value={value} disabled={disabled} onValueChange={onChange}><SelectTrigger className={className} aria-label={ariaLabel}><SelectValue placeholder={placeholder} /></SelectTrigger><SelectContent><SelectGroup>{options.map((o) => <SelectItem key={o.key ?? o.value} value={o.value} disabled={o.disabled}>{o.label}</SelectItem>)}</SelectGroup></SelectContent></Select>
}

const SelectField = ({ label, description, ...props }: { label: string; description?: string } & Omit<Parameters<typeof OptionSelect>[0], 'ariaLabel'>) =>
  <FormField label={label} description={description}><OptionSelect {...props} ariaLabel={label} /></FormField>

const EnabledField = ({ label, checked, onChange, enabledLabel, disabledLabel }: { label: string; checked: boolean; onChange: (v: boolean) => void; enabledLabel: string; disabledLabel: string }) =>
  <FormField label={label}><div className="flex h-8 items-center gap-2"><Switch checked={checked} onCheckedChange={onChange} aria-label={label} /><span className="text-[11px] text-muted-foreground">{checked ? enabledLabel : disabledLabel}</span></div></FormField>

const NumberInput = ({ label, value, min, max, onChange }: { label: string; value: number; min: number; max: number; onChange: (v: number) => void }) =>
  <FormField label={label}><Input type="number" min={min} max={max} value={value} onChange={(e) => onChange(Number(e.target.value))} aria-label={label} className={FIELD_CLS} /></FormField>

function TriggerEditor({ task, onChange }: { task: AutomationTask; onChange: (triggers: AutomationTriggerDefinition[]) => void }) {
  const { t } = useTranslation()
  const triggers = task.triggers?.length ? task.triggers : [defaultSchedTrigger(task.schedule)]
  const [newType, setNewType] = useState<AutomationTriggerType>('schedule')
  const selectedNewType = TRIGGER_TYPES.includes(newType) ? newType : TRIGGER_TYPES[0]
  const typeOptions = TRIGGER_TYPES.map((type) => ({ value: type, label: t(`automations.trigger.type.${type}`) }))
  const update = (id: string, patch: Partial<AutomationTriggerDefinition>) => onChange(triggers.map((tr) => tr.id === id ? normalizeTrigger({ ...tr, ...patch }, task.schedule) : tr))

  return (
    <div className="flex flex-col gap-3">
      {triggers.map((trigger) => {
        const notifyLabel = t(trigger.type === 'schedule' ? 'automations.trigger.notifyOnSchedule' : 'automations.trigger.notify')
        const policies: AutomationNotifyPolicy[] = trigger.type === 'schedule' ? ['silent', 'inbox'] : ['inbox', 'silent']
        const sched = trigger.schedule || task.schedule
        const patchSched = (next: Partial<AutomationTask['schedule']>) => update(trigger.id, { schedule: { ...sched, ...next } })
        const schedFields = ([
          sched.kind === 'weekly' && ['automations.schedule.weekday', sched.weekday ?? 1, 0, 6, 'weekday'],
          sched.kind === 'monthly' && ['automations.schedule.day', sched.day_of_month ?? 1, 1, 31, 'day_of_month'],
          sched.kind === 'every_hours' && ['automations.schedule.hours', sched.every_hours ?? 6, 1, 168, 'every_hours'],
          sched.kind !== 'manual' && sched.kind !== 'every_hours' && ['automations.schedule.hour', sched.hour, 0, 23, 'hour'],
          sched.kind !== 'manual' && ['automations.schedule.minute', sched.minute, 0, 59, 'minute'],
        ].filter(Boolean)) as Array<[string, number, number, number, keyof AutomationTask['schedule']]>
        return <div key={trigger.id} className={`${CARD_CLS} p-3`}>
          <div className="grid gap-3 md:grid-cols-3">
            <EnabledField label={t('automations.trigger.enabled')} checked={trigger.enabled} onChange={(enabled) => update(trigger.id, { enabled })} enabledLabel={t('automations.enabled')} disabledLabel={t('automations.disabled')} />
            <SelectField label={t('automations.trigger.type')} value={trigger.type} onChange={(type) => update(trigger.id, { type: type as AutomationTriggerType })} options={typeOptions} />
            <SelectField label={notifyLabel} value={trigger.notify_policy || defaultPolicy(trigger.type)} onChange={(p) => update(trigger.id, { notify_policy: p as AutomationNotifyPolicy })} options={policies.map((p) => ({ value: p, label: t(`automations.notify.${p}`) }))} />
          </div>
          {trigger.type === 'schedule' && <div className="mt-3 grid gap-3 md:grid-cols-5">
            <SelectField label={t('automations.schedule.kind')} value={sched.kind} onChange={(kind) => patchSched({ kind: kind as AutomationTask['schedule']['kind'] })} options={SCHEDULE_KINDS.map(([value, key]) => ({ value, label: t(key) }))} />
            {schedFields.map(([key, val, min, max, field]) => <NumberInput key={field} label={t(key)} value={val} min={min} max={max} onChange={(v) => patchSched({ [field]: v })} />)}
          </div>}
          {(trigger.type === 'semantic' || trigger.type === 'chapter_batch') && <div className="mt-3 flex flex-col gap-3">
            {trigger.type === 'semantic' && <FormField label={t('automations.trigger.semanticCondition')}><Textarea autoResize value={trigger.semantic_condition || ''} onChange={(e) => update(trigger.id, { semantic_condition: e.target.value })} placeholder={t('automations.trigger.semanticPlaceholder')} aria-label={t('automations.trigger.semanticCondition')} className={`${FIELD_CLS} min-h-20 resize-y leading-5 shadow-none focus-visible:ring-0`} /></FormField>}
            <div className="grid gap-3 md:grid-cols-4"><NumberInput label={t(trigger.type === 'semantic' ? 'automations.trigger.semanticBatchSize' : 'automations.trigger.chapterBatchSize')} value={trigger.chapter_batch_size ?? 5} min={1} max={100} onChange={(chapter_batch_size) => update(trigger.id, { chapter_batch_size })} /></div>
          </div>}
          <div className="mt-3 flex justify-end"><Button type="button" size="sm" variant="ghost" onClick={() => onChange(triggers.filter((tr) => tr.id !== trigger.id))} className="nova-nav-item text-[var(--nova-text-muted)]"><Trash2 data-icon="inline-start" />{t('common.delete')}</Button></div>
        </div>
      })}
      <div className="flex items-center gap-2">
        <OptionSelect value={selectedNewType} ariaLabel={t('automations.trigger.type')} className={`${FIELD_CLS} w-auto min-w-40`} onChange={(type) => setNewType(type as AutomationTriggerType)} options={typeOptions} />
        <Button type="button" size="sm" variant="secondary" onClick={() => onChange([...triggers, normalizeTrigger({ id: `${selectedNewType}_${Date.now().toString(36)}`, type: selectedNewType, enabled: true, notify_policy: defaultPolicy(selectedNewType) }, task.schedule)])} className="nova-nav-item border border-[var(--nova-border)] bg-[var(--nova-active)]"><Bell data-icon="inline-start" />{t('automations.trigger.add')}</Button>
      </div>
    </div>
  )
}

export function AutomationsView({ projectId = '', projectType = 'book', onOpenAgentChat }: {
  projectId?: string; projectType?: AgentChatProjectType; workspace: string; onOpenAgentChat?: () => void
}) {
  const { t, i18n } = useTranslation()
  const [catalog, setCatalog] = useState<{ tasks: AutomationTask[]; projects: ProjectOption[]; templates: AutomationTaskTemplate[]; inbox: AutomationInboxItem[] }>({ tasks: [], projects: [], templates: [], inbox: [] })
  const { tasks, projects, templates, inbox: inboxItems } = catalog
  const [settings, setSettings] = useState<Settings | null>(null)
  const [activeId, setActiveId] = useState('')
  const [draft, setDraft] = useState<AutomationTask>(() => newTask(UNASSIGNED, t('automations.defaultName')))
  const [creating, setCreating] = useState(false)
  const [panelView, setPanelView] = useState<'config' | 'inbox'>('config')
  const [agentOpen, setAgentOpen] = useResponsiveAgentOpen()
  const [saving, setSaving] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<{ id: string; name: string } | null>(null)
  const [navTarget, setNavTarget] = useState<AutomationNavigationTarget | null>(null)
  const stateRef = useRef({ activeId: '', draft, creating: false, dirty: false, mounted: true, loadSeq: 0 })
  stateRef.current.draft = draft
  stateRef.current.creating = creating

  const setDraftValue = useCallback((next: AutomationTask, dirty: boolean) => { stateRef.current.draft = next; stateRef.current.dirty = dirty; setDraft(next) }, [])
  const applySelection = useCallback((task: AutomationTask | null, nextCreating = false, dirty = false) => {
    const key = task ? taskKey(task) : ''
    stateRef.current.activeId = key; setActiveId(key); setCreating(nextCreating)
    setDraftValue(task ? normalizeTask(structuredClone(task), UNASSIGNED) : newTask(UNASSIGNED, t('automations.defaultName')), dirty)
  }, [setDraftValue, t])

  const load = useCallback(async () => {
    const seq = ++stateRef.current.loadSeq
    try {
      const [projectEntries, taskTemplates, groupsList] = await Promise.all([getAgentChatProjects(), getAutomationTemplates(i18n.resolvedLanguage || i18n.language || 'zh-CN'), getAutomationCatalog()])
      if (!stateRef.current.mounted || seq !== stateRef.current.loadSeq) return
      const dir: ProjectOption[] = projectEntries.filter((p) => p.status !== 'archived').map(({ id, name, path, type, status, current }) => ({ id, name: name || path, path, type, status, current }))
      const groups = new Map(groupsList.map((g) => [g.project_id, g]))
      let failed = 0
      const normalized: AutomationTask[] = [], inbox: AutomationInboxItem[] = []
      for (const project of dir) {
        const group = groups.get(project.id)
        if (!group) continue
        if (group.error) { failed++; console.error(`[automations] failed to load Project catalog project_id=${project.id}`, group.error); continue }
        const target = projectTarget(project)
        normalized.push(...group.tasks.map((task) => normalizeTask(task, target)))
        inbox.push(...group.inbox)
      }
      // A Project switch must not discard an existing dirty definition while the request settles.
      const preserveDraft = stateRef.current.dirty && Boolean(stateRef.current.activeId || stateRef.current.creating)
      setCatalog({ tasks: normalized, projects: dir, templates: taskTemplates, inbox })
      setError(failed > 0 ? t('automations.project.loadPartial', { count: failed }) : null)
      if (!preserveDraft) applySelection(normalized.find((task) => taskKey(task) === stateRef.current.activeId) ?? normalized[0] ?? null)
    } catch (e) {
      if (stateRef.current.mounted && seq === stateRef.current.loadSeq) setError((e as Error).message)
    } finally {
      if (stateRef.current.mounted && seq === stateRef.current.loadSeq) setLoaded(true)
    }
  }, [applySelection, i18n.language, i18n.resolvedLanguage, t])

  const draftProjectId = taskProjectID(draft)
  const draftProject = projects.find((p) => p.id === draftProjectId)
  useEffect(() => {
    let cancelled = false
    setSettings(null)
    if (draftProject) void fetchProjectSettings(draftProject.id).then((s) => { if (!cancelled) setSettings(s.effective) }).catch((cause) => { if (!cancelled) { console.error('[automations] failed to load selected Project settings', cause); setError(cause instanceof Error ? cause.message : String(cause)) } })
    return () => { cancelled = true }
  }, [draftProject?.id])

  const activeRuns = useMemo(() => tasks.flatMap((task) => (task.recent_runs || []).filter((r) => r.status === 'running').map((run) => ({ task_id: run.task_id, run }))), [tasks])
  const selectedActiveRun = activeRuns.find(({ run }) => { const task = findTaskByTarget(tasks, run.task_id, run.workspace, run.project_id); return task ? taskKey(task) === activeId : false })?.run
  const running = Boolean(selectedActiveRun)
  useEffect(() => { stateRef.current.mounted = true; void load(); return () => { stateRef.current.mounted = false; stateRef.current.loadSeq += 1 } }, [load])
  useEffect(() => {
    const onNav = (e: Event) => setNavTarget(consumeAutomationNavigation() || (e as CustomEvent<AutomationNavigationTarget>).detail)
    window.addEventListener(AUTOMATION_NAVIGATION_EVENT, onNav)
    const queued = consumeAutomationNavigation(); if (queued) setNavTarget(queued)
    return () => window.removeEventListener(AUTOMATION_NAVIGATION_EVENT, onNav)
  }, [])
  useEffect(() => {
    const onChange = (e: Event) => {
      const detail = (e as CustomEvent<WorkspaceChangeEvent>).detail
      if (!projects.some((p) => isProjectChangeForProject(detail, p.id))) return
      const paths = workspaceChangePaths(detail)
      if (paths.length === 0 || paths.some(isTaskFile)) void load()
    }
    window.addEventListener('nova:workspace-change', onChange)
    return () => window.removeEventListener('nova:workspace-change', onChange)
  }, [load, projects])

  const unreadCount = useMemo(() => inboxItems.filter((i) => !i.read_at && i.status !== 'dismissed').length, [inboxItems])
  const { modelProfileOptions, inheritedProfile } = useMemo(() => {
    const labels = new Map<string, string>()
    selectableModelProfiles(settings ?? undefined).forEach((p) => { const id = modelProfileID(p); if (id) labels.set(id, modelProfileLabel(p)) })
    const all = modelProfilesWithDefault(settings ?? undefined)
    if (all.length === 0) labels.set('default', t('automations.model.defaultModel'))
    const sel = draft.model_profile_id?.trim()
    if (sel && !labels.has(sel) && !all.some((p) => modelProfileID(p) === sel)) labels.set(sel, t('automations.model.unknownProfile', { id: sel }))
    const inheritedID = ((draftProject?.type || projectType) === 'book' ? settings?.agent_models?.ide?.profile_id : settings?.agent_models?.general?.profile_id) || settings?.agent_models?.default?.profile_id || 'default'
    return {
      modelProfileOptions: Array.from(labels, ([id, label]) => ({ value: id, label: id === 'default' ? t('automations.model.defaultProfile', { label }) : t('automations.model.profile', { id, label }) })),
      inheritedProfile: labels.get(inheritedID) || t('automations.model.unknownProfile', { id: inheritedID }),
    }
  }, [draft.model_profile_id, draftProject?.type, projectType, settings, t])

  const reportAutosaveError = useCallback((cause: unknown) => { console.error('[automations] failed to autosave task configuration', cause); setError(cause instanceof Error ? cause.message : String(cause)) }, [])
  const autosaveDraft = useMemo(() => activeId && !creating ? { ...draft, id: activeId } : null, [activeId, creating, draft])
  const autosaveBaseline = useMemo(() => activeId && !creating ? { ...(tasks.find((task) => taskKey(task) === activeId) ?? stateRef.current.draft), id: activeId } : null, [activeId, creating, tasks])
  const autosave = useAutoSave<AutomationTask & { id: string }, AutomationTaskUpdate, AutomationTask>({
    draft: autosaveDraft, baseline: autosaveBaseline, active: Boolean(activeId && !creating), scopeKey: activeId, delayMs: 600,
    makePayload: taskUpdate, signature: (v) => taskSig(v as AutomationTask), baselineFromSaved: (saved) => ({ ...saved, id: activeId }),
    save: async (id, payload) => normalizeTask(await updateAutomation(id, payload), stateRef.current.draft.target?.kind ? stateRef.current.draft.target : UNASSIGNED),
    onSaved: (saved, _mode, submitted) => {
      setCatalog((cur) => ({ ...cur, tasks: upsertTask(cur.tasks, saved) }))
      if (taskSig(stateRef.current.draft) === taskSig(submitted)) setDraftValue(normalizeTask(structuredClone(saved), UNASSIGNED), false)
    },
    onAutoSaveError: reportAutosaveError,
  })

  const flushAutosave = useCallback(async () => {
    setError(null)
    if (!stateRef.current.activeId || stateRef.current.creating) return true
    try {
      const pending = autosave.flushPending()
      if (pending) await pending; else if (autosave.status === 'error') await autosave.saveNow('manual')
      return true
    } catch (cause) { reportAutosaveError(cause); return false }
  }, [autosave.flushPending, autosave.saveNow, autosave.status, reportAutosaveError])

  const openRun = useCallback((run: AutomationRunRecord) => {
    setError(null)
    if (!run.project_id || !run.session_id) { setError(t('automations.run.missingConversation')); return }
    requestAgentChatSessionNavigation({ projectId: run.project_id, sessionId: run.session_id })
    onOpenAgentChat?.()
  }, [onOpenAgentChat, t])

  useEffect(() => {
    if (!navTarget || tasks.length === 0) return
    let cancelled = false
    void (async () => {
      if (!(await flushAutosave()) || cancelled) return
      const task = tasks.find((c) => taskKey(c) === navTarget.taskId) || findTaskByTarget(tasks, navTarget.taskId, navTarget.workspace, navTarget.projectId)
      if (!task || cancelled) return
      applySelection(task)
      if (navTarget.inboxId) setPanelView('inbox')
      else if (navTarget.runId) { const run = task.recent_runs?.find((r) => r.id === navTarget.runId); if (run) openRun(run); else setPanelView('config') }
      else setPanelView('config')
      setNavTarget(null)
    })()
    return () => { cancelled = true }
  }, [applySelection, flushAutosave, navTarget, openRun, tasks])

  const createNew = useCallback(async (owner?: ProjectOption) => {
    if (!(await flushAutosave())) return
    const available = projects.filter((p) => p.status === 'available')
    const project = owner?.status === 'available' ? owner : available.find((p) => p.id === projectId) ?? available.find((p) => p.current) ?? available[0]
    stateRef.current.activeId = ''; setActiveId(''); setCreating(true); setPanelView('config')
    setDraftValue(newTask(project ? projectTarget(project) : UNASSIGNED, t('automations.defaultName')), true)
    closeMobilePanes()
  }, [flushAutosave, projectId, projects, setDraftValue, t])

  const runSaving = async (action: () => Promise<void>, rethrow = false) => {
    setSaving(true); setError(null)
    try { await action() } catch (e) { setError((e as Error).message); if (rethrow) throw e } finally { setSaving(false) }
  }
  const patchDraft = (patch: Partial<AutomationTask>) => setDraft((cur) => { const next = { ...cur, ...patch }; stateRef.current.draft = next; stateRef.current.dirty = true; return next })
  const updateInboxItem = async (action: () => Promise<AutomationInboxItem>) => {
    try { const u = await action(); setCatalog((cur) => ({ ...cur, inbox: cur.inbox.map((c) => c.id === u.id ? u : c) })) } catch (e) { setError((e as Error).message) }
  }

  const taskByKey = useMemo(() => new Map(tasks.map((task) => [taskKey(task), task])), [tasks])
  const catalogSections = useMemo<ResourceDirectorySection[]>(() => projects.map((project) => {
    const ordered = tasks.filter((task) => taskProjectID(task) === project.id).sort((a, b) => Number(isTaskRunning(b, activeRuns)) - Number(isTaskRunning(a, activeRuns)))
    const runningCount = ordered.filter((task) => isTaskRunning(task, activeRuns)).length
    return {
      id: project.id, label: project.name, description: project.path, icon: FileText,
      onCreate: project.status === 'available' ? () => void createNew(project) : undefined,
      createLabel: t('automations.project.createTask', { project: project.name }),
      items: ordered.map((task) => {
        const isRunning = isTaskRunning(task, activeRuns)
        return { id: taskKey(task), title: task.name, icon: FileText, summary: t(isRunning ? 'automations.running' : task.enabled ? 'automations.enabled' : 'automations.disabled'), status: isRunning ? { label: t('automations.running'), tone: 'success' as const } : undefined }
      }),
      headerMeta: runningCount > 0 ? <span className="shrink-0 text-[10px] text-[var(--nova-success)]">{t('automations.group.running', { count: runningCount })}</span> : undefined,
    }
  }), [activeRuns, createNew, projects, t, tasks])

  const availableTemplates = templates.filter((tpl) => tpl.target_kinds.includes('workspace'))
  const selectedTemplate = availableTemplates.find((tpl) => tpl.defaults.template === draft.template)
  const runs = draft.recent_runs || []
  const inboxBtnCls = 'nova-nav-item inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] px-2 py-1 text-[var(--nova-text-muted)]'

  return (
    <ResourceManagerShell
      icon={Clock3} title={t('automations.title')} subtitle={t('automations.summary', { tasks: tasks.length, running: activeRuns.length })}
      error={error} errorTitle={t('automations.error')} loading={!loaded}
      onSaveShortcut={activeId && !creating ? flushAutosave : undefined}
      autosave={activeId && !creating ? { status: autosave.status, error: autosave.error, onRetry: flushAutosave } : null}
      actions={<>
        <Button type="button" size="sm" variant="outline" disabled={!activeId || running || saving} className="nova-nav-item border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]" aria-label={t('automations.checkTriggers')} onClick={async () => {
          if (!activeId || !(await flushAutosave())) return
          await runSaving(async () => {
            await checkAutomation(activeId)
            const target = stateRef.current.draft.target
            if (!target?.kind) throw new Error(t('automations.project.required'))
            const inbox = await getAutomationInbox(target)
            const pid = target.kind === 'workspace' ? target.project_id : ''
            setCatalog((cur) => ({ ...cur, inbox: [...cur.inbox.filter((i) => !pid || i.project_id !== pid), ...inbox] }))
            setPanelView('inbox')
          })
        }}><RefreshCw data-icon="inline-start" /><span className="hidden sm:inline">{t('automations.checkTriggers')}</span></Button>
        <Button type="button" size="sm" variant="secondary" disabled={!activeId || running || saving} className="nova-nav-item border border-[var(--nova-border)] bg-[var(--nova-active)]" aria-label={t(running ? 'automations.running' : 'automations.runNow')} onClick={async () => {
          if (!activeId || !(await flushAutosave())) return
          await runSaving(async () => {
            const run = await startAutomationRun(activeId, createAgentCommandID())
            if (!run.project_id || !run.session_id) throw new Error(t('automations.run.missingConversation'))
            requestAgentChatSessionNavigation({ projectId: run.project_id, sessionId: run.session_id })
            onOpenAgentChat?.(); void load()
          })
        }}><Play data-icon="inline-start" /><span className="hidden sm:inline">{t(running ? 'automations.running' : 'automations.runNow')}</span></Button>
        {creating && <Button type="button" size="sm" variant="secondary" disabled={saving || running} className="nova-nav-item border border-[var(--nova-border)] bg-[var(--nova-active)]" aria-label={t('common.create')} onClick={async () => {
          if (!taskProjectID(stateRef.current.draft)) { setError(t('automations.project.required')); return }
          await runSaving(async () => { const saved = normalizeTask(await createAutomation(stateRef.current.draft), UNASSIGNED); applySelection(saved); setCatalog((cur) => ({ ...cur, tasks: upsertTask(cur.tasks, saved) })) })
        }}>{saving ? <Loader2 data-icon="inline-start" className="animate-spin" /> : <Plus data-icon="inline-start" />}<span className="hidden sm:inline">{t(saving ? 'common.creating' : 'common.create')}</span></Button>}
      </>}
      contentViews={{ value: panelView, items: [{ value: 'config', label: t('automations.mobile.task') }, { value: 'inbox', label: t('automations.mobile.inbox') }], onValueChange: (v) => { if (v === 'config' || v === 'inbox') setPanelView(v) } }}
      sidebar={{
        id: 'automation-tasks', title: t('automations.title'), icon: <Clock3 className="h-4 w-4" />, mobileClassName: 'w-[min(90vw,360px)]',
        resize: { layoutKey: 'nova-automations-task-list-layout', label: t('layout.resize.sidebar'), defaultSize: '288px', minSize: '220px', maxSize: '40%' },
        content: <div className="flex h-full min-h-0 flex-col bg-[var(--nova-surface-2)]"><ResourceDirectory sections={catalogSections} activeId={activeId} showSearch={false}
          onSelect={async (id) => { const task = taskByKey.get(id); if (task && await flushAutosave()) { applySelection(task); setPanelView('config'); closeMobilePanes() } }}
          headerContent={<Button type="button" size="sm" variant="secondary" onClick={() => void createNew()} className="nova-nav-item w-full border border-[var(--nova-border)] bg-[var(--nova-active)]"><Plus data-icon="inline-start" /><span className="min-w-0 truncate">{t('automations.newTask')}</span></Button>}
          emptyContent={projects.length === 0 ? <EmptyState variant="compact" icon={Clock3} title={t('automations.empty')} className="text-[var(--nova-text-faint)]" /> : undefined} /></div>,
      }}
      agent={{
        available: true, open: agentOpen, onOpenChange: setAgentOpen, toggleLabel: t('automations.view.agent'),
        panelId: 'automations-config-manager', panelTitle: t('automations.view.agent'), panelMobileClassName: 'w-[min(92vw,420px)]',
        resize: { layoutKey: 'nova-automations-config-manager-layout', label: t('layout.resize.right'), defaultSize: '420px', minSize: '300px', maxSize: '65%', mainMinSize: '240px' },
        chat: {
          projectId: draftProject?.id || projectId, origin: 'automation', resourceId: activeId, onMutated: () => void load(),
          context: { active_automation_id: activeId, active_automation_name: draft.name || '', automation_scope: draft.scope, automation_target_kind: draft.target?.kind || '', automation_target_workspace: draft.target?.workspace || '' },
        },
      }}
      confirm={{
        open: Boolean(deleteTarget), onOpenChange: (open) => { if (!open) setDeleteTarget(null) },
        title: t('automations.deleteTask.title'), description: t('automations.deleteTask.confirm', { name: deleteTarget?.name || '' }),
        confirmLabel: t('automations.deleteTask'), tone: 'danger',
        onConfirm: async () => { if (deleteTarget) await runSaving(async () => { await deleteAutomation(deleteTarget.id); const next = tasks.filter((task) => taskKey(task) !== deleteTarget.id); setCatalog((cur) => ({ ...cur, tasks: next })); applySelection(next[0] ?? null) }, true) },
      }}
    >
      <main className="flex h-full min-h-0 flex-col">
        <div className="hidden h-10 shrink-0 items-center gap-2 overflow-x-auto border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 sm:px-4 lg:flex">
          <div className="flex h-7 items-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0.5">
            {([['config', Settings2, 'automations.view.config'], ['inbox', Inbox, 'automations.view.inbox']] as const).map(([v, Icon, key]) => (
              <button key={v} type="button" onClick={() => setPanelView(v)} className={`inline-flex items-center gap-1.5 rounded-[6px] px-2 py-0.5 text-[11px] transition-colors ${panelView === v ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text-muted)]'}`}>
                <Icon className="h-3.5 w-3.5" />{t(key)}
                {v === 'inbox' && unreadCount > 0 && <span className="rounded-full bg-[var(--nova-danger-border)] px-1.5 text-[10px] text-white">{unreadCount}</span>}
              </button>
            ))}
          </div>
          <div className="min-w-0 flex-1" />
          {selectedActiveRun && <span className="truncate rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-0.5 font-mono text-[11px] text-[var(--nova-text-faint)]">{selectedActiveRun.status} · {selectedActiveRun.id}</span>}
        </div>
        {panelView === 'inbox' ? (
          inboxItems.length === 0 ? <EmptyState variant="page" icon={Inbox} title={t('automations.inbox.empty')} className="min-h-0 flex-1 text-[var(--nova-text-faint)]" /> : (
            <div className="min-h-0 flex-1 overflow-y-auto px-6 py-5"><div className="mx-auto flex max-w-5xl flex-col gap-3">
              {inboxItems.map((item) => (
                <div key={item.id} className={`${CARD_CLS} p-3 text-xs`}>
                  <div className="flex items-start gap-3">
                    <Inbox className={`mt-0.5 h-4 w-4 shrink-0 ${item.read_at ? 'text-[var(--nova-text-faint)]' : 'text-[var(--nova-text)]'}`} />
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-medium text-[var(--nova-text)]">{item.title}</span>
                        <span className="rounded border border-[var(--nova-border)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{t(`automations.inbox.status.${item.status}`)}</span>
                        <span className="text-[11px] text-[var(--nova-text-faint)]">{findTaskByTarget(tasks, item.task_id, item.workspace, item.project_id)?.name || item.task_id}</span>
                        <span className="ml-auto text-[11px] text-[var(--nova-text-faint)]">{new Date(item.created_at).toLocaleString()}</span>
                      </div>
                      <div className="mt-1 whitespace-pre-wrap leading-5 text-[var(--nova-text-muted)]">{item.summary}</div>
                      {item.evidence.length > 0 && <div className="mt-2 flex flex-col gap-1">{item.evidence.slice(0, 3).map((ev, i) => (
                        <div key={`${item.id}-${i}`} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-1 text-[11px] text-[var(--nova-text-muted)]">
                          <span className="font-medium">{ev.source}</span><span className="mx-1 text-[var(--nova-text-faint)]">·</span><span>{ev.title}</span>
                          {ev.ref && <span className="ml-1 text-[var(--nova-text-faint)]">{ev.ref}</span>}
                          {ev.snippet && <div className="mt-0.5 line-clamp-2 text-[var(--nova-text-faint)]">{ev.snippet}</div>}
                        </div>
                      ))}</div>}
                    </div>
                  </div>
                  <div className="mt-3 flex flex-wrap justify-end gap-2">
                    {!item.read_at && <button type="button" onClick={() => void updateInboxItem(() => markAutomationInboxItemRead(item.id))} className={inboxBtnCls}><Check className="h-3.5 w-3.5" />{t('automations.inbox.markRead')}</button>}
                    {item.run_id && <button type="button" onClick={() => { const run = tasks.flatMap((c) => c.recent_runs || []).find((r) => r.id === item.run_id); if (run) openRun(run) }} className={inboxBtnCls}><Route className="h-3.5 w-3.5" />{t('automations.runs.viewTimeline')}</button>}
                    {item.status !== 'dismissed' && <button type="button" onClick={() => { setError(null); void updateInboxItem(() => dismissAutomationInboxItem(item.id)) }} className={inboxBtnCls}><X className="h-3.5 w-3.5" />{t('automations.inbox.dismiss')}</button>}
                  </div>
                </div>
              ))}
            </div></div>
          )
        ) : Boolean(activeId) || creating ? (
          <div className="min-h-0 flex-1 overflow-y-auto"><div className="mx-auto flex w-full min-w-0 max-w-5xl flex-col gap-5 px-4 py-5 sm:px-6">
            <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--nova-border)] pb-4">
              <div className="min-w-0">
                <div className="truncate text-sm font-medium text-[var(--nova-text)]">{draft.name || t('automations.newTask')}</div>
                <div className="mt-1 truncate text-[11px] text-[var(--nova-text-faint)]">{draftProject?.name || t('automations.project.unknown')} · {t(draft.enabled ? 'automations.enabled' : 'automations.disabled')}</div>
              </div>
              {activeId && <Button type="button" size="sm" variant="destructive" onClick={async () => { if (activeId && await flushAutosave()) setDeleteTarget({ id: activeId, name: draft.name || activeId }) }} disabled={saving || running} className="nova-nav-item h-8 shrink-0 rounded-[var(--nova-radius)] border border-[var(--nova-border)] px-3" aria-label={t('automations.deleteTask')}><Trash2 data-icon="inline-start" />{t('automations.deleteTask')}</Button>}
            </div>
            <section className="grid gap-3 border-b border-[var(--nova-border)] pb-5 md:grid-cols-2">
              <SelectField label={t('automations.field.project')} description={!creating ? t('automations.project.ownershipHelp') : undefined} value={draftProjectId} disabled={!creating} placeholder={t('automations.project.choose')} className={CONFIG_CLS}
                onChange={(nextId) => { if (!creating) return; const p = projects.find((c) => c.id === nextId && c.status === 'available'); if (p) patchDraft({ scope: 'workspace', target: projectTarget(p) }) }}
                options={projects.map((o) => ({ value: o.id, label: o.name, disabled: o.status !== 'available' }))} />
              {creating && <SelectField label={t('automations.field.template')} value={selectedTemplate?.id || '__blank__'} className={CONFIG_CLS}
                onChange={(v) => {
                  const tplId = v === '__blank__' ? null : v
                  const target = stateRef.current.draft.target?.kind ? stateRef.current.draft.target : UNASSIGNED
                  const tpl = tplId ? templates.find((c) => c.id === tplId) : null
                  if (tplId && !tpl) return
                  if (tpl && !tpl.target_kinds.includes(target.kind)) throw new Error(`Automation template ${tpl.id} does not support target ${target.kind}`)
                  const defaults = tpl ? structuredClone(tpl.defaults) : null
                  setDraftValue(defaults ? normalizeTask({ ...newTask(target, defaults.name), ...defaults, scope: 'workspace', target, recent_runs: [] }, target) : newTask(target, t('automations.defaultName')), true)
                }}
                options={[{ value: '__blank__', label: t('automations.template.blank') }, ...availableTemplates.map((tpl) => ({ key: `${tpl.id}:${tpl.version}`, value: tpl.id, label: tpl.defaults.name }))]} />}
              <FormField htmlFor="automation-name" label={t('automations.field.name')}><Input id="automation-name" value={draft.name} onChange={(e) => patchDraft({ name: e.target.value })} className={CONFIG_CLS} /></FormField>
              <EnabledField label={t('automations.field.enabled')} checked={draft.enabled} onChange={(enabled) => patchDraft({ enabled })} enabledLabel={t('automations.enabled')} disabledLabel={t('automations.disabled')} />
              <SelectField label={t('automations.field.modelProfile')} value={draft.model_profile_id || '__inherit__'} className={CONFIG_CLS} onChange={(id) => patchDraft({ model_profile_id: id === '__inherit__' ? '' : id })} options={[{ value: '__inherit__', label: t('automations.model.inherit', { label: inheritedProfile }) }, ...modelProfileOptions]} />
              <SelectField label={t('automations.field.sessionStrategy')} value={draft.session_strategy} className={CONFIG_CLS} onChange={(s) => patchDraft({ session_strategy: s as AutomationTask['session_strategy'] })} options={[{ value: 'per_run', label: t('automations.sessionStrategy.perRun') }, { value: 'per_task', label: t('automations.sessionStrategy.perTask') }]} />
              <div className="flex items-end text-[11px] leading-5 text-[var(--nova-text-faint)]">{t(draft.session_strategy === 'per_task' ? 'automations.sessionStrategy.perTaskHelp' : 'automations.sessionStrategy.perRunHelp')}</div>
              <div className="md:col-span-2"><FormField label={t('automations.field.prompt')}><Textarea autoResize value={draft.prompt} onChange={(e) => patchDraft({ prompt: e.target.value })} aria-label={t('automations.field.prompt')} placeholder={t('automations.prompt.placeholder')} className={`${CONFIG_CLS} min-h-32 resize-y leading-5 shadow-none focus-visible:ring-0`} /></FormField></div>
            </section>
            <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
              <FormSectionHeader title={t('automations.section.triggers')} />
              <TriggerEditor task={draft} onChange={(triggers) => patchDraft({ schedule: triggers.find((tr) => tr.type === 'schedule')?.schedule ?? stateRef.current.draft.schedule, triggers })} />
            </section>
            <section className="flex flex-col gap-3 pb-5">
              <FormSectionHeader title={t('automations.section.runs')} />
              {runs.length === 0 ? <EmptyState variant="compact" title={t('automations.runs.empty')} className={`${CARD_CLS} text-[var(--nova-text-faint)]`} /> : (
                <div className="flex flex-col gap-2">{runs.slice(0, 5).map((run) => <div key={run.id} className={`${CARD_CLS} px-3 py-2`}>
                  <div className="flex items-center gap-2">
                    <span className="font-medium">{t(`automations.runs.status.${run.status}`)}</span>
                    <span className="text-[11px] text-[var(--nova-text-faint)]">{new Date(run.started_at).toLocaleString()}</span>
                    {run.session_id && <button type="button" onClick={() => openRun(run)} className={`nova-nav-item ml-auto rounded-[var(--nova-radius)] px-2 py-0.5 text-[11px] ${selectedActiveRun?.id === run.id ? 'is-active' : 'text-[var(--nova-text-muted)]'}`}>{t('automations.runs.viewTimeline')}</button>}
                  </div>
                  <div className="mt-1 line-clamp-3 whitespace-pre-wrap text-[11px] leading-5 text-[var(--nova-text-muted)]">{run.error || run.summary}</div>
                </div>)}</div>
              )}
            </section>
          </div></div>
        ) : (
          <EmptyState variant="page" icon={Plus} title={t('automations.empty.title')} description={t('automations.empty.description')} action={{ label: t('automations.newTask'), onClick: () => void createNew() }} className="min-h-0 flex-1 overflow-y-auto px-4 py-10" />
        )}
      </main>
    </ResourceManagerShell>
  )
}
