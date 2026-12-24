import type { LoreItem, ManuscriptPathRename, WorkspaceSummary } from '@/lib/api'
import { remapManuscriptPath } from './outline/manuscript-paths'

export type ReferenceFileLoadStatus = 'idle' | 'loading' | 'ready' | 'missing' | 'error'
export type WritingReferenceTarget = { kind: 'file'; path: string } | { kind: 'lore-item'; itemId: string }
export interface WritingReferencePaneState { open: boolean; entries: WritingReferenceTarget[]; index: number }

const STORAGE_PREFIX = 'nova.writing.referencePane:'
const MAX_HISTORY = 20

/** Minimum center viewport width (px) needed to keep the left outline open alongside a split pane. */
export const AUTO_COLLAPSE_OUTLINE_CENTER_WIDTH_PX = 680
export const EMPTY_REFERENCE_PANE_STATE: WritingReferencePaneState = { open: false, entries: [], index: -1 }

export const sameReferenceTarget = (a: WritingReferenceTarget | null | undefined, b: WritingReferenceTarget | null | undefined): boolean =>
  Boolean(a && b && a.kind === b.kind && (a.kind === 'file' ? a.path === (b as { kind: 'file'; path: string }).path : a.itemId === (b as { kind: 'lore-item'; itemId: string }).itemId))

export const currentReferenceTarget = (s: WritingReferencePaneState): WritingReferenceTarget | null => (s.index >= 0 && s.index < s.entries.length ? (s.entries[s.index] ?? null) : null)
export const canGoBackInReference = (s: WritingReferencePaneState) => s.index > 0
export const canGoForwardInReference = (s: WritingReferencePaneState) => s.index >= 0 && s.index < s.entries.length - 1
export const closeReferencePane = (s: WritingReferencePaneState): WritingReferencePaneState => (s.open ? { ...s, open: false } : s)

export function openReferenceTarget(state: WritingReferencePaneState, target: WritingReferenceTarget): WritingReferencePaneState {
  if (sameReferenceTarget(currentReferenceTarget(state), target)) return state.open ? state : { ...state, open: true }
  const appended = [...(state.index >= 0 ? state.entries.slice(0, state.index + 1) : []), target]
  const entries = appended.length > MAX_HISTORY ? appended.slice(appended.length - MAX_HISTORY) : appended
  return { open: true, entries, index: entries.length - 1 }
}

export function navigateReferenceHistory(state: WritingReferencePaneState, direction: -1 | 1): WritingReferencePaneState {
  const nextIndex = state.index + direction
  return nextIndex < 0 || nextIndex >= state.entries.length ? state : { ...state, index: nextIndex }
}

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
  renames.length === 0 ? state : mapFileEntries(state, (p) => remapManuscriptPath(p, renames))

export const rewriteReferencePanePaths = (state: WritingReferencePaneState, from: string, to: string) =>
  !from || !to || from === to ? state : mapFileEntries(state, (p) => (p === from ? to : p.startsWith(`${from}/`) ? `${to}${p.slice(from.length)}` : p))

/** Default first-open target: latest chapter plan -> outline -> previous/latest chapter -> first enabled Lore -> active file. */
export function resolveDefaultReferenceTarget({ summary, selectedFile, loreItems }: {
  summary: WorkspaceSummary | null; selectedFile: string | null; loreItems: readonly LoreItem[]
}): WritingReferenceTarget | null {
  const lastOther = (paths: (string | undefined)[]) => { for (let i = paths.length - 1; i >= 0; i -= 1) if (paths[i] && paths[i] !== selectedFile) return { kind: 'file' as const, path: paths[i]! }; return null }
  const plan = lastOther((summary?.chapter_plans ?? []).map((p) => p.path))
  if (plan) return plan
  if (summary?.outline?.path && summary.outline.path !== selectedFile) return { kind: 'file', path: summary.outline.path }
  const chapters = summary?.chapters ?? []
  const idx = selectedFile ? chapters.findIndex((c) => c.path === selectedFile) : -1
  if (idx > 0) return { kind: 'file', path: chapters[idx - 1].path }
  const ch = lastOther(chapters.map((c) => c.path))
  if (ch) return ch
  const lore = loreItems.find((i) => i.enabled) ?? loreItems[0]
  return lore ? { kind: 'lore-item', itemId: lore.id } : selectedFile ? { kind: 'file', path: selectedFile } : null
}

export const shouldAutoCollapseOutlineForSplit = ({ centerWidthPx, outlineVisible }: { centerWidthPx: number; outlineVisible: boolean }) =>
  outlineVisible && Number.isFinite(centerWidthPx) && centerWidthPx > 0 && centerWidthPx < AUTO_COLLAPSE_OUTLINE_CENTER_WIDTH_PX

export function readReferencePanePreference(projectId: string): WritingReferencePaneState {
  if (typeof window === 'undefined' || !projectId) return EMPTY_REFERENCE_PANE_STATE
  try {
    const raw = window.localStorage.getItem(STORAGE_PREFIX + projectId)
    if (!raw) return EMPTY_REFERENCE_PANE_STATE
    const parsed = JSON.parse(raw) as { open?: unknown; target?: Record<string, unknown> | null }
    const r = parsed?.target && typeof parsed.target === 'object' ? parsed.target : null
    let target: WritingReferenceTarget | null = null
    if (r?.kind === 'file' && typeof r.path === 'string' && r.path.trim()) {
      const path = r.path.trim()
      if (!path.startsWith('/') && !/^[A-Za-z]:[\\/]/.test(path)) target = { kind: 'file', path }
    } else if (r?.kind === 'lore-item' && typeof r.itemId === 'string' && r.itemId.trim()) {
      target = { kind: 'lore-item', itemId: r.itemId.trim() }
    }
    return { open: parsed?.open === true, entries: target ? [target] : [], index: target ? 0 : -1 }
  } catch { return EMPTY_REFERENCE_PANE_STATE }
}

export function persistReferencePanePreference(projectId: string, state: WritingReferencePaneState): void {
  if (typeof window === 'undefined' || !projectId) return
  try { window.localStorage.setItem(STORAGE_PREFIX + projectId, JSON.stringify({ open: state.open, target: currentReferenceTarget(state) })) }
  catch (error) { console.warn('[reference-pane] failed to persist writing reference pane preference', { projectId, error }) }
}
