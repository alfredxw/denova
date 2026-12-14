import { GameStories } from '@/features/platform/GameStories'
import loadable from '@loadable/component'
import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { motion } from 'motion/react'
import { toast } from '@/lib/toast'
import { useShallow } from 'zustand/react/shallow'
import { readOptionalProjectFile, type LoreItem } from '@/lib/api'
import {
  createInteractiveBranch, createInteractiveStory, deleteInteractiveBranch, deleteInteractiveStory,
  getGamePlanningTemplates, getInteractiveBranches, getInteractiveSnapshot, getInteractiveStories,
  getInteractiveTellers, selectInteractiveStory, switchInteractiveBranch, updateInteractiveBranchPlan,
  updateInteractiveStory, updateInteractiveTurnPresentation,
} from '../api'
import type { ImagePreset, InteractiveStoryUpdateInput, InteractiveTurnPersistedEvent, Snapshot, StorySummary, TurnPresentationPatch } from '../types'
import { branchPlanSnapshotAfterUpdate } from '../branch-plan-snapshot'
import { useInteractiveStore } from '../stores/interactive-store'
import { DirectorConsole } from './director-console/DirectorConsole'
import { StoryPicker } from './StoryPicker'
import { StoryStage } from './StoryStage'
import { CreateBranchDialog } from './branching/CreateBranchDialog'
import type { BranchCreationSource } from './branching/model'
import { readStoryStateDisplayPreference, writeStoryStateDisplayPreference, type StoryStateDisplayPreference } from './story-state/display-preference'
import { novaEase, panelPresence } from '@/features/motion/motion-tokens'
import { useIsMobile } from '@/hooks/useIsMobile'
import { StoryWorkspace } from './StoryWorkspace'
import { INTERACTIVE_OPENING_PRESET_PATH, INTERACTIVE_OPENING_PRESET_UPDATED_EVENT, LEGACY_INTERACTIVE_OPENING_PRESET_PATH, parseBookOpeningPresets, type BookOpeningPreset, type StoryCreateInput } from '../opening'
import { resolveNarrativeStyle } from '../narrative-style'
import { LoadingState } from '@/components/common/LoadingState'
import type { InteractiveNavigationIntent } from '@/features/command-palette/types'

interface InteractiveLayoutProps {
  projectId?: string
  workspace?: string
  active?: boolean
  imagePresets?: ImagePreset[]
  loreEmpty?: boolean
  loreItems?: LoreItem[]
  navigationIntent?: InteractiveNavigationIntent | null
  onRequestLoreInit?: () => void
  onOpenPresets?: () => void
  rightPanelVisible?: boolean
  onToggleRightPanel?: () => void
}

const SNAPSHOT_POLL_INTERVAL_MS = 1000
const BranchTimeline = loadable(() => import('./BranchTimeline'), { resolveComponent: (m) => m.BranchTimeline })

export function InteractiveLayout({
  projectId = '', workspace, active = true, imagePresets = [], loreEmpty = false, loreItems = [],
  navigationIntent = null, onRequestLoreInit, onOpenPresets, rightPanelVisible = true, onToggleRightPanel,
}: InteractiveLayoutProps) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const {
    stories, tellers, planningTemplates, branches, snapshot, currentStoryId, currentBranchId, submode,
    setStories, setTellers, setPlanningTemplates, setBranches, setSnapshot, applyTurnPersisted,
    setCurrentStoryId, setCurrentBranchId, setSubmode, resetWorkspaceState,
  } = useInteractiveStore(useShallow((s) => ({
    stories: s.stories, tellers: s.tellers, planningTemplates: s.planningTemplates, branches: s.branches,
    snapshot: s.snapshot, currentStoryId: s.currentStoryId, currentBranchId: s.currentBranchId, submode: s.submode,
    setStories: s.setStories, setTellers: s.setTellers, setPlanningTemplates: s.setPlanningTemplates,
    setBranches: s.setBranches, setSnapshot: s.setSnapshot, applyTurnPersisted: s.applyTurnPersisted,
    setCurrentStoryId: s.setCurrentStoryId, setCurrentBranchId: s.setCurrentBranchId, setSubmode: s.setSubmode,
    resetWorkspaceState: s.resetWorkspaceState,
  })))

  const currentStory = stories.find((s) => s.id === currentStoryId)
  const currentTeller = resolveNarrativeStyle(tellers, currentStory?.story_teller_id)
  const styleSceneSuggestions = Array.from(new Set(
    (currentTeller?.style_rules || []).map((r) => r.scene.trim()).filter((scene) => scene && !isGlobalStyleSceneName(scene)),
  ))
  const currentBranchSnapshot = snapshot?.story_id === currentStoryId && snapshot.branch_id === currentBranchId ? snapshot : null

  const storyIndexSeqRef = useRef(0)
  const snapshotSeqRef = useRef(0)
  const storySelectionQueueRef = useRef<Promise<void>>(Promise.resolve())
  const lastStableSnapshotRef = useRef<Snapshot | null>(null)
  const appliedNavNonceRef = useRef<number | null>(null)

  const [snapshotLoading, setSnapshotLoading] = useState(false)
  const [snapshotLoadFailed, setSnapshotLoadFailed] = useState(false)
  const [storyIndexLoading, setStoryIndexLoading] = useState(true)
  const [resourcesLoading, setResourcesLoading] = useState(true)
  const [loadedWorkspace, setLoadedWorkspace] = useState(workspace)
  const [mobileSnapshotOpen, setMobileSnapshotOpen] = useState(false)
  const [storyStateDisplayPreference, setStoryStateDisplayPreference] = useState(readStoryStateDisplayPreference)
  const [bookOpeningPresets, setBookOpeningPresets] = useState<BookOpeningPreset[]>([])
  const [branchCreationSource, setBranchCreationSource] = useState<BranchCreationSource | null>(null)
  const [createStoryNonce, setCreateStoryNonce] = useState(0)
  const [selectBuiltinStoryNonce, setSelectBuiltinStoryNonce] = useState(0)

  if (currentBranchSnapshot) lastStableSnapshotRef.current = currentBranchSnapshot
  const fallbackSnapshot = lastStableSnapshotRef.current?.story_id === currentStoryId ? lastStableSnapshotRef.current : null
  const snapshotPending = !snapshotLoadFailed && Boolean(currentStoryId) && !currentBranchSnapshot
    && (snapshotLoading || !snapshot || snapshot.story_id !== currentStoryId || snapshot.branch_id !== currentBranchId)
  const displaySnapshot = currentBranchSnapshot ?? (snapshotPending ? fallbackSnapshot : null)
  const currentStageKey = `${workspace || 'current'}:${currentStoryId || 'none'}:${currentBranchId || displaySnapshot?.branch_id || 'main'}`
  const branchPlanRunActive = useInteractiveStore((s) => {
    const run = s.storyStageRuns[currentStageKey]
    return Boolean(run && (run.streaming || run.runtime.phase !== 'idle'))
  })
  const branchPlanEditingDisabled = !currentBranchSnapshot || branchPlanRunActive

  useEffect(() => { setBranchCreationSource(null) }, [currentStoryId])

  const reloadStories = useCallback(async (preferredStory?: StorySummary) => {
    const seq = ++storyIndexSeqRef.current
    const index = await getInteractiveStories()
    if (seq !== storyIndexSeqRef.current) return
    setStories(mergePreferredStory(index.stories || [], preferredStory), preferredStory?.id || index.current_story_id)
  }, [setStories])

  const reloadBookOpeningPreset = useCallback(async () => {
    if (!projectId) { setBookOpeningPresets([]); return }
    try {
      const data = await readOptionalProjectFile(projectId, INTERACTIVE_OPENING_PRESET_PATH)
        ?? await readOptionalProjectFile(projectId, LEGACY_INTERACTIVE_OPENING_PRESET_PATH)
      setBookOpeningPresets(data ? parseBookOpeningPresets(data.content || '') : [])
    } catch {
      setBookOpeningPresets([])
    }
  }, [projectId])

  const reloadSnapshot = useCallback(
    async (branchOverride?: string, storyOverride?: string, options?: { silent?: boolean; includeBranches?: boolean }) => {
      const silent = options?.silent === true
      const includeBranches = options?.includeBranches !== false
      const seq = ++snapshotSeqRef.current
      // Branch actions reload explicitly; restoring a branch must not trigger a second initial snapshot.
      const current = useInteractiveStore.getState()
      const storyId = storyOverride || current.currentStoryId
      if (!storyId) {
        if (!silent) { setSnapshotLoading(false); setSnapshot(null) }
        return
      }
      if (!silent) { setSnapshotLoading(true); setSnapshotLoadFailed(false) }
      const branchId = branchOverride ?? (current.snapshot?.story_id === storyId || current.currentBranchId !== 'main' ? current.currentBranchId : '')
      try {
        const [nextSnapshot, nextBranches] = await Promise.all([
          getInteractiveSnapshot(storyId, branchId).then((next) => {
            if (seq !== snapshotSeqRef.current) return
            setSnapshot(next)
            if (!silent) setSnapshotLoading(false)
            return next
          }),
          includeBranches ? getInteractiveBranches(storyId) : Promise.resolve(null),
        ])
        if (seq !== snapshotSeqRef.current) return
        if (nextBranches) setBranches(nextBranches)
        return nextSnapshot
      } catch (error) {
        if (seq === snapshotSeqRef.current) {
          console.error('[interactive-layout] Failed to refresh interactive snapshot', error)
          if (!silent) setSnapshotLoadFailed(true)
        }
        if (silent) return
        throw error
      } finally {
        if (!silent && seq === snapshotSeqRef.current) setSnapshotLoading(false)
      }
    },
    [setBranches, setSnapshot],
  )

  useEffect(() => {
    let cancelled = false
    storyIndexSeqRef.current += 1
    snapshotSeqRef.current += 1
    if (workspace !== undefined) {
      resetWorkspaceState()
      if (!workspace) {
        setLoadedWorkspace(workspace); setStoryIndexLoading(false); setResourcesLoading(false)
        return () => { cancelled = true }
      }
    }
    setStoryIndexLoading(true)
    setResourcesLoading(true)
    // Resolve the selected story immediately so its snapshot overlaps catalog reads.
    void reloadStories()
      .catch((error) => { if (!cancelled) console.error('[InteractiveLayout.tsx] failed to load the interactive workspace index', { workspace, error }) })
      .finally(() => { if (!cancelled) { setLoadedWorkspace(workspace); setStoryIndexLoading(false) } })
    void Promise.allSettled([getInteractiveTellers(), getGamePlanningTemplates()]).then(([styles, templates]) => {
      if (cancelled) return
      if (styles.status === 'fulfilled') setTellers(styles.value)
      else console.error('[interactive-layout] Failed to load narrative styles', { workspace, error: styles.reason })
      if (templates.status === 'fulfilled') setPlanningTemplates(templates.value)
      else console.error('[interactive-layout] Failed to load planning templates', { workspace, error: templates.reason })
      setResourcesLoading(false)
    })
    return () => { cancelled = true; storyIndexSeqRef.current += 1; snapshotSeqRef.current += 1 }
  }, [reloadStories, resetWorkspaceState, setPlanningTemplates, setTellers, workspace])

  useEffect(() => {
    void reloadBookOpeningPreset()
    const onUpdated = () => void reloadBookOpeningPreset()
    window.addEventListener(INTERACTIVE_OPENING_PRESET_UPDATED_EVENT, onUpdated)
    return () => window.removeEventListener(INTERACTIVE_OPENING_PRESET_UPDATED_EVENT, onUpdated)
  }, [reloadBookOpeningPreset])

  useEffect(() => {
    if (!active || storyIndexLoading || loadedWorkspace !== workspace) return
    void reloadSnapshot()
  }, [active, currentStoryId, loadedWorkspace, reloadSnapshot, storyIndexLoading, workspace])

  useEffect(() => {
    const branchID = snapshot?.branch_id
    const storyID = snapshot?.story_id
    if (!active || !storyID || !branchID || snapshot?.current_turn?.state_status !== 'pending') return
    let cancelled = false
    let timer: number | null = null
    const clearTimer = () => { if (timer !== null) { window.clearTimeout(timer); timer = null } }
    const schedule = () => {
      clearTimer()
      if (cancelled || document.visibilityState !== 'visible') return
      timer = window.setTimeout(() => {
        timer = null
        void reloadSnapshot(branchID, storyID, { silent: true, includeBranches: false }).finally(schedule)
      }, SNAPSHOT_POLL_INTERVAL_MS)
    }
    const onVisibility = () => { if (document.visibilityState === 'visible') schedule(); else clearTimer() }
    schedule()
    document.addEventListener('visibilitychange', onVisibility)
    return () => { cancelled = true; clearTimer(); document.removeEventListener('visibilitychange', onVisibility) }
  }, [active, reloadSnapshot, snapshot?.branch_id, snapshot?.current_turn?.id, snapshot?.current_turn?.state_status, snapshot?.story_id])

  useEffect(() => {
    if (!active || !isMobile || submode !== 'story') setMobileSnapshotOpen(false)
  }, [active, isMobile, submode])

  const commitStoryUpdate = async (
    storyId: string,
    input: InteractiveStoryUpdateInput,
    options?: { guardActive?: boolean; reloadSnapshot?: boolean; optimistic?: boolean },
  ) => {
    const updated = await updateInteractiveStory(storyId, input)
    if (options?.guardActive && useInteractiveStore.getState().currentStoryId !== storyId) return
    if (options?.optimistic !== false) {
      setStories(mergePreferredStory(useInteractiveStore.getState().stories, updated), updated.id)
      await reloadStories(updated)
    } else {
      await reloadStories()
    }
    if (options?.reloadSnapshot) await reloadSnapshot(undefined, storyId, { silent: true })
  }

  const handleCreateStory = async (input: StoryCreateInput) => {
    const story = await createInteractiveStory(input)
    setCurrentStoryId(story.id)
    setStories(mergePreferredStory(useInteractiveStore.getState().stories, story), story.id)
    await reloadStories(story)
    return story
  }

  const handleStorySelect = useCallback((storyId: string) => {
    setMobileSnapshotOpen(false)
    if (!storyId || storyId === useInteractiveStore.getState().currentStoryId) return
    setCurrentStoryId(storyId)
    const persisted = storySelectionQueueRef.current.catch(() => undefined).then(() => selectInteractiveStory(storyId))
    storySelectionQueueRef.current = persisted
    void persisted.catch((error) => console.error('[interactive-layout] Failed to persist the active story', { storyId, error }))
  }, [setCurrentStoryId])

  const handleDeleteStories = async (storyIds: string[]) => {
    const uniqueIds = Array.from(new Set(storyIds.filter(Boolean)))
    if (!uniqueIds.length) return
    console.info('[interactive-layout] Deleting stories', { count: uniqueIds.length, storyIds: uniqueIds })
    const results = await Promise.allSettled(uniqueIds.map((id) => deleteInteractiveStory(id)))
    await reloadStories()
    const failed = results.flatMap((r, i) => r.status === 'rejected' ? [{ storyId: uniqueIds[i], reason: r.reason }] : [])
    if (failed.length) {
      console.error('[interactive-layout] Failed to delete stories', { requested: uniqueIds.length, failed })
      throw failed[0].reason instanceof Error ? failed[0].reason : new Error(String(failed[0].reason))
    }
    console.info('[interactive-layout] Stories deleted', { count: uniqueIds.length })
  }

  const handleRenameStory = async (storyId: string, title: string) => {
    console.info('[interactive-layout] Renaming story', { storyId })
    await commitStoryUpdate(storyId, { title })
    console.info('[interactive-layout] Story renamed', { storyId })
  }

  const handleStorySetupUpdate = async (input: StoryCreateInput) => {
    if (!currentStoryId) return
    const {
      title, origin, protagonist, story_teller_id, planning_template_id, planning_mode, module_refs,
      reply_target_chars, choice_count, presentation_settings, image_settings, check_settings, opening, state_schema_policy,
    } = input
    await commitStoryUpdate(
      currentStoryId,
      { title, origin, protagonist, story_teller_id, planning_template_id, planning_mode, module_refs, reply_target_chars, choice_count, presentation_settings, image_settings, check_settings, opening, state_schema_policy },
      { optimistic: false, reloadSnapshot: true },
    )
  }

  const handlePlanningTemplateChange = async (templateId: string) => {
    if (!currentStoryId) return
    await commitStoryUpdate(currentStoryId, { planning_template_id: templateId }, { reloadSnapshot: true })
  }

  const handleStoryUpdate = async (input: InteractiveStoryUpdateInput) => {
    if (!currentStoryId) return
    await commitStoryUpdate(currentStoryId, input, { guardActive: true, reloadSnapshot: Boolean(input.module_refs || input.state_schema_policy) })
  }

  const handlePresentationChange = async (turnId: string, patch: TurnPresentationPatch) => {
    if (!currentStoryId || !currentBranchId) throw new Error(t('storyStage.presentation.updateFailed'))
    await updateInteractiveTurnPresentation(currentStoryId, turnId, { branch_id: currentBranchId, presentation: patch })
    const current = useInteractiveStore.getState()
    if (current.currentStoryId !== currentStoryId || current.currentBranchId !== currentBranchId) return
    await reloadSnapshot(currentBranchId, currentStoryId, { silent: true })
  }

  const handleBranchPlanUpdate = useCallback(async (markdown: string, baseRevision: string) => {
    const storyId = currentStoryId || useInteractiveStore.getState().currentStoryId
    const branchId = currentBranchId || useInteractiveStore.getState().currentBranchId
    if (!storyId || !branchId) throw new Error(t('directorPanel.plan.missingContext'))
    console.info('[interactive-layout] Updating branch plan', { storyId, branchId, baseRevision })
    const result = await updateInteractiveBranchPlan(storyId, branchId, { markdown, base_revision: baseRevision })
    const state = useInteractiveStore.getState()
    const nextSnapshot = branchPlanSnapshotAfterUpdate({
      currentStoryId: state.currentStoryId, currentBranchId: state.currentBranchId,
      snapshot: state.snapshot, updatedStoryId: storyId, updatedBranchId: branchId, result,
    })
    if (nextSnapshot) {
      snapshotSeqRef.current += 1
      setSnapshotLoading(false)
      setSnapshot(nextSnapshot)
    }
    console.info('[interactive-layout] Branch plan updated', { storyId, branchId, revision: result.branch_plan.revision })
  }, [currentBranchId, currentStoryId, setSnapshot, t])

  const handleStoryStateDisplayPreferenceChange = useCallback((value: StoryStateDisplayPreference) => {
    setStoryStateDisplayPreference(value)
    writeStoryStateDisplayPreference(value)
  }, [])

  const openBranchTimeline = useCallback(() => {
    setMobileSnapshotOpen(false)
    setSubmode('timeline')
  }, [setSubmode])

  const handleTurnPersisted = useCallback((event: InteractiveTurnPersistedEvent) => {
    const nextSnapshot = applyTurnPersisted(event) || undefined
    const persistedStory = useInteractiveStore.getState().stories.find((s) => s.id === event.story_id)
    if (persistedStory?.title_source === 'pending') {
      void reloadStories().catch((error) => console.error('[interactive-layout] Failed to refresh the generated story title', { storyId: event.story_id, error }))
    }
    return nextSnapshot
  }, [applyTurnPersisted, reloadStories])

  const handleStoryStageDone = useCallback((options?: { silent?: boolean }) => reloadSnapshot(undefined, undefined, options), [reloadSnapshot])

  const handleSwitchBranch = useCallback(async (branchId: string, storyOverride?: string) => {
    const storyId = storyOverride || currentStoryId || useInteractiveStore.getState().currentStoryId || snapshot?.story_id
    if (!storyId) return
    await switchInteractiveBranch(storyId, branchId)
    setCurrentBranchId(branchId)
    await reloadSnapshot(branchId, storyId)
  }, [currentStoryId, reloadSnapshot, setCurrentBranchId, snapshot?.story_id])

  useEffect(() => {
    if (!navigationIntent || appliedNavNonceRef.current === navigationIntent.nonce) return
    if (storyIndexLoading || loadedWorkspace !== workspace) return
    appliedNavNonceRef.current = navigationIntent.nonce
    setMobileSnapshotOpen(false)
    if (navigationIntent.createNew) {
      setSubmode('story')
      setCreateStoryNonce((v) => v + 1)
      return
    }
    if (navigationIntent.submode) setSubmode(navigationIntent.submode)
    const targetStoryId = navigationIntent.storyId
    if (targetStoryId) {
      setSelectBuiltinStoryNonce((v) => v + 1)
      handleStorySelect(targetStoryId)
    }
    if (navigationIntent.branchId) {
      const resolvedStoryId = targetStoryId || useInteractiveStore.getState().currentStoryId
      if (resolvedStoryId) {
        void handleSwitchBranch(navigationIntent.branchId, resolvedStoryId).catch((error) => {
          console.error('[interactive-layout] Failed to switch branch from command palette', { storyId: resolvedStoryId, branchId: navigationIntent.branchId, error })
        })
      }
    }
  }, [handleStorySelect, handleSwitchBranch, loadedWorkspace, navigationIntent, setSubmode, storyIndexLoading, workspace])

  const handleCreateBranch = async (turnId: string, title: string, customAgentId?: string) => {
    const storyId = currentStoryId || useInteractiveStore.getState().currentStoryId
    if (!storyId) throw new Error(t('branchTimeline.createUnavailable'))
    const branch = await createInteractiveBranch(storyId, {
      parent_event_id: turnId, title, ...(customAgentId !== undefined ? { custom_agent_id: customAgentId } : {}),
    })
    setCurrentBranchId(branch.id)
    await reloadSnapshot(branch.id, storyId)
    toast.success(t('branchTimeline.createdAndSwitched', { name: branch.title || title }))
  }

  const handleDeleteBranch = async (branchId: string) => {
    if (!currentStoryId) return
    await deleteInteractiveBranch(currentStoryId, branchId)
    if (branchId === currentBranchId) setCurrentBranchId('main')
    await reloadSnapshot(branchId === currentBranchId ? 'main' : undefined)
    await reloadStories()
  }

  // Workspace props change before the shared story store is reset by its effect.
  if (storyIndexLoading || resourcesLoading || loadedWorkspace !== workspace) {
    return <LoadingState label={t('interactiveLayout.loading')} className="h-full min-h-0 bg-[var(--nova-bg)]" />
  }

  const pickerProps = {
    stories, currentStoryId, onSelect: handleStorySelect, onCreate: () => undefined,
    onDeleteStories: handleDeleteStories, onRenameStory: handleRenameStory,
  }

  return (
    <GameStories key={projectId || 'current'} projectId={projectId} active={active} createStoryNonce={createStoryNonce} selectBuiltinStoryNonce={selectBuiltinStoryNonce} builtinPicker={pickerProps}>
      <div className="flex h-full min-h-0 flex-col bg-[var(--nova-bg)] text-[var(--nova-text)]">
        <div data-testid="interactive-shell" className="flex min-h-0 flex-1 flex-col overflow-hidden bg-[var(--nova-bg)]">
          <div className="flex min-h-0 flex-1">
            <div className="flex min-w-0 flex-1 flex-col bg-[var(--nova-surface-2)]">
              <motion.div key={submode} variants={panelPresence} initial="initial" animate="animate" transition={{ duration: 0.2, ease: novaEase }} className="flex min-h-0 flex-1 flex-col">
                {submode === 'timeline' ? (
                  <BranchTimeline
                    fallback={<LoadingState label={t('common.loading')} />}
                    projectId={projectId} snapshot={displaySnapshot} branches={branches} currentBranchId={currentBranchId}
                    onSwitchBranch={handleSwitchBranch} onCreateBranch={handleCreateBranch} onDeleteBranch={handleDeleteBranch}
                    fill variant="workspace" onBackToStory={() => setSubmode('story')}
                    headerControls={<StoryPicker {...pickerProps} hideCreate />}
                  />
                ) : (
                  <StoryWorkspace
                    rightPanelVisible={rightPanelVisible} onToggleRightPanel={onToggleRightPanel}
                    mobileConsoleOpen={mobileSnapshotOpen} onMobileConsoleOpenChange={setMobileSnapshotOpen}
                    story={(
                      <StoryStage
                        active={active} projectId={projectId} workspace={workspace} styleSceneSuggestions={styleSceneSuggestions}
                        stories={stories} story={currentStory} tellers={tellers} planningTemplates={planningTemplates} imagePresets={imagePresets}
                        storyId={currentStoryId} branchId={currentBranchId} snapshot={displaySnapshot} snapshotLoading={snapshotPending}
                        loreEmpty={loreEmpty} loreItems={loreItems} bookOpeningPresets={bookOpeningPresets}
                        directorPanelVisible={isMobile ? mobileSnapshotOpen : rightPanelVisible}
                        stateDisplayPreference={storyStateDisplayPreference}
                        onStorySelect={handleStorySelect} onStoryCreate={handleCreateStory} onStorySetupUpdate={handleStorySetupUpdate}
                        onStoryDelete={handleDeleteStories} onStoryRename={handleRenameStory} onRequestLoreInit={onRequestLoreInit}
                        onOpenDirectorConfig={() => { onOpenPresets?.(); setMobileSnapshotOpen(false) }}
                        onToggleDirectorPanel={isMobile ? () => setMobileSnapshotOpen((open) => !open) : onToggleRightPanel}
                        onRequestCreateBranch={setBranchCreationSource} onStateDisplayPreferenceChange={handleStoryStateDisplayPreferenceChange}
                        onTurnPersisted={handleTurnPersisted} onDone={handleStoryStageDone}
                      />
                    )}
                    console={(
                      <DirectorConsole
                        projectId={projectId} loreItems={loreItems} storyId={currentStoryId} story={currentStory}
                        planningTemplates={planningTemplates} tellers={tellers} imagePresets={imagePresets}
                        onPlanningTemplateChange={handlePlanningTemplateChange} onStoryUpdate={handleStoryUpdate} onOpenPresets={onOpenPresets}
                        branchId={currentBranchId || displaySnapshot?.branch_id || ''} branches={branches} snapshot={displaySnapshot}
                        branchPlanEditingDisabled={branchPlanEditingDisabled} onPresentationChange={handlePresentationChange}
                        onBranchPlanUpdate={handleBranchPlanUpdate} stateError={displaySnapshot?.current_turn?.state_error || ''}
                        stateDisplayPreference={storyStateDisplayPreference} onStateDisplayPreferenceChange={handleStoryStateDisplayPreferenceChange}
                        onSwitchBranch={handleSwitchBranch} onOpenBranchTimeline={openBranchTimeline}
                      />
                    )}
                  />
                )}
              </motion.div>
            </div>
          </div>
        </div>
        <CreateBranchDialog
          projectId={projectId} source={branchCreationSource}
          onClose={() => setBranchCreationSource(null)}
          onCreate={(source, title, customAgentId) => handleCreateBranch(source.turnId, title, customAgentId)}
        />
      </div>
    </GameStories>
  )
}

function isGlobalStyleSceneName(scene: string) {
  const normalized = scene.trim().toLowerCase()
  return normalized === '全局' || normalized === 'global'
}

function mergePreferredStory(stories: StorySummary[], preferredStory?: StorySummary) {
  if (!preferredStory) return stories
  const exists = stories.some((s) => s.id === preferredStory.id)
  return exists ? stories.map((s) => (s.id === preferredStory.id ? preferredStory : s)) : [preferredStory, ...stories]
}
