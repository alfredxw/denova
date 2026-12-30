import { describe, expect, it, vi } from 'vitest'
import { AgentChatTransport, buildAgentChatRequestBody, discardAgentPreviews, initialSubmissionOutcomeForStatus, reconcileTimelineItems, type AgentTimelineItem } from './agent-ui'
import { APIError } from './api-client'
import { agentViewStableKey, agentViewToRenderMessage, buildAgentMessageViews, shareAgentMessageViews } from './agent-message-view'
import { applyTimelineBatch, TimelineStreamProjection } from './agent-stream-projection'
import { createAgentToolMessage } from './agent-ui-message'

const TRANSPORT = { api: '/api/projects/p-1/agent-chat/chat', streamApi: '/api/projects/p-1/agent-chat/chat/stream' }
const SEND_OPTS = { messages: [{ id: 'user-1', kind: 'user' as const, text: 'Continue' }] }

async function readStream<T>(stream: ReadableStream<T>): Promise<T[]> {
  const reader = stream.getReader(), out: T[] = []
  while (true) { const { done, value } = await reader.read(); if (done) return out; out.push(value) }
}
const sseResponse = (parts: string[]) => new Response(new ReadableStream<Uint8Array>({
  start(c) { const enc = new TextEncoder(); for (const p of parts) c.enqueue(enc.encode(p)); c.close() },
}), { status: 200, headers: { 'Content-Type': 'text/event-stream' } })

describe('agent-ui views, reconciliation, and stream projection', () => {
  it('projects timeline item kinds, retracts previews, caches renders, and shares equal views', () => {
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
    const rendered = buildAgentMessageViews(items).map((v) => agentViewToRenderMessage(v)).filter((m): m is NonNullable<typeof m> => Boolean(m))
    expect(rendered.map((m) => m.role)).toEqual(['user', 'thinking', 'assistant', 'tool_call', 'context_compaction', 'token_usage', 'rule_roll', 'system', 'tool_result'])
    expect(rendered[0]).toMatchObject({ content: '', attachments: [{ id: 'att-1', name: 'notes.md', size: 5 }] })
    expect(rendered[4]).toMatchObject({ status: 'success', runtime_managed: true, phase: 'model_step' })
    expect(rendered[7]).toMatchObject({ content: '', subagent_status: 'blocked' })
    expect(rendered[8]).toMatchObject({ interactive_image_status: 'success', interactive_image: { image_path: 'assets/scene.png' } })

    const confirmed: AgentTimelineItem = { id: 'tool:run:ok', kind: 'tool', tool_call_id: 'ok', tool_name: 'read', status: 'success', streaming: false, input: { path: 'a.md' }, output: 'kept', metadata: { run_id: 'run' } }
    const failedText: AgentTimelineItem = { id: 'failed-text', kind: 'assistant', text: 'partial', streaming: true, metadata: { display_segment_id: 'failed-text' } }
    expect(discardAgentPreviews([confirmed, failedText], ['failed-text'])).toEqual([confirmed])
    const [view] = buildAgentMessageViews([confirmed])
    expect(agentViewToRenderMessage(buildAgentMessageViews([confirmed])[0])).toBe(agentViewToRenderMessage(view))
    const [streamView] = buildAgentMessageViews([failedText])
    expect(agentViewToRenderMessage(streamView, { forceDone: true })).toMatchObject({ streaming: false })
    expect(agentViewToRenderMessage(streamView)).toMatchObject({ streaming: true })

    const prev = buildAgentMessageViews([confirmed, failedText])
    const snap = structuredClone([confirmed, { ...failedText, text: 'more' }])
    const next = shareAgentMessageViews(prev, buildAgentMessageViews(snap))
    expect(next[0]).toBe(prev[0]); expect(next[1]).not.toBe(prev[1])
  })

  it('keeps failed and succeeded compaction rows with the same record id distinct', () => {
    const views = buildAgentMessageViews([
      { id: 'compaction-1', kind: 'context_compaction', status: 'error', metadata: { created_at: '2026-12-20T09:52:40Z' }, data: { id: 'compaction-1', role: 'context_compaction', status: 'failed' } },
      { id: 'compaction-1', kind: 'context_compaction', status: 'success', metadata: { created_at: '2026-12-20T09:53:39Z' }, data: { id: 'compaction-1', role: 'context_compaction', status: 'completed' } },
    ])
    expect(views).toHaveLength(2)
    expect(agentViewStableKey(views[0])).not.toBe(agentViewStableKey(views[1]))
  })

  it('reconciles Ask, tool approvals, raw input_text, replay prefixes, distinct segments, and request bodies', () => {
    const pending = { schema: 'ask.pending.v1', id: 'ask-1', tool_call_id: 'ask-1', agent_kind: 'ide', status: 'pending', questions: [{ id: 'q1', question: 'Next?' }] }
    const askViews = buildAgentMessageViews(reconcileTimelineItems([
      { id: 'tool:ask-1', kind: 'tool', tool_call_id: 'ask-1', tool_name: 'ask', status: 'running', metadata: { tool_presentation: { call: 'interaction', result: 'interaction' } } },
      { id: 'ask:ask-1', kind: 'ask', status: 'running', streaming: true, data: pending },
      { id: 'ask:ask-1', kind: 'ask', status: 'success', streaming: false, data: { ...pending, status: 'answered', answers: [{ question_id: 'q1', question: 'Next?', selected_options: [{ id: 'a', label: 'A' }] }] } },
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
    const p = new TimelineStreamProjection()
    p.consume({ event: 'item.delta', data: { id: 'tool:c1', kind: 'tool', tool_call_id: 'c1', tool_name: 'custom', input_delta: rawInput } })
    p.consume({ event: 'item.upsert', data: { id: 'tool:c1', kind: 'tool', tool_call_id: 'c1', tool_name: 'custom', status: 'success', streaming: false, input: { id: 1 }, input_text: rawInput, output: 'done', display_truncated: true } })
    const [streamedTool] = applyTimelineBatch([], p.takeBatch())
    expect(agentViewToRenderMessage(buildAgentMessageViews([createAgentToolMessage({ name: 'custom', state: 'output-available', input: rawInput, output: 'done' })])[0])).toMatchObject({ args: rawInput, args_preview: false, result: 'done' })
    expect(agentViewToRenderMessage(buildAgentMessageViews([streamedTool])[0])).toMatchObject({ args: rawInput, args_preview: false, result_truncated: true })
    expect(agentViewToRenderMessage(buildAgentMessageViews([{ id: 'tool:p', kind: 'tool', tool_call_id: 'p', tool_name: 'write', status: 'running', streaming: true, input: { text: 'partial' } }])[0])).toMatchObject({ args: '{"text":"partial"}', args_preview: true, streaming: true })

    const h: AgentTimelineItem = { id: 'seg', kind: 'assistant', text: 'Complete answer.', streaming: false, metadata: { run_id: 'r', display_segment_id: 'seg' } }
    for (const prefix of ['', 'Comp', 'Complete answer.']) expect(reconcileTimelineItems([h, { ...h, text: prefix, streaming: true }])[0]).toMatchObject({ text: 'Complete answer.', streaming: true })
    const toolStart: AgentTimelineItem = { id: 'tool:r:c1', kind: 'tool', tool_call_id: 'c1', tool_name: 'read', status: 'running', streaming: true, input_text: '{"path":"a.md"}', input: { path: 'a.md' }, metadata: { run_id: 'r' } }
    expect(reconcileTimelineItems([toolStart, { id: 'tool:r:c1', kind: 'tool', tool_call_id: 'c1', tool_name: 'unknown_tool', status: 'success', output: 'body', metadata: { run_id: 'r' } }])[0]).toMatchObject({ tool_name: 'read', status: 'success', streaming: false, input_text: '{"path":"a.md"}', output: 'body' })

    expect([initialSubmissionOutcomeForStatus(200), initialSubmissionOutcomeForStatus(409), initialSubmissionOutcomeForStatus(500)]).toEqual(['accepted', 'rejected', 'uncertain'])
    expect(buildAgentChatRequestBody({ command_id: ' cmd-1 ', comment_ids: [' c1 ', '', 'c1', 'c2'], plan_mode: true })).toMatchObject({ command_id: 'cmd-1', comment_ids: ['c1', 'c2'], plan_mode: true })
    expect(buildAgentChatRequestBody({ comment_ids: [' '] }).comment_ids).toBeUndefined()
  })

  it('projects guidance, immutable completed tools, interleaved subagents, targeted patches, and atomic checkpoints', () => {
    const p = new TimelineStreamProjection()
    p.consume({ event: 'item.delta', seq: 1, data: { id: 'orig', kind: 'assistant', text_delta: 'Original.' } })
    p.consume({ event: 'item.complete', seq: 2, data: { id: 'orig', kind: 'assistant' } })
    const guidance = { event: 'item.upsert' as const, seq: 3, data: { id: 'g1', kind: 'user' as const, text: 'Keep ending.' } }
    p.consume(guidance)
    p.consume({ event: 'item.delta', seq: 4, data: { id: 'cont', kind: 'assistant', text_delta: 'Preserved.' } })
    p.consume({ event: 'item.complete', seq: 5, data: { id: 'cont', kind: 'assistant' } })
    let items = applyTimelineBatch([], p.takeBatch())
    p.consume(guidance)
    items = applyTimelineBatch(items, p.takeBatch())
    expect(items.map((i) => [i.kind, i.text])).toEqual([['assistant', 'Original.'], ['user', 'Keep ending.'], ['assistant', 'Preserved.']])

    // Immutable completed tools across sequential batches
    const p2 = new TimelineStreamProjection()
    let toolItems: AgentTimelineItem[] = []
    for (let i = 0; i < 10; i += 1) {
      const prev = toolItems, id = `tool:run:c${i}`
      p2.consume({ event: 'item.delta', data: { id, kind: 'tool', tool_call_id: `c${i}`, tool_name: 'read', input_delta: '{"path":"a.md"}' } })
      p2.consume({ event: 'item.upsert', data: { id, kind: 'tool', status: 'success', streaming: false, tool_call_id: `c${i}`, tool_name: 'read', input_text: '{"path":"a.md"}', output: `out-${i}` } })
      toolItems = applyTimelineBatch(toolItems, p2.takeBatch())
      for (let j = 0; j < prev.length; j += 1) expect(toolItems[j]).toBe(prev[j])
    }

    // Interleaved root + child + targeted canonical_message_id patch
    const p3 = new TimelineStreamProjection()
    p3.consume({ event: 'item.delta', data: { id: 'root', kind: 'assistant', text_delta: 'root', metadata: { run_id: 'r1', display_phase: 'candidate' } } })
    p3.consume({ event: 'item.complete', data: { id: 'root', kind: 'assistant' } })
    p3.consume({ event: 'item.delta', data: { id: 'child', kind: 'assistant', text_delta: 'child', metadata: { run_id: 'r1', subagent: true, subagent_session_id: 'sub-1' } } })
    p3.consume({ event: 'item.complete', data: { id: 'child', kind: 'assistant' } })
    let patched = applyTimelineBatch([], p3.takeBatch())
    p3.consume({ event: 'item.patch', data: { id: 'root', metadata: { display_phase: 'final', canonical_message_id: 'canon-1' } } })
    p3.consume({ event: 'turn.done', data: { reason: 'stop' } })
    patched = applyTimelineBatch(patched, p3.takeBatch())
    expect(buildAgentMessageViews(patched).map((v) => v.metadata.canonical_message_id)).toEqual(['canon-1', undefined])

    // Atomic checkpoint buffer + item.complete settling durable streaming items
    const p4 = new TimelineStreamProjection()
    p4.consume({ event: 'checkpoint.start', data: {} })
    p4.consume({ event: 'item.upsert', data: { id: 'snap-1', kind: 'assistant', text: 'Snapshot' } })
    expect(p4.takeBatch().updates.size).toBe(0)
    p4.consume({ event: 'checkpoint.commit', seq: 10, data: { version: 1, cursor: 10 } })
    const batch = p4.takeBatch()
    expect(batch.checkpointCommit).toBe(true); expect(p4.seq).toBe(10)
    expect(applyTimelineBatch([], batch)).toEqual([{ id: 'snap-1', kind: 'assistant', text: 'Snapshot', streaming: false }])
    p4.consume({ event: 'item.complete', data: { id: 'durable-1', kind: 'assistant' } })
    expect(applyTimelineBatch([{ id: 'durable-1', kind: 'assistant', text: 'Resumed', streaming: true }], p4.takeBatch())[0].streaming).toBe(false)
  })
})

describe('AgentChatTransport', () => {
  it('enforces scope, tracks task/cursor once, and preserves APIError on 500', async () => {
    const reqs: Array<{ url: string; body?: Record<string, unknown> }> = []
    const onSubmissionAccepted = vi.fn()
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      reqs.push({ url: String(input), body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined })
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
        body: { workspace: '/books/foreign', session_id: 'foreign', plan_mode: true },
        metadata: { onSubmissionAccepted },
      }))
      expect(onSubmissionAccepted).toHaveBeenCalledTimes(1)
      expect(reqs[0].body).toEqual({ workspace: '/books/alpha', session_id: 'session-a', plan_mode: true, message: 'Latest' })
      expect(frames.map((f) => [f.event, f.seq])).toEqual([['item.delta', 1], ['item.complete', 2], ['turn.done', 3]])

      transport.setActiveStreamTarget('task/exact 1', 41)
      await expect(transport.reconnectToStream({})).resolves.toBeNull()
      await transport.reconnectToStream({})
      expect(reqs.slice(1).map((r) => r.url)).toEqual([
        '/api/projects/p-1/agent-chat/chat/stream?task_id=task%2Fexact+1&workspace=%2Fbooks%2Falpha&session_id=session-a&after=41',
        '/api/projects/p-1/agent-chat/chat/stream?task_id=task%2Fexact+1&workspace=%2Fbooks%2Falpha&session_id=session-a',
      ])
      await readStream(await transport.sendMessages(SEND_OPTS))
      await expect(transport.reconnectToStream({})).rejects.toThrow('exact Agent stream task')

      fetchSpy.mockResolvedValueOnce(new Response(JSON.stringify({ error: 'revision conflict', request_id: 'rid-500' }), { status: 500, headers: { 'Content-Type': 'application/json' } }))
      const t2 = new AgentChatTransport(TRANSPORT)
      await expect(t2.sendMessages({ ...SEND_OPTS, body: { command_id: 'cmd-500', message: 'go' } })).rejects.toMatchObject({ name: 'APIError', status: 500, requestID: 'rid-500' } satisfies Partial<APIError>)
      expect(t2.takeInitialSubmissionOutcome('cmd-500')).toBe('uncertain')
    } finally {
      fetchSpy.mockRestore()
    }
  })
})
