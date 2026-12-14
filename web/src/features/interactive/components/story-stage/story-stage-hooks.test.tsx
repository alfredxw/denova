import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { speechPlayer } from '@/features/speech/player'
import { agentViewToRenderMessage, buildAgentMessageViews } from '@/lib/agent-message-view'
import type { AgentUIMessage } from '@/lib/agent-ui'
import type { InteractiveTurnPersistedEvent, Snapshot, StorySummary, TurnEvent } from '../../types'
import { useStorySpeech } from '../../use-story-speech'
import { useStagePreferences } from './use-stage-preferences'
import { useStoryStageMessages } from './use-story-stage-messages'

const settingsMock = vi.hoisted(() => ({ fetchSettings: vi.fn(), fetchProjectSettings: vi.fn(), subscribeSettingsTarget: vi.fn(() => vi.fn()) }))
vi.mock('@/features/settings/api', () => ({ fetchSettings: settingsMock.fetchSettings, fetchProjectSettings: settingsMock.fetchProjectSettings }))
vi.mock('@/features/settings/query', async (orig) => ({ ...await orig<typeof import('@/features/settings/query')>(), subscribeSettingsTarget: settingsMock.subscribeSettingsTarget }))
vi.mock('@/features/speech/hooks', () => ({ useSpeechSettings: () => ({ settings: { endpoint: 'http://localhost/speech', model: 'm', voice: 'v', api_key: '' } }) }))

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
