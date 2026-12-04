import type { LoreItem, ManuscriptPathRename, WorkspaceSummary } from '@/lib/api'
import { remapManuscriptPath } from './outline/manuscript-paths'

export type WritingReferenceTarget =
  | { kind: 'file'; path: string }
  | { kind: 'lore-item'; itemId: string }

export interface WritingReferencePaneState {
  open: boolean
  entries: WritingReferenceTarget[]
  index: number
}

const REFERENCE_PANE_STORAGE_PREFIX = 'nova.writing.referencePane:'
const MAX_REFERENCE_HISTORY = 20

/** Minimum center viewport width (px) needed to keep the left outline open alongside a split pane. */
export const AUTO_COLLAPSE_OUTLINE_CENTER_WIDTH_PX = 680

export const EMPTY_REFERENCE_PANE_STATE: WritingReferencePaneState = {
  open: false,
  entries: [],
  index: -1,
}

export function sameReferenceTarget(
  left: WritingReferenceTarget | null | undefined,
  right: WritingReferenceTarget | null | undefined,
): boolean {
  if (!left || !right) return false
  if (left.kind !== right.kind) return false
  return left.kind === 'file'
    ? left.path === (right as { kind: 'file'; path: string }).path
    : left.itemId === (right as { kind: 'lore-item'; itemId: string }).itemId
}

export function currentReferenceTarget(state: WritingReferencePaneState): WritingReferenceTarget | null {
  if (state.index < 0 || state.index >= state.entries.length) return null
  return state.entries[state.index] ?? null
}

export function canGoBackInReference(state: WritingReferencePaneState): boolean {
  return state.index > 0
}

export function canGoForwardInReference(state: WritingReferencePaneState): boolean {
  return state.index >= 0 && state.index < state.entries.length - 1
}

/** Open the reference pane on a target, pushing onto the bounded navigation stack. */
export function openReferenceTarget(
  state: WritingReferencePaneState,
  target: WritingReferenceTarget,
): WritingReferencePaneState {
  const current = currentReferenceTarget(state)
  if (sameReferenceTarget(current, target)) {
    return state.open ? state : { ...state, open: true }
  }
  const truncated = state.index >= 0 ? state.entries.slice(0, state.index + 1) : []
  const appended = [...truncated, target]
  const overflow = Math.max(0, appended.length - MAX_REFERENCE_HISTORY)
  const entries = overflow > 0 ? appended.slice(overflow) : appended
  return {
    open: true,
    entries,
    index: entries.length - 1,
  }
}

export function navigateReferenceHistory(
  state: WritingReferencePaneState,
  direction: -1 | 1,
): WritingReferencePaneState {
  const nextIndex = state.index + direction
  if (nextIndex < 0 || nextIndex >= state.entries.length) return state
  return { ...state, index: nextIndex }
}

export function closeReferencePane(state: WritingReferencePaneState): WritingReferencePaneState {
  return state.open ? { ...state, open: false } : state
}

/** Rewrite file paths inside navigation history across simultaneous batch renames. */
export function remapReferencePanePaths(
  state: WritingReferencePaneState,
  renames: readonly ManuscriptPathRename[],
): WritingReferencePaneState {
  if (renames.length === 0 || state.entries.length === 0) return state
  let changed = false
  const entries = state.entries.map((entry): WritingReferenceTarget => {
    if (entry.kind !== 'file') return entry
    const mapped = remapManuscriptPath(entry.path, renames)
    if (mapped === entry.path) return entry
    changed = true
    return { kind: 'file', path: mapped }
  })
  return changed ? { ...state, entries } : state
}

/** Rewrite file paths inside navigation history after a rename or move. */
export function rewriteReferencePanePaths(
  state: WritingReferencePaneState,
  from: string,
  to: string,
): WritingReferencePaneState {
  if (!from || !to || from === to || state.entries.length === 0) return state
  let changed = false
  const entries = state.entries.map((entry): WritingReferenceTarget => {
    if (entry.kind !== 'file') return entry
    if (entry.path === from) {
      changed = true
      return { kind: 'file', path: to }
    }
    if (entry.path.startsWith(`${from}/`)) {
      changed = true
      return { kind: 'file', path: `${to}${entry.path.slice(from.length)}` }
    }
    return entry
  })
  return changed ? { ...state, entries } : state
}

/**
 * Default first-open target priority when the reference pane has no remembered entry:
 * 1. Latest chapter plan (different from active file)
 * 2. Long-term outline (different from active file)
 * 3. Previous chapter relative to active file (or latest other chapter)
 * 4. First enabled Lore item
 * 5. Active file itself (same-document mirror)
 */
export function resolveDefaultReferenceTarget(params: {
  summary: WorkspaceSummary | null
  selectedFile: string | null
  loreItems: readonly LoreItem[]
}): WritingReferenceTarget | null {
  const { summary, selectedFile, loreItems } = params

  const plans = summary?.chapter_plans ?? []
  for (let index = plans.length - 1; index >= 0; index -= 1) {
    const planPath = plans[index]?.path
    if (planPath && planPath !== selectedFile) {
      return { kind: 'file', path: planPath }
    }
  }

  const outlinePath = summary?.outline?.path
  if (outlinePath && outlinePath !== selectedFile) {
    return { kind: 'file', path: outlinePath }
  }

  const chapters = summary?.chapters ?? []
  if (chapters.length > 0) {
    const selectedChapterIndex = selectedFile
      ? chapters.findIndex((chapter) => chapter.path === selectedFile)
      : -1
    if (selectedChapterIndex > 0) {
      return { kind: 'file', path: chapters[selectedChapterIndex - 1].path }
    }
    for (let index = chapters.length - 1; index >= 0; index -= 1) {
      const chapterPath = chapters[index]?.path
      if (chapterPath && chapterPath !== selectedFile) {
        return { kind: 'file', path: chapterPath }
      }
    }
  }

  const firstLore = loreItems.find((item) => item.enabled) ?? loreItems[0]
  if (firstLore) {
    return { kind: 'lore-item', itemId: firstLore.id }
  }

  if (selectedFile) {
    return { kind: 'file', path: selectedFile }
  }

  return null
}

export function shouldAutoCollapseOutlineForSplit(params: {
  centerWidthPx: number
  outlineVisible: boolean
}): boolean {
  return params.outlineVisible
    && Number.isFinite(params.centerWidthPx)
    && params.centerWidthPx > 0
    && params.centerWidthPx < AUTO_COLLAPSE_OUTLINE_CENTER_WIDTH_PX
}

function parseStoredTarget(raw: unknown): WritingReferenceTarget | null {
  if (!raw || typeof raw !== 'object') return null
  const record = raw as Record<string, unknown>
  if (record.kind === 'file' && typeof record.path === 'string' && record.path.trim()) {
    const path = record.path.trim()
    // Never load host absolute paths from storage.
    if (path.startsWith('/') || /^[A-Za-z]:[\\/]/.test(path)) return null
    return { kind: 'file', path }
  }
  if (record.kind === 'lore-item' && typeof record.itemId === 'string' && record.itemId.trim()) {
    return { kind: 'lore-item', itemId: record.itemId.trim() }
  }
  return null
}

export function readReferencePanePreference(projectId: string): WritingReferencePaneState {
  if (typeof window === 'undefined' || !projectId) return EMPTY_REFERENCE_PANE_STATE
  try {
    const raw = window.localStorage.getItem(REFERENCE_PANE_STORAGE_PREFIX + projectId)
    if (!raw) return EMPTY_REFERENCE_PANE_STATE
    const parsed = JSON.parse(raw) as { open?: unknown; target?: unknown }
    const target = parseStoredTarget(parsed?.target)
    return {
      open: parsed?.open === true,
      entries: target ? [target] : [],
      index: target ? 0 : -1,
    }
  } catch {
    return EMPTY_REFERENCE_PANE_STATE
  }
}

export function persistReferencePanePreference(projectId: string, state: WritingReferencePaneState): void {
  if (typeof window === 'undefined' || !projectId) return
  try {
    const target = currentReferenceTarget(state)
    window.localStorage.setItem(
      REFERENCE_PANE_STORAGE_PREFIX + projectId,
      JSON.stringify({ open: state.open, target }),
    )
  } catch (error) {
    console.warn('[reference-pane] failed to persist writing reference pane preference', { projectId, error })
  }
}
