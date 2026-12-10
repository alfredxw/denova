import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { buildAgentMessageViews, type AgentMessageView } from '@/lib/agent-message-view'
import { AgentChatConversationTab, type AgentChatConversationTabProps } from './AgentChatConversationTab'

const chat = vi.hoisted(() => ({
  isStreaming: true,
  isExecutionActive: false,
  loadSessions: vi.fn().mockResolvedValue([]),
  loadHistory: vi.fn().mockResolvedValue(undefined),
  resumeActiveChat: vi.fn().mockResolvedValue(undefined),
  send: vi.fn().mockResolvedValue(true),
}))

const apiMocks = vi.hoisted(() => ({
  branchAgentChatSession: vi.fn(),
  notifyAgentChatProjectUpdated: vi.fn(),
}))

vi.mock('@/hooks/useAgentChat', () => ({ useAgentChat: () => chat }))
vi.mock('@/hooks/agent-chat-client', () => ({ createProjectAgentChatClient: () => ({}) }))
vi.mock('./api', () => ({
  branchAgentChatSession: apiMocks.branchAgentChatSession,
  notifyAgentChatProjectUpdated: apiMocks.notifyAgentChatProjectUpdated,
}))
vi.mock('@/components/Chat/AgentPanel', () => ({
  AgentPanel: ({ onCreateBranch }: { onCreateBranch?: (view: AgentMessageView) => void }) => {
    const view = buildAgentMessageViews([{
      id: 'a-1', role: 'assistant',
      metadata: { canonical_message_id: 'agent-message-1', display_phase: 'final' },
      parts: [{ type: 'text', text: 'Completed reply', state: 'done' }],
    }])[0]
    return onCreateBranch ? <button type="button" onClick={() => onCreateBranch(view)}>branch reply</button> : null
  },
}))

afterEach(() => {
  cleanup()
  apiMocks.branchAgentChatSession.mockReset()
  apiMocks.notifyAgentChatProjectUpdated.mockReset()
})

it('waits for the startup recovery probe before sending an initial instruction exactly once', async () => {
  const consumed = vi.fn()
  const props: AgentChatConversationTabProps = {
    projectId: 'project', projectType: 'general', workspace: '/project', sessionId: 'session', active: true,
    composerSettings: {} as AgentChatConversationTabProps['composerSettings'], tellers: [], imagePresets: [],
    pendingAction: { id: 'initial', message: 'Develop this extension', displayMessage: 'Develop this extension' },
    onPendingActionConsumed: consumed,
    onCreateSession: vi.fn(),
  }
  const { rerender } = render(<AgentChatConversationTab {...props} />)
  await waitFor(() => expect(chat.resumeActiveChat).toHaveBeenCalledWith('session'))
  expect(chat.send).not.toHaveBeenCalled()
  expect(consumed).not.toHaveBeenCalled()

  chat.isStreaming = false
  rerender(<AgentChatConversationTab {...props} pendingAction={{ ...props.pendingAction! }} />)
  await waitFor(() => expect(consumed).toHaveBeenCalledWith('initial'))
  expect(chat.send).toHaveBeenCalledWith('Develop this extension', expect.objectContaining({ displayMessage: 'Develop this extension' }))
  rerender(<AgentChatConversationTab {...props} pendingAction={{ ...props.pendingAction! }} />)
  expect(chat.send).toHaveBeenCalledTimes(1)
})

it('branches from a canonical assistant reply once and notifies the host', async () => {
  chat.isStreaming = false
  const branchedSession = {
    id: 'session-branch-1',
    title: 'Original (Branch)',
    created_at: '2026-12-10T12:00:00Z',
    updated_at: '2026-12-10T12:00:00Z',
    message_count: 2,
    running: false,
    active: false,
  }
  let resolveBranch!: (session: typeof branchedSession) => void
  apiMocks.branchAgentChatSession.mockImplementation(() => new Promise((resolve) => { resolveBranch = resolve }))
  const onBranchSession = vi.fn()
  render(
    <AgentChatConversationTab
      projectId="project-1"
      projectType="general"
      workspace="/project"
      sessionId="session-1"
      active
      composerSettings={{} as AgentChatConversationTabProps['composerSettings']}
      tellers={[]}
      imagePresets={[]}
      onCreateSession={vi.fn()}
      onBranchSession={onBranchSession}
    />,
  )

  const button = screen.getByRole('button', { name: 'branch reply' })
  fireEvent.click(button)
  // Duplicate click while in flight is ignored.
  fireEvent.click(button)
  expect(apiMocks.branchAgentChatSession).toHaveBeenCalledTimes(1)
  expect(apiMocks.branchAgentChatSession).toHaveBeenCalledWith('project-1', 'session-1', 'agent-message-1')

  resolveBranch(branchedSession)
  await waitFor(() => expect(onBranchSession).toHaveBeenCalledWith(branchedSession))
  expect(apiMocks.notifyAgentChatProjectUpdated).toHaveBeenCalledWith('project-1')
})
