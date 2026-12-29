import { Extension } from '@tiptap/core'
import type { Editor } from '@tiptap/react'
import type { Node as ProseMirrorNode } from '@tiptap/pm/model'
import { Plugin, PluginKey, TextSelection as PmTextSelection, type Transaction } from '@tiptap/pm/state'
import { Decoration, DecorationSet, type EditorView } from '@tiptap/pm/view'
import { LORE_LENS_ATTR, LORE_LENS_CLASS, type LoreEntityMatcher } from '@/features/lore/lore-entity-matcher'
import { findDialogueHighlightRanges } from '@/lib/dialogue-highlight'

export interface SearchState { query: string; index: number; useRegex: boolean; matches?: SearchMatch[]; onMatchesUpdated?: (matches: SearchMatch[]) => void }
export interface SearchMatch { from: number; to: number }

interface IncrementalState { decorations: DecorationSet; complete: boolean; signature: string; dirtyRanges?: DocRange[] }
interface IncrementalMeta { rebuild?: boolean; flushComposition?: boolean; completed?: { document: ProseMirrorNode; signature: string; decorations: DecorationSet } }
interface DocRange { from: number; to: number }

export const searchPluginKey = new PluginKey<DecorationSet>('nova-search-highlight')
export const dialogueHighlightPluginKey = new PluginKey<IncrementalState>('nova-editor-dialogue-highlight')
export const loreLensPluginKey = new PluginKey<IncrementalState>('nova-editor-lore-lens')

const DEFERRED_REBUILD_MIN_SIZE = 32 * 1024
const EXCLUDED_BLOCKS = new Set(['codeBlock'])
const EXCLUDED_MARKS = new Set(['code', 'link'])

const SEARCH_DOC_REBUILD_DEBOUNCE_MS = 120

/** Highlight search matches in ProseMirror decorations. */
export function createSearchHighlightExtension(searchStateRef: { current: SearchState }) {
  return Extension.create({
    name: 'novaSearchHighlight',
    addProseMirrorPlugins: () => [new Plugin<DecorationSet>({
      key: searchPluginKey,
      state: {
        init: (_, s) => createSearchDecorations(s.doc, searchStateRef.current, false),
        apply: (tr, prev, _o, next) => {
          const meta = tr.getMeta(searchPluginKey)
          if (meta) return createSearchDecorations(next.doc, searchStateRef.current, meta !== 'rescan')
          if (!searchStateRef.current.query.trim()) return prev === DecorationSet.empty ? prev : DecorationSet.empty
          if (tr.docChanged) return prev.map(tr.mapping, next.doc)
          return prev
        },
      },
      props: { decorations: (s) => searchPluginKey.getState(s) ?? DecorationSet.empty },
      view: () => {
        let timer: ReturnType<typeof setTimeout> | null = null
        return {
          update: (view, prevState) => {
            if (view.state.doc === prevState.doc || !searchStateRef.current.query.trim()) return
            if (timer !== null) clearTimeout(timer)
            timer = setTimeout(() => {
              timer = null
              if (!searchStateRef.current.query.trim()) return
              const nextMatches = findSearchMatchesInDoc(view.state.doc, searchStateRef.current.query, searchStateRef.current.useRegex)
              searchStateRef.current = { ...searchStateRef.current, matches: nextMatches }
              view.dispatch(view.state.tr.setMeta(searchPluginKey, true).setMeta('addToHistory', false))
              searchStateRef.current.onMatchesUpdated?.(nextMatches)
            }, SEARCH_DOC_REBUILD_DEBOUNCE_MS)
          },
          destroy: () => {
            if (timer !== null) { clearTimeout(timer); timer = null }
          },
        }
      },
    })],
  })
}

/** Non-destructive incremental dialogue highlight overlay. */
export function createDialogueHighlightExtension() {
  const push = (text: string, pos: number, out: Decoration[]) => {
    for (const r of findDialogueHighlightRanges(text)) out.push(Decoration.inline(pos + r.from, pos + r.to, { class: 'nova-editor-dialogue-highlight' }))
  }
  return Extension.create({
    name: 'novaEditorDialogueHighlight',
    addProseMirrorPlugins: () => [createIncrementalDecorationPlugin({
      key: dialogueHighlightPluginKey,
      getSource: () => ({ signature: 'dialogue' }),
      appendNode: (node, pos, _src, out) => {
        if (node.isText && node.text) push(node.text, pos, out)
        else node.descendants((d, rel) => { if (d.isText && d.text) push(d.text, pos + 1 + rel, out) })
      },
      collectRange: (doc, range, _src, out) => doc.nodesBetween(range.from, range.to, (n, p) => { if (n.isText && n.text) push(n.text, p, out) }),
    })],
  })
}

/** Non-destructive incremental Lore entity overlay; defers rebuilds during CJK IME composition. */
export function createLoreLensExtension(matcherRef: { current: LoreEntityMatcher | null }) {
  const visit = (node: ProseMirrorNode, pos: number, matcher: LoreEntityMatcher, out: Decoration[]): boolean => {
    if (EXCLUDED_BLOCKS.has(node.type.name)) return false
    if (!node.isTextblock) return true
    const seen = new Set<string>()
    node.forEach((child, offset) => {
      if (!child.isText || !child.text || child.marks.some((m) => EXCLUDED_MARKS.has(m.type.name))) return
      for (const m of matcher.findMatches(child.text, seen)) {
        out.push(Decoration.inline(pos + 1 + offset + m.from, pos + 1 + offset + m.to, { class: LORE_LENS_CLASS, [LORE_LENS_ATTR]: m.itemId }))
      }
    })
    return false
  }
  return Extension.create({
    name: 'novaEditorLoreLens',
    addProseMirrorPlugins: () => [createIncrementalDecorationPlugin<LoreEntityMatcher>({
      key: loreLensPluginKey,
      deferDuringComposition: true,
      getSource: () => (matcherRef.current?.hasTerms ? matcherRef.current : null),
      appendNode: (node, pos, matcher, out) => { if (visit(node, pos, matcher, out)) node.descendants((d, rel) => visit(d, pos + 1 + rel, matcher, out)) },
      collectRange: (doc, range, matcher, out) => doc.nodesBetween(range.from, range.to, (n, p) => visit(n, p, matcher, out)),
    })],
  })
}

function createIncrementalDecorationPlugin<TSource extends { signature: string }>(opts: {
  key: PluginKey<IncrementalState>
  getSource: () => TSource | null
  deferDuringComposition?: boolean
  appendNode: (node: ProseMirrorNode, pos: number, source: TSource, out: Decoration[]) => void
  collectRange: (doc: ProseMirrorNode, range: DocRange, source: TSource, out: Decoration[]) => void
}) {
  let composing = false
  return new Plugin<IncrementalState>({
    key: opts.key,
    state: {
      init: () => { const src = opts.getSource(); return { decorations: DecorationSet.empty, complete: !src, signature: src?.signature ?? '' } },
      apply: (tr, prev, _o, next) => {
        const meta = tr.getMeta(opts.key) as IncrementalMeta | undefined
        const src = opts.getSource()
        const sig = src?.signature ?? ''
        if (meta?.completed) return meta.completed.document === next.doc && meta.completed.signature === sig ? { decorations: meta.completed.decorations, complete: true, signature: sig } : prev
        if (meta?.rebuild) return src ? { decorations: DecorationSet.empty, complete: false, signature: sig } : { decorations: DecorationSet.empty, complete: true, signature: '' }
        if (!src) return prev.decorations === DecorationSet.empty && prev.complete && prev.signature === '' ? prev : { decorations: DecorationSet.empty, complete: true, signature: '' }
        if (prev.signature !== sig) return { decorations: DecorationSet.empty, complete: false, signature: sig }
        if (meta?.flushComposition) {
          if (prev.complete) return prev
          if (prev.dirtyRanges && prev.dirtyRanges.length > 0) {
            return applyRangesIncrementally(next.doc, prev.decorations, prev.dirtyRanges, src, sig, opts.collectRange)
          }
          return { decorations: prev.decorations, complete: false, signature: sig }
        }
        if (!tr.docChanged) return prev

        const mapped = prev.decorations.map(tr.mapping, tr.doc)
        if (opts.deferDuringComposition && composing) {
          if (prev.complete || prev.dirtyRanges !== undefined) {
            const nextRanges = mergeDocRanges([
              ...mapDocRanges(prev.dirtyRanges ?? [], tr, next.doc),
              ...changedTextblockRanges(tr, next.doc),
            ])
            const dirtySize = nextRanges.reduce((sum, r) => sum + r.to - r.from, 0)
            if (dirtySize < DEFERRED_REBUILD_MIN_SIZE || dirtySize < next.doc.content.size / 4) {
              return { decorations: mapped, complete: false, signature: sig, dirtyRanges: nextRanges }
            }
          }
          return { decorations: mapped, complete: false, signature: sig }
        }
        if (!prev.complete) return { decorations: mapped, complete: false, signature: sig }
        const ranges = changedTextblockRanges(tr, next.doc)
        return applyRangesIncrementally(next.doc, mapped, ranges, src, sig, opts.collectRange)
      },
    },
    props: {
      decorations: (s) => opts.key.getState(s)?.decorations ?? DecorationSet.empty,
      ...(opts.deferDuringComposition ? {
        handleDOMEvents: {
          compositionstart: () => { composing = true; return false },
          compositionend: (view) => {
            composing = false
            const st = opts.key.getState(view.state)
            if (st && !st.complete && opts.getSource()) {
              view.dispatch(view.state.tr.setMeta(opts.key, { flushComposition: true } satisfies IncrementalMeta).setMeta('addToHistory', false))
            }
            return false
          },
        },
      } : {}),
    },
    view: (view) => {
      let buildDoc: ProseMirrorNode | null = null, buildSig = '', cancel: (() => void) | null = null
      const stop = () => { cancel?.(); cancel = null; buildDoc = null; buildSig = '' }
      const ensureComplete = (v: EditorView) => {
        const src = opts.getSource()
        if (!src || opts.key.getState(v.state)?.complete || (opts.deferDuringComposition && v.composing)) { stop(); return }
        const doc = v.state.doc
        if (buildDoc === doc && buildSig === src.signature) return
        stop(); buildDoc = doc; buildSig = src.signature
        let idx = 0, offset = 0, cancelled = false, decorations = DecorationSet.empty, cancelSlice: (() => void) | null = null
        const schedule = (cb: (d?: IdleDeadline) => void) => typeof window.requestIdleCallback === 'function'
          ? ((id) => () => window.cancelIdleCallback(id))(window.requestIdleCallback(cb))
          : ((id) => () => window.cancelAnimationFrame(id))(window.requestAnimationFrame(() => cb()))
        const run = (deadline?: IdleDeadline) => {
          cancelSlice = null
          const out: Decoration[] = []
          for (let n = 0; idx < doc.childCount && n < (deadline ? Infinity : 32) && (n === 0 || !deadline || deadline.timeRemaining() > 1); n++) {
            const child = doc.child(idx++)
            opts.appendNode(child, offset, src, out)
            offset += child.nodeSize
          }
          if (out.length) decorations = decorations.add(doc, out)
          if (cancelled) return
          if (idx < doc.childCount) { cancelSlice = schedule(run); return }
          if (buildDoc !== doc || buildSig !== src.signature || v.state.doc !== doc || opts.getSource()?.signature !== src.signature) return
          buildDoc = null; buildSig = ''; cancel = null
          v.dispatch(v.state.tr.setMeta(opts.key, { completed: { document: doc, signature: src.signature, decorations } } satisfies IncrementalMeta).setMeta('addToHistory', false))
        }
        cancelSlice = schedule(run)
        cancel = () => { cancelled = true; cancelSlice?.(); cancelSlice = null }
      }
      ensureComplete(view)
      return { update: ensureComplete, destroy: stop }
    },
  })
}

function applyRangesIncrementally<TSource>(
  doc: ProseMirrorNode,
  mapped: DecorationSet,
  ranges: DocRange[],
  src: TSource,
  signature: string,
  collectRange: (doc: ProseMirrorNode, range: DocRange, source: TSource, out: Decoration[]) => void,
): IncrementalState {
  let decorations = ranges.reduce((set, r) => set.remove(set.find(r.from, r.to)), mapped)
  const changed = ranges.reduce((sum, r) => sum + r.to - r.from, 0)
  if (changed >= DEFERRED_REBUILD_MIN_SIZE && changed >= doc.content.size / 4) {
    return { decorations, complete: false, signature }
  }
  for (const r of ranges) {
    const additions: Decoration[] = []
    collectRange(doc, r, src, additions)
    if (additions.length) decorations = decorations.add(doc, additions)
  }
  return { decorations, complete: true, signature }
}

function mergeDocRanges(ranges: DocRange[]): DocRange[] {
  const merged: DocRange[] = []
  for (const r of ranges.filter((x) => x.to >= x.from).sort((a, b) => a.from - b.from)) {
    const prev = merged.at(-1)
    if (!prev || r.from > prev.to) merged.push({ ...r })
    else prev.to = Math.max(prev.to, r.to)
  }
  return merged
}

function mapDocRanges(ranges: DocRange[], tr: Transaction, doc: ProseMirrorNode): DocRange[] {
  const clamp = (p: number) => Math.max(0, Math.min(doc.content.size, p))
  return ranges.map((r) => {
    const a = clamp(tr.mapping.map(r.from, -1))
    const b = clamp(tr.mapping.map(r.to, 1))
    return { from: Math.min(a, b), to: Math.max(a, b) }
  })
}

function changedTextblockRanges(tr: Transaction, doc: ProseMirrorNode): DocRange[] {
  const clamp = (p: number) => Math.max(0, Math.min(doc.content.size, p))
  const blockNear = (pos: number, dir: -1 | 1): DocRange | null => {
    for (const c of [pos, pos + dir, pos - dir]) {
      if (c < 0 || c > doc.content.size) continue
      const r = doc.resolve(c)
      for (let d = r.depth; d > 0; d -= 1) if (r.node(d).isTextblock) return { from: r.start(d), to: r.end(d) }
    }
    return null
  }
  const ranges: DocRange[] = []
  tr.mapping.maps.forEach((stepMap, i) => stepMap.forEach((_of, _ot, nf, nt) => {
    const rem = tr.mapping.slice(i + 1)
    const a = clamp(Math.min(rem.map(nf, -1), rem.map(nt, 1))), b = clamp(Math.max(rem.map(nf, -1), rem.map(nt, 1)))
    ranges.push({ from: blockNear(a, 1)?.from ?? a, to: blockNear(b, -1)?.to ?? Math.max(a, b) })
  }))
  return mergeDocRanges(ranges)
}

const compileSearchRegex = (q: string) => { try { return q.trim() ? new RegExp(q.trim(), 'gi') : null } catch { return null } }

function findSearchMatchesInDoc(doc: ProseMirrorNode, query: string, useRegex: boolean): SearchMatch[] {
  const trimmed = query.trim()
  if (!trimmed) return []
  const regex = useRegex ? compileSearchRegex(trimmed) : null
  if (useRegex && !regex) return []
  const lower = trimmed.toLowerCase()
  const matches: SearchMatch[] = []
  doc.descendants((node, pos) => {
    if (!node.isText || !node.text) return
    if (regex) {
      regex.lastIndex = 0
      for (let m = regex.exec(node.text); m; m = regex.exec(node.text)) {
        if (!m[0].length) { regex.lastIndex++; continue }
        matches.push({ from: pos + m.index, to: pos + m.index + m[0].length })
      }
      return
    }
    const text = node.text.toLowerCase()
    for (let idx = text.indexOf(lower); idx !== -1; idx = text.indexOf(lower, idx + lower.length)) {
      matches.push({ from: pos + idx, to: pos + idx + lower.length })
    }
  })
  return matches
}

function createSearchDecorations(doc: ProseMirrorNode, state: SearchState, reuseMatches: boolean) {
  const matches = reuseMatches && state.matches !== undefined ? state.matches : findSearchMatchesInDoc(doc, state.query, state.useRegex)
  if (!reuseMatches || state.matches === undefined) state.matches = matches
  if (!matches.length) return DecorationSet.empty
  const cur = clampIndex(state.index, matches.length)
  return DecorationSet.create(doc, matches.map((m, i) => Decoration.inline(m.from, m.to, { class: i === cur ? 'nova-search-match nova-search-current' : 'nova-search-match' })))
}

export const findSearchMatches = (editor: Editor, query: string, useRegex = false) => findSearchMatchesInDoc(editor.state.doc, query, useRegex)
export const clampIndex = (index: number, length: number) => ((index % length) + length) % length

export function selectSearchMatch(editor: Editor, match: SearchMatch) {
  editor.view.dispatch(editor.state.tr.setSelection(PmTextSelection.create(editor.state.doc, match.from, match.to)).scrollIntoView())
  requestAnimationFrame(() => (editor.view.dom.querySelector('.nova-search-current') as HTMLElement | null)?.scrollIntoView({ block: 'nearest', behavior: 'smooth' }))
}

const buildReplacement = (matched: string, query: string, replacement: string, useRegex: boolean) => {
  const regex = useRegex ? compileSearchRegex(query) : null
  return regex ? matched.replace(regex, replacement) : replacement
}

export function replaceCurrentSearchMatch(editor: Editor, query: string, replacement: string, useRegex: boolean, currentIndex: number): boolean {
  const matches = findSearchMatches(editor, query, useRegex)
  if (!matches.length) return false
  const m = matches[clampIndex(currentIndex, matches.length)]
  editor.view.dispatch(editor.state.tr.replaceRangeWith(m.from, m.to, editor.state.schema.text(buildReplacement(editor.state.doc.textBetween(m.from, m.to), query, replacement, useRegex))))
  return true
}

export function replaceAllSearchMatches(editor: Editor, query: string, replacement: string, useRegex: boolean): number {
  const matches = findSearchMatches(editor, query, useRegex)
  if (!matches.length) return 0
  const tr = editor.state.tr
  for (let i = matches.length - 1; i >= 0; i--) {
    const m = matches[i]
    tr.replaceRangeWith(m.from, m.to, editor.state.schema.text(buildReplacement(editor.state.doc.textBetween(m.from, m.to), query, replacement, useRegex)))
  }
  editor.view.dispatch(tr)
  return matches.length
}
