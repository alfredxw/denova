import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { CharacterCardImportResult, CharacterCardPreview, ImportDuplicatePreview } from '@/lib/api'
import { CharacterCardImportModal } from './CharacterCardImportDialog'

const previewMock = vi.fn()
const importMock = vi.fn()

vi.mock('@/lib/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/api')>()),
  previewCharacterCard: (...args: unknown[]) => previewMock(...args),
  importCharacterCard: (...args: unknown[]) => importMock(...args),
}))

const PREVIEW: CharacterCardPreview = {
  name: 'Hero Card', entry_count: 2, tags: [], opening_preset_count: 0, user_placeholder_found: false, will_import_cover: false,
  compatibility: { capabilities: [], sanitized_runtime: [], discarded_extensions: [], warnings: [], ignored_loading_rules: false },
  enabled_entry_count: 2, disabled_entry_count: 0, resident_entry_count: 0, resident_entry_bytes: 0, resident_lore_bytes: 0,
  auto_entry_count: 2, removed_runtime_entry_count: 0, sanitized_mixed_entry_count: 0, opening_truncated_count: 0,
  resident_lore_warning: false, resident_lore_warning_threshold_kb: 16, classification_mode: 'heuristic', classification_counts: { character: 2 }, uncertain_type_count: 0,
}

const PENDING_OVERRIDES: ImportDuplicatePreview[] = [
  { name: 'Hero', existing_preview: '1 field(s) · Short', incoming_preview: '5 field(s) · A much longer and more detailed description.', suggested: 'override', existing_id: 'id-1', existing_version: 'v2' },
]

async function openWithFile() {
  const user = userEvent.setup()
  const onOpenChange = vi.fn()
  const onImported = vi.fn(async () => {})
  const { container } = render(
    <CharacterCardImportModal open onOpenChange={onOpenChange} workspace="/workspace" projectId="proj-1" currentBookName="测试书" novaDir="/nova" onImported={onImported} />,
  )
  const input = container.querySelector('input[type="file"]') as HTMLInputElement
  fireEvent.change(input, { target: { files: [new File(['card'], 'hero.png', { type: 'image/png' })] } })
  await screen.findByText('Hero Card')
  await user.click(screen.getByRole('button', { name: /导入到本书|Import to This Book/i }))
  return { user, onOpenChange, onImported }
}

describe('CharacterCardImportModal', () => {
  beforeEach(() => {
    previewMock.mockReset().mockResolvedValue(PREVIEW)
    importMock.mockReset()
  })

  it('imports directly when there are no pending overrides', async () => {
    importMock.mockResolvedValueOnce({ name: 'Hero Card', message: 'ok' } as CharacterCardImportResult)
    const { user, onImported } = await openWithFile()
    await user.click(screen.getByRole('button', { name: '导入' }))
    await waitFor(() => expect(onImported).toHaveBeenCalledTimes(1))
    expect(importMock).toHaveBeenCalledWith(expect.any(File), expect.objectContaining({ targetMode: 'current', projectId: 'proj-1' }))
  })

  it('shows duplicate review with suggested choice, supports switching to keep, notice, and back-out', async () => {
    importMock
      .mockResolvedValueOnce({ name: 'Hero Card', pending_overrides: PENDING_OVERRIDES, review_plan_id: 'plan-1' })
      .mockResolvedValueOnce({ name: 'Hero Card', pending_overrides: PENDING_OVERRIDES, review_plan_id: 'plan-2', review_changed: true })
      .mockResolvedValueOnce({ name: 'Hero Card', message: 'done' })

    const { user, onImported } = await openWithFile()
    await user.click(screen.getByRole('button', { name: '导入' }))

    expect(await screen.findByText('同名条目确认')).toBeInTheDocument()
    expect(screen.getByText('1 field(s) · Short')).toBeInTheDocument()
    expect(screen.getByText('5 field(s) · A much longer and more detailed description.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '覆盖' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: '保留' })).toHaveAttribute('aria-pressed', 'false')
    expect(screen.getByText('同名条目确认').closest('div')?.textContent).not.toContain('已变更')

    // Switch to keep and confirm; server returns review_changed -> shows notice.
    await user.click(screen.getByRole('button', { name: '保留' }))
    expect(screen.getByRole('button', { name: '保留' })).toHaveAttribute('aria-pressed', 'true')
    await user.click(screen.getByRole('button', { name: '覆盖并导入' }))
    expect(await screen.findByText(/变更|changed/i)).toBeInTheDocument()
    expect(importMock).toHaveBeenNthCalledWith(2, expect.any(File), expect.objectContaining({
      confirmOverrides: true,
      reviewPlanId: 'plan-1',
      overrideReview: [expect.objectContaining({ name: 'Hero', choice: 'keep' })],
    }))

    // Confirm again with default suggested override succeeds.
    await user.click(screen.getByRole('button', { name: '覆盖并导入' }))
    await waitFor(() => expect(onImported).toHaveBeenCalledTimes(1))
    expect(importMock).toHaveBeenNthCalledWith(3, expect.any(File), expect.objectContaining({
      reviewPlanId: 'plan-2',
      overrideReview: [expect.objectContaining({ name: 'Hero', choice: 'override' })],
    }))
  })

  it('backs out of duplicate review without importing', async () => {
    importMock.mockResolvedValueOnce({ name: 'Hero Card', pending_overrides: PENDING_OVERRIDES, review_plan_id: 'plan-1' })
    const { user, onImported } = await openWithFile()
    await user.click(screen.getByRole('button', { name: '导入' }))
    await screen.findByText('同名条目确认')
    await user.click(screen.getByRole('button', { name: '返回' }))
    expect(screen.queryByText('同名条目确认')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: '导入' })).toBeInTheDocument()
    expect(onImported).not.toHaveBeenCalled()
  })
})
