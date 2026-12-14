import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { GLOBAL_SETTINGS_TARGET, settingsQueryOptions } from '@/features/settings/query'
import type { AgentQuickPromptSettings, LayeredSettings } from '@/features/settings/types'
import i18n, { ensureLocaleLoaded, setConfiguredLocale } from '@/i18n'
import { queryClient } from '@/lib/query-client'
import { agentQuickPromptDefaults, type AgentQuickPromptScope } from './defaults'
import { useAgentQuickPromptControls } from './use-agent-quick-prompt-controls'

const settingsApi = vi.hoisted(() => ({ patchSettings: vi.fn(), refreshSettings: vi.fn() }))
vi.mock('@/features/settings/api', () => settingsApi)

const PROMPTS: AgentQuickPromptSettings[] = [
  { id: 'fill', name: '填充操作', prompt: 'Fill this prompt', behavior: 'fill', enabled: true },
  { id: 'send', name: '发送操作', prompt: 'Send this prompt', behavior: 'send', enabled: true },
  { id: 'hidden', name: '隐藏操作', prompt: 'Hidden prompt', behavior: 'fill', enabled: false },
]

function seedSettings({ customized = true, showInCommands = false } = {}) {
  const snapshot: LayeredSettings = {
    default: {}, global: {}, workspace: {}, effective: {},
    user: { ...(customized ? { agent_quick_prompts: { skills: PROMPTS } } : {}), agent_quick_prompts_in_commands: showInCommands },
    revisions: { user: 'rev-1' },
    paths: { denova_dir: '/tmp', nova_dir: '/tmp', user_config: '/tmp/c.toml', workspace_config: '' },
    resolved_agent_tool_manifests: {}, resolved_agent_contexts: {},
  }
  queryClient.setQueryData(settingsQueryOptions(GLOBAL_SETTINGS_TARGET).queryKey, snapshot)
  settingsApi.refreshSettings.mockResolvedValue(snapshot)
  settingsApi.patchSettings.mockResolvedValue(snapshot)
}

function Harness({ showCards = true, onFill = vi.fn(), onSend = vi.fn() }: { showCards?: boolean; onFill?: (p: string) => void; onSend?: (p: string) => void }) {
  const controls = useAgentQuickPromptControls({ scope: 'skills', disabled: false, onFill, onSend })
  return (
    <>
      {showCards ? controls.cards : <p>Existing conversation</p>}
      <DropdownMenu><DropdownMenuTrigger>Composer settings</DropdownMenuTrigger><DropdownMenuContent>{controls.menuItem}</DropdownMenuContent></DropdownMenu>
      {controls.dialog}
    </>
  )
}

describe('agentQuickPromptDefaults', () => {
  const scopes: AgentQuickPromptScope[] = ['skills', 'agents', 'automation', 'lore', 'preset-teller', 'preset-event', 'preset-rule', 'preset-actor-state', 'preset-director', 'preset-image']
  beforeAll(async () => { await Promise.all([ensureLocaleLoaded('zh-CN'), ensureLocaleLoaded('en-US')]); setConfiguredLocale('zh-CN') })
  afterAll(() => setConfiguredLocale('zh-CN'))

  it('uses distinct defaults for each configuration page', () => {
    expect(new Set(scopes.map((s) => agentQuickPromptDefaults(i18n.t, s).prompts[0]?.id)).size).toBe(scopes.length)
  })

  it.each<AgentQuickPromptScope>(['writing', ...scopes])('localizes names and prompts for %s', (scope) => {
    setConfiguredLocale('zh-CN'); const zh = agentQuickPromptDefaults(i18n.t, scope)
    setConfiguredLocale('en-US'); const en = agentQuickPromptDefaults(i18n.t, scope)
    expect(zh.prompts.map(({ id, behavior, enabled }) => ({ id, behavior, enabled }))).toEqual(en.prompts.map(({ id, behavior, enabled }) => ({ id, behavior, enabled })))
    zh.prompts.forEach((item, i) => {
      expect(item.name).toMatch(/[\u4e00-\u9fff]/); expect(item.prompt).toMatch(/[\u4e00-\u9fff]/)
      expect(en.prompts[i].name).not.toMatch(/[\u4e00-\u9fff]/); expect(en.prompts[i].prompt).not.toMatch(/[\u4e00-\u9fff]/)
      expect(item.prompt).not.toBe(en.prompts[i].prompt)
      expect(item.prompt).not.toMatch(/\{\{resource\}\}/); expect(en.prompts[i].prompt).not.toMatch(/\{\{resource\}\}/)
    })
  })
})

describe('AgentQuickPrompts', () => {
  beforeEach(() => { setConfiguredLocale('zh-CN'); settingsApi.patchSettings.mockReset(); settingsApi.refreshSettings.mockReset(); seedSettings() })

  it('fills or sends cards according to each prompt setting', async () => {
    const user = userEvent.setup(); const onFill = vi.fn(); const onSend = vi.fn()
    render(<Harness onFill={onFill} onSend={onSend} />)
    await user.click(screen.getByRole('button', { name: /填充操作/ }))
    expect(onFill).toHaveBeenCalledWith('Fill this prompt'); expect(onSend).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: /发送操作/ }))
    expect(onSend).toHaveBeenCalledWith('Send this prompt')
    expect(screen.queryByText('隐藏操作')).not.toBeInTheDocument()
  })

  it('opens settings in an existing conversation and saves only the command preference', async () => {
    seedSettings({ customized: false })
    const user = userEvent.setup()
    render(<Harness showCards={false} />)
    await user.click(screen.getByRole('button', { name: 'Composer settings' }))
    await user.click(screen.getByRole('menuitem', { name: '管理Skills快捷指令' }))
    expect(screen.getByRole('dialog')).toHaveTextContent('快捷指令 · Skills')
    await user.click(screen.getByRole('switch', { name: '在 / 菜单中显示快捷指令' }))
    await user.click(screen.getByRole('button', { name: '保存' }))
    expect(settingsApi.patchSettings).toHaveBeenCalledWith('user', { agent_quick_prompts_in_commands: true }, 'rev-1')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('restores defaults without changing the independently saved command preference', async () => {
    seedSettings({ customized: true, showInCommands: true })
    const user = userEvent.setup()
    render(<Harness />)
    await user.click(screen.getByRole('button', { name: '管理Skills快捷指令' }))
    await user.click(screen.getByRole('button', { name: '恢复默认' }))
    await user.click(screen.getByRole('button', { name: '保存' }))
    expect(settingsApi.patchSettings).toHaveBeenCalledWith('user', { agent_quick_prompts: { skills: null } }, 'rev-1')
  })

  it('keeps an unsaved toggle local when settings are cancelled', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await user.click(screen.getByRole('button', { name: '管理Skills快捷指令' }))
    await user.click(screen.getByRole('switch', { name: '在 / 菜单中显示快捷指令' }))
    await user.click(screen.getByRole('button', { name: '取消' }))
    await user.click(screen.getByRole('button', { name: '管理Skills快捷指令' }))
    expect(screen.getByRole('switch', { name: '在 / 菜单中显示快捷指令' })).not.toBeChecked()
    expect(settingsApi.patchSettings).not.toHaveBeenCalled()
  })
})
