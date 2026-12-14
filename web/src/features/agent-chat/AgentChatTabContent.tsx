import { lazy, Suspense, useCallback, useEffect, useMemo, type ReactNode } from 'react'
import type { AgentPanelProps, WritingComposerSettingsController } from '@/components/Chat/AgentPanel'
import { AgentSubAgentSessionPanel, type AgentSubAgentSessionTarget } from '@/components/Chat/AgentSubAgentSessionPanel'
import { ToolNavigationProvider, useToolNavigation, type ToolNavigationIntent, type ToolNavigationTarget } from '@/components/Chat/tool-navigation'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import type { ReviewFeedbackBatch, ReviewFeedbackComment, ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import type { WorkspaceChangeMetadata } from '@/features/changes/types'
import { useDocumentReview } from '@/features/document-review/use-document-review'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import { buildDevelopmentMessage, useProjectDevelopment } from '@/features/platform/development-context'
import type { AgentChatProjectType, AgentChatSession } from './api'
import { AgentChatConversationTab, type AgentChatConversationState, type AgentChatPendingAction } from './AgentChatConversationTab'
import { writeAgentChatActiveSession } from './session-preferences'
import { tabGroup } from './tab-state'
import { TerminalTabView, type AgentChatTerminalStatus } from './terminal/TerminalTabView'
import type { TerminalSessionInfo } from './terminal/api'
import type {
  AgentChatAgentTab, AgentChatDocumentReviewNavigation, AgentChatGroupId, AgentChatPageId,
  AgentChatPageRenderContext, AgentChatReviewRenderContext, AgentChatReviewTab, AgentChatTab,
} from './types'

const FilesTab = lazy(() => import('@/features/files/FilesTab').then((m) => ({ default: m.FilesTab })))
const noop = () => {}

interface AgentChatTabContentProps {
  tab: AgentChatTab
  projectType: AgentChatProjectType
  active: boolean
  running: boolean
  conversationSyncRevision: string
  pendingAction?: AgentChatPendingAction
  onPendingActionConsumed?: (id: string) => void
  conversationState?: AgentChatConversationState
  activeSubAgentSession?: AgentSubAgentSessionTarget | null
  composerSettings: WritingComposerSettingsController
  tellers: Teller[]
  imagePresets: ImagePreset[]
  autoSaveEnabled: boolean
  autoSaveDelayMs: number
  filesEditorRefreshSignal: number
  filesTreeRefreshSignal: number
  projectPageRefreshSignal: number
  renderPage: (projectId: string, workspace: string, pageId: AgentChatPageId, context: AgentChatPageRenderContext) => ReactNode
  renderReview: (tab: AgentChatReviewTab, disabled: boolean, context: AgentChatReviewRenderContext) => ReactNode
  navigationIntent: AgentChatDocumentReviewNavigation | null
  toolNavigationIntent: ToolNavigationIntent | null
  onDocumentReviewFeedbackOpen: (projectId: string, selection: ReviewFeedbackSelection, comment: ReviewFeedbackComment) => void
  onOpenPage: (projectID: string, group: AgentChatGroupId, pageId: AgentChatPageId) => void
  onFlushHandlerChange: (projectID: string, tabId: string, handler: EditorFlushHandler | null) => void
  onFilesSelectedPathChange: (projectID: string, tabId: string, path: string | null) => void
  onOpenProjectFile: (projectID: string, path: string, group: AgentChatGroupId) => void
  onOpenToolTarget: (projectID: string, group: AgentChatGroupId, target: ToolNavigationTarget) => void
  onOpenChangeReview: (projectID: string, workspace: string, reviewThreadID: string, groupID: string) => void
  onWorkspaceChanged?: (projectId: string, workspace: string, paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
  onRunningChange: (projectID: string, sessionId: string, running: boolean | null) => void
  onConversationStateChange: (projectID: string, tabId: string, state: AgentChatConversationState) => void
  onOpenSubAgentSession: (parentTab: AgentChatAgentTab, target: AgentSubAgentSessionTarget) => void
  onDraftCommitted: (message: string) => void
  onCreateSession: AgentPanelProps['onCreateSession']
  onBranchSession: (session: AgentChatSession) => void
  onTerminalSessionEstablished: (tabId: string, session: TerminalSessionInfo) => boolean
  onTerminalTitleChange: (tabId: string, title: string) => void
  onTerminalStatusChange: (tabId: string, status: AgentChatTerminalStatus | null) => void
}

/** Maps a tab record onto its independent, persistently mounted runtime surface. */
export function AgentChatTabContent(props: AgentChatTabContentProps) {
  const {
    tab, projectType, active, running, onDocumentReviewFeedbackOpen, onOpenPage, onFlushHandlerChange,
    onOpenToolTarget, onWorkspaceChanged, onConversationStateChange, onOpenSubAgentSession,
  } = props
  const development = useProjectDevelopment(tab.projectId, tab.kind === 'agent' && active)
  const messageTransform = useCallback(
    (msg: string) => (development.source ? buildDevelopmentMessage(msg, development.source, development.feedback) : msg),
    [development.source, development.feedback],
  )
  useEffect(() => {
    if (active && tab.kind === 'agent' && !tab.draft) writeAgentChatActiveSession(tab.projectId, tab.sessionId)
  }, [active, tab])

  const docReview = useDocumentReview({
    projectId: projectType === 'book' && (tab.kind === 'agent' || tab.kind === 'page') ? tab.projectId : '',
    agentVisible: true,
    onShowAgent: noop,
  })
  const docReviewController = useMemo(
    () => ({ comments: docReview.visibleComments, onCreate: docReview.addComment, onUpdate: docReview.editComment, onDelete: docReview.removeComment }),
    [docReview.addComment, docReview.editComment, docReview.removeComment, docReview.visibleComments],
  )
  const reviewFeedback = useMemo<ReviewFeedbackBatch | null>(() => (docReview.feedback ? [docReview.feedback] : null), [docReview.feedback])
  const handleFeedbackOpen = useCallback((sel: ReviewFeedbackSelection, c: ReviewFeedbackComment) => onDocumentReviewFeedbackOpen(tab.projectId, sel, c), [onDocumentReviewFeedbackOpen, tab.projectId])
  const removeFeedback = useCallback((_sel: ReviewFeedbackSelection, id: string) => docReview.removeFeedback(id), [docReview.removeFeedback])
  const submitFeedback = useCallback((batch: ReviewFeedbackBatch) => batch.forEach(docReview.submitFeedback), [docReview.submitFeedback])
  const restoreFeedback = useCallback((batch: ReviewFeedbackBatch) => batch.forEach(docReview.restoreFeedback), [docReview.restoreFeedback])
  const handleFlushChange = useCallback((h: EditorFlushHandler | null) => onFlushHandlerChange(tab.projectId, tab.id, h), [onFlushHandlerChange, tab.id, tab.projectId])
  const openPage = useCallback((pageId: AgentChatPageId) => onOpenPage(tab.projectId, tabGroup(tab), pageId), [onOpenPage, tab.group, tab.projectId])
  const handleWorkspaceChange = useCallback((ws: string, paths: string[], meta: WorkspaceChangeMetadata) => onWorkspaceChanged?.(tab.projectId, ws, paths, meta), [onWorkspaceChanged, tab.projectId])
  const parentToolNav = useToolNavigation()
  const toolNavigation = useMemo(() => ({
    workspace: tab.workspace,
    open: (target: ToolNavigationTarget) => target.kind === 'config_resource' && target.resource === 'agent_profile'
      ? parentToolNav?.open(target)
      : onOpenToolTarget(tab.projectId, tabGroup(tab), target),
  }), [onOpenToolTarget, parentToolNav, tab.group, tab.projectId, tab.workspace])
  const handleConvStateChange = useCallback((state: AgentChatConversationState) => onConversationStateChange(tab.projectId, tab.id, state), [onConversationStateChange, tab.id, tab.projectId])
  const handleOpenSubAgent = useCallback((target: AgentSubAgentSessionTarget) => { if (tab.kind === 'agent') onOpenSubAgentSession(tab, target) }, [onOpenSubAgentSession, tab])

  switch (tab.kind) {
    case 'agent': {
      const isBook = projectType === 'book'
      return (
        <ToolNavigationProvider value={toolNavigation}>
          <AgentChatConversationTab
            onCreateSession={props.onCreateSession} onBranchSession={props.onBranchSession}
            projectId={tab.projectId} projectType={projectType} workspace={tab.workspace} sessionId={tab.sessionId}
            syncRevision={props.conversationSyncRevision} pendingAction={development.isPending ? undefined : props.pendingAction}
            onPendingActionConsumed={props.onPendingActionConsumed} messageTransform={messageTransform}
            quickPromptScope={development.source ? 'extensions' : undefined} draft={tab.draft} active={active}
            composerSettings={props.composerSettings} tellers={props.tellers} imagePresets={props.imagePresets}
            reviewFeedback={isBook ? reviewFeedback : null}
            onReviewFeedbackOpen={isBook ? handleFeedbackOpen : undefined}
            onReviewFeedbackRemove={isBook ? removeFeedback : undefined}
            onReviewFeedbackSubmitted={isBook ? submitFeedback : undefined}
            onReviewFeedbackSubmissionFailed={isBook ? restoreFeedback : undefined}
            onOpenChangeReview={isBook ? (threadID, groupID) => props.onOpenChangeReview(tab.projectId, tab.workspace, threadID, groupID) : undefined}
            onWorkspaceChanged={handleWorkspaceChange} onRunningChange={props.onRunningChange} onDraftCommitted={props.onDraftCommitted}
            onConversationStateChange={handleConvStateChange} activeSubAgentSession={props.activeSubAgentSession} onSubAgentSessionOpen={handleOpenSubAgent}
          />
        </ToolNavigationProvider>
      )
    }
    case 'subagent':
      return <AgentSubAgentSessionPanel chrome="tab" projectId={tab.projectId} messages={props.conversationState?.messages ?? []} sessionKey={tab.sessionKey} onResolveAsk={props.conversationState?.onResolveAsk} />
    case 'terminal':
      return <TerminalTabView tab={tab} active={active} onSessionEstablished={props.onTerminalSessionEstablished} onTitleChange={props.onTerminalTitleChange} onStatusChange={props.onTerminalStatusChange} />
    case 'files':
      return (
        <Suspense fallback={<div className="flex h-full items-center justify-center text-xs text-[var(--nova-text-muted)]">…</div>}>
          <FilesTab
            projectId={tab.projectId} workspace={tab.workspace} selectedPath={tab.selectedPath ?? null}
            autoSaveEnabled={props.autoSaveEnabled} autoSaveDelayMs={props.autoSaveDelayMs}
            editorRefreshSignal={props.filesEditorRefreshSignal} treeRefreshSignal={props.filesTreeRefreshSignal}
            onSelectedPathChange={(path) => props.onFilesSelectedPathChange(tab.projectId, tab.id, path)}
            onFlushHandlerChange={handleFlushChange} onWorkspaceChanged={handleWorkspaceChange}
          />
        </Suspense>
      )
    case 'page':
      return (
        <ToolNavigationProvider value={toolNavigation}>
          {props.renderPage(tab.projectId, tab.workspace, tab.pageId, {
            projectType, navigationIntent: props.navigationIntent, toolNavigationIntent: props.toolNavigationIntent,
            documentReview: docReviewController, refreshSignal: props.projectPageRefreshSignal,
            onFlushHandlerChange: handleFlushChange, openPage,
            onWorkspaceChanged: (paths, meta) => onWorkspaceChanged?.(tab.projectId, tab.workspace, paths, meta),
          })}
        </ToolNavigationProvider>
      )
    case 'review':
      return <>{props.renderReview(tab, running, {
        openFile: (path) => props.onOpenProjectFile(tab.projectId, path, tabGroup(tab)),
        onWorkspaceChanged: (paths) => onWorkspaceChanged?.(tab.projectId, tab.workspace, paths, { impact: 'structure', origin: 'external' }),
      })}</>
  }
}
