import type { CollisionDetection } from '@dnd-kit/core'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { GamePlanningTemplate, Snapshot, StorySummary, Teller, TurnEvent } from '../../types'
import { BranchPlanSummary, branchPlanH2Headings, OverviewView, validateBranchPlanDraft } from './DirectorConsole'
import { ControlSection, controlSectionCollision, SortableControlSections } from './StoryTuningControls'
import { StoryTuningView } from './StoryTuningView'

vi.mock('../../api', () => ({
  getActorStates: vi.fn().mockResolvedValue([{ id: 'state-basic', name: '基础状态' }]),
  getEventPackages: vi.fn().mockResolvedValue([]),
  getRuleSystems: vi.fn().mockResolvedValue([{ id: 'd20', name: 'D20' }]),
}))

const plan = { markdown: '## 长期方向\n\n让 [[沈凝]] 自己决定是否进入旧车站。\n\n## 近期场景\n\n先与守夜人交谈。', updated_turn_id: 'turn-1', updated_at: '2026-08-30T08:00:00Z', revision: 'bpu-1' }

describe('BranchPlanSummary & OverviewView', () => {
  it('hides future plan while collapsed, edits/previews/saves with revision, and validates H2 sections', async () => {
    const user = userEvent.setup(), onUpdate = vi.fn().mockResolvedValue(undefined)
    render(<BranchPlanSummary planningEnabled plan={plan} onUpdate={onUpdate} />)
    expect(screen.queryByText(/让.*沈凝.*自己决定/)).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /当前分支规划.*2 个规划章节/ }))
    expect(screen.getByRole('heading', { name: '长期方向' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '编辑' }))
    fireEvent.change(screen.getByRole('textbox', { name: '编辑当前分支规划 Markdown' }), { target: { value: `${plan.markdown}\n\n### 场景目的\n\n交代渡河代价。` } })
    await user.click(screen.getByRole('button', { name: '预览' }))
    expect(screen.getByRole('heading', { name: '场景目的' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith(`${plan.markdown}\n\n### 场景目的\n\n交代渡河代价。`, 'bpu-1'))

    const md = '## 近期场景\n\n```md\n## 不是规划章节\n```\n\n## 长期方向\n\n继续。'
    expect(branchPlanH2Headings(md)).toEqual(['近期场景', '长期方向'])
    expect(validateBranchPlanDraft(md)).toBeNull()
    expect(validateBranchPlanDraft('没有模块的总结')).toBe('no-sections')
    expect(validateBranchPlanDraft('## 方向\n\n一\n\n##  方向  \n\n二')).toBe('duplicate-sections')
  })

  it('shows conflict errors, respects editingDisabled, and renders OverviewView full-state dialog', async () => {
    const user = userEvent.setup(), onUpdate = vi.fn().mockRejectedValue(new Error('规划已变化，请重新加载'))
    const { rerender } = render(<BranchPlanSummary planningEnabled={false} plan={plan} onUpdate={onUpdate} />)
    await user.click(screen.getByRole('button', { name: /规划已关闭/ }))
    await user.click(screen.getByRole('button', { name: '编辑' }))
    fireEvent.change(screen.getByRole('textbox'), { target: { value: `${plan.markdown}\n\n补充内容。` } })
    await user.click(screen.getByRole('button', { name: '保存' }))
    expect(await screen.findByText('规划已变化，请重新加载')).toBeInTheDocument()
    rerender(<BranchPlanSummary planningEnabled={false} plan={plan} editingDisabled onUpdate={onUpdate} />)
    expect(screen.getByRole('button', { name: '保存' })).toBeDisabled()

    const turn: TurnEvent = { id: 't1', parent_id: null, branch_id: 'main', ts: '', user: '进入', narrative: '走进旧车站。', state_delta: { actor_ops: [{ op: 'set', actor_id: 'hero', field_id: 'health', value: 7 }] } }
    const snap: Snapshot = { story_id: 's1', branch_id: 'main', turns: [turn], current_turn: turn, state: { actors: { hero: { name: '沈凝', role: 'protagonist', state: { health: 7 } } }, scene: '旧车站' } }
    render(<OverviewView snapshot={snap} planningEnabled={false} />)
    expect(screen.getByText('1 项变化')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /完整状态/ }))
    expect(screen.getByRole('dialog', { name: '故事状态' })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: '沈凝' })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: '世界状态' })).toBeInTheDocument()
  })
})

describe('SortableControlSections & collision', () => {
  const key = 'nova.interactive.controlSections.v1'
  const cards = (action = vi.fn()) => (
    <SortableControlSections>
      <ControlSection key="first" icon={null} title="First" action={<button onClick={action}>Configure</button>}><input aria-label="Draft" defaultValue="keep me" /></ControlSection>
      <ControlSection key="second" icon={null} title="Second"><span>Second content</span></ControlSection>
    </SortableControlSections>
  )
  beforeEach(() => localStorage.removeItem(key))

  it('persists collapsed state, restores deduplicated order, and handles pointer/keyboard collision', () => {
    const action = vi.fn()
    const { unmount } = render(cards(action))
    fireEvent.change(screen.getByLabelText('Draft'), { target: { value: 'unsaved' } })
    fireEvent.click(screen.getByRole('button', { name: 'Configure' }))
    expect(action).toHaveBeenCalledOnce()
    fireEvent.click(screen.getByRole('button', { name: 'First' }))
    expect(screen.getByLabelText('Draft')).not.toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'First' }))
    expect(screen.getByLabelText('Draft')).toHaveValue('unsaved')
    fireEvent.click(screen.getByRole('button', { name: 'First' }))
    unmount()
    localStorage.setItem(key, JSON.stringify({ order: ['removed', 'second', 'second'], collapsed: ['first'] }))
    const { container } = render(cards())
    expect(Array.from(container.querySelectorAll('[data-control-section]'), (el) => el.getAttribute('data-control-section'))).toEqual(['second', 'first'])
    expect(screen.getByRole('button', { name: 'First' })).toHaveAttribute('aria-expanded', 'false')

    const rect = (top: number, height: number) => ({ top, bottom: top + height, left: 0, right: 300, width: 300, height })
    const target = rect(135, 300), active = rect(443, 265)
    const args: Parameters<CollisionDetection>[0] = {
      active: { id: 'checks', data: { current: {} }, rect: { current: { initial: active, translated: rect(331, 265) } } },
      collisionRect: rect(331, 265), droppableRects: new Map([['agent', target], ['checks', active]]),
      droppableContainers: ['agent', 'checks'].map((id) => ({ id, key: id, disabled: false, node: { current: null }, rect: { current: id === 'agent' ? target : active }, data: { current: {} } })),
      pointerCoordinates: { x: 100, y: 350 },
    }
    expect(controlSectionCollision(args)[0].id).toBe('agent')
    expect(controlSectionCollision({ ...args, pointerCoordinates: null, collisionRect: rect(397, 38), droppableRects: new Map([['agent', target], ['checks', rect(443, 38)]]) })[0].id).toBe('agent')
  })
})

describe('StoryTuningView', () => {
  const tpl: GamePlanningTemplate = { version: 1, id: 'adventure', name: '冒险', description: '', sections: [{ id: 'd', title: '方向', description: '规划方向。' }], custom: false }
  const teller: Teller = { version: 1, id: 'cinematic', name: '电影化', description: '', context_policy: {} as Teller['context_policy'], slots: [], custom: false }
  const mkStory = (turn_count = 0): StorySummary => ({
    id: 'story-1', title: '测试故事', origin: '', protagonist: { mode: 'default' }, story_teller_id: teller.id, planning_template_id: tpl.id,
    planning_mode: 'disabled', module_refs: { narrative_style_id: 'cinematic', rule_system_id: 'd20', actor_state_id: 'state-basic', image_preset_id: 'game-cg' },
    reply_target_chars: 2000, choice_count: 5, image_settings: { mode: 'manual', interval_turns: 3, preset_id: 'game-cg' },
    check_settings: { difficulty_shift: 0, roll_modifier: 0 }, opening: { mode: 'ai' }, created_at: '', updated_at: '', branches: 1, events: 0, turn_count,
  })

  it('saves presentation switches, agent tuning, reply lengths, planning template, and locks structural modules after turn 1', async () => {
    const onUpdate = vi.fn().mockResolvedValue(undefined), onPlan = vi.fn().mockResolvedValue(undefined)
    const default_background = { item_id: 'station', asset_id: 'day', path: 'assets/day.png', name: 'Day' }
    const { rerender } = render(<StoryTuningView story={{ ...mkStory(0), presentation_settings: { background: true, characters: true, default_background } }} planningTemplates={[tpl, { ...tpl, id: 'mystery', name: '调查', custom: true }]} tellers={[teller]} imagePresets={[]} stateDisplayPreference="preview" onStateDisplayPreferenceChange={vi.fn()} onPlanningTemplateChange={onPlan} onUpdate={onUpdate} />)

    fireEvent.click(screen.getByRole('switch', { name: '动态背景' }))
    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith({ presentation_settings: { background: false, characters: true, ambient: false, default_background } }))
    fireEvent.click(screen.getByRole('switch', { name: '游戏规划' }))
    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith({ planning_mode: 'enabled' }))

    onUpdate.mockClear()
    fireEvent.click(screen.getByLabelText('规划模板'))
    fireEvent.click(screen.getByRole('option', { name: '调查' }))
    await waitFor(() => expect(onPlan).toHaveBeenCalledWith('mystery'))
    expect(onUpdate).not.toHaveBeenCalled()

    const replyBtn = screen.getByRole('button', { name: '每回合目标字数' })
    fireEvent.click(replyBtn)
    fireEvent.click(screen.getByRole('radio', { name: '600' }))
    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith({ reply_target_chars: 600 }))
    fireEvent.click(replyBtn)
    fireEvent.change(screen.getByLabelText('自定义字数'), { target: { value: '1750' } })
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith({ reply_target_chars: 1750 }))

    rerender(<StoryTuningView story={mkStory(1)} planningTemplates={[tpl]} tellers={[teller]} imagePresets={[]} stateDisplayPreference="preview" onStateDisplayPreferenceChange={vi.fn()} onUpdate={onUpdate} />)
    expect(await screen.findByLabelText('规则系统')).toBeDisabled()
    expect(screen.getByLabelText('全局难度')).not.toBeDisabled()
  })
})
