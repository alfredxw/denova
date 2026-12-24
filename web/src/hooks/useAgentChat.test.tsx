import { act, renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { AgentTimelineItem, AgentTimelineTransport, AgentUIMessage, TimelineStreamEvent } from '@/lib/agent-ui'
import type { SessionMessagesPage } from '@/lib/api'
import { createProjectAgentChatClient, type AgentChatClient } from './agent-chat-client'
import { appendDataMessage, markPlanUIMessageAction } from './agent-chat-state'
import { useWritingAgentHistory } from './use-agent-history'
import { useAgentStream } from './use-agent-stream'

const PAGE: SessionMessagesPage = { messages: [{ id: 'user-1', kind: 'user', text: 'Continue' }], nextBefore: '0', hasMore: false, total: 1 }

function makeStream() {
  let controller!: ReadableStreamDefaultController<TimelineStreamEvent>
  const cancel = vi.fn()
  const stream = new ReadableStream<TimelineStreamEvent>({ start(c) { controller = c }, cancel })
  return { stream, controller, cancel }
}

function setupStream(transport: AgentTimelineTransport) {
  const options = { transport, throttle: 80, onTurnEvent: vi.fn(), onError: vi.fn(), onFinish: vi.fn() }
  return { ...renderHook(() => useAgentStream(options)), options }
}

function makeClient(overrides: Partial<AgentChatClient>): AgentChatClient {
  return {
    getSessions: vi.fn().mockResolvedValue([]), getMessagesPage: vi.fn().mockResolvedValue(PAGE),
    getActiveChatTask: vi.fn().mockResolvedValue({ active: false }), recoverChatAgentRuntime: vi.fn(),
    submitChatCommand: vi.fn(), submitQueuedChatCommand: vi.fn(), executeCommand: vi.fn().mockResolvedValue(''),
    analyzeChatContext: vi.fn(), createSession: vi.fn(), switchSession: vi.fn(), renameSession: vi.fn(),
    deleteSession: vi.fn(), answerSessionAsk: vi.fn(), cancelSessionAsk: vi.fn(), removeContextCompaction: null,
    ...overrides,
  }
}

describe('agent-chat client & state helpers', () => {
  it('binds immutable session identity, deduplicates ask cards, and marks plan action state', () => {
    expect(createProjectAgentChatClient('project-a', 'session-a').transportOptions?.scope).toEqual({ session_id: 'session-a' })

    let msgs: AgentUIMessage[] = []
    const update = (fn: (v: AgentUIMessage[]) => AgentUIMessage[]) => { msgs = fn(msgs) }
    for (const id of ['first', 'second', 'first']) appendDataMessage(update, 'data-agent-ask', { id, status: 'pending' })
    expect(msgs).toHaveLength(2)
    appendDataMessage(update, 'data-agent-ask', { id: 'first', status: 'answered' })
    expect(msgs.map((m) => m.data)).toEqual([{ id: 'first', status: 'answered' }, { id: 'second', status: 'pending' }])

    const plans: AgentUIMessage[] = [{ id: 'msg-plan', kind: 'proposed_plan', status: 'running', data: { id: 'plan-1', content: 'Outline', status: 'pending' } }]
    expect(markPlanUIMessageAction(plans, { messageId: 'msg-plan', partId: 'plan-1', partIndex: 0, type: 'proposed_plan' }, 'approved')[0])
      .toMatchObject({ kind: 'proposed_plan', status: 'success', data: { id: 'plan-1', plan_action: 'approved', status: 'success' } })
  })
})

describe('useWritingAgentHistory', () => {
  it.each(['writing', 'agent-chat'])('%s guards live streams, discards stale reads, and supports authoritative refresh', async (surface) => {
    let finish!: (p: SessionMessagesPage) => void
    const getMessagesPage = vi.fn().mockReturnValueOnce(new Promise<SessionMessagesPage>((r) => { finish = r })).mockResolvedValue(PAGE)
    const setMessages = vi.fn()
    const client = makeClient({ fixedSessionId: surface === 'agent-chat' ? 'session-1' : undefined, getMessagesPage })

    const { result, rerender } = renderHook(({ streaming }) => useWritingAgentHistory({ client, setMessages, transportStreaming: streaming }), { initialProps: { streaming: false } })
    let refresh!: Promise<void>
    act(() => { refresh = result.current.loadHistory('session-1') })
    rerender({ streaming: true })
    await act(async () => { finish(PAGE); await refresh })
    expect(setMessages).not.toHaveBeenCalled()
    await act(async () => { await result.current.loadHistory('session-1') })
    expect(getMessagesPage).toHaveBeenCalledTimes(1)

    await act(async () => { await result.current.loadHistoryAuthoritative('session-1') })
    expect(setMessages).toHaveBeenLastCalledWith(PAGE.messages)
    rerender({ streaming: false })
    await act(async () => { await result.current.loadHistory('session-1') })
    expect(getMessagesPage).toHaveBeenCalledTimes(3)

    // Superseded background read is silently discarded
    let finishStale!: (v: SessionMessagesPage) => void
    const setMsgs2 = vi.fn()
    const client2 = makeClient({ getMessagesPage: vi.fn().mockReturnValueOnce(new Promise<SessionMessagesPage>((r) => { finishStale = r })).mockResolvedValueOnce(PAGE) })
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      const h2 = renderHook(() => useWritingAgentHistory({ client: client2, setMessages: setMsgs2 }))
      let stale!: Promise<void>
      act(() => { stale = h2.result.current.loadHistory('session-1') })
      await act(async () => { await h2.result.current.loadHistoryAuthoritative('session-1') })
      await act(async () => { finishStale({ ...PAGE, messages: [] }); await stale })
      expect(setMsgs2).toHaveBeenCalledExactlyOnceWith(PAGE.messages)
      expect(errSpy).not.toHaveBeenCalled()
    } finally { errSpy.mockRestore() }
  })
})

describe('useAgentStream', () => {
  it('streams with LAN UUID fallback, keeps history intact, flushes on stop, and retracts failed attempts', async () => {
    vi.stubGlobal('crypto', { getRandomValues: crypto.getRandomValues.bind(crypto) })
    try {
      const s1 = makeStream(), s2 = makeStream()
      const sendMessages = vi.fn().mockResolvedValueOnce(s1.stream)
      const { result, options } = setupStream({ sendMessages, reconnectToStream: vi.fn().mockResolvedValue(s2.stream) })
      const history: AgentTimelineItem = { id: 'earlier', kind: 'assistant', text: 'Earlier.' }
      act(() => result.current.setMessages([history]))

      let completed!: Promise<boolean>
      await act(async () => { completed = result.current.sendMessage({ kind: 'user', text: 'Continue' }, { body: { command_id: 'cmd' } }) })
      expect(result.current.status).toBe('submitted')
      expect(sendMessages.mock.calls[0][0].messages?.[0].id).toMatch(/^[0-9a-f-]{36}$/)

      await act(async () => {
        s1.controller.enqueue({ event: 'turn.event', seq: 1, data: { event: 'agent_cycle_started', data: { operation_id: 'op-1' } } })
        s1.controller.enqueue({ event: 'item.delta', seq: 2, data: { id: 'bad', kind: 'assistant', text_delta: 'oops' } })
        s1.controller.enqueue({ event: 'item.retract', seq: 3, data: { ids: ['bad'], retry: { attempt: 1, max_attempts: 3, delay_ms: 500 } } })
      })
      expect(result.current.retryInfo).toEqual({ attempt: 1, max_attempts: 3, delay_ms: 500 })
      await act(async () => {
        s1.controller.enqueue({ event: 'item.delta', seq: 4, data: { id: 'answer', kind: 'assistant', text_delta: 'Final.' } })
        s1.controller.enqueue({ event: 'item.complete', seq: 5, data: { id: 'answer', kind: 'assistant' } })
        s1.controller.enqueue({ event: 'turn.done', seq: 6, data: { reason: 'stop' } })
        s1.controller.close()
        await completed
      })
      expect(result.current.messages[0]).toBe(history)
      expect(result.current.messages.at(-1)).toMatchObject({ id: 'answer', text: 'Final.', streaming: false })
      expect(result.current.completion).toBe('terminal')
      expect(result.current.retryInfo).toBeNull()
      expect(options.onTurnEvent).toHaveBeenCalledOnce()
      expect(options.onFinish).toHaveBeenCalledOnce()
    } finally { vi.unstubAllGlobals() }
  })

  it('handles stop+reconnect, unmount cancellation, failed reconnects, and terminal error events', async () => {
    const first = makeStream(), second = makeStream()
    const h1 = setupStream({ sendMessages: vi.fn().mockResolvedValue(first.stream), reconnectToStream: vi.fn().mockResolvedValue(second.stream) })
    let sending!: Promise<boolean>, resumed!: Promise<boolean>
    await act(async () => { sending = h1.result.current.sendMessage({ kind: 'user', text: '' }) })
    await act(async () => { first.controller.enqueue({ event: 'item.delta', seq: 1, data: { id: 'p', kind: 'assistant', text_delta: 'Before' } }) })
    await act(async () => { h1.result.current.stop(); await sending })
    const partial = h1.result.current.messages.at(-1)
    expect(partial).toMatchObject({ id: 'p', text: 'Before', streaming: false })
    expect(first.cancel).toHaveBeenCalledOnce()
    await act(async () => { resumed = h1.result.current.resumeStream() })
    await act(async () => { second.controller.enqueue({ event: 'item.delta', seq: 2, data: { id: 'c', kind: 'assistant', text_delta: 'After' } }); second.controller.close(); await resumed })
    expect(h1.result.current.messages.at(-2)).toBe(partial)

    // Unmount cancels late reconnect
    const late = makeStream()
    let resolveLate!: (s: ReadableStream<TimelineStreamEvent>) => void
    const h2 = setupStream({ sendMessages: vi.fn(), reconnectToStream: vi.fn().mockReturnValue(new Promise((r) => { resolveLate = r })) })
    act(() => { resumed = h2.result.current.resumeStream() })
    h2.unmount()
    await act(async () => { resolveLate(late.stream); await resumed })
    expect(late.cancel).toHaveBeenCalledOnce(); expect(h2.options.onFinish).not.toHaveBeenCalled()

    // Failed reconnect reports error without finishing
    const failure = Object.assign(new Error('Refresh'), { code: 'agent_runtime.rehydrate_required', status: 409 })
    const h3 = setupStream({ sendMessages: vi.fn(), reconnectToStream: vi.fn().mockRejectedValue(failure) })
    let attached = true
    await act(async () => { attached = await h3.result.current.resumeStream() })
    expect(attached).toBe(false); expect(h3.result.current.status).toBe('error'); expect(h3.options.onError).toHaveBeenCalledExactlyOnceWith(failure); expect(h3.options.onFinish).not.toHaveBeenCalled()

    // Terminal error event fails cleanly without console.error
    const errStream = makeStream()
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      const h4 = setupStream({ sendMessages: vi.fn().mockResolvedValue(errStream.stream), reconnectToStream: vi.fn() })
      await act(async () => { sending = h4.result.current.sendMessage({ kind: 'user', text: '' }) })
      await act(async () => {
        errStream.controller.enqueue({ event: 'turn.event', seq: 1, data: { event: 'error', data: { terminal: true, message: 'model_too_large' } } })
        await sending
      })
      expect(h4.result.current.status).toBe('error'); expect(h4.options.onFinish).toHaveBeenCalledOnce(); expect(errSpy).not.toHaveBeenCalled()
    } finally { errSpy.mockRestore() }
  })
})
