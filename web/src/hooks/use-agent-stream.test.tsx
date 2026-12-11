import { act, renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { AgentTimelineItem, AgentTimelineTransport, TimelineStreamEvent } from '@/lib/agent-ui'
import { useAgentStream } from './use-agent-stream'

function connection() {
  let controller!: ReadableStreamDefaultController<TimelineStreamEvent>
  const cancel = vi.fn()
  const stream = new ReadableStream<TimelineStreamEvent>({ start(value) { controller = value }, cancel })
  return { stream, controller, cancel }
}

function setup(transport: AgentTimelineTransport) {
  const options = { transport, throttle: 80, onTurnEvent: vi.fn(), onError: vi.fn(), onFinish: vi.fn() }
  return { ...renderHook(() => useAgentStream(options)), options }
}

describe('Agent display connection', () => {
  it('renders and streams over LAN HTTP without crypto.randomUUID', async () => {
    vi.stubGlobal('crypto', { getRandomValues: crypto.getRandomValues.bind(crypto) })
    try {
      const active = connection()
      const sendMessages = vi.fn().mockResolvedValue(active.stream)
      const transport: AgentTimelineTransport = { sendMessages, reconnectToStream: vi.fn() }
      const { result, options } = setup(transport)
      let completed!: Promise<boolean>
      await act(async () => { completed = result.current.sendMessage({ kind: 'user', text: 'Continue' }) })
      await act(async () => {
        active.controller.enqueue({ event: 'item.delta', seq: 1, data: { id: 'answer', kind: 'assistant', text_delta: 'LAN response' } })
        active.controller.enqueue({ event: 'item.complete', seq: 2, data: { id: 'answer', kind: 'assistant' } })
        active.controller.enqueue({ event: 'turn.done', seq: 3, data: { reason: 'stop' } })
        active.controller.close()
        await completed
      })
      const submitted = sendMessages.mock.calls[0][0]
      expect(submitted.messages?.[0].id).toMatch(/^[0-9a-f-]{36}$/)
      expect(result.current.messages.at(-1)).toMatchObject({ id: 'answer', kind: 'assistant', text: 'LAN response', streaming: false })
      expect(result.current.completion).toBe('terminal')
      expect(options.onError).not.toHaveBeenCalled()
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('keeps history intact through submission, turn events and final text', async () => {
    const active = connection()
    const sendMessages = vi.fn().mockResolvedValue(active.stream)
    const transport: AgentTimelineTransport = { sendMessages, reconnectToStream: vi.fn() }
    const { result, options } = setup(transport)
    const history: AgentTimelineItem = { id: 'earlier', kind: 'assistant', text: 'Earlier answer.' }
    act(() => result.current.setMessages([history]))
    let completed!: Promise<boolean>
    await act(async () => { completed = result.current.sendMessage({ kind: 'user', text: 'Continue' }, { body: { command_id: 'command' } }) })
    expect(result.current.status).toBe('submitted')
    expect(sendMessages.mock.calls[0][0]).toMatchObject({ body: { command_id: 'command' }, messages: [{ kind: 'user', text: 'Continue' }] })
    await act(async () => {
      active.controller.enqueue({ event: 'turn.event', seq: 1, data: { event: 'agent_cycle_started', data: { operation_id: 'op-1' } } })
      active.controller.enqueue({ event: 'item.delta', seq: 2, data: { id: 'answer', kind: 'assistant', text_delta: 'New answer.' } })
      active.controller.enqueue({ event: 'turn.done', seq: 3, data: { reason: 'stop' } })
      active.controller.close()
      await completed
    })
    expect(result.current.messages[0]).toBe(history)
    expect(result.current.messages).toHaveLength(3)
    expect(result.current.messages[2]).toMatchObject({ id: 'answer', kind: 'assistant', text: 'New answer.', streaming: false })
    expect(result.current.status).toBe('ready')
    expect(options.onTurnEvent).toHaveBeenCalledOnce()
    expect(options.onFinish).toHaveBeenCalledOnce()
    expect(options.onError).not.toHaveBeenCalled()
  })

  it('flushes partial text on stop and resumes without changing the previous answer', async () => {
    const first = connection()
    const second = connection()
    const { result, options } = setup({ sendMessages: vi.fn().mockResolvedValue(first.stream), reconnectToStream: vi.fn().mockResolvedValue(second.stream) })
    let sending!: Promise<boolean>
    await act(async () => { sending = result.current.sendMessage({ kind: 'user', text: '' }) })
    await act(async () => {
      first.controller.enqueue({ event: 'item.delta', seq: 1, data: { id: 'partial', kind: 'assistant', text_delta: 'Before stop' } })
    })
    await act(async () => { result.current.stop(); await sending })
    const partial = result.current.messages.at(-1)
    expect(partial).toMatchObject({ id: 'partial', kind: 'assistant', text: 'Before stop', streaming: false })
    expect(first.cancel).toHaveBeenCalledOnce()
    let resumed!: Promise<boolean>
    await act(async () => { resumed = result.current.resumeStream() })
    await act(async () => {
      second.controller.enqueue({ event: 'item.delta', seq: 2, data: { id: 'continued', kind: 'assistant', text_delta: 'After reconnect' } })
      second.controller.close()
      await resumed
    })
    expect(result.current.messages.at(-2)).toBe(partial)
    expect(result.current.messages.at(-1)).toMatchObject({ id: 'continued', kind: 'assistant', text: 'After reconnect', streaming: false })
    expect(options.onError).not.toHaveBeenCalled()
  })

  it('cancels a late reconnect after unmount without publishing or finishing', async () => {
    const active = connection()
    let resolve!: (stream: ReadableStream<TimelineStreamEvent>) => void
    const pending = new Promise<ReadableStream<TimelineStreamEvent>>(done => { resolve = done })
    const { result, unmount, options } = setup({ sendMessages: vi.fn(), reconnectToStream: vi.fn().mockReturnValue(pending) })
    let resumed!: Promise<boolean>
    act(() => { resumed = result.current.resumeStream() })
    unmount()
    await act(async () => { resolve(active.stream); await resumed })
    expect(active.cancel).toHaveBeenCalledOnce()
    expect(options.onFinish).not.toHaveBeenCalled()
    expect(options.onError).not.toHaveBeenCalled()
  })

  it('preserves the display status until a reconnect returns an accepted stream', async () => {
    const active = connection()
    let resolve!: (stream: ReadableStream<TimelineStreamEvent>) => void
    const pending = new Promise<ReadableStream<TimelineStreamEvent>>(done => { resolve = done })
    const { result, options } = setup({ sendMessages: vi.fn(), reconnectToStream: vi.fn().mockReturnValue(pending) })
    let resumed!: Promise<boolean>
    await act(async () => { resumed = result.current.resumeStream() })
    expect(result.current.status).toBe('ready')
    await act(async () => { resolve(active.stream) })
    expect(result.current.status).toBe('streaming')
    await act(async () => { active.controller.close(); await resumed })
    expect(result.current.status).toBe('ready')
    expect(options.onFinish).toHaveBeenCalledOnce()
  })

  it('reports a failed reconnect without finishing a response that never attached', async () => {
    const failure = Object.assign(new Error('Refresh the active projection'), { code: 'agent_runtime.rehydrate_required', status: 409 })
    const { result, options } = setup({ sendMessages: vi.fn(), reconnectToStream: vi.fn().mockRejectedValue(failure) })
    let attached = true
    await act(async () => { attached = await result.current.resumeStream() })
    expect(attached).toBe(false)
    expect(result.current.status).toBe('error')
    expect(result.current.error).toBe(failure)
    expect(options.onError).toHaveBeenCalledExactlyOnceWith(failure)
    expect(options.onFinish).not.toHaveBeenCalled()
    expect(result.current.messages).toEqual([])
  })

  it('reports a terminal stream error through its owner without logging a browser exception', async () => {
    const active = connection()
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      const { result, options } = setup({ sendMessages: vi.fn().mockResolvedValue(active.stream), reconnectToStream: vi.fn() })
      let sending!: Promise<boolean>
      await act(async () => { sending = result.current.sendMessage({ kind: 'user', text: '' }) })
      await act(async () => {
        active.controller.enqueue({
          event: 'turn.event',
          seq: 1,
          data: {
            event: 'error',
            data: { terminal: true, code: 'agent_runtime.model_request_too_large', message: 'agent_runtime.model_request_too_large' },
          },
        })
        await sending
      })
      expect(result.current.status).toBe('error')
      expect(options.onTurnEvent).toHaveBeenCalledOnce()
      expect(options.onError).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ message: 'agent_runtime.model_request_too_large' }))
      expect(options.onFinish).toHaveBeenCalledOnce()
      expect(consoleError).not.toHaveBeenCalled()
    } finally {
      consoleError.mockRestore()
    }
  })

  it('retracts failed attempt items and clears retry state once recovery output arrives', async () => {
    const active = connection()
    const { result } = setup({ sendMessages: vi.fn().mockResolvedValue(active.stream), reconnectToStream: vi.fn() })
    let sending!: Promise<boolean>
    await act(async () => { sending = result.current.sendMessage({ kind: 'user', text: 'Retry test' }) })
    await act(async () => {
      active.controller.enqueue({ event: 'item.delta', seq: 1, data: { id: 'draft-1', kind: 'assistant', text_delta: 'bad' } })
      active.controller.enqueue({
        event: 'item.retract',
        seq: 2,
        data: { ids: ['draft-1'], retry: { attempt: 1, max_attempts: 3, delay_ms: 500 } },
      })
    })
    expect(result.current.retryInfo).toEqual({ attempt: 1, max_attempts: 3, delay_ms: 500 })
    await act(async () => {
      active.controller.enqueue({ event: 'item.delta', seq: 3, data: { id: 'draft-2', kind: 'assistant', text_delta: 'good' } })
      active.controller.enqueue({ event: 'turn.done', seq: 4, data: { reason: 'stop' } })
      active.controller.close()
      await sending
    })
    expect(result.current.retryInfo).toBeNull()
    expect(result.current.messages.map(item => [item.id, item.text])).toEqual([
      [expect.any(String), 'Retry test'],
      ['draft-2', 'good'],
    ])
  })
})
