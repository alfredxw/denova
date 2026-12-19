import { MOBILE_PROJECT_OPEN_EVENT, showMobileWritingView } from '@/components/layout/mobile-pane-events'
import { useIsMobile } from '@/hooks/useIsMobile'
import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import loadable from '@loadable/component'
import type { ComponentProps, ReactNode } from 'react'
import { ArrowRight, Columns2, FolderOpen, PanelLeftClose, PanelLeftOpen, PanelRightClose, PanelRightOpen, PenLine, Sparkles } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Panel } from 'react-resizable-panels'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, PanelMotionGroup } from '@/components/layout/panel-motion'
import { createStablePortalHost, StablePortalSlot } from '@/components/layout/stable-portal-slot'
import { resolvePanelInitialSize, usePersistedPanelLayout } from '@/components/layout/use-persisted-panel-layout'
import { ImageFilePreview } from './ImageFilePreview'
import type { WritingDocumentEditor } from '@/components/Editor/WritingDocumentEditor'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import type { ChangeReviewWorkspace } from '@/features/changes/review/ChangeReviewWorkspace'
import type { ProjectFileExplorerNode } from '@/features/project-explorer/model'
import type { ChapterSummary, LoreItem, TextSelection, WorkspaceSummary } from '@/lib/api'
import type { ProjectFileDocument } from '@/lib/api-client/project-files'
import { workspaceFileKind } from '@/lib/workspace-file-kind'
import { buildReadingOrder, nextReadingChapter, previousReadingChapter } from '@/features/writing/chapter-reading-order'
import type { ReviewFeedbackNavigationTarget } from './use-review-feedback-navigation'
import type { Tab } from './TabController'
import { TabController } from './TabController'
import { RetainedWorkbenchRouteLayer, WorkbenchRouteLayer, workbenchLoadingOptions } from './WorkbenchRouteHost'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import { AgentSubAgentSessionPanel } from '@/components/Chat/AgentSubAgentSessionPanel'
import { Button } from '@/components/ui/button'
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Sheet, SheetContent, SheetTitle } from '@/components/ui/sheet'
import type { AgentChatConversationState } from '@/features/agent-chat/AgentChatConversationTab'
import {
  EMPTY_REFERENCE_PANE_STATE,
  currentReferenceTarget,
  type WritingReferencePaneState,
  type WritingReferenceTarget,
} from './reference-pane-state'
import type { ReferenceFileLoadStatus } from './WritingReferencePane'

const LoreWorkspaceTab = memo(loadable(() => import('@/features/lore/LoreWorkspaceTab').then((module) => ({ default: module.LoreWorkspaceTab })), workbenchLoadingOptions))
const StableWritingReferencePane = memo(loadable(() => import('./WritingReferencePane').then((module) => ({ default: module.WritingReferencePane })), workbenchLoadingOptions))
const StableImageFilePreview = memo(ImageFilePreview)
const StableWritingDocumentEditor = memo(loadable(() => import('@/components/Editor/WritingDocumentEditor').then(module => ({ default: module.WritingDocumentEditor })), workbenchLoadingOptions))
const StableWritingSourceEditor = memo(loadable(() => import('@/components/Editor/WritingSourceEditor').then(module => ({ default: module.WritingSourceEditor })), workbenchLoadingOptions))
const StableProjectBinaryPreview = memo(loadable(() => import('@/features/files/ProjectSourceEditor').then(module => ({ default: module.ProjectBinaryPreview })), workbenchLoadingOptions))
const StableChangeReviewWorkspace = memo(loadable(() => import('@/features/changes/review/ChangeReviewWorkspace').then(module => ({ default: module.ChangeReviewWorkspace })), workbenchLoadingOptions))
const StableTabController = memo(TabController)

type ChangeReviewProps = ComponentProps<typeof ChangeReviewWorkspace>
type EditorProps = ComponentProps<typeof WritingDocumentEditor>
type LoreWorkspaceProps = ComponentProps<typeof LoreWorkspaceTab>
const EMPTY_CHAPTERS: ChapterSummary[] = []

interface WritingMainRouteProps {
  visible: boolean
  loadingLabel: string
  projectId: string
  workspace: string
  fileTree: readonly ProjectFileExplorerNode[]
  activeReviewThreadID: string
  activeReviewRequest: ChangeReviewProps['scopeRequest']
  submittedReviewCommentIDs: ChangeReviewProps['hiddenCommentIDs']
  isStreaming: boolean
  selectedFile: string | null
  agentVisible: boolean
  tabs: Tab[]
  activeTabKey: string | null
  activeTab: Tab | null
  subAgentConversation: AgentChatConversationState
  summary: WorkspaceSummary | null
  tabActions: ReactNode
  fileDocument: ProjectFileDocument | null
  fileDocuments?: ReadonlyMap<string, ProjectFileDocument>
  saveSignal: number
  editorAutoSaveEnabled: boolean
  editorAutoSaveDelayMs: number
  editorSearchIntent: EditorProps['searchIntent']
  illustrationInsertSignal: EditorProps['illustrationInsertSignal']
  documentReview: NonNullable<EditorProps['documentReview']>
  documentReviewNavigationTarget: ReviewFeedbackNavigationTarget | null
  toolNavigationIntent: ToolNavigationIntent | null
  readingTypography: EditorProps['readingTypography']
  loreEmpty: boolean
  loreItems?: readonly LoreItem[]
  referencePaneState?: WritingReferencePaneState
  referenceFileLoadStatus?: ReferenceFileLoadStatus
  onToggleAgent: () => void
  onCloseReview: () => void
  onOpenReviewFile: ChangeReviewProps['onOpenFile']
  onWorkspaceChanged: (paths: string[]) => void | Promise<void>
  onFeedbackCommentsChange: ChangeReviewProps['onFeedbackCommentsChange']
  onActivateTab: (tab: Tab) => void
  onCloseTab: (tab: Tab) => void
  onToggleTabPin: (tab: Tab) => void
  onMoveTab: (sourceKey: string, targetKey: string) => void
  onEditorFlushHandlerChange: (handler: EditorFlushHandler | null) => void
  onOpenLoreLibrary: () => void
  onReferenceFile?: (path: string) => void
  onReferenceLoreItem: LoreWorkspaceProps['onReferenceItem']
  onOpenReferenceTarget?: (target: WritingReferenceTarget) => void
  onNavigateReferenceHistory?: (direction: -1 | 1) => void
  onSwapReferenceWithPrimary?: (target: WritingReferenceTarget) => void | Promise<void>
  onCloseReferencePane?: () => void
  onRetryReferenceFile?: (path: string) => void
  onRegisterCenterWidthGetter?: (getter: (() => number) | null) => void
  onSelectFile: (path: string) => unknown
  onSaveCurrentFile: EditorProps['onSave']
  onQuoteSelection: (selection: TextSelection) => void
  onRevealChapter: EditorProps['onRevealChapter']
  onGenerateIllustration: EditorProps['onGenerateIllustration']
  emptyText: string
  emptyLoreTitle: string
  emptyLoreDescription: string
  emptyLoreAction: string
  onRequestWritingInit: () => void
}

export function WritingMainRoute({
  visible,
  loadingLabel,
  projectId,
  workspace,
  fileTree,
  activeReviewThreadID,
  activeReviewRequest,
  submittedReviewCommentIDs,
  isStreaming,
  selectedFile,
  agentVisible,
  tabs,
  activeTabKey,
  activeTab,
  subAgentConversation,
  summary,
  tabActions,
  fileDocument,
  fileDocuments,
  saveSignal,
  editorAutoSaveEnabled,
  editorAutoSaveDelayMs,
  editorSearchIntent,
  illustrationInsertSignal,
  documentReview,
  documentReviewNavigationTarget,
  toolNavigationIntent,
  readingTypography,
  loreEmpty,
  loreItems = [],
  referencePaneState = EMPTY_REFERENCE_PANE_STATE,
  referenceFileLoadStatus = 'idle',
  onToggleAgent,
  onCloseReview,
  onOpenReviewFile,
  onWorkspaceChanged,
  onFeedbackCommentsChange,
  onActivateTab,
  onCloseTab,
  onToggleTabPin,
  onMoveTab,
  onEditorFlushHandlerChange,
  onOpenLoreLibrary,
  onReferenceFile,
  onReferenceLoreItem,
  onOpenReferenceTarget,
  onNavigateReferenceHistory,
  onSwapReferenceWithPrimary,
  onCloseReferencePane,
  onRetryReferenceFile,
  onRegisterCenterWidthGetter,
  onSelectFile,
  onSaveCurrentFile,
  onQuoteSelection,
  onRevealChapter,
  onGenerateIllustration,
  emptyText,
  emptyLoreTitle,
  emptyLoreDescription,
  emptyLoreAction,
  onRequestWritingInit,
}: WritingMainRouteProps) {
  const isMobile = useIsMobile()
  const { t } = useTranslation()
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
  const quoteInAgent = useCallback((selection: TextSelection) => {
    onQuoteSelection(selection)
    showMobileWritingView('agent')
  }, [onQuoteSelection])
  const referenceInAgent = useCallback((id: string) => {
    onReferenceLoreItem?.(id)
    showMobileWritingView('agent')
  }, [onReferenceLoreItem])
  const toggleAgent = useCallback(() => {
    if (isMobile) showMobileWritingView('agent')
    else onToggleAgent()
  }, [isMobile, onToggleAgent])
  const referenceFileInAgent = useCallback((path: string) => {
    onReferenceFile?.(path)
    showMobileWritingView('agent')
  }, [onReferenceFile])
  const splitContainerRef = useRef<HTMLDivElement | null>(null)
  useEffect(() => {
    if (!onRegisterCenterWidthGetter) return
    onRegisterCenterWidthGetter(() => splitContainerRef.current?.getBoundingClientRect().width ?? 0)
    return () => onRegisterCenterWidthGetter(null)
  }, [onRegisterCenterWidthGetter])
  const splitPanelLayout = usePersistedPanelLayout({
    storageKey: 'nova-writing-split-horizontal',
    panelIds: ['writing-primary', 'writing-reference'],
  })
  const referencePaneOpen = referencePaneState.open
  const referenceTarget = currentReferenceTarget(referencePaneState)
  const referenceFileDocument = referenceTarget?.kind === 'file'
    ? (fileDocuments?.get(referenceTarget.path) ?? (fileDocument?.path === referenceTarget.path ? fileDocument : null))
    : null
  const validReferenceDocument = referenceFileDocument && referenceFileDocument.project_id === projectId
    ? referenceFileDocument
    : null
  const openTabInReference = useCallback((tab: Tab) => {
    if (tab.kind === 'file') onOpenReferenceTarget?.({ kind: 'file', path: tab.path })
  }, [onOpenReferenceTarget])
  const pinLoreToReference = useCallback((itemId: string) => {
    onOpenReferenceTarget?.({ kind: 'lore-item', itemId })
  }, [onOpenReferenceTarget])
  const reviewVisible = Boolean(activeReviewThreadID)
  const [primaryViewportHost] = useState(() => createStablePortalHost('relative flex h-full min-h-0 w-full min-w-0 flex-1 flex-col'))

  const primaryViewport = (
    <>
      {tabs.some(tab => tab.kind === 'lore') && (
        <RetainedWorkbenchRouteLayer visible={activeTab?.kind === 'lore'} loadingLabel={loadingLabel} retentionKey={projectId}>
          <LoreWorkspaceTab
            key={projectId}
            active={activeTab?.kind === 'lore'}
            projectId={projectId}
            documentReview={documentReview}
            navigationIntent={documentReviewNavigationTarget?.target.kind === 'lore_item' ? documentReviewNavigationTarget : null}
            toolNavigationIntent={toolNavigationIntent}
            onEditorFlushHandlerChange={onEditorFlushHandlerChange}
            onOpenLibrary={onOpenLoreLibrary}
            onReferenceItem={onReferenceLoreItem ? referenceInAgent : undefined}
          />
        </RetainedWorkbenchRouteLayer>
      )}
      {tabs.flatMap(tab => {
        if (tab.kind !== 'file') return []
        const document = fileDocuments?.get(tab.path) ?? (fileDocument?.path === tab.path ? fileDocument : null)
        if (!document || document.project_id !== projectId) return []
        const active = activeTab?.kind === 'file' && activeTab.path === tab.path
        const chapter = summary?.chapters?.find(chapter => chapter.path === tab.path)
        const nextChapterSummary = nextReadingChapter(readingOrder, tab.path)
        const previousChapterSummary = previousReadingChapter(readingOrder, tab.path)
        return <WorkbenchRouteLayer key={`${projectId}:${tab.path}`} visible={active} loadingLabel={loadingLabel}>
          {document.kind === 'image' ? (
            <StableImageFilePreview projectId={projectId} path={tab.path} revision={document.revision} />
          ) : document.kind === 'binary' ? (
            <StableProjectBinaryPreview />
          ) : workspaceFileKind(tab.path) !== 'markdown' ? (
            <StableWritingSourceEditor
              active={active}
              projectId={projectId}
              workspace={workspace}
              fileTree={fileTree}
              document={document}
              onSelectFile={onSelectFile}
              onSave={onSaveCurrentFile}
              onQuoteSelection={quoteInAgent}
              saveSignal={saveSignal}
              autoSaveEnabled={editorAutoSaveEnabled}
              autoSaveDelayMs={editorAutoSaveDelayMs}
              searchIntent={active ? editorSearchIntent : null}
              onFlushHandlerChange={onEditorFlushHandlerChange}
            />
          ) : (
            <StableWritingDocumentEditor
              active={active}
              projectId={projectId}
              fileName={tab.path}
              content={document.content ?? ''}
              revision={document.revision}
              onSave={onSaveCurrentFile}
              onQuoteSelection={quoteInAgent}
              saveSignal={saveSignal}
              autoSaveEnabled={editorAutoSaveEnabled}
              autoSaveDelayMs={editorAutoSaveDelayMs}
              chapterSummary={chapter}
              onRevealChapter={onRevealChapter}
              searchIntent={active ? editorSearchIntent : null}
              onGenerateIllustration={onGenerateIllustration}
              generateIllustrationDisabled={isStreaming || !chapter}
              illustrationInsertSignal={active ? illustrationInsertSignal : null}
              onFlushHandlerChange={onEditorFlushHandlerChange}
              documentReview={documentReview}
              documentReviewNavigationIntent={active && documentReviewNavigationTarget?.target.kind === 'workspace_file' && documentReviewNavigationTarget.target.id === tab.path ? documentReviewNavigationTarget : null}
              readingTypography={readingTypography}
              onPinLoreToReference={onOpenReferenceTarget ? pinLoreToReference : undefined}
              nextChapter={nextChapterSummary ? {
                path: nextChapterSummary.path,
                title: nextChapterSummary.display_title || nextChapterSummary.file_name || nextChapterSummary.path,
              } : null}
              onOpenNextChapter={openNextChapter}
              previousChapter={previousChapterSummary ? {
                path: previousChapterSummary.path,
                title: previousChapterSummary.display_title || previousChapterSummary.file_name || previousChapterSummary.path,
              } : null}
              onOpenPreviousChapter={openPreviousChapter}
              scrollToEdgeRequest={chapterEntryRequest?.path === tab.path ? {
                nonce: chapterEntryRequest.nonce,
                edge: chapterEntryRequest.edge,
              } : null}
            />
          )}
        </WorkbenchRouteLayer>
      })}
      {activeTab ? (
        activeTab.kind === 'subagent' ? (
          <AgentSubAgentSessionPanel
            chrome="tab"
            projectId={projectId}
            messages={subAgentConversation.messages}
            sessionKey={activeTab.sessionKey}
            onResolveAsk={subAgentConversation.onResolveAsk}
          />
        ) : null
      ) : isMobile ? (
        <Empty className="nova-mobile-writing-empty h-full overflow-y-auto">
          <EmptyHeader>
            <EmptyMedia variant="icon"><PenLine /></EmptyMedia>
            <EmptyTitle>{t(loreEmpty ? 'router.mobileEmptyIdeaTitle' : 'router.mobileEmptyContinueTitle')}</EmptyTitle>
            <EmptyDescription>{t(loreEmpty ? 'router.mobileEmptyIdeaDescription' : 'router.chooseFileMobile')}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            {loreEmpty && <Button size="lg" onClick={onRequestWritingInit}>{t('router.mobileEmptyStart')}<ArrowRight data-icon="inline-end" /></Button>}
            <Button variant={loreEmpty ? 'ghost' : 'default'} size="lg" onClick={() => window.dispatchEvent(new Event(MOBILE_PROJECT_OPEN_EVENT))}><FolderOpen data-icon="inline-start" />{t('router.mobileEmptyOpenFiles')}</Button>
          </EmptyContent>
        </Empty>
      ) : loreEmpty ? (
        <EmptyLoreGuide
          emptyText={emptyText}
          title={emptyLoreTitle}
          description={emptyLoreDescription}
          action={emptyLoreAction}
          onClick={onRequestWritingInit}
        />
      ) : (
        <div className="flex h-full items-center justify-center text-xs text-[var(--nova-text-muted)]">
          {emptyText}
        </div>
      )}
    </>
  )

  const referencePaneContent = referencePaneOpen && onOpenReferenceTarget && onNavigateReferenceHistory && onSwapReferenceWithPrimary && onCloseReferencePane ? (
    <StableWritingReferencePane
      projectId={projectId}
      state={referencePaneState}
      selectedFile={selectedFile}
      tabs={tabs}
      summary={summary}
      loreItems={loreItems}
      fileDocument={validReferenceDocument}
      fileLoadStatus={referenceFileLoadStatus}
      onOpenTarget={onOpenReferenceTarget}
      onNavigateHistory={onNavigateReferenceHistory}
      onSwapWithPrimary={onSwapReferenceWithPrimary}
      onClose={onCloseReferencePane}
      onRetryFileLoad={onRetryReferenceFile ?? (() => undefined)}
      onReferenceFile={onReferenceFile ? referenceFileInAgent : undefined}
      onReferenceLoreItem={onReferenceLoreItem ? referenceInAgent : undefined}
      hideCloseButton={isMobile}
    />
  ) : null

  const primaryViewportPortal = primaryViewportHost ? createPortal(primaryViewport, primaryViewportHost) : null
  const primaryViewportSlot = (
    <StablePortalSlot
      host={primaryViewportHost}
      fallback={primaryViewport}
      className="relative flex h-full min-h-0 w-full min-w-0 flex-1 flex-col"
    />
  )

  return (
    <WorkbenchRouteLayer visible={visible} loadingLabel={loadingLabel}>
      <div
        data-writing-content-layer="true"
        aria-hidden={reviewVisible}
        inert={reviewVisible}
        // Keep every tab-local overlay inside this base stacking context. Inert controls interaction,
        // but it does not stop a positioned close button from painting above the review surface.
        className={`absolute inset-0 z-0 flex min-h-0 flex-col ${reviewVisible ? 'pointer-events-none' : ''}`}
      >
        <>
          <StableTabController
            tabs={tabs}
            activeTabKey={activeTabKey}
            summary={summary}
            actions={isMobile ? undefined : tabActions}
            onActivateTab={onActivateTab}
            onCloseTab={onCloseTab}
            onTogglePin={onToggleTabPin}
            onMoveTab={onMoveTab}
            onOpenInReference={onOpenReferenceTarget ? openTabInReference : undefined}
          />
          {isMobile ? (
            <div ref={splitContainerRef} className="relative flex min-h-0 flex-1 flex-col">
              {primaryViewportSlot}
              <Sheet open={referencePaneOpen} onOpenChange={(open) => { if (!open) onCloseReferencePane?.() }}>
                <SheetContent side="right" className="w-[min(92vw,420px)] max-w-none gap-0 p-0">
                  <SheetTitle className="sr-only">{t('workbench.referencePane.title')}</SheetTitle>
                  {referencePaneContent}
                </SheetContent>
              </Sheet>
            </div>
          ) : (
            <div ref={splitContainerRef} className="relative flex min-h-0 flex-1">
              <PanelMotionGroup
                id="nova-writing-split-horizontal"
                orientation="horizontal"
                defaultLayout={referencePaneOpen ? splitPanelLayout.defaultLayout : undefined}
                onLayoutChanged={(layout) => {
                  if (referencePaneOpen) splitPanelLayout.persistUserLayout(layout)
                }}
                resizeTargetMinimumSize={{ coarse: 16, fine: 1 }}
                className="min-h-0 min-w-0 flex-1"
              >
                <Panel id="writing-primary" minSize="280px" className="relative flex min-h-0 min-w-0 flex-col">
                  {primaryViewportSlot}
                </Panel>
                <CollapsiblePanelSeparator
                  visible={referencePaneOpen}
                  aria-label={t('layout.resize.referencePane')}
                  className="nova-resize-handle nova-resize-divider nova-resize-divider-vertical relative z-30 -mx-1 w-2 shrink-0 touch-none cursor-col-resize select-none"
                  {...splitPanelLayout.resizeHandleIntentProps}
                />
                <CollapsibleResizablePanel
                  id="writing-reference"
                  visible={referencePaneOpen}
                  side="right"
                  defaultSize="360px"
                  initialExpandSize={resolvePanelInitialSize(splitPanelLayout.defaultLayout, 'writing-reference', '360px')}
                  minSize="260px"
                  maxSize="55%"
                  groupResizeBehavior="preserve-pixel-size"
                  className="min-w-0 border-l border-[var(--nova-border-soft)]"
                >
                  {referencePaneContent}
                </CollapsibleResizablePanel>
              </PanelMotionGroup>
            </div>
          )}
        </>
      </div>
      {activeReviewThreadID ? (
        <div data-change-review-layer="true" className="nova-change-review-layer absolute inset-0 z-10 min-h-0">
          <StableChangeReviewWorkspace
            projectId={projectId}
            threadID={activeReviewThreadID}
            scopeRequest={activeReviewRequest}
            disabled={isStreaming}
            selectedPath={selectedFile}
            agentVisible={agentVisible}
            onToggleAgent={toggleAgent}
            onClose={onCloseReview}
            onOpenFile={onOpenReviewFile}
            onWorkspaceChanged={onWorkspaceChanged}
            onFeedbackCommentsChange={onFeedbackCommentsChange}
            hiddenCommentIDs={submittedReviewCommentIDs}
          />
        </div>
      ) : null}
      {primaryViewportPortal}
    </WorkbenchRouteLayer>
  )
}

export function IdeWritingInfoActions({
  projectVisible,
  referencePaneOpen = false,
  aiVisible,
  onToggleProjectVisible,
  onToggleReferencePane,
  onToggleAgent,
}: {
  projectVisible: boolean
  referencePaneOpen?: boolean
  aiVisible: boolean
  onToggleProjectVisible: () => void
  onToggleReferencePane?: () => void
  onToggleAgent: () => void
}) {
  const { t } = useTranslation()
  const ProjectIcon = projectVisible ? PanelLeftClose : PanelLeftOpen
  const AgentIcon = aiVisible ? PanelRightClose : PanelRightOpen
  const projectLabel = projectVisible ? t('router.hideOutline') : t('router.showOutline')
  const referenceLabel = referencePaneOpen ? t('router.hideReferencePane') : t('router.showReferencePane')
  const agentLabel = aiVisible ? t('router.hideAgent') : t('router.showAgent')

  return (
    <>
      <button
        type="button"
        onClick={onToggleProjectVisible}
        aria-label={projectLabel}
        title={projectLabel}
        aria-pressed={projectVisible}
        className={`nova-nav-item flex h-7 w-7 items-center justify-center ${projectVisible ? 'is-active' : ''}`}
      >
        <ProjectIcon className="h-3.5 w-3.5" />
      </button>
      {onToggleReferencePane ? (
        <button
          type="button"
          data-testid="toggle-reference-pane"
          onClick={onToggleReferencePane}
          aria-label={referenceLabel}
          title={referenceLabel}
          aria-pressed={referencePaneOpen}
          className={`nova-nav-item flex h-7 w-7 items-center justify-center ${referencePaneOpen ? 'is-active' : ''}`}
        >
          <Columns2 className="h-3.5 w-3.5" />
        </button>
      ) : null}
      <button
        type="button"
        onClick={onToggleAgent}
        aria-label={agentLabel}
        title={agentLabel}
        aria-pressed={aiVisible}
        className={`nova-nav-item flex h-7 w-7 items-center justify-center ${aiVisible ? 'is-active' : ''}`}
      >
        <AgentIcon className="h-3.5 w-3.5" />
      </button>
    </>
  )
}

function EmptyLoreGuide({
  emptyText,
  title,
  description,
  action,
  onClick,
}: {
  emptyText: string
  title: string
  description: string
  action: string
  onClick: () => void
}) {
  return (
    <div className="flex h-full items-center justify-center px-6 text-center">
      <div className="flex max-w-md flex-col items-center gap-3 rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-6 py-5 shadow-[inset_0_1px_0_rgba(255,255,255,0.03)]">
        <Sparkles className="h-4 w-4 text-[var(--nova-text-muted)]" />
        <div className="space-y-1">
          <div className="text-xs text-[var(--nova-text-faint)]">{emptyText}</div>
          <div className="text-sm font-medium text-[var(--nova-text)]">{title}</div>
          <div className="text-xs leading-5 text-[var(--nova-text-faint)]">{description}</div>
        </div>
        <button
          type="button"
          className="nova-nav-item rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-1.5 text-xs text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]"
          onClick={onClick}
        >
          {action}
        </button>
      </div>
    </div>
  )
}
