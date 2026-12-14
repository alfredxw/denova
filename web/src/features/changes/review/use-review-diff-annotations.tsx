import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { DiffLineAnnotation, SelectedLineRange } from '@pierre/diffs/react'
import { AlertTriangle } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { InlineCommentThread } from '@/components/review/InlineCommentThread'
import type { CodeDiffSurfaceFile } from '@/features/diff/CodeDiffSurface'
import type { DiffFileDocument } from '@/features/diff/types'
import { logWorkspaceChangeError } from '../use-change-review'
import type { CreateWorkspaceChangeCommentRequest, ReviewThreadFile, WorkspaceChangeComment, WorkspaceChangeCommentAnchor } from '../types'

interface IndexedLine { u0: number; u1: number; uAfter: number; b0: number; b1: number; bAfter: number }
interface ResolvedCommentThread { key: string; side: 'before' | 'after'; start: number; end: number; comments: WorkspaceChangeComment[] }
interface CommentDraft { key: string; path: string; side: 'before' | 'after'; lineNumber: number; anchor: WorkspaceChangeCommentAnchor }
export type ReviewDiffAnnotation =
  | { kind: 'thread'; thread: ResolvedCommentThread }
  | { kind: 'outdated'; key: string; comments: WorkspaceChangeComment[] }
  | { kind: 'draft'; key: string }
  | { kind: 'conflict'; key: string }

const utf8Width = (cp: number) => (cp <= 0x7f ? 1 : cp <= 0x7ff ? 2 : cp <= 0xffff ? 3 : 4)
const clampInt = (v: number, min: number, max: number) => (Number.isFinite(v) ? Math.min(max, Math.max(min, Math.trunc(v))) : min)

function findLine(lines: IndexedLine[], offset: number, key: 'b0' | 'u0'): number {
  let lo = 0, hi = lines.length - 1
  while (lo < hi) { const mid = Math.ceil((lo + hi) / 2); if (lines[mid][key] <= offset) lo = mid; else hi = mid - 1 }
  return lo
}

function scanLine(text: string, start: number, end: number, limit: number, byBytes: boolean): number {
  let pos = start, bytes = 0
  while (pos < end) {
    const cp = text.codePointAt(pos) ?? text.charCodeAt(pos), w = utf8Width(cp), u = cp > 0xffff ? 2 : 1
    if (byBytes ? bytes + w > limit : pos - start + u > limit) break
    bytes += w; pos += u
  }
  return byBytes ? pos - start : bytes
}

/** Maps UTF-8 byte offsets persisted by the change ledger to UTF-16 line/column coordinates. */
export class Utf8OffsetIndex {
  readonly text: string
  readonly byteLength: number
  readonly lineCount: number
  private readonly lines: IndexedLine[]

  constructor(text: string) {
    this.text = text
    const lines: IndexedLine[] = []
    let u0 = 0, b0 = 0, u = 0, b = 0
    while (u < text.length) {
      const code = text.charCodeAt(u)
      if (code === 10 || code === 13) {
        const u1 = u, b1 = b, step = code === 13 && text.charCodeAt(u + 1) === 10 ? 2 : 1
        u += step; b += step; lines.push({ u0, u1, uAfter: u, b0, b1, bAfter: b }); u0 = u; b0 = b; continue
      }
      const cp = text.codePointAt(u) ?? code
      u += cp > 0xffff ? 2 : 1; b += utf8Width(cp)
    }
    lines.push({ u0, u1: text.length, uAfter: text.length, b0, b1: b, bAfter: b })
    this.lines = lines; this.byteLength = lines[lines.length - 1].bAfter; this.lineCount = lines.length
  }

  positionAtByteOffset(offset: number) {
    const target = clampInt(offset, 0, this.byteLength), idx = findLine(this.lines, target, 'b0'), l = this.lines[idx]
    return { lineNumber: idx + 1, column: scanLine(this.text, l.u0, l.u1, Math.min(target, l.b1) - l.b0, true) + 1 }
  }
  byteOffsetAtPosition({ lineNumber, column }: { lineNumber: number; column: number }) {
    const l = this.lines[clampInt(lineNumber, 1, this.lines.length) - 1]
    return l.b0 + scanLine(this.text, l.u0, l.u1, clampInt(column, 1, l.u1 - l.u0 + 1) - 1, false)
  }
  byteOffsetAtUtf16Offset(offset: number) {
    const target = clampInt(offset, 0, this.text.length), l = this.lines[findLine(this.lines, target, 'u0')]
    return target > l.u1 ? l.b1 + Math.min(target - l.u1, l.bAfter - l.b1) : l.b0 + scanLine(this.text, l.u0, l.u1, target - l.u0, false)
  }
  utf16OffsetAtByteOffset(offset: number) {
    const target = clampInt(offset, 0, this.byteLength), l = this.lines[findLine(this.lines, target, 'b0')]
    return target > l.b1 ? l.u1 + Math.min(target - l.b1, l.uAfter - l.u1) : l.u0 + scanLine(this.text, l.u0, l.u1, target - l.b0, true)
  }
  sliceBytes(start: number, end: number) {
    const s = clampInt(start, 0, this.byteLength), e = clampInt(end, s, this.byteLength)
    return this.text.slice(this.utf16OffsetAtByteOffset(s), this.utf16OffsetAtByteOffset(e))
  }
}

const toggleSet = (cur: ReadonlySet<string>, key: string, include: boolean): ReadonlySet<string> => {
  if (include === cur.has(key)) return cur
  const next = new Set(cur); if (include) next.add(key); else next.delete(key); return next
}

/** Owns durable comment anchors and local draft state independently of virtualized rows. */
export function useReviewDiffAnnotations({ identity, files, comments, busy, onCreate, onUpdate, onDelete }: {
  identity: string; files: readonly ReviewThreadFile[]; comments: readonly WorkspaceChangeComment[]; busy: boolean
  onCreate: (req: CreateWorkspaceChangeCommentRequest) => Promise<void>
  onUpdate: (comment: WorkspaceChangeComment, body: string) => Promise<void>
  onDelete: (comment: WorkspaceChangeComment) => Promise<void>
}) {
  const { t } = useTranslation()
  const [drafts, setDrafts] = useState<CommentDraft[]>([])
  const [draftBodies, setDraftBodies] = useState<Readonly<Record<string, string>>>(() => ({}))
  const [submittingKeys, setSubmittingKeys] = useState<ReadonlySet<string>>(() => new Set())
  const [editingKeys, setEditingKeys] = useState<ReadonlySet<string>>(() => new Set())
  const stateRef = useRef({ drafts, draftBodies, busy })
  stateRef.current = { drafts, draftBodies, busy }

  useEffect(() => { setDrafts([]); setDraftBodies({}); setSubmittingKeys(new Set()); setEditingKeys(new Set()) }, [identity])

  const filesByPath = useMemo(() => new Map(files.map((f) => [f.path, f])), [files])
  const indexCache = useMemo(() => {
    const cache = new Map<string, Utf8OffsetIndex>()
    return (path: string, side: 'before' | 'after', text: string) => {
      const k = `${path}:${side}`; let idx = cache.get(k); if (!idx) { idx = new Utf8OffsetIndex(text); cache.set(k, idx) }; return idx
    }
  }, [files])

  const annotationsByPath = useMemo(() => {
    const result = new Map<string, readonly DiffLineAnnotation<ReviewDiffAnnotation>[]>()
    for (const file of files) {
      const fileComments = comments.filter((c) => c.review_path ? c.review_path === file.path : c.change_set_id ? (c.change_set_id === file.path || file.change_set_ids.includes(c.change_set_id)) : Boolean(c.anchor?.revision && (c.anchor.revision === file.base_revision || c.anchor.revision === file.revision)))
      const { threads, outdated } = resolveCommentThreads(file, fileComments)
      const list: DiffLineAnnotation<ReviewDiffAnnotation>[] = threads.map((thread) => ({
        side: thread.side === 'before' ? 'deletions' : 'additions',
        lineNumber: indexCache(file.path, thread.side, thread.side === 'before' ? file.before_content : file.after_content).positionAtByteOffset(thread.end || thread.start).lineNumber,
        metadata: { kind: 'thread', thread },
      }))
      if (outdated.length) list.push({ side: 'additions', lineNumber: 0, metadata: { kind: 'outdated', key: `outdated:${file.path}`, comments: outdated } })
      if (file.continuity !== 'continuous' || file.apply_state === 'conflicted') list.push({ side: 'additions', lineNumber: 0, metadata: { kind: 'conflict', key: `conflict:${file.path}` } })
      for (const d of drafts) if (d.path === file.path) list.push({ side: d.side === 'before' ? 'deletions' : 'additions', lineNumber: d.lineNumber, metadata: { kind: 'draft', key: d.key } })
      if (list.length) result.set(file.path, list)
    }
    return result
  }, [comments, drafts, files, indexCache])

  const annotationRevisionByPath = useMemo(() => new Map([...annotationsByPath].map(([path, list]) => [
    path,
    list.map((a) => {
      const m = a.metadata, sig = (cs: WorkspaceChangeComment[]) => cs.map((c) => `${c.id}:${c.updated_at ?? c.body}`).join(',')
      return m.kind === 'thread' ? `${a.side}:${a.lineNumber}:${m.thread.key}:${sig(m.thread.comments)}`
        : m.kind === 'outdated' ? `${m.key}:${sig(m.comments)}` : `${m.kind}:${m.key}:${a.side}:${a.lineNumber}`
    }).join('|'),
  ])), [annotationsByPath])

  const removeDraft = useCallback((key: string) => {
    setDrafts((cur) => cur.filter((d) => d.key !== key))
    setDraftBodies((cur) => { if (!(key in cur)) return cur; const next = { ...cur }; delete next[key]; return next })
    setSubmittingKeys((cur) => toggleSet(cur, key, false))
  }, [])

  const submitDraft = useCallback(async (key: string) => {
    const draft = stateRef.current.drafts.find((d) => d.key === key), body = (stateRef.current.draftBodies[key] ?? '').trim()
    const file = draft ? filesByPath.get(draft.path) : undefined
    if (!draft || !file || !body || stateRef.current.busy) return
    setSubmittingKeys((cur) => toggleSet(cur, key, true))
    try { await onCreate({ ...reviewCommentTarget(file, draft.side), body, anchor: draft.anchor }); removeDraft(key) }
    catch (reason) { logWorkspaceChangeError('Failed to create a review comment', reason) }
    finally { setSubmittingKeys((cur) => toggleSet(cur, key, false)) }
  }, [filesByPath, onCreate, removeDraft])

  const onLineSelectionEnd = useCallback((surfaceFile: CodeDiffSurfaceFile, range: SelectedLineRange) => {
    const file = stateRef.current.busy ? undefined : filesByPath.get(surfaceFile.path)
    if (!file) return
    const { anchor, lineNumber, side } = reviewAnchorFromLineSelection(file, range)
    const key = `new-comment-draft:${file.path}:${side}:${anchor.start ?? 0}:${anchor.end ?? anchor.start ?? 0}`
    if (stateRef.current.drafts.some((d) => d.key === key)) return
    setDrafts((cur) => cur.some((d) => d.key === key) ? cur : [...cur, { key, path: file.path, side, lineNumber, anchor }])
    setDraftBodies((cur) => key in cur ? cur : { ...cur, [key]: '' })
  }, [filesByPath])

  const setEditing = useCallback((key: string, editing: boolean) => setEditingKeys((cur) => toggleSet(cur, key, editing)), [])

  const renderAnnotation = useCallback((annotation: DiffLineAnnotation<ReviewDiffAnnotation>, file: CodeDiffSurfaceFile): ReactNode => {
    const m = annotation.metadata
    if (m.kind === 'conflict') {
      return <div role="status" className="m-1 flex items-start gap-2 rounded-md border border-[var(--nova-warning)]/30 bg-[var(--nova-warning-bg)] px-3 py-2 text-[11px] text-[var(--nova-text-muted)]"><AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-[var(--nova-warning)]" /><span>{t('changes.applyState.conflictedDescription')}</span></div>
    }
    if (m.kind === 'outdated') {
      return (
        <div className="m-1 rounded-md border border-[var(--nova-warning)]/30 bg-[var(--nova-warning-bg)] py-1">
          <div className="flex items-center gap-2 px-3 py-1 text-[11px] font-medium text-[var(--nova-warning)]"><AlertTriangle className="size-3.5" />{t('changes.comments.outdated')} · {m.comments.length}</div>
          <InlineCommentThread comments={m.comments} anchorLabel={t('changes.comments.outdatedDescription')} disabled={busy} onEditingChange={(e) => setEditing(m.key, e)} onUpdate={onUpdate} onDelete={onDelete} />
        </div>
      )
    }
    if (m.kind === 'thread') {
      const idx = indexCache(file.path, m.thread.side, m.thread.side === 'before' ? file.before_content : file.after_content)
      return <InlineCommentThread comments={m.thread.comments} anchorLabel={`${file.path}:L${idx.positionAtByteOffset(m.thread.start).lineNumber}`} quote={idx.sliceBytes(m.thread.start, m.thread.end)} disabled={busy} onEditingChange={(e) => setEditing(m.thread.key, e)} onUpdate={onUpdate} onDelete={onDelete} />
    }
    const draft = stateRef.current.drafts.find((d) => d.key === m.key)
    if (!draft) return null
    const idx = indexCache(file.path, draft.side, draft.side === 'before' ? file.before_content : file.after_content)
    return (
      <InlineCommentThread anchorLabel={`${file.path}:L${idx.positionAtByteOffset(draft.anchor.start ?? 0).lineNumber}`} quote={draft.anchor.quote} disabled={busy}
        draft={{ body: draftBodies[m.key] ?? '', submitting: submittingKeys.has(m.key), onChange: (body) => setDraftBodies((c) => ({ ...c, [m.key]: body })), onSubmit: () => void submitDraft(m.key), onCancel: () => removeDraft(m.key) }} />
    )
  }, [busy, draftBodies, indexCache, onDelete, onUpdate, removeDraft, setEditing, submitDraft, submittingKeys, t])

  return { annotationsByPath, annotationRevisionByPath, draftPaths: new Set(drafts.map((d) => d.path)), hasDraft: drafts.length > 0 || editingKeys.size > 0, onLineSelectionEnd, renderAnnotation }
}

export const reviewCommentTarget = (file: ReviewThreadFile, side: 'before' | 'after'): Pick<CreateWorkspaceChangeCommentRequest, 'group_id' | 'change_set_id' | 'path'> =>
  side === 'before' ? { group_id: file.base_group_id, change_set_id: file.base_change_set_id, path: file.path } : { group_id: file.latest_group_id, change_set_id: file.latest_change_set_id, path: file.path }

/** Converts CodeView's whole-line selection to the ledger's UTF-8 byte anchor. */
export function reviewAnchorFromLineSelection(file: DiffFileDocument, range: SelectedLineRange): { side: 'before' | 'after'; lineNumber: number; anchor: WorkspaceChangeCommentAnchor } {
  const endSide = range.endSide ?? range.side, side = range.side === 'deletions' ? 'before' : 'after'
  const cross = range.side !== undefined && endSide !== undefined && range.side !== endSide
  const startLine = Math.max(1, Math.min(range.start, cross ? range.start : range.end))
  const endLine = Math.max(startLine, cross ? startLine : Math.max(range.start, range.end))
  const idx = new Utf8OffsetIndex(side === 'before' ? file.before_content : file.after_content)
  const start = idx.byteOffsetAtPosition({ lineNumber: startLine, column: 1 })
  const snap = (b: number) => idx.byteOffsetAtUtf16Offset(idx.utf16OffsetAtByteOffset(b))
  const end = snap(Math.min(Math.max(start, idx.byteOffsetAtPosition({ lineNumber: endLine, column: Number.MAX_SAFE_INTEGER })), start + 16 * 1024))
  return {
    side, lineNumber: endLine,
    anchor: {
      kind: 'text-range', side, encoding: 'utf8-bytes-v1', revision: side === 'before' ? file.base_revision : file.revision,
      start, end, quote: idx.sliceBytes(start, end), prefix: idx.sliceBytes(snap(Math.max(0, start - 256)), start), suffix: idx.sliceBytes(end, snap(Math.min(idx.byteLength, end + 256))),
    },
  }
}

export function resolveCommentAnchor(file: DiffFileDocument, anchor: WorkspaceChangeCommentAnchor | undefined, getIndex?: (side: 'before' | 'after', text: string) => Utf8OffsetIndex, allowMissingRevision = false) {
  if (!anchor || (anchor.encoding && anchor.encoding !== 'utf8-bytes-v1')) return null
  const side = anchor.side ?? (anchor.revision === file.base_revision ? 'before' : 'after')
  const text = side === 'before' ? file.before_content : file.after_content, rev = side === 'before' ? file.base_revision : file.revision
  const index = getIndex ? getIndex(side, text) : new Utf8OffsetIndex(text)
  const start = Math.max(0, Math.min(index.byteLength, anchor.start ?? 0)), end = Math.max(start, Math.min(index.byteLength, anchor.end ?? start))
  if ((allowMissingRevision ? (!anchor.revision || anchor.revision === rev) : anchor.revision === rev) && (!anchor.quote || index.sliceBytes(start, end) === anchor.quote)) return { side, start, end, index }
  if (!anchor.quote) return null
  const first = text.indexOf(anchor.quote)
  return first >= 0 && text.lastIndexOf(anchor.quote) === first
    ? { side, start: index.byteOffsetAtUtf16Offset(first), end: index.byteOffsetAtUtf16Offset(first + anchor.quote.length), index } : null
}

export function resolveCommentThreads(file: DiffFileDocument, comments: readonly WorkspaceChangeComment[]): { threads: ResolvedCommentThread[]; outdated: WorkspaceChangeComment[] } {
  const grouped = new Map<string, ResolvedCommentThread>(), outdated: WorkspaceChangeComment[] = []
  for (const comment of comments) {
    if (comment.deleted) continue
    const r = resolveCommentAnchor(file, comment.anchor)
    if (!r) { outdated.push(comment); continue }
    const key = `comment:${r.side}:${r.start}:${r.end}`, existing = grouped.get(key)
    if (existing) existing.comments.push(comment)
    else grouped.set(key, { key, side: r.side, start: r.start, end: r.end, comments: [comment] })
  }
  return { threads: [...grouped.values()], outdated }
}
