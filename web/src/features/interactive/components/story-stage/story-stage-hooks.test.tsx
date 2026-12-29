import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { speechPlayer } from '@/features/speech/player'
import { agentViewToRenderMessage, buildAgentMessageViews } from '@/lib/agent-message-view'
import type { AgentUIMessage, TimelineStreamEvent } from '@/lib/agent-ui'
import type { InteractiveImage } from '@/lib/api'
import { emptyStoryStageRun, useInteractiveStore } from '../../stores/interactive-store'
import type { InteractiveTurnPersistedEvent, Snapshot, StorySummary, TurnEvent } from '../../types'
import { useStorySpeech } from '../../use-story-speech'
import { useStagePreferences } from './use-stage-preferences'
import { useStoryStageMessages } from './use-story-stage-messages'
import { useStoryStageRuntime } from './use-story-stage-runtime'

const settingsMock = vi.hoisted(() => ({ fetchSettings: vi.fn(), fetchProjectSettings: vi.fn(), subscribeSettingsTarget: vi.fn(() => vi.fn()) }))
const interactiveApiMock = vi.hoisted(() => ({
  getActiveInteractiveChat: vi.fn(),
  sendInteractiveMessage: vi.fn(),
  generateInteractiveImage: vi.fn(),
}))
const toastMock = vi.hoisted(() => ({ error: vi.fn(), warning: vi.fn() }))
vi.mock('@/features/settings/api', () => ({ fetchSettings: settingsMock.fetchSettings, fetchProjectSettings: settingsMock.fetchProjectSettings }))
vi.mock('@/features/settings/query', async (orig) => ({ ...await orig<typeof import('@/features/settings/query')>(), subscribeSettingsTarget: settingsMock.subscribeSettingsTarget }))
vi.mock('@/features/speech/hooks', () => ({ useSpeechSettings: () => ({ settings: { endpoint: 'http://localhost/speech', model: 'm', voice: 'v', api_key: '' } }) }))
vi.mock('@/lib/toast', () => ({ toast: toastMock }))
vi.mock('../../api', async (orig) => ({
  ...await orig<typeof import('../../api')>(),
  getActiveInteractiveChat: interactiveApiMock.getActiveInteractiveChat,
  sendInteractiveMessage: interactiveApiMock.sendInteractiveMessage,
  generateInteractiveImage: interactiveApiMock.generateInteractiveImage,
}))

describe('useStagePreferences', () => {
  beforeEach(() => vi.resetAllMocks())

  it('switches between project and global settings/subscriptions', async () => {
    settingsMock.fetchProjectSettings.mockResolvedValue({ effective: { interactive_stage_line_height: 2, interactive_stage_scrim_opacity: 0.6, interactive_stage_text_outline: true, interactive_stage_theme: 'dark', interactive_stage_text_max_width: 1000, interactive_stage_character_layout: 'sides' } })
    settingsMock.fetchSettings.mockResolvedValue({ effective: { interactive_stage_line_height: 1.5, interactive_stage_scrim_opacity: 0.4, interactive_stage_text_max_width: 800, interactive_stage_character_layout: 'left' } })
    const unsubProj = vi.fn(), unsubGlobal = vi.fn()
    settingsMock.subscribeSettingsTarget.mockReturnValueOnce(unsubProj).mockReturnValueOnce(unsubGlobal)

    const { result, rerender, unmount } = renderHook(({ projectId }) => useStagePreferences(projectId), { initialProps: { projectId: 'project-1' } })
    await waitFor(() => expect(result.current).toEqual({ theme: 'dark', lineHeight: 2, scrimOpacity: 0.6, textOutline: true, textMaxWidth: 1000, characterLayout: 'sides', characterSize: 0.7 }))
    expect(settingsMock.subscribeSettingsTarget).toHaveBeenNthCalledWith(1, { kind: 'project', projectId: 'project-1' }, expect.any(Function))

    rerender({ projectId: '' })
    await waitFor(() => expect(result.current).toEqual({ theme: undefined, lineHeight: 1.5, scrimOpacity: 0.4, textOutline: false, textMaxWidth: 800, characterLayout: 'left', characterSize: 0.7 }))
    expect(unsubProj).toHaveBeenCalledTimes(1)
    expect(settingsMock.subscribeSettingsTarget).toHaveBeenNthCalledWith(2, { kind: 'global' }, expect.any(Function))
    unmount()
    expect(unsubGlobal).toHaveBeenCalledTimes(1)
  })
})

describe('useStoryStageMessages', () => {
  const base = { liveMessages: [] as AgentUIMessage[], streaming: false, stageKey: 'story-1:main', liveTurnNavigationAnchorId: 'live', optimisticInteractiveImages: {}, belongsToStage: () => true, renderKeyFor: () => undefined }

  it('settles historical tool results, preserves compaction identity, and projects timestamps', () => {
    const r1 = renderHook(() => useStoryStageMessages({
      ...base,
      snapshot: { story_id: 'story-1', branch_id: 'main', state: {}, turns: [{ id: 't1', parent_id: null, branch_id: 'main', ts: '2026-09-20T02:00:00Z', user: 'Wait', narrative: 'Guard leaves.', display_events: [{ id: 'c1', role: 'tool_call', name: 'prepare_interactive_turn', status: 'running' }, { id: 'c1', role: 'tool_result', name: 'prepare_interactive_turn', status: 'success', content: 'Unnoticed.' }, { role: 'narrative' }] }] },
    })).result
    expect(buildAgentMessageViews(r1.current.agentMessages).filter((v) => v.kind === 'tool')).toMatchObject([{ status: 'success', streaming: false, output: 'Unnoticed.' }])

    const liveMessages: AgentUIMessage[] = [
      { id: 'p-1', kind: 'context_compaction', status: 'success', data: { status: 'completed', runtime_managed: true } },
      { id: 'p-2', kind: 'context_compaction', status: 'success', data: { status: 'completed', runtime_managed: true } },
    ]
    const r2 = renderHook(() => useStoryStageMessages({ ...base, streaming: true, liveMessages, snapshot: { story_id: 'story-1', branch_id: 'main', state: {}, turns: [], pending_display_events: [{ id: 'p-1', role: 'context_compaction', status: 'success', runtime_managed: true }] } })).result
    expect(r2.current.agentMessages.map((m) => m.id)).toEqual(['p-1', 'p-2'])

    const ts = '2026-09-05T11:52:00Z'
    const r3 = renderHook(() => useStoryStageMessages({ ...base, snapshot: { story_id: 'story-1', branch_id: 'main', state: {}, turns: [{ id: 't1', parent_id: null, branch_id: 'main', ts, user: 'Open', narrative: 'Light shines.' }] } })).result
    expect(buildAgentMessageViews(r3.current.agentMessages).map((v) => agentViewToRenderMessage(v))).toMatchObject([{ role: 'user', created_at: ts }, { role: 'assistant', created_at: ts }])
  })

  it('ignores orphaned persisted running image statuses, normalizes legacy error fields, and reflects live generating state', () => {
    const mediaPres = { call: 'interactive_media' as const, result: 'interactive_media' as const }
    const snapshot: Snapshot = {
      story_id: 'story-1',
      branch_id: 'main',
      state: {},
      turns: [
        {
          id: 't1', parent_id: null, branch_id: 'main', ts: '2026-09-20T02:00:00Z', user: 'Look', narrative: 'Fog rises.',
          display_events: [{ id: 'legacy-run', role: 'tool_call', name: 'generate_interactive_image', status: 'running', tool_presentation: mediaPres }],
        },
        {
          id: 't2', parent_id: 't1', branch_id: 'main', ts: '2026-09-20T02:01:00Z', user: 'Step', narrative: 'A lantern glows.',
          display_events: [{ id: 'legacy-err', role: 'tool_call', name: 'generate_interactive_image', status: 'error', result: JSON.stringify({ schema: 'interactive_image_error.v1', error: 'Quota exceeded' }), tool_presentation: mediaPres }],
        },
      ],
    }

    const { result, rerender } = renderHook(
      ({ generatingId, errors }: { generatingId?: string | null; errors?: Record<string, { schema: string; message?: string }> }) =>
        useStoryStageMessages({ ...base, snapshot, generatingInteractiveImageTurnId: generatingId, interactiveImageErrors: errors }),
      { initialProps: { generatingId: null as string | null, errors: undefined as Record<string, { schema: string; message?: string }> | undefined } },
    )
    const imgMsgs = result.current.agentMessages.filter((m) => m.kind === 'interactive_image')
    expect(imgMsgs).toHaveLength(1)
    expect(imgMsgs[0].id).toContain('t2')
    expect(imgMsgs[0].data?.interactive_image_error).toMatchObject({ message: 'Quota exceeded' })
    expect(imgMsgs[0].status).toBe('error')

    rerender({ generatingId: 't1', errors: undefined })
    const liveImgMsgs = result.current.agentMessages.filter((m) => m.kind === 'interactive_image')
    expect(liveImgMsgs.find((m) => m.id.includes('t1'))).toMatchObject({ status: 'running', data: { interactive_image_status: 'running' } })

    rerender({ generatingId: null, errors: { t1: { schema: 'interactive_image_error.v1', message: 'Network timeout' } } })
    const errImgMsgs = result.current.agentMessages.filter((m) => m.kind === 'interactive_image')
    expect(errImgMsgs.find((m) => m.id.includes('t1'))).toMatchObject({ status: 'error', data: { interactive_image_error: { message: 'Network timeout' } } })
  })
})

describe('useStoryStageRuntime decoupled interactive image lifecycle', () => {
  const stageKey = 'story-img:main'
  const EMPTY_RUN = emptyStoryStageRun()
  const t = ((key: string) => key) as unknown as Parameters<typeof useStoryStageRuntime>[0]['t']

  beforeEach(() => {
    vi.clearAllMocks()
    useInteractiveStore.setState({ storyStageRuns: {} })
    interactiveApiMock.getActiveInteractiveChat.mockResolvedValue({ active: false, phase: 'idle', cursor: 1 })
  })

  function createLiveTurnMock() {
    return {
      prepareTurn: vi.fn(),
      ensureAssistantRenderKey: () => 'live-assistant',
      currentAssistantRenderKey: () => '',
      bindPersistedTurn: vi.fn(),
      isCurrentTurnPersisted: () => false,
      resetTurn: vi.fn(),
      beginStage: vi.fn(),
      endRun: vi.fn(),
      belongsToStage: () => true,
      renderKeyFor: () => undefined,
    }
  }

  function terminalTurnStream(turn: TurnEvent, turnCount = 1): ReadableStream<TimelineStreamEvent> {
    const persisted: InteractiveTurnPersistedEvent = {
      story_id: 'story-img', branch_id: 'main', turn_count: turnCount, turn,
      state: {}, graph: { nodes: [], branches: [] }, branches: [], context_compaction: null,
    }
    return new ReadableStream<TimelineStreamEvent>({
      start(controller) {
        controller.enqueue({ event: 'turn.event', data: { event: 'interactive_turn_persisted', data: persisted as unknown as Record<string, unknown> } })
        controller.enqueue({ event: 'turn.done', data: { reason: 'stop' } })
        controller.close()
      },
    })
  }

  it('releases streaming immediately before auto-image completes, passes AbortSignal, and supports cancellation without error', async () => {
    const turn: TurnEvent = { id: 't1', parent_id: null, branch_id: 'main', ts: '2026-12-29T00:00:00Z', user: 'Go', narrative: 'A starry pier.' }
    const persistedSnapshot: Snapshot = { story_id: 'story-img', branch_id: 'main', state: {}, turns: [turn], turn_count: 1 }
    let capturedSignal: AbortSignal | undefined
    let rejectImage!: (err: unknown) => void
    interactiveApiMock.sendInteractiveMessage.mockResolvedValue(terminalTurnStream(turn, 1))
    interactiveApiMock.generateInteractiveImage.mockImplementation((_storyId, _body, opts?: { signal?: AbortSignal }) => {
      capturedSignal = opts?.signal
      return new Promise((_resolve, reject) => {
        rejectImage = reject
        opts?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
      })
    })

    const liveTurn = createLiveTurnMock()
    const { result } = renderHook(() => {
      const stageRun = useInteractiveStore((s) => s.storyStageRuns[stageKey] || EMPTY_RUN)
      const rt = useStoryStageRuntime({
        storyId: 'story-img', branchId: 'main', stageKey, input: 'Go', styleScenes: [],
        streaming: stageRun.streaming, branchTerminal: false, blocked: false,
        autoImageEnabled: true, autoImageIntervalTurns: 1, stageRun, snapshot: persistedSnapshot,
        liveTurnNavigationAnchorId: 'live:story-img:main', t, liveTurn,
        onSubmissionAccepted: vi.fn(), onTurnPersisted: () => persistedSnapshot, onDone: vi.fn().mockResolvedValue(persistedSnapshot),
      })
      return { rt, stageRun }
    })

    await act(async () => { await result.current.rt.send({ message: 'Go' }) })

    // Narrative streaming is already unlocked while auto-image is still in flight.
    expect(result.current.stageRun.streaming).toBe(false)
    expect(result.current.rt.generatingTurnId).toBe('t1')
    expect(capturedSignal).toBeDefined()
    expect(capturedSignal?.aborted).toBe(false)
    expect(interactiveApiMock.generateInteractiveImage).toHaveBeenCalledTimes(1)

    act(() => { result.current.rt.cancelImageGeneration('t1') })
    expect(capturedSignal?.aborted).toBe(true)
    await waitFor(() => expect(result.current.rt.generatingTurnId).toBeNull())
    expect(result.current.rt.imageErrors).toEqual({})
    expect(toastMock.error).not.toHaveBeenCalled()
    void rejectImage
  })

  it('skips auto-image request on non-interval turns and records ephemeral errors on real failures', async () => {
    const turn: TurnEvent = { id: 't1', parent_id: null, branch_id: 'main', ts: '2026-12-29T00:00:00Z', user: 'Go', narrative: 'Still quiet.' }
    const persistedSnapshot: Snapshot = { story_id: 'story-img', branch_id: 'main', state: {}, turns: [turn], turn_count: 1 }
    interactiveApiMock.sendInteractiveMessage.mockResolvedValue(terminalTurnStream(turn, 1))
    const liveTurn = createLiveTurnMock()
    const { result } = renderHook(() => {
      const stageRun = useInteractiveStore((s) => s.storyStageRuns[stageKey] || EMPTY_RUN)
      const rt = useStoryStageRuntime({
        storyId: 'story-img', branchId: 'main', stageKey, input: 'Go', styleScenes: [],
        streaming: stageRun.streaming, branchTerminal: false, blocked: false,
        autoImageEnabled: true, autoImageIntervalTurns: 3, stageRun, snapshot: persistedSnapshot,
        liveTurnNavigationAnchorId: 'live:story-img:main', t, liveTurn,
        onSubmissionAccepted: vi.fn(), onTurnPersisted: () => persistedSnapshot, onDone: vi.fn().mockResolvedValue(persistedSnapshot),
      })
      return { rt, stageRun }
    })

    await act(async () => { await result.current.rt.send({ message: 'Go' }) })
    expect(result.current.stageRun.streaming).toBe(false)
    expect(interactiveApiMock.generateInteractiveImage).not.toHaveBeenCalled()

    interactiveApiMock.generateInteractiveImage.mockRejectedValueOnce(new Error('Provider quota exceeded'))
    await act(async () => { await result.current.rt.generateImageForTurn('t1', 'manual', true) })
    expect(result.current.rt.generatingTurnId).toBeNull()
    expect(result.current.rt.imageErrors.t1).toMatchObject({ message: 'Provider quota exceeded' })
    expect(toastMock.error).toHaveBeenCalledWith('storyStage.interactiveImage.generateFailed', { description: 'Provider quota exceeded' })

    const generated: InteractiveImage = {
      schema: 'interactive_image.v1', story_id: 'story-img', branch_id: 'main', turn_id: 't1', image_path: 'assets/game/story-img/ok.png', meta_path: '',
    }
    interactiveApiMock.generateInteractiveImage.mockResolvedValueOnce({ enabled: true, image: generated })
    await act(async () => { await result.current.rt.generateImageForTurn('t1', 'manual', true) })
    expect(result.current.rt.imageErrors.t1).toBeUndefined()
    expect(result.current.rt.optimisticImages.t1).toEqual([generated])
  })
})

describe('useStorySpeech', () => {
  const mkTurn = (id: string, narrative = '她说：“你好。”') => ({ id, narrative }) as TurnEvent
  const mkStory = (auto_read = true) => ({ id: 'story', speech_settings: { auto_read, mode: 'all', ignore_asterisks: false } }) as StorySummary
  const mkSnap = (turns: TurnEvent[]) => ({ story_id: 'story', branch_id: 'main', turns }) as Snapshot
  const mkEvent = (id: string) => ({ story_id: 'story', branch_id: 'main', turn: mkTurn(id) }) as InteractiveTurnPersistedEvent
  afterEach(() => vi.restoreAllMocks())

  it('reads live commits once, respects dynamic auto_read state, and stops on edits/inactivation/unmount', () => {
    const read = vi.spyOn(speechPlayer, 'read').mockImplementation(() => {})
    const stop = vi.spyOn(speechPlayer, 'stopOwner')
    const { result, rerender, unmount } = renderHook((p) => useStorySpeech(p), { initialProps: { owner: 'game', story: mkStory(), snapshot: mkSnap([mkTurn('history')]), active: true } })
    act(() => { result.current.onPersisted(mkEvent('history')); result.current.onPersisted(mkEvent('replayed'), { replayed: true }) })
    expect(read).not.toHaveBeenCalled()
    act(() => { result.current.onPersisted(mkEvent('new')); result.current.onPersisted(mkEvent('new')) })
    expect(read).toHaveBeenCalledTimes(1)
    expect(read.mock.calls[0][0]).toMatchObject({ turnId: 'new', enqueue: true })

    const commit = result.current.onPersisted
    rerender({ owner: 'game', story: mkStory(false), snapshot: mkSnap([mkTurn('new')]), active: true })
    act(() => commit(mkEvent('disabled')))
    expect(read).toHaveBeenCalledTimes(1)

    act(() => result.current.read(mkTurn('one')))
    stop.mockClear()
    rerender({ owner: 'game', story: mkStory(), snapshot: mkSnap([mkTurn('one', 'edited')]), active: true })
    expect(stop).toHaveBeenCalledWith('game')
    stop.mockClear()
    unmount()
    expect(stop).toHaveBeenCalledWith('game')
  })
})
