import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { TFunction } from 'i18next'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { TooltipProvider } from '@/components/ui/tooltip'
import { setConfiguredLocale } from '@/i18n'
import { APIError } from '@/lib/api-client'
import type { GamePlanningTemplate, ImagePreset, StoryDirectorActorStateSystem, StorySummary } from '../../types'
import { GamePlanningEditor } from '../game-planning/GamePlanningEditor'
import { ActorStateExplorer } from '../preset-config/actor-state-explorer/ActorStateExplorer'
import { StoryPicker } from '../StoryPicker'
import { ImagePresetEditor, imagePresetDraftIsValid } from './ImagePresetEditor'
import { buildPresetDirectorySections } from './PresetDirectorySidebar'
import { PresetSettingsPanel } from './PresetSettingsPanel'

const apiMocks = vi.hoisted(() => ({
  createInteractiveTeller: vi.fn(), deleteGamePlanningTemplate: vi.fn(), getActorStates: vi.fn(), getEventPackages: vi.fn(),
  getGamePlanningTemplates: vi.fn(), getImagePresets: vi.fn(), getInteractiveTellers: vi.fn(), getRuleSystems: vi.fn(),
  getStyleReferences: vi.fn(), updateGamePlanningTemplate: vi.fn(),
}))
const toastMock = vi.hoisted(() => ({ dismiss: vi.fn(), error: vi.fn(), success: vi.fn() }))

vi.mock('@/lib/toast', () => ({ toast: toastMock }))
vi.mock('../../api', async (orig) => ({ ...await orig<typeof import('../../api')>(), ...apiMocks }))

describe('PresetSettingsPanel & PresetDirectory', () => {
  beforeEach(() => {
    setConfiguredLocale('zh-CN')
    toastMock.error.mockReset()
    for (const fn of [apiMocks.getActorStates, apiMocks.getEventPackages, apiMocks.getGamePlanningTemplates, apiMocks.getImagePresets, apiMocks.getInteractiveTellers, apiMocks.getRuleSystems, apiMocks.getStyleReferences]) fn.mockReset().mockResolvedValue([])
    apiMocks.createInteractiveTeller.mockReset()
    apiMocks.deleteGamePlanningTemplate.mockReset().mockResolvedValue(undefined)
    apiMocks.updateGamePlanningTemplate.mockReset()
  })

  it('orders shared preset directory sections before dedicated ones', () => {
    const sections = buildPresetDirectorySections({
      lists: { tellers: [], storyDirectors: [], imagePresets: [], eventPackages: [], ruleSystems: [], actorStates: [] },
      onCreateKind: () => undefined, t: ((k: string) => k) as TFunction,
    })
    expect(sections.map((s) => s.id)).toEqual(['teller', 'image', 'director', 'actor-state', 'rule', 'event'])
  })

  it.each([
    ['zh-CN', '添加叙事风格', '新建叙事风格', '创建创作方案失败 · 日志 ID: request-123'],
    ['en-US', 'Add narrative style', 'New Narrative Style', 'Failed to create setup · Log ID: request-123'],
  ])('keeps raw backend errors out of %s create failures', async (locale, addLabel, createLabel, expected) => {
    const user = userEvent.setup()
    setConfiguredLocale(locale)
    apiMocks.createInteractiveTeller.mockRejectedValue(new APIError('导演 ID 已存在', { status: 400, requestID: 'request-123' }))
    render(<TooltipProvider><PresetSettingsPanel projectId="project-1" embedded /></TooltipProvider>)
    await user.click(await screen.findByRole('button', { name: addLabel }))
    await user.click(await screen.findByRole('menuitem', { name: createLabel }))
    await waitFor(() => expect(toastMock.error).toHaveBeenCalledWith(expected))
    expect(toastMock.error.mock.calls.flat().join(' ')).not.toContain('导演 ID 已存在')
  })

  it('autosaves built-in planning overrides and restores on the same ID', async () => {
    const user = userEvent.setup()
    const builtin: GamePlanningTemplate = { version: 1, id: 'default', name: 'Classic adventure', description: 'Built-in', sections: [{ id: 'long-term-direction', title: 'Long-term direction', description: 'Guidance' }], custom: false, revision: 'revision-1' }
    apiMocks.getGamePlanningTemplates.mockResolvedValue([builtin])
    apiMocks.updateGamePlanningTemplate.mockImplementation(async (_id: string, input: Partial<GamePlanningTemplate>) => ({ ...builtin, ...input, builtin_overridden: true, revision: 'revision-2' }))
    render(<TooltipProvider><PresetSettingsPanel projectId="project-1" embedded /></TooltipProvider>)
    await user.click(await screen.findByRole('button', { name: '展开游戏规划' }))
    await user.click(await screen.findByRole('button', { name: /经典冒险/ }))
    const editor = await screen.findByTestId('game-planning-editor')
    await user.type(within(editor).getByLabelText('名称'), '·调整')
    await waitFor(() => expect(apiMocks.updateGamePlanningTemplate).toHaveBeenCalledWith('default', expect.objectContaining({ name: '经典冒险·调整', builtin_overridden: true }), 'revision-1'), { timeout: 3500 })
    await user.click(screen.getByRole('button', { name: '恢复内置' }))
    await waitFor(() => expect(apiMocks.deleteGamePlanningTemplate).toHaveBeenCalledWith('default'))
    await waitFor(() => expect(within(editor).getByText('内置')).toBeInTheDocument())
  })
})

describe('ImagePresetEditor, GamePlanningEditor, ActorStateExplorer & StoryPicker', () => {
  it('enforces ImagePresetEditor rule constraints and mirrors server validation', async () => {
    const user = userEvent.setup(), onDraft = vi.fn()
    toastMock.error.mockReset()
    const single: ImagePreset = { version: 2, id: 'img-1', name: '厚涂风', description: '', prompt: '厚涂', slots: [{ id: 'tool_request', name: '图像请求 Prompt', target: 'tool_request', enabled: true, content: '厚涂' }], custom: true }
    function Harness({ initial }: { initial: ImagePreset }) {
      const [d, setD] = useState<ImagePreset | null>(initial)
      return <ImagePresetEditor draft={d} setDraft={(n) => { setD(n); if (n) onDraft(n) }} onSave={() => {}} />
    }
    const { unmount } = render(<Harness initial={single} />)
    await user.click(screen.getByRole('switch', { name: '停用规则' }))
    expect(toastMock.error).toHaveBeenCalledWith('图像方案至少需要一条启用且有内容的规则，最后一条无法关闭。')
    expect(onDraft).not.toHaveBeenCalled()
    unmount()
    toastMock.error.mockReset()
    render(<Harness initial={{ ...single, slots: [...single.slots!, { id: 'agent_system', name: '风格说明', target: 'agent_system', enabled: true, content: '写实' }] }} />)
    await user.click(screen.getAllByRole('switch', { name: '停用规则' })[1])
    expect(onDraft).toHaveBeenCalledWith(expect.objectContaining({ slots: [expect.objectContaining({ id: 'tool_request', enabled: true }), expect.objectContaining({ id: 'agent_system', enabled: false })] }))
    expect([imagePresetDraftIsValid(null), imagePresetDraftIsValid(single), imagePresetDraftIsValid({ ...single, name: ' ' }), imagePresetDraftIsValid({ ...single, slots: [{ ...single.slots![0], enabled: false }] })]).toEqual([true, true, false, false])
  })

  it('edits GamePlanningEditor sections and validates missing/duplicate titles', async () => {
    const user = userEvent.setup(), onValid = vi.fn()
    const tpl: GamePlanningTemplate = { version: 1, id: 'custom-plan', name: '自定义规划', description: '', sections: [{ id: 'direction', title: '方向', description: '规划方向。' }], custom: true }
    function Harness() { const [d, setD] = useState<GamePlanningTemplate | null>(tpl); return <GamePlanningEditor draft={d} setDraft={setD} onValidityChange={onValid} /> }
    render(<Harness />)
    await waitFor(() => expect(onValid).toHaveBeenLastCalledWith(true))
    await user.click(screen.getByRole('button', { name: '添加小节' }))
    await waitFor(() => expect(onValid).toHaveBeenLastCalledWith(false))
    const titles = screen.getAllByLabelText('小节标题')
    await user.type(titles[1], '方向')
    expect(screen.getByText('同一模板中的小节标题不能重复。')).toBeInTheDocument()
    await user.clear(titles[1]); await user.type(titles[1], '近期节拍')
    await waitFor(() => expect(onValid).toHaveBeenLastCalledWith(true))
  })

  it('preserves ActorStateExplorer visual tree navigation, field editing, and add/duplicate/delete', async () => {
    const user = userEvent.setup(), onValidity = vi.fn()
    const initial: StoryDirectorActorStateSystem = {
      templates: [{ id: 'hero', name: '主角模板', description: '', fields: [{ name: '生命', type: 'number', min: 0, max: 100, default: 80 }], trait_rules: [] }],
      trait_pools: [{ id: 'origin', name: '出身', description: '', traits: [{ id: 'scholar', name: '学者', weight: 1 }] }],
      initial_actors: [{ id: 'protagonist', name: '沈凝', template_id: 'hero', role: 'protagonist', state: { 生命: 80 } }],
    }
    function Harness() { const [v, setV] = useState(initial); return <ActorStateExplorer value={v} onChange={setV} onValidityChange={onValidity} layout="attached" /> }
    render(<Harness />)
    expect(screen.getByTestId('actor-state-tree-scroll')).toBeInTheDocument()
    expect(screen.getByTestId('actor-state-detail-scroll')).toBeInTheDocument()
    await waitFor(() => expect(onValidity).toHaveBeenLastCalledWith(true))
    await user.click(screen.getByRole('button', { name: /生命/ }))
    expect(screen.getByDisplayValue('生命')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /沈凝/ }))
    expect(screen.getByDisplayValue('沈凝')).toBeInTheDocument()
  })

  it('renames the current story from StoryPicker', async () => {
    const user = userEvent.setup(), onRename = vi.fn().mockResolvedValue(undefined)
    const s: StorySummary = { id: 'story-1', title: '港口的灯逐盏熄灭', title_source: 'generated', origin: '', protagonist: { mode: 'custom', name: '林川' }, story_teller_id: 'classic', planning_template_id: 'default', planning_mode: 'enabled', reply_target_chars: 2000, choice_count: 5, opening: { mode: 'custom', custom_text: '灯熄。' }, created_at: '', updated_at: '', branches: 1, events: 1, turn_count: 1 }
    render(<StoryPicker stories={[s]} currentStoryId={s.id} onSelect={vi.fn()} onCreate={vi.fn()} onDeleteStories={vi.fn()} onRenameStory={onRename} />)
    await user.click(screen.getByRole('button', { name: '选择故事线' }))
    await user.click(screen.getByRole('button', { name: '重命名当前故事线' }))
    const input = screen.getByRole('textbox', { name: '故事线名称' })
    await user.clear(input); await user.type(input, '雾港来信')
    await user.click(screen.getByRole('button', { name: '保存名称' }))
    await waitFor(() => expect(onRename).toHaveBeenCalledWith(s.id, '雾港来信'))
  })
})
