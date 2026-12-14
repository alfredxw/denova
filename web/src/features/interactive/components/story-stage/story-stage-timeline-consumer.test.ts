import type { TFunction } from 'i18next'
import { describe, expect, it, vi } from 'vitest'
import type { AgentTimelineItem, TimelineStreamEvent } from '@/lib/agent-ui'
import { emptyStoryStageRun } from '../../stores/interactive-store'
import { createStoryStageStreamConsumer, type LiveTurnIdentity } from './story-stage-timeline-consumer'

function frameStream(frames: TimelineStreamEvent[]) {
  return new ReadableStream<TimelineStreamEvent>({
    start(controller) {
      for (const frame of frames) controller.enqueue(frame)
      controller.close()
    },
  })
}

function createHarness() {
  let messages: AgentTimelineItem[] = []
  let run = emptyStoryStageRun()
  let currentKeys: { user: string; assistant: string } | null = null
  const bound: Record<string, string> = {}
  const liveTurn: LiveTurnIdentity = {
    beginStage: vi.fn(),
    belongsToStage: () => true,
    bindPersistedTurn: (turnId) => { if (currentKeys) bound[turnId] = currentKeys.assistant },
    currentAssistantRenderKey: () => currentKeys?.assistant || '',
    endRun: () => { currentKeys = null },
    ensureAssistantRenderKey: () => {
      currentKeys ??= { user: 'live-user-1', assistant: 'live-assistant-1' }
      return currentKeys.assistant
    },
    isCurrentTurnPersisted: (turnId) => Boolean(bound[turnId]),
    prepareTurn: (message, anchor, mode) => {
      currentKeys = { user: `live-user-${message}`, assistant: `live-assistant-${message}` }
      const item: AgentTimelineItem = { id: currentKeys.user, kind: 'user', text: message, metadata: { navigation_turn_id: anchor } }
      messages = mode === 'replace' ? [item] : [...messages, item]
    },
    renderKeyFor: (turnId, role) => role === 'assistant' ? bound[turnId] : undefined,
    resetTurn: () => { currentKeys = null; messages = [] },
  }
  const onTurnPersisted = vi.fn()
  const onRuntimeRecoveryRequired = vi.fn().mockResolvedValue(undefined)
  const setActivity = vi.fn()
  const consumer = createStoryStageStreamConsumer({
    liveTurn,
    liveTurnNavigationAnchorId: 'live:story:main',
    onRuntimeRecoveryRequired,
    onTurnPersisted,
    setActivity,
    setMessages: (update) => { messages = typeof update === 'function' ? update(messages) : update },
    setStageRuntime: (update) => { run = { ...run, runtime: typeof update === 'function' ? update(run.runtime) : update } },
    t: ((key: string) => key) as unknown as TFunction,
    updateStageRun: (update) => { run = typeof update === 'function' ? update(run) : { ...run, ...update } },
  })
  return { consumer, getMessages: () => messages, getRun: () => run, onTurnPersisted, setActivity }
}

describe('story-stage timeline stream consumer', () => {
  it('filters root <think> preamble, tracks persistence barrier, and distinguishes replay vs live turn commit', async () => {
    const h = createHarness()
    const turnEvent = {
      story_id: 's1', branch_id: 'main', turn_count: 1,
      turn: { id: 'turn-1', parent_id: null, branch_id: 'main', ts: '2026-01-01T00:00:00Z', user: 'Look', narrative: 'A lantern glows.' },
      state: {}, graph: { root_id: 'turn-1', nodes: {} }, branches: [], context_compaction: null,
    }
    const outcome = await h.consumer.consume(frameStream([
      { event: 'turn.event', seq: 1, data: { event: 'cycle_started', data: { command_id: 'c1', delivery: 'start_turn', message: 'Look', operation_id: 'op1', cycle: 1 } } },
      { event: 'item.delta', seq: 2, data: { id: 'seg-1', kind: 'assistant', text_delta: 'secret plan</think>A lantern glows.' } },
      { event: 'item.complete', seq: 3, data: { id: 'seg-1', kind: 'assistant' } },
      { event: 'turn.event', seq: 4, data: { event: 'interactive_turn_persisted', data: { ...turnEvent, replayed: true } } },
      { event: 'turn.event', seq: 5, data: { event: 'interactive_turn_persisted', data: turnEvent } },
      { event: 'turn.done', seq: 6, data: { reason: 'stop' } },
    ]), h.consumer.initialOutcome())

    expect(outcome.finishedNormally).toBe(true)
    expect(outcome.receivedPersistedTurn).toBe(true)
    expect(outcome.streamEventCursor).toBe('6')
    expect(h.getMessages().find((m) => m.kind === 'assistant')?.text).toBe('A lantern glows.')
    expect(h.onTurnPersisted).toHaveBeenNthCalledWith(1, expect.objectContaining({ replayed: true }), { replayed: true })
    expect(h.onTurnPersisted).toHaveBeenNthCalledWith(2, expect.objectContaining({ story_id: 's1' }), { replayed: false })
  })

  it('fails with persistenceMissing when a game cycle ends without interactive_turn_persisted', async () => {
    const h = createHarness()
    const outcome = await h.consumer.consume(frameStream([
      { event: 'turn.event', seq: 1, data: { event: 'cycle_started', data: { command_id: 'c1', delivery: 'start_turn', message: 'Look', operation_id: 'op1', cycle: 1 } } },
      { event: 'turn.done', seq: 2, data: { reason: 'stop' } },
    ]), h.consumer.initialOutcome())

    expect(outcome.streamFailed).toBe(true)
    expect(outcome.finishedNormally).toBe(false)
    expect(h.getMessages().some((m) => m.kind === 'error' && m.text === 'storyStage.activity.persistenceMissing')).toBe(true)
  })

  it('handles rehydrate_required by stopping the reader with server cursor', async () => {
    const h = createHarness()
    const outcome = await h.consumer.consume(frameStream([
      { event: 'turn.event', data: { event: 'rehydrate_required', data: { task_id: 'task-9', cursor: 42, settled: false } } },
    ]), h.consumer.initialOutcome())

    expect(outcome.displayRehydrate).toEqual({ taskId: 'task-9', cursor: 42, settled: false })
    expect(outcome.terminalEventReceived).toBe(false)
  })
})
