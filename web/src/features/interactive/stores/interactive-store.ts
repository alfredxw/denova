import { create } from 'zustand'
import type { AgentAskInteraction, AgentRuntimeActiveOutput, AgentRuntimeOpenTool, AgentRuntimeQueuedCommand } from '@/lib/api'
import type { AgentUIMessage } from '@/lib/agent-ui'
import type { BranchSummary, GamePlanningTemplate, InteractiveSubmode, InteractiveTurnPersistedEvent, Snapshot, StorySummary, Teller, TurnEvent } from '../types'

const STORY_KEY = 'nova.interactive.current_story.v1'
const BRANCH_KEY = 'nova.interactive.current_branch.v1'
const SUBMODE_KEY = 'nova.interactive.submode.v1'

export interface StoryStageRunState {
  streaming: boolean
  activityContent: string
  liveMessages: AgentUIMessage[]
  rewindTurnId?: string
  retryMessage?: string
  runtime: StoryStageRuntimeState
}

export interface StoryStageRuntimeState {
  /** Display SSE replay cursor; intentionally distinct from the durable runtime journal cursor. */
  streamEventCursor: string
  cursor: number
  phase: string
  recoveryPaused: boolean
  recoveryAbortAvailable: boolean
  /** Exact durable pause checkpoint projected by the server. */
  pendingInterruptionId: string
  operationId: string
  cycle: number
  activeOutput?: AgentRuntimeActiveOutput
  pendingAsk?: AgentAskInteraction
  queue: AgentRuntimeQueuedCommand[]
  openTools: AgentRuntimeOpenTool[]
  connection: 'disconnected' | 'connecting' | 'connected'
  abortPending: boolean
}

interface InteractiveStore {
  stories: StorySummary[]
  tellers: Teller[]
  planningTemplates: GamePlanningTemplate[]
  branches: BranchSummary[]
  snapshot: Snapshot | null
  storyStageRuns: Record<string, StoryStageRunState>
  currentStoryId: string
  currentBranchId: string
  submode: InteractiveSubmode
  setStories: (stories: StorySummary[], currentStoryId?: string) => void
  setTellers: (tellers: Teller[]) => void
  setPlanningTemplates: (templates: GamePlanningTemplate[]) => void
  setBranches: (branches: BranchSummary[]) => void
  setSnapshot: (snapshot: Snapshot | null) => void
  applyTurnPersisted: (event: InteractiveTurnPersistedEvent) => Snapshot | null
  setStoryStageRun: (stageKey: string, updater: Partial<StoryStageRunState> | ((current: StoryStageRunState) => StoryStageRunState)) => void
  clearStoryStageRun: (stageKey: string) => void
  setCurrentStoryId: (storyId: string) => void
  setCurrentBranchId: (branchId: string) => void
  setSubmode: (mode: InteractiveSubmode) => void
  resetWorkspaceState: () => void
}

export function emptyStoryStageRun(): StoryStageRunState {
  return {
    streaming: false,
    activityContent: '',
    liveMessages: [],
    runtime: {
      streamEventCursor: '',
      cursor: 0,
      phase: 'idle',
      recoveryPaused: false,
      recoveryAbortAvailable: false,
      pendingInterruptionId: '',
      operationId: '',
      cycle: 0,
      queue: [],
      openTools: [],
      connection: 'disconnected',
      abortPending: false,
    },
  }
}

const getStorage = (key: string) => (typeof window === 'undefined' ? null : window.localStorage.getItem(key))
const setStorage = (key: string, value: string) => {
  if (typeof window !== 'undefined' && value) window.localStorage.setItem(key, value)
}

function readRememberedBranches(): Record<string, string> {
  try {
    const parsed = JSON.parse(getStorage(BRANCH_KEY) || '')
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    return Object.fromEntries(
      Object.entries(parsed).filter(([k, v]) => typeof k === 'string' && typeof v === 'string' && k && v),
    ) as Record<string, string>
  } catch {
    return {}
  }
}

function rememberBranch(storyId: string, branchId: string) {
  if (!storyId || !branchId) return
  setStorage(BRANCH_KEY, JSON.stringify({ ...readRememberedBranches(), [storyId]: branchId }))
}

function rememberedBranchFor(storyId: string, branches?: BranchSummary[]) {
  const branchId = storyId ? readRememberedBranches()[storyId] || '' : ''
  if (!branchId) return ''
  return branches?.length && !branches.some((branch) => branch.id === branchId) ? '' : branchId
}

function readRememberedSubmode(): InteractiveSubmode {
  const value = getStorage(SUBMODE_KEY)
  return value === 'story' || value === 'timeline' ? value : 'story'
}

export const useInteractiveStore = create<InteractiveStore>((set) => ({
  stories: [],
  tellers: [],
  planningTemplates: [],
  branches: [],
  snapshot: null,
  storyStageRuns: {},
  currentStoryId: '',
  currentBranchId: 'main',
  submode: readRememberedSubmode(),
  setStories: (stories, currentStoryId) => set((state) => {
    const indexed = currentStoryId && stories.some((s) => s.id === currentStoryId) ? currentStoryId : ''
    const stored = getStorage(STORY_KEY) || ''
    const remembered = stored && stories.some((s) => s.id === stored) ? stored : ''
    const storyId = indexed || remembered || state.currentStoryId || stories[0]?.id || ''
    const branchId = storyId ? rememberedBranchFor(storyId) || (storyId === state.currentStoryId ? state.currentBranchId : 'main') : 'main'
    setStorage(STORY_KEY, storyId)
    return { stories, currentStoryId: storyId, currentBranchId: branchId || 'main' }
  }),
  setTellers: (tellers) => set({ tellers }),
  setPlanningTemplates: (planningTemplates) => set({ planningTemplates }),
  setBranches: (branches) => set((state) => {
    const branchId = rememberedBranchFor(state.currentStoryId, branches)
      || branches.find((b) => b.current)?.id
      || (branches.some((b) => b.id === state.currentBranchId) ? state.currentBranchId : 'main')
    rememberBranch(state.currentStoryId, branchId)
    return { branches, currentBranchId: branchId }
  }),
  setSnapshot: (snapshot) => set((state) => {
    if (snapshot) rememberBranch(snapshot.story_id, snapshot.branch_id)
    return {
      snapshot,
      stories: snapshot ? storiesWithTurnCount(state.stories, snapshot.story_id, snapshot.turn_count) : state.stories,
      currentBranchId: snapshot?.branch_id || state.currentBranchId,
    }
  }),
  applyTurnPersisted: (event) => {
    let appliedSnapshot: Snapshot | null = null
    set((state) => {
      if (!event?.story_id || !event.branch_id || !event.turn) return state
      if ((state.currentStoryId && state.currentStoryId !== event.story_id) ||
        (state.currentBranchId && state.currentBranchId !== event.branch_id)) return state
      appliedSnapshot = mergeInteractiveTurnPersistedSnapshot(state.snapshot, event)
      setStorage(STORY_KEY, event.story_id)
      rememberBranch(event.story_id, event.branch_id)
      return {
        snapshot: appliedSnapshot,
        stories: storiesWithTurnCount(state.stories, event.story_id, event.turn_count),
        branches: event.branches?.length ? event.branches : state.branches,
        currentStoryId: event.story_id,
        currentBranchId: event.branch_id,
      }
    })
    return appliedSnapshot
  },
  setStoryStageRun: (stageKey, updater) => set((state) => {
    const current = state.storyStageRuns[stageKey] || emptyStoryStageRun()
    const next = typeof updater === 'function' ? updater(current) : { ...current, ...updater }
    return { storyStageRuns: { ...state.storyStageRuns, [stageKey]: next } }
  }),
  clearStoryStageRun: (stageKey) => set((state) => {
    if (!state.storyStageRuns[stageKey]) return state
    const { [stageKey]: _, ...storyStageRuns } = state.storyStageRuns
    return { storyStageRuns }
  }),
  setCurrentStoryId: (storyId) => set(() => {
    setStorage(STORY_KEY, storyId)
    return { currentStoryId: storyId, currentBranchId: rememberedBranchFor(storyId) || 'main', snapshot: null, branches: [] }
  }),
  setCurrentBranchId: (branchId) => set((state) => {
    rememberBranch(state.currentStoryId, branchId)
    return { currentBranchId: branchId }
  }),
  setSubmode: (submode) => {
    setStorage(SUBMODE_KEY, submode)
    set({ submode })
  },
  resetWorkspaceState: () => set({
    stories: [], tellers: [], planningTemplates: [], branches: [],
    snapshot: null, storyStageRuns: {}, currentStoryId: '', currentBranchId: 'main',
  }),
}))

export function mergeInteractiveTurnPersistedSnapshot(current: Snapshot | null, event: InteractiveTurnPersistedEvent): Snapshot {
  const base: Snapshot = current && current.story_id === event.story_id && current.branch_id === event.branch_id
    ? current
    : { story_id: event.story_id, branch_id: event.branch_id, turns: [], state: {} }
  return {
    ...base,
    story_id: event.story_id,
    branch_id: event.branch_id,
    turn_count: event.turn_count,
    turns: mergePersistedTurn(base.turns || [], event.turn),
    current_turn: event.turn,
    branch_plan: event.branch_plan || base.branch_plan,
    state: event.state || base.state || {},
    graph: event.graph || base.graph,
    context_compaction: event.context_compaction === undefined ? base.context_compaction : event.context_compaction,
  }
}

function storiesWithTurnCount(stories: StorySummary[], storyId: string, turnCount?: number): StorySummary[] {
  if (typeof turnCount !== 'number' || !Number.isInteger(turnCount) || turnCount < 0) return stories
  return stories.map((story) => (story.id === storyId && story.turn_count !== turnCount ? { ...story, turn_count: turnCount } : story))
}

function mergePersistedTurn(currentTurns: TurnEvent[], turn: TurnEvent): TurnEvent[] {
  const existingIndex = currentTurns.findIndex((item) => item.id === turn.id)
  if (existingIndex >= 0) return currentTurns.map((item, i) => (i === existingIndex ? turn : item))
  const parentID = typeof turn.parent_id === 'string' ? turn.parent_id.trim() : ''
  if (!parentID) return [turn]
  const parentIndex = currentTurns.findIndex((item) => item.id === parentID)
  return parentIndex >= 0 ? [...currentTurns.slice(0, parentIndex + 1), turn] : [...currentTurns, turn]
}
