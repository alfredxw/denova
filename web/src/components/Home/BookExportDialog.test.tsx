import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkspaceSummary } from '@/lib/api'
import { BookExportDialog } from './BookExportDialog'
import {
  ALL_RANGE_CONTAINER,
  buildExportOutlineIndex,
  computeRangeStats,
  deriveInitialRangeForNode,
  flattenVisibleOutlineRows,
} from './book-export-scope'

const getSummaryMock = vi.fn()
const exportProjectBookMock = vi.fn()
const downloadBookExportMock = vi.fn()

vi.mock('@/lib/api', () => ({
  getProjectBookSummary: (...args: unknown[]) => getSummaryMock(...args),
  exportProjectBook: (...args: unknown[]) => exportProjectBookMock(...args),
  downloadBookExport: (...args: unknown[]) => downloadBookExportMock(...args),
}))

const SAMPLE_SUMMARY: WorkspaceSummary = {
  title: '星河边境',
  author: 'Denova',
  structure: 'volumes',
  chapter_count: 6,
  total_words: 1500,
  chapter_plans: [],
  manuscript: [
    {
      path: 'chapters/v00001-第一卷-风起',
      title: '第一卷 风起',
      directory: true,
      children: [
        { path: 'chapters/v00001-第一卷-风起/ch00001-第一章-开局.md', title: '第一章 开局', directory: false },
        { path: 'chapters/v00001-第一卷-风起/ch00002-第二章-空章.md', title: '第二章 空章', directory: false },
        { path: 'chapters/v00001-第一卷-风起/ch00003-第三章-追光.md', title: '第三章 追光', directory: false },
      ],
    },
    {
      path: 'chapters/v00002-第二卷-云涌',
      title: '第二卷 云涌',
      directory: true,
      children: [
        {
          path: 'chapters/v00002-第二卷-云涌/g01-上篇',
          title: '上篇',
          directory: true,
          children: [
            { path: 'chapters/v00002-第二卷-云涌/g01-上篇/ch00001-第一章-远行.md', title: '第一章 远行', directory: false },
          ],
        },
        {
          path: 'chapters/v00002-第二卷-云涌/ch00002-第二章-启航',
          title: '第二章 启航',
          directory: true,
          children: [
            { path: 'chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00001-第一节-清晨.md', title: '第一节 清晨', directory: false },
            { path: 'chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00002-第二节-夜色.md', title: '第二节 夜色', directory: false },
          ],
        },
      ],
    },
    {
      path: 'chapters/v00003-第三卷-空卷',
      title: '第三卷 空卷',
      directory: true,
      children: [],
    },
  ],
  chapters: [
    { path: 'chapters/v00001-第一卷-风起/ch00001-第一章-开局.md', file_name: 'ch00001-第一章-开局.md', display_title: '第一章 开局', index: 1, words: 400, status: 'draft', confirmed: false, updated_at: '', volume: '第一卷 风起', volume_path: 'chapters/v00001-第一卷-风起' },
    { path: 'chapters/v00001-第一卷-风起/ch00002-第二章-空章.md', file_name: 'ch00002-第二章-空章.md', display_title: '第二章 空章', index: 2, words: 0, status: 'empty', confirmed: false, updated_at: '', volume: '第一卷 风起', volume_path: 'chapters/v00001-第一卷-风起' },
    { path: 'chapters/v00001-第一卷-风起/ch00003-第三章-追光.md', file_name: 'ch00001-第三章-追光.md', display_title: '第三章 追光', index: 3, words: 300, status: 'draft', confirmed: false, updated_at: '', volume: '第一卷 风起', volume_path: 'chapters/v00001-第一卷-风起' },
    { path: 'chapters/v00002-第二卷-云涌/g01-上篇/ch00001-第一章-远行.md', file_name: 'ch00001-第一章-远行.md', display_title: '第一章 远行', index: 1, words: 500, status: 'draft', confirmed: false, updated_at: '', volume: '第二卷 云涌', volume_path: 'chapters/v00002-第二卷-云涌' },
    { path: 'chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00001-第一节-清晨.md', file_name: 's00001-第一节-清晨.md', display_title: '第一节 清晨', index: 1, words: 120, status: 'draft', confirmed: false, updated_at: '', volume: '第二卷 云涌', volume_path: 'chapters/v00002-第二卷-云涌' },
    { path: 'chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00002-第二节-夜色.md', file_name: 's00002-第二节-夜色.md', display_title: '第二节 夜色', index: 2, words: 180, status: 'draft', confirmed: false, updated_at: '', volume: '第二卷 云涌', volume_path: 'chapters/v00002-第二卷-云涌' },
  ],
}

describe('book-export-scope', () => {
  it('computes recursive stats, range totals, search expansion, and initial range derivation', () => {
    const index = buildExportOutlineIndex(SAMPLE_SUMMARY)
    expect(index.totalNonEmpty).toBe(5)
    expect(index.totalLeaves).toBe(6)
    expect(index.totalWords).toBe(1500)

    const vol1Range = computeRangeStats(
      index,
      'chapters/v00001-第一卷-风起/ch00002-第二章-空章.md',
      'chapters/v00001-第一卷-风起/ch00003-第三章-追光.md',
    )
    expect(vol1Range).toEqual({ leafCount: 2, nonEmptyCount: 1, emptyCount: 1, words: 300 })

    const dirRange = computeRangeStats(
      index,
      'chapters/v00002-第二卷-云涌/g01-上篇',
      'chapters/v00002-第二卷-云涌/ch00002-第二章-启航',
    )
    expect(dirRange).toEqual({ leafCount: 3, nonEmptyCount: 3, emptyCount: 0, words: 800 })

    // Invalid ancestor/descendant overlap and reversed order produce zero stats.
    expect(computeRangeStats(index, 'chapters/v00001-第一卷-风起', 'chapters/v00001-第一卷-风起/ch00001-第一章-开局.md').nonEmptyCount).toBe(0)
    expect(computeRangeStats(index, 'chapters/v00001-第一卷-风起/ch00003-第三章-追光.md', 'chapters/v00001-第一卷-风起/ch00001-第一章-开局.md').nonEmptyCount).toBe(0)

    // Search auto-expands collapsed ancestors to reveal matching descendants.
    const rows = flattenVisibleOutlineRows(index, new Set(), '', '夜色')
    expect(rows.map((row) => row.node.title)).toEqual(['第二卷 云涌', '第二章 启航', '第二节 夜色'])

    // Deriving range from directory selects its direct children; from leaf selects parent container.
    expect(deriveInitialRangeForNode(index, 'chapters/v00001-第一卷-风起')).toEqual({
      containerPath: 'chapters/v00001-第一卷-风起',
      fromPath: 'chapters/v00001-第一卷-风起/ch00001-第一章-开局.md',
      toPath: 'chapters/v00001-第一卷-风起/ch00003-第三章-追光.md',
    })
    expect(deriveInitialRangeForNode(index, 'chapters/v00001-第一卷-风起/ch00003-第三章-追光.md')).toEqual({
      containerPath: 'chapters/v00001-第一卷-风起',
      fromPath: 'chapters/v00001-第一卷-风起/ch00003-第三章-追光.md',
      toPath: 'chapters/v00001-第一卷-风起/ch00003-第三章-追光.md',
    })
    expect(deriveInitialRangeForNode(index, 'chapters/missing').containerPath).toBe(ALL_RANGE_CONTAINER)
  })
})

describe('BookExportDialog', () => {
  beforeEach(() => {
    getSummaryMock.mockReset()
    exportProjectBookMock.mockReset()
    downloadBookExportMock.mockReset()
    getSummaryMock.mockResolvedValue(SAMPLE_SUMMARY)
    exportProjectBookMock.mockResolvedValue({
      filename: '星河边境.txt',
      blob: new Blob(['content'], { type: 'text/plain' }),
    })
  })

  it('defaults to full book export and flushes draft before loading and exporting', async () => {
    const onBeforeExport = vi.fn(async () => true)
    const onClose = vi.fn()

    render(
      <BookExportDialog
        book={{ project_id: 'proj-1', name: '星河边境' }}
        onClose={onClose}
        onBeforeExport={onBeforeExport}
      />,
    )

    expect(await screen.findByText(/5 章 · 1,500 字|5 chapters · 1,500 words/i)).toBeInTheDocument()
    expect(screen.getByText(/已跳过 1 项空白|1 empty skipped/i)).toBeInTheDocument()

    const dialog = screen.getByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: /导出 TXT|Export TXT/i }))

    await waitFor(() => {
      expect(exportProjectBookMock).toHaveBeenCalledWith('proj-1', { format: 'txt' })
      expect(downloadBookExportMock).toHaveBeenCalledTimes(1)
      expect(onClose).toHaveBeenCalledTimes(1)
    })
    expect(onBeforeExport).toHaveBeenCalledTimes(2)
  })

  it('supports selecting intermediate groups, sections, collapsing parent rows by clicking row body, and disabling empty scopes', async () => {
    const onClose = vi.fn()

    render(
      <BookExportDialog
        book={{ project_id: 'proj-1', name: '星河边境' }}
        onClose={onClose}
      />,
    )

    await screen.findByText(/5 章 · 1,500 字|5 chapters · 1,500 words/i)
    fireEvent.click(screen.getByRole('radio', { name: /按目录|By outline/i }))

    // Clicking the whole parent row collapses and expands its children.
    const vol1Toggle = screen.getByRole('button', { name: /第一卷 风起/ })
    expect(vol1Toggle).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByRole('radio', { name: '第一章 开局' })).toBeInTheDocument()
    fireEvent.click(vol1Toggle)
    expect(vol1Toggle).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('radio', { name: '第一章 开局' })).not.toBeInTheDocument()

    // Selecting an empty volume disables export.
    fireEvent.click(screen.getByRole('radio', { name: '第三卷 空卷' }))
    const dialog = screen.getByRole('dialog')
    const exportBtn = within(dialog).getByRole('button', { name: /导出 TXT|Export TXT/i })
    expect(exportBtn).toBeDisabled()

    // Selecting an intermediate group exports that subtree.
    fireEvent.click(screen.getByRole('radio', { name: '上篇' }))
    expect(exportBtn).not.toBeDisabled()
    fireEvent.click(exportBtn)

    await waitFor(() => {
      expect(exportProjectBookMock).toHaveBeenCalledWith('proj-1', {
        format: 'txt',
        target: 'chapters/v00002-第二卷-云涌/g01-上篇',
      })
      expect(onClose).toHaveBeenCalledTimes(1)
    })
  })

  it('pre-selects initialTargetPath in node mode and carries container into range mode', async () => {
    const onClose = vi.fn()

    render(
      <BookExportDialog
        book={{
          project_id: 'proj-1',
          name: '星河边境',
          initialTargetPath: 'chapters/v00001-第一卷-风起',
        }}
        onClose={onClose}
      />,
    )

    const vol1Radio = await screen.findByRole('radio', { name: '第一卷 风起' })
    expect(vol1Radio).toBeChecked()

    // Switching to range mode inherits volume 1 endpoints automatically.
    fireEvent.click(screen.getByRole('radio', { name: /起止范围|Range/i }))
    expect(await screen.findByText(/2 章 · 700 字|2 chapters · 700 words/i)).toBeInTheDocument()

    const dialog = screen.getByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: /导出 TXT|Export TXT/i }))

    await waitFor(() => {
      expect(exportProjectBookMock).toHaveBeenCalledWith('proj-1', {
        format: 'txt',
        from: 'chapters/v00001-第一卷-风起/ch00001-第一章-开局.md',
        to: 'chapters/v00001-第一卷-风起/ch00003-第三章-追光.md',
      })
    })
  })

  it('shows flush error when draft save is blocked', async () => {
    render(
      <BookExportDialog
        book={{ project_id: 'proj-1', name: '星河边境' }}
        onClose={vi.fn()}
        onBeforeExport={vi.fn(async () => false)}
      />,
    )

    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(getSummaryMock).not.toHaveBeenCalled()
  })
})
