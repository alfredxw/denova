import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { applyStoryStateLayout, moveStoryStateLayoutField, moveStoryStateLayoutGroup, type LedgerFieldGroup, type StoryStateTemplateLayout } from './model'
import { StateLayoutEditor } from './StateLayoutEditor'

const groups: LedgerFieldGroup[] = [
  { key: 'overview', custom: false, fields: [
    { id: 'hp', label: '生命', value: 80, renderer: 'stat', change: null },
    { id: 'mood', label: '心情', value: '平静', renderer: 'inline', change: null },
  ] },
  { key: 'holdings', custom: false, fields: [
    { id: 'bag', label: '行囊', value: ['钥匙'], renderer: 'list', change: null },
  ] },
]

describe('StateLayoutEditor & layout preferences', () => {
  it('reorders groups and fields via controls and exposes @dnd-kit drag handles', async () => {
    const user = userEvent.setup(), onReset = vi.fn()
    let latest: StoryStateTemplateLayout | undefined
    function Harness() {
      const [layout, setLayout] = useState<StoryStateTemplateLayout | undefined>(undefined)
      return <StateLayoutEditor open title="沈凝" groups={groups} value={layout} onOpenChange={() => {}} onChange={(next) => { latest = next; setLayout(next) }} onReset={onReset} />
    }
    render(<Harness />)

    // Verify @dnd-kit draggable attributes are attached to group & field grip handles
    expect(screen.getByRole('button', { name: /拖动.*生命/ })).toHaveAttribute('aria-roledescription', 'sortable')
    expect(screen.getByRole('button', { name: /拖动.*概览|拖动.*overview/i })).toHaveAttribute('aria-roledescription', 'sortable')

    await user.click(screen.getByRole('button', { name: /下移.*生命/ }))
    expect(latest?.groups[0].field_ids).toEqual(['mood', 'hp'])

    await user.click(screen.getByRole('button', { name: /将 生命 移到下一个分区/ }))
    expect(latest?.groups.map((g) => g.field_ids)).toEqual([['mood'], ['bag', 'hp']])

    const applied = applyStoryStateLayout(groups, moveStoryStateLayoutGroup(moveStoryStateLayoutField({ groups: [{ key: 'overview', field_ids: ['hp', 'mood'] }, { key: 'holdings', field_ids: ['bag'] }] }, 'hp', 'holdings', 0), 'holdings', 'overview'))
    expect(applied.map((g) => ({ key: g.key, ids: g.fields.map((f) => f.id) }))).toEqual([{ key: 'holdings', ids: ['hp', 'bag'] }, { key: 'overview', ids: ['mood'] }])

    await user.click(screen.getByRole('button', { name: /恢复默认/ }))
    expect(onReset).toHaveBeenCalledOnce()
  })
})
