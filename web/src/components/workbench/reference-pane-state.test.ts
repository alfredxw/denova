// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from 'vitest'
import type { LoreItem, WorkspaceSummary } from '@/lib/api'
import {
  AUTO_COLLAPSE_OUTLINE_CENTER_WIDTH_PX,
  EMPTY_REFERENCE_PANE_STATE,
  canGoBackInReference,
  canGoForwardInReference,
  closeReferencePane,
  currentReferenceTarget,
  navigateReferenceHistory,
  openReferenceTarget,
  persistReferencePanePreference,
  readReferencePanePreference,
  resolveDefaultReferenceTarget,
  rewriteReferencePanePaths,
  shouldAutoCollapseOutlineForSplit,
} from './reference-pane-state'

function makeSummary(overrides: Partial<WorkspaceSummary> = {}): WorkspaceSummary {
  return {
    structure: 'chapters',
    manuscript: [],
    title: 'Test Book',
    author: '',
    chapter_count: 2,
    total_words: 1000,
    chapters: [
      { path: 'chapters/ch01.md', file_name: 'ch01.md', display_title: 'Chapter 1', index: 1, words: 500, status: 'draft', confirmed: false, updated_at: '', volume: '', volume_path: '' },
      { path: 'chapters/ch02.md', file_name: 'ch02.md', display_title: 'Chapter 2', index: 2, words: 500, status: 'draft', confirmed: false, updated_at: '', volume: '', volume_path: '' },
    ],
    chapter_plans: [],
    ...overrides,
  }
}

function makeLore(id: string, enabled = true): LoreItem {
  return {
    id,
    name: `Lore ${id}`,
    type: 'character',
    type_source: 'manual',
    enabled,
    importance: 'major',
    load_mode: 'resident',
    keywords: [],
    tags: [],
    brief_description: '',
    content: '',
    created_at: '',
    updated_at: '',
  }
}

describe('reference-pane-state', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('pushes history, deduplicates adjacent targets, supports back/forward, and caps length', () => {
    let state = EMPTY_REFERENCE_PANE_STATE
    state = openReferenceTarget(state, { kind: 'file', path: 'setting/outline.md' })
    expect(state.open).toBe(true)
    expect(currentReferenceTarget(state)).toEqual({ kind: 'file', path: 'setting/outline.md' })
    expect(canGoBackInReference(state)).toBe(false)

    // Opening the same target again does not create duplicate stack entries.
    state = openReferenceTarget(state, { kind: 'file', path: 'setting/outline.md' })
    expect(state.entries).toHaveLength(1)

    state = openReferenceTarget(state, { kind: 'lore-item', itemId: 'hero' })
    state = openReferenceTarget(state, { kind: 'file', path: 'chapters/ch01.md' })
    expect(canGoBackInReference(state)).toBe(true)
    expect(canGoForwardInReference(state)).toBe(false)

    state = navigateReferenceHistory(state, -1)
    expect(currentReferenceTarget(state)).toEqual({ kind: 'lore-item', itemId: 'hero' })
    expect(canGoForwardInReference(state)).toBe(true)

    // Opening a new entry from middle of stack discards forward entries.
    state = openReferenceTarget(state, { kind: 'lore-item', itemId: 'villain' })
    expect(canGoForwardInReference(state)).toBe(false)
    expect(state.entries).toEqual([
      { kind: 'file', path: 'setting/outline.md' },
      { kind: 'lore-item', itemId: 'hero' },
      { kind: 'lore-item', itemId: 'villain' },
    ])

    // Bounded history cap.
    for (let i = 0; i < 30; i += 1) {
      state = openReferenceTarget(state, { kind: 'file', path: `chapters/extra-${i}.md` })
    }
    expect(state.entries).toHaveLength(20)
    expect(currentReferenceTarget(state)).toEqual({ kind: 'file', path: 'chapters/extra-29.md' })

    state = closeReferencePane(state)
    expect(state.open).toBe(false)
    expect(currentReferenceTarget(state)).toEqual({ kind: 'file', path: 'chapters/extra-29.md' })
  })

  it('resolves default first-open target using latest chapter plan -> outline -> previous chapter -> lore -> current file', () => {
    const plan = { path: 'setting/chapter-groups/plan-01.md', title: 'Plan 1', excerpt: '', words: 100, updated_at: '' }
    const outline = { path: 'setting/outline.md', title: 'Outline', excerpt: '', words: 200, updated_at: '' }
    const lore = [makeLore('lin')]

    // 1. Latest chapter plan wins.
    expect(resolveDefaultReferenceTarget({
      summary: makeSummary({ chapter_plans: [plan], outline }),
      selectedFile: 'chapters/ch02.md',
      loreItems: lore,
    })).toEqual({ kind: 'file', path: plan.path })

    // 2. Falls back to outline when chapter plan is already active or absent.
    expect(resolveDefaultReferenceTarget({
      summary: makeSummary({ chapter_plans: [plan], outline }),
      selectedFile: plan.path,
      loreItems: lore,
    })).toEqual({ kind: 'file', path: outline.path })

    // 3. Falls back to previous chapter relative to active chapter.
    expect(resolveDefaultReferenceTarget({
      summary: makeSummary(),
      selectedFile: 'chapters/ch02.md',
      loreItems: lore,
    })).toEqual({ kind: 'file', path: 'chapters/ch01.md' })

    // 4. Falls back to enabled Lore item when no other chapter/outline exists.
    expect(resolveDefaultReferenceTarget({
      summary: makeSummary({ chapters: [makeSummary().chapters[0]] }),
      selectedFile: 'chapters/ch01.md',
      loreItems: [makeLore('disabled-item', false), makeLore('hero', true)],
    })).toEqual({ kind: 'lore-item', itemId: 'hero' })

    // 5. Falls back to same-document mirror when only the current file exists.
    expect(resolveDefaultReferenceTarget({
      summary: makeSummary({ chapters: [makeSummary().chapters[0]] }),
      selectedFile: 'chapters/ch01.md',
      loreItems: [],
    })).toEqual({ kind: 'file', path: 'chapters/ch01.md' })
  })

  it('rewrites renamed or moved file paths across navigation history', () => {
    let state = EMPTY_REFERENCE_PANE_STATE
    state = openReferenceTarget(state, { kind: 'file', path: 'chapters/vol1/ch01.md' })
    state = openReferenceTarget(state, { kind: 'lore-item', itemId: 'hero' })
    const renamed = rewriteReferencePanePaths(state, 'chapters/vol1', 'chapters/vol2')
    expect(renamed.entries).toEqual([
      { kind: 'file', path: 'chapters/vol2/ch01.md' },
      { kind: 'lore-item', itemId: 'hero' },
    ])
  })

  it('persists and restores portable project-scoped preferences while rejecting host absolute paths', () => {
    const state = openReferenceTarget(EMPTY_REFERENCE_PANE_STATE, { kind: 'file', path: 'setting/outline.md' })
    persistReferencePanePreference('proj-1', state)
    expect(readReferencePanePreference('proj-1')).toEqual({
      open: true,
      entries: [{ kind: 'file', path: 'setting/outline.md' }],
      index: 0,
    })
    expect(readReferencePanePreference('proj-2')).toEqual(EMPTY_REFERENCE_PANE_STATE)

    window.localStorage.setItem(
      'nova.writing.referencePane:proj-abs',
      JSON.stringify({ open: true, target: { kind: 'file', path: '/Users/alice/book/outline.md' } }),
    )
    expect(readReferencePanePreference('proj-abs')).toEqual({ open: true, entries: [], index: -1 })
  })

  it('triggers outline auto-collapse only when outline is visible and center width is below threshold', () => {
    expect(shouldAutoCollapseOutlineForSplit({ centerWidthPx: AUTO_COLLAPSE_OUTLINE_CENTER_WIDTH_PX - 1, outlineVisible: true })).toBe(true)
    expect(shouldAutoCollapseOutlineForSplit({ centerWidthPx: AUTO_COLLAPSE_OUTLINE_CENTER_WIDTH_PX, outlineVisible: true })).toBe(false)
    expect(shouldAutoCollapseOutlineForSplit({ centerWidthPx: 500, outlineVisible: false })).toBe(false)
    expect(shouldAutoCollapseOutlineForSplit({ centerWidthPx: 0, outlineVisible: true })).toBe(false)
  })
})
