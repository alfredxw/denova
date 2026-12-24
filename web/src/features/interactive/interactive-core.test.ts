import type { TFunction } from 'i18next'
import { describe, expect, it, vi } from 'vitest'
import type { AgentTimelineItem, TimelineStreamEvent } from '@/lib/agent-ui'
import { boundStoryTurns, createStoryHistoryWindow, prependStoryHistoryPage, reconcileStoryHistoryWindow, STORY_HISTORY_CACHE_MAX_TURNS } from './components/story-stage/story-history-window'
import { createStoryStageStreamConsumer, type LiveTurnIdentity } from './components/story-stage/story-stage-timeline-consumer'
import { directNarrativeSlots, orderedImportPrompts, parseNarrativePreset } from './narrative-preset-import'
import { presetResourceVisibleInMode } from './preset-ownership'
import { emptyStoryStageRun } from './stores/interactive-store'
import { branchPlanSnapshotAfterUpdate, buildStoryStageCommandMenu, createInteractiveNarrativeFilter, sanitizeStoredNarrative, visibleStoryPresentation } from './story-helpers'
import type { Snapshot, TurnEvent, UpdateBranchPlanResult } from './types'

describe('story helpers & ownership', () => {
  it('patches branch plan snapshot only when story and branch still match', () => {
    const snap = { story_id: 'story-a', branch_id: 'main', context_revision: 3 } as Snapshot
    const result: UpdateBranchPlanResult = { branch_plan: { markdown: '## Direction\n\nCross.', revision: 'bpr-2' }, context_revision: 4 }
    expect(branchPlanSnapshotAfterUpdate({ currentStoryId: 'story-a', currentBranchId: 'main', snapshot: snap, updatedStoryId: 'story-a', updatedBranchId: 'main', result })).toMatchObject({ branch_plan: result.branch_plan, context_revision: 4 })
    expect(branchPlanSnapshotAfterUpdate({ currentStoryId: 'story-a', currentBranchId: 'alt', snapshot: snap, updatedStoryId: 'story-a', updatedBranchId: 'main', result })).toBeNull()
  })

  it('uses opening background only before a stage exists and respects preset ownership', () => {
    const opening = { item_id: 'room', asset_id: 'day', path: 'assets/day.png', name: 'Day' }
    const current = { ...opening, asset_id: 'night', path: 'assets/night.png', name: 'Night' }
    for (const background of [true, false]) {
      const settings = { background, characters: true, default_background: opening }
      expect(visibleStoryPresentation(undefined, settings).background).toEqual(opening)
      expect(visibleStoryPresentation({ background: current }, settings).background).toEqual(current)
      expect(visibleStoryPresentation({}, settings).background).toBeUndefined()
    }
    expect(presetResourceVisibleInMode('teller', 'writing')).toBe(true)
    expect(presetResourceVisibleInMode('image', 'game')).toBe(true)
    expect(presetResourceVisibleInMode('director', 'writing')).toBe(false)
    expect(presetResourceVisibleInMode('director', 'game')).toBe(true)
  })
})

describe('stream-parser', () => {
  const collect = (chunks: string[]) => {
    const f = createInteractiveNarrativeFilter()
    let shown = ''
    for (const chunk of chunks) { const { text, reset } = f.push(chunk); if (reset) shown = ''; shown += text }
    const { text, reset } = f.flush()
    return (reset ? '' : shown) + text
  }

  it('streams bare narrative, strips orphan or paired think blocks, and sanitizes stored narrative', () => {
    expect(collect(['火光照亮了', '墙上的新线索。'])).toBe('火光照亮了墙上的新线索。')
    expect(collect(['tags\n\nSince this is a new story.', 'Let me write:</think>\n\n意识像被冷水浇醒。', '\n陆沉猛地睁开眼。'])).toBe('意识像被冷水浇醒。\n陆沉猛地睁开眼。')
    expect(collect(['<think>让我想想</think>', '夜色降临。'])).toBe('夜色降临。')
    const f = createInteractiveNarrativeFilter()
    expect(f.push('thinking').reset).toBe(false)
    expect(f.push('</think>正文').reset).toBe(true)
    expect(sanitizeStoredNarrative('tags\nLet me write:</think>\n\n意识清醒。')).toBe('意识清醒。')
    expect(sanitizeStoredNarrative('内心独白</think>\n真正的正文。')).toBe('真正的正文。')
    expect(sanitizeStoredNarrative('门后传来风声。')).toBe('门后传来风声。')
  })
})

describe('narrative preset import', () => {
  it('disambiguates duplicate identifiers, preserves config activation, and rejects invalid order', () => {
    const preset = parseNarrativePreset(JSON.stringify({
      prompts: [
        { identifier: 'shared', name: 'Dialogue', content: 'Keep concise.' },
        { identifier: 'pacing', name: 'Pacing', content: 'Advance one scene.' },
        { identifier: 'shared', name: 'Humor', content: 'Use dry humor.' },
      ],
      prompt_order: [{ order: [{ identifier: 'pacing', enabled: false }, { identifier: 'shared', enabled: true }] }],
    }))
    const prompts = orderedImportPrompts(preset, 0)
    expect(prompts.map(({ name, enabled }) => ({ name, enabled }))).toEqual([{ name: 'Pacing', enabled: false }, { name: 'Dialogue', enabled: true }, { name: 'Humor', enabled: false }])
    expect(new Set(prompts.map((p) => p.identifier)).size).toBe(3)
    expect(directNarrativeSlots(prompts).map(({ name, enabled }) => ({ name, enabled }))).toEqual(prompts.map(({ name, enabled }) => ({ name, enabled })))

    const multi = parseNarrativePreset(JSON.stringify({
      prompts: ['shared', 'shared', 'shared-2', 'shared'].map((identifier, i) => ({ identifier, content: `C${i}` })),
      prompt_order: [{ order: [{ identifier: 'shared', enabled: true }, { identifier: 'shared-2', enabled: true }] }, { order: [{ identifier: 'shared', enabled: false }] }],
    }))
    expect(new Set(orderedImportPrompts(multi, 0).map((p) => p.identifier)).size).toBe(4)
    expect(orderedImportPrompts(multi, 1).map((p) => p.enabled)).toEqual([false, false, false, false])

    for (const order of [[{ identifier: 'shared', enabled: true }, { identifier: 'shared', enabled: false }], [{ identifier: 'shared-2', enabled: true }]]) {
      expect(() => parseNarrativePreset(JSON.stringify({ prompts: [{ identifier: 'shared', content: 'A' }, { identifier: 'shared', content: 'B' }], prompt_order: [{ order }] }))).toThrow('Narrative preset import failed: invalidOrder')
    }
  })
})

describe('story history window & command menu', () => {
  const mkTurn = (i: number, narrative = `剧情-${i}`): TurnEvent => ({ id: `turn-${i}`, parent_id: i > 0 ? `turn-${i - 1}` : null, branch_id: 'main', ts: '2026-07-25T00:00:00Z', user: `行动-${i}`, narrative })
  const mkSnap = (turns: TurnEvent[]): Snapshot => ({ story_id: 'story-1', branch_id: 'main', turns, state: {} })

  it('bounds continuous turns, prepended pages, and byte budgets', () => {
    const init = createStoryHistoryWindow('stage', mkSnap(Array.from({ length: 100 }, (_, i) => mkTurn(i))))
    const next = reconcileStoryHistoryWindow(init, 'stage', mkSnap(Array.from({ length: STORY_HISTORY_CACHE_MAX_TURNS + 25 }, (_, i) => mkTurn(i))))
    expect(next.turns).toHaveLength(STORY_HISTORY_CACHE_MAX_TURNS)
    expect([next.turns[0].id, next.turns.at(-1)?.id, next.followLatest, next.hasMore]).toEqual(['turn-25', `turn-${STORY_HISTORY_CACHE_MAX_TURNS + 24}`, true, true])

    const full = createStoryHistoryWindow('stage', mkSnap(Array.from({ length: STORY_HISTORY_CACHE_MAX_TURNS }, (_, i) => mkTurn(i + 100))))
    const older = prependStoryHistoryPage(full, 'stage', { story_id: 'story-1', branch_id: 'main', turns: Array.from({ length: 100 }, (_, i) => mkTurn(i)), before_cursor: 'before', has_more: true })
    expect([older.followLatest, older.turns.length, older.turns[0].id, older.turns.at(-1)?.id]).toEqual([false, STORY_HISTORY_CACHE_MAX_TURNS, 'turn-0', `turn-${STORY_HISTORY_CACHE_MAX_TURNS - 1}`])

    const bounded = boundStoryTurns([mkTurn(1, '界'.repeat(40)), mkTurn(2, '界'.repeat(40))], 'latest', { maxTurns: 10, maxBytes: 400 })
    expect(bounded.turns.map((t) => t.id)).toEqual(['turn-2'])
    expect(bounded.approximateBytes).toBeLessThanOrEqual(400)
  })

  it('ranks command menu matches and preserves built-in ordering', () => {
    const labels = { compactDescription: 'Compact context', compactHint: 'Run immediately' }
    const skills = [{ name: 'google-slides' }, { name: 'check-ideas' }, { name: 'lark-slides' }, { name: 'other-ideas' }, { name: 'Ideate' }, { name: 'interface-design' }, { name: 'index', description: 'ide only in desc' }]
    expect(buildStoryStageCommandMenu('IDE', skills, labels).commands.map((c) => c.name)).toEqual(['Ideate', 'interface-design', 'check-ideas', 'other-ideas', 'lark-slides', 'google-slides'])
    expect(buildStoryStageCommandMenu('core', [{ name: 'code-review' }], labels).commands.map((c) => c.name)).toEqual(['code-review'])
    expect(buildStoryStageCommandMenu('covi', [{ name: 'code-review' }], labels).commands).toEqual([])
    const builtIn = buildStoryStageCommandMenu('act', [{ name: 'react' }, { name: 'action' }, { name: 'compact' }, { name: 'action' }], labels)
    expect(builtIn.commands.map((c) => c.name)).toEqual(['compact', 'action', 'react'])
    expect(buildStoryStageCommandMenu(null, skills, labels)).toEqual({ commands: [], builtInItems: [], skillItems: [] })
  })
})

describe('story-stage timeline stream consumer', () => {
  const frameStream = (frames: TimelineStreamEvent[]) => new ReadableStream<TimelineStreamEvent>({ start(c) { for (const f of frames) c.enqueue(f); c.close() } })
  function createHarness() {
    let messages: AgentTimelineItem[] = [], run = emptyStoryStageRun(), keys: { user: string; assistant: string } | null = null
    const bound: Record<string, string> = {}, onTurnPersisted = vi.fn()
    const liveTurn: LiveTurnIdentity = {
      beginStage: vi.fn(), belongsToStage: () => true, bindPersistedTurn: (id) => { if (keys) bound[id] = keys.assistant },
      currentAssistantRenderKey: () => keys?.assistant || '', endRun: () => { keys = null },
      ensureAssistantRenderKey: () => (keys ??= { user: 'live-u-1', assistant: 'live-a-1' }).assistant,
      isCurrentTurnPersisted: (id) => Boolean(bound[id]),
      prepareTurn: (msg, anchor, mode) => { keys = { user: `u-${msg}`, assistant: `a-${msg}` }; const it: AgentTimelineItem = { id: keys.user, kind: 'user', text: msg, metadata: { navigation_turn_id: anchor } }; messages = mode === 'replace' ? [it] : [...messages, it] },
      renderKeyFor: (id, role) => (role === 'assistant' ? bound[id] : undefined),
      resetTurn: () => { keys = null; messages = [] },
    }
    const consumer = createStoryStageStreamConsumer({
      liveTurn, liveTurnNavigationAnchorId: 'live:story:main', onRuntimeRecoveryRequired: vi.fn().mockResolvedValue(undefined), onTurnPersisted, setActivity: vi.fn(),
      setMessages: (u) => { messages = typeof u === 'function' ? u(messages) : u },
      setStageRuntime: (u) => { run = { ...run, runtime: typeof u === 'function' ? u(run.runtime) : u } },
      t: ((key: string) => key) as unknown as TFunction,
      updateStageRun: (u) => { run = typeof u === 'function' ? u(run) : { ...run, ...u } },
    })
    return { consumer, getMessages: () => messages, onTurnPersisted }
  }

  it('filters think preamble, enforces persistence barrier, and handles rehydrate_required', async () => {
    const h = createHarness()
    const turnEvent = { story_id: 's1', branch_id: 'main', turn_count: 1, turn: { id: 'turn-1', parent_id: null, branch_id: 'main', ts: '2026-01-01T00:00:00Z', user: 'Look', narrative: 'A lantern glows.' }, state: {}, graph: { root_id: 'turn-1', nodes: {} }, branches: [], context_compaction: null }
    const ok = await h.consumer.consume(frameStream([
      { event: 'turn.event', seq: 1, data: { event: 'cycle_started', data: { command_id: 'c1', delivery: 'start_turn', message: 'Look', operation_id: 'op1', cycle: 1 } } },
      { event: 'item.delta', seq: 2, data: { id: 'seg-1', kind: 'assistant', text_delta: 'secret plan</think>A lantern glows.' } },
      { event: 'item.complete', seq: 3, data: { id: 'seg-1', kind: 'assistant' } },
      { event: 'turn.event', seq: 4, data: { event: 'interactive_turn_persisted', data: { ...turnEvent, replayed: true } } },
      { event: 'turn.event', seq: 5, data: { event: 'interactive_turn_persisted', data: turnEvent } },
      { event: 'turn.done', seq: 6, data: { reason: 'stop' } },
    ]), h.consumer.initialOutcome())
    expect(ok).toMatchObject({ finishedNormally: true, receivedPersistedTurn: true, streamEventCursor: '6' })
    expect(h.getMessages().find((m) => m.kind === 'assistant')?.text).toBe('A lantern glows.')
    expect(h.onTurnPersisted).toHaveBeenNthCalledWith(1, expect.objectContaining({ replayed: true }), { replayed: true })
    expect(h.onTurnPersisted).toHaveBeenNthCalledWith(2, expect.objectContaining({ story_id: 's1' }), { replayed: false })

    const h2 = createHarness()
    const fail = await h2.consumer.consume(frameStream([
      { event: 'turn.event', seq: 1, data: { event: 'cycle_started', data: { command_id: 'c1', delivery: 'start_turn', message: 'Look', operation_id: 'op1', cycle: 1 } } },
      { event: 'turn.done', seq: 2, data: { reason: 'stop' } },
    ]), h2.consumer.initialOutcome())
    expect(fail).toMatchObject({ streamFailed: true, finishedNormally: false })
    expect(h2.getMessages().some((m) => m.kind === 'error' && m.text === 'storyStage.activity.persistenceMissing')).toBe(true)

    const h3 = createHarness()
    const rehydrate = await h3.consumer.consume(frameStream([{ event: 'turn.event', data: { event: 'rehydrate_required', data: { task_id: 'task-9', cursor: 42, settled: false } } }]), h3.consumer.initialOutcome())
    expect(rehydrate.displayRehydrate).toEqual({ taskId: 'task-9', cursor: 42, settled: false })
  })
})
