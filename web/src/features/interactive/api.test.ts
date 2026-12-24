import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchAPI, requestJSON } from '@/lib/api-client'
import { recoverInteractiveAgentRuntime, sendInteractiveMessage, streamActiveInteractiveChat, submitInteractiveAgentCommand, updateInteractiveBranchPlan } from './api'

vi.mock('@/lib/api-client', async (importOriginal) => ({ ...await importOriginal<typeof import('@/lib/api-client')>(), fetchAPI: vi.fn(), requestJSON: vi.fn() }))

describe('interactive agent command API', () => {
  beforeEach(() => {
    vi.mocked(fetchAPI).mockReset()
    vi.mocked(requestJSON).mockReset().mockResolvedValue({ command_id: 'command-1', operation_id: 'operation-1', cursor: 9 })
  })

  it('sends caller-owned command ids, opening flags, and preserves HTTP error status', async () => {
    vi.mocked(fetchAPI).mockResolvedValueOnce(new Response('', { status: 200 })).mockResolvedValueOnce(new Response('', { status: 200 }))
    await sendInteractiveMessage({ command_id: 'game-start-1', mode: 'story', story_id: 'story-1', branch: 'main', message: '推开石门', style_scenes: ['雨夜'] })
    expect(JSON.parse(String(vi.mocked(fetchAPI).mock.calls[0]?.[1]?.body))).toEqual({ command_id: 'game-start-1', mode: 'story', story_id: 'story-1', branch: 'main', message: '推开石门', style_scenes: ['雨夜'] })

    await sendInteractiveMessage({ command_id: 'game-opening-1', mode: 'story', story_id: 'story-1', start_opening: true })
    expect(JSON.parse(String(vi.mocked(fetchAPI).mock.calls[1]?.[1]?.body))).toEqual({ command_id: 'game-opening-1', mode: 'story', story_id: 'story-1', start_opening: true })

    vi.mocked(fetchAPI).mockResolvedValueOnce(new Response(JSON.stringify({ error: 'temporary failure' }), { status: 503, headers: { 'Content-Type': 'application/json' } }))
    await expect(sendInteractiveMessage({ command_id: 'game-start-uncertain', mode: 'story', story_id: 'story-1', message: '推开石门' })).rejects.toMatchObject({ status: 503, summary: 'temporary failure' })
  })

  it('submits abort, follow_up, steer_queued, branch plan updates, and scoped recovery', async () => {
    await submitInteractiveAgentCommand({ type: 'abort', commandId: 'command-stop', targetOperationId: 'operation-1', storyId: 'story-1', branchId: 'main', reason: 'user_requested' })
    expect(JSON.parse(String(vi.mocked(requestJSON).mock.calls[0]?.[1]?.body))).toEqual({ type: 'abort', command_id: 'command-stop', target_operation_id: 'operation-1', story_id: 'story-1', branch_id: 'main', reason: 'user_requested' })

    await submitInteractiveAgentCommand({ type: 'follow_up', commandId: 'c-fu', targetOperationId: 'op-1', storyId: 's-1', branchId: 'main', input: { message: '先检查石门', styleScenes: ['雨夜'] } })
    await submitInteractiveAgentCommand({ type: 'steer_queued', commandId: 'c-st', targetOperationId: 'op-1', targetCommandId: 'c-fu', storyId: 's-1', branchId: 'main' })
    expect(JSON.parse(String(vi.mocked(requestJSON).mock.calls[1]?.[1]?.body))).toEqual({ type: 'follow_up', command_id: 'c-fu', target_operation_id: 'op-1', story_id: 's-1', branch_id: 'main', input: { message: '先检查石门', style_scenes: ['雨夜'] } })
    expect(JSON.parse(String(vi.mocked(requestJSON).mock.calls[2]?.[1]?.body))).toEqual({ type: 'steer_queued', command_id: 'c-st', target_operation_id: 'op-1', target_command_id: 'c-fu', story_id: 's-1', branch_id: 'main' })

    await updateInteractiveBranchPlan('story/1', 'route alpha', { markdown: '## Direction\n\nCross the river.', base_revision: 'bpu-1' })
    expect(vi.mocked(requestJSON).mock.calls[3]?.[0]).toBe('/api/interactive/stories/story%2F1/branches/route%20alpha/plan')
    expect(vi.mocked(requestJSON).mock.calls[3]?.[1]?.method).toBe('PUT')

    const action = { action_id: 'recover-next-action', kind: 'next_turn' as const, command_id: 'next-1', operation_id: 'operation-1' }
    await recoverInteractiveAgentRuntime({ storyId: 'story-1', branchId: 'main', action })
    expect(vi.mocked(requestJSON).mock.calls[4]?.[0]).toBe('/api/interactive/chat/recovery')
    expect(JSON.parse(String(vi.mocked(requestJSON).mock.calls[4]?.[1]?.body))).toEqual({ action, story_id: 'story-1', branch: 'main' })

    await expect(streamActiveInteractiveChat({ storyId: 'story-1' })).rejects.toThrow('exact Agent stream task')
  })
})
