import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ChapterSummary, WorkspaceSummary } from '@/lib/api'
import {
  ALL_RANGE_CONTAINER,
  BookExportDialog,
  buildExportOutlineIndex,
  computeRangeStats,
  deriveInitialRangeForNode,
  flattenVisibleOutlineRows,
} from './BookExportDialog'

const getSummaryMock = vi.fn()
const exportProjectBookMock = vi.fn()
const downloadBookExportMock = vi.fn()

vi.mock('@/lib/api', () => ({
  getProjectBookSummary: (...args: unknown[]) => getSummaryMock(...args),
  exportProjectBook: (...args: unknown[]) => exportProjectBookMock(...args),
  downloadBookExport: (...args: unknown[]) => downloadBookExportMock(...args),
}))

const ch = (path: string, display_title: string, index: number, words: number, volume: string, volume_path: string): ChapterSummary => ({
  path, file_name: path.split('/').pop()!, display_title, index, words, status: words > 0 ? 'draft' : 'empty', confirmed: false, updated_at: '', volume, volume_path,
})

const V1 = 'chapters/v00001-第一卷-风起'
const V2 = 'chapters/v00002-第二卷-云涌'
const SAMPLE_SUMMARY: WorkspaceSummary = {
  title: '星河边境', author: 'Denova', structure: 'volumes', chapter_count: 6, total_words: 1500, chapter_plans: [],
  manuscript: [
    { path: V1, title: '第一卷 风起', directory: true, children: [
      { path: `${V1}/ch00001-第一章-开局.md`, title: '第一章 开局', directory: false },
      { path: `${V1}/ch00002-第二章-空章.md`, title: '第二章 空章', directory: false },
      { path: `${V1}/ch00003-第三章-追光.md`, title: '第三章 追光', directory: false },
    ] },
    { path: V2, title: '第二卷 云涌', directory: true, children: [
      { path: `${V2}/g01-上篇`, title: '上篇', directory: true, children: [
        { path: `${V2}/g01-上篇/ch00001-第一章-远行.md`, title: '第一章 远行', directory: false },
      ] },
      { path: `${V2}/ch00002-第二章-启航`, title: '第二章 启航', directory: true, children: [
        { path: `${V2}/ch00002-第二章-启航/s00001-第一节-清晨.md`, title: '第一节 清晨', directory: false },
        { path: `${V2}/ch00002-第二章-启航/s00002-第二节-夜色.md`, title: '第二节 夜色', directory: false },
      ] },
    ] },
    { path: 'chapters/v00003-第三卷-空卷', title: '第三卷 空卷', directory: true, children: [] },
  ],
  chapters: [
    ch(`${V1}/ch00001-第一章-开局.md`, '第一章 开局', 1, 400, '第一卷 风起', V1),
    ch(`${V1}/ch00002-第二章-空章.md`, '第二章 空章', 2, 0, '第一卷 风起', V1),
    ch(`${V1}/ch00003-第三章-追光.md`, '第三章 追光', 3, 300, '第一卷 风起', V1),
    ch(`${V2}/g01-上篇/ch00001-第一章-远行.md`, '第一章 远行', 1, 500, '第二卷 云涌', V2),
    ch(`${V2}/ch00002-第二章-启航/s00001-第一节-清晨.md`, '第一节 清晨', 1, 120, '第二卷 云涌', V2),
    ch(`${V2}/ch00002-第二章-启航/s00002-第二节-夜色.md`, '第二节 夜色', 2, 180, '第二卷 云涌', V2),
  ],
}

describe('book-export-scope', () => {
  it('computes recursive stats, range totals, search expansion, and initial range derivation', () => {
    const index = buildExportOutlineIndex(SAMPLE_SUMMARY)
    expect([index.totalNonEmpty, index.totalLeaves, index.totalWords]).toEqual([5, 6, 1500])
    expect(computeRangeStats(index, `${V1}/ch00002-第二章-空章.md`, `${V1}/ch00003-第三章-追光.md`)).toEqual({ leafCount: 2, nonEmptyCount: 1, emptyCount: 1, words: 300 })
    expect(computeRangeStats(index, `${V2}/g01-上篇`, `${V2}/ch00002-第二章-启航`)).toEqual({ leafCount: 3, nonEmptyCount: 3, emptyCount: 0, words: 800 })
    expect(computeRangeStats(index, V1, `${V1}/ch00001-第一章-开局.md`).nonEmptyCount).toBe(0)
    expect(computeRangeStats(index, `${V1}/ch00003-第三章-追光.md`, `${V1}/ch00001-第一章-开局.md`).nonEmptyCount).toBe(0)
    expect(flattenVisibleOutlineRows(index, new Set(), '', '夜色').map((r) => r.node.title)).toEqual(['第二卷 云涌', '第二章 启航', '第二节 夜色'])
    expect(deriveInitialRangeForNode(index, V1)).toEqual({ containerPath: V1, fromPath: `${V1}/ch00001-第一章-开局.md`, toPath: `${V1}/ch00003-第三章-追光.md` })
    expect(deriveInitialRangeForNode(index, `${V1}/ch00003-第三章-追光.md`)).toEqual({ containerPath: V1, fromPath: `${V1}/ch00003-第三章-追光.md`, toPath: `${V1}/ch00003-第三章-追光.md` })
    expect(deriveInitialRangeForNode(index, 'chapters/missing').containerPath).toBe(ALL_RANGE_CONTAINER)
  })
})

describe('BookExportDialog', () => {
  beforeEach(() => {
    getSummaryMock.mockReset().mockResolvedValue(SAMPLE_SUMMARY)
    exportProjectBookMock.mockReset().mockResolvedValue({ filename: '星河边境.txt', blob: new Blob(['content'], { type: 'text/plain' }) })
    downloadBookExportMock.mockReset()
  })

  it('defaults to full book export and flushes draft before loading and exporting', async () => {
    const onBeforeExport = vi.fn(async () => true)
    const onClose = vi.fn()
    render(<BookExportDialog book={{ project_id: 'proj-1', name: '星河边境' }} onClose={onClose} onBeforeExport={onBeforeExport} />)
    expect(await screen.findByText(/5 章 · 1,500 字|5 chapters · 1,500 words/i)).toBeInTheDocument()
    expect(screen.getByText(/已跳过 1 项空白|1 empty skipped/i)).toBeInTheDocument()
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: /导出 TXT|Export TXT/i }))
    await waitFor(() => {
      expect(exportProjectBookMock).toHaveBeenCalledWith('proj-1', { format: 'txt' })
      expect(downloadBookExportMock).toHaveBeenCalledTimes(1)
      expect(onClose).toHaveBeenCalledTimes(1)
    })
    expect(onBeforeExport).toHaveBeenCalledTimes(2)
  })

  it('supports selecting intermediate groups, collapsing parent rows by clicking row body, and disabling empty scopes', async () => {
    const onClose = vi.fn()
    render(<BookExportDialog book={{ project_id: 'proj-1', name: '星河边境' }} onClose={onClose} />)
    await screen.findByText(/5 章 · 1,500 字|5 chapters · 1,500 words/i)
    fireEvent.click(screen.getByRole('radio', { name: /按目录|By outline/i }))
    const vol1Toggle = screen.getByRole('button', { name: /第一卷 风起/ })
    expect(vol1Toggle).toHaveAttribute('aria-expanded', 'true')
    fireEvent.click(vol1Toggle)
    expect(vol1Toggle).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('radio', { name: '第一章 开局' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('radio', { name: '第三卷 空卷' }))
    const exportBtn = within(screen.getByRole('dialog')).getByRole('button', { name: /导出 TXT|Export TXT/i })
    expect(exportBtn).toBeDisabled()
    fireEvent.click(screen.getByRole('radio', { name: '上篇' }))
    expect(exportBtn).not.toBeDisabled()
    fireEvent.click(exportBtn)
    await waitFor(() => {
      expect(exportProjectBookMock).toHaveBeenCalledWith('proj-1', { format: 'txt', target: `${V2}/g01-上篇` })
      expect(onClose).toHaveBeenCalledTimes(1)
    })
  })

  it('pre-selects initialTargetPath in node mode and carries container into range mode', async () => {
    render(<BookExportDialog book={{ project_id: 'proj-1', name: '星河边境', initialTargetPath: V1 }} onClose={vi.fn()} />)
    expect(await screen.findByRole('radio', { name: '第一卷 风起' })).toBeChecked()
    fireEvent.click(screen.getByRole('radio', { name: /起止范围|Range/i }))
    expect(await screen.findByText(/2 章 · 700 字|2 chapters · 700 words/i)).toBeInTheDocument()
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: /导出 TXT|Export TXT/i }))
    await waitFor(() => {
      expect(exportProjectBookMock).toHaveBeenCalledWith('proj-1', { format: 'txt', from: `${V1}/ch00001-第一章-开局.md`, to: `${V1}/ch00003-第三章-追光.md` })
    })
  })

  it('shows flush error when draft save is blocked', async () => {
    render(<BookExportDialog book={{ project_id: 'proj-1', name: '星河边境' }} onClose={vi.fn()} onBeforeExport={vi.fn(async () => false)} />)
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(getSummaryMock).not.toHaveBeenCalled()
  })
})
