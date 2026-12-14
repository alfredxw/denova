import { renderHook } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { AgentUIMessage } from '@/lib/agent-ui'
import { agentViewToRenderMessage, buildAgentMessageViews } from '@/lib/agent-message-view'
import { useStoryStageMessages } from './use-story-stage-messages'

describe('story message timestamps', () => {
  it('settles a historical tool card from its separate confirmed result', () => {
    const { result } = renderHook(() => useStoryStageMessages({
      snapshot: {
        story_id: 'story-1', branch_id: 'main', state: {},
        turns: [{ id: 'turn-1', parent_id: null, branch_id: 'main', ts: '2026-09-20T02:00:00Z', user: 'Wait', narrative: 'The guard leaves.',
          display_events: [
            { id: 'check-1', role: 'tool_call', name: 'prepare_interactive_turn', status: 'running' },
            { id: 'check-1', role: 'tool_result', name: 'prepare_interactive_turn', status: 'success', content: 'The guard did not notice you.' },
            { role: 'narrative' },
          ],
        }],
      },
      liveMessages: [], streaming: false, stageKey: 'story-1:main',
      liveTurnNavigationAnchorId: 'live', optimisticInteractiveImages: {}, belongsToStage: () => true, renderKeyFor: () => undefined,
    }))
    expect(buildAgentMessageViews(result.current.agentMessages).filter(view => view.kind === 'tool')).toMatchObject([
      { status: 'success', streaming: false, output: 'The guard did not notice you.' },
    ])
  })

  it('preserves runtime compaction identity across live and persisted projections', () => {
    const liveMessages: AgentUIMessage[] = [
      { id: 'provider-first', kind: 'context_compaction', status: 'success', data: { status: 'completed', runtime_managed: true } },
      { id: 'provider-second', kind: 'context_compaction', status: 'success', data: { status: 'completed', runtime_managed: true } },
    ]
    const { result } = renderHook(() => useStoryStageMessages({
      snapshot: { story_id: 'story-1', branch_id: 'main', state: {}, turns: [], pending_display_events: [
        { id: 'provider-first', role: 'context_compaction', status: 'success', runtime_managed: true },
      ] },
      liveMessages, streaming: true, stageKey: 'story-1:main',
      liveTurnNavigationAnchorId: 'live', optimisticInteractiveImages: {},
      belongsToStage: () => true, renderKeyFor: () => undefined,
    }))
    expect(result.current.agentMessages.map(message => message.id)).toEqual(['provider-first', 'provider-second'])
  })

  it('projects the persisted turn time into both conversation messages', () => {
    const timestamp = '2026-09-05T11:52:00Z'
    const { result } = renderHook(() => useStoryStageMessages({
      snapshot: {
        story_id: 'story-1', branch_id: 'main', state: {},
        turns: [{ id: 'turn-1', parent_id: null, branch_id: 'main', ts: timestamp, user: 'Open the door', narrative: 'A light shines outside.',
          rule_resolution: {
            id: 'check-1',
            request: {
              action: 'Open the door', intent: 'Enter', challenge: 'Locked door', cost: 'Noise', state: '', difficulty: 'normal',
              outcomes: { critical_success: { result: 'Quiet entry' }, success: { result: 'Entered' }, failure: { result: 'Locked' }, critical_failure: { result: 'Alarm' } },
            },
            result: { dice: '1d20', rolls: [14], total: 16, target: 10, outcome: 'success' },
          },
        }],
      },
      liveMessages: [], streaming: false, stageKey: 'story-1:main',
      liveTurnNavigationAnchorId: 'live',
      optimisticInteractiveImages: {}, belongsToStage: () => true, renderKeyFor: () => undefined,
    }))

    expect(buildAgentMessageViews(result.current.agentMessages).map((view) => agentViewToRenderMessage(view))).toMatchObject([
      { role: 'user', created_at: timestamp },
      { role: 'assistant', created_at: timestamp },
    ])
  })
})
