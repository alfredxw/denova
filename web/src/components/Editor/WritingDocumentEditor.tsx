import { useEffect, useCallback, useMemo, useRef, useState } from 'react'
import { BookPlus, Sparkles } from 'lucide-react'
import { useEditor } from '@tiptap/react'
import StarterKit from '@tiptap/starter-kit'
import Placeholder from '@tiptap/extension-placeholder'
import { CharacterCount } from '@tiptap/extension-character-count'
import { TableKit } from '@tiptap/extension-table'
import { Markdown } from '@tiptap/markdown'
import { toast } from '@/lib/toast'
import { useTranslation } from 'react-i18next'

import { useToolNavigation } from '@/components/Chat/tool-navigation'
import {
  canQuickCreateLoreName,
  createLoreEntityMatcher,
  type LoreEntityMatcher,
} from '@/features/lore/lore-entity-matcher'
import {
  EDITOR_SETTINGS_STORAGE_KEY,
  EDITOR_SETTINGS_UPDATED_EVENT,
  notifyEditorSettingsUpdated,
  useProjectLoreItems,
} from '@/features/lore/lore-lens-preferences'
import { LoreLensOverlay } from '@/features/lore/LoreLensOverlay'
import { QuickCreateLoreDialog } from '@/features/lore/QuickCreateLoreDialog'
import type { ChapterIllustration, LoreItem, TextSelection as QuoteSelection } from '@/lib/api'
import type { ChapterSummary } from '@/lib/api'
import { isEditableTarget } from '@/lib/keyboard'
import { THEME_STYLES, loadEditorSettings } from './EditorSettingsPanel'
import type { EditorSettings, ReadingTypographySettings } from './EditorSettingsPanel'
import { EditorSurface } from './EditorSurface'
import { EditorToolbar } from './EditorToolbar'
import type { WritingEditorMode } from './EditorToolbar'
import {
  ParsedMarkdownDocumentCache,
  countTextCharacters,
  createIndentedHardBreakExtension,
  createWorkspaceImageExtension,
  getLineNumber,
  hasNativeIndent,
  isMarkdownFile,
  isTxtFile,
  insertPastedWorkspaceMarkdownImage,
  placeEditorCaretAtClick,
  replaceEditorDocument,
  replaceEditorDocumentWithFreshState,
  readEditorText,
  resetEditorStateHistory,
  updateCharacterStats,
} from './editorDocument'
import {
  clampIndex,
  createDialogueHighlightExtension,
  createLoreLensExtension,
  createSearchHighlightExtension,
  findSearchMatches,
  loreLensPluginKey,
  replaceAllSearchMatches,
  replaceCurrentSearchMatch,
  searchPluginKey,
  selectSearchMatch,
} from './editorDecorations'
import type { SearchMatch, SearchState } from './editorDecorations'
import { useEditorDraftPersistence, type EditorDraftAdapter, type EditorFlushHandler } from './useEditorDraftPersistence'
import { projectFileAssetURL, readProjectFile, type ProjectFileDocument } from '@/lib/api-client/project-files'
import { sameDocumentReviewTarget } from '@/features/document-review/types'
import type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'
import { DocumentReviewAnnotations, type DocumentReviewAnnotationsHandle } from './DocumentReviewAnnotations'
import type { DocumentReviewSnapshot } from './documentReviewAnchors'
import { createDocumentReviewExtension, type DocumentReviewDecorationState, type DocumentReviewPortalTarget } from './documentReviewDecorations'
import { EditorPersistenceNotices } from './EditorPersistenceNotices'
import { createInlineEditDecorationExtension } from './inline-edit/editorInlineEditDecorations'
import { InlineEditPopover } from './inline-edit/InlineEditPopover'
import { useTipTapInlineEdit } from './inline-edit/useTipTapInlineEdit'
import { ProjectTextEditor, type ProjectTextEditorHandle } from '@/features/files/ProjectSourceEditor'
import { persistProjectFileEditorPreferences, readProjectFileEditorPreferences } from '@/features/files/preferences'
import { useIsMobile } from '@/hooks/useIsMobile'
import { NextChapterHint } from '@/features/writing/NextChapterHint'
import { PreviousChapterHint } from '@/features/writing/PreviousChapterHint'
import { useContinuousChapterScroll } from '@/features/writing/use-continuous-chapter-scroll'

export type { EditorFlushHandler } from './useEditorDraftPersistence'
export type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'

export interface WritingDocumentEditorProps {
  /** Hidden tabs retain editing state without claiming global commands or navigation guards. */
  active?: boolean
  /** Stable resource identity used for reads, assets, review snapshots, and caches. */
  projectId: string
  fileName: string | null
  content: string
  revision?: string
  onSave: (fileName: string, content: string, baseRevision: string) => Promise<boolean | { revision?: string }>
  onQuoteSelection?: (sel: QuoteSelection) => void
  saveSignal?: number
  autoSaveEnabled?: boolean
  autoSaveDelayMs?: number
  chapterSummary?: ChapterSummary
  searchIntent?: EditorSearchIntent | null
  onGenerateIllustration?: (chapterPath: string) => void
  onRevealChapter?: (chapterPath: string) => void
  generateIllustrationDisabled?: boolean
  illustrationInsertSignal?: { illustration: ChapterIllustration; nonce: number } | null
  onExternalConflict?: (conflict: { fileName: string; localContent: string; externalContent: string }) => void
  /** Registers the navigation guard used by tabs, previews, and workspace switches. */
  onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
  documentReview?: DocumentReviewController
  documentReviewNavigationIntent?: DocumentReviewNavigationIntent | null
  readingTypography?: ReadingTypographySettings
  /** Opens a collapsed writing outline without coupling the editor to a layout implementation. */
  onOpenOutline?: () => void
  /** Optional pre-loaded Lore items; falls back to the shared project Lore cache when omitted. */
  loreItems?: readonly LoreItem[]
  /** Pins a Lore entity preview into the side-by-side reference pane. */
  onPinLoreToReference?: (itemId: string) => void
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

interface EditorSearchIntent {
  query: string
  line: number
  nonce: number
}

/** Writing-specific TipTap editor for Markdown manuscripts. */
export function WritingDocumentEditor({
  active = true,
  projectId,
  fileName,
  content,
  revision = '',
  onSave,
  onQuoteSelection,
  saveSignal = 0,
  autoSaveEnabled = true,
  autoSaveDelayMs,
  chapterSummary,
  searchIntent,
  onGenerateIllustration,
  onRevealChapter,
  generateIllustrationDisabled = false,
  illustrationInsertSignal,
  onExternalConflict,
  onFlushHandlerChange,
  documentReview,
  documentReviewNavigationIntent,
  readingTypography,
  onOpenOutline,
  loreItems: providedLoreItems,
  onPinLoreToReference,
  nextChapter = null,
  onOpenNextChapter,
  previousChapter = null,
  onOpenPreviousChapter,
  scrollToEdgeRequest = null,
}: WritingDocumentEditorProps) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const navigation = useToolNavigation()
  const loreItems = useProjectLoreItems(projectId, providedLoreItems)
  const [editorMode, setEditorMode] = useState<WritingEditorMode>('document')
  const [sourceWordWrap, setSourceWordWrap] = useState(() => readProjectFileEditorPreferences().wordWrap)
  const [settingsOpen, setSettingsOpen] = useState(false)
  const [settings, setSettings] = useState<EditorSettings>(() => loadEditorSettings())
  const [nativeIndent, setNativeIndent] = useState(false)
  const [selectedCharacters, setSelectedCharacters] = useState(0)
  const [selectedText, setSelectedText] = useState('')
  const [quickCreateLoreName, setQuickCreateLoreName] = useState<string | null>(null)
  const [documentCharacters, setDocumentCharacters] = useState(chapterSummary?.words ?? 0)
  const [currentLine, setCurrentLine] = useState(1)
  const [editorFocused, setEditorFocused] = useState(false)
  const [searchOpen, setSearchOpen] = useState(false)
  const [searchQuery, setSearchQuery] = useState('')
  const [searchIndex, setSearchIndex] = useState(0)
  const [searchMatches, setSearchMatches] = useState<SearchMatch[]>([])
  const [useRegex, setUseRegex] = useState(false)
  const [replaceOpen, setReplaceOpen] = useState(false)
  const [replaceText, setReplaceText] = useState('')
  const [reviewPortalTargets, setReviewPortalTargets] = useState<DocumentReviewPortalTarget[]>([])
  const searchInputRef = useRef<HTMLInputElement>(null)
  const sourceEditorRef = useRef<ProjectTextEditorHandle>(null)
  const sourceUpdateListenersRef = useRef(new Set<() => void>())
  const editorModeRef = useRef<WritingEditorMode>(editorMode)
  const draftContentRef = useRef(content)
  const lastIllustrationInsertNonceRef = useRef<number | null>(null)
  const lastSearchIntentNonceRef = useRef<number | null>(null)
  const lastDocumentReviewNavigationNonceRef = useRef<number | null>(null)
  const lastScrollToTopNonceRef = useRef<number | null>(null)
  const searchStateRef = useRef<SearchState>({ query: '', index: 0, useRegex: false })
  const searchExtension = useMemo(() => createSearchHighlightExtension(searchStateRef), [])
  const dialogueHighlightExtension = useMemo(() => createDialogueHighlightExtension(), [])
  const loreMatcher = useMemo(
    () => createLoreEntityMatcher(loreItems, {
      enabled: settings.loreLensEnabled,
      matchKeywords: settings.loreLensMatchKeywords,
    }),
    [loreItems, settings.loreLensEnabled, settings.loreLensMatchKeywords],
  )
  const loreMatcherRef = useRef<LoreEntityMatcher | null>(loreMatcher)
  loreMatcherRef.current = loreMatcher
  const loreLensExtension = useMemo(() => createLoreLensExtension(loreMatcherRef), [])
  const inlineEditExtension = useMemo(() => createInlineEditDecorationExtension(), [])
  const loreMatcherSignature = loreMatcher?.signature ?? ''
  const resourceScope = projectId
  const workspaceImageExtension = useMemo(
    () => createWorkspaceImageExtension((path) => projectFileAssetURL(projectId, path)),
    [projectId],
  )
  const editorContainerRef = useRef<HTMLDivElement>(null)
  const reviewAnnotationsRef = useRef<DocumentReviewAnnotationsHandle>(null)
  const reviewDecorationStateRef = useRef<DocumentReviewDecorationState>({ enabled: false, decorations: [] })
  const parsedMarkdownDocumentsRef = useRef<ParsedMarkdownDocumentCache | null>(null)
  if (!parsedMarkdownDocumentsRef.current) {
    parsedMarkdownDocumentsRef.current = new ParsedMarkdownDocumentCache()
  }
  const initialDocumentRef = useRef({ resourceScope, fileName, content })
  const activeFileNameRef = useRef(fileName)
  activeFileNameRef.current = fileName
  editorModeRef.current = editorMode
  const documentReviewTarget = useMemo(() => fileName ? { kind: 'workspace_file' as const, id: fileName } : null, [fileName])
  const updateReviewPortalTargets = useCallback((targets: DocumentReviewPortalTarget[]) => {
    setReviewPortalTargets((current) => sameReviewPortalTargets(current, targets) ? current : targets)
  }, [])
  const reviewExtension = useMemo(() => createDocumentReviewExtension(reviewDecorationStateRef, updateReviewPortalTargets), [updateReviewPortalTargets])
  const editor = useEditor({
    extensions: [
      StarterKit.configure({
        hardBreak: false,
      }),
      createIndentedHardBreakExtension(),
      searchExtension,
      dialogueHighlightExtension,
      loreLensExtension,
      inlineEditExtension,
      workspaceImageExtension,
      reviewExtension,
      TableKit.configure({
        table: {
          resizable: false,
        },
      }),
      Markdown.configure({
        markedOptions: {
          gfm: true,
          breaks: true,
        },
      }),
      CharacterCount.configure({
        textCounter: countTextCharacters,
      }),
      Placeholder.configure({
        placeholder: t('editor.placeholder'),
      }),
    ],
    content,
    contentType: 'markdown',
    editorProps: {
      handlePaste: (view, event) => (
        isMarkdownFile(activeFileNameRef.current) && insertPastedWorkspaceMarkdownImage(view, event)
      ),
      handleClick: (view, position, event) => {
        placeEditorCaretAtClick(view, position, event)
        // Keep review-highlight and future extension click handlers in the same event chain.
        return false
      },
    },
    onCreate: ({ editor: createdEditor }) => {
      const initial = initialDocumentRef.current
      if (!initial.fileName || !isMarkdownFile(initial.fileName)) return
      parsedMarkdownDocumentsRef.current?.set(
        `${initial.resourceScope}\u0000${initial.fileName}`,
        initial.content,
        createdEditor.getJSON(),
      )
    },
  })
  const draftAdapter = useMemo<EditorDraftAdapter | null>(() => editor ? ({
    isAvailable: () => !editor.isDestroyed,
    // One canonical Markdown draft survives representation switches. TipTap
    // serialization becomes authoritative only after an actual document edit.
    readText: () => draftContentRef.current,
    subscribe: (onUpdate) => {
      const handleDocumentUpdate = () => {
        if (editorModeRef.current !== 'document') return
        draftContentRef.current = readEditorText(editor, activeFileNameRef.current)
        onUpdate()
      }
      editor.on('update', handleDocumentUpdate)
      sourceUpdateListenersRef.current.add(onUpdate)
      return () => {
        editor.off('update', handleDocumentUpdate)
        sourceUpdateListenersRef.current.delete(onUpdate)
      }
    },
  }) : null, [editor])

  const themeStyle = THEME_STYLES[settings.theme]

  const updateSearch = useCallback((query: string, nextIndex = 0) => {
    if (!editor) return
    const matches = findSearchMatches(editor, query, useRegex)
    const normalizedIndex = matches.length === 0 ? 0 : clampIndex(nextIndex, matches.length)
    setSearchQuery(query)
    searchStateRef.current = { query, index: normalizedIndex, useRegex }
    setSearchMatches(matches)
    setSearchIndex(normalizedIndex)
    editor.view.dispatch(editor.state.tr.setMeta(searchPluginKey, true))
    if (matches.length > 0) {
      selectSearchMatch(editor, matches[normalizedIndex])
    }
  }, [editor, useRegex])

  const applyRichContent = useCallback((
    nextFile: string | null,
    nextContent: string,
    options: { resetHistory: boolean; preserveSelection: boolean },
  ) => {
    if (!editor || editor.isDestroyed) return
    const markdownManager = editor.markdown
    const replaceWithFreshState = Boolean(
      options.resetHistory && !options.preserveSelection && isMarkdownFile(nextFile) && markdownManager,
    )
    if (replaceWithFreshState && markdownManager) {
      const cacheKey = `${resourceScope}\u0000${nextFile}`
      let parsedDocument = parsedMarkdownDocumentsRef.current?.get(cacheKey, nextContent)
      if (!parsedDocument) {
        parsedDocument = markdownManager.parse(nextContent)
        parsedMarkdownDocumentsRef.current?.set(cacheKey, nextContent, parsedDocument)
      }
      replaceEditorDocumentWithFreshState(editor, editor.schema.nodeFromJSON(parsedDocument))
    } else if (isTxtFile(nextFile)) {
      const html = nextContent.split('\n').map((line) => `<p>${line || '<br>'}</p>`).join('')
      replaceEditorDocument(editor, html, {
        contentType: 'html',
        preserveSelection: options.preserveSelection,
      })
    } else {
      replaceEditorDocument(editor, nextContent, {
        contentType: 'markdown',
        preserveSelection: options.preserveSelection,
      })
    }
    if (options.resetHistory && !replaceWithFreshState) resetEditorStateHistory(editor)
    setNativeIndent(hasNativeIndent(nextContent))
    updateCharacterStats(editor, setSelectedCharacters, setDocumentCharacters)
    setCurrentLine(getLineNumber(editor.state.doc, editor.state.selection.head))
    updateSearch(searchStateRef.current.query, 0)
  }, [editor, resourceScope, updateSearch])

  const inlineEditEnabled = active && editorMode === 'document' && Boolean(projectId) && Boolean(fileName)
  const inlineEdit = useTipTapInlineEdit({
    editor,
    containerRef: editorContainerRef,
    enabled: inlineEditEnabled,
    isMarkdown: !isTxtFile(fileName),
    resetKey: `${resourceScope}:${fileName ?? ''}:${editorMode}`,
    loreItems,
  })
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
    hasTextSelection: selectedCharacters > 0 || selectedText.length > 0,
    hostileOverlayOpen: searchOpen || settingsOpen || inlineEdit.isOpen || quickCreateLoreName !== null,
    resetKey: `${resourceScope}:${fileName ?? ''}`,
    onOpenNextChapter: nextChapter && onOpenNextChapter ? handleOpenNextChapter : null,
    onOpenPreviousChapter: previousChapter && onOpenPreviousChapter ? handleOpenPreviousChapter : null,
  })

  const applyExternalContent = useCallback((
    nextFile: string | null,
    nextContent: string,
    options: { resetHistory: boolean; preserveSelection: boolean },
  ) => {
    if (nextContent !== draftContentRef.current) {
      cancelInlineEditRef.current()
    }
    draftContentRef.current = nextContent
    if (editorModeRef.current === 'source') {
      sourceEditorRef.current?.replaceValue(nextContent)
      return
    }
    applyRichContent(nextFile, nextContent, options)
  }, [applyRichContent])

  const handleEditorModeChange = useCallback((nextMode: WritingEditorMode) => {
    if (nextMode === editorModeRef.current || !fileName) return
    if (nextMode === 'source') {
      setSettingsOpen(false)
      setSearchOpen(false)
      setEditorFocused(false)
      setSelectedCharacters(0)
    } else {
      const source = sourceEditorRef.current?.getValue() ?? draftContentRef.current
      draftContentRef.current = source
      applyRichContent(fileName, source, { resetHistory: true, preserveSelection: false })
    }
    editorModeRef.current = nextMode
    setEditorMode(nextMode)
  }, [applyRichContent, fileName])

  const handleSourceChange = useCallback((nextContent: string) => {
    draftContentRef.current = nextContent
    sourceUpdateListenersRef.current.forEach((listener) => listener())
  }, [])

  const toggleSourceWordWrap = useCallback(() => {
    setSourceWordWrap((current) => {
      const next = !current
      persistProjectFileEditorPreferences({ wordWrap: next })
      return next
    })
  }, [])

  const sourceDocument = useMemo<ProjectFileDocument | null>(() => fileName ? ({
    project_id: projectId,
    path: fileName,
    content,
    revision,
    kind: 'text',
    mime_type: 'text/markdown',
    size: new TextEncoder().encode(content).byteLength,
    editable: true,
  }) : null, [content, fileName, projectId, revision])

  useEffect(() => {
    if (!documentReviewNavigationIntent) return
    if (lastDocumentReviewNavigationNonceRef.current === documentReviewNavigationIntent.nonce) return
    if (editorMode === 'source') {
      handleEditorModeChange('document')
      return
    }
    const revealed = reviewAnnotationsRef.current?.revealComment(documentReviewNavigationIntent.commentID)
    if (revealed) lastDocumentReviewNavigationNonceRef.current = documentReviewNavigationIntent.nonce
  }, [documentReview?.comments, documentReviewNavigationIntent, editorMode, handleEditorModeChange])

  const {
    saveStatus,
    externalConflict,
    externalConflictSaving,
    handleSave,
    flushCurrentDraft,
    loadExternalVersion,
    keepLocalVersion,
  } = useEditorDraftPersistence({
    active,
    workspace: resourceScope,
    fileName,
    content,
    revision,
    editor: draftAdapter,
    editorContainerRef,
    onSave,
    saveSignal,
    autoSaveEnabled,
    autoSaveDelayMs,
    applyExternalContent,
    onExternalConflict,
    onFlushHandlerChange,
  })

  const prepareDocumentReviewSnapshot = useCallback(async (): Promise<DocumentReviewSnapshot> => {
    if (!editor || editor.isDestroyed || !fileName || !documentReview || !isMarkdownFile(fileName)) {
      throw new Error('Document comments are unavailable')
    }
    if (!(await flushCurrentDraft())) throw new Error('The current draft could not be saved')
    const document = await readProjectFile(projectId, fileName)
    if (!document.revision || document.project_id !== projectId) {
      throw new Error('The canonical document snapshot is unavailable')
    }
    // TipTap can insert equivalent blank lines or normalize Markdown markers.
    // The anchor builder validates the selected range against this canonical snapshot.
    return { content: document.content || '', revision: document.revision }
  }, [documentReview, editor, fileName, flushCurrentDraft, projectId])

  // Keep the chapter count and selection actions synchronized with the active TipTap document.
  useEffect(() => {
    if (!editor) return

    const readShortSelectionText = () => {
      const { from, to } = editor.state.selection
      if (from === to || to - from > 64) return ''
      return editor.state.doc.textBetween(from, to, '\n')
    }
    const updateDocumentStats = () => {
      updateCharacterStats(editor, setSelectedCharacters, setDocumentCharacters)
      setSelectedText(readShortSelectionText())
      setCurrentLine(getLineNumber(editor.state.doc, editor.state.selection.head))
    }
    const updateSelectionStats = () => {
      updateCharacterStats(editor, setSelectedCharacters)
      setSelectedText(readShortSelectionText())
      setCurrentLine(getLineNumber(editor.state.doc, editor.state.selection.head))
    }
    const handleFocus = () => setEditorFocused(true)
    const handleBlur = () => setEditorFocused(false)
    updateDocumentStats()
    editor.on('update', updateDocumentStats)
    editor.on('selectionUpdate', updateSelectionStats)
    editor.on('focus', handleFocus)
    editor.on('blur', handleBlur)
    return () => {
      editor.off('update', updateDocumentStats)
      editor.off('selectionUpdate', updateSelectionStats)
      editor.off('focus', handleFocus)
      editor.off('blur', handleBlur)
    }
  }, [editor])

  const handleSettingsChange = useCallback((next: EditorSettings) => {
    setSettings(next)
    try {
      localStorage.setItem(EDITOR_SETTINGS_STORAGE_KEY, JSON.stringify(next))
    } catch {
      // Ignore storage failures in restricted browser environments.
    }
    notifyEditorSettingsUpdated()
  }, [])

  // Sync Lore Lens toggles modified in Game or another open Writing tab.
  useEffect(() => {
    const syncExternalSettings = () => {
      const latest = loadEditorSettings()
      setSettings((current) => (
        current.loreLensEnabled === latest.loreLensEnabled
        && current.loreLensMatchKeywords === latest.loreLensMatchKeywords
        && current.lineHeight === latest.lineHeight
        && current.firstLineIndent === latest.firstLineIndent
        && current.theme === latest.theme
        && current.dialogueHighlightColor === latest.dialogueHighlightColor
          ? current
          : latest
      ))
    }
    window.addEventListener(EDITOR_SETTINGS_UPDATED_EVENT, syncExternalSettings)
    return () => window.removeEventListener(EDITOR_SETTINGS_UPDATED_EVENT, syncExternalSettings)
  }, [])

  // Rebuild ProseMirror Lore Lens decorations when Lore items or matcher preferences change.
  const previousLoreSignatureRef = useRef(loreMatcherSignature)
  useEffect(() => {
    if (!editor || editor.isDestroyed) return
    if (previousLoreSignatureRef.current === loreMatcherSignature) return
    previousLoreSignatureRef.current = loreMatcherSignature
    if (!editor.view || typeof editor.state.tr?.setMeta !== 'function') return
    const tr = editor.state.tr.setMeta(loreLensPluginKey, { rebuild: true })
    if (tr && typeof tr.setMeta === 'function') tr.setMeta('addToHistory', false)
    editor.view.dispatch(tr ?? editor.state.tr)
  }, [editor, loreMatcherSignature])

  useEffect(() => {
    if (searchOpen) {
      requestAnimationFrame(() => searchInputRef.current?.focus())
    }
  }, [searchOpen])

  useEffect(() => {
    if (searchOpen) {
      updateSearch(searchQuery, searchIndex)
    }
  }, [searchOpen, searchQuery, searchIndex, updateSearch])

  useEffect(() => {
    if (!active || editorMode !== 'document') return
    if (!editor || !searchIntent || !searchIntent.query.trim()) return
    if (lastSearchIntentNonceRef.current === searchIntent.nonce) return

    // File navigation restores its saved view position on the next frame.
    // Queue explicit search reveals after that work so the user's destination wins.
    const frame = requestAnimationFrame(() => {
      if (editor.isDestroyed) return
      const matches = findSearchMatches(editor, searchIntent.query, useRegex)
      const targetIndex = searchIntent.line > 0
        ? matches.findIndex((match) => getLineNumber(editor.state.doc, match.from) === searchIntent.line)
        : -1
      updateSearch(searchIntent.query, targetIndex >= 0 ? targetIndex : 0)
      lastSearchIntentNonceRef.current = searchIntent.nonce
    })
    return () => cancelAnimationFrame(frame)
  }, [active, editor, editorMode, fileName, searchIntent, updateSearch, useRegex])

  useEffect(() => {
    if (editorMode !== 'source' || !searchIntent) return
    if (lastSearchIntentNonceRef.current === searchIntent.nonce) return
    sourceEditorRef.current?.revealLine(searchIntent.line)
    lastSearchIntentNonceRef.current = searchIntent.nonce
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
    if (!editor || !illustrationInsertSignal) return
    if (lastIllustrationInsertNonceRef.current === illustrationInsertSignal.nonce) return
    if (editorMode === 'source') {
      handleEditorModeChange('document')
      return
    }
    lastIllustrationInsertNonceRef.current = illustrationInsertSignal.nonce
    if (!fileName || isTxtFile(fileName) || !isMarkdownFile(fileName)) {
      toast.error(t('editor.illustrationMarkdownOnly'))
      return
    }
    const { illustration } = illustrationInsertSignal
    const imagePath = illustration.image_path
    if (!imagePath) {
      toast.error(t('editor.illustrationInsertFailed'))
      return
    }
    const insertAt = Math.max(1, editor.state.selection.from || 1)
    const ok = editor
      .chain()
      .focus()
      .insertContentAt(insertAt, {
        type: 'image',
        attrs: {
          src: imagePath,
          alt: illustration.alt_text || t('chat.illustration.previewAlt'),
          title: illustration.alt_text || undefined,
        },
      })
      .run()
    if (!ok) {
      toast.error(t('editor.illustrationInsertFailed'))
      return
    }
  }, [editor, editorMode, fileName, handleEditorModeChange, illustrationInsertSignal, t])

  // Ctrl+F / Cmd+F 打开文章内搜索，保存快捷键由工作台统一分发。
  useEffect(() => {
    if (!active || editorMode !== 'document') return
    const handler = (e: KeyboardEvent) => {
      if (editorContainerRef.current?.closest('[hidden], [inert]')) return
      // 当焦点在 chat 输入框等 textarea/input 时，不拦截快捷键
      const inCurrentEditor = Boolean(
        editor && !editor.isDestroyed && e.target instanceof globalThis.Node && editor.view.dom.contains(e.target),
      )
      if (isEditableTarget(e.target) && !inCurrentEditor) return

      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'f') {
        e.preventDefault()
        setSearchOpen(true)
      }
    }
    document.addEventListener('keydown', handler)
    return () => document.removeEventListener('keydown', handler)
  }, [active, editor, editorMode])

  /** 引用当前选区到 Chat */
  const quoteCurrentSelection = useCallback(() => {
    if (!editor || !fileName || !onQuoteSelection) return
    const { from, to } = editor.state.selection
    if (from === to) return // 无选区
    const text = editor.state.doc.textBetween(from, to, '\n')
    if (!text.trim()) return
    // 计算行号
    const startLine = getLineNumber(editor.state.doc, from)
    const endLine = getLineNumber(editor.state.doc, to)
    onQuoteSelection({ fileName, startLine, endLine, content: text })
  }, [editor, fileName, onQuoteSelection])

  const commentCurrentSelection = useCallback(() => {
    reviewAnnotationsRef.current?.startSelectionComment()
  }, [])

  const documentCommentsAvailable = Boolean(documentReview && fileName && isMarkdownFile(fileName))
  const selectionLeadingAction = useMemo(() => inlineEditEnabled ? ({
    label: t('editor.inlineEdit.action'),
    icon: <Sparkles className="h-3.5 w-3.5 text-amber-500 dark:text-amber-400" />,
    onClick: () => { inlineEdit.openFromCurrentSelection() },
  }) : null, [inlineEdit.openFromCurrentSelection, inlineEditEnabled, t])
  const quickCreateCandidate = useMemo(() => {
    if (!projectId || !selectedText || !canQuickCreateLoreName(selectedText, loreItems)) return ''
    return selectedText.trim()
  }, [loreItems, projectId, selectedText])
  const selectionSecondaryAction = useMemo(() => quickCreateCandidate ? ({
    label: t('editor.saveAsLore'),
    icon: <BookPlus className="h-3.5 w-3.5" />,
    onClick: () => setQuickCreateLoreName(quickCreateCandidate),
  }) : null, [quickCreateCandidate, t])
  const openLoreItem = useMemo(
    () => (navigation ? (id: string) => navigation.open({ kind: 'lore_item', id }) : undefined),
    [navigation],
  )

  // Cmd+Shift+L：正文支持评论时创建评论，其他文件保留原有的选区引用能力；Cmd+J 打开原位 AI 改写/插写。
  useEffect(() => {
    if (!active || editorMode !== 'document') return
    const handler = (e: KeyboardEvent) => {
      if (e.isComposing || editorContainerRef.current?.closest('[hidden], [inert]')) return
      const inCurrentEditor = Boolean(
        editor && !editor.isDestroyed && e.target instanceof globalThis.Node && editor.view.dom.contains(e.target),
      )
      if (isEditableTarget(e.target) && !inCurrentEditor) return

      if ((e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'j' && inlineEditEnabled) {
        e.preventDefault()
        inlineEdit.openFromCurrentSelection()
        return
      }
      if ((e.metaKey || e.ctrlKey) && e.shiftKey && e.key.toLowerCase() === 'l') {
        e.preventDefault()
        if (documentCommentsAvailable) commentCurrentSelection()
        else quoteCurrentSelection()
      }
    }
    document.addEventListener('keydown', handler)
    return () => document.removeEventListener('keydown', handler)
  }, [active, commentCurrentSelection, documentCommentsAvailable, editor, editorMode, inlineEdit.openFromCurrentSelection, inlineEditEnabled, quoteCurrentSelection])

  /** 跳转到下一处搜索结果。 */
  const goToSearchMatch = useCallback((direction: 1 | -1) => {
    if (!editor || searchMatches.length === 0) return
    const nextIndex = clampIndex(searchIndex + direction, searchMatches.length)
    searchStateRef.current = { query: searchQuery, index: nextIndex, useRegex }
    setSearchIndex(nextIndex)
    editor.view.dispatch(editor.state.tr.setMeta(searchPluginKey, true))
    selectSearchMatch(editor, searchMatches[nextIndex])
  }, [editor, searchIndex, searchMatches, searchQuery, useRegex])

  /** 切换正则匹配模式并刷新搜索结果。 */
  const toggleRegex = useCallback(() => {
    setUseRegex((prev) => {
      const next = !prev
      searchStateRef.current = { ...searchStateRef.current, useRegex: next }
      return next
    })
  }, [])

  /** 切换替换栏展开状态。 */
  const toggleReplace = useCallback(() => {
    setReplaceOpen((prev) => !prev)
  }, [])

  /** 替换当前匹配项并刷新搜索结果。 */
  const handleReplace = useCallback(() => {
    if (!editor) return
    const replaced = replaceCurrentSearchMatch(editor, searchQuery, replaceText, useRegex, searchIndex)
    if (!replaced) return
    // 替换后文档变化，重新计算匹配并定位到下一处
    const matches = findSearchMatches(editor, searchQuery, useRegex)
    const nextIndex = matches.length === 0 ? 0 : clampIndex(searchIndex, matches.length)
    searchStateRef.current = { query: searchQuery, index: nextIndex, useRegex }
    setSearchMatches(matches)
    setSearchIndex(nextIndex)
    editor.view.dispatch(editor.state.tr.setMeta(searchPluginKey, true))
    if (matches.length > 0) {
      selectSearchMatch(editor, matches[nextIndex])
    }
  }, [editor, searchQuery, replaceText, useRegex, searchIndex])

  /** 批量替换所有匹配项。 */
  const handleReplaceAll = useCallback(() => {
    if (!editor) return
    const count = replaceAllSearchMatches(editor, searchQuery, replaceText, useRegex)
    if (count === 0) return
    // 替换完成后清空匹配高亮
    searchStateRef.current = { query: searchQuery, index: 0, useRegex }
    setSearchMatches([])
    setSearchIndex(0)
    editor.view.dispatch(editor.state.tr.setMeta(searchPluginKey, true))
    toast.success(t('editor.replaceAllDone', { count }))
  }, [editor, searchQuery, replaceText, useRegex, t])

  /** 关闭搜索栏并清除高亮。 */
  const closeSearch = useCallback(() => {
    if (editor) {
      searchStateRef.current = { query: '', index: 0, useRegex }
      editor.view.dispatch(editor.state.tr.setMeta(searchPluginKey, true))
    }
    setSearchOpen(false)
    setSearchQuery('')
    setSearchIndex(0)
    setSearchMatches([])
    setReplaceOpen(false)
    setReplaceText('')
    editor?.commands.focus()
  }, [editor, useRegex])

  // 未选中文件时显示占位
  if (!fileName) {
    return (
      <div className="flex-1 flex items-center justify-center text-gray-400 text-sm">
        {t('editor.noFile')}
      </div>
    )
  }

  return (
    <div className="flex-1 flex flex-col min-h-0">
      <EditorToolbar
        fileName={fileName}
        displayTitle={chapterSummary?.display_title}
        chapterPath={chapterSummary?.path}
        chapterWords={editorMode === 'document' && chapterSummary ? documentCharacters : undefined}
        currentLine={editorMode === 'document' && chapterSummary && editorFocused ? currentLine : undefined}
        saveStatus={saveStatus}
        onSave={handleSave}
        editorMode={editorMode}
        onEditorModeChange={handleEditorModeChange}
        sourceWordWrap={sourceWordWrap}
        onSourceWordWrapToggle={toggleSourceWordWrap}
        settingsOpen={settingsOpen}
        onSettingsOpenChange={setSettingsOpen}
        settings={settings}
        onSettingsChange={handleSettingsChange}
        readingTypography={readingTypography}
        onOpenOutline={onOpenOutline}
        onGenerateIllustration={onGenerateIllustration}
        onRevealChapter={onRevealChapter}
        generateIllustrationDisabled={generateIllustrationDisabled}
      />
      <EditorPersistenceNotices
        workspace={resourceScope}
        fileName={fileName}
        revision={revision}
        externalConflict={externalConflict}
        externalConflictSaving={externalConflictSaving}
        onKeepLocal={keepLocalVersion}
        onLoadExternal={loadExternalVersion}
      />
      {editorMode === 'source' && sourceDocument ? (
        <div ref={editorContainerRef} className="min-h-0 flex-1 overflow-hidden bg-[var(--nova-bg)]">
          <ProjectTextEditor
            ref={sourceEditorRef}
            projectId={projectId}
            document={sourceDocument}
            value={draftContentRef.current}
            wordWrap={sourceWordWrap}
            onWordWrapToggle={toggleSourceWordWrap}
            onChange={handleSourceChange}
            onSave={() => void handleSave()}
            syncExternalValue={false}
            onQuoteSelection={!documentReview && onQuoteSelection
              ? (selection) => onQuoteSelection({ fileName, ...selection })
              : undefined}
          />
        </div>
      ) : (
        <EditorSurface
          containerRef={editorContainerRef}
          editor={editor}
          settings={settings}
          themeStyle={themeStyle}
          nativeIndent={nativeIndent}
          search={{
            open: searchOpen,
            inputRef: searchInputRef,
            query: searchQuery,
            matchIndex: searchIndex,
            matchCount: searchMatches.length,
            useRegex,
            replaceOpen,
            replaceText,
            onQueryChange: (query) => updateSearch(query, 0),
            onNavigate: goToSearchMatch,
            onClose: closeSearch,
            onToggleRegex: toggleRegex,
            onToggleReplace: toggleReplace,
            onReplaceChange: setReplaceText,
            onReplace: handleReplace,
            onReplaceAll: handleReplaceAll,
          }}
          showSelectionToolbar={!inlineEdit.isOpen && selectedCharacters > 0 && (Boolean(selectionLeadingAction) || documentCommentsAvailable || Boolean(onQuoteSelection) || Boolean(selectionSecondaryAction))}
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
              projectId={projectId}
              mode="writing"
              selection={inlineEdit.session.selection}
              before={inlineEdit.session.before}
              after={inlineEdit.session.after}
              matchedLoreIds={inlineEdit.session.matchedLoreIds}
              anchor={inlineEdit.session.anchor}
              containerRef={editorContainerRef}
              onApply={inlineEdit.apply}
              onClose={inlineEdit.close}
              onHandOffToChat={onQuoteSelection && fileName && inlineEdit.session.selection.trim()
                ? () => {
                    if (!editor || editor.isDestroyed || !inlineEdit.session) return
                    const { from, to } = inlineEdit.session.range
                    const startLine = getLineNumber(editor.state.doc, from)
                    const endLine = getLineNumber(editor.state.doc, to)
                    onQuoteSelection({
                      fileName,
                      startLine,
                      endLine,
                      content: inlineEdit.session.selection,
                    })
                  }
                : undefined}
            />
          ) : null}
          loreLensOverlay={settings.loreLensEnabled && loreItems.length > 0 ? (
            <LoreLensOverlay
              containerRef={editorContainerRef}
              projectId={projectId}
              items={loreItems}
              enabled={settings.loreLensEnabled && editorMode === 'document'}
              editable
              onOpenItem={openLoreItem}
              onPinToReference={onPinLoreToReference}
            />
          ) : null}
          reviewAnnotations={editor && fileName && documentReview && documentReviewTarget && documentCommentsAvailable ? (
            <DocumentReviewAnnotations
              ref={reviewAnnotationsRef}
              editor={editor}
              target={documentReviewTarget}
              resourceLabel={fileName}
              containerRef={editorContainerRef}
              comments={documentReview.comments.filter((comment) => sameDocumentReviewTarget(comment.target, documentReviewTarget))}
              decorationStateRef={reviewDecorationStateRef}
              portalTargets={reviewPortalTargets}
              onPrepareSnapshot={prepareDocumentReviewSnapshot}
              onCreate={documentReview.onCreate}
              onUpdate={documentReview.onUpdate}
              onDelete={documentReview.onDelete}
            />
          ) : null}
        />
      )}
      {quickCreateLoreName !== null ? (
        <QuickCreateLoreDialog
          open
          projectId={projectId}
          initialName={quickCreateLoreName}
          items={loreItems}
          onOpenChange={(open) => { if (!open) setQuickCreateLoreName(null) }}
        />
      ) : null}
    </div>
  )
}

function sameReviewPortalTargets(current: DocumentReviewPortalTarget[], next: DocumentReviewPortalTarget[]): boolean {
  return current.length === next.length && current.every((target, index) => target.key === next[index]?.key && target.element === next[index]?.element)
}
