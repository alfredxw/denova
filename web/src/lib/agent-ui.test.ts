import { describe, expect, it, vi } from 'vitest'
import {
  AgentChatTransport,
  buildAgentChatRequestBody,
  discardAgentPreviews,
  initialSubmissionOutcomeForStatus,
  reconcileTimelineItems,
  type AgentTimelineItem,
} from './agent-ui'
import { APIError } from './api-client'
import { agentViewToRenderMessage, buildAgentMessageViews } from './agent-message-view'

const TEST_TRANSPORT_OPTIONS = {
  api: '/api/projects/p-1/agent-chat/chat',
  streamApi: '/api/projects/p-1/agent-chat/chat/stream',
}

describe('agent-ui', () => {
  it('projects provider plans without synthetic tools and removes a cleared plan', () => {
    const plan = (id: string, items: unknown[]): AgentTimelineItem => ({
      id,
      kind: 'todo',
      status: 'success',
      metadata: { run_id: 'run' },
      data: { schema: 'agent.todo.v1', items },
    })
    const pending = plan('pending', [{ id: '1', text: 'Verify', status: 'pending' }])
    const completed = plan('done', [{ id: '1', text: 'Verify', status: 'completed' }])
    const views = buildAgentMessageViews([pending, completed])
    expect(views).toHaveLength(1)
    expect(views[0].kind).toBe('todo')
    expect(agentViewToRenderMessage(views[0])?.role).toBe('todo_updated')
    expect(buildAgentMessageViews([pending, completed, plan('clear', [])])).toEqual([])
  })

  it('renders runtime compaction without requiring a summary or invented metrics', () => {
    const items: AgentTimelineItem[] = [{
      id: 'compact',
      kind: 'context_compaction',
      status: 'success',
      data: { status: 'completed', phase: 'model_step', runtime_managed: true },
    }]
    expect(buildAgentMessageViews(items).map(view => agentViewToRenderMessage(view))).toMatchObject([
      { role: 'context_compaction', status: 'success', runtime_managed: true, content: '', phase: 'model_step' },
    ])
  })

  it('retracts failed streamed items while retaining confirmed tools', () => {
    const confirmed: AgentTimelineItem = {
      id: 'tool:run:confirmed',
      kind: 'tool',
      tool_call_id: 'confirmed',
      tool_name: 'read',
      status: 'success',
      streaming: false,
      input: {},
      output: 'kept',
    }
    const failedText: AgentTimelineItem = {
      id: 'failed-text',
      kind: 'assistant',
      text: 'partial',
      streaming: true,
      metadata: { display_segment_id: 'failed-text' },
    }
    const failedTool: AgentTimelineItem = {
      id: 'tool:run:failed-tool',
      kind: 'tool',
      tool_call_id: 'failed-tool',
      tool_name: 'write',
      status: 'running',
      streaming: true,
      input: {},
    }
    const remaining = discardAgentPreviews([confirmed, failedText, failedTool], ['failed-text', 'failed-tool'])
    expect(remaining).toEqual([confirmed])
  })

  it('classifies initial start acceptance without treating 5xx as a definite rejection', () => {
    expect(initialSubmissionOutcomeForStatus(200)).toBe('accepted')
    expect(initialSubmissionOutcomeForStatus(409)).toBe('rejected')
    expect(initialSubmissionOutcomeForStatus(500)).toBe('uncertain')
  })

  it('preserves the caller-owned initial command id in the request body', () => {
    expect(buildAgentChatRequestBody({ command_id: '  initial-command  ' })).toMatchObject({
      command_id: 'initial-command',
    })
  })

  it('preserves an exact resume interruption id in the request body', () => {
    expect(buildAgentChatRequestBody({ resume_interruption_id: '  interruption-7  ' })).toMatchObject({
      resume_interruption_id: 'interruption-7',
    })
  })

  it('renders a cancelled tool as terminal without classifying it as an error', () => {
    const items: AgentTimelineItem[] = [{
      id: 'tool:tool-cancelled',
      kind: 'tool',
      tool_call_id: 'tool-cancelled',
      tool_name: 'read',
      status: 'cancelled',
      streaming: false,
      input: {},
      output: null,
    }]
    const view = buildAgentMessageViews(items)[0]

    expect(view.status).toBe('cancelled')
    expect(agentViewToRenderMessage(view)).toMatchObject({ status: 'cancelled' })
  })

  it('projects a settled SubAgent status without adding a visible system message', () => {
    const views = buildAgentMessageViews([{
      id: 'subagent-status',
      kind: 'subagent_status',
      metadata: {
        subagent: true,
        subagent_session_id: 'child-session',
        agent_name: 'researcher',
        run_id: 'parent-run',
      },
      data: {
        event: 'subagent_settled',
        status: 'blocked',
        subagent: true,
        subagent_session_id: 'child-session',
        agent_name: 'researcher',
        run_id: 'parent-run',
      },
    }])

    expect(views).toHaveLength(1)
    expect(views[0]).toMatchObject({ kind: 'subagent-status', data: { status: 'blocked' } })
    expect(agentViewToRenderMessage(views[0])).toMatchObject({ role: 'system', content: '', subagent_status: 'blocked' })
  })

  it('preserves transport attachments and renders attachment-only user messages', () => {
    const attachments = [{ name: 'notes.md', media_type: 'text/markdown', data_url: 'data:text/markdown;base64,aGVsbG8=' }]
    expect(buildAgentChatRequestBody({ attachments })).toMatchObject({ attachments })

    const items: AgentTimelineItem[] = [{
      id: 'user-files',
      kind: 'user',
      text: '',
      metadata: { attachments: [{ id: 'att-1', name: 'notes.md', media_type: 'text/markdown', size: 5 }] },
    }]
    const views = buildAgentMessageViews(items)
    expect(views).toHaveLength(1)
    expect(agentViewToRenderMessage(views[0])).toMatchObject({
      role: 'user',
      content: '',
      attachments: [{ id: 'att-1', name: 'notes.md', size: 5 }],
    })
  })

  it('keeps unchanged item references when reconciling distinct timeline items', () => {
    const historyItem: AgentTimelineItem = { id: 'history-assistant', kind: 'assistant', text: '已经渲染的历史正文' }
    const streamingItem: AgentTimelineItem = { id: 'active-reasoning', kind: 'reasoning', text: '正在继续分析', streaming: true }

    const reconciled = reconcileTimelineItems([historyItem, streamingItem])

    expect(reconciled[0]).toBe(historyItem)
    expect(reconciled[1]).toBe(streamingItem)
  })

  it('reuses unchanged history while reconciling growing text and tool updates by exact id', () => {
    const history: AgentTimelineItem = {
      id: 'tool:run-1:call-1',
      kind: 'tool',
      tool_call_id: 'call-1',
      tool_name: 'read',
      status: 'running',
      streaming: false,
      metadata: { run_id: 'run-1' },
    }
    const active: AgentTimelineItem = {
      id: 'segment-1',
      kind: 'assistant',
      text: 'first',
      streaming: true,
      metadata: { run_id: 'run-1', display_segment_id: 'segment-1' },
    }
    const initial = reconcileTimelineItems([history, active])
    const growing: AgentTimelineItem = { ...active, text: 'first second' }
    const incremented = reconcileTimelineItems([history, growing])
    expect(incremented[0]).toBe(initial[0])
    expect(incremented[1]).toMatchObject({ text: 'first second' })

    const completedTool: AgentTimelineItem = {
      id: 'tool:run-1:call-1',
      kind: 'tool',
      tool_call_id: 'call-1',
      tool_name: 'read',
      status: 'success',
      streaming: false,
      output: 'done',
      metadata: { run_id: 'run-1' },
    }
    const deduped = reconcileTimelineItems([history, growing, completedTool])
    expect(deduped).toHaveLength(2)
    expect(deduped[0]).toMatchObject({ tool_call_id: 'call-1', status: 'success', output: 'done' })
  })

  it('保留单轮请求 extras，不回传完整 UI 历史', () => {
    expect(
      buildAgentChatRequestBody({
        references: ['chapters/a.md'],
        lore_references: ['lore-1'],
        style_scenes: ['battle'],
        selections: [{ file_name: 'a.md', start_line: 1, end_line: 2, content: 'text' }],
        ide_context: { current_file: 'a.md', open_files: ['a.md'] },
        plan_mode: true,
        writing_skill: 'draft',
        image_preset_id: 'preset-1',
        teller_id: 'teller-1',
        comment_ids: ['comment-1', 'comment-1', 'comment-2'],
      }),
    ).toEqual({
      references: ['chapters/a.md'],
      lore_references: ['lore-1'],
      style_scenes: ['battle'],
      selections: [{ file_name: 'a.md', start_line: 1, end_line: 2, content: 'text' }],
      ide_context: { current_file: 'a.md', open_files: ['a.md'] },
      plan_mode: true,
      writing_skill: 'draft',
      image_preset_id: 'preset-1',
      teller_id: 'teller-1',
      comment_ids: ['comment-1', 'comment-2'],
    })
  })

  it('去重并裁剪扁平 comment_ids', () => {
    expect(
      buildAgentChatRequestBody({
        comment_ids: [' comment-1 ', '', 'comment-1', 'comment-2'],
      }).comment_ids,
    ).toEqual(['comment-1', 'comment-2'])
  })

  it('空 comment_ids 不序列化冗余字段', () => {
    expect(
      buildAgentChatRequestBody({
        comment_ids: [' ', ''],
      }).comment_ids,
    ).toBeUndefined()
  })

  it('通过唯一 view 模块将 AgentTimelineItem 转为展示模型', () => {
    const items: AgentTimelineItem[] = [
      { id: 'hidden-user', kind: 'user', text: 'protocol only', metadata: { display_hidden: true } },
      { id: 'user-1', kind: 'user', text: '写下一章' },
      { id: 'reason-1', kind: 'reasoning', text: '先分析', streaming: true, metadata: { run_id: 'run-1' } },
      { id: 'text-1', kind: 'assistant', text: '正文', streaming: false, metadata: { run_id: 'run-1' } },
      {
        id: 'tool:run-1:tool-1',
        kind: 'tool',
        tool_call_id: 'tool-1',
        tool_name: 'read',
        status: 'success',
        streaming: false,
        input: { path: 'a.md' },
        output: 'ok',
        metadata: { run_id: 'run-1' },
      },
      {
        id: 'usage-1',
        kind: 'token_usage',
        metadata: { run_id: 'run-1' },
        data: { id: 'usage-1', total_tokens: 42, usage_calls: [{ index: 0, total_tokens: 42 }] },
      },
      {
        id: 'roll-1',
        kind: 'rule_roll',
        metadata: { run_id: 'run-1' },
        data: { id: 'roll-1', rule_roll: { label: '检定', total: 18 } },
      },
      {
        id: 'image-1',
        kind: 'interactive_image',
        tool_name: 'generate_interactive_image',
        status: 'success',
        metadata: { run_id: 'run-1', tool_presentation: { call: 'image', result: 'interactive_media' } },
        data: {
          id: 'image-1',
          name: 'generate_interactive_image',
          status: 'success',
          interactive_image: {
            schema: 'interactive_image.v1',
            story_id: 'story-1',
            branch_id: 'branch-1',
            turn_id: 'turn-1',
            image_path: 'assets/interactive/images/scene.png',
            meta_path: 'assets/interactive/images/scene.json',
          },
        },
      },
    ]

    const converted = buildAgentMessageViews(items)
      .map((view) => agentViewToRenderMessage(view))
      .filter((message): message is NonNullable<typeof message> => Boolean(message))
    expect(converted.map((message) => message.role)).toEqual([
      'user',
      'thinking',
      'assistant',
      'tool_call',
      'token_usage',
      'rule_roll',
      'tool_result',
    ])
    expect(converted[0]).toMatchObject({ id: 'user-1', content: '写下一章' })
    expect(converted[1]).toMatchObject({ content: '先分析', streaming: true, run_id: 'run-1' })
    expect(converted[3]).toMatchObject({ id: 'tool-1', name: 'read', status: 'success', result: 'ok' })
    expect(converted[4]).toMatchObject({ id: 'usage-1', total_tokens: 42, usage_calls: [{ index: 0, total_tokens: 42 }] })
    expect(converted[5]).toMatchObject({ rule_roll: { label: '检定', total: 18 } })
    expect(converted[6]).toMatchObject({
      id: 'image-1',
      name: 'generate_interactive_image',
      interactive_image_status: 'success',
      interactive_image: { image_path: 'assets/interactive/images/scene.png' },
      tool_presentation: { call: 'image', result: 'interactive_media' },
    })
  })

  it('Ask 只渲染持久化交互项，并让 resolved 状态覆盖 pending 投影', () => {
    const pending = {
      schema: 'ask.pending.v1', id: 'ask-1', tool_call_id: 'ask-1', agent_kind: 'ide', status: 'pending',
      questions: [{ id: 'q1', question: '选择方向？', options: [{ id: 'a', label: 'A' }, { id: 'b', label: 'B' }] }],
    }
    const resolved = {
      ...pending,
      status: 'answered',
      answers: [{ question_id: 'q1', question: '选择方向？', selected_options: [{ id: 'a', label: 'A' }] }],
    }
    const reconciled = reconcileTimelineItems([
      {
        id: 'tool:ask-1',
        kind: 'tool',
        tool_call_id: 'ask-1',
        tool_name: 'ask',
        status: 'running',
        input: { questions: pending.questions },
        metadata: { tool_presentation: { call: 'interaction', result: 'interaction' } },
      },
      { id: 'ask:ask-1', kind: 'ask', status: 'running', streaming: true, data: pending },
      { id: 'ask:ask-1', kind: 'ask', status: 'success', streaming: false, data: resolved },
    ])

    const views = buildAgentMessageViews(reconciled)
    expect(views).toHaveLength(1)
    expect(views[0]).toMatchObject({ kind: 'ask', streaming: false, data: { id: 'ask-1', status: 'answered' } })
    expect(agentViewToRenderMessage(views[0])).toMatchObject({
      id: 'ask-1', role: 'ask', ask: { id: 'ask-1', status: 'answered', questions: pending.questions },
    })
  })

  it('AgentChatTransport 只发送本轮 body 并解析 typed timeline SSE stream', async () => {
    let requestBody: Record<string, unknown> | undefined
    const onSubmissionAccepted = vi.fn()
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (_input, init) => {
      requestBody = JSON.parse(String(init?.body || '{}')) as Record<string, unknown>
      return new Response(
        'id: 1\nevent: item.delta\ndata: {"id":"text-1","kind":"assistant","text_delta":"你好"}\n\n' +
          'id: 2\nevent: item.complete\ndata: {"id":"text-1","kind":"assistant"}\n\n' +
          'id: 3\nevent: turn.done\ndata: {"reason":"stop"}\n\n',
        { status: 200, headers: { 'Content-Type': 'text/event-stream' } },
      )
    })

    try {
      const transport = new AgentChatTransport(TEST_TRANSPORT_OPTIONS)
      const stream = await transport.sendMessages({
        messages: [{ id: 'user-1', kind: 'user', text: '最新输入' }],
        body: { references: ['chapters/a.md'], plan_mode: true },
        metadata: { onSubmissionAccepted },
      })
      expect(onSubmissionAccepted).toHaveBeenCalledTimes(1)
      const frames = await readStream(stream)

      expect(requestBody).toEqual({
        references: ['chapters/a.md'],
        plan_mode: true,
        message: '最新输入',
      })
      expect(requestBody).not.toHaveProperty('messages')
      expect(frames.map((frame) => [frame.event, frame.seq])).toEqual([
        ['item.delta', 1],
        ['item.complete', 2],
        ['turn.done', 3],
      ])
    } finally {
      fetchSpy.mockRestore()
    }
  })

  it('renders streaming tool input preview when only parsed input is present', () => {
    const input = { path: 'chapters/ch01.md', content: '正在生成' }
    const views = buildAgentMessageViews([{
      id: 'tool:tool-write',
      kind: 'tool',
      tool_call_id: 'tool-write',
      tool_name: 'write',
      status: 'running',
      streaming: true,
      input,
    }])

    expect(agentViewToRenderMessage(views[0])).toMatchObject({
      role: 'tool_call',
      streaming: true,
      args: JSON.stringify(input),
    })
  })

  it('preserves structured API errors and request IDs from a rejected initial turn', async () => {
    const onSubmissionAccepted = vi.fn()
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(
      JSON.stringify({
        error: 'Agent transcript source revision conflict',
        request_id: '019ffb1f-0171-7436-828c-1d8f45095fe4',
      }),
      { status: 500, headers: { 'Content-Type': 'application/json' } },
    ))

    try {
      const transport = new AgentChatTransport(TEST_TRANSPORT_OPTIONS)
      await expect(transport.sendMessages({
        ...agentSendOptions(),
        body: { command_id: 'command-correlated', message: 'continue' },
        metadata: { onSubmissionAccepted },
      })).rejects.toMatchObject({
        name: 'APIError',
        status: 500,
        requestID: '019ffb1f-0171-7436-828c-1d8f45095fe4',
      } satisfies Partial<APIError>)
      expect(transport.takeInitialSubmissionOutcome('command-correlated')).toBe('uncertain')
      expect(onSubmissionAccepted).not.toHaveBeenCalled()
    } finally {
      fetchSpy.mockRestore()
    }
  })

  it('project scope overrides caller body and follows the exact task reconnect', async () => {
    const requests: Array<{ url: string; body?: Record<string, unknown> }> = []
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      requests.push({
        url: String(input),
        body: typeof init?.body === 'string' ? JSON.parse(init.body) as Record<string, unknown> : undefined,
      })
      return init?.method === 'GET'
        ? new Response(null, { status: 204 })
        : fragmentedEventStreamResponse(['event: turn.done\ndata: {"reason":"stop"}\n\n'])
    })

    try {
      const transport = new AgentChatTransport({
        api: '/api/projects/alpha/agent-chat/chat',
        streamApi: '/api/projects/alpha/agent-chat/chat/stream',
        scope: { workspace: '/books/alpha', session_id: 'session-a' },
      })
      await readStream(await transport.sendMessages({
        ...agentSendOptions(),
        body: { workspace: '/books/foreign', session_id: 'foreign', message: 'hello' },
      }))
      transport.setActiveStreamTarget('task-a')
      await transport.reconnectToStream({})

      expect(requests[0]).toEqual({
        url: '/api/projects/alpha/agent-chat/chat',
        body: { workspace: '/books/alpha', session_id: 'session-a', message: 'hello' },
      })
      expect(requests[1]?.url).toBe('/api/projects/alpha/agent-chat/chat/stream?task_id=task-a&workspace=%2Fbooks%2Falpha&session_id=session-a')
    } finally {
      fetchSpy.mockRestore()
    }
  })

  it('只绑定 exact task 并从 0 完整 replay，不把 SSE id 当作自动 after', async () => {
    const requests: string[] = []
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      requests.push(`${init?.method || 'GET'} ${String(input)}`)
      if (init?.method === 'GET') return new Response(null, { status: 204 })
      return fragmentedEventStreamResponse([
        'id: 4\r\nevent: item.delta\r\nda',
        'ta: {"id":"t1","kind":"assistant","text_delta":"hi"}\r\n\r\n',
        'id: 9\nevent: turn.done\ndata: {"reason":"stop"}\n\n',
      ])
    })

    try {
      const transport = new AgentChatTransport(TEST_TRANSPORT_OPTIONS)
      const stream = await transport.sendMessages(agentSendOptions())
      await readStream(stream)
      transport.setActiveStreamTarget('task/exact 1', undefined, { session_id: 'session-a' })

      await expect(transport.reconnectToStream({})).resolves.toBeNull()

      expect(requests.at(-1)).toBe('GET /api/projects/p-1/agent-chat/chat/stream?task_id=task%2Fexact+1&session_id=session-a')
    } finally {
      fetchSpy.mockRestore()
    }
  })

  it('新发送会清空旧 task 绑定，必须等 /active 返回新的 exact task', async () => {
    const requests: string[] = []
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      requests.push(`${init?.method || 'GET'} ${String(input)}`)
      if (init?.method === 'GET') return new Response(null, { status: 204 })
      return fragmentedEventStreamResponse(['event: turn.done\ndata: {"reason":"stop"}\n\n'])
    })

    try {
      const transport = new AgentChatTransport(TEST_TRANSPORT_OPTIONS)
      await readStream(await transport.sendMessages(agentSendOptions()))
      transport.setActiveStreamTarget('task-old')
      await readStream(await transport.sendMessages(agentSendOptions()))

      await expect(transport.reconnectToStream({})).rejects.toThrow('exact Agent stream task')

      transport.setActiveStreamTarget('task-new')
      await transport.reconnectToStream({})

      expect(requests.at(-1)).toBe('GET /api/projects/p-1/agent-chat/chat/stream?task_id=task-new')
    } finally {
      fetchSpy.mockRestore()
    }
  })

  it('切换 active task 时重连 URL 只包含新的 exact task 身份', async () => {
    const requests: string[] = []
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      requests.push(`${init?.method || 'GET'} ${String(input)}`)
      if (init?.method === 'GET') return new Response(null, { status: 204 })
      return fragmentedEventStreamResponse(['event: turn.done\ndata: {"reason":"stop"}\n\n'])
    })

    try {
      const transport = new AgentChatTransport(TEST_TRANSPORT_OPTIONS)
      await readStream(await transport.sendMessages(agentSendOptions()))
      transport.setActiveStreamTarget('task-one')
      transport.setActiveStreamTarget('task-two')

      await transport.reconnectToStream({})

      expect(requests.at(-1)).toBe('GET /api/projects/p-1/agent-chat/chat/stream?task_id=task-two')
    } finally {
      fetchSpy.mockRestore()
    }
  })

  it('只在规范历史恢复后的首个连接携带服务端检查点游标', async () => {
    const requests: string[] = []
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      requests.push(`${init?.method || 'GET'} ${String(input)}`)
      return new Response(null, { status: 204 })
    })

    try {
      const transport = new AgentChatTransport(TEST_TRANSPORT_OPTIONS)
      transport.setActiveStreamTarget('task-rehydrate', 41)

      await transport.reconnectToStream({})
      await transport.reconnectToStream({})

      expect(requests).toEqual([
        'GET /api/projects/p-1/agent-chat/chat/stream?task_id=task-rehydrate&after=41',
        'GET /api/projects/p-1/agent-chat/chat/stream?task_id=task-rehydrate',
      ])
    } finally {
      fetchSpy.mockRestore()
    }
  })

  it('恢复活跃流时按确定性 id 合并历史和 replay，避免卡片在底部重复', () => {
    const items = reconcileTimelineItems([
      {
        id: 'tool:run-1:tool-1',
        kind: 'tool',
        tool_call_id: 'tool-1',
        tool_name: 'read',
        status: 'success',
        streaming: false,
        input: { path: 'a.md' },
        output: 'persisted',
        metadata: { run_id: 'run-1' },
      },
      {
        id: 'reasoning-1',
        kind: 'reasoning',
        text: '先分析',
        streaming: false,
        metadata: { run_id: 'run-1', display_segment_id: 'reasoning-1' },
      },
      {
        id: 'token_usage:run-1',
        kind: 'token_usage',
        metadata: { run_id: 'run-1' },
        data: { run_id: 'run-1', total_tokens: 10 },
      },
      {
        id: 'reasoning-1',
        kind: 'reasoning',
        text: '先分析',
        streaming: true,
        metadata: { run_id: 'run-1', display_segment_id: 'reasoning-1' },
      },
      {
        id: 'tool:run-1:tool-1',
        kind: 'tool',
        tool_call_id: 'tool-1',
        tool_name: 'read',
        status: 'running',
        streaming: true,
        input: { path: 'a.md' },
        metadata: { run_id: 'run-1' },
      },
      {
        id: 'token_usage:run-1',
        kind: 'token_usage',
        metadata: { run_id: 'run-1' },
        data: { run_id: 'run-1', total_tokens: 20 },
      },
      {
        id: 'text-1',
        kind: 'assistant',
        text: '继续生成',
        streaming: true,
        metadata: { run_id: 'run-1', display_segment_id: 'text-1' },
      },
    ])

    expect(items).toHaveLength(4)
    expect(items[0]).toMatchObject({ tool_call_id: 'tool-1', status: 'success', output: 'persisted' })
    expect(items[1]).toMatchObject({ kind: 'reasoning', text: '先分析' })
    expect(items[2]).toMatchObject({ kind: 'token_usage', data: expect.objectContaining({ total_tokens: 20 }) })
    expect(items[3]).toMatchObject({ kind: 'assistant', text: '继续生成' })
  })

  it('重连 replay 会按 run id 合并执行摘要，避免历史耗时重复或跳变', () => {
    const items = reconcileTimelineItems([
      {
        id: 'execution_summary:run-1',
        kind: 'execution_summary',
        metadata: { run_id: 'run-1' },
        data: {
          run_id: 'run-1',
          run_started_at: '2026-08-16T09:00:00Z',
          run_finished_at: '2026-08-16T09:00:32Z',
          duration_ms: 32_000,
          status: 'completed',
        },
      },
      {
        id: 'execution_summary:run-1',
        kind: 'execution_summary',
        metadata: { run_id: 'run-1' },
        data: {
          run_id: 'run-1',
          run_started_at: '2026-08-16T09:00:00Z',
          run_finished_at: '2026-08-16T09:00:32Z',
          duration_ms: 32_000,
          status: 'completed',
        },
      },
    ])

    expect(items).toHaveLength(1)
    expect(items[0]).toMatchObject({
      kind: 'execution_summary',
      data: expect.objectContaining({ run_id: 'run-1', duration_ms: 32_000 }),
    })
  })

  it('恢复流 replay 到完成态时用最新 tool 状态更新历史卡片', () => {
    const items = reconcileTimelineItems([
      {
        id: 'tool:run-1:tool-1',
        kind: 'tool',
        tool_call_id: 'tool-1',
        tool_name: 'read',
        status: 'running',
        streaming: false,
        input: { path: 'a.md' },
        metadata: { run_id: 'run-1' },
      },
      {
        id: 'tool:run-1:tool-1',
        kind: 'tool',
        tool_call_id: 'tool-1',
        tool_name: 'read',
        status: 'success',
        streaming: false,
        input: { path: 'a.md' },
        output: 'fresh',
        metadata: { run_id: 'run-1' },
      },
    ])

    expect(items).toHaveLength(1)
    expect(items[0]).toMatchObject({ tool_call_id: 'tool-1', status: 'success', output: 'fresh' })
  })

  it('恢复流中的同一段 reasoning 继续增长时仍更新历史项而不是追加新卡片', () => {
    const base = '这是一段已经持久化的思考内容，用来模拟刷新前已经落入历史的推理文本。'
    const items = reconcileTimelineItems([
      {
        id: 'reasoning-1',
        kind: 'reasoning',
        text: base,
        streaming: false,
        metadata: { run_id: 'run-1', display_segment_id: 'reasoning-1' },
      },
      {
        id: 'reasoning-1',
        kind: 'reasoning',
        text: `${base}继续补充。`,
        streaming: true,
        metadata: { run_id: 'run-1', display_segment_id: 'reasoning-1' },
      },
    ])

    expect(items).toHaveLength(1)
    expect(items[0]).toMatchObject({ kind: 'reasoning', text: `${base}继续补充。` })
  })

  it('同一 run 中内容相同但稳定 ID 不同的正文和 reasoning 保持为独立分段', () => {
    const items = reconcileTimelineItems([
      { id: 'segment-thinking-1', kind: 'reasoning', text: '再次检查。', metadata: { run_id: 'run-1', display_segment_id: 'segment-thinking-1' } },
      { id: 'segment-text-1', kind: 'assistant', text: '继续。', metadata: { run_id: 'run-1', display_segment_id: 'segment-text-1' } },
      { id: 'segment-thinking-2', kind: 'reasoning', text: '再次检查。', metadata: { run_id: 'run-1', display_segment_id: 'segment-thinking-2' } },
      { id: 'segment-text-2', kind: 'assistant', text: '继续。', metadata: { run_id: 'run-1', display_segment_id: 'segment-text-2' } },
    ])

    expect(items.map((item) => item.metadata?.display_segment_id)).toEqual([
      'segment-thinking-1',
      'segment-text-1',
      'segment-thinking-2',
      'segment-text-2',
    ])
  })
})

async function readStream<T>(stream: ReadableStream<T>): Promise<T[]> {
  const reader = stream.getReader()
  const chunks: T[] = []
  while (true) {
    const { done, value } = await reader.read()
    if (done) return chunks
    chunks.push(value)
  }
}

function agentSendOptions() {
  return {
    messages: [{ id: 'user-1', kind: 'user' as const, text: '继续' }],
  }
}

function fragmentedEventStreamResponse(parts: string[]) {
  const encoder = new TextEncoder()
  return new Response(
    new ReadableStream<Uint8Array>({
      start(controller) {
        for (const part of parts) controller.enqueue(encoder.encode(part))
        controller.close()
      },
    }),
    { status: 200, headers: { 'Content-Type': 'text/event-stream' } },
  )
}
