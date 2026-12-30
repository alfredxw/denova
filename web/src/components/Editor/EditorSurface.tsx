import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from 'react'
import { ChevronDown, ChevronUp, MessageCirclePlus, Quote, Regex, Replace, Search, X } from 'lucide-react'
import { EditorContent, type Editor } from '@tiptap/react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { clampIndex, findSearchMatches, replaceAllSearchMatches, replaceCurrentSearchMatch, searchPluginKey, selectSearchMatch, type SearchMatch, type SearchState } from './editorDecorations'
import { getLineNumber } from './editorDocument'
import type { EditorSettings } from './EditorSettingsPanel'

export interface SelectionToolbarExtraAction { label: string; icon: ReactNode; onClick: () => void }

const iconBtnCls = 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
const activeBtnCls = 'text-[var(--nova-accent)] hover:bg-[var(--nova-hover)]'

/** Self-contained search & replace bar + presentation surface for WritingDocumentEditor. */
export function EditorSurface({
  containerRef, editor, settings, themeStyle, nativeIndent, searchOpen, onSearchOpenChange, searchStateRef,
  searchIntent, active, showSelectionToolbar, selectionToolbarMode = 'quote', selectionLeadingAction,
  onSelectionAction, selectionSecondaryAction, reviewAnnotations, loreLensOverlay, inlineEditOverlay,
  startOfChapter, endOfChapter,
}: {
  containerRef: RefObject<HTMLDivElement | null>
  editor: Editor | null
  settings: EditorSettings
  themeStyle: { background: string; color: string; accent: string; dialogueHighlight: string }
  nativeIndent: boolean
  searchOpen: boolean
  onSearchOpenChange: (open: boolean) => void
  searchStateRef: { current: SearchState }
  searchIntent?: { query: string; line: number; nonce: number } | null
  active: boolean
  showSelectionToolbar: boolean
  selectionToolbarMode?: 'quote' | 'comment'
  selectionLeadingAction?: SelectionToolbarExtraAction | null
  onSelectionAction?: () => void
  selectionSecondaryAction?: SelectionToolbarExtraAction | null
  reviewAnnotations?: ReactNode
  loreLensOverlay?: ReactNode
  inlineEditOverlay?: ReactNode
  /** Mobile start-of-chapter prompt rendered before the editor content. */
  startOfChapter?: ReactNode
  /** Mobile end-of-chapter prompt rendered in the document flow after the editor content. */
  endOfChapter?: ReactNode
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const [index, setIndex] = useState(0)
  const [matches, setMatches] = useState<SearchMatch[]>([])
  const [useRegex, setUseRegex] = useState(false)
  const [replaceOpen, setReplaceOpen] = useState(false)
  const [replaceText, setReplaceText] = useState('')
  const inputRef = useRef<HTMLInputElement>(null)
  const lastIntentNonceRef = useRef<number | null>(null)

  const syncDecorations = useCallback((q: string, found: SearchMatch[], idx: number, select = true, regexFlag = useRegex) => {
    if (!editor) return
    const nextIdx = found.length === 0 ? 0 : clampIndex(idx, found.length)
    searchStateRef.current = { ...searchStateRef.current, query: q, index: nextIdx, useRegex: regexFlag, matches: found }
    setMatches(found); setIndex(nextIdx)
    editor.view.dispatch(editor.state.tr.setMeta(searchPluginKey, true))
    if (select && found.length > 0) selectSearchMatch(editor, found[nextIdx])
  }, [editor, searchStateRef, useRegex])

  useEffect(() => {
    searchStateRef.current.onMatchesUpdated = (found) => {
      setMatches(found)
      setIndex((cur) => (found.length === 0 ? 0 : clampIndex(cur, found.length)))
    }
    return () => { searchStateRef.current.onMatchesUpdated = undefined }
  }, [searchStateRef])

  const updateSearch = useCallback((q: string, idx = 0, regexFlag = useRegex) => {
    if (!editor) return
    setQuery(q)
    syncDecorations(q, findSearchMatches(editor, q, regexFlag), idx, true, regexFlag)
  }, [editor, syncDecorations, useRegex])

  const closeSearch = useCallback(() => {
    if (editor) { searchStateRef.current = { ...searchStateRef.current, query: '', index: 0, useRegex, matches: [] }; editor.view.dispatch(editor.state.tr.setMeta(searchPluginKey, true)) }
    onSearchOpenChange(false); setQuery(''); setIndex(0); setMatches([]); setReplaceOpen(false); setReplaceText('')
    editor?.commands.focus()
  }, [editor, onSearchOpenChange, searchStateRef, useRegex])

  useEffect(() => { if (searchOpen) requestAnimationFrame(() => inputRef.current?.focus()) }, [searchOpen])

  useEffect(() => {
    if (!active || !editor || !searchIntent?.query.trim() || lastIntentNonceRef.current === searchIntent.nonce) return
    const frame = requestAnimationFrame(() => {
      if (editor.isDestroyed) return
      const found = findSearchMatches(editor, searchIntent.query, useRegex)
      const targetIdx = searchIntent.line > 0 ? found.findIndex((m) => getLineNumber(editor.state.doc, m.from) === searchIntent.line) : -1
      updateSearch(searchIntent.query, targetIdx >= 0 ? targetIdx : 0)
      lastIntentNonceRef.current = searchIntent.nonce
    })
    return () => cancelAnimationFrame(frame)
  }, [active, editor, searchIntent, updateSearch, useRegex])

  return (
    <div
      ref={containerRef}
      data-editor-scroll="true"
      className="relative flex-1 overflow-y-auto px-4 py-6 md:px-10 md:py-8"
      style={{
        background: themeStyle.background,
        ['--nova-editor-color' as string]: themeStyle.color,
        ['--nova-editor-accent' as string]: themeStyle.accent,
        ['--nova-editor-line-height' as string]: String(settings.lineHeight),
        ['--nova-editor-first-line-indent' as string]: settings.firstLineIndent && !nativeIndent ? '2em' : '0',
        ['--nova-editor-dialogue-highlight' as string]: settings.dialogueHighlightColor || themeStyle.dialogueHighlight,
        overscrollBehaviorY: 'contain',
      }}
    >
      {searchOpen && (
        <div className="sticky top-0 z-20 ml-auto mb-3 flex w-[360px] flex-col gap-1 rounded-lg border border-[var(--nova-border)] bg-[var(--nova-menu-bg)] p-1 shadow-xl backdrop-blur">
          <div className="flex items-center gap-1">
            <Search className="ml-2 h-3.5 w-3.5 text-[var(--nova-text-muted)]" />
            <input
              ref={inputRef} value={query} onChange={(e) => updateSearch(e.target.value, 0)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') { e.preventDefault(); if (matches.length) syncDecorations(query, matches, index + (e.shiftKey ? -1 : 1), true) }
                if (e.key === 'Escape') { e.preventDefault(); closeSearch() }
              }}
              placeholder={t('editor.searchPlaceholder')}
              className="min-w-0 flex-1 bg-transparent px-1 py-1 text-xs text-[var(--nova-text)] outline-none placeholder:text-[var(--nova-text-faint)]"
            />
            <span className="w-14 text-center text-[11px] text-[var(--nova-text-muted)]">{matches.length > 0 ? `${index + 1}/${matches.length}` : '0/0'}</span>
            <TooltipIconButton label={t('editor.toggleReplace')} size="icon-xs" className={replaceOpen ? activeBtnCls : iconBtnCls} onClick={() => setReplaceOpen((v) => !v)}><Replace className="h-3.5 w-3.5" /></TooltipIconButton>
            <TooltipIconButton label={t('editor.toggleRegex')} size="icon-xs" className={useRegex ? activeBtnCls : iconBtnCls} onClick={() => {
              const nextRegex = !useRegex
              setUseRegex(nextRegex)
              updateSearch(query, 0, nextRegex)
            }}><Regex className="h-3.5 w-3.5" /></TooltipIconButton>
            <TooltipIconButton label={t('editor.searchPrev')} size="icon-xs" className={iconBtnCls} onClick={() => { if (matches.length) syncDecorations(query, matches, index - 1, true) }} disabled={matches.length === 0}><ChevronUp className="h-3.5 w-3.5" /></TooltipIconButton>
            <TooltipIconButton label={t('editor.searchNext')} size="icon-xs" className={iconBtnCls} onClick={() => { if (matches.length) syncDecorations(query, matches, index + 1, true) }} disabled={matches.length === 0}><ChevronDown className="h-3.5 w-3.5" /></TooltipIconButton>
            <TooltipIconButton label={t('editor.closeSearch')} size="icon-xs" className={iconBtnCls} onClick={closeSearch}><X className="h-3.5 w-3.5" /></TooltipIconButton>
          </div>
          {replaceOpen && (
            <div className="flex items-center gap-1 border-t border-[var(--nova-border)] pt-1">
              <Replace className="ml-2 h-3.5 w-3.5 text-[var(--nova-text-muted)]" />
              <input
                value={replaceText} onChange={(e) => setReplaceText(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' && editor && replaceCurrentSearchMatch(editor, query, replaceText, useRegex, index)) {
                    e.preventDefault(); syncDecorations(query, findSearchMatches(editor, query, useRegex), index, true)
                  }
                }}
                placeholder={t('editor.replacePlaceholder')}
                className="min-w-0 flex-1 bg-transparent px-1 py-1 text-xs text-[var(--nova-text)] outline-none placeholder:text-[var(--nova-text-faint)]"
              />
              <button type="button" disabled={matches.length === 0} className="rounded px-2 py-1 text-[11px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-40" onClick={() => {
                if (editor && replaceCurrentSearchMatch(editor, query, replaceText, useRegex, index)) syncDecorations(query, findSearchMatches(editor, query, useRegex), index, true)
              }}>{t('editor.replace')}</button>
              <button type="button" disabled={matches.length === 0} className="rounded px-2 py-1 text-[11px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-40" onClick={() => {
                if (!editor) return
                const count = replaceAllSearchMatches(editor, query, replaceText, useRegex)
                if (count > 0) { syncDecorations(query, [], 0, false); toast.success(t('editor.replaceAllDone', { count })) }
              }}>{t('editor.replaceAll')}</button>
            </div>
          )}
        </div>
      )}
      {startOfChapter}
      <EditorContent editor={editor} className={`editor-content editor-theme-${settings.theme}`} />
      {endOfChapter}
      {reviewAnnotations}
      {loreLensOverlay}
      {inlineEditOverlay}
      {editor && showSelectionToolbar && (
        <SelectionToolbar editor={editor} mode={selectionToolbarMode} leadingAction={selectionLeadingAction} onAction={onSelectionAction} secondaryAction={selectionSecondaryAction} />
      )}
    </div>
  )
}

/** Floating selection toolbar anchored near the active selection head while the editor is focused. */
export function SelectionToolbar({ editor, mode = 'quote', leadingAction, onAction, secondaryAction }: {
  editor: Editor; mode?: 'quote' | 'comment'; leadingAction?: SelectionToolbarExtraAction | null; onAction?: () => void; secondaryAction?: SelectionToolbarExtraAction | null
}) {
  const { t } = useTranslation()
  const [coords, setCoords] = useState<{ top: number; left: number } | null>(null)
  const toolbarRef = useRef<HTMLDivElement>(null)

  const computeCoords = useCallback(() => {
    const { from, to, head } = editor.state.selection
    if (!editor.isFocused || from === to) { setCoords(null); return }
    try {
      const headCoords = editor.view.coordsAtPos(head)
      const container = editor.view.dom.closest('.relative') as HTMLElement | null
      if (!container) { setCoords(null); return }
      const rect = container.getBoundingClientRect(), scrollTop = container.scrollTop
      const w = toolbarRef.current?.offsetWidth ?? 100, h = toolbarRef.current?.offsetHeight ?? 32
      let top = headCoords.bottom - rect.top + scrollTop + 4
      const left = Math.max(4, Math.min(rect.width - w - 8, headCoords.left - rect.left))
      if (top + h > scrollTop + rect.height) top = headCoords.top - rect.top + scrollTop - h - 4
      const next = { top: Math.max(scrollTop, top), left }
      setCoords((cur) => (cur && cur.top === next.top && cur.left === next.left ? cur : next))
    } catch { setCoords(null) }
  }, [editor])

  useEffect(() => {
    computeCoords()
    const events = ['focus', 'blur', 'selectionUpdate', 'update'] as const
    events.forEach((ev) => editor.on(ev, computeCoords))
    return () => { events.forEach((ev) => editor.off(ev, computeCoords)) }
  }, [computeCoords, editor])

  // Re-clamp once the newly mounted toolbar measures its real width so right-edge selections never clip.
  useLayoutEffect(() => {
    if (coords && toolbarRef.current) computeCoords()
  }, [Boolean(coords), computeCoords, leadingAction, onAction, secondaryAction])

  if (!coords || (!leadingAction && !onAction && !secondaryAction)) return null
  const btnCls = 'flex items-center gap-1 rounded px-1.5 py-0.5 text-xs hover:bg-[var(--nova-menu-item-hover-bg)]'
  return (
    <div ref={toolbarRef} className="absolute z-30 flex items-center gap-1 rounded-md border border-[var(--nova-border)] bg-[var(--nova-menu-bg)] px-1.5 py-1 shadow-xl backdrop-blur" style={{ top: coords.top, left: coords.left }} onPointerDown={(e) => e.preventDefault()}>
      {leadingAction && <button type="button" className={`${btnCls} font-medium text-[var(--nova-text)]`} onClick={leadingAction.onClick}>{leadingAction.icon}<span>{leadingAction.label}</span></button>}
      {leadingAction && (onAction || secondaryAction) && <span aria-hidden="true" className="h-3.5 w-px bg-[var(--nova-border-soft)]" />}
      {onAction && (
        <button type="button" className={`${btnCls} text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]`} onClick={onAction}>
          {mode === 'comment' ? <MessageCirclePlus className="h-3.5 w-3.5" /> : <Quote className="h-3.5 w-3.5" />}
          <span>{t(mode === 'comment' ? 'editor.review.addComment' : 'editor.quoteSelection')}</span>
        </button>
      )}
      {onAction && secondaryAction && <span aria-hidden="true" className="h-3.5 w-px bg-[var(--nova-border-soft)]" />}
      {secondaryAction && <button type="button" className={`${btnCls} text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]`} onClick={secondaryAction.onClick}>{secondaryAction.icon}<span>{secondaryAction.label}</span></button>}
    </div>
  )
}
