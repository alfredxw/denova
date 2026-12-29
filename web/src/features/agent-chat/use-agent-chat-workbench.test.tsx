import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { publishConversationState, readConversationState } from './conversation-state-store'
import { tabKey } from './tab-state'
import { useAgentChatWorkbench } from './use-agent-chat-workbench'

const apiMocks = vi.hoisted(() => ({
  AGENT_CHAT_PROJECT_UPDATED_EVENT: 'nova:agent-chat-project-updated',
  createAgentChatSession: vi.fn(),
  deleteAgentChatSession: vi.fn(),
  getAgentChatActivity: vi.fn().mockResolvedValue([]),
  getAgentChatProjects: vi.fn().mockResolvedValue([
    {
      id: 'proj-1',
      name: 'Project 1',
      path: '/tmp/proj-1',
      type: 'general' as const,
      status: 'ready' as const,
      sessions: [{ id: 'sess-1', title: 'Session 1', created_at: '2026-12-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z', message_count: 1, running: false, active: true }],
      total: 1,
    },
  ]),
  renameAgentChatSession: vi.fn(),
}))

vi.mock('./api', () => apiMocks)
vi.mock('./terminal/api', () => ({
  closeTerminalSession: vi.fn().mockResolvedValue(undefined),
  getTerminalRuntimeStatus: vi.fn().mockResolvedValue({ available: false, profiles: [] }),
  terminalTabLabel: vi.fn(() => 'Shell'),
}))

beforeEach(() => {
  window.localStorage.clear()
})

afterEach(() => {
  vi.clearAllMocks()
})

it('clears cached conversation state when closing agent tabs', async () => {
  const { result, unmount } = renderHook(() => useAgentChatWorkbench())
  await waitFor(() => expect(result.current.projectsLoading).toBe(false))

  const tab = { kind: 'agent' as const, id: 'tab-1', projectId: 'proj-1', workspace: '/tmp/proj-1', group: 'primary' as const, sessionId: 'sess-1' }
  act(() => {
    result.current.openTab(tab)
  })
  const key = tabKey('proj-1', 'tab-1')
  publishConversationState(key, {
    sessionId: 'sess-1',
    messages: [{ id: 'm1', kind: 'assistant', text: 'Large transcript payload' }],
    isStreaming: false,
  })
  expect(readConversationState(key).messages).toHaveLength(1)

  await act(async () => {
    await result.current.closeTabs('proj-1', ['tab-1'])
  })

  expect(readConversationState(key).sessionId).toBe('')
  expect(readConversationState(key).messages).toHaveLength(0)

  const initialCalls = apiMocks.getAgentChatProjects.mock.calls.length
  act(() => {
    window.dispatchEvent(new CustomEvent(apiMocks.AGENT_CHAT_PROJECT_UPDATED_EVENT, { detail: { projectId: 'proj-1' } }))
  })
  await waitFor(() => expect(apiMocks.getAgentChatProjects.mock.calls.length).toBeGreaterThan(initialCalls))
  unmount()
})
