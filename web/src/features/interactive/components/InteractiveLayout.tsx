import { GameStories } from '@/features/platform/GameStories'
import { useGameStories } from '@/features/platform/game-story-context'
import { BUILTIN_GAME_ID } from '@/features/platform/api'
import loadable from '@loadable/component'
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { GripVertical, PanelRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { motion } from 'motion/react'
import { Panel } from 'react-resizable-panels'
import { toast } from '@/lib/toast'
import { readOptionalProjectFile, type LoreItem } from '@/lib/api'
import { Button } from '@/components/ui/button'
import { LoadingState } from '@/components/common/LoadingState'
import { MobilePaneHost } from '@/components/layout/mobile-pane-host'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, PanelMotionGroup } from '@/components/layout/panel-motion'
import { usePersistedPanelLayout } from '@/components/layout/use-persisted-panel-layout'
import { createStablePortalHost, StablePortalSlot } from '@/components/layout/stable-portal-slot'
import { novaEase, panelPresence } from '@/features/motion/motion-tokens'
import { useIsMobile } from '@/hooks/useIsMobile'
import type { InteractiveNavigationIntent } from '@/features/command-palette/types'
import {
  createInteractiveBranch, createInteractiveStory, deleteInteractiveBranch, deleteInteractiveStory,
  getGamePlanningTemplates, getInteractiveBranches, getInteractiveSnapshot, getInteractiveStories,
  getInteractiveTellers, selectInteractiveStory, switchInteractiveBranch, updateInteractiveBranchPlan,
  updateInteractiveStory, updateInteractiveTurnPresentation,
} from '../api'
import type { ImagePreset, InteractiveStoryUpdateInput, InteractiveTurnPersistedEvent, Snapshot, StorySummary, TurnPresentationPatch } from '../types'
import { branchPlanSnapshotAfterUpdate, INTERACTIVE_OPENING_PRESET_PATH, INTERACTIVE_OPENING_PRESET_UPDATED_EVENT, LEGACY_INTERACTIVE_OPENING_PRESET_PATH, parseBookOpeningPresets, uniqueStrings, type BookOpeningPreset, type StoryCreateInput } from '../story-helpers'
import { useInteractiveStore } from '../stores/interactive-store'
import { resolveNarrativeStyle } from '../narrative-style'
import { DirectorConsole } from './director-console/DirectorConsole'
import { StoryPicker } from './StoryPicker'
import { StoryStage } from './StoryStage'
import { CreateBranchDialog, type BranchCreationSource } from './branching/CreateBranchDialog'
import { readStoryStateDisplayPreference, writeStoryStateDisplayPreference, type StoryStateDisplayPreference } from './story-state/StoryStateLedger'

const BranchTimeline = loadable(() => import('./BranchTimeline'), { resolveComponent: (m) => m.BranchTimeline })
const isGlobalScene = (scene: string) => ['全局', 'global'].includes(scene.trim().toLowerCase())
const mergePreferred = (stories: StorySummary[], preferred?: StorySummary) =>
  !preferred ? stories : stories.some((s) => s.id === preferred.id) ? stories.map((s) => (s.id === preferred.id ? preferred : s)) : [preferred, ...stories]

export function InteractiveLayout({
  projectId = '', workspace, active = true, imagePresets = [], loreEmpty = false, loreItems = [],
  navigationIntent = null, onRequestLoreInit, onOpenPresets, rightPanelVisible = true, onToggleRightPanel,
}: {
  projectId?: string; workspace?: string; active?: boolean; imagePresets?: ImagePreset[]; loreEmpty?: boolean; loreItems?: LoreItem[]
  navigationIntent?: InteractiveNavigationIntent | null; onRequestLoreInit?: () => void; onOpenPresets?: () => void
  rightPanelVisible?: boolean; onToggleRightPanel?: () => void
}) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const stories = useInteractiveStore((s) => s.stories)
  const tellers = useInteractiveStore((s) => s.tellers)
  const planningTemplates = useInteractiveStore((s) => s.planningTemplates)
  const branches = useInteractiveStore((s) => s.branches)
  const snapshot = useInteractiveStore((s) => s.snapshot)
  const currentStoryId = useInteractiveStore((s) => s.currentStoryId)
  const currentBranchId = useInteractiveStore((s) => s.currentBranchId)
  const submode = useInteractiveStore((s) => s.submode)
  const currentStory = useMemo(() => stories.find((s) => s.id === currentStoryId), [currentStoryId, stories])
  const currentTeller = useMemo(() => resolveNarrativeStyle(tellers, currentStory?.story_teller_id), [currentStory?.story_teller_id, tellers])
  const styleSceneSuggestions = useMemo(() => uniqueStrings((currentTeller?.style_rules || []).map((r) => r.scene.trim()).filter((s) => s && !isGlobalScene(s))), [currentTeller])
  const currentBranchSnapshot = snapshot?.story_id === currentStoryId && snapshot.branch_id === currentBranchId ? snapshot : null

  const storyIndexSeqRef = useRef(0), snapshotSeqRef = useRef(0), selectionQueueRef = useRef(Promise.resolve())
  const lastStableSnapshotRef = useRef<Snapshot | null>(null), appliedNavNonceRef = useRef<number | null>(null)
  const [snapshotLoading, setSnapshotLoading] = useState(false), [snapshotLoadFailed, setSnapshotLoadFailed] = useState(false)
  const [storyIndexLoading, setStoryIndexLoading] = useState(true)
  const [loadedWorkspace, setLoadedWorkspace] = useState(workspace), [mobileSnapshotOpen, setMobileSnapshotOpen] = useState(false)
  const [stateDisplayPref, setStateDisplayPref] = useState(readStoryStateDisplayPreference)
  const [bookOpeningPresets, setBookOpeningPresets] = useState<BookOpeningPreset[]>([])
  const [branchCreationSource, setBranchCreationSource] = useState<BranchCreationSource | null>(null)
  const [createStoryNonce, setCreateStoryNonce] = useState(0), [selectBuiltinStoryNonce, setSelectBuiltinStoryNonce] = useState(0)

  if (currentBranchSnapshot) lastStableSnapshotRef.current = currentBranchSnapshot
  const fallbackSnapshot = lastStableSnapshotRef.current?.story_id === currentStoryId ? lastStableSnapshotRef.current : null
  const snapshotPending = !snapshotLoadFailed && Boolean(currentStoryId) && !currentBranchSnapshot && (snapshotLoading || !snapshot || snapshot.story_id !== currentStoryId || snapshot.branch_id !== currentBranchId)
  const displaySnapshot = currentBranchSnapshot ?? (snapshotPending ? fallbackSnapshot : null)
  const currentStageKey = `${workspace || 'current'}:${currentStoryId || 'none'}:${currentBranchId || displaySnapshot?.branch_id || 'main'}`
  // Narrow boolean selector prevents InteractiveLayout from re-rendering on streaming token deltas.
  const stageRunActive = useInteractiveStore((s) => {
    const run = s.storyStageRuns[currentStageKey]
    return Boolean(run && (run.streaming || run.runtime.phase !== 'idle'))
  })
  const branchPlanEditingDisabled = !currentBranchSnapshot || stageRunActive

  useEffect(() => setBranchCreationSource(null), [currentStoryId])

  const reloadStories = useCallback(async (preferredStory?: StorySummary) => {
    const seq = ++storyIndexSeqRef.current
    const index = await getInteractiveStories()
    if (seq === storyIndexSeqRef.current) useInteractiveStore.getState().setStories(mergePreferred(index.stories || [], preferredStory), preferredStory?.id || index.current_story_id)
  }, [])

  const reloadSnapshot = useCallback(async (branchOverride?: string, storyOverride?: string, options?: { silent?: boolean; includeBranches?: boolean }) => {
    const silent = options?.silent === true, seq = ++snapshotSeqRef.current, cur = useInteractiveStore.getState(), storyId = storyOverride || cur.currentStoryId
    if (!storyId) { if (!silent) { setSnapshotLoading(false); cur.setSnapshot(null) } return }
    if (!silent) { setSnapshotLoading(true); setSnapshotLoadFailed(false) }
    const branchId = branchOverride ?? (cur.snapshot?.story_id === storyId || cur.currentBranchId !== 'main' ? cur.currentBranchId : '')
    try {
      const [nextSnapshot, nextBranches] = await Promise.all([
        getInteractiveSnapshot(storyId, branchId).then((next) => { if (seq !== snapshotSeqRef.current) return; useInteractiveStore.getState().setSnapshot(next); if (!silent) setSnapshotLoading(false); return next }),
        options?.includeBranches !== false ? getInteractiveBranches(storyId) : Promise.resolve(null),
      ])
      if (seq === snapshotSeqRef.current && nextBranches) useInteractiveStore.getState().setBranches(nextBranches)
      return seq === snapshotSeqRef.current ? nextSnapshot : undefined
    } catch (error) {
      if (seq === snapshotSeqRef.current) { console.error('[interactive-layout] Failed to refresh interactive snapshot', error); if (!silent) setSnapshotLoadFailed(true) }
      if (!silent) throw error
    } finally { if (!silent && seq === snapshotSeqRef.current) setSnapshotLoading(false) }
  }, [])

  useEffect(() => {
    let cancelled = false
    storyIndexSeqRef.current += 1; snapshotSeqRef.current += 1
    if (workspace !== undefined) {
      useInteractiveStore.getState().resetWorkspaceState()
      if (!workspace) { setLoadedWorkspace(workspace); setStoryIndexLoading(false); return () => { cancelled = true } }
    }
    setStoryIndexLoading(true)
    void reloadStories().catch((error) => { if (!cancelled) console.error('[InteractiveLayout.tsx] failed to load the interactive workspace index', { workspace, error }) }).finally(() => { if (!cancelled) { setLoadedWorkspace(workspace); setStoryIndexLoading(false) } })
    void Promise.allSettled([getInteractiveTellers(), getGamePlanningTemplates()]).then(([styles, templates]) => {
      if (cancelled) return
      const s = useInteractiveStore.getState()
      if (styles.status === 'fulfilled') s.setTellers(styles.value); else console.error('[interactive-layout] Failed to load narrative styles', { workspace, error: styles.reason })
      if (templates.status === 'fulfilled') s.setPlanningTemplates(templates.value); else console.error('[interactive-layout] Failed to load planning templates', { workspace, error: templates.reason })
    })
    return () => { cancelled = true; storyIndexSeqRef.current += 1; snapshotSeqRef.current += 1 }
  }, [reloadStories, workspace])

  useEffect(() => {
    const loadOpening = async () => {
      if (!projectId) { setBookOpeningPresets([]); return }
      try {
        const data = await readOptionalProjectFile(projectId, INTERACTIVE_OPENING_PRESET_PATH) ?? await readOptionalProjectFile(projectId, LEGACY_INTERACTIVE_OPENING_PRESET_PATH)
        setBookOpeningPresets(data ? parseBookOpeningPresets(data.content || '') : [])
      } catch { setBookOpeningPresets([]) }
    }
    void loadOpening()
    const onUpdated = () => void loadOpening()
    window.addEventListener(INTERACTIVE_OPENING_PRESET_UPDATED_EVENT, onUpdated)
    return () => window.removeEventListener(INTERACTIVE_OPENING_PRESET_UPDATED_EVENT, onUpdated)
  }, [projectId])

  useEffect(() => { if (active && !storyIndexLoading && loadedWorkspace === workspace) void reloadSnapshot() }, [active, currentStoryId, loadedWorkspace, reloadSnapshot, storyIndexLoading, workspace])

  useEffect(() => {
    const { branch_id: branchID, story_id: storyID, current_turn } = snapshot || {}
    if (!active || !storyID || !branchID || current_turn?.state_status !== 'pending') return
    let cancelled = false, timer: number | null = null, attempts = 0
    const clear = () => { if (timer !== null) { window.clearTimeout(timer); timer = null } }
    const nextDelay = () => Math.min(4000, 1000 + attempts * 500)
    const schedule = () => {
      clear()
      if (!cancelled && document.visibilityState === 'visible') {
        timer = window.setTimeout(() => {
          timer = null
          attempts += 1
          void reloadSnapshot(branchID, storyID, { silent: true, includeBranches: false }).finally(schedule)
        }, nextDelay())
      }
    }
    const onVis = () => (document.visibilityState === 'visible' ? schedule() : clear())
    schedule(); document.addEventListener('visibilitychange', onVis)
    return () => { cancelled = true; clear(); document.removeEventListener('visibilitychange', onVis) }
  }, [active, reloadSnapshot, snapshot?.branch_id, snapshot?.current_turn?.id, snapshot?.current_turn?.state_status, snapshot?.story_id])

  useEffect(() => { if (!active || !isMobile || submode !== 'story') setMobileSnapshotOpen(false) }, [active, isMobile, submode])

  const commitStoryUpdate = useCallback(async (storyId: string, input: InteractiveStoryUpdateInput, opts?: { guardActive?: boolean; reloadSnapshot?: boolean; optimistic?: boolean }) => {
    const updated = await updateInteractiveStory(storyId, input), s = useInteractiveStore.getState()
    if (opts?.guardActive && s.currentStoryId !== storyId) return
    if (opts?.optimistic !== false) { s.setStories(mergePreferred(s.stories, updated), updated.id); await reloadStories(updated) } else await reloadStories()
    if (opts?.reloadSnapshot) await reloadSnapshot(undefined, storyId, { silent: true })
  }, [reloadSnapshot, reloadStories])

  const handleStorySelect = useCallback((storyId: string) => {
    setMobileSnapshotOpen(false)
    const s = useInteractiveStore.getState()
    if (!storyId || storyId === s.currentStoryId) return
    s.setCurrentStoryId(storyId)
    selectionQueueRef.current = selectionQueueRef.current.catch(() => undefined).then(() => selectInteractiveStory(storyId))
    void selectionQueueRef.current.catch((error) => console.error('[interactive-layout] Failed to persist the active story', { storyId, error }))
  }, [])

  const handleSwitchBranch = useCallback(async (branchId: string, storyOverride?: string) => {
    const s = useInteractiveStore.getState(), storyId = storyOverride || s.currentStoryId || s.snapshot?.story_id
    if (!storyId) return
    await switchInteractiveBranch(storyId, branchId); s.setCurrentBranchId(branchId); await reloadSnapshot(branchId, storyId)
  }, [reloadSnapshot])

  useEffect(() => {
    if (!navigationIntent || appliedNavNonceRef.current === navigationIntent.nonce || storyIndexLoading || loadedWorkspace !== workspace) return
    appliedNavNonceRef.current = navigationIntent.nonce; setMobileSnapshotOpen(false)
    const s = useInteractiveStore.getState()
    if (navigationIntent.createNew) { s.setSubmode('story'); setCreateStoryNonce((v) => v + 1); return }
    if (navigationIntent.submode) s.setSubmode(navigationIntent.submode)
    if (navigationIntent.storyId) { setSelectBuiltinStoryNonce((v) => v + 1); handleStorySelect(navigationIntent.storyId) }
    if (navigationIntent.branchId) {
      const targetStory = navigationIntent.storyId || s.currentStoryId
      if (targetStory) void handleSwitchBranch(navigationIntent.branchId, targetStory).catch((error) => console.error('[interactive-layout] Failed to switch branch from command palette', { storyId: targetStory, branchId: navigationIntent.branchId, error }))
    }
  }, [handleStorySelect, handleSwitchBranch, loadedWorkspace, navigationIntent, storyIndexLoading, workspace])

  const handleCreateStory = async (input: StoryCreateInput) => {
    const story = await createInteractiveStory(input), s = useInteractiveStore.getState()
    s.setCurrentStoryId(story.id); s.setStories(mergePreferred(s.stories, story), story.id); await reloadStories(story)
    return story
  }
  const handleDeleteStories = useCallback(async (storyIds: string[]) => {
    const ids = uniqueStrings(storyIds.filter(Boolean))
    if (!ids.length) return
    const results = await Promise.allSettled(ids.map((id) => deleteInteractiveStory(id)))
    await reloadStories()
    const failed = results.find((r): r is PromiseRejectedResult => r.status === 'rejected')
    if (failed) { console.error('[interactive-layout] Failed to delete stories', failed.reason); throw failed.reason instanceof Error ? failed.reason : new Error(String(failed.reason)) }
  }, [reloadStories])
  const handleStorySetupUpdate = async (input: StoryCreateInput) => {
    if (!currentStoryId) return
    const { custom_agent_id: _a, profile_id: _p, thinking_level: _t, initial_trait_rolls: _r, ...patch } = input
    await commitStoryUpdate(currentStoryId, patch, { optimistic: false, reloadSnapshot: true })
  }
  const handleBranchPlanUpdate = async (markdown: string, base_revision: string) => {
    const s = useInteractiveStore.getState(), storyId = s.currentStoryId, branchId = s.currentBranchId
    if (!storyId || !branchId) throw new Error(t('directorPanel.plan.missingContext'))
    const result = await updateInteractiveBranchPlan(storyId, branchId, { markdown, base_revision })
    const latest = useInteractiveStore.getState()
    const nextSnapshot = branchPlanSnapshotAfterUpdate({ currentStoryId: latest.currentStoryId, currentBranchId: latest.currentBranchId, snapshot: latest.snapshot, updatedStoryId: storyId, updatedBranchId: branchId, result })
    if (nextSnapshot) { snapshotSeqRef.current += 1; setSnapshotLoading(false); latest.setSnapshot(nextSnapshot) }
  }
  const handleTurnPersisted = useCallback((event: InteractiveTurnPersistedEvent) => {
    const s = useInteractiveStore.getState(), nextSnapshot = s.applyTurnPersisted(event) || undefined
    if (s.stories.find((i) => i.id === event.story_id)?.title_source === 'pending') {
      void reloadStories().catch((error) => console.error('[interactive-layout] Failed to refresh the generated story title', { storyId: event.story_id, error }))
    }
    return nextSnapshot
  }, [reloadStories])
  const handleCreateBranch = async (turnId: string, title: string, customAgentId?: string) => {
    const s = useInteractiveStore.getState(), storyId = s.currentStoryId
    if (!storyId) throw new Error(t('branchTimeline.createUnavailable'))
    const branch = await createInteractiveBranch(storyId, { parent_event_id: turnId, title, ...(customAgentId !== undefined ? { custom_agent_id: customAgentId } : {}) })
    s.setCurrentBranchId(branch.id); await reloadSnapshot(branch.id, storyId)
    toast.success(t('branchTimeline.createdAndSwitched', { name: branch.title || title }))
  }
  const handleDeleteBranch = async (branchId: string) => {
    if (!currentStoryId) return
    await deleteInteractiveBranch(currentStoryId, branchId)
    if (branchId === currentBranchId) useInteractiveStore.getState().setCurrentBranchId('main')
    await reloadSnapshot(branchId === currentBranchId ? 'main' : undefined); await reloadStories()
  }

  const updateDisplayPref = useCallback((value: StoryStateDisplayPreference) => { setStateDisplayPref(value); writeStoryStateDisplayPreference(value) }, [])
  const handleStoryStageDone = useCallback((options?: { silent?: boolean; includeBranches?: boolean }) => reloadSnapshot(undefined, undefined, options), [reloadSnapshot])
  const handleStoryRename = useCallback((id: string, title: string) => commitStoryUpdate(id, { title }), [commitStoryUpdate])
  const pickerProps = useMemo(() => ({
    stories, currentStoryId, onSelect: handleStorySelect, onCreate: () => undefined, onDeleteStories: handleDeleteStories, onRenameStory: handleStoryRename,
  }), [currentStoryId, handleDeleteStories, handleStoryRename, handleStorySelect, stories])

  if (storyIndexLoading || loadedWorkspace !== workspace) {
    return <LoadingState label={t('interactiveLayout.loading')} className="h-full min-h-0 bg-[var(--nova-bg)]" />
  }

  const showingTimeline = submode === 'timeline'

  return (
    <GameStories key={projectId || 'current'} projectId={projectId} active={active} createStoryNonce={createStoryNonce} selectBuiltinStoryNonce={selectBuiltinStoryNonce} builtinPicker={pickerProps}>
      <div className="flex h-full min-h-0 flex-col bg-[var(--nova-bg)] text-[var(--nova-text)]">
        <div data-testid="interactive-shell" className="flex min-h-0 flex-1 flex-col overflow-hidden bg-[var(--nova-bg)]">
          <div className="flex min-h-0 flex-1">
            <div className="flex min-w-0 flex-1 flex-col bg-[var(--nova-surface-2)]">
              {showingTimeline && (
                <motion.div key="timeline" variants={panelPresence} initial="initial" animate="animate" transition={{ duration: 0.2, ease: novaEase }} className="flex min-h-0 flex-1 flex-col">
                  <BranchTimeline
                    fallback={<LoadingState label={t('common.loading')} />} projectId={projectId} snapshot={displaySnapshot} branches={branches} currentBranchId={currentBranchId}
                    onSwitchBranch={handleSwitchBranch} onCreateBranch={handleCreateBranch} onDeleteBranch={handleDeleteBranch}
                    onBackToStory={() => useInteractiveStore.getState().setSubmode('story')} headerControls={<StoryPicker {...pickerProps} hideCreate />}
                  />
                </motion.div>
              )}
              <motion.div
                hidden={showingTimeline}
                initial={false}
                animate={{ opacity: showingTimeline ? 0 : 1 }}
                transition={{ duration: 0.18, ease: novaEase }}
                className={showingTimeline ? 'hidden' : 'flex min-h-0 flex-1 flex-col'}
              >
                <StoryWorkspace
                  rightPanelVisible={rightPanelVisible} onToggleRightPanel={onToggleRightPanel}
                  mobileConsoleOpen={mobileSnapshotOpen} onMobileConsoleOpenChange={setMobileSnapshotOpen}
                  story={(
                    <StoryStage
                      active={active && !showingTimeline} projectId={projectId} workspace={workspace} styleSceneSuggestions={styleSceneSuggestions}
                      stories={stories} story={currentStory} tellers={tellers} planningTemplates={planningTemplates} imagePresets={imagePresets}
                      storyId={currentStoryId} branchId={currentBranchId} snapshot={displaySnapshot} snapshotLoading={snapshotPending}
                      loreEmpty={loreEmpty} loreItems={loreItems} bookOpeningPresets={bookOpeningPresets}
                      directorPanelVisible={isMobile ? mobileSnapshotOpen : rightPanelVisible} stateDisplayPreference={stateDisplayPref}
                      onStorySelect={handleStorySelect} onStoryCreate={handleCreateStory} onStorySetupUpdate={handleStorySetupUpdate}
                      onStoryDelete={handleDeleteStories} onStoryRename={handleStoryRename} onRequestLoreInit={onRequestLoreInit}
                      onOpenDirectorConfig={() => { onOpenPresets?.(); setMobileSnapshotOpen(false) }}
                      onToggleDirectorPanel={isMobile ? () => setMobileSnapshotOpen((open) => !open) : onToggleRightPanel}
                      onRequestCreateBranch={setBranchCreationSource} onStateDisplayPreferenceChange={updateDisplayPref}
                      onTurnPersisted={handleTurnPersisted} onDone={handleStoryStageDone}
                    />
                  )}
                  console={(
                    <DirectorConsole
                      projectId={projectId} loreItems={loreItems} storyId={currentStoryId} story={currentStory}
                      planningTemplates={planningTemplates} tellers={tellers} imagePresets={imagePresets}
                      onPlanningTemplateChange={(planning_template_id) => currentStoryId ? commitStoryUpdate(currentStoryId, { planning_template_id }, { reloadSnapshot: true }) : undefined}
                      onStoryUpdate={(input) => currentStoryId ? commitStoryUpdate(currentStoryId, input, { guardActive: true, reloadSnapshot: Boolean(input.module_refs || input.state_schema_policy) }) : undefined}
                      onOpenPresets={onOpenPresets} branchId={currentBranchId || displaySnapshot?.branch_id || ''} branches={branches} snapshot={displaySnapshot}
                      branchPlanEditingDisabled={branchPlanEditingDisabled}
                      onPresentationChange={async (turnId, patch: TurnPresentationPatch) => {
                        if (!currentStoryId || !currentBranchId) throw new Error(t('storyStage.presentation.updateFailed'))
                        await updateInteractiveTurnPresentation(currentStoryId, turnId, { branch_id: currentBranchId, presentation: patch })
                        const cur = useInteractiveStore.getState()
                        if (cur.currentStoryId === currentStoryId && cur.currentBranchId === currentBranchId) await reloadSnapshot(currentBranchId, currentStoryId, { silent: true })
                      }}
                      onBranchPlanUpdate={handleBranchPlanUpdate} stateError={displaySnapshot?.current_turn?.state_error || ''}
                      stateDisplayPreference={stateDisplayPref} onStateDisplayPreferenceChange={updateDisplayPref}
                      onSwitchBranch={handleSwitchBranch} onOpenBranchTimeline={() => { setMobileSnapshotOpen(false); useInteractiveStore.getState().setSubmode('timeline') }}
                    />
                  )}
                />
              </motion.div>
            </div>
          </div>
        </div>
        <CreateBranchDialog projectId={projectId} source={branchCreationSource} onClose={() => setBranchCreationSource(null)} onCreate={(source, title, agentId) => handleCreateBranch(source.turnId, title, agentId)} />
      </div>
    </GameStories>
  )
}

function StoryWorkspace({ story, console: consoleContent, rightPanelVisible, onToggleRightPanel, mobileConsoleOpen, onMobileConsoleOpenChange }: {
  story: ReactNode; console: ReactNode; rightPanelVisible: boolean; onToggleRightPanel?: () => void
  mobileConsoleOpen: boolean; onMobileConsoleOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const gameStories = useGameStories()
  const selectedStory = gameStories?.picker.stories.find((s) => s.id === gameStories.picker.currentStoryId)
  const initialSetup = selectedStory?.title_source === 'pending' && selectedStory.turn_count === 0
  const externalSetup = Boolean(gameStories && (gameStories.creating || !gameStories.picker.currentStoryId || initialSetup) && gameStories.selectedGameId !== BUILTIN_GAME_ID)
  const panelOpen = rightPanelVisible && !externalSetup, drawerOpen = mobileConsoleOpen && !externalSetup
  const isMobile = useIsMobile()
  const [storyHost] = useState(() => createStablePortalHost('flex h-full min-h-0 flex-col'))
  const [consoleHost] = useState(() => createStablePortalHost('flex h-full min-h-0 flex-col'))
  const storySlot = <StablePortalSlot host={storyHost} fallback={story} className="h-full min-h-0 w-full min-w-0 flex-1" />
  const consoleSlot = <StablePortalSlot host={consoleHost} fallback={panelOpen || drawerOpen ? consoleContent : null} className="h-full min-h-0 w-full min-w-0 flex-1" />
  const panelLayout = usePersistedPanelLayout({ storageKey: 'nova-interactive-horizontal', panelIds: ['story-stage', 'snapshot'] })
  const toggleLabel = t(panelOpen ? 'storyStage.hideDirectorPanel' : 'storyStage.showDirectorPanel')

  return (
    <div className="relative flex h-full min-h-0 flex-1 flex-col">
      {!isMobile && !externalSetup && onToggleRightPanel && (
        <Button type="button" variant="ghost" size="icon-sm" className="nova-story-console-toggle absolute right-2 top-2 z-40" onClick={onToggleRightPanel} aria-label={toggleLabel} title={toggleLabel} aria-expanded={panelOpen}><PanelRight /></Button>
      )}
      {isMobile ? (
        <MobilePaneHost panes={[{ id: 'director-panel', title: t('directorPanel.title'), side: 'right', swipeToOpen: true, content: consoleSlot }]} closeLabel={t('common.close')} openPaneId={drawerOpen ? 'director-panel' : null} onOpenPaneChange={(id) => onMobileConsoleOpenChange(id === 'director-panel')} className="relative flex min-h-0 flex-1">{storySlot}</MobilePaneHost>
      ) : (
        <PanelMotionGroup id="nova-interactive-horizontal" defaultLayout={panelLayout.defaultLayout} onLayoutChanged={(layout) => { if (panelOpen) panelLayout.persistUserLayout(layout) }} orientation="horizontal" className="min-h-0 flex-1">
          <Panel id="story-stage" minSize="240px" className="min-w-0">{storySlot}</Panel>
          <CollapsiblePanelSeparator visible={panelOpen} aria-label={t('interactiveLayout.resizeDirectorPanel')} className="nova-resize-handle group -mx-1 flex w-3 cursor-col-resize items-center justify-center bg-transparent transition-colors" {...panelLayout.resizeHandleIntentProps}>
            <span className="flex h-9 w-2.5 items-center justify-center rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-faint)] shadow-[0_4px_14px_rgba(0,0,0,0.22)] transition-colors group-hover:border-[var(--nova-active)] group-data-[resize-handle-active]:border-[var(--nova-active)] group-data-[resize-handle-active]:text-[var(--nova-text)]"><GripVertical className="h-3.5 w-3.5" aria-hidden="true" /></span>
          </CollapsiblePanelSeparator>
          <CollapsibleResizablePanel id="snapshot" visible={panelOpen} side="right" defaultSize="320px" minSize="240px" maxSize="45%" className="min-w-[240px]">{consoleSlot}</CollapsibleResizablePanel>
        </PanelMotionGroup>
      )}
      {storyHost && createPortal(story, storyHost)}
      {consoleHost && createPortal(consoleContent, consoleHost)}
    </div>
  )
}
