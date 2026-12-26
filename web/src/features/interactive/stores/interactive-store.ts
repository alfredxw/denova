import { create } from 'zustand'
import type { AgentAskInteraction, AgentRuntimeActiveOutput, AgentRuntimeOpenTool, AgentRuntimeQueuedCommand } from '@/lib/api'
import type { AgentUIMessage } from '@/lib/agent-ui'
import type { BranchSummary, GamePlanningTemplate, InteractiveSubmode, InteractiveTurnPersistedEvent, Snapshot, StorySummary, Teller, TurnEvent } from '../types'

const STORY_KEY = 'nova.interactive.current_story.v1'
const BRANCH_KEY = 'nova.interactive.current_branch.v1'
const SUBMODE_KEY = 'nova.interactive.submode.v1'

export interface StoryStageRunState {
  streaming: boolean; activityContent: string; liveMessages: AgentUIMessage[]
  rewindTurnId?: string; retryMessage?: string; runtime: StoryStageRuntimeState
}

export interface StoryStageRuntimeState {
  /** Display SSE replay cursor; intentionally distinct from the durable runtime journal cursor. */
  streamEventCursor: string; cursor: number; phase: string
  recoveryPaused: boolean; recoveryAbortAvailable: boolean
  /** Exact durable pause checkpoint projected by the server. */
  pendingInterruptionId: string; operationId: string; cycle: number
  activeOutput?: AgentRuntimeActiveOutput; pendingAsk?: AgentAskInteraction
  queue: AgentRuntimeQueuedCommand[]; openTools: AgentRuntimeOpenTool[]
  connection: 'disconnected' | 'connecting' | 'connected'; abortPending: boolean
}

interface InteractiveStore {
  stories: StorySummary[]; tellers: Teller[]; planningTemplates: GamePlanningTemplate[]
  branches: BranchSummary[]; snapshot: Snapshot | null; storyStageRuns: Record<string, StoryStageRunState>
  currentStoryId: string; currentBranchId: string; submode: InteractiveSubmode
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

export const emptyStoryStageRun = (): StoryStageRunState => ({
  streaming: false, activityContent: '', liveMessages: [],
  runtime: {
    streamEventCursor: '', cursor: 0, phase: 'idle', recoveryPaused: false, recoveryAbortAvailable: false,
    pendingInterruptionId: '', operationId: '', cycle: 0, queue: [], openTools: [], connection: 'disconnected', abortPending: false,
  },
})

const getStorage = (key: string) => (typeof window === 'undefined' ? null : window.localStorage.getItem(key))
const setStorage = (key: string, value: string) => { if (typeof window !== 'undefined' && value) window.localStorage.setItem(key, value) }

function readBranches(): Record<string, string> {
  try {
    const parsed = JSON.parse(getStorage(BRANCH_KEY) || '')
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    return Object.fromEntries(Object.entries(parsed).filter(([k, v]) => typeof k === 'string' && typeof v === 'string' && k && v)) as Record<string, string>
  } catch { return {} }
}

const rememberBranch = (storyId: string, branchId: string) => { if (storyId && branchId) setStorage(BRANCH_KEY, JSON.stringify({ ...readBranches(), [storyId]: branchId })) }
function rememberedBranchFor(storyId: string, branches?: BranchSummary[]) {
  const id = storyId ? readBranches()[storyId] || '' : ''
  return !id || (branches?.length && !branches.some((b) => b.id === id)) ? '' : id
}

const withTurnCount = (stories: StorySummary[], storyId: string, count?: number) =>
  typeof count === 'number' && Number.isInteger(count) && count >= 0
    ? stories.map((s) => (s.id === storyId && s.turn_count !== count ? { ...s, turn_count: count } : s))
    : stories

function mergeTurn(turns: TurnEvent[], turn: TurnEvent): TurnEvent[] {
  const idx = turns.findIndex((i) => i.id === turn.id)
  if (idx >= 0) return turns.map((i, n) => (n === idx ? turn : i))
  const parent = typeof turn.parent_id === 'string' ? turn.parent_id.trim() : ''
  if (!parent) return [turn]
  const pIdx = turns.findIndex((i) => i.id === parent)
  return pIdx >= 0 ? [...turns.slice(0, pIdx + 1), turn] : [...turns, turn]
}

export function mergeInteractiveTurnPersistedSnapshot(current: Snapshot | null, event: InteractiveTurnPersistedEvent): Snapshot {
  const base: Snapshot = current?.story_id === event.story_id && current.branch_id === event.branch_id
    ? current : { story_id: event.story_id, branch_id: event.branch_id, turns: [], state: {} }
  return {
    ...base, story_id: event.story_id, branch_id: event.branch_id, turn_count: event.turn_count,
    turns: mergeTurn(base.turns || [], event.turn), current_turn: event.turn,
    branch_plan: event.branch_plan || base.branch_plan, state: event.state || base.state || {},
    graph: event.graph || base.graph,
    context_compaction: event.context_compaction === undefined ? base.context_compaction : event.context_compaction,
  }
}

export const useInteractiveStore = create<InteractiveStore>((set) => ({
  stories: [], tellers: [], planningTemplates: [], branches: [], snapshot: null, storyStageRuns: {},
  currentStoryId: '', currentBranchId: 'main',
  submode: getStorage(SUBMODE_KEY) === 'timeline' ? 'timeline' : 'story',
  setStories: (stories, currentStoryId) => set((state) => {
    const has = (id?: string | null) => (id && stories.some((s) => s.id === id) ? id : '')
    const storyId = has(currentStoryId) || has(getStorage(STORY_KEY)) || state.currentStoryId || stories[0]?.id || ''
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
      snapshot, currentBranchId: snapshot?.branch_id || state.currentBranchId,
      stories: snapshot ? withTurnCount(state.stories, snapshot.story_id, snapshot.turn_count) : state.stories,
    }
  }),
  applyTurnPersisted: (event) => {
    let applied: Snapshot | null = null
    set((state) => {
      if (!event?.story_id || !event.branch_id || !event.turn) return state
      if ((state.currentStoryId && state.currentStoryId !== event.story_id) || (state.currentBranchId && state.currentBranchId !== event.branch_id)) return state
      applied = mergeInteractiveTurnPersistedSnapshot(state.snapshot, event)
      setStorage(STORY_KEY, event.story_id)
      rememberBranch(event.story_id, event.branch_id)
      return {
        snapshot: applied, stories: withTurnCount(state.stories, event.story_id, event.turn_count),
        branches: event.branches?.length ? event.branches : state.branches,
        currentStoryId: event.story_id, currentBranchId: event.branch_id,
      }
    })
    return applied
  },
  setStoryStageRun: (stageKey, updater) => set((state) => {
    const existing = state.storyStageRuns[stageKey]
    const cur = existing || emptyStoryStageRun()
    if (typeof updater === 'function') {
      const next = updater(cur)
      if (existing && next === cur) return state
      return { storyStageRuns: { ...state.storyStageRuns, [stageKey]: next } }
    }
    const keys = Object.keys(updater) as (keyof StoryStageRunState)[]
    if (existing && keys.every((k) => Object.is(cur[k], updater[k]))) return state
    return { storyStageRuns: { ...state.storyStageRuns, [stageKey]: { ...cur, ...updater } } }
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
  setCurrentBranchId: (branchId) => set((state) => { rememberBranch(state.currentStoryId, branchId); return { currentBranchId: branchId } }),
  setSubmode: (submode) => { setStorage(SUBMODE_KEY, submode); set({ submode }) },
  resetWorkspaceState: () => set({ stories: [], tellers: [], planningTemplates: [], branches: [], snapshot: null, storyStageRuns: {}, currentStoryId: '', currentBranchId: 'main' }),
}))
