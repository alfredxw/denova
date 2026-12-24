import { useState, type ReactNode } from 'react'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { TooltipProvider } from '@/components/ui/tooltip'
import type { AgentEngineID, RuntimePreferences } from '@/features/agent-runtime/types'
import type { AgentRuntimeKind, ResolvedAgentContextSettings } from '@/features/settings/types'
import i18next from '@/i18n'
import { AgentCheckpointSection, AgentEngineSection } from './AgentSections'
import { AgentList, CreateCustomAgentDialog } from './AgentSubAgentsAndCustom'

const mocks = vi.hoisted(() => ({ fetchAgentEngines: vi.fn(), fetchEngineModels: vi.fn(), profiles: [] as { id: string; label: string; modelLabel: string }[] }))
vi.mock('@/features/agent-runtime/api', () => ({ ...mocks, checkAgentEngine: vi.fn() }))
vi.mock('@/features/agent-runtime/api-profiles', () => ({ useRuntimeProfiles: () => ({ profiles: mocks.profiles, failed: false }) }))

const resolvedContext: ResolvedAgentContextSettings = { compaction_enabled: true, compaction_threshold: 0.85, checkpoint_guidance: 'Inherited preference.', tool_result_context_enabled: true, max_fragment_bytes: 262144, max_total_injected_bytes: 4194304, max_fragments: 256, max_metadata_field_bytes: 4096, max_provider_input_bytes: 4194304 }
const withTooltips = (ui: ReactNode) => render(<TooltipProvider delayDuration={0}>{ui}</TooltipProvider>)

function EngineHarness({ engine, onChange }: { engine: AgentEngineID; onChange: (v: RuntimePreferences) => void }) {
  const [value, setValue] = useState<RuntimePreferences>({ selected: engine })
  return <AgentEngineSection value={value} inherited={{ [engine]: { model: 'cli-model', effort: 'high', ...(engine === 'codex' ? { sandbox: 'read-only' } : {}) } }} onChange={(next) => { onChange(next); setValue(next) }} beforeSwitch={async () => {}} onCatalog={() => {}} />
}

describe('AgentCheckpointSection', () => {
  beforeEach(async () => { await i18next.changeLanguage('en-US') })
  it('shows runtime-owned sources and edits only checkpoint guidance', async () => {
    const user = userEvent.setup(), onChange = vi.fn()
    render(<AgentCheckpointSection value={{}} resolved={resolvedContext} sources={[{ id: 'runtime_contract', title: 'Runtime', source: 'Denova runtime', content: 'Do not call tools.' }, { id: 'checkpoint_schema', title: 'Schema', source: 'Denova runtime', content: '## Goal' }, { id: 'domain_rules', title: 'Domain', source: 'Denova runtime', content: 'Workspace requirements.' }]} onChange={onChange} />)
    const runtime = screen.getByRole('button', { name: /Runtime Compaction Protocol/ })
    expect(runtime).toHaveAttribute('aria-expanded', 'false')
    await user.click(runtime)
    expect(runtime).toHaveAttribute('aria-expanded', 'true'); expect(screen.getByText('Do not call tools.')).toBeVisible()
    const guidance = screen.getByRole('textbox', { name: 'Checkpoint Retention Preferences' })
    expect(guidance).toHaveValue('Inherited preference.'); expect(guidance).toHaveAttribute('maxlength', '2000')
    fireEvent.change(guidance, { target: { value: 'Preserve exact test results.' } }); expect(onChange).toHaveBeenLastCalledWith({ checkpoint_guidance: 'Preserve exact test results.' })
    fireEvent.change(guidance, { target: { value: 'x'.repeat(1001) } }); expect(onChange).toHaveBeenLastCalledWith({ checkpoint_guidance: 'x'.repeat(1000) })
  })
  it('treats guidance omitted by an older backend snapshot as empty', () => {
    const legacy = { ...resolvedContext }; delete legacy.checkpoint_guidance
    render(<AgentCheckpointSection value={{}} resolved={legacy} onChange={vi.fn()} />)
    expect(screen.getByRole('textbox', { name: 'Checkpoint Retention Preferences' })).toHaveValue('')
  })
})

describe('AgentEngineSection model source', () => {
  beforeEach(async () => { await i18next.changeLanguage('zh-CN') })
  for (const engine of ['codex', 'claude'] as const) {
    it(`switches ${engine} inherited CLI settings to a Denova profile and back atomically`, async () => {
      mocks.fetchAgentEngines.mockResolvedValue({ items: [{ id: engine, name_key: `agentRuntime.${engine}`, status: 'ready' }] })
      mocks.fetchEngineModels.mockResolvedValue({ items: [{ id: 'cli-model', display_name: 'CLI model', efforts: ['high'] }], default_id: 'cli-model' })
      mocks.profiles = [{ id: 'profile:gateway', label: 'Gateway', modelLabel: 'Gateway' }]
      const onChange = vi.fn(); render(<EngineHarness engine={engine} onChange={onChange} />)
      await userEvent.click(screen.getByRole('radio', { name: 'Denova 模型' }))
      expect(onChange).toHaveBeenLastCalledWith({ selected: engine, [engine]: { profile_id: 'gateway', ...(engine === 'codex' ? { sandbox: 'read-only' } : {}) } })
      expect(screen.queryByRole('combobox', { name: '推理强度' })).not.toBeInTheDocument()
      await waitFor(() => expect(screen.getByRole('radio', { name: 'CLI 模型' })).toBeEnabled())
      await userEvent.click(screen.getByRole('radio', { name: 'CLI 模型' }))
      expect(onChange).toHaveBeenLastCalledWith({ selected: engine, [engine]: { model: 'cli-model', ...(engine === 'codex' ? { sandbox: 'read-only' } : {}) } })
    })
  }
  it('explains the required protocol when no compatible Denova model exists', async () => {
    mocks.fetchAgentEngines.mockResolvedValue({ items: [{ id: 'claude', name_key: 'agentRuntime.claude', status: 'auth_required' }] }); mocks.profiles = []
    const onChange = vi.fn(); render(<EngineHarness engine="claude" onChange={onChange} />)
    expect(screen.getByRole('radio', { name: 'Denova 模型' })).toBeDisabled(); expect(screen.getByText(/请在设置 → 模型中添加使用 Anthropic Messages/)).toBeVisible()
    expect(onChange).not.toHaveBeenCalled(); await screen.findByText('需要登录')
  })
  for (const engine of ['grok', 'antigravity'] as const) {
    it(`selects ${engine} CLI models without offering API profiles or unsupported effort`, async () => {
      mocks.fetchAgentEngines.mockResolvedValue({ items: [{ id: engine, name_key: `agentRuntime.${engine}`, status: 'ready' }] })
      mocks.fetchEngineModels.mockResolvedValue({ items: [{ id: 'cli-model', display_name: 'CLI model', efforts: [] }, { id: 'second-model', display_name: 'Second CLI model', efforts: [] }] })
      mocks.profiles = [{ id: 'profile:gateway', label: 'Gateway', modelLabel: 'Gateway' }]
      const onChange = vi.fn(); render(<EngineHarness engine={engine} onChange={onChange} />)
      await waitFor(() => expect(screen.getByRole('combobox', { name: '引擎模型' })).toBeEnabled())
      expect(screen.queryByRole('radio', { name: 'Denova 模型' })).not.toBeInTheDocument(); expect(screen.queryByRole('combobox', { name: '推理强度' })).not.toBeInTheDocument()
      await userEvent.click(screen.getByRole('combobox', { name: '引擎模型' })); await userEvent.click(await screen.findByRole('option', { name: 'Second CLI model' }))
      expect(onChange).toHaveBeenLastCalledWith({ selected: engine, [engine]: { model: 'second-model' } })
    })
  }
})

describe('custom agent management', () => {
  beforeEach(async () => { await i18next.changeLanguage('zh-CN') })
  it('creates from the selected game agent and offers supported category shortcuts before navigation', async () => {
    const user = userEvent.setup(), onCreate = vi.fn<(k: AgentRuntimeKind) => void>()
    const { rerender } = withTooltips(<AgentList active="interactive_story" customAgents={[]} onSelect={vi.fn()} onCreate={onCreate} />)
    await user.click(screen.getByRole('button', { name: '新建自定义 Agent' })); expect(onCreate).toHaveBeenCalledWith('interactive_story')
    rerender(<TooltipProvider delayDuration={0}><AgentList active="ide" customAgents={[]} onSelect={vi.fn()} onCreate={onCreate} /></TooltipProvider>)
    expect(screen.getByRole('button', { name: '新建自定义 Agent' }).compareDocumentPosition(screen.getByRole('navigation')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    for (const [name, kind] of [['为General Agent新建自定义 Agent', 'general'], ['为写作 Agent新建自定义 Agent', 'ide'], ['为游戏 Agent新建自定义 Agent', 'interactive_story'], ['为图像 Agent新建自定义 Agent', 'image']] as const) {
      await user.click(screen.getByRole('button', { name })); expect(onCreate).toHaveBeenLastCalledWith(kind)
    }
    expect(screen.queryByRole('button', { name: /为版本说明 Agent新建自定义 Agent/ })).not.toBeInTheDocument()
  })
  it('opens CreateCustomAgentDialog with the base selected by a category shortcut', () => {
    withTooltips(<CreateCustomAgentDialog open initialRuntimeKind="interactive_story" onOpenChange={vi.fn()} onCreate={vi.fn()} />)
    expect(screen.getByRole('combobox', { name: '基于哪个 Agent' })).toHaveTextContent('游戏 Agent')
  })
})
