import { act, renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { SessionMessagesPage } from '@/lib/api'
import type { AgentChatClient } from './agent-chat-client'
import { useWritingAgentHistory } from './use-agent-history'

const page: SessionMessagesPage = {
  messages: [{ id: 'user-1', kind: 'user', text: 'Continue' }],
  nextBefore: '0', hasMore: false, total: 1,
}

function makeClient(overrides: Partial<AgentChatClient>): AgentChatClient {
  return {
    getSessions: vi.fn().mockResolvedValue([]),
    getMessagesPage: vi.fn().mockResolvedValue(page),
    getActiveChatTask: vi.fn().mockResolvedValue({ active: false }),
    recoverChatAgentRuntime: vi.fn(),
    submitChatCommand: vi.fn(),
    submitQueuedChatCommand: vi.fn(),
    executeCommand: vi.fn().mockResolvedValue(''),
    analyzeChatContext: vi.fn(),
    createSession: vi.fn(),
    switchSession: vi.fn(),
    renameSession: vi.fn(),
    deleteSession: vi.fn(),
    answerSessionAsk: vi.fn(),
    cancelSessionAsk: vi.fn(),
    removeContextCompaction: null,
    ...overrides,
  }
}

describe.each(['writing', 'agent-chat'])('%s history refresh', (surface) => {
  it('preserves live approval events when a history response arrives after streaming starts', async () => {
    let finishHistory!: (page: SessionMessagesPage) => void
    const pending = new Promise<SessionMessagesPage>((resolve) => { finishHistory = resolve })
    const getMessagesPage = vi.fn().mockReturnValue(pending)
    const setMessages = vi.fn()
    const client = makeClient({ fixedSessionId: surface === 'agent-chat' ? 'session-1' : undefined, getMessagesPage })
    const { result, rerender } = renderHook(({ transportStreaming }) => (
      useWritingAgentHistory({ client, setMessages, transportStreaming })
    ), { initialProps: { transportStreaming: false } })

    let refresh!: Promise<void>
    act(() => { refresh = result.current.loadHistory('session-1') })
    rerender({ transportStreaming: true })
    await act(async () => {
      finishHistory(page)
      await refresh
    })
    expect(setMessages).not.toHaveBeenCalled()

    await act(async () => { await result.current.loadHistory('session-1') })
    expect(getMessagesPage).toHaveBeenCalledTimes(1)
  })

  it('discards a superseded background read without reporting a conversation failure', async () => {
    let finish!: (value: SessionMessagesPage) => void
    const pending = new Promise<SessionMessagesPage>(resolve => { finish = resolve })
    const setMessages = vi.fn()
    const getMessagesPage = vi.fn().mockReturnValueOnce(pending).mockResolvedValueOnce(page)
    const client = makeClient({ getMessagesPage })
    const error = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      const { result } = renderHook(() => useWritingAgentHistory({ client, setMessages }))
      let stale!: Promise<void>
      act(() => { stale = result.current.loadHistory('session-1') })
      await act(async () => { await result.current.loadHistoryAuthoritative('session-1') })
      await act(async () => { finish({ ...page, messages: [] }); await stale })
      expect(setMessages).toHaveBeenCalledExactlyOnceWith(page.messages)
      expect(error).not.toHaveBeenCalled()
    } finally { error.mockRestore() }
  })

  it('allows explicit recovery and idle refreshes to replace history', async () => {
    const getMessagesPage = vi.fn().mockResolvedValue(page)
    const setMessages = vi.fn()
    const client = makeClient({ fixedSessionId: surface === 'agent-chat' ? 'session-1' : undefined, getMessagesPage })
    const { result, rerender } = renderHook(({ transportStreaming }) => (
      useWritingAgentHistory({ client, setMessages, transportStreaming })
    ), { initialProps: { transportStreaming: true } })

    await act(async () => { await result.current.loadHistoryAuthoritative('session-1') })
    expect(setMessages).toHaveBeenLastCalledWith(page.messages)
    rerender({ transportStreaming: false })
    await act(async () => { await result.current.loadHistory('session-1') })
    expect(getMessagesPage).toHaveBeenCalledTimes(2)
    expect(setMessages).toHaveBeenLastCalledWith(page.messages)
  })
})
