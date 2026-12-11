import { describe, expect, it } from 'vitest'
import { applyTimelineBatch, TimelineStreamProjection } from './agent-stream-projection'
import type { AgentTimelineItem } from './agent-ui'
import { buildAgentMessageViews } from './agent-message-view'

describe('Agent timeline stream projection', () => {
  it('shows accepted guidance once between the original output and its continuation', () => {
    const projection = new TimelineStreamProjection()
    projection.consume({ event: 'item.delta', seq: 1, data: { id: 'original', kind: 'assistant', text_delta: 'Original draft.' } })
    projection.consume({ event: 'item.complete', seq: 2, data: { id: 'original', kind: 'assistant' } })
    const guidance = {
      event: 'item.upsert' as const,
      seq: 3,
      data: { id: 'guidance-input', kind: 'user' as const, text: 'Keep the ending.' },
    }
    projection.consume(guidance)
    projection.consume({ event: 'item.delta', seq: 4, data: { id: 'corrected', kind: 'assistant', text_delta: 'Ending preserved.' } })
    projection.consume({ event: 'item.complete', seq: 5, data: { id: 'corrected', kind: 'assistant' } })
    let items = applyTimelineBatch([], projection.takeBatch())
    projection.consume(guidance)
    items = applyTimelineBatch(items, projection.takeBatch())
    expect(items.map(item => [item.kind, item.text])).toEqual([
      ['assistant', 'Original draft.'],
      ['user', 'Keep the ending.'],
      ['assistant', 'Ending preserved.'],
    ])
  })

  it('retains immutable completed tools while streaming subsequent large results', () => {
    const projection = new TimelineStreamProjection()
    let items: AgentTimelineItem[] = []
    const body = 'chapter content '.repeat(4096)
    for (let index = 0; index < 100; index++) {
      const previous = items
      const toolCallId = `call-${index}`
      const itemID = `tool:run-1:${toolCallId}`
      projection.consume({
        event: 'item.delta',
        seq: index * 3 + 1,
        data: { id: itemID, kind: 'tool', tool_call_id: toolCallId, tool_name: 'read', input_delta: '{ "path": "chapter.md" }' },
      })
      projection.consume({
        event: 'item.upsert',
        seq: index * 3 + 2,
        data: {
          id: itemID,
          kind: 'tool',
          status: 'running',
          streaming: false,
          tool_call_id: toolCallId,
          tool_name: 'read',
          input_text: '{ "path": "chapter.md" }',
          input: { path: 'chapter.md' },
        },
      })
      projection.consume({
        event: 'item.upsert',
        seq: index * 3 + 3,
        data: {
          id: itemID,
          kind: 'tool',
          status: 'success',
          streaming: false,
          tool_call_id: toolCallId,
          tool_name: 'read',
          input_text: '{ "path": "chapter.md" }',
          input: { path: 'chapter.md' },
          output: body,
        },
      })
      items = applyTimelineBatch(items, projection.takeBatch())
      expect(items).toHaveLength(index + 1)
      for (let old = 0; old < previous.length; old++) expect(items[old]).toBe(previous[old])
      expect(items[index]).toMatchObject({ output: body, input_text: '{ "path": "chapter.md" }' })
    }
    projection.consume({ event: 'item.delta', data: { id: 'answer', kind: 'assistant', text_delta: 'hel' } })
    items = applyTimelineBatch(items, projection.takeBatch())
    const partial = items.at(-1)
    projection.consume({ event: 'item.delta', data: { id: 'answer', kind: 'assistant', text_delta: 'lo' } })
    projection.consume({ event: 'item.complete', data: { id: 'answer', kind: 'assistant' } })
    items = applyTimelineBatch(items, projection.takeBatch())
    expect(partial).toMatchObject({ text: 'hel', streaming: true })
    expect(items.at(-1)).toMatchObject({ text: 'hello', streaming: false })
  })

  it('keeps interleaved root and delegated content and updates data by identity', () => {
    const projection = new TimelineStreamProjection()
    projection.consume({
      event: 'item.delta',
      data: { id: 'root-text', kind: 'assistant', text_delta: 'root', metadata: { run_id: 'root', display_segment_id: 'root-text' } },
    })
    projection.consume({
      event: 'item.delta',
      data: {
        id: 'child-text',
        kind: 'assistant',
        text_delta: 'child',
        metadata: { run_id: 'child', display_segment_id: 'child-text', subagent: true, subagent_session_id: 'child-session' },
      },
    })
    projection.consume({
      event: 'item.upsert',
      data: { id: 'ask:ask', kind: 'ask', status: 'running', streaming: true, data: { id: 'ask', status: 'pending' }, metadata: { run_id: 'root' } },
    })
    let items = applyTimelineBatch([], projection.takeBatch())
    projection.consume({
      event: 'item.upsert',
      data: { id: 'ask:ask', kind: 'ask', status: 'success', streaming: false, data: { id: 'ask', status: 'answered' }, metadata: { run_id: 'root' } },
    })
    projection.consume({ event: 'turn.done', data: { reason: 'stop' } })
    items = applyTimelineBatch(items, projection.takeBatch())
    const views = buildAgentMessageViews(items)
    expect(views.map(view => [view.content, view.metadata.run_id, view.streaming])).toEqual([
      ['root', 'root', false],
      ['child', 'child', false],
      ['', 'root', false],
    ])
    expect(items).toHaveLength(3)
    expect(items[2].data).toMatchObject({ status: 'answered' })
  })

  it('patches only committed root replies with canonical_message_id without adding activity rows', () => {
    const projection = new TimelineStreamProjection()
    projection.consume({ event: 'item.delta', data: { id: 'progress', kind: 'assistant', text_delta: 'Checking files...', metadata: { run_id: 'run-1', display_phase: 'candidate' } } })
    projection.consume({ event: 'item.complete', data: { id: 'progress', kind: 'assistant' } })
    projection.consume({ event: 'item.delta', data: { id: 'child', kind: 'assistant', text_delta: 'Child notes', metadata: { run_id: 'run-1', subagent: true, subagent_session_id: 'sub-1' } } })
    projection.consume({ event: 'item.complete', data: { id: 'child', kind: 'assistant' } })
    projection.consume({ event: 'item.delta', data: { id: 'final', kind: 'assistant', text_delta: 'Final answer.', metadata: { run_id: 'run-1', display_phase: 'candidate' } } })
    projection.consume({ event: 'item.complete', data: { id: 'final', kind: 'assistant' } })
    let items = applyTimelineBatch([], projection.takeBatch())

    // Commit arrives in a later flush batch as a targeted item.patch.
    projection.consume({
      event: 'item.patch',
      data: { id: 'final', metadata: { display_phase: 'final', canonical_message_id: 'agent-message-final', run_id: 'run-1', agent_cycle: 1 } },
    })
    projection.consume({ event: 'turn.done', data: { reason: 'stop' } })
    items = applyTimelineBatch(items, projection.takeBatch())

    const views = buildAgentMessageViews(items)
    expect(views).toHaveLength(3)
    expect(views[0].metadata.canonical_message_id).toBeUndefined()
    expect(views[1].metadata.canonical_message_id).toBeUndefined()
    expect(views[2].metadata.canonical_message_id).toBe('agent-message-final')
    expect(views[2].metadata.display_phase).toBe('final')
  })

  it('buffers checkpoint items atomically until checkpoint.commit and settles durable items on item.complete', () => {
    const projection = new TimelineStreamProjection()
    projection.consume({ event: 'checkpoint.start', data: {} })
    projection.consume({ event: 'item.upsert', data: { id: 'snap-1', kind: 'assistant', text: 'Snapshot' } })
    expect(projection.takeBatch().updates.size).toBe(0)

    projection.consume({ event: 'checkpoint.commit', seq: 10, data: { version: 1, cursor: 10 } })
    const committed = projection.takeBatch()
    expect(committed.checkpointCommit).toBe(true)
    expect(projection.seq).toBe(10)
    const items = applyTimelineBatch([], committed)
    expect(items).toEqual([{ id: 'snap-1', kind: 'assistant', text: 'Snapshot', streaming: false }])

    // item.complete for an item already in the UI list flips streaming=false via patch.
    const streamingDurable: AgentTimelineItem[] = [{ id: 'durable-1', kind: 'assistant', text: 'Resumed', streaming: true }]
    projection.consume({ event: 'item.complete', data: { id: 'durable-1', kind: 'assistant' } })
    const settled = applyTimelineBatch(streamingDurable, projection.takeBatch())
    expect(settled[0].streaming).toBe(false)
  })
})
