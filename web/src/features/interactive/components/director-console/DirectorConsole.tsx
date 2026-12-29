import { memo, useEffect, useMemo, useState } from 'react'
import loadable from '@loadable/component'
import { Activity, ArrowRight, ChevronDown, Clapperboard, GitBranch, LayoutDashboard, Loader2, LoaderCircle, Map as MapIcon, Pencil, Save, SlidersHorizontal, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { LoadingState } from '@/components/common/LoadingState'
import { MarkdownViewToggle } from '@/components/common/MarkdownEditPreview'
import { ThemedMarkdownRenderer } from '@/components/common/MarkdownRenderer'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import type { LoreItem } from '@/lib/api-client/types'
import { cn } from '@/lib/utils'
import { gamePlanningTemplateName } from '../../story-helpers'
import type { BranchPlan, BranchSummary, GamePlanningTemplate, ImagePreset, InteractiveStoryUpdateInput, Snapshot, StoryProtagonist, StorySummary, Teller, TurnPresentationPatch } from '../../types'
import { branchDisplayName } from '../branching/CreateBranchDialog'
import { buildStoryStateModel, type ActorStateEntry } from '../story-state/model'
import { ActorReferenceProvider, ChangesSummary, StateDetailsDialog, type StoryStateDisplayPreference } from '../story-state/StoryStateLedger'

const StoryTuningView = loadable(() => import('./StoryTuningView'), { resolveComponent: (m) => m.StoryTuningView })
export type DirectorConsoleTab = 'overview' | 'controls' | 'routes'

const TAB_PREFIX = 'nova.directorConsole.tab.', LEGACY_TAB_PREFIX = 'nova.directorConsole.stateTab.', MAX_BRANCH_PLAN_BYTES = 64 * 1024
const LEGACY_TAB_MAP: Record<string, DirectorConsoleTab> = {
  overview: 'overview', controls: 'controls', routes: 'routes', tuning: 'controls', branches: 'routes',
  changes: 'overview', actors: 'overview', world: 'overview', plan: 'overview',
}

export function readStoredDirectorConsoleTab(storyId?: string): DirectorConsoleTab | null {
  try {
    const suffix = storyId || 'default'
    const v = window.localStorage.getItem(`${TAB_PREFIX}${suffix}`) || window.localStorage.getItem(`${LEGACY_TAB_PREFIX}${suffix}`)
    return v ? LEGACY_TAB_MAP[v] ?? null : null
  } catch { return null }
}

export const writeStoredDirectorConsoleTab = (storyId: string | undefined, tab: DirectorConsoleTab) => {
  try { window.localStorage.setItem(`${TAB_PREFIX}${storyId || 'default'}`, tab) } catch { /* ignore private mode */ }
}

export interface DirectorConsoleProps {
  projectId?: string; storyId?: string; story?: StorySummary; loreItems?: LoreItem[]; planningTemplates?: GamePlanningTemplate[]
  tellers?: Teller[]; imagePresets?: ImagePreset[]; onPlanningTemplateChange?: (templateId: string) => void | Promise<void>
  onStoryUpdate?: (input: InteractiveStoryUpdateInput) => void | Promise<void>; onOpenPresets?: () => void
  branchId: string; branches: BranchSummary[]; snapshot: Snapshot | null; branchPlanEditingDisabled?: boolean
  onPresentationChange?: (turnId: string, patch: TurnPresentationPatch) => Promise<void>
  onBranchPlanUpdate?: (markdown: string, baseRevision: string) => void | Promise<void>; stateError?: string
  stateDisplayPreference: StoryStateDisplayPreference; onStateDisplayPreferenceChange: (value: StoryStateDisplayPreference) => void
  onSwitchBranch: (branchId: string) => void | Promise<void>; onOpenBranchTimeline: () => void
}

export const DirectorConsole = memo(function DirectorConsole({
  projectId, storyId, story, loreItems, planningTemplates = [], tellers = [], imagePresets = [],
  onPlanningTemplateChange, onStoryUpdate, onOpenPresets, branchId, branches, snapshot,
  branchPlanEditingDisabled = false, onPresentationChange, onBranchPlanUpdate, stateError,
  stateDisplayPreference, onStateDisplayPreferenceChange, onSwitchBranch, onOpenBranchTimeline,
}: DirectorConsoleProps) {
  const { t } = useTranslation()
  const [activeTab, setActiveTab] = useState<DirectorConsoleTab>(() => readStoredDirectorConsoleTab(storyId) || 'overview')
  useEffect(() => setActiveTab(readStoredDirectorConsoleTab(storyId) || 'overview'), [storyId])

  const branchesCount = useMemo(() => new Set([...branches.map((b) => b.id), ...(snapshot?.graph?.branches || []).map((b) => b.id), ...(branchId ? [branchId] : [])]).size, [branchId, branches, snapshot?.graph?.branches])
  const turnCount = story?.turn_count ?? ((snapshot?.turns || []).length || (snapshot?.current_turn ? 1 : 0))
  const planningTemplate = planningTemplates.find((i) => i.id === story?.planning_template_id)
  const tabs: Array<{ id: DirectorConsoleTab; label: string; icon: React.ReactNode; count?: number }> = [
    { id: 'overview', label: t('directorPanel.consoleTab.overview'), icon: <LayoutDashboard className="director-console-tab__icon size-3.5" /> },
    { id: 'controls', label: t('directorPanel.consoleTab.controls'), icon: <SlidersHorizontal className="director-console-tab__icon size-3.5" /> },
    { id: 'routes', label: t('directorPanel.consoleTab.routes'), icon: <GitBranch className="director-console-tab__icon size-3.5" />, count: branchesCount },
  ]

  return (
    <aside className="director-console flex h-full min-h-0 flex-col border-l border-[var(--nova-border)] bg-[var(--director-canvas)] text-[var(--nova-text)]">
      <header className="shrink-0 border-b border-[var(--nova-border)] bg-[color-mix(in_srgb,var(--director-canvas)_92%,transparent)] px-4 py-3.5 backdrop-blur-xl lg:pr-12">
        <div className="flex min-w-0 items-center gap-3">
          <div data-testid="director-panel-icon" className="relative flex size-9 shrink-0 items-center justify-center rounded-[11px] border border-[var(--nova-border)] bg-[var(--director-panel)] text-[var(--director-brass)]" aria-label={t('directorPanel.consoleTitle')}>
            <Clapperboard className="size-4" />
            <span className="absolute -right-0.5 -top-0.5 size-2 rounded-full border-2 border-[var(--director-canvas)] bg-[var(--director-live)]" />
          </div>
          <div className="min-w-0 flex-1">
            <h2 className="director-console__display truncate text-sm font-semibold leading-5 text-[var(--nova-text)]">{t('directorPanel.consoleTitle')}</h2>
            <p className="mt-0.5 truncate text-[10px] text-[var(--nova-text-muted)]">{planningTemplate ? gamePlanningTemplateName(planningTemplate, t) : t('directorPanel.noPlanningTemplate')}</p>
            <div className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[9px] text-[var(--nova-text-faint)]">
              <span className="truncate">{t('directorPanel.branch', { branch: branchId || 'main' })}</span><span aria-hidden="true">/</span><span className="shrink-0">{t('directorPanel.turnCount', { count: turnCount })}</span>
            </div>
          </div>
        </div>
      </header>
      <Tabs value={activeTab} onValueChange={(v) => { const tab = v as DirectorConsoleTab; setActiveTab(tab); writeStoredDirectorConsoleTab(storyId, tab) }} className="shrink-0 gap-0 border-b border-[var(--nova-border)] bg-[var(--director-canvas)]">
        <TabsList variant="line" aria-label={t('directorPanel.consoleTabs')} className="h-10 w-full gap-0 rounded-none px-2">
          {tabs.map((item) => (
            <TabsTrigger key={item.id} value={item.id} aria-label={item.label} className="h-full min-w-0 flex-1 gap-1 rounded-none px-1 text-xs font-medium text-[var(--nova-text-faint)] after:bottom-0 after:bg-[var(--director-brass)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text-muted)] data-[state=active]:bg-transparent data-[state=active]:text-[var(--nova-text)]">
              {item.icon}<span className="director-console-tab__label min-w-0 truncate">{item.label}</span>
              {(item.count || 0) > 0 && <span aria-hidden="true" className="director-console-tab__count shrink-0 font-mono text-[9px] text-[var(--nova-text-faint)]">{item.count}</span>}
            </TabsTrigger>
          ))}
        </TabsList>
      </Tabs>
      <div className="min-h-0 flex-1 overflow-hidden">
        {activeTab === 'routes' ? (
          <BranchPreview branches={branches} currentBranchId={branchId} snapshot={snapshot} onSwitchBranch={onSwitchBranch} onOpenTimeline={onOpenBranchTimeline} />
        ) : activeTab === 'controls' ? (
          <StoryTuningView
            fallback={<LoadingState label={t('common.loading')} variant="panel" />}
            currentTurn={snapshot?.current_turn} onPresentationChange={onPresentationChange} presentationDisabled={branchPlanEditingDisabled}
            projectId={projectId} story={story} planningTemplates={planningTemplates} tellers={tellers} imagePresets={imagePresets}
            stateDisplayPreference={stateDisplayPreference} onStateDisplayPreferenceChange={onStateDisplayPreferenceChange}
            onPlanningTemplateChange={onPlanningTemplateChange} onUpdate={onStoryUpdate} onOpenPresets={onOpenPresets}
          />
        ) : (
          <OverviewView
            key={branchId} projectId={projectId} loreItems={loreItems} protagonist={story?.protagonist}
            snapshot={snapshot} stateError={stateError} plan={snapshot?.branch_plan}
            planningEnabled={story?.planning_mode === 'enabled'} branchPlanEditingDisabled={branchPlanEditingDisabled} onBranchPlanUpdate={onBranchPlanUpdate}
          />
        )}
      </div>
    </aside>
  )
})

export function OverviewView({ projectId, loreItems, protagonist, snapshot, stateError, plan, planningEnabled, branchPlanEditingDisabled = false, onBranchPlanUpdate }: {
  projectId?: string; loreItems?: LoreItem[]; protagonist?: StoryProtagonist; snapshot: Snapshot | null; stateError?: string
  plan?: BranchPlan; planningEnabled: boolean; branchPlanEditingDisabled?: boolean; onBranchPlanUpdate?: (markdown: string, baseRevision: string) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const model = useMemo(() => buildStoryStateModel(snapshot), [snapshot])
  const actors = useMemo<ActorStateEntry[]>(() => [...model.actors, ...model.archivedActors.map((e): ActorStateEntry => [e.actorId, { name: e.name, template_id: e.templateId }])], [model.actors, model.archivedActors])
  const error = snapshot?.current_turn?.state_error || stateError
  return (
    <ActorReferenceProvider actors={actors}>
      <div className="director-console__scroll h-full min-h-0 overflow-y-auto px-3 py-3">
        <div className="flex flex-col gap-3">
          <BranchPlanSummary plan={plan} planningEnabled={planningEnabled} editingDisabled={branchPlanEditingDisabled} onUpdate={onBranchPlanUpdate} />
          {error && <InlineErrorNotice message={error} />}
          <section className="story-state-ledger overflow-hidden rounded-xl border border-[var(--nova-border)] bg-[var(--director-panel)]">
            {model.changes.length > 0 ? <ChangesSummary changes={model.changes} actors={actors} schema={snapshot?.actor_state_schema} standalone />
              : <div className="flex items-center gap-2 px-3 py-2.5 text-[10px] text-[var(--nova-text-faint)]"><Activity className="size-3.5" /><span>{t('directorPanel.stateDeltaEmpty')}</span></div>}
          </section>
          <StateDetailsDialog projectId={projectId} loreItems={loreItems} protagonist={protagonist} snapshot={snapshot} stateError={stateError} />
        </div>
      </div>
    </ActorReferenceProvider>
  )
}

/** Current future blueprint. Collapsed mode deliberately reveals no planned story content. */
export function BranchPlanSummary({ plan, planningEnabled, editingDisabled = false, onUpdate }: {
  plan?: BranchPlan; planningEnabled: boolean; editingDisabled?: boolean; onUpdate?: (markdown: string, baseRevision: string) => void | Promise<void>
}) {
  const { t, i18n } = useTranslation()
  const [open, setOpen] = useState(false), [saving, setSaving] = useState(false)
  const [edit, setEdit] = useState<{ draft: string; baseRevision: string; preview: boolean; error: string } | null>(null)
  const markdown = plan?.markdown.trim() || ''
  const parsedDate = plan?.updated_at ? new Date(plan.updated_at) : null
  const updatedAt = parsedDate && !Number.isNaN(parsedDate.getTime()) ? parsedDate.toLocaleString(i18n.language) : ''
  const summary = markdown ? t('directorPanel.plan.sectionCount', { count: branchPlanH2Headings(markdown).length }) : t('directorPanel.plan.empty')

  const saveDraft = async () => {
    if (!edit || !onUpdate || saving || editingDisabled) return
    const err = validateBranchPlanDraft(edit.draft)
    if (err) { setEdit({ ...edit, error: t(`directorPanel.plan.validation.${err}`) }); return }
    setSaving(true); setEdit((c) => (c ? { ...c, error: '' } : c))
    try { await onUpdate(edit.draft.trim(), edit.baseRevision); setEdit(null) }
    catch (error) { setEdit((c) => (c ? { ...c, error: error instanceof Error ? error.message : t('directorPanel.plan.saveFailed') } : c)) }
    finally { setSaving(false) }
  }

  return (
    <Collapsible open={open} onOpenChange={setOpen} className="overflow-hidden rounded-xl border border-[var(--nova-border)] bg-[var(--director-panel)]">
      <CollapsibleTrigger asChild>
        <button type="button" className="flex w-full min-w-0 items-center gap-3 px-3 py-3 text-left outline-none transition-colors hover:bg-[var(--nova-hover)] focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--director-brass)]/45">
          <span className="flex size-8 shrink-0 items-center justify-center rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--director-brass)]"><MapIcon className="size-4" /></span>
          <span className="min-w-0 flex-1">
            <span className="block truncate text-xs font-semibold text-[var(--nova-text)]">{t('directorPanel.plan.title')}</span>
            <span className="mt-0.5 block truncate text-[10px] text-[var(--nova-text-faint)]">{t(planningEnabled ? 'directorPanel.planning.enabled' : 'directorPanel.planning.disabled')} · {summary}</span>
          </span>
          <ChevronDown className={cn('size-4 shrink-0 text-[var(--nova-text-faint)] transition-transform motion-reduce:transition-none', open && 'rotate-180')} />
        </button>
      </CollapsibleTrigger>
      <CollapsibleContent>
        <div className="border-t border-[var(--nova-border)] px-3 py-3">
          {markdown ? (
            <>
              <div className="mb-3 flex flex-wrap items-start justify-between gap-2">
                <p className="min-w-0 flex-1 text-[10px] leading-4 text-[var(--nova-text-faint)]">{t(planningEnabled ? 'directorPanel.plan.description' : 'directorPanel.plan.disabledDescription')}</p>
                {edit ? <MarkdownViewToggle preview={edit.preview} onPreviewChange={(preview) => setEdit({ ...edit, preview })} sourceLabel={t('directorPanel.plan.source')} />
                  : onUpdate ? <Button type="button" variant="outline" size="xs" onClick={() => !editingDisabled && setEdit({ draft: markdown, baseRevision: plan?.revision || '', preview: false, error: '' })} disabled={editingDisabled} title={editingDisabled ? t('directorPanel.plan.editBlocked') : t('common.edit')}><Pencil data-icon="inline-start" />{t('common.edit')}</Button> : null}
              </div>
              {edit ? (
                <div className="space-y-3">
                  {edit.preview ? <div className="max-h-[52vh] min-h-64 overflow-y-auto rounded-lg border border-[var(--nova-border)] bg-[var(--nova-bg)] px-3 py-3"><ThemedMarkdownRenderer content={edit.draft} className="text-xs leading-6 text-[var(--nova-text-muted)]" /></div>
                    : <Textarea autoResize={false} value={edit.draft} onChange={(e) => setEdit({ ...edit, draft: e.target.value, error: '' })} disabled={saving} aria-label={t('directorPanel.plan.editorLabel')} spellCheck={false} className="h-[min(52vh,34rem)] min-h-64 resize-y rounded-lg border-[var(--nova-border)] bg-[var(--nova-bg)] px-3 py-3 font-mono text-xs leading-5 text-[var(--nova-text)] shadow-none focus-visible:border-[var(--director-brass)] focus-visible:ring-[var(--director-brass)]/25" />}
                  {editingDisabled && <p className="text-[10px] leading-4 text-[var(--nova-text-faint)]">{t('directorPanel.plan.editBlocked')}</p>}
                  {edit.error && <InlineErrorNotice title={t('directorPanel.plan.saveFailed')} message={edit.error} />}
                  <div className="flex flex-wrap justify-end gap-2 border-t border-[var(--nova-border-soft)] pt-3">
                    <Button type="button" variant="outline" size="sm" onClick={() => !saving && setEdit(null)} disabled={saving}><X data-icon="inline-start" />{t('common.cancel')}</Button>
                    <Button type="button" size="sm" onClick={() => void saveDraft()} disabled={saving || editingDisabled || edit.draft.trim() === markdown}>
                      {saving ? <LoaderCircle data-icon="inline-start" className="animate-spin motion-reduce:animate-none" /> : <Save data-icon="inline-start" />}{t(saving ? 'common.saving' : 'common.save')}
                    </Button>
                  </div>
                </div>
              ) : (
                <>
                  <ThemedMarkdownRenderer content={markdown} className="text-xs leading-6 text-[var(--nova-text-muted)]" />
                  {updatedAt && <p className="mt-3 border-t border-[var(--nova-border-soft)] pt-2 text-[9px] text-[var(--nova-text-faint)]">{t('directorPanel.plan.updatedAt', { time: updatedAt })}</p>}
                </>
              )}
            </>
          ) : <p className="py-3 text-center text-[10px] leading-4 text-[var(--nova-text-faint)]">{t('directorPanel.plan.emptyHint')}</p>}
        </div>
      </CollapsibleContent>
    </Collapsible>
  )
}

export function validateBranchPlanDraft(markdown: string): 'empty' | 'too-large' | 'no-sections' | 'duplicate-sections' | null {
  const normalized = markdown.trim()
  if (!normalized) return 'empty'
  if (new TextEncoder().encode(normalized).byteLength > MAX_BRANCH_PLAN_BYTES) return 'too-large'
  const headings = branchPlanH2Headings(normalized)
  if (!headings.length) return 'no-sections'
  const keys = headings.map((h) => h.trim().replace(/\s+/g, ' ').toLowerCase())
  return new Set(keys).size !== keys.length ? 'duplicate-sections' : null
}

export function branchPlanH2Headings(markdown: string): string[] {
  const headings: string[] = []
  let fence = '', fenceLen = 0
  for (const line of markdown.replace(/\r\n?/g, '\n').split('\n')) {
    const m = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line)
    if (fence) { if (m && m[1][0] === fence && m[1].length >= fenceLen && m[2].trim() === '') { fence = ''; fenceLen = 0 } continue }
    if (m) { fence = m[1][0]; fenceLen = m[1].length; continue }
    const raw = /^ {0,3}##[\t ]+(.+)$/.exec(line)?.[1]?.trim() || ''
    const heading = (/^(.*?)[\t ]+#+[\t ]*$/.exec(raw)?.[1] ?? raw).trim()
    if (heading) headings.push(heading)
  }
  return headings
}

export function BranchPreview({ branches, currentBranchId, snapshot, onSwitchBranch, onOpenTimeline }: {
  branches: BranchSummary[]; currentBranchId: string; snapshot: Snapshot | null
  onSwitchBranch: (branchId: string) => void | Promise<void>; onOpenTimeline: () => void
}) {
  const { t } = useTranslation()
  const [switchingBranchId, setSwitchingBranchId] = useState(''), [switchError, setSwitchError] = useState('')
  const resolvedBranches = useMemo(() => {
    const merged = new Map([...branches, ...(snapshot?.graph?.branches || [])].map((b) => [b.id, b]))
    if (currentBranchId && !merged.has(currentBranchId)) {
      merged.set(currentBranchId, { id: currentBranchId, head: snapshot?.current_turn?.id || snapshot?.turns.at(-1)?.id || '', title: currentBranchId, created_at: snapshot?.turns[0]?.ts || '', current: true })
    }
    return [...merged.values()].sort((a, b) => a.id === 'main' ? -1 : b.id === 'main' ? 1 : a.created_at.localeCompare(b.created_at) || a.id.localeCompare(b.id))
  }, [branches, currentBranchId, snapshot])

  const graphNodes = snapshot?.graph?.nodes || []
  const { nodeCountByBranch, nodeById } = useMemo(() => {
    const counts = new Map<string, number>()
    const byId = new Map<string, (typeof graphNodes)[number]>()
    for (const node of graphNodes) {
      counts.set(node.branch_id, (counts.get(node.branch_id) ?? 0) + 1)
      byId.set(node.id, node)
    }
    return { nodeCountByBranch: counts, nodeById: byId }
  }, [graphNodes])
  const labels = { main: t('branchTimeline.mainBranch'), unknown: t('branchTimeline.unknownBranch') }
  const switchBranch = async (branch: BranchSummary) => {
    if (branch.id === currentBranchId || switchingBranchId) return
    setSwitchingBranchId(branch.id); setSwitchError('')
    try { await onSwitchBranch(branch.id) }
    catch (error) { console.error('[director-console] switch story branch from preview failed', { branchId: branch.id, error }); setSwitchError(t('directorPanel.branches.switchFailed')) }
    finally { setSwitchingBranchId('') }
  }

  return (
    <section data-testid="director-branch-preview" className="flex h-full min-h-0 flex-col">
      <div className="director-console__scroll min-h-0 flex-1 overflow-y-auto px-4 py-4">
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0">
            <h3 className="director-console__display truncate text-sm font-semibold text-[var(--nova-text)]">{t('directorPanel.branches.title')}</h3>
            <p className="mt-1 text-xs leading-5 text-[var(--nova-text-faint)]">{t('directorPanel.branches.description')}</p>
          </div>
          <span className="shrink-0 rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 py-0.5 font-mono text-[10px] text-[var(--nova-text-muted)]">{resolvedBranches.length}</span>
        </div>
        {resolvedBranches.length > 0 ? (
          <div className="mt-4 space-y-2">
            {resolvedBranches.map((branch, index) => {
              const current = branch.id === currentBranchId, name = branchDisplayName(branch, labels)
              const nodeCount = nodeCountByBranch.get(branch.id) || (snapshot?.branch_id === branch.id ? snapshot.turn_count ?? snapshot.turns.length : 0)
              const origin = nodeById.get(branch.from_event || branch.from || '')
              const head = nodeById.get(branch.head)
              const terminal = head?.terminal === true || (current && snapshot?.current_turn?.terminal_outcome?.terminal === true)
              const empty = branch.id !== 'main' && Boolean(branch.from_event) && branch.head === branch.from_event
              return (
                <button
                  key={branch.id} type="button" aria-current={current ? 'true' : undefined} disabled={Boolean(switchingBranchId)} onClick={() => void switchBranch(branch)}
                  aria-label={current ? t('directorPanel.branches.currentNamed', { name }) : t('directorPanel.branches.switchTo', { name })}
                  className={cn(
                    'group relative flex w-full min-w-0 items-stretch gap-3 rounded-[var(--nova-radius)] border px-3 py-2.5 text-left outline-none transition-colors focus-visible:ring-2 focus-visible:ring-[var(--director-brass)]/45 disabled:cursor-wait',
                    current ? 'border-[color-mix(in_srgb,var(--director-brass)_45%,var(--nova-border))] bg-[color-mix(in_srgb,var(--director-brass)_8%,var(--nova-surface))]' : 'border-[var(--nova-border)] bg-[var(--nova-surface)] hover:bg-[var(--nova-hover)]',
                  )}
                >
                  <span aria-hidden="true" className="relative flex w-3 shrink-0 justify-center">
                    {index < resolvedBranches.length - 1 && <span className="absolute bottom-[-18px] top-3 w-px bg-[var(--nova-border)]" />}
                    <span className={cn('relative mt-1 h-2.5 w-2.5 rounded-full border-2', current ? 'border-[var(--director-brass)] bg-[var(--director-brass)]' : 'border-[var(--nova-text-faint)] bg-[var(--director-canvas)]')} />
                  </span>
                  <span className="min-w-0 flex-1">
                    <span className="flex min-w-0 items-center gap-2">
                      <span className="min-w-0 flex-1 truncate text-xs font-medium text-[var(--nova-text)]">{name}</span>
                      {switchingBranchId === branch.id && <Loader2 className="h-3.5 w-3.5 animate-spin text-[var(--nova-text-muted)]" />}
                      {current && <span className="shrink-0 text-[10px] font-medium text-[var(--director-brass)]">{t('directorPanel.branches.current')}</span>}
                    </span>
                    <span className="mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-[10px] leading-4 text-[var(--nova-text-faint)]">
                      <span>{t('directorPanel.branches.turnCount', { count: nodeCount })}</span>
                      {empty && <span>{t('directorPanel.branches.empty')}</span>}
                      {terminal && <span className="text-[var(--director-ember)]">{t('branchTimeline.terminalBadge')}</span>}
                    </span>
                    {origin && <span className="mt-0.5 block truncate text-[10px] leading-4 text-[var(--nova-text-faint)]">{t('directorPanel.branches.from', { title: origin.title })}</span>}
                  </span>
                </button>
              )
            })}
          </div>
        ) : (
          <div className="mt-4 flex min-h-40 flex-col items-center justify-center rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-4 text-center">
            <GitBranch className="h-5 w-5 text-[var(--nova-text-faint)]" />
            <p className="mt-2 text-xs font-medium text-[var(--nova-text-muted)]">{t('directorPanel.branches.none')}</p>
            <p className="mt-1 text-[10px] leading-4 text-[var(--nova-text-faint)]">{t('directorPanel.branches.noneHint')}</p>
          </div>
        )}
        {switchError && <div role="alert" className="mt-3 rounded-[var(--nova-radius)] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] p-2 text-xs text-[var(--nova-danger)]">{switchError}</div>}
      </div>
      <div className="shrink-0 border-t border-[var(--nova-border)] bg-[var(--director-canvas)] p-3">
        <Button variant="outline" className="w-full justify-between border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)] hover:bg-[var(--nova-hover)]" onClick={onOpenTimeline}>
          <span className="flex min-w-0 items-center gap-2"><MapIcon className="h-3.5 w-3.5" /><span className="truncate">{t('directorPanel.branches.openTimeline')}</span></span>
          <ArrowRight className="h-3.5 w-3.5" />
        </Button>
      </div>
    </section>
  )
}
