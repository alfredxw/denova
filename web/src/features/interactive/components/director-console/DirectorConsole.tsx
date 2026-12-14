import { useEffect, useMemo, useState } from 'react'
import loadable from '@loadable/component'
import { Clapperboard, GitBranch, LayoutDashboard, SlidersHorizontal } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { LoadingState } from '@/components/common/LoadingState'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import type { LoreItem } from '@/lib/api-client/types'
import { gamePlanningTemplateName } from '../../game-planning'
import type { BranchSummary, GamePlanningTemplate, ImagePreset, InteractiveStoryUpdateInput, Snapshot, StorySummary, Teller, TurnPresentationPatch } from '../../types'
import type { StoryStateDisplayPreference } from '../story-state/display-preference'
import { BranchPreview } from './BranchPreview'
import { OverviewView } from './OverviewView'
import { readStoredDirectorConsoleTab, writeStoredDirectorConsoleTab, type DirectorConsoleTab } from './persistence'

const StoryTuningView = loadable(() => import('./StoryTuningView'), { resolveComponent: (m) => m.StoryTuningView })

export interface DirectorConsoleProps {
  projectId?: string
  storyId?: string
  story?: StorySummary
  loreItems?: LoreItem[]
  planningTemplates?: GamePlanningTemplate[]
  tellers?: Teller[]
  imagePresets?: ImagePreset[]
  onPlanningTemplateChange?: (templateId: string) => void | Promise<void>
  onStoryUpdate?: (input: InteractiveStoryUpdateInput) => void | Promise<void>
  onOpenPresets?: () => void
  branchId: string
  branches: BranchSummary[]
  snapshot: Snapshot | null
  branchPlanEditingDisabled?: boolean
  onPresentationChange?: (turnId: string, patch: TurnPresentationPatch) => Promise<void>
  onBranchPlanUpdate?: (markdown: string, baseRevision: string) => void | Promise<void>
  stateError?: string
  stateDisplayPreference: StoryStateDisplayPreference
  onStateDisplayPreferenceChange: (value: StoryStateDisplayPreference) => void
  onSwitchBranch: (branchId: string) => void | Promise<void>
  onOpenBranchTimeline: () => void
}

export function DirectorConsole({
  projectId, storyId, story, loreItems, planningTemplates = [], tellers = [], imagePresets = [],
  onPlanningTemplateChange, onStoryUpdate, onOpenPresets, branchId, branches, snapshot,
  branchPlanEditingDisabled = false, onPresentationChange, onBranchPlanUpdate, stateError,
  stateDisplayPreference, onStateDisplayPreferenceChange, onSwitchBranch, onOpenBranchTimeline,
}: DirectorConsoleProps) {
  const { t } = useTranslation()
  const [activeTab, setActiveTab] = useState<DirectorConsoleTab>(() => readStoredDirectorConsoleTab(storyId) || 'overview')
  useEffect(() => { setActiveTab(readStoredDirectorConsoleTab(storyId) || 'overview') }, [storyId])

  const branchesCount = useMemo(() => {
    const ids = new Set([...branches, ...(snapshot?.graph?.branches || [])].map((b) => b.id))
    if (branchId) ids.add(branchId)
    return ids.size
  }, [branchId, branches, snapshot?.graph?.branches])
  const turnCount = story?.turn_count ?? ((snapshot?.turns || []).length || (snapshot?.current_turn ? 1 : 0))
  const planningTemplate = planningTemplates.find((i) => i.id === story?.planning_template_id)

  const tabs: Array<{ id: DirectorConsoleTab; label: string; icon: React.ReactNode; count?: number }> = [
    { id: 'overview', label: t('directorPanel.consoleTab.overview'), icon: <LayoutDashboard className="director-console-tab__icon size-3.5" /> },
    { id: 'controls', label: t('directorPanel.consoleTab.controls'), icon: <SlidersHorizontal className="director-console-tab__icon size-3.5" /> },
    { id: 'routes', label: t('directorPanel.consoleTab.routes'), icon: <GitBranch className="director-console-tab__icon size-3.5" />, count: branchesCount },
  ]

  return (
    <aside className="director-console flex h-full min-h-0 flex-col border-l border-[var(--nova-border)] bg-[var(--director-canvas)] text-[var(--nova-text)]">
      <header className="shrink-0 border-b border-[var(--nova-border)] bg-[color-mix(in_srgb,var(--director-canvas)_92%,transparent)] px-4 py-3.5 lg:pr-12 backdrop-blur-xl">
        <div className="flex min-w-0 items-center gap-3">
          <div data-testid="director-panel-icon" className="relative flex size-9 shrink-0 items-center justify-center rounded-[11px] border border-[var(--nova-border)] bg-[var(--director-panel)] text-[var(--director-brass)]" aria-label={t('directorPanel.consoleTitle')}>
            <Clapperboard className="size-4" />
            <span className="absolute -right-0.5 -top-0.5 size-2 rounded-full border-2 border-[var(--director-canvas)] bg-[var(--director-live)]" />
          </div>
          <div className="min-w-0 flex-1">
            <h2 className="director-console__display truncate text-sm font-semibold leading-5 text-[var(--nova-text)]">{t('directorPanel.consoleTitle')}</h2>
            <p className="mt-0.5 truncate text-[10px] text-[var(--nova-text-muted)]">
              {planningTemplate ? gamePlanningTemplateName(planningTemplate, t) : t('directorPanel.noPlanningTemplate')}
            </p>
            <div className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[9px] text-[var(--nova-text-faint)]">
              <span className="truncate">{t('directorPanel.branch', { branch: branchId || 'main' })}</span>
              <span aria-hidden="true">/</span>
              <span className="shrink-0">{t('directorPanel.turnCount', { count: turnCount })}</span>
            </div>
          </div>
        </div>
      </header>

      <Tabs value={activeTab} onValueChange={(v) => { const tab = v as DirectorConsoleTab; setActiveTab(tab); writeStoredDirectorConsoleTab(storyId, tab) }} className="shrink-0 gap-0 border-b border-[var(--nova-border)] bg-[var(--director-canvas)]">
        <TabsList variant="line" aria-label={t('directorPanel.consoleTabs')} className="h-10 w-full gap-0 rounded-none px-2">
          {tabs.map((item) => (
            <TabsTrigger
              key={item.id} value={item.id} aria-label={item.label}
              className="h-full min-w-0 flex-1 gap-1 rounded-none px-1 text-xs font-medium text-[var(--nova-text-faint)] after:bottom-0 after:bg-[var(--director-brass)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text-muted)] data-[state=active]:bg-transparent data-[state=active]:text-[var(--nova-text)]"
            >
              {item.icon}
              <span className="director-console-tab__label min-w-0 truncate">{item.label}</span>
              {(item.count || 0) > 0 ? <span aria-hidden="true" className="director-console-tab__count shrink-0 font-mono text-[9px] text-[var(--nova-text-faint)]">{item.count}</span> : null}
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
            planningEnabled={story?.planning_mode === 'enabled'} branchPlanEditingDisabled={branchPlanEditingDisabled}
            onBranchPlanUpdate={onBranchPlanUpdate}
          />
        )}
      </div>
    </aside>
  )
}
