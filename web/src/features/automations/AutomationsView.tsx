import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Clock3, Inbox, Loader2, Play, Plus, RefreshCw, Settings2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { EmptyState } from '@/components/common/EmptyState'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { useResponsiveAgentOpen } from '@/components/layout/resource-workspace'
import { ResourceManagerShell } from '@/components/resource-manager/ResourceManagerShell'
import { Button } from '@/components/ui/button'
import { getAgentChatProjects, type AgentChatProjectType } from '@/features/agent-chat/api'
import { requestAgentChatSessionNavigation } from '@/features/agent-chat/session-navigation'
import { isProjectChangeForProject, workspaceChangePaths, type WorkspaceChangeEvent } from '@/features/changes/types'
import { fetchProjectSettings } from '@/features/settings/api'
import type { Settings } from '@/features/settings/types'
import { useAutoSave } from '@/hooks/useAutoSave'
import {
  checkAutomation, createAgentCommandID, createAutomation, deleteAutomation, dismissAutomationInboxItem,
  getAutomationCatalog, getAutomationInbox, getAutomationTemplates, markAutomationInboxItemRead,
  startAutomationRun, updateAutomation, type AutomationInboxItem, type AutomationRunRecord,
  type AutomationTask, type AutomationTaskTemplate, type AutomationTriggerDefinition,
} from '@/lib/api'
import { AutomationConfigPanel } from './AutomationConfigPanel'
import { AutomationTaskCatalog, InboxPanel } from './AutomationPanels'
import {
  automationProjectOptions, automationProjectTarget, automationTaskDraftSignature, automationTaskKey,
  automationTaskProjectID, automationTaskUpdate, buildAutomationModelProfileOptions, cloneAutomationTask,
  defaultAutomationProject, defaultAutomationTarget, findAutomationTaskByTarget, findAutomationTaskForRun,
  inheritedAutomationModelProfileLabel, newAutomationTask, newAutomationTaskFromTemplate,
  normalizeAutomationTaskShape, upsertAutomationTask, type AutomationProjectOption,
} from './automation-helpers'
import { AUTOMATION_NAVIGATION_EVENT, consumeAutomationNavigation, type AutomationNavigationTarget } from './automation-navigation'

type AutomationPanelView = 'config' | 'inbox'
const isAutomationTaskFile = (path: string) => {
  const n = path.replaceAll('\\', '/').toLowerCase()
  return n === 'automations/tasks.json' || n.endsWith('/automations/tasks.json')
}

export function AutomationsView({ projectId = '', projectType = 'book', onOpenAgentChat }: {
  projectId?: string; projectType?: AgentChatProjectType; workspace: string; onOpenAgentChat?: () => void
}) {
  const { t, i18n } = useTranslation()
  const unassignedTarget = useMemo(() => defaultAutomationTarget({ projectId: '', workspace: '' }), [])
  const [tasks, setTasks] = useState<AutomationTask[]>([])
  const [projects, setProjects] = useState<AutomationProjectOption[]>([])
  const [templates, setTemplates] = useState<AutomationTaskTemplate[]>([])
  const [inboxItems, setInboxItems] = useState<AutomationInboxItem[]>([])
  const [effectiveSettings, setEffectiveSettings] = useState<Settings | null>(null)
  const [activeId, setActiveId] = useState('')
  const [draft, setDraft] = useState<AutomationTask>(() => newAutomationTask(unassignedTarget, t('automations.defaultName')))
  const [creating, setCreating] = useState(false)
  const [panelView, setPanelView] = useState<AutomationPanelView>('config')
  const [agentOpen, setAgentOpen] = useResponsiveAgentOpen()
  const [saving, setSaving] = useState(false)
  const [initialLoadComplete, setInitialLoadComplete] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<{ id: string; name: string } | null>(null)
  const [navigationTarget, setNavigationTarget] = useState<AutomationNavigationTarget | null>(null)

  const activeIdRef = useRef('')
  const mountedRef = useRef(true)
  const loadSequenceRef = useRef(0)
  const draftDirtyRef = useRef(false)
  const draftRef = useRef(draft)
  const creatingRef = useRef(creating)
  draftRef.current = draft
  creatingRef.current = creating

  const applySelection = useCallback((task: AutomationTask | null, nextCreating = false, dirty = false) => {
    const key = task ? automationTaskKey(task) : ''
    const nextDraft = task ? cloneAutomationTask(task, unassignedTarget) : newAutomationTask(unassignedTarget, t('automations.defaultName'))
    activeIdRef.current = key; setActiveId(key)
    draftRef.current = nextDraft; setDraft(nextDraft)
    draftDirtyRef.current = dirty; setCreating(nextCreating)
  }, [t, unassignedTarget])

  const load = useCallback(async () => {
    const sequence = ++loadSequenceRef.current
    try {
      const locale = i18n.resolvedLanguage || i18n.language || 'zh-CN'
      const [projectEntries, taskTemplates, catalog] = await Promise.all([
        getAgentChatProjects(), getAutomationTemplates(locale), getAutomationCatalog(),
      ])
      const projectDirectory = automationProjectOptions(projectEntries)
      if (!mountedRef.current || sequence !== loadSequenceRef.current) return
      const groups = new Map(catalog.map((g) => [g.project_id, g]))
      let failedCount = 0
      const normalized: AutomationTask[] = []
      const inbox: AutomationInboxItem[] = []
      for (const project of projectDirectory) {
        const group = groups.get(project.id)
        if (!group) continue
        if (group.error) { failedCount++; console.error(`[automations] failed to load Project catalog project_id=${project.id}`, group.error); continue }
        const target = automationProjectTarget(project)
        normalized.push(...group.tasks.map((task) => normalizeAutomationTaskShape(task, target)))
        inbox.push(...group.inbox)
      }
      // A Project switch must not discard an existing dirty definition while the request settles.
      const preserveDraft = draftDirtyRef.current && Boolean(activeIdRef.current || creatingRef.current)
      setTasks(normalized); setProjects(projectDirectory); setTemplates(taskTemplates); setInboxItems(inbox)
      setError(failedCount > 0 ? t('automations.project.loadPartial', { count: failedCount }) : null)
      if (!preserveDraft) {
        applySelection(normalized.find((task) => automationTaskKey(task) === activeIdRef.current) ?? normalized[0] ?? null)
      }
    } catch (e) {
      if (mountedRef.current && sequence === loadSequenceRef.current) setError((e as Error).message)
    } finally {
      if (mountedRef.current && sequence === loadSequenceRef.current) setInitialLoadComplete(true)
    }
  }, [applySelection, i18n.language, i18n.resolvedLanguage, t])

  const draftProject = projects.find((p) => p.id === automationTaskProjectID(draft))
  useEffect(() => {
    let cancelled = false
    setEffectiveSettings(null)
    if (!draftProject) return () => { cancelled = true }
    void fetchProjectSettings(draftProject.id)
      .then((s) => { if (!cancelled) setEffectiveSettings(s.effective) })
      .catch((cause) => {
        if (cancelled) return
        console.error('[automations] failed to load selected Project settings', cause)
        setError(cause instanceof Error ? cause.message : String(cause))
      })
    return () => { cancelled = true }
  }, [draftProject?.id])

  const catalogActiveRuns = useMemo(() => tasks.flatMap((task) => (task.recent_runs || []).filter((r) => r.status === 'running').map((run) => ({ task_id: run.task_id, run }))), [tasks])
  const selectedActiveRun = catalogActiveRuns.find((a) => { const task = findAutomationTaskForRun(tasks, a.run); return task ? automationTaskKey(task) === activeId : false })?.run
  const running = Boolean(selectedActiveRun)

  useEffect(() => {
    mountedRef.current = true; void load()
    return () => { mountedRef.current = false; loadSequenceRef.current += 1 }
  }, [load])

  useEffect(() => {
    const onNav = (e: Event) => setNavigationTarget(consumeAutomationNavigation() || (e as CustomEvent<AutomationNavigationTarget>).detail)
    window.addEventListener(AUTOMATION_NAVIGATION_EVENT, onNav)
    const queued = consumeAutomationNavigation()
    if (queued) setNavigationTarget(queued)
    return () => window.removeEventListener(AUTOMATION_NAVIGATION_EVENT, onNav)
  }, [])

  useEffect(() => {
    const onChange = (e: Event) => {
      const detail = (e as CustomEvent<WorkspaceChangeEvent>).detail
      if (!projects.some((p) => isProjectChangeForProject(detail, p.id))) return
      const paths = workspaceChangePaths(detail)
      if (paths.length > 0 && !paths.some(isAutomationTaskFile)) return
      void load()
    }
    window.addEventListener('nova:workspace-change', onChange)
    return () => window.removeEventListener('nova:workspace-change', onChange)
  }, [load, projects])

  const unreadInboxCount = useMemo(() => inboxItems.filter((i) => !i.read_at && i.status !== 'dismissed').length, [inboxItems])
  const modelProfileOptions = useMemo(() => buildAutomationModelProfileOptions(effectiveSettings, draft.model_profile_id, t), [draft.model_profile_id, effectiveSettings, t])
  const inheritedProfile = useMemo(() => inheritedAutomationModelProfileLabel(effectiveSettings, draftProject?.type || projectType, t), [draftProject?.type, effectiveSettings, projectType, t])

  const automationBaseline = useMemo(() => activeId && !creating ? { ...(tasks.find((task) => automationTaskKey(task) === activeId) ?? draftRef.current), id: activeId } : null, [activeId, creating, tasks])
  const automationDraft = useMemo(() => activeId && !creating ? { ...draft, id: activeId } : null, [activeId, creating, draft])
  const automationAutosave = useAutoSave<AutomationTask & { id: string }, ReturnType<typeof automationTaskUpdate>, AutomationTask>({
    draft: automationDraft, baseline: automationBaseline, active: Boolean(activeId && !creating), scopeKey: activeId, delayMs: 600,
    makePayload: automationTaskUpdate, signature: (v) => automationTaskDraftSignature(v as AutomationTask),
    baselineFromSaved: (saved) => ({ ...saved, id: activeId }),
    save: async (id, payload) => normalizeAutomationTaskShape(await updateAutomation(id, payload), draftRef.current.target?.kind ? draftRef.current.target : unassignedTarget),
    onSaved: (saved, _mode, submitted) => {
      setTasks((cur) => upsertAutomationTask(cur, saved))
      if (automationTaskDraftSignature(draftRef.current) === automationTaskDraftSignature(submitted)) {
        const nextDraft = cloneAutomationTask(saved, unassignedTarget)
        draftRef.current = nextDraft; setDraft(nextDraft); draftDirtyRef.current = false
      }
    },
    onAutoSaveError: (cause) => {
      console.error('[automations] failed to autosave task configuration', cause)
      setError(cause instanceof Error ? cause.message : String(cause))
    },
  })

  const flushAutosave = useCallback(async () => {
    setError(null)
    if (!activeIdRef.current || creatingRef.current) return true
    try {
      const pending = automationAutosave.flushPending()
      if (pending) await pending
      else if (automationAutosave.status === 'error') await automationAutosave.saveNow('manual')
      return true
    } catch (cause) {
      console.error('[automations] failed to autosave task configuration', cause)
      setError(cause instanceof Error ? cause.message : String(cause))
      return false
    }
  }, [automationAutosave.flushPending, automationAutosave.saveNow, automationAutosave.status])

  const openRun = useCallback((run: AutomationRunRecord) => {
    setError(null)
    if (!run.project_id || !run.session_id) { setError(t('automations.run.missingConversation')); return }
    requestAgentChatSessionNavigation({ projectId: run.project_id, sessionId: run.session_id })
    onOpenAgentChat?.()
  }, [onOpenAgentChat, t])

  useEffect(() => {
    if (!navigationTarget || tasks.length === 0) return
    let cancelled = false
    void (async () => {
      if (!await flushAutosave() || cancelled) return
      const task = tasks.find((c) => automationTaskKey(c) === navigationTarget.taskId)
        || findAutomationTaskByTarget(tasks, navigationTarget.taskId, navigationTarget.workspace, navigationTarget.projectId)
      if (!task || cancelled) return
      applySelection(task)
      if (navigationTarget.inboxId) setPanelView('inbox')
      else if (navigationTarget.runId) {
        const run = task.recent_runs?.find((r) => r.id === navigationTarget.runId)
        if (run) openRun(run); else setPanelView('config')
      } else setPanelView('config')
      setNavigationTarget(null)
    })()
    return () => { cancelled = true }
  }, [applySelection, flushAutosave, navigationTarget, openRun, tasks])

  const selectTask = async (task: AutomationTask) => {
    if (!(await flushAutosave())) return
    applySelection(task); setPanelView('config'); closeMobilePanes()
  }

  const createNew = async (owner?: AutomationProjectOption) => {
    if (!(await flushAutosave())) return
    const project = owner?.status === 'available' ? owner : defaultAutomationProject(projects, projectId)
    const target = project ? automationProjectTarget(project) : unassignedTarget
    activeIdRef.current = ''; setActiveId('')
    const nextDraft = newAutomationTask(target, t('automations.defaultName'))
    draftRef.current = nextDraft; setDraft(nextDraft); draftDirtyRef.current = true
    setCreating(true); setPanelView('config'); closeMobilePanes()
  }

  const runSaving = async (action: () => Promise<void>, rethrow = false) => {
    setSaving(true); setError(null)
    try { await action() }
    catch (e) { setError((e as Error).message); if (rethrow) throw e }
    finally { setSaving(false) }
  }

  const setDraftField = (patch: Partial<AutomationTask>) => {
    draftDirtyRef.current = true
    setDraft((cur) => { const next = { ...cur, ...patch }; draftRef.current = next; return next })
  }

  const setDraftTriggers = (triggers: AutomationTriggerDefinition[]) => {
    draftDirtyRef.current = true
    setDraft((cur) => {
      const next = { ...cur, schedule: triggers.find((tr) => tr.type === 'schedule')?.schedule ?? cur.schedule, triggers }
      draftRef.current = next; return next
    })
  }

  const updateInboxItem = async (action: () => Promise<AutomationInboxItem>) => {
    try { const updated = await action(); setInboxItems((cur) => cur.map((c) => c.id === updated.id ? updated : c)) }
    catch (e) { setError((e as Error).message) }
  }

  const hasEditableDraft = Boolean(activeId) || creating

  return (
    <ResourceManagerShell
      icon={Clock3}
      title={t('automations.title')}
      subtitle={t('automations.summary', { tasks: tasks.length, running: catalogActiveRuns.length })}
      error={error}
      errorTitle={t('automations.error')}
      onSaveShortcut={activeId && !creating ? flushAutosave : undefined}
      loading={!initialLoadComplete}
      autosave={activeId && !creating ? { status: automationAutosave.status, error: automationAutosave.error, onRetry: flushAutosave } : null}
      actions={
        <>
          <Button type="button" size="sm" variant="outline" disabled={!activeId || running || saving} className="nova-nav-item border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]" aria-label={t('automations.checkTriggers')} onClick={async () => {
            if (!activeId || !(await flushAutosave())) return
            await runSaving(async () => {
              await checkAutomation(activeId)
              const target = draftRef.current.target
              if (!target?.kind) throw new Error(t('automations.project.required'))
              const inbox = await getAutomationInbox(target)
              const targetProjectID = target.kind === 'workspace' ? target.project_id : ''
              setInboxItems((cur) => [...cur.filter((i) => !targetProjectID || i.project_id !== targetProjectID), ...inbox])
              setPanelView('inbox')
            })
          }}>
            <RefreshCw data-icon="inline-start" /><span className="hidden sm:inline">{t('automations.checkTriggers')}</span>
          </Button>
          <Button type="button" size="sm" variant="secondary" disabled={!activeId || running || saving} className="nova-nav-item border border-[var(--nova-border)] bg-[var(--nova-active)]" aria-label={t(running ? 'automations.running' : 'automations.runNow')} onClick={async () => {
            if (!activeId || !(await flushAutosave())) return
            await runSaving(async () => {
              const run = await startAutomationRun(activeId, createAgentCommandID())
              if (!run.project_id || !run.session_id) throw new Error(t('automations.run.missingConversation'))
              requestAgentChatSessionNavigation({ projectId: run.project_id, sessionId: run.session_id })
              onOpenAgentChat?.(); void load()
            })
          }}>
            <Play data-icon="inline-start" /><span className="hidden sm:inline">{t(running ? 'automations.running' : 'automations.runNow')}</span>
          </Button>
          {creating && (
            <Button type="button" size="sm" variant="secondary" disabled={saving || running} className="nova-nav-item border border-[var(--nova-border)] bg-[var(--nova-active)]" aria-label={t('common.create')} onClick={async () => {
              if (!creating) return
              if (!automationTaskProjectID(draftRef.current)) { setError(t('automations.project.required')); return }
              await runSaving(async () => {
                const normalized = normalizeAutomationTaskShape(await createAutomation(draftRef.current), unassignedTarget)
                applySelection(normalized); setTasks((cur) => upsertAutomationTask(cur, normalized))
              })
            }}>
              {saving ? <Loader2 data-icon="inline-start" className="animate-spin" /> : <Plus data-icon="inline-start" />}
              <span className="hidden sm:inline">{t(saving ? 'common.creating' : 'common.create')}</span>
            </Button>
          )}
        </>
      }
      contentViews={{
        value: panelView,
        items: [{ value: 'config', label: t('automations.mobile.task') }, { value: 'inbox', label: t('automations.mobile.inbox') }],
        onValueChange: (v) => { if (v === 'config' || v === 'inbox') setPanelView(v) },
      }}
      sidebar={{
        id: 'automation-tasks', title: t('automations.title'), icon: <Clock3 className="h-4 w-4" />, mobileClassName: 'w-[min(90vw,360px)]',
        resize: { layoutKey: 'nova-automations-task-list-layout', label: t('layout.resize.sidebar'), defaultSize: '288px', minSize: '220px', maxSize: '40%' },
        content: <AutomationTaskCatalog tasks={tasks} projects={projects} activeRuns={catalogActiveRuns} activeId={activeId} onSelect={selectTask} onCreate={() => void createNew()} onCreateForProject={(p) => void createNew(p)} />,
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
        open: Boolean(deleteTarget),
        onOpenChange: (open) => { if (!open) setDeleteTarget(null) },
        title: t('automations.deleteTask.title'),
        description: t('automations.deleteTask.confirm', { name: deleteTarget?.name || '' }),
        confirmLabel: t('automations.deleteTask'),
        tone: 'danger',
        onConfirm: async () => {
          if (!deleteTarget) return
          await runSaving(async () => {
            await deleteAutomation(deleteTarget.id)
            const next = tasks.filter((task) => automationTaskKey(task) !== deleteTarget.id)
            setTasks(next); applySelection(next[0] ?? null)
          }, true)
        },
      }}
    >
      <main className="flex h-full min-h-0 flex-col">
        <div className="hidden h-10 shrink-0 items-center gap-2 overflow-x-auto border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 sm:px-4 lg:flex">
          <div className="flex h-7 items-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0.5">
            {([['config', Settings2, 'automations.view.config'], ['inbox', Inbox, 'automations.view.inbox']] as const).map(([v, Icon, labelKey]) => (
              <button key={v} type="button" onClick={() => setPanelView(v)} className={`inline-flex items-center gap-1.5 rounded-[6px] px-2 py-0.5 text-[11px] transition-colors ${panelView === v ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text-muted)]'}`}>
                <Icon className="h-3.5 w-3.5" />{t(labelKey)}
                {v === 'inbox' && unreadInboxCount > 0 && <span className="rounded-full bg-[var(--nova-danger-border)] px-1.5 text-[10px] text-white">{unreadInboxCount}</span>}
              </button>
            ))}
          </div>
          <div className="min-w-0 flex-1" />
          {selectedActiveRun && (
            <span className="truncate rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-0.5 font-mono text-[11px] text-[var(--nova-text-faint)]">
              {selectedActiveRun.status} · {selectedActiveRun.id}
            </span>
          )}
        </div>
        {panelView === 'inbox' ? (
          <InboxPanel
            items={inboxItems} tasks={tasks}
            onRead={(item) => { if (!item.read_at) void updateInboxItem(() => markAutomationInboxItemRead(item.id)) }}
            onDismiss={(item) => { setError(null); void updateInboxItem(() => dismissAutomationInboxItem(item.id)) }}
            onOpenRun={(runId) => { const run = tasks.flatMap((t) => t.recent_runs || []).find((r) => r.id === runId); if (run) openRun(run) }}
          />
        ) : hasEditableDraft ? (
          <AutomationConfigPanel
            activeId={activeId} activeRunId={selectedActiveRun?.id || ''} draft={draft}
            inheritedModelProfile={inheritedProfile} modelProfileOptions={modelProfileOptions}
            projects={projects} templates={templates} creating={creating} running={running} saving={saving}
            onChange={setDraftField} onOpenRun={openRun} onTriggersChange={setDraftTriggers}
            onProjectChange={(nextId) => {
              if (!creating) return
              const p = projects.find((c) => c.id === nextId && c.status === 'available')
              if (p) setDraftField({ scope: 'workspace', target: automationProjectTarget(p) })
            }}
            onTemplateChange={(tplId) => {
              if (!creating) return
              const target = draftRef.current.target?.kind ? draftRef.current.target : unassignedTarget
              const tpl = tplId ? templates.find((c) => c.id === tplId) : null
              if (tplId && !tpl) return
              const nextDraft = tpl ? newAutomationTaskFromTemplate(tpl, target) : newAutomationTask(target, t('automations.defaultName'))
              draftRef.current = nextDraft; setDraft(nextDraft); draftDirtyRef.current = true
            }}
            onRemove={async () => { if (activeId && await flushAutosave()) setDeleteTarget({ id: activeId, name: draft.name || activeId }) }}
          />
        ) : (
          <EmptyState variant="page" icon={Plus} title={t('automations.empty.title')} description={t('automations.empty.description')} action={{ label: t('automations.newTask'), onClick: () => void createNew() }} className="min-h-0 flex-1 overflow-y-auto px-4 py-10" />
        )}
      </main>
    </ResourceManagerShell>
  )
}
