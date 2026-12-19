import { memo, useCallback, useEffect, useMemo, useRef, useState, type ComponentProps, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { ArrowRight, Columns2, FolderOpen, PanelLeftClose, PanelLeftOpen, PanelRightClose, PanelRightOpen, PenLine, Sparkles } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Panel } from 'react-resizable-panels'
import { MOBILE_PROJECT_OPEN_EVENT, showMobileWritingView } from '@/components/layout/mobile-pane-events'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, PanelMotionGroup } from '@/components/layout/panel-motion'
import { createStablePortalHost, StablePortalSlot } from '@/components/layout/stable-portal-slot'
import { resolvePanelInitialSize, usePersistedPanelLayout } from '@/components/layout/use-persisted-panel-layout'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import type { WritingDocumentEditor } from '@/components/Editor/WritingDocumentEditor'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { Button } from '@/components/ui/button'
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Sheet, SheetContent, SheetTitle } from '@/components/ui/sheet'
import type { AgentChatConversationState } from '@/features/agent-chat/AgentChatConversationTab'
import { useConversationState } from '@/features/agent-chat/conversation-state-store'
import type { ChangeReviewWorkspace } from '@/features/changes/review/ChangeReviewWorkspace'
import type { ProjectFileExplorerNode } from '@/features/project-explorer/model'
import { useIsMobile } from '@/hooks/useIsMobile'
import type { ChapterSummary, LoreItem, TextSelection, WorkspaceSummary } from '@/lib/api'
import type { ProjectFileDocument } from '@/lib/api-client/project-files'
import { workspaceFileKind } from '@/lib/workspace-file-kind'
import { buildReadingOrder, nextReadingChapter, previousReadingChapter } from '@/features/writing/chapter-reading-order'
import { ImageFilePreview } from './ImageFilePreview'
import { EMPTY_REFERENCE_PANE_STATE, currentReferenceTarget, type ReferenceFileLoadStatus, type WritingReferencePaneState, type WritingReferenceTarget } from './reference-pane-state'
import { TabController, type Tab } from './TabController'
import type { ReviewFeedbackNavigationTarget } from './use-review-feedback-navigation'
import { lazyWorkbenchView, RetainedWorkbenchRouteLayer } from './WorkbenchRouteHost'

const AgentSubAgentSessionPanel = lazyWorkbenchView(() => import('@/components/Chat/AgentSubAgentSessionPanel').then((m) => m.AgentSubAgentSessionPanel))
const LoreWorkspaceTab = lazyWorkbenchView(() => import('@/features/lore/LoreWorkspaceTab').then((m) => m.LoreWorkspaceTab))
const WritingReferencePane = lazyWorkbenchView(() => import('./WritingReferencePane').then((m) => m.WritingReferencePane))
const loadWritingDocumentEditor = () => import('@/components/Editor/WritingDocumentEditor').then((m) => m.WritingDocumentEditor)
const WritingDocumentEditorView = lazyWorkbenchView(loadWritingDocumentEditor)
const WritingSourceEditorView = lazyWorkbenchView(() => import('@/components/Editor/WritingSourceEditor').then((m) => m.WritingSourceEditor))
const ProjectBinaryPreview = lazyWorkbenchView(() => import('@/features/files/ProjectSourceEditor').then((m) => m.ProjectBinaryPreview))
const ChangeReviewWorkspaceView = lazyWorkbenchView(() => import('@/features/changes/review/ChangeReviewWorkspace').then((m) => m.ChangeReviewWorkspace))

type ChangeReviewProps = ComponentProps<typeof ChangeReviewWorkspace>
type EditorProps = ComponentProps<typeof WritingDocumentEditor>
type LoreWorkspaceProps = ComponentProps<typeof LoreWorkspaceTab>
const EMPTY_CHAPTERS: ChapterSummary[] = []

export interface WritingMainRouteProps {
  visible: boolean; loadingLabel: string; projectId: string; workspace: string
  fileTree: readonly ProjectFileExplorerNode[]; activeReviewThreadID: string
  activeReviewRequest: ChangeReviewProps['scopeRequest']; submittedReviewCommentIDs: ChangeReviewProps['hiddenCommentIDs']
  isStreaming: boolean; selectedFile: string | null; agentVisible: boolean; tabs: Tab[]
  activeTabKey: string | null; activeTab: Tab | null
  subAgentConversation?: AgentChatConversationState
  subAgentConversationKey?: string
  summary: WorkspaceSummary | null; tabActions: ReactNode; fileDocument: ProjectFileDocument | null
  fileDocuments?: ReadonlyMap<string, ProjectFileDocument>; saveSignal: number
  editorAutoSaveEnabled: boolean; editorAutoSaveDelayMs: number; editorSearchIntent: EditorProps['searchIntent']
  illustrationInsertSignal: EditorProps['illustrationInsertSignal']; documentReview: NonNullable<EditorProps['documentReview']>
  documentReviewNavigationTarget: ReviewFeedbackNavigationTarget | null; toolNavigationIntent: ToolNavigationIntent | null
  readingTypography: EditorProps['readingTypography']; loreEmpty: boolean; loreItems?: readonly LoreItem[]
  referencePaneState?: WritingReferencePaneState; referenceFileLoadStatus?: ReferenceFileLoadStatus
  onToggleAgent: () => void; onCloseReview: () => void; onOpenReviewFile: ChangeReviewProps['onOpenFile']
  onWorkspaceChanged: (paths: string[]) => void | Promise<void>; onFeedbackCommentsChange: ChangeReviewProps['onFeedbackCommentsChange']
  onActivateTab: (tab: Tab) => void; onCloseTab: (tab: Tab) => void; onToggleTabPin: (tab: Tab) => void
  onMoveTab: (sourceKey: string, targetKey: string) => void; onEditorFlushHandlerChange: (handler: EditorFlushHandler | null) => void
  onOpenLoreLibrary: () => void; onReferenceFile?: (path: string) => void; onReferenceLoreItem: LoreWorkspaceProps['onReferenceItem']
  onOpenReferenceTarget?: (target: WritingReferenceTarget) => void; onNavigateReferenceHistory?: (direction: -1 | 1) => void
  onSwapReferenceWithPrimary?: (target: WritingReferenceTarget) => void | Promise<void>; onCloseReferencePane?: () => void
  onRetryReferenceFile?: (path: string) => void; onRegisterCenterWidthGetter?: (getter: (() => number) | null) => void
  onSelectFile: (path: string) => unknown; onSaveCurrentFile: EditorProps['onSave']; onQuoteSelection: (selection: TextSelection) => void
  onRevealChapter: EditorProps['onRevealChapter']; onGenerateIllustration: EditorProps['onGenerateIllustration']
  emptyText: string; emptyLoreTitle: string; emptyLoreDescription: string; emptyLoreAction: string; onRequestWritingInit: () => void
}

function SubscribedWritingSubAgentPanel({ conversationKey, fallback, projectId, sessionKey }: {
  conversationKey?: string; fallback?: AgentChatConversationState; projectId: string; sessionKey: string
}) {
  const subscribed = useConversationState(conversationKey ?? '', Boolean(conversationKey))
  const conv = conversationKey ? subscribed : fallback
  return <AgentSubAgentSessionPanel chrome="tab" projectId={projectId} messages={conv?.messages ?? []} sessionKey={sessionKey} onResolveAsk={conv?.onResolveAsk} />
}

export const WritingMainRoute = memo(function WritingMainRoute(props: WritingMainRouteProps) {
  const { visible, loadingLabel, projectId, workspace, fileTree, activeReviewThreadID, activeTab, tabs, summary, fileDocument, fileDocuments, loreEmpty, loreItems = [], referencePaneState = EMPTY_REFERENCE_PANE_STATE, referenceFileLoadStatus = 'idle', onRegisterCenterWidthGetter, onOpenReferenceTarget, onQuoteSelection, onReferenceLoreItem, onSelectFile } = props
  const isMobile = useIsMobile()
  const { t } = useTranslation()
  useEffect(() => {
    if (visible) void loadWritingDocumentEditor()
  }, [visible])
  const [chapterEntryRequest, setChapterEntryRequest] = useState<{ path: string; nonce: number; edge: 'top' | 'bottom' } | null>(null)
  const chapterEntryNonceRef = useRef(0)
  const readingOrder = useMemo(
    () => buildReadingOrder(summary?.chapters ?? EMPTY_CHAPTERS, summary?.manuscript),
    [summary?.chapters, summary?.manuscript],
  )
  const openChapterAtEdge = useCallback(async (path: string, edge: 'top' | 'bottom'): Promise<boolean> => {
    const navigated = await Promise.resolve(onSelectFile(path))
    if (navigated === false) return false
    chapterEntryNonceRef.current += 1
    setChapterEntryRequest({ path, nonce: chapterEntryNonceRef.current, edge })
    return true
  }, [onSelectFile])
  const openNextChapter = useCallback(
    (path: string) => openChapterAtEdge(path, 'top'),
    [openChapterAtEdge],
  )
  const openPreviousChapter = useCallback(
    (path: string) => openChapterAtEdge(path, 'bottom'),
    [openChapterAtEdge],
  )
  const splitContainerRef = useRef<HTMLDivElement | null>(null)
  useEffect(() => {
    if (!onRegisterCenterWidthGetter) return
    onRegisterCenterWidthGetter(() => splitContainerRef.current?.getBoundingClientRect().width ?? 0)
    return () => onRegisterCenterWidthGetter(null)
  }, [onRegisterCenterWidthGetter])

  const splitPanelLayout = usePersistedPanelLayout({ storageKey: 'nova-writing-split-horizontal', panelIds: ['writing-primary', 'writing-reference'] })
  const referencePaneOpen = referencePaneState.open
  const referenceTarget = currentReferenceTarget(referencePaneState)
  const rawRefDoc = referenceTarget?.kind === 'file' ? (fileDocuments?.get(referenceTarget.path) ?? (fileDocument?.path === referenceTarget.path ? fileDocument : null)) : null
  const validReferenceDocument = rawRefDoc?.project_id === projectId ? rawRefDoc : null
  const reviewVisible = Boolean(activeReviewThreadID)
  const [primaryViewportHost] = useState(() => createStablePortalHost('relative flex h-full min-h-0 w-full min-w-0 flex-1 flex-col'))
  const quoteInAgent = useCallback((selection: TextSelection) => { onQuoteSelection(selection); showMobileWritingView('agent') }, [onQuoteSelection])
  const referenceInAgent = useMemo(() => (onReferenceLoreItem ? (id: string) => { onReferenceLoreItem(id); showMobileWritingView('agent') } : undefined), [onReferenceLoreItem])
  const pinLoreToReference = useMemo(() => (onOpenReferenceTarget ? (itemId: string) => onOpenReferenceTarget({ kind: 'lore-item', itemId }) : undefined), [onOpenReferenceTarget])
  const openTabInReference = useMemo(() => (onOpenReferenceTarget ? (tab: Tab) => { if (tab.kind === 'file') onOpenReferenceTarget({ kind: 'file', path: tab.path }) } : undefined), [onOpenReferenceTarget])
  const chaptersByPath = useMemo(() => new Map((summary?.chapters ?? []).map((c) => [c.path, c] as const)), [summary?.chapters])

  const primaryViewport = (
    <>
      {tabs.some((tab) => tab.kind === 'lore') && (
        <RetainedWorkbenchRouteLayer visible={activeTab?.kind === 'lore'} loadingLabel={loadingLabel} retentionKey={projectId}>
          <LoreWorkspaceTab key={projectId} active={activeTab?.kind === 'lore'} projectId={projectId} documentReview={props.documentReview} navigationIntent={props.documentReviewNavigationTarget?.target.kind === 'lore_item' ? props.documentReviewNavigationTarget : null} toolNavigationIntent={props.toolNavigationIntent} onEditorFlushHandlerChange={props.onEditorFlushHandlerChange} onOpenLibrary={props.onOpenLoreLibrary} onReferenceItem={referenceInAgent} />
        </RetainedWorkbenchRouteLayer>
      )}
      {tabs.flatMap((tab) => {
        if (tab.kind !== 'file') return []
        const doc = fileDocuments?.get(tab.path) ?? (fileDocument?.path === tab.path ? fileDocument : null)
        if (!doc || doc.project_id !== projectId) return []
        const active = activeTab?.kind === 'file' && activeTab.path === tab.path
        const chapter = chaptersByPath.get(tab.path)
        const nextChapterSummary = nextReadingChapter(readingOrder, tab.path)
        const previousChapterSummary = previousReadingChapter(readingOrder, tab.path)
        const sharedEditor = { active, projectId, onSave: props.onSaveCurrentFile, onQuoteSelection: quoteInAgent, saveSignal: props.saveSignal, autoSaveEnabled: props.editorAutoSaveEnabled, autoSaveDelayMs: props.editorAutoSaveDelayMs, searchIntent: active ? props.editorSearchIntent : null, onFlushHandlerChange: props.onEditorFlushHandlerChange }
        return (
          <RetainedWorkbenchRouteLayer key={`${projectId}:${tab.path}`} visible={active} loadingLabel={loadingLabel} retentionKey={`${projectId}:${tab.path}:${doc.revision}`}>
            {doc.kind === 'image' ? <ImageFilePreview projectId={projectId} path={tab.path} revision={doc.revision} />
              : doc.kind === 'binary' ? <ProjectBinaryPreview />
                : workspaceFileKind(tab.path) !== 'markdown'
                  ? <WritingSourceEditorView {...sharedEditor} workspace={workspace} fileTree={fileTree} document={doc} onSelectFile={props.onSelectFile} />
                  : <WritingDocumentEditorView {...sharedEditor} fileName={tab.path} content={doc.content ?? ''} revision={doc.revision} chapterSummary={chapter} loreItems={loreItems} onRevealChapter={props.onRevealChapter} onGenerateIllustration={props.onGenerateIllustration} generateIllustrationDisabled={props.isStreaming || !chapter} illustrationInsertSignal={active ? props.illustrationInsertSignal : null} documentReview={props.documentReview} readingTypography={props.readingTypography} documentReviewNavigationIntent={active && props.documentReviewNavigationTarget?.target.kind === 'workspace_file' && props.documentReviewNavigationTarget.target.id === tab.path ? props.documentReviewNavigationTarget : null} onPinLoreToReference={pinLoreToReference} nextChapter={nextChapterSummary ? { path: nextChapterSummary.path, title: nextChapterSummary.display_title || nextChapterSummary.file_name || nextChapterSummary.path } : null} onOpenNextChapter={openNextChapter} previousChapter={previousChapterSummary ? { path: previousChapterSummary.path, title: previousChapterSummary.display_title || previousChapterSummary.file_name || previousChapterSummary.path } : null} onOpenPreviousChapter={openPreviousChapter} scrollToEdgeRequest={chapterEntryRequest?.path === tab.path ? { nonce: chapterEntryRequest.nonce, edge: chapterEntryRequest.edge } : null} />}
          </RetainedWorkbenchRouteLayer>
        )
      })}
      {activeTab ? (
        activeTab.kind === 'subagent' && <SubscribedWritingSubAgentPanel conversationKey={props.subAgentConversationKey} fallback={props.subAgentConversation} projectId={projectId} sessionKey={activeTab.sessionKey} />
      ) : isMobile ? (
        <Empty className="nova-mobile-writing-empty h-full overflow-y-auto">
          <EmptyHeader><EmptyMedia variant="icon"><PenLine /></EmptyMedia><EmptyTitle>{t(loreEmpty ? 'router.mobileEmptyIdeaTitle' : 'router.mobileEmptyContinueTitle')}</EmptyTitle><EmptyDescription>{t(loreEmpty ? 'router.mobileEmptyIdeaDescription' : 'router.chooseFileMobile')}</EmptyDescription></EmptyHeader>
          <EmptyContent>
            {loreEmpty && <Button size="lg" onClick={props.onRequestWritingInit}>{t('router.mobileEmptyStart')}<ArrowRight data-icon="inline-end" /></Button>}
            <Button variant={loreEmpty ? 'ghost' : 'default'} size="lg" onClick={() => window.dispatchEvent(new Event(MOBILE_PROJECT_OPEN_EVENT))}><FolderOpen data-icon="inline-start" />{t('router.mobileEmptyOpenFiles')}</Button>
          </EmptyContent>
        </Empty>
      ) : loreEmpty ? (
        <div className="flex h-full items-center justify-center px-6 text-center">
          <div className="flex max-w-md flex-col items-center gap-3 rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-6 py-5 shadow-[inset_0_1px_0_rgba(255,255,255,0.03)]">
            <Sparkles className="h-4 w-4 text-[var(--nova-text-muted)]" />
            <div className="space-y-1">
              <div className="text-xs text-[var(--nova-text-faint)]">{props.emptyText}</div>
              <div className="text-sm font-medium text-[var(--nova-text)]">{props.emptyLoreTitle}</div>
              <div className="text-xs leading-5 text-[var(--nova-text-faint)]">{props.emptyLoreDescription}</div>
            </div>
            <button type="button" className="nova-nav-item rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-1.5 text-xs text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]" onClick={props.onRequestWritingInit}>{props.emptyLoreAction}</button>
          </div>
        </div>
      ) : <div className="flex h-full items-center justify-center text-xs text-[var(--nova-text-muted)]">{props.emptyText}</div>}
    </>
  )

  // Retain the reference pane content across the 180ms collapse animation so closing slides smoothly instead of blanking immediately.
  const [renderReferencePane, setRenderReferencePane] = useState(referencePaneOpen)
  if (referencePaneOpen && !renderReferencePane) setRenderReferencePane(true)
  useEffect(() => {
    if (referencePaneOpen) return
    const timer = window.setTimeout(() => setRenderReferencePane(false), 220)
    return () => window.clearTimeout(timer)
  }, [referencePaneOpen])

  const referencePaneContent = renderReferencePane && onOpenReferenceTarget && props.onNavigateReferenceHistory && props.onSwapReferenceWithPrimary && props.onCloseReferencePane ? (
    <WritingReferencePane
      projectId={projectId} state={referencePaneState} selectedFile={props.selectedFile} tabs={tabs} summary={summary} loreItems={loreItems}
      fileDocument={validReferenceDocument} fileLoadStatus={referenceFileLoadStatus} onOpenTarget={onOpenReferenceTarget}
      onNavigateHistory={props.onNavigateReferenceHistory} onSwapWithPrimary={props.onSwapReferenceWithPrimary} onClose={props.onCloseReferencePane}
      onRetryFileLoad={props.onRetryReferenceFile ?? (() => undefined)}
      onReferenceFile={props.onReferenceFile ? (path) => { props.onReferenceFile?.(path); showMobileWritingView('agent') } : undefined}
      onReferenceLoreItem={referenceInAgent} hideCloseButton={isMobile}
    />
  ) : null
  const primaryViewportSlot = <StablePortalSlot host={primaryViewportHost} fallback={primaryViewport} className="relative flex h-full min-h-0 w-full min-w-0 flex-1 flex-col" />

  return (
    <RetainedWorkbenchRouteLayer visible={visible} loadingLabel={loadingLabel} retentionKey={projectId}>
      <div data-writing-content-layer="true" aria-hidden={reviewVisible} inert={reviewVisible} className={`absolute inset-0 z-0 flex min-h-0 flex-col ${reviewVisible ? 'pointer-events-none' : ''}`}>
        <TabController
          tabs={tabs} activeTabKey={props.activeTabKey} summary={summary} actions={isMobile ? undefined : props.tabActions}
          onActivateTab={props.onActivateTab} onCloseTab={props.onCloseTab} onTogglePin={props.onToggleTabPin} onMoveTab={props.onMoveTab}
          onOpenInReference={openTabInReference}
        />
        <div ref={splitContainerRef} className={`relative flex min-h-0 flex-1 ${isMobile ? 'flex-col' : ''}`}>
          {isMobile ? (
            <>
              {primaryViewportSlot}
              <Sheet open={referencePaneOpen} onOpenChange={(open) => { if (!open) props.onCloseReferencePane?.() }}>
                <SheetContent side="right" className="w-[min(92vw,420px)] max-w-none gap-0 p-0"><SheetTitle className="sr-only">{t('workbench.referencePane.title')}</SheetTitle>{referencePaneContent}</SheetContent>
              </Sheet>
            </>
          ) : (
            <PanelMotionGroup id="nova-writing-split-horizontal" orientation="horizontal" defaultLayout={referencePaneOpen ? splitPanelLayout.defaultLayout : undefined} onLayoutChanged={(layout) => { if (referencePaneOpen) splitPanelLayout.persistUserLayout(layout) }} resizeTargetMinimumSize={{ coarse: 16, fine: 1 }} className="min-h-0 min-w-0 flex-1">
              <Panel id="writing-primary" minSize="280px" className="relative flex min-h-0 min-w-0 flex-col">{primaryViewportSlot}</Panel>
              <CollapsiblePanelSeparator visible={referencePaneOpen} aria-label={t('layout.resize.referencePane')} className="nova-resize-handle nova-resize-divider nova-resize-divider-vertical relative z-30 -mx-1 w-2 shrink-0 touch-none cursor-col-resize select-none" {...splitPanelLayout.resizeHandleIntentProps} />
              <CollapsibleResizablePanel id="writing-reference" visible={referencePaneOpen} side="right" defaultSize="360px" initialExpandSize={resolvePanelInitialSize(splitPanelLayout.defaultLayout, 'writing-reference', '360px')} minSize="260px" maxSize="55%" groupResizeBehavior="preserve-pixel-size" className="min-w-0 border-l border-[var(--nova-border-soft)]">{referencePaneContent}</CollapsibleResizablePanel>
            </PanelMotionGroup>
          )}
        </div>
      </div>
      {activeReviewThreadID && (
        <div data-change-review-layer="true" className="nova-change-review-layer absolute inset-0 z-10 min-h-0">
          <ChangeReviewWorkspaceView
            projectId={projectId} threadID={activeReviewThreadID} scopeRequest={props.activeReviewRequest} disabled={props.isStreaming} selectedPath={props.selectedFile}
            agentVisible={props.agentVisible} onToggleAgent={() => { if (isMobile) showMobileWritingView('agent'); else props.onToggleAgent() }}
            onClose={props.onCloseReview} onOpenFile={props.onOpenReviewFile} onWorkspaceChanged={props.onWorkspaceChanged}
            onFeedbackCommentsChange={props.onFeedbackCommentsChange} hiddenCommentIDs={props.submittedReviewCommentIDs}
          />
        </div>
      )}
      {primaryViewportHost && createPortal(primaryViewport, primaryViewportHost)}
    </RetainedWorkbenchRouteLayer>
  )
})

export function IdeWritingInfoActions({ projectVisible, referencePaneOpen = false, aiVisible, onToggleProjectVisible, onToggleReferencePane, onToggleAgent }: {
  projectVisible: boolean; referencePaneOpen?: boolean; aiVisible: boolean; onToggleProjectVisible: () => void; onToggleReferencePane?: () => void; onToggleAgent: () => void
}) {
  const { t } = useTranslation()
  const items = [
    { key: 'project', active: projectVisible, label: t(projectVisible ? 'router.hideOutline' : 'router.showOutline'), Icon: projectVisible ? PanelLeftClose : PanelLeftOpen, onClick: onToggleProjectVisible },
    ...(onToggleReferencePane ? [{ key: 'ref', testId: 'toggle-reference-pane', active: referencePaneOpen, label: t(referencePaneOpen ? 'router.hideReferencePane' : 'router.showReferencePane'), Icon: Columns2, onClick: onToggleReferencePane }] : []),
    { key: 'agent', active: aiVisible, label: t(aiVisible ? 'router.hideAgent' : 'router.showAgent'), Icon: aiVisible ? PanelRightClose : PanelRightOpen, onClick: onToggleAgent },
  ]
  return <>{items.map(({ key, testId, active, label, Icon, onClick }) => <button key={key} type="button" data-testid={testId} onClick={onClick} aria-label={label} title={label} aria-pressed={active} className={`nova-nav-item flex h-7 w-7 items-center justify-center ${active ? 'is-active' : ''}`}><Icon className="h-3.5 w-3.5" /></button>)}</>
}
