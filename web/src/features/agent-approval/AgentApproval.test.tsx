import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ConversationConfigController, ConversationConfigSnapshot } from '@/features/conversation-config/types'
import type { AgentApprovalMode, LayeredSettings } from '@/features/settings/types'
import { AgentApprovalModeMenu } from './AgentApprovalModeMenu'
import { AgentApprovalProvider, useAgentApprovalMode } from './AgentApprovalProvider'

const fetchSettings = vi.fn()
const updateAgentApprovalMode = vi.fn()
vi.mock('@/features/settings/api', () => ({
  fetchSettings: (...args: unknown[]) => fetchSettings(...args),
  patchSettings: (_layer: string, changes: { agent_approval_mode?: AgentApprovalMode }) => updateAgentApprovalMode(changes.agent_approval_mode),
}))

const makeController = (snapshot: Partial<ConversationConfigSnapshot>, patch = vi.fn().mockResolvedValue(true)): ConversationConfigController => ({
  snapshot: { agent_kind: 'ide', profile_id: 'default', thinking_level: 'medium', approval_mode: 'ask', revision: 1, ...snapshot },
  initialized: true, loading: false, saving: false, error: null, patch, reload: vi.fn().mockResolvedValue(null),
})

const settingsSnapshot = (userMode?: AgentApprovalMode): LayeredSettings => ({
  default: { agent_approval_mode: 'write' }, global: {}, user: userMode ? { agent_approval_mode: userMode } : {}, workspace: {},
  effective: { agent_approval_mode: userMode || 'write' },
  paths: { denova_dir: '/tmp', nova_dir: '/tmp', user_config: '/tmp/config.toml', workspace_config: '' },
  resolved_agent_tool_manifests: {}, resolved_agent_contexts: {},
})

function ModeProbe() {
  const approval = useAgentApprovalMode()
  return <span data-testid="mode">{approval.mode}:{String(approval.initialized)}</span>
}

describe('AgentApprovalModeMenu', () => {
  it.each(['claude', 'grok', 'antigravity'] as const)('does not offer Native permissions for %s runtime', (engine) => {
    const runtime = engine === 'claude' ? { kind: engine, claude: { model: 'm' } }
      : engine === 'grok' ? { kind: engine, grok: { model: 'm' } } : { kind: engine, antigravity: { model: 'm' } }
    const controller = makeController({ runtime })
    render(<AgentApprovalModeMenu runActive={false} conversationConfig={controller} />)
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
    expect(controller.patch).not.toHaveBeenCalled()
  })

  it.each([false, true])('shows Codex permissions (runActive=%s)', async (active) => {
    const user = userEvent.setup()
    const controller = makeController({ revision: 2, runtime: { kind: 'codex', codex: { model: 'test-model', effort: 'high' } } })
    render(<AgentApprovalModeMenu runActive={active} conversationConfig={controller} />)
    await user.click(screen.getByRole('button', { name: /工作区写入/ }))
    const readOnly = screen.getByRole('menuitem', { name: /^只读/ })
    if (active) {
      expect(readOnly).toHaveAttribute('data-disabled')
      expect(screen.getByText('请先停止当前运行，再修改权限。')).toBeVisible()
    } else {
      await user.click(readOnly)
      expect(controller.patch).toHaveBeenCalledWith({ codex: { model: 'test-model', effort: 'high', sandbox: 'read-only' } })
    }
  })

  it('saves a next-turn safety mode while a model turn is active', async () => {
    const user = userEvent.setup()
    const controller = makeController({ approval_mode: 'write' })
    render(<AgentApprovalModeMenu runActive conversationConfig={controller} />)
    await user.click(screen.getByRole('button', { name: /Agent 安全模式/ }))
    expect(screen.getByText('已开始的模型轮次保持当前安全模式；修改从下一模型轮次生效。')).toBeVisible()
    const fullAccess = screen.getByRole('menuitem', { name: /Full access/ })
    expect(fullAccess).toBeEnabled()
    await user.click(fullAccess)
    expect(controller.patch).toHaveBeenCalledWith({ approval_mode: 'full_access' })
  })
})

describe('AgentApprovalProvider', () => {
  beforeEach(() => { fetchSettings.mockReset(); updateAgentApprovalMode.mockReset() })

  it.each([
    ['uses effective Write default without prompting', () => fetchSettings.mockResolvedValue(settingsSnapshot(undefined)), 'write:true'],
    ['keeps an existing explicit user mode without prompting', () => fetchSettings.mockResolvedValue(settingsSnapshot('ask')), 'ask:true'],
    ['falls back to Ask when settings loading fails', () => fetchSettings.mockRejectedValueOnce(new Error('offline')), 'ask:true'],
  ])('%s', async (_name, setup, expected) => {
    setup()
    render(<AgentApprovalProvider><ModeProbe /></AgentApprovalProvider>)
    await waitFor(() => expect(screen.getByTestId('mode')).toHaveTextContent(expected))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(updateAgentApprovalMode).not.toHaveBeenCalled()
  })
})
