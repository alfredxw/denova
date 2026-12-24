import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ChapterRenumberDialog } from './ChapterRenumberDialog'

const previewMock = vi.fn()
const applyMock = vi.fn()

vi.mock('@/lib/api-client/project-book', () => ({
  previewBookChapterRenumber: (...args: unknown[]) => previewMock(...args),
  applyBookChapterRenumber: (...args: unknown[]) => applyMock(...args),
}))

const RENAME = {
  from: 'chapters/v00001/ch00003-第3章-丙.md', to: 'chapters/v00001/ch00002-第2章-丙.md',
  from_title: '第3章 丙', to_title: '第2章 丙', heading_updated: true,
}
const previewResp = (mode: 'continuous' | 'per_volume', revision: string, renames = [RENAME]) => ({
  structure: 'volumes' as const, mode, revision, renames,
})

describe('ChapterRenumberDialog', () => {
  beforeEach(() => { previewMock.mockReset(); applyMock.mockReset() })

  it('previews renames, switches numbering mode, and applies with revision', async () => {
    previewMock
      .mockResolvedValueOnce(previewResp('continuous', 'rev-1'))
      .mockResolvedValueOnce(previewResp('per_volume', 'rev-2', []))
      .mockResolvedValueOnce(previewResp('continuous', 'rev-3'))
    applyMock.mockResolvedValueOnce(previewResp('continuous', 'rev-1'))
    const onClose = vi.fn()
    const onApplied = vi.fn()

    render(<ChapterRenumberDialog projectId="proj-1" bookName="测试书" structure="volumes" onClose={onClose} onApplied={onApplied} />)

    expect(await screen.findByText('第3章 丙')).toBeInTheDocument()
    expect(screen.getByText('第2章 丙')).toBeInTheDocument()
    expect(screen.getByText(/同步标题|Heading synced/i)).toBeInTheDocument()

    fireEvent.click(screen.getByRole('radio', { name: /按卷重新编号|Restart per volume/i }))
    expect(await screen.findByText(/当前编号已连续|Numbers are already sequential/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /备份并应用|Back up and apply/i })).toBeDisabled()

    fireEvent.click(screen.getByRole('radio', { name: /全书连续编号|Continuous/i }))
    expect(await screen.findByText('第3章 丙')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /备份并应用|Back up and apply/i }))
    await waitFor(() => {
      expect(applyMock).toHaveBeenCalledWith('proj-1', expect.objectContaining({ revision: 'rev-3', mode: 'continuous' }))
      expect(onApplied).toHaveBeenCalledTimes(1)
      expect(onClose).toHaveBeenCalledTimes(1)
    })
  })
})
