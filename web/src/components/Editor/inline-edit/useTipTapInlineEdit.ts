import { useCallback, useEffect, useRef, useState, type RefObject } from 'react'
import { Extension } from '@tiptap/core'
import { Plugin, PluginKey } from '@tiptap/pm/state'
import { Decoration, DecorationSet } from '@tiptap/pm/view'
import type { Editor } from '@tiptap/react'
import { createLoreEntityMatcher } from '@/features/lore/lore-entity-matcher'
import type { LoreItem } from '@/lib/api'
import { applyInlineEditToTipTap, extractTipTapInlineEditContext, type InlineEditApplyAction, type InlineEditTargetRange } from './applyInlineEditToEditor'
import type { InlineEditAnchor } from './InlineEditPopover'
import { INLINE_EDIT_AFTER_BUDGET, INLINE_EDIT_BEFORE_BUDGET, matchInlineEditLoreIds } from './inlineEditPresets'

export const inlineEditPluginKey = new PluginKey<InlineEditTargetRange | null>('nova-inline-edit-range')

/** Non-destructive highlight for the locked inline-edit target range or insertion caret. */
export function createInlineEditDecorationExtension() {
  return Extension.create({
    name: 'novaInlineEditDecoration',
    addProseMirrorPlugins: () => [
      new Plugin<InlineEditTargetRange | null>({
        key: inlineEditPluginKey,
        state: {
          init: () => null,
          apply: (tr, prev) => {
            const meta = tr.getMeta(inlineEditPluginKey) as InlineEditTargetRange | null | undefined
            if (meta !== undefined) return meta
            return prev && tr.docChanged ? { from: tr.mapping.map(prev.from), to: tr.mapping.map(prev.to) } : prev
          },
        },
        props: {
          decorations: (state) => {
            const range = inlineEditPluginKey.getState(state)
            if (!range) return DecorationSet.empty
            const max = state.doc.content.size
            const from = Math.max(0, Math.min(range.from, max))
            const to = Math.max(from, Math.min(range.to, max))
            return DecorationSet.create(state.doc, [
              from < to
                ? Decoration.inline(from, to, { class: 'nova-inline-edit-target', 'data-inline-edit-target': 'true' })
                : Decoration.widget(from, () => {
                    const el = document.createElement('span')
                    el.className = 'nova-inline-edit-caret'
                    el.setAttribute('aria-hidden', 'true')
                    return el
                  }, { side: 1 }),
            ])
          },
        },
      }),
    ],
  })
}

export interface ActiveTipTapInlineEdit {
  range: InlineEditTargetRange; selection: string; before: string; after: string; matchedLoreIds: string[]; anchor: InlineEditAnchor | null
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

  useEffect(() => {
    if (!lockedRef.current) return
    setSession(null)
    releaseLock(editor, enabled)
  }, [editor, enabled, releaseLock, resetKey])

  useEffect(() => {
    if (!editor || editor.isDestroyed) return
    if (!enabled || !session) { releaseLock(editor, enabled); return }
    lockedRef.current = true
    editor.setEditable(false)
    editor.view.dispatch(editor.state.tr.setMeta(inlineEditPluginKey, session.range))
  }, [editor, enabled, releaseLock, session])

  const openFromCurrentSelection = useCallback(() => {
    if (!enabled || !editor || editor.isDestroyed) return false
    const { from, to } = editor.state.selection
    const range: InlineEditTargetRange = { from, to }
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
    setSession(null)
    releaseLock(editor, true)
    applyInlineEditToTipTap(editor, target, text, action, isMarkdown)
  }, [editor, isMarkdown, releaseLock, session])

  return { session, isOpen: session !== null, openFromCurrentSelection, close, cancelSilently, apply }
}
