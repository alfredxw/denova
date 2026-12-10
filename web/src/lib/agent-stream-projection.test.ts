import { describe, expect, it } from 'vitest'
import { AgentStreamProjection, applyAgentStreamUpdates } from './agent-stream-projection'
import type { AgentUIMessage } from './agent-ui'
import { buildAgentMessageViews } from './agent-message-view'

describe('Agent display stream projection', () => {
  it('shows accepted guidance once between the original output and its continuation', () => {
    const projection = new AgentStreamProjection()
    projection.consume({ type: 'text-start', id: 'original' })
    projection.consume({ type: 'text-delta', id: 'original', delta: 'Original draft.' })
    projection.consume({ type: 'text-end', id: 'original' })
    const guidance = {
      type: 'data-agent-activity', id: 'guidance-input',
      data: { event: 'agent_guidance_delivered', message: 'Keep the ending.' },
    } as const
    projection.consume(guidance)
    projection.consume({ type: 'text-start', id: 'corrected' })
    projection.consume({ type: 'text-delta', id: 'corrected', delta: 'Ending preserved.' })
    projection.consume({ type: 'text-end', id: 'corrected' })
    let messages = applyAgentStreamUpdates([], projection.takeUpdates())
    projection.consume(guidance)
    messages = applyAgentStreamUpdates(messages, projection.takeUpdates())
    expect(messages.map(message => [message.role, message.parts[0]])).toEqual([
      ['assistant', expect.objectContaining({ text: 'Original draft.' })],
      ['user', expect.objectContaining({ text: 'Keep the ending.' })],
      ['assistant', expect.objectContaining({ text: 'Ending preserved.' })],
    ])
  })

  it('retains immutable completed tools while streaming subsequent large results', () => {
    const projection = new AgentStreamProjection()
    let messages: AgentUIMessage[] = []
    const body = 'chapter content '.repeat(4096)
    projection.consume({ type: 'start', messageId: 'run-1' })
    for (let index = 0; index < 100; index++) {
      const previous = messages
      const toolCallId = `call-${index}`
      projection.consume({ type: 'tool-input-start', toolCallId, toolName: 'read' })
      projection.consume({ type: 'tool-input-available', toolCallId, toolName: 'read', input: { path: 'chapter.md' }, toolMetadata: { input_text: '{ "path": "chapter.md" }' } })
      projection.consume({ type: 'tool-output-available', toolCallId, output: body })
      messages = applyAgentStreamUpdates(messages, projection.takeUpdates())
      expect(messages).toHaveLength(index + 1)
      for (let old = 0; old < previous.length; old++) expect(messages[old]).toBe(previous[old])
      expect(messages[index].parts).toHaveLength(1)
      expect(messages[index].parts[0]).toMatchObject({ output: body, toolMetadata: { input_text: '{ "path": "chapter.md" }' } })
    }
    projection.consume({ type: 'text-start', id: 'answer' })
    projection.consume({ type: 'text-delta', id: 'answer', delta: 'hel' })
    messages = applyAgentStreamUpdates(messages, projection.takeUpdates())
    const partial = messages.at(-1)
    projection.consume({ type: 'text-delta', id: 'answer', delta: 'lo' })
    projection.consume({ type: 'text-end', id: 'answer' })
    messages = applyAgentStreamUpdates(messages, projection.takeUpdates())
    expect(partial?.parts[0]).toMatchObject({ text: 'hel', state: 'streaming' })
    expect(messages.at(-1)?.parts[0]).toMatchObject({ text: 'hello', state: 'done' })
  })

  it('keeps interleaved root and delegated content and updates data by identity', () => {
    const projection = new AgentStreamProjection()
    projection.consume({ type: 'start', messageId: 'parent', messageMetadata: { run_id: 'root' } })
    projection.consume({ type: 'text-start', id: 'root-text', providerMetadata: { agent: { run_id: 'root', display_segment_id: 'root-text' } } })
    projection.consume({ type: 'text-start', id: 'child-text', providerMetadata: { agent: { run_id: 'child', display_segment_id: 'child-text', subagent: true, subagent_session_id: 'child-session' } } })
    projection.consume({ type: 'text-delta', id: 'root-text', delta: 'root' })
    projection.consume({ type: 'text-delta', id: 'child-text', delta: 'child' })
    projection.consume({ type: 'data-agent-ask', id: 'ask', data: { status: 'pending' } })
    let messages = applyAgentStreamUpdates([], projection.takeUpdates())
    projection.consume({ type: 'data-agent-ask', id: 'ask', data: { status: 'resolved' } })
    projection.consume({ type: 'finish' })
    messages = applyAgentStreamUpdates(messages, projection.takeUpdates())
    const views = buildAgentMessageViews(messages)
    expect(views.map(view => [view.content, view.metadata.run_id, view.streaming])).toEqual([
      ['root', 'root', false], ['child', 'child', false], ['', 'root', false],
    ])
    expect(messages).toHaveLength(3)
    expect(messages[2].parts[0]).toMatchObject({ data: { status: 'resolved' } })
  })

  it('tags only committed root replies with canonical_message_id without adding activity rows', () => {
    const projection = new AgentStreamProjection()
    projection.consume({ type: 'start', messageId: 'run-1', messageMetadata: { run_id: 'run-1' } })
    projection.consume({ type: 'text-start', id: 'progress', providerMetadata: { agent: { run_id: 'run-1', display_phase: 'candidate' } } })
    projection.consume({ type: 'text-delta', id: 'progress', delta: 'Checking files...' })
    projection.consume({ type: 'text-end', id: 'progress' })
    projection.consume({ type: 'text-start', id: 'child', providerMetadata: { agent: { run_id: 'run-1', subagent: true, subagent_session_id: 'sub-1' } } })
    projection.consume({ type: 'text-delta', id: 'child', delta: 'Child notes' })
    projection.consume({ type: 'text-end', id: 'child' })
    projection.consume({ type: 'text-start', id: 'final', providerMetadata: { agent: { run_id: 'run-1', display_phase: 'candidate' } } })
    projection.consume({ type: 'text-delta', id: 'final', delta: 'Final answer.' })
    projection.consume({ type: 'text-end', id: 'final' })
    let messages = applyAgentStreamUpdates([], projection.takeUpdates())

    // Commit arrives in a later flush batch and tags only the latest root text message.
    projection.consume({
      type: 'data-agent-activity',
      id: 'agent_output_committed-run-1',
      data: { event: 'agent_output_committed', message_id: 'agent-message-final', run_id: 'run-1', agent_cycle: 1 },
    })
    projection.consume({ type: 'finish' })
    messages = applyAgentStreamUpdates(messages, projection.takeUpdates())

    const views = buildAgentMessageViews(messages)
    expect(views).toHaveLength(3)
    expect(views[0].metadata.canonical_message_id).toBeUndefined()
    expect(views[1].metadata.canonical_message_id).toBeUndefined()
    expect(views[2].metadata.canonical_message_id).toBe('agent-message-final')
    expect(views[2].metadata.display_phase).toBe('final')
  })

  it('tags steered prior output and final output independently while leaving aborted output untagged', () => {
    const projection = new AgentStreamProjection()
    projection.consume({ type: 'start', messageId: 'op-1', messageMetadata: { run_id: 'op-1' } })
    projection.consume({ type: 'text-start', id: 'part-1', providerMetadata: { agent: { run_id: 'op-1' } } })
    projection.consume({ type: 'text-delta', id: 'part-1', delta: 'Before steer.' })
    projection.consume({ type: 'text-end', id: 'part-1' })
    projection.consume({
      type: 'data-agent-activity',
      id: 'commit-1',
      data: { event: 'agent_output_committed', message_id: 'op-1-output-before-1', run_id: 'op-1' },
    })
    projection.consume({
      type: 'data-agent-activity',
      id: 'steer-1',
      data: { event: 'agent_guidance_delivered', message: 'Switch tone.' },
    })
    projection.consume({ type: 'text-start', id: 'part-2', providerMetadata: { agent: { run_id: 'op-1' } } })
    projection.consume({ type: 'text-delta', id: 'part-2', delta: 'Aborted draft' })
    projection.consume({ type: 'abort' })
    const messages = applyAgentStreamUpdates([], projection.takeUpdates())
    const views = buildAgentMessageViews(messages)
    expect(views.map((view) => [view.kind, view.content, view.metadata.canonical_message_id])).toEqual([
      ['assistant', 'Before steer.', 'op-1-output-before-1'],
      ['user', 'Switch tone.', undefined],
      ['assistant', 'Aborted draft', undefined],
    ])
  })
})
