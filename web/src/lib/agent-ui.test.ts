import { describe, expect, it, vi } from 'vitest'
import {
  AgentChatTransport, buildAgentChatRequestBody, discardAgentPreviews,
  initialSubmissionOutcomeForStatus, reconcileTimelineItems, type AgentTimelineItem,
} from './agent-ui'
import { APIError } from './api-client'
import { agentViewToRenderMessage, buildAgentMessageViews, shareAgentMessageViews } from './agent-message-view'
import { applyTimelineBatch, TimelineStreamProjection } from './agent-stream-projection'
import { createAgentToolMessage } from './agent-ui-message'

const TRANSPORT = { api: '/api/projects/p-1/agent-chat/chat', streamApi: '/api/projects/p-1/agent-chat/chat/stream' }
const SEND_OPTS = { messages: [{ id: 'user-1', kind: 'user' as const, text: 'Continue' }] }

async function readStream<T>(stream: ReadableStream<T>): Promise<T[]> {
  const reader = stream.getReader()
  const out: T[] = []
  while (true) { const { done, value } = await reader.read(); if (done) return out; out.push(value) }
}

function sseResponse(parts: string[]) {
  const enc = new TextEncoder()
  return new Response(new ReadableStream<Uint8Array>({
    start(c) { for (const p of parts) c.enqueue(enc.encode(p)); c.close() },
  }), { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
}

describe('agent-ui views, reconciliation, and projection', () => {
  it('projects plans, runtime compaction, cancelled tools, subagent status, and attachments', () => {
    const plan = (id: string, items: unknown[]): AgentTimelineItem => ({ id, kind: 'todo', status: 'success', metadata: { run_id: 'run' }, data: { schema: 'agent.todo.v1', items } })
    const todoViews = buildAgentMessageViews([plan('p1', [{ id: '1', text: 'Verify', status: 'pending' }]), plan('p2', [{ id: '1', text: 'Verify', status: 'completed' }])])
    expect(todoViews).toHaveLength(1)
    expect(agentViewToRenderMessage(todoViews[0])?.role).toBe('todo_updated')
    expect(buildAgentMessageViews([plan('p1', [{ id: '1', text: 'Verify', status: 'pending' }]), plan('clear', [])])).toEqual([])

    const items: AgentTimelineItem[] = [
      { id: 'hidden', kind: 'user', text: 'protocol', metadata: { display_hidden: true } },
      { id: 'user-files', kind: 'user', text: '', metadata: { attachments: [{ id: 'att-1', name: 'notes.md', media_type: 'text/markdown', size: 5 }] } },
      { id: 'reason-1', kind: 'reasoning', text: 'Analyzing', streaming: true, metadata: { run_id: 'run-1' } },
      { id: 'text-1', kind: 'assistant', text: 'Body', streaming: false, metadata: { run_id: 'run-1' } },
      { id: 'tool:run-1:c1', kind: 'tool', tool_call_id: 'c1', tool_name: 'read', status: 'cancelled', streaming: false, input: {}, output: null, metadata: { run_id: 'run-1' } },
      { id: 'compact', kind: 'context_compaction', status: 'success', data: { status: 'completed', phase: 'model_step', runtime_managed: true } },
      { id: 'usage-1', kind: 'token_usage', metadata: { run_id: 'run-1' }, data: { id: 'usage-1', total_tokens: 42, usage_calls: [{ index: 0, total_tokens: 42 }] } },
      { id: 'roll-1', kind: 'rule_roll', metadata: { run_id: 'run-1' }, data: { id: 'roll-1', rule_roll: { label: 'Check', total: 18 } } },
      { id: 'sub-1', kind: 'subagent_status', metadata: { subagent: true, subagent_session_id: 'child', agent_name: 'researcher', run_id: 'run-1' }, data: { status: 'blocked' } },
      { id: 'img-1', kind: 'interactive_image', tool_name: 'generate_interactive_image', status: 'success', metadata: { run_id: 'run-1', tool_presentation: { call: 'image', result: 'interactive_media' } }, data: { id: 'img-1', name: 'generate_interactive_image', status: 'success', interactive_image: { schema: 'interactive_image.v1', story_id: 's1', branch_id: 'b1', turn_id: 't1', image_path: 'assets/scene.png', meta_path: 'assets/scene.json' } } },
    ]
    const rendered = buildAgentMessageViews(items).map(v => agentViewToRenderMessage(v)).filter((m): m is NonNullable<typeof m> => Boolean(m))
    expect(rendered.map(m => m.role)).toEqual(['user', 'thinking', 'assistant', 'tool_call', 'context_compaction', 'token_usage', 'rule_roll', 'system', 'tool_result'])
    expect(rendered[0]).toMatchObject({ content: '', attachments: [{ id: 'att-1', name: 'notes.md', size: 5 }] })
    expect(rendered[3]).toMatchObject({ status: 'cancelled' })
    expect(rendered[4]).toMatchObject({ status: 'success', runtime_managed: true, content: '', phase: 'model_step' })
    expect(rendered[7]).toMatchObject({ content: '', subagent_status: 'blocked' })
    expect(rendered[8]).toMatchObject({ interactive_image_status: 'success', interactive_image: { image_path: 'assets/scene.png' } })
  })

  it('retracts failed previews, caches settled renders, supports forceDone, and shares deep-equal views', () => {
    const confirmed: AgentTimelineItem = { id: 'tool:run:ok', kind: 'tool', tool_call_id: 'ok', tool_name: 'read', status: 'success', streaming: false, input: { path: 'a.md' }, output: 'kept', metadata: { run_id: 'run' } }
    const failedText: AgentTimelineItem = { id: 'failed-text', kind: 'assistant', text: 'partial', streaming: true, metadata: { display_segment_id: 'failed-text' } }
    expect(discardAgentPreviews([confirmed, failedText], ['failed-text'])).toEqual([confirmed])

    const [view] = buildAgentMessageViews([confirmed])
    const first = agentViewToRenderMessage(view)
    expect(agentViewToRenderMessage(buildAgentMessageViews([confirmed])[0])).toBe(first)

    const [streamView] = buildAgentMessageViews([failedText])
    expect(agentViewToRenderMessage(streamView, { forceDone: true })).toMatchObject({ streaming: false })
    expect(agentViewToRenderMessage(streamView)).toMatchObject({ streaming: true })

    const prev = buildAgentMessageViews([confirmed, failedText])
    const snap = structuredClone([confirmed, { ...failedText, text: 'more' }])
    const next = shareAgentMessageViews(prev, buildAgentMessageViews(snap))
    expect(next[0]).toBe(prev[0])
    expect(next[1]).not.toBe(prev[1])
    const updated = structuredClone(snap)
    updated[0] = { ...updated[0], output: 'Updated' }
    const changed = shareAgentMessageViews(next, buildAgentMessageViews(updated))
    expect(changed[0]).not.toBe(next[0])
    expect(changed[1]).toBe(next[1])
  })

  it('reconciles Ask, tool approvals without questions, raw input_text vs preview, and replay catchup', () => {
    const pending = { schema: 'ask.pending.v1', id: 'ask-1', tool_call_id: 'ask-1', agent_kind: 'ide', status: 'pending', questions: [{ id: 'q1', question: 'Next?' }] }
    const resolved = { ...pending, status: 'answered', answers: [{ question_id: 'q1', question: 'Next?', selected_options: [{ id: 'a', label: 'A' }] }] }
    const askViews = buildAgentMessageViews(reconcileTimelineItems([
      { id: 'tool:ask-1', kind: 'tool', tool_call_id: 'ask-1', tool_name: 'ask', status: 'running', metadata: { tool_presentation: { call: 'interaction', result: 'interaction' } } },
      { id: 'ask:ask-1', kind: 'ask', status: 'running', streaming: true, data: pending },
      { id: 'ask:ask-1', kind: 'ask', status: 'success', streaming: false, data: resolved },
    ]))
    expect(askViews).toHaveLength(1)
    expect(agentViewToRenderMessage(askViews[0])).toMatchObject({ id: 'ask-1', role: 'ask', ask: { status: 'answered' } })

    for (const status of ['pending', 'answered', 'cancelled'] as const) {
      const approval: AgentTimelineItem = { id: 'ask:ap', kind: 'ask', status: status === 'pending' ? 'running' : status === 'answered' ? 'success' : 'cancelled', streaming: status === 'pending', metadata: { run_id: 'r' }, data: { schema: 'ask.pending.v1', id: 'ap', kind: 'tool_approval', tool_call_id: 'w1', agent_kind: 'ide', status, approval: { mode: 'write', tool_name: 'write', risk: 'high', rule_id: 'ext' } } }
      const tool: AgentTimelineItem = { id: 'tool:r:w1', kind: 'tool', tool_call_id: 'w1', tool_name: 'write', status: 'running', streaming: false, input: { path: 'a.md' }, metadata: { run_id: 'r' } }
      expect(agentViewToRenderMessage(buildAgentMessageViews([tool, approval])[0])).toMatchObject({ ask: { id: 'ap', status, questions: [] } })
      expect(agentViewToRenderMessage(buildAgentMessageViews([approval])[0])).toMatchObject({ role: 'ask', ask: { id: 'ap', status, questions: [] } })
    }

    const rawInput = ' {"id":9223372036854775807,"id":1} '
    const historyTool = createAgentToolMessage({ name: 'custom', state: 'output-available', input: rawInput, output: 'done' })
    const projection = new TimelineStreamProjection()
    projection.consume({ event: 'item.delta', data: { id: 'tool:c1', kind: 'tool', tool_call_id: 'c1', tool_name: 'custom', input_delta: rawInput } })
    projection.consume({ event: 'item.upsert', data: { id: 'tool:c1', kind: 'tool', tool_call_id: 'c1', tool_name: 'custom', status: 'success', streaming: false, input: { id: 1 }, input_text: rawInput, output: 'done', display_truncated: true } })
    const [streamedTool] = applyTimelineBatch([], projection.takeBatch())
    expect(agentViewToRenderMessage(buildAgentMessageViews([historyTool])[0])).toMatchObject({ args: rawInput, args_preview: false, result: 'done' })
    expect(agentViewToRenderMessage(buildAgentMessageViews([streamedTool])[0])).toMatchObject({ args: rawInput, args_preview: false, result_truncated: true })
    expect(agentViewToRenderMessage(buildAgentMessageViews([{ id: 'tool:p', kind: 'tool', tool_call_id: 'p', tool_name: 'write', status: 'running', streaming: true, input: { text: 'partial' } }])[0])).toMatchObject({ args: '{"text":"partial"}', args_preview: true, streaming: true })
  })

  it('reconciles replay prefixes, distinct segment IDs, suffix tool results, Go omitempty streaming, and execution summaries', () => {
    const h: AgentTimelineItem = { id: 'seg', kind: 'assistant', text: 'Complete answer.', streaming: false, metadata: { run_id: 'r', display_segment_id: 'seg' } }
    for (const prefix of ['', 'Comp', 'Complete answer.']) {
      expect(reconcileTimelineItems([h, { ...h, text: prefix, streaming: true }])[0]).toMatchObject({ text: 'Complete answer.', streaming: true })
    }
    expect(reconcileTimelineItems([h, { ...h, text: 'Complete answer. More.', streaming: false }])[0]).toMatchObject({ text: 'Complete answer. More.', streaming: false })

    const distinct: AgentTimelineItem[] = ['seg-1', 'seg-2'].map(id => ({ id, kind: 'reasoning', text: 'Same.', metadata: { run_id: 'r', display_segment_id: id } }))
    expect(reconcileTimelineItems(distinct)).toEqual(distinct)
    expect(reconcileTimelineItems([distinct[0], distinct[1]])[0]).toBe(distinct[0])

    const toolStart: AgentTimelineItem = { id: 'tool:r:c1', kind: 'tool', tool_call_id: 'c1', tool_name: 'read', status: 'running', streaming: true, input_text: '{"path":"a.md"}', input: { path: 'a.md' }, metadata: { run_id: 'r' } }
    const suffixDone: AgentTimelineItem = { id: 'tool:r:c1', kind: 'tool', tool_call_id: 'c1', tool_name: 'unknown_tool', status: 'success', output: 'body', metadata: { run_id: 'r' } }
    expect(reconcileTimelineItems([toolStart, suffixDone])[0]).toMatchObject({ tool_name: 'read', status: 'success', streaming: false, input_text: '{"path":"a.md"}', output: 'body' })

    const summary: AgentTimelineItem = { id: 'execution_summary:r', kind: 'execution_summary', metadata: { run_id: 'r' }, data: { run_id: 'r', duration_ms: 32_000, status: 'completed' } }
    expect(reconcileTimelineItems([summary, summary])).toHaveLength(1)
  })

  it('builds single-turn request bodies and classifies initial submission statuses', () => {
    expect(initialSubmissionOutcomeForStatus(200)).toBe('accepted')
    expect(initialSubmissionOutcomeForStatus(409)).toBe('rejected')
    expect(initialSubmissionOutcomeForStatus(500)).toBe('uncertain')
    expect(buildAgentChatRequestBody({
      command_id: '  cmd-1  ', resume_interruption_id: '  int-7  ', references: ['a.md'], lore_references: ['l1'],
      style_scenes: ['battle'], selections: [{ file_name: 'a.md', start_line: 1, end_line: 2, content: 'x' }],
      ide_context: { current_file: 'a.md', open_files: ['a.md'] }, plan_mode: true, writing_skill: 'draft',
      image_preset_id: 'p1', teller_id: 't1', comment_ids: [' c1 ', '', 'c1', 'c2'],
      attachments: [{ name: 'n.md', media_type: 'text/markdown', data_url: 'data:text/markdown;base64,aGk=' }],
    })).toEqual({
      command_id: 'cmd-1', resume_interruption_id: 'int-7', references: ['a.md'], lore_references: ['l1'],
      style_scenes: ['battle'], selections: [{ file_name: 'a.md', start_line: 1, end_line: 2, content: 'x' }],
      ide_context: { current_file: 'a.md', open_files: ['a.md'] }, plan_mode: true, writing_skill: 'draft',
      image_preset_id: 'p1', teller_id: 't1', comment_ids: ['c1', 'c2'],
      attachments: [{ name: 'n.md', media_type: 'text/markdown', data_url: 'data:text/markdown;base64,aGk=' }],
    })
    expect(buildAgentChatRequestBody({ comment_ids: [' ', ''] }).comment_ids).toBeUndefined()
  })
})

describe('AgentChatTransport', () => {
  it('sends single-turn body, parses typed SSE frames, enforces project scope, and tracks exact task & checkpoint cursor', async () => {
    const requests: Array<{ method: string; url: string; body?: Record<string, unknown> }> = []
    const onSubmissionAccepted = vi.fn()
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      requests.push({ method: init?.method || 'GET', url: String(input), body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined })
      if (init?.method === 'GET') return new Response(null, { status: 204 })
      return sseResponse([
        'id: 1\r\nevent: item.delta\r\nda', 'ta: {"id":"t1","kind":"assistant","text_delta":"hi"}\r\n\r\n',
        'id: 2\nevent: item.complete\ndata: {"id":"t1","kind":"assistant"}\n\n',
        'id: 3\nevent: turn.done\ndata: {"reason":"stop"}\n\n',
      ])
    })
    try {
      const transport = new AgentChatTransport({ ...TRANSPORT, scope: { workspace: '/books/alpha', session_id: 'session-a' } })
      const frames = await readStream(await transport.sendMessages({
        messages: [{ id: 'u1', kind: 'user', text: 'Latest' }],
        body: { workspace: '/books/foreign', session_id: 'foreign', references: ['a.md'], plan_mode: true },
        metadata: { onSubmissionAccepted },
      }))
      expect(onSubmissionAccepted).toHaveBeenCalledTimes(1)
      expect(requests[0].body).toEqual({ workspace: '/books/alpha', session_id: 'session-a', references: ['a.md'], plan_mode: true, message: 'Latest' })
      expect(frames.map(f => [f.event, f.seq])).toEqual([['item.delta', 1], ['item.complete', 2], ['turn.done', 3]])

      // Exact task binding clears on a new send and consumes the checkpoint cursor once.
      transport.setActiveStreamTarget('task/exact 1', 41)
      await expect(transport.reconnectToStream({})).resolves.toBeNull()
      await transport.reconnectToStream({})
      expect(requests.slice(1).map(r => r.url)).toEqual([
        '/api/projects/p-1/agent-chat/chat/stream?task_id=task%2Fexact+1&workspace=%2Fbooks%2Falpha&session_id=session-a&after=41',
        '/api/projects/p-1/agent-chat/chat/stream?task_id=task%2Fexact+1&workspace=%2Fbooks%2Falpha&session_id=session-a',
      ])

      await readStream(await transport.sendMessages(SEND_OPTS))
      await expect(transport.reconnectToStream({})).rejects.toThrow('exact Agent stream task')
      transport.setActiveStreamTarget('task-two')
      await transport.reconnectToStream({})
      expect(requests.at(-1)?.url).toBe('/api/projects/p-1/agent-chat/chat/stream?task_id=task-two&workspace=%2Fbooks%2Falpha&session_id=session-a')
    } finally {
      fetchSpy.mockRestore()
    }
  })

  it('preserves structured APIError and uncertain submission outcome on 500 response', async () => {
    const onSubmissionAccepted = vi.fn()
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(
      JSON.stringify({ error: 'revision conflict', request_id: '019ffb1f-0171-7436-828c-1d8f45095fe4' }),
      { status: 500, headers: { 'Content-Type': 'application/json' } },
    ))
    try {
      const transport = new AgentChatTransport(TRANSPORT)
      await expect(transport.sendMessages({ ...SEND_OPTS, body: { command_id: 'cmd-500', message: 'go' }, metadata: { onSubmissionAccepted } }))
        .rejects.toMatchObject({ name: 'APIError', status: 500, requestID: '019ffb1f-0171-7436-828c-1d8f45095fe4' } satisfies Partial<APIError>)
      expect(transport.takeInitialSubmissionOutcome('cmd-500')).toBe('uncertain')
      expect(onSubmissionAccepted).not.toHaveBeenCalled()
    } finally {
      fetchSpy.mockRestore()
    }
  })
})
