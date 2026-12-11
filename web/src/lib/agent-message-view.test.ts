import { describe, expect, it } from 'vitest'
import type { AgentTimelineItem } from '@/lib/agent-ui'
import { agentViewToRenderMessage, buildAgentMessageViews, shareAgentMessageViews } from './agent-message-view'

describe('agentViewToRenderMessage', () => {
  it.each(['pending', 'answered', 'cancelled'])('restores %s tool approvals whose journal payload omits questions', (status) => {
    const ask: AgentTimelineItem = {
      id: 'ask:approval',
      kind: 'ask',
      status: status === 'pending' ? 'running' : status === 'answered' ? 'success' : 'cancelled',
      streaming: status === 'pending',
      metadata: { run_id: 'run' },
      data: {
        schema: 'ask.pending.v1',
        id: 'approval',
        kind: 'tool_approval',
        tool_call_id: 'write-call',
        agent_kind: 'ide',
        status,
        approval: { mode: 'write', tool_name: 'write', risk: 'high', rule_id: 'external_mutation' },
      },
    }
    const tool: AgentTimelineItem = {
      id: 'tool:run:write-call',
      kind: 'tool',
      tool_call_id: 'write-call',
      tool_name: 'write',
      status: 'running',
      streaming: false,
      input: { path: 'draft.md' },
      metadata: { run_id: 'run' },
    }
    const views = buildAgentMessageViews([tool, ask])
    expect(views.map(view => view.kind)).toEqual(['tool'])
    expect(agentViewToRenderMessage(views[0])).toMatchObject({ ask: { id: 'approval', kind: 'tool_approval', status, questions: [] } })
    const [orphan] = buildAgentMessageViews([ask])
    expect(agentViewToRenderMessage(orphan)).toMatchObject({ role: 'ask', ask: { id: 'approval', kind: 'tool_approval', status, questions: [] } })
  })

  const chapter = 'Chapter body. '.repeat(500)
  const history: AgentTimelineItem[] = [{
    id: 'tool:run-a:call-a',
    kind: 'tool',
    tool_call_id: 'call-a',
    tool_name: 'write',
    status: 'success',
    streaming: false,
    input: { path: 'chapters/001.md', content: chapter },
    output: JSON.stringify({ status: 'success', path: 'chapters/001.md' }),
    metadata: { run_id: 'run-a' },
  }]

  it('reuses the converted message when a settled row remounts', () => {
    const [view] = buildAgentMessageViews(history)
    const first = agentViewToRenderMessage(view)

    expect(first).toMatchObject({ role: 'tool_call', name: 'write', args: expect.stringContaining('chapters/001.md') })
    expect(agentViewToRenderMessage(buildAgentMessageViews(history)[0])).toBe(first)
  })

  it('builds a separate settled copy for forced completion', () => {
    const [view] = buildAgentMessageViews([{
      id: 'streaming-reply',
      kind: 'assistant',
      text: 'Drafting',
      streaming: true,
      metadata: { run_id: 'run-a' },
    }])

    expect(agentViewToRenderMessage(view)).toMatchObject({ role: 'assistant', streaming: true })
    expect(agentViewToRenderMessage(view, { forceDone: true })).toMatchObject({ role: 'assistant', streaming: false })
    expect(agentViewToRenderMessage(view)).toMatchObject({ streaming: true })
  })

  it('shares completed views across cloned cumulative snapshots without hiding tool updates', () => {
    const messages: AgentTimelineItem[] = [
      history[0],
      { id: 'draft-1', kind: 'assistant', text: 'Drafting', streaming: true, metadata: { run_id: 'run-a' } },
    ]
    const previous = buildAgentMessageViews(messages)
    const snapshot = structuredClone(messages)
    snapshot[1] = { ...snapshot[1], text: 'Drafting the next chapter' }
    const next = shareAgentMessageViews(previous, buildAgentMessageViews(snapshot))
    expect(next[0]).toBe(previous[0])
    expect(agentViewToRenderMessage(next[0])).toBe(agentViewToRenderMessage(previous[0]))
    expect(next[1]).not.toBe(previous[1])

    const completed = structuredClone(snapshot)
    completed[0] = { ...completed[0], output: 'Updated result' }
    const changed = shareAgentMessageViews(next, buildAgentMessageViews(completed))
    expect(changed[0]).not.toBe(next[0])
    expect(agentViewToRenderMessage(changed[0])).toMatchObject({ result: 'Updated result' })
    expect(changed[1]).toBe(next[1])
  })
})
