import { forwardRef, useCallback, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { Loader2, Plus } from 'lucide-react'
import { Extension } from '@tiptap/core'
import type { Node as ProseMirrorNode } from '@tiptap/pm/model'
import { Plugin, PluginKey } from '@tiptap/pm/state'
import { Decoration, DecorationSet } from '@tiptap/pm/view'
import type { Editor } from '@tiptap/react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { InlineCommentThread } from '@/components/review/InlineCommentThread'
import type { CreateDocumentCommentRequest, DocumentReviewAnchor, DocumentReviewComment, DocumentReviewTarget } from '@/features/document-review/types'
import { withErrorLogID } from '@/lib/api-client'
import {
  commentWidgetPosition, documentReviewAnchorKey, richMarkdownReviewAdapter, textBlockRangeAtPosition,
  type DocumentReviewAnchorAdapter, type DocumentReviewSnapshot, type EditorReviewRange,
} from './documentReviewAnchors'
import './document-review.css'

export interface DocumentReviewDecoration { key: string; coordinateSpace: string; from?: number; to?: number; widgetPos: number; outdated?: boolean; showWidget?: boolean }
export interface DocumentReviewDecorationState { enabled: boolean; decorations: DocumentReviewDecoration[]; onHighlightClick?: (keys: readonly string[]) => void; expandLabel?: string; collapseLabel?: string }
export type DocumentReviewPortalTarget = { key: string; element: HTMLElement }
export interface DocumentReviewAnnotationsHandle { startSelectionComment: () => void; revealComment: (commentID: string) => boolean }

export const documentReviewPluginKey = new PluginKey<DecorationSet>('nova-document-review')
export const sameReviewPortalTargets = (l: DocumentReviewPortalTarget[], r: DocumentReviewPortalTarget[]) =>
  l.length === r.length && l.every((item, i) => item.key === r[i].key && item.element === r[i].element)

const reviewKeysFromEl = (el: HTMLElement | null): string[] => {
  if (!el) return []
  try { const p = JSON.parse(el.dataset.documentReviewKeys || '[]'); return Array.isArray(p) ? p.filter((k): k is string => typeof k === 'string' && Boolean(k)) : [] } catch { return [] }
}

export function createDocumentReviewExtension(stateRef: { current: DocumentReviewDecorationState }, onTargetsChange: (targets: DocumentReviewPortalTarget[]) => void) {
  const keysAt = (target: EventTarget | null) => reviewKeysFromEl(target instanceof Element ? target.closest<HTMLElement>('[data-document-review-keys]') : null)
  return Extension.create({
    name: 'novaDocumentReview',
    addProseMirrorPlugins: () => [new Plugin<DecorationSet>({
      key: documentReviewPluginKey,
      state: {
        init: (_, s) => buildReviewDecorations(s.doc, stateRef.current),
        apply: (tr, prev, _o, next) => tr.getMeta(documentReviewPluginKey) ? buildReviewDecorations(next.doc, stateRef.current) : tr.docChanged ? prev.map(tr.mapping, tr.doc) : prev,
      },
      props: {
        decorations: (s) => documentReviewPluginKey.getState(s) ?? DecorationSet.empty,
        handleClick: (_v, _p, e) => { if (e.button === 0 && e.detail <= 1) { const k = keysAt(e.target); if (k.length) stateRef.current.onHighlightClick?.(k) } return false },
        handleKeyDown: (_v, e) => {
          if (e.key !== 'Enter' && e.key !== ' ') return false
          const k = keysAt(e.target)
          if (!k.length) return false
          e.preventDefault(); stateRef.current.onHighlightClick?.(k); return true
        },
      },
      view: (view) => {
        let frame = 0
        let hadTargets = false
        const publish = () => {
          const hasWidgets = stateRef.current.enabled && stateRef.current.decorations.some((d) => d.showWidget)
          if (!hasWidgets && !hadTargets) return
          if (frame) cancelAnimationFrame(frame)
          frame = requestAnimationFrame(() => {
            frame = 0
            const next = hasWidgets
              ? Array.from(view.dom.querySelectorAll<HTMLElement>('[data-document-review-target]')).map((el) => ({ key: el.dataset.documentReviewTarget || '', element: el })).filter((t) => t.key)
              : []
            hadTargets = next.length > 0
            onTargetsChange(next)
          })
        }
        publish()
        return { update: publish, destroy: () => { if (frame) cancelAnimationFrame(frame); hadTargets = false; onTargetsChange([]) } }
      },
    })],
  })
}

function buildReviewDecorations(doc: ProseMirrorNode, state: DocumentReviewDecorationState) {
  if (!state.enabled || !state.decorations.length) return DecorationSet.empty
  const valid = state.decorations.filter((d) => !d.outdated && (d.from ?? 0) >= 0 && (d.to ?? 0) > (d.from ?? 0) && (d.to ?? 0) <= doc.content.size)
  const decorations: Decoration[] = []
  const disclosed = new Set<string>()
  const targetId = (key: string) => `nova-document-review-${encodeURIComponent(key)}`

  doc.descendants((node, pos) => {
    if (!node.isTextblock) return
    const bFrom = pos + 1, bTo = bFrom + node.content.size
    const hits = valid.filter((d) => (d.from ?? 0) < bTo && (d.to ?? 0) > bFrom)
    if (!hits.length) return false
    const bounds = [...new Set(hits.flatMap((d) => [Math.max(bFrom, d.from ?? bFrom), Math.min(bTo, d.to ?? bTo)]))].sort((a, b) => a - b)
    for (let i = 0; i < bounds.length - 1; i += 1) {
      const from = bounds[i], to = bounds[i + 1]
      if (to <= from) continue
      const items = hits.filter((d) => (d.from ?? 0) < to && (d.to ?? 0) > from).sort((a, b) => ((a.to ?? 0) - (a.from ?? 0)) - ((b.to ?? 0) - (b.from ?? 0)) || a.key.localeCompare(b.key))
      if (!items.length) continue
      const undisclosed = items.filter((d) => !disclosed.has(d.key))
      const interactive = undisclosed.length ? undisclosed : [items[0]]
      undisclosed.forEach((d) => disclosed.add(d.key))
      const expanded = interactive.every((d) => d.showWidget)
      decorations.push(Decoration.inline(from, to, {
        class: 'nova-document-review-highlight',
        'data-document-review-keys': JSON.stringify(interactive.map((d) => d.key)),
        ...(undisclosed.length ? {
          role: 'button', tabindex: '0', 'aria-expanded': String(expanded),
          'aria-controls': interactive.map((d) => targetId(d.key)).join(' '),
          'aria-label': expanded ? state.collapseLabel || 'Collapse comment' : state.expandLabel || 'Expand comment',
        } : {}),
      }, { documentReviewKeys: items.map((d) => d.key), documentReviewCoordinateSpace: items[0].coordinateSpace, kind: 'highlight' }))
    }
    return false
  })

  for (const item of state.decorations) {
    if (!item.showWidget) continue
    decorations.push(Decoration.widget(Math.max(0, Math.min(doc.content.size, item.widgetPos)), () => {
      const el = document.createElement('div')
      el.className = `nova-document-review-widget${item.outdated ? ' is-outdated' : ''}`
      el.id = targetId(item.key); el.dataset.documentReviewTarget = item.key; el.contentEditable = 'false'
      return el
    }, { key: item.key, side: 1, stopEvent: () => true, ignoreSelection: true }))
  }
  return DecorationSet.create(doc, decorations)
}

interface DraftComment extends EditorReviewRange { key: string; body: string; submitting: boolean; anchor: DocumentReviewAnchor }
interface AnnotationGroup { key: string; range: EditorReviewRange; comments: DocumentReviewComment[]; quote: string; outdated: boolean; showWidget: boolean; draft?: DraftComment }

/** Renders durable comments into ProseMirror widget hosts without changing Markdown. */
export const DocumentReviewAnnotations = forwardRef<DocumentReviewAnnotationsHandle, {
  active?: boolean; editor: Editor; target: DocumentReviewTarget; resourceLabel: string; containerRef: RefObject<HTMLDivElement | null>
  comments: DocumentReviewComment[]; decorationStateRef: { current: DocumentReviewDecorationState }
  portalTargets: DocumentReviewPortalTarget[]; anchorAdapter?: DocumentReviewAnchorAdapter; enableBlockComments?: boolean
  onPrepareSnapshot: () => Promise<DocumentReviewSnapshot>
  onCreate: (request: CreateDocumentCommentRequest) => Promise<DocumentReviewComment>
  onUpdate: (comment: DocumentReviewComment, body: string) => Promise<DocumentReviewComment>
  onDelete: (comment: DocumentReviewComment) => Promise<DocumentReviewComment>
}>(function DocumentReviewAnnotations({
  active = true, editor, target, resourceLabel, containerRef, comments, decorationStateRef, portalTargets,
  anchorAdapter = richMarkdownReviewAdapter, enableBlockComments = true, onPrepareSnapshot, onCreate, onUpdate, onDelete,
}, ref) {
  const { t } = useTranslation()
  const [draft, setDraft] = useState<DraftComment | null>(null)
  const [expandedKeys, setExpandedKeys] = useState<ReadonlySet<string>>(() => new Set())
  const [preparing, setPreparing] = useState(false)
  const [quickAction, setQuickAction] = useState<{ top: number; left: number; range: EditorReviewRange } | null>(null)
  const [revealSignal, setRevealSignal] = useState(0)
  const prepReqRef = useRef(0)
  const pendingRevealRef = useRef('')
  const layoutCacheRef = useRef<{ key: string; decorations: DocumentReviewDecoration[] }>({ key: '', decorations: [] })

  const startDraft = useCallback(async (range: EditorReviewRange) => {
    if (preparing) return
    const req = ++prepReqRef.current
    setPreparing(true); setQuickAction(null)
    try {
      const selection = anchorAdapter.captureSelection(editor, range)
      const snapshot = await onPrepareSnapshot()
      if (req !== prepReqRef.current) return
      const anchor = anchorAdapter.createAnchor(editor, snapshot, selection)
      setDraft({ ...range, anchor, key: documentReviewAnchorKey(anchor), body: '', submitting: false })
    } catch (error) {
      if (req !== prepReqRef.current) return
      console.error('Failed to prepare text resource review comments:', error instanceof Error ? error.message : String(error), { target, error })
      toast.error(withErrorLogID(t('editor.review.prepareFailed'), error))
    } finally { if (req === prepReqRef.current) setPreparing(false) }
  }, [anchorAdapter, editor, onPrepareSnapshot, preparing, t, target])

  const startSelectionComment = useCallback(() => {
    const { from, to } = editor.state.selection
    const displayQuote = from === to ? '' : editor.state.doc.textBetween(from, to, '\n').trim()
    if (!displayQuote) return
    editor.chain().setTextSelection(to).run()
    void startDraft({ from, to, widgetPos: commentWidgetPosition(editor.state.doc, to), kind: 'text-range', displayQuote })
  }, [editor, startDraft])

  const revealComment = useCallback((commentID: string) => {
    const comment = comments.find((c) => c.id === commentID)
    if (!comment) return false
    const key = documentReviewAnchorKey(comment.anchor)
    pendingRevealRef.current = key
    setExpandedKeys((cur) => cur.has(key) ? cur : new Set(cur).add(key))
    setRevealSignal((n) => n + 1)
    return true
  }, [comments])

  useImperativeHandle(ref, () => ({ revealComment, startSelectionComment }), [revealComment, startSelectionComment])

  useEffect(() => {
    prepReqRef.current += 1
    setDraft(null); setExpandedKeys(new Set()); setPreparing(false); setQuickAction(null)
    return () => { prepReqRef.current += 1 }
  }, [anchorAdapter.coordinateSpace, target.kind, target.id, target.kind === 'lore_item' ? target.field : ''])

  const toggleExpanded = useCallback((keys: readonly string[]) => {
    setExpandedKeys((cur) => {
      const uniq = [...new Set(keys)]
      if (!uniq.length) return cur
      const next = new Set(cur)
      if (uniq.every((k) => next.has(k))) uniq.forEach((k) => next.delete(k))
      else uniq.forEach((k) => next.add(k))
      return next
    })
  }, [])

  const groups = useMemo(() => buildGroups(editor, comments, draft, expandedKeys, anchorAdapter), [anchorAdapter, comments, draft, editor, expandedKeys])
  const layoutKey = JSON.stringify(groups.map((g) => [anchorAdapter.coordinateSpace, g.key, g.outdated ? null : g.range.from, g.outdated ? null : g.range.to, g.range.widgetPos, g.outdated, g.showWidget]))
  if (layoutCacheRef.current.key !== layoutKey) {
    layoutCacheRef.current = {
      key: layoutKey,
      decorations: groups.map((g) => ({ key: g.key, coordinateSpace: anchorAdapter.coordinateSpace, from: g.outdated ? undefined : g.range.from, to: g.outdated ? undefined : g.range.to, widgetPos: g.range.widgetPos, outdated: g.outdated, showWidget: g.showWidget })),
    }
  }
  const reviewDecorations = layoutCacheRef.current.decorations

  useEffect(() => {
    decorationStateRef.current = { enabled: true, decorations: reviewDecorations, onHighlightClick: toggleExpanded, expandLabel: t('editor.review.expandComment'), collapseLabel: t('editor.review.collapseComment') }
    if (!editor.isDestroyed) editor.view.dispatch(editor.state.tr.setMeta(documentReviewPluginKey, true))
  }, [decorationStateRef, editor, reviewDecorations, t, toggleExpanded])

  useEffect(() => () => {
    decorationStateRef.current = { enabled: false, decorations: [] }
    if (!editor.isDestroyed) editor.view.dispatch(editor.state.tr.setMeta(documentReviewPluginKey, true))
  }, [decorationStateRef, editor])

  useEffect(() => {
    const avail = new Set(groups.map((g) => g.key))
    setExpandedKeys((cur) => { const next = new Set([...cur].filter((k) => avail.has(k))); return next.size === cur.size ? cur : next })
  }, [groups])

  useLayoutEffect(() => {
    if (!portalTargets.length) return
    const align = () => {
      const byKey = new Map<string, HTMLElement>()
      for (const el of editor.view.dom.querySelectorAll<HTMLElement>('[data-document-review-keys]')) for (const k of reviewKeysFromEl(el)) if (!byKey.has(k)) byKey.set(k, el)
      for (const tgt of portalTargets) {
        const hl = byKey.get(tgt.key)
        if (!hl) { tgt.element.style.setProperty('--nova-document-review-anchor-offset', '0px'); continue }
        const hRect = hl.getClientRects()[0] ?? hl.getBoundingClientRect(), tRect = tgt.element.getBoundingClientRect()
        tgt.element.style.setProperty('--nova-document-review-anchor-offset', `${Math.max(0, Math.min(Math.max(0, tRect.width - Math.min(288, tRect.width)), hRect.left - tRect.left))}px`)
      }
    }
    align()
    const ro = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(align)
    ro?.observe(editor.view.dom)
    return () => ro?.disconnect()
  }, [editor, portalTargets])

  useLayoutEffect(() => {
    const key = pendingRevealRef.current
    if (!key || !expandedKeys.has(key)) return
    const highlight = Array.from(editor.view.dom.querySelectorAll<HTMLElement>('[data-document-review-keys]')).find((el) => reviewKeysFromEl(el).includes(key))
    const targetEl = highlight || portalTargets.find((item) => item.key === key)?.element
    if (!targetEl) return
    pendingRevealRef.current = ''
    targetEl.scrollIntoView({ behavior: 'smooth', block: 'center', inline: 'nearest' })
    highlight?.focus({ preventScroll: true })
  }, [editor, expandedKeys, portalTargets, revealSignal])

  useEffect(() => {
    if (!active || !enableBlockComments || draft || preparing || !containerRef.current) { setQuickAction(null); return }
    const container = containerRef.current
    let moveFrame = 0
    let latestEvent: PointerEvent | null = null
    const cancelMove = () => { if (moveFrame) { cancelAnimationFrame(moveFrame); moveFrame = 0 }; latestEvent = null }
    const clear = () => { cancelMove(); setQuickAction((cur) => (cur ? null : cur)) }
    const processPointerMove = (e: PointerEvent) => {
      const el = e.target as HTMLElement | null
      if (el?.closest('[data-document-review-quick-action]')) return
      if (!el || el.closest('.nova-review-comment-thread')) { clear(); return }
      const cRect = container.getBoundingClientRect(), eRect = editor.view.dom.getBoundingClientRect()
      const left = Math.max(4, Math.min(container.clientWidth - 32, eRect.right - cRect.left + 8))
      const vLeft = cRect.left + left - container.scrollLeft
      if (e.clientX < vLeft - 8 || e.clientX > vLeft + 36) { clear(); return }
      const style = getComputedStyle(editor.view.dom)
      const cLeft = Math.min(eRect.right - 1, eRect.left + Math.max(0, Number.parseFloat(style.paddingLeft) || 0) + 1)
      const cRight = Math.max(cLeft, eRect.right - Math.max(0, Number.parseFloat(style.paddingRight) || 0) - 1)
      const pos = eRect.width > 2 && e.clientY >= eRect.top && e.clientY <= eRect.bottom ? editor.view.posAtCoords({ left: Math.max(cLeft, Math.min(cRight, e.clientX)), top: e.clientY })?.pos : undefined
      const range = pos === undefined ? null : textBlockRangeAtPosition(editor.state.doc, pos)
      if (!range) { clear(); return }
      const line = editor.view.coordsAtPos(range.from)
      const top = (line.top + line.bottom) / 2 - cRect.top + container.scrollTop - 12
      setQuickAction((cur) => cur?.range.from === range.from && cur.range.to === range.to && Math.abs(cur.top - top) < 0.5 && Math.abs(cur.left - left) < 0.5 ? cur : { top, left, range })
    }
    const onPointerMove = (e: PointerEvent) => {
      latestEvent = e
      if (moveFrame) return
      moveFrame = requestAnimationFrame(() => {
        moveFrame = 0
        const ev = latestEvent
        latestEvent = null
        if (ev) processPointerMove(ev)
      })
    }
    container.addEventListener('pointermove', onPointerMove, { passive: true }); container.addEventListener('pointerleave', clear); container.addEventListener('scroll', clear, { passive: true })
    const ro = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(clear)
    ro?.observe(container)
    return () => { cancelMove(); container.removeEventListener('pointermove', onPointerMove); container.removeEventListener('pointerleave', clear); container.removeEventListener('scroll', clear); ro?.disconnect() }
  }, [active, containerRef, draft, editor, enableBlockComments, preparing])

  // Attach global outside-pointer tracking only while the hover quick action is visible.
  useEffect(() => {
    if (!quickAction || !containerRef.current) return
    const container = containerRef.current
    const clearOutside = (e: PointerEvent) => {
      if (!(e.target instanceof Node) || !container.contains(e.target)) setQuickAction(null)
    }
    document.addEventListener('pointermove', clearOutside, true)
    return () => document.removeEventListener('pointermove', clearOutside, true)
  }, [containerRef, quickAction])

  const submitDraft = async () => {
    if (!draft?.body.trim()) return
    setDraft((c) => c ? { ...c, submitting: true } : c)
    try {
      const created = await onCreate({ target, body: draft.body.trim(), anchor: draft.anchor })
      setExpandedKeys((c) => new Set(c).add(documentReviewAnchorKey(created.anchor)))
      setDraft(null)
    } catch (error) {
      console.error('Failed to create text resource review comment', { target, error })
      toast.error(withErrorLogID(t('editor.review.createFailed'), error))
      setDraft((c) => c ? { ...c, submitting: false } : c)
    }
  }

  const wrapAction = <T,>(action: 'update' | 'delete', fn: () => Promise<T>, commentID: string) => fn().catch((error) => {
    console.error(`Failed to ${action} text resource review comment`, { target, resourceLabel, commentID, error })
    toast.error(withErrorLogID(t(action === 'update' ? 'editor.review.updateFailed' : 'editor.review.deleteFailed'), error))
    throw error
  })

  const targetMap = new Map(portalTargets.map((item) => [item.key, item.element]))
  return (
    <>
      {quickAction && (
        <button
          type="button" data-document-review-quick-action style={{ top: quickAction.top, left: quickAction.left }}
          aria-label={t('editor.review.commentCurrentLine')} disabled={preparing}
          onPointerDown={(e) => e.preventDefault()} onClick={() => void startDraft(quickAction.range)}
          className="absolute z-20 flex h-6 w-7 items-center justify-center rounded-md border-0 bg-transparent p-0 text-[var(--nova-text-faint)] shadow-none outline-none transition-[color,background-color,transform] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] focus-visible:bg-[var(--nova-hover)] focus-visible:text-[var(--nova-text)] active:scale-95 disabled:cursor-wait disabled:opacity-70"
        >
          {preparing ? <Loader2 className="size-3.5 animate-spin" /> : <Plus className="size-4" />}
        </button>
      )}
      {groups.map((group) => {
        const host = group.showWidget ? targetMap.get(group.key) : undefined
        if (!host) return null
        return createPortal(
          <div className="nova-document-review-thread-anchor">
            <InlineCommentThread
              comments={group.comments}
              quote={group.outdated ? group.quote : undefined}
              anchorLabel={t(group.outdated ? 'editor.review.outdated' : 'editor.review.comment')}
              anchorDescription={group.outdated ? t('editor.review.historicalDescription') : undefined}
              draft={group.draft ? { body: group.draft.body, submitting: group.draft.submitting, onChange: (body) => setDraft((c) => c ? { ...c, body } : c), onSubmit: () => void submitDraft(), onCancel: () => setDraft(null) } : undefined}
              onUpdate={async (comment, body) => { await wrapAction('update', () => onUpdate(comment, body), comment.id) }}
              onDelete={async (comment) => { await wrapAction('delete', () => onDelete(comment), comment.id) }}
              onCollapse={!group.outdated && !group.draft ? () => setExpandedKeys((cur) => { if (!cur.has(group.key)) return cur; const next = new Set(cur); next.delete(group.key); return next }) : undefined}
            />
          </div>,
          host,
          group.key,
        )
      })}
    </>
  )
})

function buildGroups(editor: Editor, comments: DocumentReviewComment[], draft: DraftComment | null, expandedKeys: ReadonlySet<string>, adapter: DocumentReviewAnchorAdapter): AnnotationGroup[] {
  const groups = new Map<string, AnnotationGroup>(), pluginDecos = documentReviewPluginKey.getState(editor.state)
  for (const comment of comments) {
    const key = documentReviewAnchorKey(comment.anchor), existing = groups.get(key)
    if (existing) { existing.comments.push(comment); continue }
    const hits = pluginDecos?.find(0, editor.state.doc.content.size, (s) => Array.isArray(s.documentReviewKeys) && s.documentReviewKeys.includes(key) && s.documentReviewCoordinateSpace === adapter.coordinateSpace && s.kind === 'highlight').filter((d) => d.to > d.from) ?? []
    const mapped = hits.length ? { from: Math.min(...hits.map((d) => d.from)), to: Math.max(...hits.map((d) => d.to)) } : adapter.resolveRange(editor, comment.anchor)
    const from = mapped?.from ?? 0, to = mapped?.to ?? 0, quote = comment.anchor.display_quote || comment.anchor.quote
    const valid = Boolean(quote.trim()) && from > 0 && to > from && to <= editor.state.doc.content.size && editor.state.doc.textBetween(from, to, '\n').trim() === quote.trim()
    groups.set(key, {
      key, comments: [comment], quote, outdated: !valid, showWidget: !valid || expandedKeys.has(key),
      range: { from: valid ? from : 0, to: valid ? to : 0, widgetPos: valid ? commentWidgetPosition(editor.state.doc, to) : editor.state.doc.content.size, kind: comment.anchor.kind, displayQuote: quote },
    })
  }
  if (draft) groups.set(draft.key, { key: draft.key, range: draft, comments: [], quote: draft.displayQuote, outdated: false, showWidget: true, draft })
  return [...groups.values()].sort((a, b) => a.range.widgetPos - b.range.widgetPos || a.key.localeCompare(b.key))
}
