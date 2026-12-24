import type { Node as ProseMirrorNode } from '@tiptap/pm/model'
import { EditorState } from '@tiptap/pm/state'
import type { Editor } from '@tiptap/react'
import { diffChars } from 'diff'
import type { DocumentReviewAnchor, DocumentReviewAnchorKind } from '@/features/document-review/types'
import { normalizeEditorText } from './editorDocument'
import { readMarkdownSourceDocument } from './markdownSourceDocument'

export interface EditorReviewRange { from: number; to: number; widgetPos: number; kind: DocumentReviewAnchorKind; displayQuote: string }
export interface DocumentReviewSnapshot { content: string; revision: string }

type FrozenReviewSelection =
  | { mode: 'rich'; document: ProseMirrorNode; range: EditorReviewRange }
  | { mode: 'source'; content: string; start: number; end: number; range: EditorReviewRange }

/** Maps a TipTap document representation onto canonical Markdown review anchors. */
export interface DocumentReviewAnchorAdapter {
  coordinateSpace: 'rich-markdown-v1' | 'source-markdown-v1'
  captureSelection: (editor: Editor, range: EditorReviewRange) => FrozenReviewSelection
  createAnchor: (editor: Editor, snapshot: DocumentReviewSnapshot, selection: FrozenReviewSelection) => DocumentReviewAnchor
  resolveRange: (editor: Editor, anchor: DocumentReviewAnchor) => EditorReviewRange | null
}

export const documentReviewAnchorKey = (anchor: DocumentReviewAnchor) => `comment:${anchor.revision}:${anchor.start}:${anchor.end}`

const toReviewRange = (editor: Editor, anchor: DocumentReviewAnchor, from: number, to: number): EditorReviewRange =>
  ({ from, to, widgetPos: commentWidgetPosition(editor.state.doc, to), kind: anchor.kind, displayQuote: anchor.display_quote || anchor.quote })

const utf8Bytes = (value: string) => new TextEncoder().encode(value).length
const boundedSlice = (value: string, count: number) => (count < 0 ? Array.from(value).slice(count) : Array.from(value).slice(0, count)).join('')

function buildUtf8Anchor(canonical: string, start: number, end: number, revision: string, range: Pick<EditorReviewRange, 'kind' | 'displayQuote' | 'from' | 'to'>): DocumentReviewAnchor {
  const quote = canonical.slice(start, end)
  const byteStart = utf8Bytes(canonical.slice(0, start))
  return {
    kind: range.kind, encoding: 'utf8-bytes-v1', revision, start: byteStart, end: byteStart + utf8Bytes(quote),
    quote, prefix: boundedSlice(canonical.slice(0, start), -128), suffix: boundedSlice(canonical.slice(end), 128),
    display_quote: range.displayQuote, editor_from: range.from, editor_to: range.to,
  }
}

export const richMarkdownReviewAdapter: DocumentReviewAnchorAdapter = {
  coordinateSpace: 'rich-markdown-v1',
  captureSelection: (editor, range) => ({ mode: 'rich', document: editor.state.doc, range }),
  createAnchor: (editor, snapshot, frozen) => {
    if (frozen.mode !== 'rich') throw new Error('The review selection belongs to a different editor mode')
    const canonical = snapshot.content
    if (!snapshot.revision.trim()) throw new Error('Document revision is unavailable')
    if (!editor.markdown) throw new Error('Markdown serialization is unavailable')
    const canonicalDoc = editor.schema.nodeFromJSON(editor.markdown.parse(canonical))
    if (!reviewDocumentsEquivalent(canonicalDoc, frozen.document)) throw new Error('The editor and workspace snapshots differ')

    const unique = (src: string, base: string) => { let m = base; while (src.includes(m)) m += '\uE002'; return m }
    const startMarker = unique(canonical, '\uE000nova-review-start\uE001')
    const endMarker = unique(canonical + startMarker, '\uE000nova-review-end\uE001')
    const marked = editor.markdown.serialize(EditorState.create({ doc: frozen.document }).tr.insertText(endMarker, frozen.range.to).insertText(startMarker, frozen.range.from).doc.toJSON())
    const sOff = marked.indexOf(startMarker), eOff = marked.indexOf(endMarker)
    if (sOff < 0 || eOff <= sOff) throw new Error('The selected text could not be serialized with stable boundaries')
    const serialized = marked.slice(0, sOff) + marked.slice(sOff + startMarker.length, eOff) + marked.slice(eOff + endMarker.length)
    const mapped = mapAlignedRange(serialized, canonical, sOff, eOff - startMarker.length)
    if (!mapped || !canonicalRangeMatchesEditor(editor, canonical, mapped.start, mapped.end, startMarker, endMarker, frozen.range)) {
      throw new Error('The selected text cannot be mapped safely to canonical Markdown')
    }
    if (!canonical.slice(mapped.start, mapped.end)) throw new Error('The selected text maps to an empty Markdown range')
    return buildUtf8Anchor(canonical, mapped.start, mapped.end, snapshot.revision, frozen.range)
  },
  resolveRange: (editor, anchor) => {
    const from = anchor.editor_from ?? 0, to = anchor.editor_to ?? 0
    const quote = anchor.display_quote || anchor.quote
    if (from > 0 && to > from && to <= editor.state.doc.content.size && editor.state.doc.textBetween(from, to, '\n').trim() === quote.trim()) {
      return toReviewRange(editor, anchor, from, to)
    }
    if (!editor.markdown || anchor.quote !== quote || !quote) return null
    const source = readMarkdownSourceDocument(editor)?.content ?? editor.getMarkdown()
    const sourceRange = resolveRawDocumentReviewAnchor(source, anchor)
    if (!sourceRange || source.indexOf(quote) !== sourceRange.start || source.lastIndexOf(quote) !== sourceRange.start) return null
    const hits: Array<{ from: number; to: number }> = []
    editor.state.doc.descendants((node, pos) => {
      if (hits.length > 1 || !node.isText || !node.text) return
      for (let off = node.text.indexOf(quote); off >= 0 && hits.length <= 1; off = node.text.indexOf(quote, off + 1)) {
        hits.push({ from: pos + off, to: pos + off + quote.length })
      }
    })
    return hits.length === 1 ? toReviewRange(editor, anchor, hits[0].from, hits[0].to) : null
  },
}

export const sourceMarkdownReviewAdapter: DocumentReviewAnchorAdapter = {
  coordinateSpace: 'source-markdown-v1',
  captureSelection: (editor, range) => {
    const source = readMarkdownSourceDocument(editor)
    if (!source) throw new Error('Markdown source document is unavailable')
    const start = range.from - source.contentStart, end = range.to - source.contentStart
    if (start < 0 || end <= start || end > source.content.length) throw new Error('The selected source range is invalid')
    return { mode: 'source', content: source.content, start, end, range }
  },
  createAnchor: (_editor, snapshot, frozen) => {
    if (frozen.mode !== 'source') throw new Error('The review selection belongs to a different editor mode')
    const revision = snapshot.revision.trim()
    if (!revision) throw new Error('Document revision is unavailable')
    if (normalizeEditorText(snapshot.content) !== normalizeEditorText(frozen.content)) throw new Error('The editor and workspace snapshots differ')
    const mapped = frozen.content === snapshot.content ? { start: frozen.start, end: frozen.end } : mapAlignedRange(frozen.content, snapshot.content, frozen.start, frozen.end)
    if (!mapped) throw new Error('The selected source range cannot be mapped to the saved snapshot')
    const selectedQuote = frozen.content.slice(frozen.start, frozen.end)
    if (snapshot.content.slice(mapped.start, mapped.end) !== selectedQuote) throw new Error('The selected source text changed while the snapshot was saved')
    const displayQuote = selectedQuote.trim()
    if (!displayQuote) throw new Error('The selected source range is empty')
    return buildUtf8Anchor(snapshot.content, mapped.start, mapped.end, revision, { ...frozen.range, displayQuote })
  },
  resolveRange: (editor, anchor) => {
    const source = readMarkdownSourceDocument(editor)
    const resolved = source ? resolveRawDocumentReviewAnchor(source.content, anchor) : null
    if (!source || !resolved) return null
    const from = source.contentStart + resolved.start, to = source.contentStart + resolved.end
    return from > 0 && to > from && to <= editor.state.doc.content.size ? toReviewRange(editor, anchor, from, to) : null
  },
}

/** Resolves a stored UTF-8 anchor against the current source without mutating it. */
export function resolveRawDocumentReviewAnchor(content: string, anchor: DocumentReviewAnchor): { start: number; end: number } | null {
  const ctxOk = (s: number, e: number) =>
    (!anchor.prefix || content.slice(Math.max(0, s - anchor.prefix.length), s) === anchor.prefix)
    && (!anchor.suffix || content.slice(e, e + anchor.suffix.length) === anchor.suffix)
  const exactS = utf16OffsetAtByteOffset(content, anchor.start), exactE = utf16OffsetAtByteOffset(content, anchor.end)
  if (exactS !== null && exactE !== null && content.slice(exactS, exactE) === anchor.quote && ctxOk(exactS, exactE)) return { start: exactS, end: exactE }
  if (!anchor.quote) return null
  let match: { start: number; end: number } | null = null
  for (let off = content.indexOf(anchor.quote); off >= 0; off = content.indexOf(anchor.quote, off + 1)) {
    const end = off + anchor.quote.length
    if (ctxOk(off, end)) { if (match) return null; match = { start: off, end } }
  }
  return match
}

function reviewDocumentsEquivalent(left: ProseMirrorNode, right: ProseMirrorNode): boolean {
  if (!left.sameMarkup(right)) return false
  const count = (doc: ProseMirrorNode) => {
    let n = doc.childCount
    while (n > 0 && doc.child(n - 1).type.name === 'paragraph' && doc.child(n - 1).content.size === 0) n -= 1
    return n
  }
  const n = count(left)
  if (n !== count(right)) return false
  for (let i = 0; i < n; i += 1) if (!left.child(i).eq(right.child(i))) return false
  return true
}

function mapAlignedRange(source: string, target: string, start: number, end: number): { start: number; end: number } | null {
  if (start < 0 || end < start || end > source.length) return null
  const segs: Array<{ s0: number; s1: number; t0: number; t1: number; eq: boolean }> = []
  const changes = diffChars(source, target)
  let s = 0, t = 0
  for (let i = 0; i < changes.length;) {
    const c = changes[i]
    if (!c.added && !c.removed) {
      segs.push({ s0: s, s1: s + c.value.length, t0: t, t1: t + c.value.length, eq: true })
      s += c.value.length; t += c.value.length; i += 1
    } else {
      const s0 = s, t0 = t
      while (i < changes.length && (changes[i].added || changes[i].removed)) {
        if (changes[i].removed) s += changes[i].value.length
        if (changes[i].added) t += changes[i].value.length
        i += 1
      }
      segs.push({ s0, s1: s, t0, t1: t, eq: false })
    }
  }
  const mapBound = (off: number, side: 'start' | 'end'): number | null => {
    for (const seg of segs) {
      if (!seg.eq) continue
      const inside = side === 'start' ? off >= seg.s0 && (off < seg.s1 || off === source.length) : off <= seg.s1 && (off > seg.s0 || off === 0)
      if (inside) return seg.t0 + off - seg.s0
    }
    const ed = segs.find((seg) => !seg.eq && off >= seg.s0 && off <= seg.s1)
    if (!ed) return off === source.length ? target.length : null
    if (ed.s1 === ed.s0) return side === 'start' ? ed.t1 : ed.t0
    if (off === ed.s0) return ed.t0
    if (off === ed.s1) return ed.t1
    return ed.t0 + Math.round(((off - ed.s0) / (ed.s1 - ed.s0)) * (ed.t1 - ed.t0))
  }
  const ms = mapBound(start, 'start'), me = mapBound(end, 'end')
  return ms !== null && me !== null && me >= ms ? { start: ms, end: me } : null
}

function canonicalRangeMatchesEditor(editor: Editor, canonical: string, start: number, end: number, startMarker: string, endMarker: string, range: EditorReviewRange): boolean {
  if (!editor.markdown) return false
  const doc = editor.schema.nodeFromJSON(editor.markdown.parse(canonical.slice(0, start) + startMarker + canonical.slice(start, end) + endMarker + canonical.slice(end)))
  const findPos = (needle: string) => {
    let found = -1
    doc.descendants((node, pos) => { if (found < 0 && node.isText && node.text) { const idx = node.text.indexOf(needle); if (idx >= 0) found = pos + idx } })
    return found
  }
  const sPos = findPos(startMarker), ePos = findPos(endMarker)
  if (sPos === range.from && ePos === range.to + startMarker.length) return true
  const bodyStart = sPos + startMarker.length
  if (sPos < 0 || ePos <= bodyStart) return false
  const norm = (v: string) => v.split('\n').map((l) => l.replace(/^\s{0,3}(#{1,6}\s+|[*+\-]\s+|\d+[.)]\s+|>\s?)/, '')).join('\n').replace(/\s+/g, ' ').trim()
  return norm(doc.textBetween(bodyStart, ePos, '\n')) === norm(range.displayQuote)
}

/** Places a comment after its text block while keeping block widgets out of inline DOM. */
export function commentWidgetPosition(doc: ProseMirrorNode, position: number): number {
  const safe = Math.max(0, Math.min(doc.content.size, position))
  for (const c of safe > 0 ? [safe, safe - 1] : [safe]) {
    const r = doc.resolve(c)
    for (let d = r.depth; d > 0; d -= 1) {
      if (!r.node(d).isTextblock || d < 2) continue
      const p = r.node(d - 1).type.name
      if (p === 'listItem' || p === 'taskItem' || p === 'tableCell' || p === 'tableHeader') return Math.max(0, Math.min(doc.content.size, r.after(d)))
      break
    }
  }
  let result = doc.content.size, found = false
  doc.forEach((node, off) => { if (!found && position <= off + node.nodeSize) { result = off + node.nodeSize; found = true } })
  return Math.max(0, Math.min(doc.content.size, result))
}

export function textBlockRangeAtPosition(doc: ProseMirrorNode, position: number): EditorReviewRange | null {
  const r = doc.resolve(Math.max(0, Math.min(doc.content.size, position)))
  for (let d = r.depth; d > 0; d -= 1) {
    const node = r.node(d)
    if (!node.isTextblock) continue
    const from = r.start(d), to = r.end(d), displayQuote = node.textBetween(0, node.content.size, '\n').trim()
    return displayQuote && to > from ? { from, to, widgetPos: commentWidgetPosition(doc, to), kind: 'text-block', displayQuote } : null
  }
  return null
}

function utf16OffsetAtByteOffset(content: string, byteOffset: number): number | null {
  if (!Number.isInteger(byteOffset) || byteOffset < 0) return null
  let bytes = 0
  for (let off = 0; off < content.length;) {
    if (bytes === byteOffset) return off
    const cp = content.codePointAt(off)
    if (cp === undefined) break
    bytes += cp <= 0x7f ? 1 : cp <= 0x7ff ? 2 : cp <= 0xffff ? 3 : 4
    if (bytes > byteOffset) return null
    off += cp > 0xffff ? 2 : 1
  }
  return bytes === byteOffset ? content.length : null
}
