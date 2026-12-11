import { describe, expect, it } from 'vitest'
import { discardAgentPreviews, reconcileTimelineItems, type AgentTimelineItem } from './agent-ui'

describe('Agent history and replay reconciliation', () => {
  it.each(['assistant', 'reasoning'] as const)('keeps durable %s while replay catches up and then extends it', (kind) => {
    const history: AgentTimelineItem = {
      id: 'segment',
      kind,
      text: 'Complete answer.',
      streaming: false,
      metadata: { run_id: 'run', display_segment_id: 'segment' },
    }
    const replay = (text: string, streaming = true): AgentTimelineItem => ({
      id: 'segment',
      kind,
      text,
      streaming,
      metadata: { run_id: 'run', display_segment_id: 'segment' },
    })
    for (const prefix of ['', 'Comp', 'Complete answer.']) {
      expect(reconcileTimelineItems([history, replay(prefix)])[0]).toMatchObject({ text: 'Complete answer.', streaming: true })
    }
    expect(reconcileTimelineItems([history, replay('Complete answer. Continued.', false)])[0]).toMatchObject({
      text: 'Complete answer. Continued.',
      streaming: false,
    })
  })

  it('retracts a failed segment by exact id after retaining its longer history during replay', () => {
    const metadata = { run_id: 'run', display_segment_id: 'failed' }
    const history: AgentTimelineItem = { id: 'failed', kind: 'assistant', text: 'Failed preview.', streaming: false, metadata }
    const replay: AgentTimelineItem = { id: 'failed', kind: 'assistant', text: 'Failed', streaming: true, metadata }
    const reconciled = reconcileTimelineItems([history, replay])
    expect(reconciled).toHaveLength(1)
    expect(discardAgentPreviews(reconciled, ['failed'])).toEqual([])
  })

  it('keeps distinct segments with identical text when their stable ids differ', () => {
    const items: AgentTimelineItem[] = ['seg-1', 'seg-2'].map((id) => ({
      id,
      kind: 'reasoning',
      text: 'Checking state again.',
      metadata: { run_id: 'run', display_segment_id: id },
    }))
    expect(reconcileTimelineItems(items)).toEqual(items)
  })

  it('preserves durable tool metadata and input when a suffix-reconnect tool result omits them', () => {
    const historyTool: AgentTimelineItem = {
      id: 'tool:run-1:call-1',
      kind: 'tool',
      tool_call_id: 'call-1',
      tool_name: 'read',
      status: 'running',
      streaming: false,
      input_text: '{"path":"chapter.md"}',
      input: { path: 'chapter.md' },
      metadata: { run_id: 'run-1' },
    }
    const suffixResult: AgentTimelineItem = {
      id: 'tool:run-1:call-1',
      kind: 'tool',
      tool_call_id: 'call-1',
      tool_name: 'unknown_tool',
      status: 'success',
      streaming: false,
      output: 'chapter body',
      metadata: { run_id: 'run-1' },
    }
    expect(reconcileTimelineItems([historyTool, suffixResult])).toEqual([
      expect.objectContaining({
        id: 'tool:run-1:call-1',
        tool_name: 'read',
        status: 'success',
        input_text: '{"path":"chapter.md"}',
        input: { path: 'chapter.md' },
        output: 'chapter body',
      }),
    ])
  })

  it('clears streaming when a settled tool upsert omits streaming (Go omitempty)', () => {
    const started: AgentTimelineItem = {
      id: 'tool:run-1:todo-1',
      kind: 'tool',
      tool_call_id: 'todo-1',
      tool_name: 'todo',
      status: 'running',
      streaming: true,
      metadata: { run_id: 'run-1', tool_presentation: { call: 'todo', result: 'todo' } },
    }
    const completed: AgentTimelineItem = {
      id: 'tool:run-1:todo-1',
      kind: 'tool',
      tool_call_id: 'todo-1',
      tool_name: 'todo',
      status: 'success',
      input_text: '{"items":[]}',
      output: '{"schema":"agent.todo.v1","items":[]}',
      metadata: { run_id: 'run-1', tool_presentation: { call: 'todo', result: 'todo' } },
    }
    expect(reconcileTimelineItems([started, completed])[0]).toMatchObject({
      status: 'success',
      streaming: false,
    })
  })
})
