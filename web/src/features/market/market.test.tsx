import { StrictMode, useState } from 'react'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { discardPreview, exchange, previewSource, type ExportResource, type Installation, type MarketEntry, type PackagePreview } from './api'
import { ExportDialog } from './MarketDialogs'
import { MarketEntryDetail } from './ResourceCenterView'
import { ImportResourcePicker, ResourcePreview } from './ResourcePicker'

vi.mock('@/lib/api', () => ({ getBooks: vi.fn().mockResolvedValue([]) }))
vi.mock('./api', async (orig) => ({ ...await orig<typeof import('./api')>(), exchange: vi.fn(), previewSource: vi.fn(), discardPreview: vi.fn() }))

const choices: ExportResource[] = [
  { local: { kind: 'preset.narrative', scope: 'global', id: 'steady' }, name: 'Steady' },
  { local: { kind: 'preset.image', scope: 'global', id: 'ink' }, name: 'Ink' },
  { local: { kind: 'preset.narrative', scope: 'global', id: 'brisk' }, name: 'Brisk', description: 'Fast pacing' },
]
const packCandidate: PackagePreview = {
  candidate_id: 'mixed', package: { id: 'mixed', name: 'Mixed' }, format: 'denova.resource-pack',
  resources: [
    { id: 'narrative', kind: 'preset.narrative', name: 'Quiet mystery', path: 'narrative.json', requires: ['style'], digest: '1' },
    { id: 'style', kind: 'style.reference', name: 'Prose style', path: 'style.md', digest: '2' },
    { id: 'ink', kind: 'preset.image', name: 'Ink', path: 'ink.json', description: 'Monochrome scenes', digest: '3' },
    { id: 'color', kind: 'preset.image', name: 'Color', path: 'color.json', digest: '4' },
  ],
}
const mockInst = (pkg: Installation['package'], local: ExportResource['local'], project_id?: string) =>
  ({ installation_id: 'installed', package: pkg, source: { kind: 'file' }, tracking: 'tracked', update_mode: 'manual', updated_at: '', project_id, bindings: [{ resource_id: 'r', local, ownership: 'owned', source_digest: '1' }] }) as Installation

function Picker({ pack = packCandidate, initial = [], onChange = () => {} }: { pack?: PackagePreview; initial?: string[]; onChange?: (ids: string[]) => void }) {
  const [selected, setSelected] = useState(initial)
  return <ImportResourcePicker previewID="preview" candidate={pack} selected={selected} onChange={(ids) => { setSelected(ids); onChange(ids) }} />
}

describe('ExportDialog', () => {
  beforeEach(() => {
    vi.mocked(exchange).mockReset().mockImplementation(async (p) => p === '/export-resources' ? choices : p === '/export-definitions' ? [] : p === '/exports' ? { resources: [], files: 2, bytes: 100 } : (() => { throw new Error(`Unexpected: ${p}`) })())
  })

  it('groups interleaved resources and submits the exact selection after bulk and partial changes', async () => {
    render(<ExportDialog onClose={vi.fn()} />)
    const narrative = await screen.findByRole('group', { name: '叙事风格' }), header = within(narrative).getByRole('button', { name: /叙事风格/ })
    expect(header).toHaveAttribute('aria-expanded', 'false')
    header.focus(); fireEvent.keyDown(header, { key: 'ArrowDown' })
    expect(screen.getByRole('button', { name: '图像方案' })).toHaveFocus()
    expect(screen.queryByRole('checkbox', { name: 'Steady' })).not.toBeInTheDocument()
    fireEvent.click(header); fireEvent.click(within(narrative).getByRole('checkbox', { name: '全选叙事风格' }))
    expect(screen.getByRole('checkbox', { name: 'Steady' })).toBeChecked(); expect(screen.getByRole('checkbox', { name: 'Brisk' })).toBeChecked()
    fireEvent.click(screen.getByRole('checkbox', { name: 'Brisk' }))
    expect(within(narrative).getByRole('checkbox', { name: '全选叙事风格' })).toBePartiallyChecked()
    fireEvent.click(header)
    expect(header).toHaveAttribute('aria-expanded', 'false'); expect(header).toHaveTextContent('已选 1 / 2')
    fireEvent.change(screen.getByLabelText('资源包名称'), { target: { value: 'Grouped export' } })
    fireEvent.click(screen.getByRole('button', { name: '预览导出' }))
    await waitFor(() => expect(exchange).toHaveBeenCalledWith('/exports', expect.objectContaining({ resources: [choices[0].local] })))
  })

  it('limits bulk actions to search matches, preserves hidden selections, and restores collapsed groups', async () => {
    render(<ExportDialog initialResources={[choices[0].local, choices[1].local]} onClose={vi.fn()} />)
    await screen.findByText('已选 2 项')
    const search = screen.getByRole('textbox', { name: '搜索名称、描述或类型' })
    fireEvent.change(search, { target: { value: '  fast PACING  ' } })
    expect(screen.queryByRole('group', { name: '图像方案' })).not.toBeInTheDocument(); expect(screen.getByRole('checkbox', { name: 'Brisk' })).toBeVisible()
    const matchBox = screen.getByRole('checkbox', { name: '全选叙事风格的搜索结果' })
    fireEvent.click(matchBox); expect(screen.getByText('已选 3 项')).toBeVisible()
    fireEvent.click(matchBox); expect(screen.getByText('已选 2 项')).toBeVisible()
    fireEvent.change(search, { target: { value: '图像方案' } }); expect(screen.getByRole('checkbox', { name: 'Ink' })).toBeChecked()
    fireEvent.change(search, { target: { value: 'missing resource' } })
    expect(screen.getByText('没有匹配的内容，已有选择保持不变。')).toBeVisible(); expect(screen.getByText('已选 2 项')).toBeVisible()
    fireEvent.change(search, { target: { value: '' } })
    const narrative = screen.getByRole('group', { name: '叙事风格' })
    expect(within(narrative).getByRole('button')).toHaveAttribute('aria-expanded', 'false'); expect(within(narrative).getByRole('checkbox')).toBePartiallyChecked()
    fireEvent.click(screen.getByRole('button', { name: '清空选择' }))
    expect(screen.getByText('已选 0 项')).toBeVisible(); expect(screen.getByRole('button', { name: '预览导出' })).toBeDisabled()
  })

  it('shows an empty library without offering an export', async () => {
    vi.mocked(exchange).mockResolvedValue([])
    render(<ExportDialog onClose={vi.fn()} />)
    expect(await screen.findByText('暂无可导出的资源')).toBeVisible(); expect(screen.getByRole('button', { name: '预览导出' })).toBeDisabled()
  })

  describe.each([['lore.collection', '资料集合', '项目全部资料'], ['game.openings', '开场白集合', '作品中的全部开场白']] as const)('%s export scope', (kind, label, projectLabel) => {
    const all = { kind, scope: 'project', project_id: 'book', id: 'all' }, acquired = { ...all, id: 'acquired' }
    beforeEach(() => { vi.mocked(exchange).mockImplementation(async (p) => p.startsWith('/export-resources') ? [{ local: all, name: 'Lore', item_count: 310 }, { local: acquired, name: 'Imported lore', item_count: 300 }] : []) })
    it('offers the whole project collection without overlapping acquired subsets', async () => {
      render(<ExportDialog projectID="book" onClose={vi.fn()} />)
      await waitFor(() => expect(screen.getByRole('checkbox', { name: `全选${label}` })).toBeEnabled())
      fireEvent.click(screen.getByRole('button', { name: label }))
      expect(screen.getByRole('checkbox', { name: projectLabel })).toBeVisible(); expect(screen.queryByText('Imported lore')).not.toBeInTheDocument()
    })
    it('reexports an acquired collection without implicitly including unrelated project lore', async () => {
      render(<ExportDialog installation={mockInst({ id: 'pack', name: 'Imported lore' }, acquired, 'book')} onClose={vi.fn()} />)
      await waitFor(() => expect(screen.getByRole('checkbox', { name: `全选${label}` })).toBeEnabled())
      fireEvent.click(screen.getByRole('button', { name: label }))
      expect(screen.getByRole('checkbox', { name: /Imported lore/ })).toBeChecked(); expect(screen.queryByText(projectLabel)).not.toBeInTheDocument()
    })
  })

  describe('package presentation metadata', () => {
    const info = { id: 'localized', name: '中文资源包', description: '中文简介', author: 'Author', version: '1.0.0', locale: 'zh-CN', usage: '导入后选用', compatibility: '需要模型', tags: ['writing'], translations: { 'en-US': { name: 'Creative kit', description: 'Writing resources', usage: 'Select after import' } } }
    it('preserves the full manifest when reexporting an installation', async () => {
      render(<ExportDialog installation={mockInst(info, choices[0].local)} onClose={vi.fn()} />)
      await screen.findByText('已选 1 项'); fireEvent.click(screen.getByRole('button', { name: '预览导出' }))
      await waitFor(() => expect(exchange).toHaveBeenCalledWith('/exports', expect.objectContaining({ package: info })))
    })
    it('preserves the full manifest when reusing a saved export definition', async () => {
      const def = { package: info, resources: [choices[0].local], revision: '1' }
      vi.mocked(exchange).mockImplementation(async (p, _b, m) => p === '/export-definitions' ? (m === 'PUT' ? def : [def]) : p === '/export-resources' ? choices : { resources: [], files: 2, bytes: 100 })
      render(<ExportDialog onClose={vi.fn()} />)
      await screen.findByText('已保存的导出组合')
      fireEvent.keyDown(screen.getAllByRole('combobox')[0], { key: 'Enter' }); fireEvent.click(await screen.findByRole('option', { name: info.name }))
      await screen.findByText('已选 1 项'); fireEvent.click(screen.getByRole('button', { name: '预览导出' }))
      await waitFor(() => expect(exchange).toHaveBeenCalledWith('/exports', expect.objectContaining({ package: info })))
      await waitFor(() => expect(exchange).toHaveBeenCalledWith('/export-definitions', expect.objectContaining({ package: info }), 'PUT'))
    })
  })
})

describe('ImportResourcePicker & ResourcePreview', () => {
  it('keeps required resources selected and releases them with their parent', () => {
    render(<Picker />)
    fireEvent.click(screen.getByRole('checkbox', { name: 'Quiet mystery' }))
    expect(screen.getByText('已选 2 / 4 项')).toBeVisible()
    const dep = screen.getByRole('checkbox', { name: 'Prose style' })
    expect(dep).toBeChecked(); expect(dep).toBeDisabled(); expect(screen.getByText('已自动包含：其他所选内容需要此资源')).toBeVisible()
    fireEvent.click(screen.getByRole('checkbox', { name: 'Quiet mystery' }))
    expect(dep).not.toBeChecked(); expect(dep).toBeEnabled()
  })

  it('limits group selection to matches, preserves hidden selections, and previews resources', async () => {
    const files = [{ path: 'ink.json', bytes: 100 }]
    vi.mocked(exchange).mockReset().mockResolvedValueOnce({ files, binary: false, truncated: false }).mockResolvedValueOnce({ files, path: 'ink.json', content: JSON.stringify({ content: 'Readable content' }), binary: false, truncated: false })
    render(<Picker />)
    fireEvent.click(screen.getByRole('checkbox', { name: 'Quiet mystery' }))
    const search = screen.getByRole('textbox', { name: '搜索名称、描述或类型' })
    fireEvent.change(search, { target: { value: 'monochrome' } })
    fireEvent.click(within(screen.getByRole('group', { name: '图像方案' })).getByRole('checkbox', { name: '全选图像方案的搜索结果' }))
    expect(screen.getByText('已选 3 / 4 项')).toBeVisible()
    fireEvent.change(search, { target: { value: '' } })
    expect(screen.getByRole('checkbox', { name: 'Color' })).not.toBeChecked(); expect(screen.getByRole('checkbox', { name: '全选图像方案' })).toBePartiallyChecked()
    fireEvent.click(screen.getByRole('button', { name: '预览 Ink' }))
    expect(await within(screen.getByRole('dialog', { name: 'Ink' })).findByText('Readable content')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: '关闭' })); fireEvent.click(screen.getByRole('button', { name: '清空选择' }))
    expect(screen.getByText('已选 0 / 4 项')).toBeVisible()
  })

  it('preserves partial lore selections and required items without silently adding the rest of the group', () => {
    const pack: PackagePreview = { ...packCandidate, resources: [{ id: 'game', kind: 'preset.game_planning', name: 'Harbor game', path: 'game.json', requires: ['harbor'], digest: '1' }, { id: 'harbor', kind: 'lore.collection', name: 'Harbor', path: 'harbor.json', digest: '2' }, { id: 'island', kind: 'lore.collection', name: 'Island', path: 'island.json', digest: '3' }] }
    const onChange = vi.fn()
    render(<Picker pack={pack} initial={['game']} onChange={onChange} />)
    const box = screen.getByRole('checkbox', { name: '全选资料' })
    expect(box).toBePartiallyChecked(); expect(screen.getByText('已选 2 / 3 项')).toBeVisible(); expect(onChange).not.toHaveBeenCalled()
    fireEvent.click(box); expect(onChange).toHaveBeenLastCalledWith(['game', 'harbor', 'island'])
    fireEvent.click(box); expect(onChange).toHaveBeenLastCalledWith(['game']); expect(box).toBePartiallyChecked()
    fireEvent.click(screen.getByRole('button', { name: '资料' })); expect(screen.getByText('已自动包含：其他所选内容需要此资源')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: '清空选择' })); expect(box).not.toBeChecked(); expect(screen.getByText('已选 0 / 3 项')).toBeVisible()
  })

  it.each([['lore.collection', '资料'], ['game.openings', '开场白']] as const)('selects %s collections independently and displays their item counts', (kind, label) => {
    const pack: PackagePreview = { ...packCandidate, resources: [{ id: 'world', kind, name: 'World', path: 'lore.json', digest: '1', item_count: 300 }, { id: 'extra', kind, name: 'Extra world', path: 'extra.json', digest: '2', item_count: 20 }] }
    const onChange = vi.fn()
    render(<Picker pack={pack} initial={[]} onChange={onChange} />)
    fireEvent.click(screen.getByRole('button', { name: label })); expect(screen.getByText('300 项内容 · 一个集合文件')).toBeVisible()
    fireEvent.click(screen.getByRole('checkbox', { name: 'World' })); expect(onChange).toHaveBeenLastCalledWith(['world']); expect(screen.getByRole('checkbox', { name: 'Extra world' })).not.toBeChecked()
  })

  it('opens a single file automatically and renders lore prose separately from JSON', async () => {
    const files = [{ path: 'lore.json', bytes: 200 }]
    vi.mocked(exchange).mockReset().mockResolvedValueOnce({ files, binary: false, truncated: false }).mockResolvedValueOnce({ files, path: 'lore.json', content: JSON.stringify({ enabled: true, content: '# Harbor\nA quiet harbor.' }), binary: false, truncated: false })
    render(<ResourcePreview previewID="p" candidateID="c" resourceID="r" />)
    expect(await screen.findByRole('heading', { name: 'Harbor' })).toBeVisible(); expect(screen.getByText('A quiet harbor.')).toBeVisible(); expect(screen.getByText('查看源文件')).toBeVisible()
  })
})

it('MarketEntryDetail browses catalog metadata without downloading and delegates acquisition on demand', () => {
  vi.mocked(previewSource).mockClear(); vi.mocked(discardPreview).mockClear()
  const detail: MarketEntry = { id: 'mixed', name: { 'zh-CN': '混合包' }, description: { 'zh-CN': '写作与游戏资源' }, author: 'Author', kinds: ['preset.image'], tags: ['writing'], format: 'denova.resource-pack', updated_at: '2026-09-25', source: { kind: 'github', url: 'https://github.com/author/repo', ref: 'main', path: 'resources/mixed' } }
  const onImport = vi.fn(), view = render(<StrictMode><MarketEntryDetail detail={detail} acquired={0} onBack={vi.fn()} onManage={vi.fn()} onImport={onImport} /></StrictMode>)
  expect(screen.getByRole('link', { name: 'github.com/author/repo' })).toBeVisible(); expect(screen.getByText('· resources/mixed')).toBeVisible()
  expect(screen.queryByRole('checkbox')).not.toBeInTheDocument(); expect(previewSource).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole('button', { name: '获取资源包' })); expect(onImport).toHaveBeenCalledWith(detail.source)
  view.unmount(); expect(previewSource).not.toHaveBeenCalled(); expect(discardPreview).not.toHaveBeenCalled()
})
