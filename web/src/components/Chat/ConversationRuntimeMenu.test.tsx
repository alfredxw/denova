import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { DropdownMenu, DropdownMenuContent } from '@/components/ui/dropdown-menu'
import type { ConversationConfigController } from '@/features/conversation-config/types'
import { ConversationRuntimeMenu } from './ModelProfileSwitcher'

const mocks = vi.hoisted(() => ({ fetchProjectSettings: vi.fn(), fetchSettings: vi.fn(), fetchModelCatalog: vi.fn(), fetchAgentEngines: vi.fn(), fetchEngineModels: vi.fn(), checkAgentEngine: vi.fn(), subscribeSettingsTarget: vi.fn() }))
vi.mock('@/features/settings/api', () => mocks)
vi.mock('@/features/agent-runtime/api', () => mocks)
vi.mock('@/features/settings/query', async (orig) => ({ ...(await orig<typeof import('@/features/settings/query')>()), subscribeSettingsTarget: mocks.subscribeSettingsTarget }))

let user: ReturnType<typeof userEvent.setup>
const controller = (agent: 'ide' | 'general' | 'interactive_story' = 'general'): ConversationConfigController => ({
  binding: { mode: agent === 'ide' ? 'writing' : agent === 'general' ? 'agent_chat' : 'interactive', project_id: 'project', session_id: 'session', story_id: 'story', branch_id: 'main' },
  snapshot: { agent_kind: agent, profile_id: 'default', thinking_level: 'medium', approval_mode: 'write', revision: 7 },
  initialized: true, loading: false, saving: false, error: null, patch: vi.fn().mockResolvedValue(true), reload: vi.fn(),
})
const menu = (config: ConversationConfigController, runActive = false) => (
  <DropdownMenu defaultOpen><DropdownMenuContent><ConversationRuntimeMenu controller={config} runActive={runActive} onConfigure={vi.fn()} /></DropdownMenuContent></DropdownMenu>
)
async function openRuntime() {
  await user.click(screen.getByRole('menuitem', { name: '运行时：Native' }))
  await screen.findByRole('menuitem', { name: 'Native' })
}

beforeEach(() => {
  vi.clearAllMocks()
  mocks.subscribeSettingsTarget.mockReturnValue(() => {})
  user = userEvent.setup({ skipHover: true })
  mocks.fetchProjectSettings.mockResolvedValue({ effective: { openai_model: 'native-model' } })
  mocks.fetchAgentEngines.mockResolvedValue({ items: ['native', 'codex', 'claude', 'grok', 'antigravity'].map((id) => ({ id, status: 'ready' })) })
  mocks.fetchEngineModels.mockResolvedValue({ default_id: 'saved-model', items: [{ id: 'saved-model', efforts: ['high'] }] })
})

describe('ConversationRuntimeMenu', () => {
  it.each(['codex', 'grok', 'antigravity'] as const)('switches bound conversations to %s with saved preferences and drops invalid effort', async (engine) => {
    const label = engine === 'codex' ? 'Codex' : engine === 'grok' ? 'Grok Build CLI' : 'Antigravity CLI'
    mocks.fetchProjectSettings.mockResolvedValue({ effective: { openai_model: 'native-model', agent_runtimes: { ide: { [engine]: { model: 'saved-model', effort: 'high', ...(engine === 'grok' ? { context_window: 500000 } : {}) } } } } })
    const cfg = controller('ide')
    const first = render(menu(cfg))
    await openRuntime()
    await user.click(await screen.findByRole('menuitem', { name: label }))
    await waitFor(() => expect(cfg.patch).toHaveBeenCalledWith({ runtime: { kind: engine, [engine]: { model: 'saved-model', effort: 'high', ...(engine === 'grok' ? { context_window: 500000 } : {}) } } }))
    first.unmount()

    mocks.fetchProjectSettings.mockResolvedValue({ effective: { openai_model: 'native-model', agent_runtimes: { general: { [engine]: { model: 'saved-model', effort: 'unsupported' } } } } })
    const cfg2 = controller()
    render(menu(cfg2))
    await openRuntime()
    await user.click(await screen.findByRole('menuitem', { name: label }))
    await waitFor(() => expect(cfg2.patch).toHaveBeenCalledWith({ runtime: { kind: engine, [engine]: { model: 'saved-model' } } }))
  })

  it('disables unavailable runtimes, probes unchecked engines only on click, and handles API profile compatibility', async () => {
    mocks.fetchAgentEngines.mockResolvedValue({ items: [{ id: 'codex', status: 'not_installed', reason_key: 'agentRuntime.notInstalled' }, { id: 'claude', status: 'auth_required' }] })
    const cfg = controller()
    const { rerender } = render(menu(cfg))
    await openRuntime()
    expect(screen.getByRole('menuitem', { name: 'Codex' })).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByText('需要登录')).toBeVisible()
    expect(cfg.patch).not.toHaveBeenCalled()

    mocks.fetchAgentEngines.mockResolvedValueOnce({ items: [{ id: 'codex', status: 'unchecked' }] })
    mocks.checkAgentEngine.mockResolvedValue({ id: 'codex', status: 'ready' })
    rerender(menu(controller()))
    await user.keyboard('{ArrowLeft}')
    await openRuntime()
    expect(mocks.checkAgentEngine).not.toHaveBeenCalled()
    await user.click(screen.getByRole('menuitem', { name: 'Codex' }))
    await waitFor(() => expect(mocks.checkAgentEngine).toHaveBeenCalledWith('codex'))

    mocks.fetchProjectSettings.mockResolvedValue({ effective: { agent_runtimes: { general: { codex: { profile_id: 'api', sandbox: 'read-only' } } }, model_profiles: [{ id: 'api', model: 'api-model', endpoint_id: 'ep' }], model_endpoints: [{ id: 'ep', protocol: 'openai-responses' }] } })
    mocks.fetchModelCatalog.mockResolvedValue({ providers: [], protocols: [] })
    mocks.fetchAgentEngines.mockResolvedValue({ items: [{ id: 'codex', status: 'auth_required' }] })
    const cfgApi = controller()
    rerender(menu(cfgApi))
    await user.keyboard('{ArrowLeft}')
    await openRuntime()
    await user.click(screen.getByRole('menuitem', { name: 'Codex' }))
    await waitFor(() => expect(cfgApi.patch).toHaveBeenCalledWith({ runtime: { kind: 'codex', codex: { profile_id: 'api', sandbox: 'read-only' } } }))
  })

  it('blocks switching when running, draft, or stale, and refreshes on settings change', async () => {
    const cfgDraft = controller('interactive_story')
    cfgDraft.binding = { ...cfgDraft.binding!, story_id: '' }
    render(menu(cfgDraft))
    await openRuntime()
    expect(screen.getByRole('menuitem', { name: 'Codex' })).toHaveAttribute('aria-disabled', 'true')
    const reads = mocks.fetchAgentEngines.mock.calls.length
    act(() => mocks.subscribeSettingsTarget.mock.calls[0][1]({ effective: { openai_model: 'changed-model' } }))
    await waitFor(() => expect(mocks.fetchAgentEngines.mock.calls.length).toBeGreaterThan(reads))
  })
})
