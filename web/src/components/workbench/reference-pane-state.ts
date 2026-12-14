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

export const EMPTY_REFERENCE_PANE_STATE: WritingReferencePaneState = { open: false, entries: [], index: -1 }

export function sameReferenceTarget(left: WritingReferenceTarget | null | undefined, right: WritingReferenceTarget | null | undefined): boolean {
  if (!left || !right || left.kind !== right.kind) return false
  return left.kind === 'file' ? left.path === (right as { kind: 'file'; path: string }).path : left.itemId === (right as { kind: 'lore-item'; itemId: string }).itemId
}

export const currentReferenceTarget = (state: WritingReferencePaneState): WritingReferenceTarget | null =>
  state.index >= 0 && state.index < state.entries.length ? (state.entries[state.index] ?? null) : null

export const canGoBackInReference = (state: WritingReferencePaneState) => state.index > 0
export const canGoForwardInReference = (state: WritingReferencePaneState) => state.index >= 0 && state.index < state.entries.length - 1

export function openReferenceTarget(state: WritingReferencePaneState, target: WritingReferenceTarget): WritingReferencePaneState {
  if (sameReferenceTarget(currentReferenceTarget(state), target)) return state.open ? state : { ...state, open: true }
  const appended = [...(state.index >= 0 ? state.entries.slice(0, state.index + 1) : []), target]
  const entries = appended.length > MAX_REFERENCE_HISTORY ? appended.slice(appended.length - MAX_REFERENCE_HISTORY) : appended
  return { open: true, entries, index: entries.length - 1 }
}

export function navigateReferenceHistory(state: WritingReferencePaneState, direction: -1 | 1): WritingReferencePaneState {
  const nextIndex = state.index + direction
  return nextIndex < 0 || nextIndex >= state.entries.length ? state : { ...state, index: nextIndex }
}

export const closeReferencePane = (state: WritingReferencePaneState): WritingReferencePaneState =>
  state.open ? { ...state, open: false } : state

function mapFileEntries(state: WritingReferencePaneState, mapPath: (path: string) => string): WritingReferencePaneState {
  if (state.entries.length === 0) return state
  let changed = false
  const entries = state.entries.map((entry): WritingReferenceTarget => {
    if (entry.kind !== 'file') return entry
    const next = mapPath(entry.path)
    if (next === entry.path) return entry
    changed = true
    return { kind: 'file', path: next }
  })
  return changed ? { ...state, entries } : state
}

export const remapReferencePanePaths = (state: WritingReferencePaneState, renames: readonly ManuscriptPathRename[]) =>
  renames.length === 0 ? state : mapFileEntries(state, (path) => remapManuscriptPath(path, renames))

export const rewriteReferencePanePaths = (state: WritingReferencePaneState, from: string, to: string) =>
  !from || !to || from === to
    ? state
    : mapFileEntries(state, (path) => (path === from ? to : path.startsWith(`${from}/`) ? `${to}${path.slice(from.length)}` : path))

/** Default first-open target: latest chapter plan -> outline -> previous/latest chapter -> first enabled Lore -> active file. */
export function resolveDefaultReferenceTarget({ summary, selectedFile, loreItems }: {
  summary: WorkspaceSummary | null
  selectedFile: string | null
  loreItems: readonly LoreItem[]
}): WritingReferenceTarget | null {
  const plans = summary?.chapter_plans ?? []
  for (let i = plans.length - 1; i >= 0; i -= 1) {
    if (plans[i]?.path && plans[i].path !== selectedFile) return { kind: 'file', path: plans[i].path }
  }
  if (summary?.outline?.path && summary.outline.path !== selectedFile) return { kind: 'file', path: summary.outline.path }
  const chapters = summary?.chapters ?? []
  if (chapters.length > 0) {
    const selectedIdx = selectedFile ? chapters.findIndex((ch) => ch.path === selectedFile) : -1
    if (selectedIdx > 0) return { kind: 'file', path: chapters[selectedIdx - 1].path }
    for (let i = chapters.length - 1; i >= 0; i -= 1) {
      if (chapters[i]?.path && chapters[i].path !== selectedFile) return { kind: 'file', path: chapters[i].path }
    }
  }
  const firstLore = loreItems.find((item) => item.enabled) ?? loreItems[0]
  if (firstLore) return { kind: 'lore-item', itemId: firstLore.id }
  return selectedFile ? { kind: 'file', path: selectedFile } : null
}

export const shouldAutoCollapseOutlineForSplit = ({ centerWidthPx, outlineVisible }: { centerWidthPx: number; outlineVisible: boolean }) =>
  outlineVisible && Number.isFinite(centerWidthPx) && centerWidthPx > 0 && centerWidthPx < AUTO_COLLAPSE_OUTLINE_CENTER_WIDTH_PX

function parseStoredTarget(raw: unknown): WritingReferenceTarget | null {
  if (!raw || typeof raw !== 'object') return null
  const record = raw as Record<string, unknown>
  if (record.kind === 'file' && typeof record.path === 'string' && record.path.trim()) {
    const path = record.path.trim()
    return path.startsWith('/') || /^[A-Za-z]:[\\/]/.test(path) ? null : { kind: 'file', path }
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
    return { open: parsed?.open === true, entries: target ? [target] : [], index: target ? 0 : -1 }
  } catch {
    return EMPTY_REFERENCE_PANE_STATE
  }
}

export function persistReferencePanePreference(projectId: string, state: WritingReferencePaneState): void {
  if (typeof window === 'undefined' || !projectId) return
  try {
    window.localStorage.setItem(REFERENCE_PANE_STORAGE_PREFIX + projectId, JSON.stringify({ open: state.open, target: currentReferenceTarget(state) }))
  } catch (error) {
    console.warn('[reference-pane] failed to persist writing reference pane preference', { projectId, error })
  }
}
