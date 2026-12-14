import { beforeEach, describe, expect, it } from 'vitest'
import { mergeInteractiveTurnPersistedSnapshot, useInteractiveStore } from './interactive-store'
import type { InteractiveTurnPersistedEvent, Snapshot, StorySummary, TurnEvent } from '../types'

const storySummary = (id: string, title: string, branches = 1): StorySummary => ({
  id, title, origin: '', protagonist: { mode: 'default' }, story_teller_id: 'classic', planning_template_id: 'default',
  choice_count: 5, reply_target_chars: 2000, opening: { mode: 'ai' }, created_at: '', updated_at: '', branches, events: 0, turn_count: 0,
})
const turn = (id: string, parent_id: string | null, user: string, narrative: string): TurnEvent => ({
  id, parent_id, branch_id: 'main', ts: `2026-06-28T00:00:0${id.length % 10}Z`, user, narrative,
})
const makeSnapshot = (turns: TurnEvent[]): Snapshot => {
  const last = turns.at(-1)
  return {
    story_id: 'story-1', branch_id: 'main', turns, current_turn: last, state: { scene: { location: '室内' } },
    graph: {
      nodes: turns.map((i) => ({ id: i.id, parent_id: typeof i.parent_id === 'string' ? i.parent_id : undefined, branch_id: i.branch_id, title: i.user, summary: i.narrative, ts: i.ts, current: true, head: i.id === last?.id })),
      branches: [{ id: 'main', head: last?.id || '', created_at: '', current: true }],
    },
  }
}
const persistedEvent = (t: TurnEvent): InteractiveTurnPersistedEvent => ({
  story_id: 'story-1', branch_id: 'main', turn_count: 2, turn: t,
  branch_plan: { markdown: 'Follow the light beyond the door.', updated_turn_id: t.id, updated_at: '2026-06-28T00:00:00Z' },
  state: { scene: { location: '门外' } },
  graph: {
    nodes: [{ id: t.id, parent_id: typeof t.parent_id === 'string' ? t.parent_id : undefined, branch_id: t.branch_id, title: t.user, summary: t.narrative, ts: t.ts, current: true, head: true }],
    branches: [{ id: 'main', head: t.id, created_at: '', current: true }],
  },
  branches: [{ id: 'main', head: t.id, created_at: '', current: true }],
  context_compaction: null,
})
const resetInMemory = () => useInteractiveStore.setState({ stories: [], branches: [], snapshot: null, currentStoryId: '', currentBranchId: 'main' })

describe('interactive-store', () => {
  beforeEach(() => {
    window.localStorage.clear()
    useInteractiveStore.setState({ stories: [], tellers: [], branches: [], snapshot: null, currentStoryId: '', currentBranchId: 'main', submode: 'story', storyStageRuns: {} })
  })

  it('resets branch state on story switch and remembers story/branch/submode selections', () => {
    const s = useInteractiveStore.getState()
    s.setStories([storySummary('st_1', '开端', 2)], 'st_1')
    s.setCurrentBranchId('br_1')
    s.setCurrentStoryId('st_2')
    expect(useInteractiveStore.getState()).toMatchObject({ currentStoryId: 'st_2', currentBranchId: 'main', snapshot: null })

    resetInMemory()
    useInteractiveStore.getState().setStories([storySummary('st_1', '开端', 2)], 'st_1')
    expect(useInteractiveStore.getState().currentBranchId).toBe('br_1')

    const pair = [storySummary('st_1', '故事线 1'), storySummary('st_2', '故事线 2')]
    useInteractiveStore.getState().setStories(pair)
    useInteractiveStore.getState().setCurrentStoryId('st_2')
    resetInMemory()
    useInteractiveStore.getState().setStories(pair)
    expect(useInteractiveStore.getState().currentStoryId).toBe('st_2')

    useInteractiveStore.getState().setCurrentStoryId('st_1')
    resetInMemory()
    useInteractiveStore.getState().setStories(pair, 'st_2')
    expect(useInteractiveStore.getState().currentStoryId).toBe('st_2')

    useInteractiveStore.getState().setSubmode('timeline')
    expect(useInteractiveStore.getState().submode).toBe('timeline')
    expect(window.localStorage.getItem('nova.interactive.submode.v1')).toBe('timeline')
  })

  it('syncs backend current branch into local branch memory', () => {
    useInteractiveStore.getState().setStories([storySummary('st_1', '开端', 2)], 'st_1')
    useInteractiveStore.getState().setBranches([
      { id: 'main', head: '', title: '主线', created_at: '', current: false },
      { id: 'br_2', head: '', title: '支线', created_at: '', current: true },
    ])
    resetInMemory()
    useInteractiveStore.getState().setStories([storySummary('st_1', '开端', 2)], 'st_1')
    expect(useInteractiveStore.getState().currentBranchId).toBe('br_2')
  })

  it('merges persisted turns for append, replace, and regeneration truncation', () => {
    const appended = mergeInteractiveTurnPersistedSnapshot(makeSnapshot([turn('turn-1', null, '醒来', '雾气很重。')]), persistedEvent(turn('turn-2', 'turn-1', '推门', '门外有灯。')))
    expect(appended.turns.map((i) => i.id)).toEqual(['turn-1', 'turn-2'])
    expect(appended.current_turn?.id).toBe('turn-2')
    expect(appended.state).toEqual({ scene: { location: '门外' } })
    expect(appended.branch_plan).toEqual({ markdown: 'Follow the light beyond the door.', updated_turn_id: 'turn-2', updated_at: '2026-06-28T00:00:00Z' })
    expect(appended.graph?.branches[0].head).toBe('turn-2')

    const replaced = mergeInteractiveTurnPersistedSnapshot(makeSnapshot([turn('turn-1', null, '醒来', '雾气很重。'), turn('turn-2', 'turn-1', '推门', '旧正文。')]), persistedEvent(turn('turn-2', 'turn-1', '推门', '新正文。')))
    expect(replaced.turns.map((i) => i.id)).toEqual(['turn-1', 'turn-2'])
    expect(replaced.turns[1].narrative).toBe('新正文。')

    const regenerated = mergeInteractiveTurnPersistedSnapshot(makeSnapshot([turn('turn-1', null, '醒来', '雾气很重。'), turn('turn-old', 'turn-1', '推门', '旧分支。'), turn('turn-tail', 'turn-old', '继续', '旧后续。')]), persistedEvent(turn('turn-new', 'turn-1', '重新推门', '新分支。')))
    expect(regenerated.turns.map((i) => i.id)).toEqual(['turn-1', 'turn-new'])
    expect(regenerated.current_turn?.id).toBe('turn-new')
  })

  it('applies persisted turns only to the active story/branch and syncs snapshot turn_count', () => {
    useInteractiveStore.setState({
      stories: [storySummary('story-1', '当前故事')], currentStoryId: 'story-1', currentBranchId: 'main',
      snapshot: makeSnapshot([turn('turn-1', null, '醒来', '雾气很重。')]),
      branches: [{ id: 'main', head: 'turn-1', created_at: '', current: true }],
    })
    const applied = useInteractiveStore.getState().applyTurnPersisted(persistedEvent(turn('turn-2', 'turn-1', '推门', '门外有灯。')))
    expect(applied?.turns.map((i) => i.id)).toEqual(['turn-1', 'turn-2'])
    expect(useInteractiveStore.getState().branches[0].head).toBe('turn-2')
    expect(useInteractiveStore.getState().stories[0].turn_count).toBe(2)

    expect(useInteractiveStore.getState().applyTurnPersisted({ ...persistedEvent(turn('other', null, '别处', '不应合并。')), branch_id: 'other-branch' })).toBeNull()
    expect(useInteractiveStore.getState().snapshot?.current_turn?.id).toBe('turn-2')

    useInteractiveStore.getState().setSnapshot({ ...makeSnapshot([turn('turn-1', null, '醒来', '雾气很重。')]), turn_count: 7 })
    expect(useInteractiveStore.getState().stories[0].turn_count).toBe(7)
  })
})
