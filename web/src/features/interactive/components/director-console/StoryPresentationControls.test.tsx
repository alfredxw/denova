import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { patchProjectSettings } from '@/features/settings/api'
import { getProjectLoreItems, type LoreItem } from '@/lib/api'
import { toast } from '@/lib/toast'
import { StoryMaterialSelect, StoryPresentationControls } from './StoryPresentationControls'

vi.mock('@/features/settings/api', () => ({ patchProjectSettings: vi.fn(), patchSettings: vi.fn() }))
vi.mock('@/lib/api', () => ({ getProjectLoreItems: vi.fn() }))
vi.mock('../story-stage/use-stage-preferences', () => ({
  useStagePreferences: () => ({ scrimOpacity: 0.75, textOutline: false, textMaxWidth: 896, lineHeight: 1.78, characterLayout: 'center', characterSize: 0.7 }),
}))
vi.mock('@/lib/toast', () => ({ toast: { error: vi.fn() } }))

const location = {
  id: 'river', name: '长河', enabled: true, materials: { entries: [{ asset_id: 'day' }], cover_asset_id: 'day' },
  resolved_materials: [{ id: 'day', path: 'assets/day.png', name: '白昼', mime_type: 'image/png' }],
} as LoreItem

describe('StoryPresentationControls & StoryMaterialSelect', () => {
  beforeEach(() => { vi.clearAllMocks(); vi.mocked(getProjectLoreItems).mockReset() })

  it.each(['Enter', 'blur'])('saves user text-width preference on %s and handles invalid/failed edits', async (commit) => {
    vi.mocked(patchProjectSettings).mockResolvedValueOnce({ effective: { interactive_stage_text_max_width: 1120 } } as Awaited<ReturnType<typeof patchProjectSettings>>)
    const onChange = vi.fn()
    render(<StoryPresentationControls projectId="project-1" disabled onChange={onChange} />)
    const input = screen.getByRole('spinbutton', { name: '文本最大宽度（px）' })
    fireEvent.change(input, { target: { value: '1120' } })
    if (commit === 'Enter') fireEvent.keyDown(input, { key: 'Enter' }); else fireEvent.blur(input)
    await waitFor(() => expect(patchProjectSettings).toHaveBeenCalledWith('project-1', 'user', { interactive_stage_text_max_width: 1120 }))
    await waitFor(() => expect(input).not.toBeDisabled())
    expect(onChange).not.toHaveBeenCalled()

    vi.mocked(patchProjectSettings).mockRejectedValueOnce(new Error('Save failed'))
    for (const bad of ['479', '1601', '720.5', '']) {
      fireEvent.change(input, { target: { value: bad } }); fireEvent.blur(input)
      expect(input).toHaveAttribute('aria-invalid', 'true')
    }
    fireEvent.change(input, { target: { value: '720' } }); fireEvent.blur(input)
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith('保存舞台显示设置失败'))
    await waitFor(() => expect(input).toHaveValue(896))
  })

  it('reloads materials on each open and supports retry after failure', async () => {
    const user = userEvent.setup(), onChange = vi.fn()
    vi.mocked(getProjectLoreItems).mockResolvedValueOnce([]).mockResolvedValueOnce([location]).mockRejectedValueOnce(new Error('Offline')).mockResolvedValueOnce([])
    render(<StoryMaterialSelect layer="background" projectId="project-1" disabled={false} onChange={onChange} />)
    expect(getProjectLoreItems).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: '当前背景' }))
    await waitFor(() => expect(getProjectLoreItems).toHaveBeenCalledTimes(1))
    await user.click(screen.getByRole('button', { name: '无背景' }))
    await user.click(screen.getByRole('button', { name: '当前背景' }))
    await user.click(await screen.findByRole('button', { name: /白昼.*长河/ }))
    expect(onChange).toHaveBeenLastCalledWith({ item_id: 'river', asset_id: 'day', path: 'assets/day.png', name: '白昼' })
    await user.click(screen.getByRole('button', { name: '当前背景' }))
    await screen.findByRole('alert')
    await user.click(screen.getByRole('button', { name: '重试' }))
    await waitFor(() => expect(screen.queryByRole('alert')).not.toBeInTheDocument())
    expect(getProjectLoreItems).toHaveBeenCalledTimes(4)
  })
})
