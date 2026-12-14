import { act, renderHook, waitFor } from '@testing-library/react'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { LoreItem, WorkspaceSummary } from '@/lib/api'
import type { ProjectFileDocument } from '@/lib/api-client/project-files'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import { EMPTY_REFERENCE_PANE_STATE, currentReferenceTarget, type WritingReferencePaneState } from './reference-pane-state'
import { useWritingReferencePane } from './use-writing-reference-pane'

const SUMMARY: WorkspaceSummary = {
  structure: 'chapters', manuscript: [], title: 'Test Book', author: '', chapter_count: 2, total_words: 800, chapter_plans: [],
  outline: { path: 'setting/outline.md', title: 'Outline', excerpt: '', words: 200, updated_at: '' },
  chapters: [
    { path: 'chapters/ch01.md', file_name: 'ch01.md', display_title: 'Chapter 1', index: 1, words: 400, status: 'draft', confirmed: false, updated_at: '', volume: '', volume_path: '' },
    { path: 'chapters/ch02.md', file_name: 'ch02.md', display_title: 'Chapter 2', index: 2, words: 400, status: 'draft', confirmed: false, updated_at: '', volume: '', volume_path: '' },
  ],
}
const LORE: LoreItem[] = [{
  id: 'lin', name: '林清霜', type: 'character', type_source: 'manual', enabled: true, importance: 'major',
  load_mode: 'resident', keywords: [], tags: [], brief_description: '药铺女东家', content: '', created_at: '', updated_at: '',
}]

function mountPane(fileDocuments: ReadonlyMap<string, ProjectFileDocument> = new Map()) {
  const ensureFileDocument = vi.fn(async () => 'loaded' as const)
  const selectPrimaryFile = vi.fn(async () => true)
  const hook = renderHook(() => {
    const [state, setState] = useState<WritingReferencePaneState>(EMPTY_REFERENCE_PANE_STATE)
    const [outlineVisible, setOutlineVisible] = useState(true)
    const pane = useWritingReferencePane({
      projectId: 'proj-1', state, setState, summary: SUMMARY, selectedFile: 'chapters/ch02.md', loreItems: LORE,
      fileDocuments, ensureFileDocument, selectPrimaryFile, outlineVisible, setOutlineVisible,
    })
    return { state, outlineVisible, setOutlineVisible, pane }
  })
  return { ...hook, ensureFileDocument, selectPrimaryFile }
}

describe('useWritingReferencePane', () => {
  beforeEach(() => {
    window.localStorage.clear()
    Object.defineProperty(window, 'innerWidth', { value: 1440, configurable: true })
  })

  it('auto-collapses the outline sidebar on tight center width and restores it on close', async () => {
    const { result, ensureFileDocument } = mountPane()
    act(() => { result.current.pane.registerCenterWidthGetter(() => 620); result.current.pane.togglePane() })
    expect(result.current.state.open).toBe(true)
    expect(currentReferenceTarget(result.current.state)).toEqual({ kind: 'file', path: 'setting/outline.md' })
    expect(result.current.outlineVisible).toBe(false)
    await waitFor(() => expect(ensureFileDocument).toHaveBeenCalledWith('setting/outline.md'))

    act(() => { result.current.pane.closePane() })
    expect(result.current.state.open).toBe(false)
    expect(result.current.outlineVisible).toBe(true)
  })

  it('respects manual outline toggles while the reference pane is open', () => {
    const { result } = mountPane()
    act(() => { result.current.pane.registerCenterWidthGetter(() => 600); result.current.pane.togglePane() })
    expect(result.current.outlineVisible).toBe(false)

    act(() => { result.current.pane.clearAutoCollapsedOutline(); result.current.setOutlineVisible(true) })
    act(() => { result.current.pane.clearAutoCollapsedOutline(); result.current.setOutlineVisible(false) })
    act(() => { result.current.pane.closePane() })
    expect(result.current.outlineVisible).toBe(false)
  })

  it('swaps reference file with primary editor and surfaces missing revision cleanly', async () => {
    const missingDoc: ProjectFileDocument = {
      project_id: 'proj-1', path: 'chapters/deleted.md', revision: MISSING_WORKSPACE_REVISION,
      kind: 'text', mime_type: 'text/markdown', size: 0, editable: true, content: '',
    }
    const { result, selectPrimaryFile } = mountPane(new Map([['chapters/deleted.md', missingDoc]]))

    act(() => { result.current.pane.openTarget({ kind: 'file', path: 'setting/outline.md' }) })
    await act(async () => { await result.current.pane.swapWithPrimary({ kind: 'file', path: 'setting/outline.md' }) })
    expect(selectPrimaryFile).toHaveBeenCalledWith('setting/outline.md')
    expect(currentReferenceTarget(result.current.state)).toEqual({ kind: 'file', path: 'chapters/ch02.md' })

    act(() => { result.current.pane.openTarget({ kind: 'file', path: 'chapters/deleted.md' }) })
    expect(result.current.pane.fileLoadStatus).toBe('missing')
  })
})
