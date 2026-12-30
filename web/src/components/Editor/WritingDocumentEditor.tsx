import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { BookPlus, Sparkles } from 'lucide-react'
import type { Node as ProseMirrorNode } from '@tiptap/pm/model'
import { useEditor } from '@tiptap/react'
import StarterKit from '@tiptap/starter-kit'
import Placeholder from '@tiptap/extension-placeholder'
import { CharacterCount } from '@tiptap/extension-character-count'
import { TableKit } from '@tiptap/extension-table'
import { Markdown } from '@tiptap/markdown'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { useToolNavigation } from '@/components/Chat/tool-navigation'
import type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'
import type { DocumentReviewComment } from '@/features/document-review/types'
import { sameDocumentReviewTarget } from '@/features/document-review/types'
import { ProjectTextEditor, type ProjectTextEditorHandle } from '@/features/files/ProjectSourceEditor'
import { persistProjectFileEditorPreferences, readProjectFileEditorPreferences } from '@/features/files/preferences'
import { useIsMobile } from '@/hooks/useIsMobile'
import { NextChapterHint } from '@/features/writing/NextChapterHint'
import { PreviousChapterHint } from '@/features/writing/PreviousChapterHint'
import { useContinuousChapterScroll } from '@/features/writing/use-continuous-chapter-scroll'
import { canQuickCreateLoreName, createLoreEntityMatcher, type LoreEntityMatcher } from '@/features/lore/lore-entity-matcher'
import { EDITOR_SETTINGS_STORAGE_KEY, EDITOR_SETTINGS_UPDATED_EVENT, notifyEditorSettingsUpdated, useProjectLoreItems } from '@/features/lore/lore-lens-preferences'
import { LoreLensOverlay } from '@/features/lore/LoreLensOverlay'
import { QuickCreateLoreDialog } from '@/features/lore/QuickCreateLoreDialog'
import type { ChapterIllustration, ChapterSummary, LoreItem, TextSelection as QuoteSelection } from '@/lib/api'
import { projectFileAssetURL, readProjectFile, type ProjectFileDocument } from '@/lib/api-client/project-files'
import { isEditableTarget } from '@/lib/keyboard'
import {
  createDocumentReviewExtension, DocumentReviewAnnotations, sameReviewPortalTargets,
  type DocumentReviewAnnotationsHandle, type DocumentReviewDecorationState, type DocumentReviewPortalTarget,
} from './DocumentReviewAnnotations'
import type { DocumentReviewSnapshot } from './documentReviewAnchors'
import { createDialogueHighlightExtension, createLoreLensExtension, createSearchHighlightExtension, loreLensPluginKey, searchPluginKey, type SearchState } from './editorDecorations'
import {
  countTextCharacters, createIndentedHardBreakExtension, createWorkspaceImageExtension, getLineNumber, hasNativeIndent,
  insertPastedWorkspaceMarkdownImage, isMarkdownFile, isTxtFile, ParsedMarkdownDocumentCache, placeEditorCaretAtClick,
  readEditorText, replaceEditorDocument, replaceEditorDocumentWithFreshState, resetEditorStateHistory,
} from './editorDocument'
import { EditorPersistenceNotices, EditorToolbar, loadEditorSettings, THEME_STYLES, type EditorSettings, type ReadingTypographySettings, type WritingEditorMode } from './EditorSettingsPanel'
import { EditorSurface } from './EditorSurface'
import { InlineEditPopover } from './inline-edit/InlineEditPopover'
import { createInlineEditDecorationExtension, useTipTapInlineEdit } from './inline-edit/applyInlineEditToEditor'
import { useEditorDraftPersistence, type EditorDraftAdapter, type EditorFlushHandler } from './useEditorDraftPersistence'

export type { EditorFlushHandler } from './useEditorDraftPersistence'
export type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'

export interface WritingDocumentEditorProps {
  active?: boolean; projectId: string; fileName: string | null; content: string; revision?: string
  onSave: (fileName: string, content: string, baseRevision: string) => Promise<boolean | { revision?: string }>
  onQuoteSelection?: (sel: QuoteSelection) => void; saveSignal?: number; autoSaveEnabled?: boolean; autoSaveDelayMs?: number
  chapterSummary?: ChapterSummary; searchIntent?: { query: string; line: number; nonce: number } | null
  onGenerateIllustration?: (chapterPath: string) => void; onRevealChapter?: (chapterPath: string) => void
  generateIllustrationDisabled?: boolean; illustrationInsertSignal?: { illustration: ChapterIllustration; nonce: number } | null
  onExternalConflict?: (conflict: { fileName: string; localContent: string; externalContent: string }) => void
  onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
  documentReview?: DocumentReviewController; documentReviewNavigationIntent?: DocumentReviewNavigationIntent | null
  readingTypography?: ReadingTypographySettings; onOpenOutline?: () => void
  loreItems?: readonly LoreItem[]; onPinLoreToReference?: (itemId: string) => void
  /** Next chapter in manuscript reading order, when one exists. */
  nextChapter?: { path: string; title: string } | null
  /** Opens the next chapter through workspace navigation; false leaves this editor in place. */
  onOpenNextChapter?: (path: string) => Promise<boolean>
  /** Previous chapter in manuscript reading order, when one exists. */
  previousChapter?: { path: string; title: string } | null
  /** Opens the previous chapter through workspace navigation; false leaves this editor in place. */
  onOpenPreviousChapter?: (path: string) => Promise<boolean>
  /** One-shot request to reset this editor to a chapter edge after entering a chapter. */
  scrollToEdgeRequest?: { nonce: number; edge: 'top' | 'bottom' } | null
}

const EMPTY_REVIEW_COMMENTS: DocumentReviewComment[] = []

/** Writing-specific TipTap editor for Markdown manuscripts with source mode, review, Lore Lens, and inline AI edit. */
export function WritingDocumentEditor({
  active = true, projectId, fileName, content, revision = '', onSave, onQuoteSelection, saveSignal = 0,
  autoSaveEnabled = true, autoSaveDelayMs, chapterSummary, searchIntent, onGenerateIllustration, onRevealChapter,
  generateIllustrationDisabled = false, illustrationInsertSignal, onExternalConflict, onFlushHandlerChange,
  documentReview, documentReviewNavigationIntent, readingTypography, onOpenOutline, loreItems: providedLoreItems, onPinLoreToReference,
  nextChapter = null, onOpenNextChapter, previousChapter = null, onOpenPreviousChapter, scrollToEdgeRequest = null,
}: WritingDocumentEditorProps) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const navigation = useToolNavigation()
  const loreItems = useProjectLoreItems(projectId, providedLoreItems)
  const [editorMode, setEditorMode] = useState<WritingEditorMode>('document')
  const [sourceWordWrap, setSourceWordWrap] = useState(() => readProjectFileEditorPreferences().wordWrap)
  const [settingsOpen, setSettingsOpen] = useState(false)
  const [settings, setSettings] = useState<EditorSettings>(loadEditorSettings)
  const [nativeIndent, setNativeIndent] = useState(false)
  const [hasSelection, setHasSelection] = useState(false)
  const [selectedText, setSelectedText] = useState('')
  const [quickCreateLoreName, setQuickCreateLoreName] = useState<string | null>(null)
  const [searchOpen, setSearchOpen] = useState(false)
  const [reviewPortalTargets, setReviewPortalTargets] = useState<DocumentReviewPortalTarget[]>([])

  const sourceEditorRef = useRef<ProjectTextEditorHandle>(null)
  const sourceListenersRef = useRef(new Set<() => void>())
  const editorModeRef = useRef(editorMode)
  const draftContentRef = useRef(content)
  const draftDocRef = useRef<ProseMirrorNode | null>(null)
  const draftDirtyFromDocRef = useRef(false)
  const lastNoncesRef = useRef<{ illustration: number | null; sourceSearch: number | null; reviewNav: number | null }>({ illustration: null, sourceSearch: null, reviewNav: null })
  const lastScrollToTopNonceRef = useRef<number | null>(null)
  const searchStateRef = useRef<SearchState>({ query: '', index: 0, useRegex: false })
  const editorContainerRef = useRef<HTMLDivElement>(null)
  const reviewAnnotationsRef = useRef<DocumentReviewAnnotationsHandle>(null)
  const reviewDecoRef = useRef<DocumentReviewDecorationState>({ enabled: false, decorations: [] })
  const parsedCacheRef = useRef<ParsedMarkdownDocumentCache | null>(null)
  if (!parsedCacheRef.current) parsedCacheRef.current = new ParsedMarkdownDocumentCache()
  const initialDocRef = useRef({ projectId, fileName, content })
  const activeFileRef = useRef(fileName)
  activeFileRef.current = fileName
  editorModeRef.current = editorMode

  const loreMatcher = useMemo(() => createLoreEntityMatcher(loreItems, { enabled: settings.loreLensEnabled, matchKeywords: settings.loreLensMatchKeywords }), [loreItems, settings.loreLensEnabled, settings.loreLensMatchKeywords])
  const loreMatcherRef = useRef<LoreEntityMatcher | null>(loreMatcher)
  loreMatcherRef.current = loreMatcher
  const loreMatcherSig = loreMatcher?.signature ?? ''

  const updatePortalTargets = useCallback((targets: DocumentReviewPortalTarget[]) => {
    setReviewPortalTargets((cur) => sameReviewPortalTargets(cur, targets) ? cur : targets)
  }, [])
  const extensions = useMemo(() => [
    StarterKit.configure({ hardBreak: false }),
    createIndentedHardBreakExtension(),
    createSearchHighlightExtension(searchStateRef),
    createDialogueHighlightExtension(),
    createLoreLensExtension(loreMatcherRef),
    createInlineEditDecorationExtension(),
    createWorkspaceImageExtension((p) => projectFileAssetURL(projectId, p)),
    createDocumentReviewExtension(reviewDecoRef, updatePortalTargets),
    TableKit.configure({ table: { resizable: false } }),
    Markdown.configure({ markedOptions: { gfm: true, breaks: true } }),
    CharacterCount.configure({ textCounter: countTextCharacters }),
    Placeholder.configure({ placeholder: t('editor.placeholder') }),
  ], [projectId, t, updatePortalTargets])

  const editor = useEditor({
    extensions,
    content,
    contentType: 'markdown',
    editorProps: {
      handlePaste: (view, event) => isMarkdownFile(activeFileRef.current) && insertPastedWorkspaceMarkdownImage(view, event),
      handleClick: (view, pos, event) => { placeEditorCaretAtClick(view, pos, event); return false },
    },
    onCreate: ({ editor: created }) => {
      if (!draftDirtyFromDocRef.current) draftDocRef.current = created.state.doc
      const init = initialDocRef.current
      if (init.fileName && isMarkdownFile(init.fileName)) parsedCacheRef.current?.set(`${init.projectId}\u0000${init.fileName}`, init.content, created.getJSON())
    },
  })

  // Serialize ProseMirror to Markdown lazily on save, conflict check, or mode switch rather than every keystroke.
  const readCurrentDraftText = useCallback(() => {
    if (editorModeRef.current === 'source') return sourceEditorRef.current?.getValue() ?? draftContentRef.current
    if (!editor || editor.isDestroyed) return draftContentRef.current
    if (draftDirtyFromDocRef.current || (draftDocRef.current !== null && draftDocRef.current !== editor.state.doc)) {
      draftContentRef.current = readEditorText(editor, activeFileRef.current)
      draftDocRef.current = editor.state.doc
      draftDirtyFromDocRef.current = false
    }
    return draftContentRef.current
  }, [editor])

  const draftAdapter = useMemo<EditorDraftAdapter | null>(() => editor ? ({
    isAvailable: () => !editor.isDestroyed,
    readText: readCurrentDraftText,
    subscribe: (onUpdate) => {
      const onDocUpdate = () => {
        if (editorModeRef.current === 'document') {
          draftDirtyFromDocRef.current = true
          onUpdate()
        }
      }
      editor.on('update', onDocUpdate); sourceListenersRef.current.add(onUpdate)
      return () => { editor.off('update', onDocUpdate); sourceListenersRef.current.delete(onUpdate) }
    },
  }) : null, [editor, readCurrentDraftText])

  const [contentSyncNonce, setContentSyncNonce] = useState(0)
  const applyRichContent = useCallback((nextFile: string | null, nextContent: string, opts: { resetHistory: boolean; preserveSelection: boolean }) => {
    if (!editor || editor.isDestroyed) return
    const md = editor.markdown
    const freshReplace = Boolean(opts.resetHistory && !opts.preserveSelection && isMarkdownFile(nextFile) && md)
    if (freshReplace && md) {
      const key = `${projectId}\u0000${nextFile}`
      let parsed = parsedCacheRef.current?.get(key, nextContent)
      if (!parsed) { parsed = md.parse(nextContent); parsedCacheRef.current?.set(key, nextContent, parsed) }
      replaceEditorDocumentWithFreshState(editor, editor.schema.nodeFromJSON(parsed))
    } else if (isTxtFile(nextFile)) {
      replaceEditorDocument(editor, nextContent.split('\n').map((l) => `<p>${l || '<br>'}</p>`).join(''), { contentType: 'html', preserveSelection: opts.preserveSelection })
    } else {
      replaceEditorDocument(editor, nextContent, { contentType: 'markdown', preserveSelection: opts.preserveSelection })
    }
    if (opts.resetHistory && !freshReplace) resetEditorStateHistory(editor)
    draftDocRef.current = editor.state.doc
    draftDirtyFromDocRef.current = false
    setNativeIndent(hasNativeIndent(nextContent))
    const { from, to, empty } = editor.state.selection
    setHasSelection(!empty && editor.state.doc.textBetween(from, to, '\n').trim().length > 0)
    setContentSyncNonce((n) => n + 1)
    if (searchStateRef.current.query) {
      searchStateRef.current = { ...searchStateRef.current, matches: undefined }
      editor.view.dispatch(editor.state.tr.setMeta(searchPluginKey, 'rescan').setMeta('addToHistory', false))
      if (searchStateRef.current.matches) searchStateRef.current.onMatchesUpdated?.(searchStateRef.current.matches)
    }
  }, [editor, projectId])

  const inlineEditEnabled = active && editorMode === 'document' && Boolean(projectId && fileName)
  const inlineEdit = useTipTapInlineEdit({ editor, containerRef: editorContainerRef, enabled: inlineEditEnabled, isMarkdown: !isTxtFile(fileName), resetKey: `${projectId}:${fileName ?? ''}:${editorMode}`, loreItems })
  const cancelInlineEditRef = useRef(inlineEdit.cancelSilently)
  cancelInlineEditRef.current = inlineEdit.cancelSilently

  const nextChapterPath = nextChapter?.path ?? null
  const handleOpenNextChapter = useCallback(async (): Promise<boolean> => {
    if (!nextChapterPath || !onOpenNextChapter) return false
    return onOpenNextChapter(nextChapterPath)
  }, [nextChapterPath, onOpenNextChapter])
  const previousChapterPath = previousChapter?.path ?? null
  const handleOpenPreviousChapter = useCallback(async (): Promise<boolean> => {
    if (!previousChapterPath || !onOpenPreviousChapter) return false
    return onOpenPreviousChapter(previousChapterPath)
  }, [previousChapterPath, onOpenPreviousChapter])
  const {
    navigating: chapterNavigationPending,
    openNextChapter,
    openPreviousChapter,
  } = useContinuousChapterScroll({
    containerRef: editorContainerRef,
    mobileShell: isMobile,
    active,
    richTextMode: editorMode === 'document',
    hasNextChapter: Boolean(nextChapter && onOpenNextChapter),
    hasPreviousChapter: Boolean(previousChapter && onOpenPreviousChapter),
    hasTextSelection: hasSelection || selectedText.length > 0,
    hostileOverlayOpen: searchOpen || settingsOpen || inlineEdit.isOpen || quickCreateLoreName !== null,
    resetKey: `${projectId}:${fileName ?? ''}`,
    onOpenNextChapter: nextChapter && onOpenNextChapter ? handleOpenNextChapter : null,
    onOpenPreviousChapter: previousChapter && onOpenPreviousChapter ? handleOpenPreviousChapter : null,
  })

  const applyExternalContent = useCallback((nextFile: string | null, nextContent: string, opts: { resetHistory: boolean; preserveSelection: boolean }) => {
    if (nextContent !== readCurrentDraftText()) cancelInlineEditRef.current()
    draftContentRef.current = nextContent
    draftDirtyFromDocRef.current = false
    if (editorModeRef.current === 'source') sourceEditorRef.current?.replaceValue(nextContent)
    else applyRichContent(nextFile, nextContent, opts)
  }, [applyRichContent, readCurrentDraftText])

  const handleEditorModeChange = useCallback((nextMode: WritingEditorMode) => {
    if (nextMode === editorModeRef.current || !fileName) return
    if (nextMode === 'source') {
      readCurrentDraftText()
      setSettingsOpen(false); setSearchOpen(false); setHasSelection(false); setSelectedText('')
    } else {
      const source = sourceEditorRef.current?.getValue() ?? draftContentRef.current
      draftContentRef.current = source
      draftDirtyFromDocRef.current = false
      applyRichContent(fileName, source, { resetHistory: true, preserveSelection: false })
    }
    editorModeRef.current = nextMode; setEditorMode(nextMode)
  }, [applyRichContent, fileName, readCurrentDraftText])

  const toggleSourceWordWrap = useCallback(() => {
    setSourceWordWrap((cur) => { const next = !cur; persistProjectFileEditorPreferences({ wordWrap: next }); return next })
  }, [])

  const sourceDocument = useMemo<ProjectFileDocument | null>(() => (editorMode === 'source' && fileName ? ({
    project_id: projectId, path: fileName, content, revision, kind: 'text', mime_type: 'text/markdown',
    size: new TextEncoder().encode(content).byteLength, editable: true,
  }) : null), [content, editorMode, fileName, projectId, revision])

  const { saveStatus, externalConflict, externalConflictSaving, handleSave, flushCurrentDraft, loadExternalVersion, keepLocalVersion } = useEditorDraftPersistence({
    active, workspace: projectId, fileName, content, revision, editor: draftAdapter, editorContainerRef,
    onSave, saveSignal, autoSaveEnabled, autoSaveDelayMs, applyExternalContent, onExternalConflict, onFlushHandlerChange,
  })

  const prepareReviewSnapshot = useCallback(async (): Promise<DocumentReviewSnapshot> => {
    if (!editor || editor.isDestroyed || !fileName || !documentReview || !isMarkdownFile(fileName)) throw new Error('Document comments are unavailable')
    if (!(await flushCurrentDraft())) throw new Error('The current draft could not be saved')
    const doc = await readProjectFile(projectId, fileName)
    if (!doc.revision || doc.project_id !== projectId) throw new Error('The canonical document snapshot is unavailable')
    return { content: doc.content || '', revision: doc.revision }
  }, [documentReview, editor, fileName, flushCurrentDraft, projectId])

  useEffect(() => {
    if (!documentReviewNavigationIntent || lastNoncesRef.current.reviewNav === documentReviewNavigationIntent.nonce) return
    if (editorMode === 'source') { handleEditorModeChange('document'); return }
    if (reviewAnnotationsRef.current?.revealComment(documentReviewNavigationIntent.commentID)) lastNoncesRef.current.reviewNav = documentReviewNavigationIntent.nonce
  }, [documentReview?.comments, documentReviewNavigationIntent, editorMode, handleEditorModeChange])

  useEffect(() => {
    if (!editor) return
    const syncSelection = () => {
      const { from, to, empty } = editor.state.selection
      if (empty) {
        setHasSelection(false)
        setSelectedText('')
        return
      }
      const text = editor.state.doc.textBetween(from, to, '\n')
      const nonEmpty = text.trim().length > 0
      setHasSelection(nonEmpty)
      setSelectedText(nonEmpty && to - from <= 64 ? text : '')
    }
    syncSelection()
    editor.on('selectionUpdate', syncSelection)
    editor.on('update', syncSelection)
    return () => { editor.off('selectionUpdate', syncSelection); editor.off('update', syncSelection) }
  }, [editor])

  const handleSettingsChange = useCallback((next: EditorSettings) => {
    setSettings(next)
    try { localStorage.setItem(EDITOR_SETTINGS_STORAGE_KEY, JSON.stringify(next)) } catch { /* ignore */ }
    notifyEditorSettingsUpdated()
  }, [])

  useEffect(() => {
    const sync = () => { const latest = loadEditorSettings(); setSettings((cur) => JSON.stringify(cur) === JSON.stringify(latest) ? cur : latest) }
    window.addEventListener(EDITOR_SETTINGS_UPDATED_EVENT, sync)
    return () => window.removeEventListener(EDITOR_SETTINGS_UPDATED_EVENT, sync)
  }, [])

  const prevLoreSigRef = useRef(loreMatcherSig)
  useEffect(() => {
    if (!editor || editor.isDestroyed || prevLoreSigRef.current === loreMatcherSig) return
    prevLoreSigRef.current = loreMatcherSig
    if (!editor.view || typeof editor.state.tr?.setMeta !== 'function') return
    const tr = editor.state.tr.setMeta(loreLensPluginKey, { rebuild: true })
    if (tr && typeof tr.setMeta === 'function') tr.setMeta('addToHistory', false)
    editor.view.dispatch(tr ?? editor.state.tr)
  }, [editor, loreMatcherSig])

  useEffect(() => {
    if (editorMode !== 'source' || !searchIntent || lastNoncesRef.current.sourceSearch === searchIntent.nonce) return
    sourceEditorRef.current?.revealLine(searchIntent.line)
    lastNoncesRef.current.sourceSearch = searchIntent.nonce
  }, [editorMode, fileName, searchIntent])

  // Chapter entry resets only the requested editor to the requested edge; ordinary tab switches keep each tab's scroll.
  useEffect(() => {
    if (!active || !scrollToEdgeRequest) return
    if (lastScrollToTopNonceRef.current === scrollToEdgeRequest.nonce) return
    if (editorMode !== 'document' || !editor || editor.isDestroyed) return
    const container = editorContainerRef.current
    if (!container) return
    lastScrollToTopNonceRef.current = scrollToEdgeRequest.nonce
    const edge = scrollToEdgeRequest.edge
    const applyEdge = () => {
      container.scrollTop = edge === 'top' ? 0 : container.scrollHeight
    }
    applyEdge()
    let secondFrame: number | null = null
    const frame = requestAnimationFrame(() => {
      if (editor.isDestroyed) return
      if (editorContainerRef.current !== container) return
      applyEdge()
      secondFrame = requestAnimationFrame(() => {
        if (editor.isDestroyed) return
        if (editorContainerRef.current === container) applyEdge()
      })
    })
    return () => {
      cancelAnimationFrame(frame)
      if (secondFrame !== null) cancelAnimationFrame(secondFrame)
    }
  }, [active, editor, editorMode, fileName, scrollToEdgeRequest])

  useEffect(() => {
    if (!editor || !illustrationInsertSignal || lastNoncesRef.current.illustration === illustrationInsertSignal.nonce) return
    if (editorMode === 'source') { handleEditorModeChange('document'); return }
    lastNoncesRef.current.illustration = illustrationInsertSignal.nonce
    if (!fileName || isTxtFile(fileName) || !isMarkdownFile(fileName)) { toast.error(t('editor.illustrationMarkdownOnly')); return }
    const { illustration } = illustrationInsertSignal
    if (!illustration.image_path) { toast.error(t('editor.illustrationInsertFailed')); return }
    const ok = editor.chain().focus().insertContentAt(Math.max(1, editor.state.selection.from || 1), {
      type: 'image', attrs: { src: illustration.image_path, alt: illustration.alt_text || t('chat.illustration.previewAlt'), title: illustration.alt_text || undefined },
    }).run()
    if (!ok) toast.error(t('editor.illustrationInsertFailed'))
  }, [editor, editorMode, fileName, handleEditorModeChange, illustrationInsertSignal, t])

  const quoteCurrentSelection = useCallback(() => {
    if (!editor || !fileName || !onQuoteSelection) return
    const { from, to } = editor.state.selection
    const text = from === to ? '' : editor.state.doc.textBetween(from, to, '\n')
    if (text.trim()) onQuoteSelection({ fileName, startLine: getLineNumber(editor.state.doc, from), endLine: getLineNumber(editor.state.doc, to), content: text })
  }, [editor, fileName, onQuoteSelection])

  const commentCurrentSelection = useCallback(() => { reviewAnnotationsRef.current?.startSelectionComment() }, [])
  const documentCommentsAvailable = Boolean(documentReview && fileName && isMarkdownFile(fileName))
  const documentReviewTarget = useMemo(() => fileName ? { kind: 'workspace_file' as const, id: fileName } : null, [fileName])
  const targetReviewComments = useMemo(
    () => (documentReview && documentReviewTarget
      ? documentReview.comments.filter((c) => sameDocumentReviewTarget(c.target, documentReviewTarget))
      : EMPTY_REVIEW_COMMENTS),
    [documentReview?.comments, documentReviewTarget],
  )

  useEffect(() => {
    if (!active || editorMode !== 'document') return
    const handler = (e: KeyboardEvent) => {
      if (editorContainerRef.current?.closest('[hidden], [inert]')) return
      const inEditor = Boolean(editor && !editor.isDestroyed && e.target instanceof globalThis.Node && editor.view.dom.contains(e.target))
      if (isEditableTarget(e.target) && !inEditor) return
      const mod = e.metaKey || e.ctrlKey, key = e.key.toLowerCase()
      if (mod && key === 'f') { e.preventDefault(); setSearchOpen(true); return }
      if (e.isComposing) return
      if (mod && !e.shiftKey && !e.altKey && key === 'j' && inlineEditEnabled) { e.preventDefault(); inlineEdit.openFromCurrentSelection(); return }
      if (mod && e.shiftKey && key === 'l') { e.preventDefault(); if (documentCommentsAvailable) commentCurrentSelection(); else quoteCurrentSelection() }
    }
    document.addEventListener('keydown', handler)
    return () => document.removeEventListener('keydown', handler)
  }, [active, commentCurrentSelection, documentCommentsAvailable, editor, editorMode, inlineEdit.openFromCurrentSelection, inlineEditEnabled, quoteCurrentSelection])

  const selectionLeadingAction = useMemo(() => inlineEditEnabled ? ({
    label: t('editor.inlineEdit.action'), icon: <Sparkles className="h-3.5 w-3.5 text-amber-500 dark:text-amber-400" />, onClick: () => { inlineEdit.openFromCurrentSelection() },
  }) : null, [inlineEdit.openFromCurrentSelection, inlineEditEnabled, t])
  const quickCreateCandidate = projectId && selectedText && canQuickCreateLoreName(selectedText, loreItems) ? selectedText.trim() : ''
  const selectionSecondaryAction = useMemo(() => quickCreateCandidate ? ({
    label: t('editor.saveAsLore'), icon: <BookPlus className="h-3.5 w-3.5" />, onClick: () => setQuickCreateLoreName(quickCreateCandidate),
  }) : null, [quickCreateCandidate, t])
  const openLoreItem = useMemo(() => (navigation ? (id: string) => navigation.open({ kind: 'lore_item', id }) : undefined), [navigation])

  if (!fileName) return <div className="flex flex-1 items-center justify-center text-sm text-gray-400">{t('editor.noFile')}</div>

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <EditorToolbar
        fileName={fileName} displayTitle={chapterSummary?.display_title} chapterPath={chapterSummary?.path}
        statsEditor={editorMode === 'document' && chapterSummary ? editor : undefined}
        contentSyncNonce={contentSyncNonce}
        initialChapterWords={editorMode === 'document' && chapterSummary ? chapterSummary.words : undefined}
        saveStatus={saveStatus} onSave={handleSave} editorMode={editorMode} onEditorModeChange={handleEditorModeChange}
        sourceWordWrap={sourceWordWrap} onSourceWordWrapToggle={toggleSourceWordWrap} settingsOpen={settingsOpen}
        onSettingsOpenChange={setSettingsOpen} settings={settings} onSettingsChange={handleSettingsChange}
        readingTypography={readingTypography} onOpenOutline={onOpenOutline} onGenerateIllustration={onGenerateIllustration}
        onRevealChapter={onRevealChapter} generateIllustrationDisabled={generateIllustrationDisabled}
      />
      <EditorPersistenceNotices workspace={projectId} fileName={fileName} revision={revision} externalConflict={externalConflict} externalConflictSaving={externalConflictSaving} onKeepLocal={keepLocalVersion} onLoadExternal={loadExternalVersion} />

      {editorMode === 'source' && sourceDocument ? (
        <div ref={editorContainerRef} className="min-h-0 flex-1 overflow-hidden bg-[var(--nova-bg)]">
          <ProjectTextEditor
            ref={sourceEditorRef} projectId={projectId} document={sourceDocument} value={draftContentRef.current}
            wordWrap={sourceWordWrap} onWordWrapToggle={toggleSourceWordWrap} syncExternalValue={false}
            onChange={(next) => { draftContentRef.current = next; sourceListenersRef.current.forEach((fn) => fn()) }}
            onSave={() => void handleSave()}
            onQuoteSelection={!documentReview && onQuoteSelection ? (sel) => onQuoteSelection({ fileName, ...sel }) : undefined}
          />
        </div>
      ) : (
        <EditorSurface
          containerRef={editorContainerRef} editor={editor} settings={settings} themeStyle={THEME_STYLES[settings.theme]}
          nativeIndent={nativeIndent} searchOpen={searchOpen} onSearchOpenChange={setSearchOpen} searchStateRef={searchStateRef}
          searchIntent={searchIntent} active={active}
          showSelectionToolbar={!inlineEdit.isOpen && hasSelection && (Boolean(selectionLeadingAction) || documentCommentsAvailable || Boolean(onQuoteSelection) || Boolean(selectionSecondaryAction))}
          selectionToolbarMode={documentCommentsAvailable ? 'comment' : 'quote'}
          selectionLeadingAction={selectionLeadingAction}
          onSelectionAction={documentCommentsAvailable ? commentCurrentSelection : (onQuoteSelection ? quoteCurrentSelection : undefined)}
          selectionSecondaryAction={selectionSecondaryAction}
          startOfChapter={active && isMobile && editorMode === 'document' && previousChapter && onOpenPreviousChapter ? (
            <PreviousChapterHint
              previousChapterTitle={previousChapter.title}
              onOpenPreviousChapter={() => { void openPreviousChapter() }}
              navigating={chapterNavigationPending}
            />
          ) : null}
          endOfChapter={active && isMobile && editorMode === 'document' && nextChapter && onOpenNextChapter ? (
            <NextChapterHint
              nextChapterTitle={nextChapter.title}
              onOpenNextChapter={() => { void openNextChapter() }}
              navigating={chapterNavigationPending}
            />
          ) : null}
          inlineEditOverlay={inlineEdit.session && projectId ? (
            <InlineEditPopover
              projectId={projectId} mode="writing" {...inlineEdit.session} containerRef={editorContainerRef}
              onApply={inlineEdit.apply} onClose={inlineEdit.close}
              onHandOffToChat={onQuoteSelection && fileName && inlineEdit.session.selection.trim() ? () => {
                if (!editor || editor.isDestroyed || !inlineEdit.session) return
                const { from, to } = inlineEdit.session.range
                onQuoteSelection({ fileName, startLine: getLineNumber(editor.state.doc, from), endLine: getLineNumber(editor.state.doc, to), content: inlineEdit.session.selection })
              } : undefined}
            />
          ) : null}
          loreLensOverlay={settings.loreLensEnabled && loreItems.length > 0 ? (
            <LoreLensOverlay containerRef={editorContainerRef} projectId={projectId} items={loreItems} enabled={active && settings.loreLensEnabled && editorMode === 'document'} editable onOpenItem={openLoreItem} onPinToReference={onPinLoreToReference} />
          ) : null}
          reviewAnnotations={editor && fileName && documentReview && documentReviewTarget && documentCommentsAvailable ? (
            <DocumentReviewAnnotations
              ref={reviewAnnotationsRef} active={active} editor={editor} target={documentReviewTarget} resourceLabel={fileName}
              containerRef={editorContainerRef} comments={targetReviewComments}
              decorationStateRef={reviewDecoRef} portalTargets={reviewPortalTargets} onPrepareSnapshot={prepareReviewSnapshot}
              onCreate={documentReview.onCreate} onUpdate={documentReview.onUpdate} onDelete={documentReview.onDelete}
            />
          ) : null}
        />
      )}
      {quickCreateLoreName !== null && (
        <QuickCreateLoreDialog open projectId={projectId} initialName={quickCreateLoreName} items={loreItems} onOpenChange={(open) => { if (!open) setQuickCreateLoreName(null) }} />
      )}
    </div>
  )
}
