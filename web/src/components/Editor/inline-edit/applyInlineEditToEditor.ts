import { useCallback, useEffect, useRef, useState, type RefObject } from 'react'
import { Extension, type JSONContent } from '@tiptap/core'
import { Plugin, PluginKey } from '@tiptap/pm/state'
import { Decoration, DecorationSet } from '@tiptap/pm/view'
import type { Editor } from '@tiptap/react'
import { createLoreEntityMatcher } from '@/features/lore/lore-entity-matcher'
import type { LoreItem } from '@/lib/api'
import type { InlineEditAnchor } from './InlineEditPopover'
import { INLINE_EDIT_AFTER_BUDGET, INLINE_EDIT_BEFORE_BUDGET, matchInlineEditLoreIds } from './inlineEditPresets'

export type InlineEditApplyAction = 'replace' | 'insert_below'
export interface InlineEditTargetRange { from: number; to: number }
export interface ActiveTipTapInlineEdit {
  range: InlineEditTargetRange; selection: string; before: string; after: string; matchedLoreIds: string[]; anchor: InlineEditAnchor | null
}

export const inlineEditPluginKey = new PluginKey<InlineEditTargetRange | null>('nova-inline-edit-range')

const hasBlockMarkdown = (text: string) => /\n/.test(text) || /^(?:#{1,6}\s|>\s|[-*+]\s|\d+\.\s|```|---+$|\*\*\*+$)/.test(text.trimStart())

function buildBlockNodes(editor: Editor, text: string, isMarkdown: boolean): JSONContent[] {
  if (isMarkdown && editor.markdown) {
    const parsed = editor.markdown.parse(text)
    if (parsed?.type === 'doc' && Array.isArray(parsed.content) && parsed.content.length > 0) return parsed.content
  }
  return text.split(/\n{2,}/).map((para) => {
    const content: JSONContent[] = []
    para.split('\n').forEach((line, i) => {
      if (i > 0) content.push({ type: 'hardBreak' })
      if (line) content.push({ type: 'text', text: line })
    })
    return content.length > 0 ? { type: 'paragraph', content } : { type: 'paragraph' }
  })
}

/** Applies an accepted inline AI edit in a single atomic transaction for native undo. */
export function applyInlineEditToTipTap(editor: Editor, range: InlineEditTargetRange, text: string, action: InlineEditApplyAction, isMarkdown: boolean): boolean {
  if (editor.isDestroyed) return false
  const normalized = text.replace(/\r\n/g, '\n')
  if (!normalized.trim()) return false
  const { doc } = editor.state
  const from = Math.max(0, Math.min(range.from, doc.content.size)), to = Math.max(from, Math.min(range.to, doc.content.size))
  if (action === 'insert_below') {
    const resolved = doc.resolve(to)
    return editor.chain().focus().insertContentAt(resolved.depth >= 1 ? resolved.after(1) : to, buildBlockNodes(editor, normalized, isMarkdown), { updateSelection: true }).run()
  }
  if (doc.resolve(from).sameParent(doc.resolve(to)) && !hasBlockMarkdown(normalized)) {
    const parsed = isMarkdown && editor.markdown ? editor.markdown.parse(normalized) : null
    const onlyPara = parsed?.type === 'doc' && parsed.content?.length === 1 && parsed.content[0]?.type === 'paragraph' ? parsed.content[0].content : null
    return editor.chain().focus().insertContentAt({ from, to }, Array.isArray(onlyPara) && onlyPara.length > 0 ? onlyPara : { type: 'text', text: normalized }, { updateSelection: true }).run()
  }
  return editor.chain().focus().insertContentAt({ from, to }, buildBlockNodes(editor, normalized, isMarkdown), { updateSelection: true }).run()
}

/** Extracts bounded surrounding context around a ProseMirror range without serializing the full doc. */
export function extractTipTapInlineEditContext(editor: Editor, range: InlineEditTargetRange, beforeBudget: number, afterBudget: number) {
  const { doc } = editor.state
  const from = Math.max(0, Math.min(range.from, doc.content.size)), to = Math.max(from, Math.min(range.to, doc.content.size))
  return {
    before: doc.textBetween(Math.max(0, from - beforeBudget * 2), from, '\n\n').slice(-beforeBudget),
    selection: from < to ? doc.textBetween(from, to, '\n\n') : '',
    after: doc.textBetween(to, Math.min(doc.content.size, to + afterBudget * 2), '\n\n').slice(0, afterBudget),
  }
}

/** Non-destructive highlight for the locked inline-edit target range or insertion caret. */
export function createInlineEditDecorationExtension() {
  return Extension.create({
    name: 'novaInlineEditDecoration',
    addProseMirrorPlugins: () => [new Plugin<InlineEditTargetRange | null>({
      key: inlineEditPluginKey,
      state: {
        init: () => null,
        apply: (tr, prev) => {
          const meta = tr.getMeta(inlineEditPluginKey) as InlineEditTargetRange | null | undefined
          return meta !== undefined ? meta : prev && tr.docChanged ? { from: tr.mapping.map(prev.from), to: tr.mapping.map(prev.to) } : prev
        },
      },
      props: {
        decorations: (state) => {
          const range = inlineEditPluginKey.getState(state)
          if (!range) return DecorationSet.empty
          const max = state.doc.content.size, from = Math.max(0, Math.min(range.from, max)), to = Math.max(from, Math.min(range.to, max))
          return DecorationSet.create(state.doc, [
            from < to
              ? Decoration.inline(from, to, { class: 'nova-inline-edit-target', 'data-inline-edit-target': 'true' })
              : Decoration.widget(from, () => Object.assign(document.createElement('span'), { className: 'nova-inline-edit-caret', ariaHidden: 'true' }), { side: 1 }),
          ])
        },
      },
    })],
  })
}

/** Coordinates inline AI edit state, target highlighting, editor lock during preview, and single-transaction acceptance. */
export function useTipTapInlineEdit({ editor, containerRef, enabled, isMarkdown, resetKey, loreItems }: {
  editor: Editor | null; containerRef: RefObject<HTMLElement | null>; enabled: boolean; isMarkdown: boolean; resetKey: string; loreItems: readonly LoreItem[]
}) {
  const [session, setSession] = useState<ActiveTipTapInlineEdit | null>(null)
  const loreRef = useRef(loreItems)
  loreRef.current = loreItems
  const lockedRef = useRef(false)

  const releaseLock = useCallback((instance: Editor | null, restoreEditable: boolean) => {
    if (!lockedRef.current) return
    lockedRef.current = false
    if (!instance || instance.isDestroyed) return
    instance.view.dispatch(instance.state.tr.setMeta(inlineEditPluginKey, null))
    if (restoreEditable) instance.setEditable(true)
  }, [])

  const close = useCallback(() => {
    setSession(null)
    releaseLock(editor, enabled)
    if (editor && !editor.isDestroyed && enabled) editor.commands.focus()
  }, [editor, enabled, releaseLock])

  const cancelSilently = useCallback(() => {
    if (!lockedRef.current) return
    setSession(null)
    releaseLock(editor, enabled)
  }, [editor, enabled, releaseLock])

  useEffect(() => { cancelSilently() }, [cancelSilently, resetKey])

  useEffect(() => {
    if (!editor || editor.isDestroyed) return
    if (!enabled || !session) { releaseLock(editor, enabled); return }
    lockedRef.current = true
    editor.setEditable(false)
    editor.view.dispatch(editor.state.tr.setMeta(inlineEditPluginKey, session.range))
  }, [editor, enabled, releaseLock, session])

  const openFromCurrentSelection = useCallback(() => {
    if (!enabled || !editor || editor.isDestroyed) return false
    const { from, to } = editor.state.selection, range = { from, to }
    const { before, selection, after } = extractTipTapInlineEditContext(editor, range, INLINE_EDIT_BEFORE_BUDGET, INLINE_EDIT_AFTER_BUDGET)
    const matcher = loreRef.current.length > 0 ? createLoreEntityMatcher(loreRef.current, { enabled: true, matchKeywords: true }) : null
    let anchor: InlineEditAnchor | null = null
    const el = containerRef.current
    if (el) {
      try {
        const s = editor.view.coordsAtPos(from), e = editor.view.coordsAtPos(to), rect = el.getBoundingClientRect()
        anchor = { top: Math.min(s.top, e.top) - rect.top + el.scrollTop, bottom: Math.max(s.bottom, e.bottom) - rect.top + el.scrollTop, left: s.left - rect.left }
      } catch { anchor = null }
    }
    setSession({ range, selection, before, after, matchedLoreIds: matchInlineEditLoreIds(matcher, selection, before, after), anchor })
    return true
  }, [containerRef, editor, enabled])

  const apply = useCallback((text: string, action: InlineEditApplyAction) => {
    if (!editor || editor.isDestroyed || !session) return
    const target = session.range
    setSession(null); releaseLock(editor, true)
    applyInlineEditToTipTap(editor, target, text, action, isMarkdown)
  }, [editor, isMarkdown, releaseLock, session])

  return { session, isOpen: session !== null, openFromCurrentSelection, close, cancelSilently, apply }
}
