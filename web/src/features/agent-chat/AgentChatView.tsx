import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { FolderPlus, FolderX } from 'lucide-react'
import type { WritingComposerSettingsController } from '@/components/Chat/AgentPanel'
import { AgentSubAgentSessionPanel, type AgentSubAgentSessionTarget } from '@/components/Chat/AgentSubAgentSessionPanel'
import { ToolNavigationProvider, useToolNavigation, type ToolNavigationIntent, type ToolNavigationTarget } from '@/components/Chat/tool-navigation'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { LoadingState } from '@/components/common/LoadingState'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import type { AdaptiveSurfaceControls } from '@/components/layout/adaptive-surface'
import { ResourceWorkspace } from '@/components/layout/resource-workspace'
import type { ReviewFeedbackBatch, ReviewFeedbackComment, ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import { workspaceChangeImpact, workspaceChangePaths, type WorkspaceChangeMetadata } from '@/features/changes/types'
import { useDocumentReview } from '@/features/document-review/use-document-review'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import { buildDevelopmentMessage, useProjectDevelopment } from '@/features/platform/development-context'
import { useIsMobile } from '@/hooks/useIsMobile'
import { useProjectFileEvents } from '@/hooks/useProjectFileEvents'
import { toast } from '@/lib/toast'
import { AgentChatConversationTab, type AgentChatConversationState } from './AgentChatConversationTab'
import { clearConversationState, publishConversationState, useConversationState } from './conversation-state-store'
import { AgentChatAddProjectDialog, AgentChatSessionHistoryDialog, RenameDialog } from './AgentChatDialogs'
import { AgentChatActivitySidebar, AgentChatSidebarToggle, type AgentChatActivitySidebarProps } from './AgentChatSidebar'
import { AgentChatProjectGroup, AgentChatTabDragContext, DESKTOP_SECONDARY_PANE_CONTROLS, type AgentChatPaneControls } from './AgentChatTabBar'
import { addAgentChatProject, archiveAgentChatProject, relinkAgentChatProject, renameAgentChatProject, selectAgentChatProjectDirectory, type AgentChatProject, type AgentChatSession } from './api'
import { writeAgentChatActiveSession } from './session-preferences'
import { createTabId, draftSessionTitle, emptyProjectTabState, persistSidebarVisible, readSidebarVisible, sessionKey, tabKey, tabsInGroup, type AgentChatProjectTabState } from './tab-state'
import { AGENT_CHAT_GROUP_IDS, type AgentChatDocumentReviewNavigation, type AgentChatGroupId, type AgentChatPageId, type AgentChatPageRenderContext, type AgentChatReviewRenderContext, type AgentChatReviewTab, type AgentChatSubAgentTab, type AgentChatTab } from './types'
import { useAgentChatWorkbench } from './use-agent-chat-workbench'
import './workspace-surface.css'

const FilesTab = lazy(() => import('@/features/files/FilesTab').then((m) => ({ default: m.FilesTab })))
const TerminalTabView = lazy(() => import('./terminal/TerminalTabView').then((m) => ({ default: m.TerminalTabView })))
const ProjectDevelopmentTools = lazy(() => import('@/features/platform/ProjectDevelopmentTools').then((m) => ({ default: m.ProjectDevelopmentTools })))
const noop = () => {}
const bumpMap = (m: ReadonlyMap<string, number>, id: string) => new Map(m).set(id, (m.get(id) ?? 0) + 1)
const oppositeOfConversationGroup = (s: AgentChatProjectTabState): AgentChatGroupId =>
  AGENT_CHAT_GROUP_IDS.find((g) => s.tabs.find((t) => t.id === s.activeTabIds[g])?.kind === 'agent') === 'primary' ? 'secondary' : 'primary'

interface AgentChatViewProps {
  visible?: boolean
  composerSettings: WritingComposerSettingsController; tellers: Teller[]; imagePresets: ImagePreset[]
  novaDir?: string; autoSaveEnabled?: boolean; autoSaveDelayMs?: number
  renderPage: (projectId: string, workspace: string, pageId: AgentChatPageId, context: AgentChatPageRenderContext) => ReactNode
  renderReview: (tab: AgentChatReviewTab, disabled: boolean, context: AgentChatReviewRenderContext) => ReactNode
  onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
  onBeforeCreateBook?: () => Promise<boolean>; onBookCreated?: (workspace: string) => void | Promise<void>; onBooksChange?: () => void | Promise<void>
  onWorkspaceChanged?: (projectId: string, workspace: string, paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
}

type ModalState =
  | { kind: 'renameProject'; project: AgentChatProject } | { kind: 'renameSession'; project: AgentChatProject; session: AgentChatSession }
  | { kind: 'deleteSession'; project: AgentChatProject; session: AgentChatSession } | { kind: 'archiveProject'; project: AgentChatProject }

/** User-level AgentChat workspace with per-project persisted tab layouts and independent runtimes. */
export function AgentChatView(props: AgentChatViewProps) {
  const { visible = true, composerSettings, tellers, imagePresets, novaDir = '', autoSaveEnabled = true, autoSaveDelayMs = 1200, renderPage, renderReview, onBeforeCreateBook, onBookCreated, onBooksChange, onWorkspaceChanged } = props
  const isPhone = useIsMobile()
  const { t } = useTranslation()
  const wb = useAgentChatWorkbench(props.onFlushHandlerChange, visible)

  const [expandedProjectId, setExpandedProjectId] = useState<string | null>(null)
  const [toolNavByProject, setToolNavByProject] = useState<Record<string, ToolNavigationIntent>>({})
  const [historyModal, setHistoryModal] = useState({ open: false, projectId: '' })
  const [addProjectOpen, setAddProjectOpen] = useState(false)
  const [modal, setModal] = useState<ModalState | null>(null)
  const [dirBusy, setDirBusy] = useState(false)
  const [refreshSignals, setRefreshSignals] = useState(() => ({ editor: new Map<string, number>(), tree: new Map<string, number>(), page: new Map<string, number>() }))
  const [docReviewNav, setDocReviewNav] = useState<AgentChatDocumentReviewNavigation | null>(null)
  const refs = useRef({ dirBusy: false, navNonce: 0, toolNavNonce: 0 })

  const activeProjectId = wb.workbench.activeProjectId
  const activeProject = wb.projects.find((p) => p.id === activeProjectId) ?? null
  const activeState = activeProject ? wb.workbench.projects[activeProject.id] ?? emptyProjectTabState() : null
  const secondaryVisible = Boolean(activeState?.secondaryVisible && tabsInGroup(activeState.tabs, 'secondary').length)
  const secondaryExpanded = secondaryVisible && !isPhone && activeState?.focusedGroup === 'secondary' && expandedProjectId === activeProjectId

  useEffect(() => { if (expandedProjectId !== activeProjectId || !secondaryVisible || isPhone || activeState?.focusedGroup === 'primary') setExpandedProjectId(null) }, [activeProjectId, expandedProjectId, secondaryVisible, isPhone, activeState?.focusedGroup])

  const handleWorkspaceChanged = useCallback(async (projectId: string, ws: string, paths: string[], meta: WorkspaceChangeMetadata) => {
    if (projectId) setRefreshSignals((cur) => ({
      editor: meta.origin !== 'files-tab' ? bumpMap(cur.editor, projectId) : cur.editor,
      tree: meta.origin !== 'files-tab' && meta.impact === 'structure' ? bumpMap(cur.tree, projectId) : cur.tree,
      page: meta.origin !== 'project-page' ? bumpMap(cur.page, projectId) : cur.page,
    }))
    await onWorkspaceChanged?.(projectId, ws, paths, meta)
  }, [onWorkspaceChanged])

  useProjectFileEvents(activeProjectId, async (e) => {
    if (activeProject && e.project_id === activeProject.id) await handleWorkspaceChanged(activeProject.id, e.workspace || activeProject.path, workspaceChangePaths(e), { impact: workspaceChangeImpact(e), origin: 'external' })
  })

  const openProjectFile = useCallback((projectID: string, path: string, preferredGroup: AgentChatGroupId) => {
    const p = wb.projectsRef.current.find((c) => c.id === projectID)
    if (p) wb.openProjectFiles(p, wb.workbenchRef.current.projects[projectID]?.tabs.find((tab) => tab.kind === 'files')?.group ?? preferredGroup, path)
  }, [wb.openProjectFiles, wb.projectsRef, wb.workbenchRef])

  const openToolTarget = useCallback((projectID: string, group: AgentChatGroupId, target: ToolNavigationTarget) => {
    const p = wb.projectsRef.current.find((c) => c.id === projectID)
    if (!p) return
    if (target.kind === 'workspace_file') { openProjectFile(projectID, target.path, group); return }
    if (target.kind === 'lore_item') { setToolNavByProject((cur) => ({ ...cur, [projectID]: { target, nonce: ++refs.current.toolNavNonce } })); wb.openProjectPage(p, group, 'lore') }
  }, [openProjectFile, wb.openProjectPage, wb.projectsRef])

  const openDocReviewFeedback = useCallback((projectID: string, selection: ReviewFeedbackSelection, comment: ReviewFeedbackComment) => {
    const res = comment.target
    const p = selection.source === 'document' && res?.id ? wb.projectsRef.current.find((c) => c.id === projectID && c.type === 'book') : undefined
    if (!p || !res?.id) return
    const pageId: AgentChatPageId = res.kind === 'lore_item' ? 'lore' : 'reader'
    const state = wb.workbenchRef.current.projects[p.id] ?? emptyProjectTabState()
    wb.openProjectPage(p, state.tabs.find((tab) => tab.kind === 'page' && tab.pageId === pageId)?.group ?? oppositeOfConversationGroup(state), pageId)
    setDocReviewNav({ projectId: p.id, commentID: comment.id, nonce: ++refs.current.navNonce, target: res.kind === 'lore_item' ? { kind: 'lore_item', id: res.id, field: 'content' } : { kind: 'workspace_file', id: res.id } })
  }, [wb.openProjectPage, wb.projectsRef, wb.workbenchRef])

  const handleConversationStateChange = useCallback((projectID: string, tabID: string, state: AgentChatConversationState) => {
    publishConversationState(tabKey(projectID, tabID), state)
  }, [])

  const chooseProjectDirectory = async (relinkTarget?: AgentChatProject) => {
    if (refs.current.dirBusy) return
    refs.current.dirBusy = true; setDirBusy(true)
    try {
      const sel = await selectAgentChatProjectDirectory(relinkTarget?.path)
      if (sel.canceled || !sel.path) return
      if (relinkTarget) { if (await wb.flushProjectDrafts(relinkTarget.id)) { await relinkAgentChatProject(relinkTarget.id, sel.path); await wb.refreshProjects() } }
      else { const added = await addAgentChatProject(sel.path); await wb.refreshProjects(); wb.selectProject(added.id) }
    } catch (error) {
      console.error('[AgentChatView] project directory selection failed', { action: relinkTarget ? 'relink' : 'add', projectID: relinkTarget?.id, error })
      toast.error(t(relinkTarget ? 'agentChat.project.relinkFailed' : 'agentChat.project.addFailed'), { description: error instanceof Error ? error.message : String(error) })
    } finally { refs.current.dirBusy = false; setDirBusy(false) }
  }

  const sidebarProps: AgentChatActivitySidebarProps = {
    projects: wb.projects, activitiesByProject: wb.activitiesByProject, loading: wb.projectsLoading, error: wb.projectsError, activeProjectId, projectDirectoryBusy: dirBusy,
    onSelectProject: (p) => wb.selectProject(p.id), onOpenActivity: wb.openSidebarActivity, onOpenSession: wb.openOrActivateSession,
    onRenameSession: (project, session) => setModal({ kind: 'renameSession', project, session }),
    onDeleteSession: (project, session) => setModal({ kind: 'deleteSession', project, session }),
    onCreateSession: (p, id) => { if (id === undefined) wb.openDraftSession(p); else void wb.openConfiguredSession(p, id) },
    onOpenHistory: (p) => setHistoryModal({ open: true, projectId: p?.id || activeProjectId }),
    onAddProject: () => setAddProjectOpen(true), onRenameProject: (project) => setModal({ kind: 'renameProject', project }),
    onRelinkProject: (project) => void chooseProjectDirectory(project), onArchiveProject: (project) => setModal({ kind: 'archiveProject', project }),
  }

  const tabHost = { wb, loadingLabel: t('router.loading'), composerSettings, tellers, imagePresets, autoSaveEnabled, autoSaveDelayMs, renderPage, renderReview, refreshSignals, docReviewNav, toolNavByProject, openProjectFile, openToolTarget, openDocReviewFeedback, handleWorkspaceChanged, handleConversationStateChange }

  const renderProjectLayers = (group: AgentChatGroupId, mobileControls: AgentChatPaneControls) => (
    <div className="relative h-full min-h-0">
      {wb.projects.map((project) => {
        const state = wb.workbench.projects[project.id] ?? emptyProjectTabState()
        const visible = project.id === activeProjectId && (group === 'primary' || isPhone || state.secondaryVisible)
        const groupEl = (
          <AgentChatProjectGroup
            project={project} state={state} group={group} paneVisible={group === 'primary' ? visible && !(secondaryExpanded && !mobileControls.isMobile) : visible}
            expanded={expandedProjectId === project.id} mobileControls={mobileControls} mountedTabKeys={wb.mountedTabKeys} terminalCommands={wb.terminalCommands} tabTitle={wb.tabTitle}
            actions={{
              onFocus: (target) => wb.focusGroup(project.id, target), onActivate: (target, tid) => wb.activateTab(project.id, target, tid),
              onClose: (ids) => { void wb.closeTabs(project.id, ids) }, onRename: (tid, title) => wb.renameTab(project.id, tid, title),
              onTogglePin: (tid) => wb.togglePinTab(project.id, tid), onMoveTab: (src, target, before) => wb.relocateTab(project.id, src, target, before),
              onNewAgentTab: (target) => wb.openDraftSession(project, target), onNewTerminalTab: (target, id, name) => wb.openTerminal(project, target, id, name),
              onOpenFiles: (target) => wb.openProjectFiles(project, target), onOpenPage: (target, pid) => wb.openProjectPage(project, target, pid),
              onShowSecondary: () => (mobileControls.isMobile ? mobileControls.openRight() : wb.showSecondaryPane(project.id)),
              onHideSecondary: () => (mobileControls.isMobile ? mobileControls.closePane() : wb.hideSecondaryPane(project.id)),
              onToggleExpanded: !isPhone && !mobileControls.isMobile ? () => { setExpandedProjectId((cur) => (cur === project.id ? null : project.id)); wb.focusGroup(project.id, 'secondary') } : undefined,
            }}
            renderTab={(tab, active) => <TabContent tab={tab} project={project} state={state} group={group} active={active} mobileControls={mobileControls} host={tabHost} />}
          />
        )
        return (
          <section key={project.id} hidden={!visible} aria-hidden={!visible} className="absolute inset-0 flex min-h-0 flex-col">
            {group === 'primary' ? (
              <>
                <ProjectDevelopmentToolsGate projectId={project.id} visible={visible} refreshSignal={refreshSignals.editor.get(project.id) ?? 0} beforeAction={() => wb.flushProjectDrafts(project.id)} onOpenFile={(path) => wb.openProjectFiles(project, 'secondary', path)} />
                <div className="min-h-0 flex-1">{groupEl}</div>
              </>
            ) : groupEl}
          </section>
        )
      })}
    </div>
  )

  const renameKind = modal?.kind === 'renameProject' || modal?.kind === 'renameSession' ? modal : null
  const confirmKind = modal?.kind === 'deleteSession' || modal?.kind === 'archiveProject' ? modal : null

  return (
    <>
      <AgentChatTabDragContext workbench={wb.workbench} onMoveTab={wb.relocateTab}>
        <AgentChatWorkspaceSurface
          sidebarProps={sidebarProps}
          secondaryPane={{
            focused: activeState?.focusedGroup === 'secondary', onFocus: (f) => { if (activeProject) wb.focusGroup(activeProject.id, f ? 'secondary' : 'primary') },
            available: Boolean(activeState && tabsInGroup(activeState.tabs, 'secondary').length), visible: secondaryVisible, expanded: secondaryExpanded,
            layoutKey: `nova-agent-chat-secondary-layout:v1:${activeProjectId || 'empty'}`,
            onOpen: () => { if (activeProject) wb.showSecondaryPane(activeProject.id) }, onClose: () => { if (activeProject) wb.hideSecondaryPane(activeProject.id) },
            content: renderProjectLayers('secondary', DESKTOP_SECONDARY_PANE_CONTROLS),
          }}
        >
          {(controls) => wb.projectsLoading ? <LoadingState label={t('router.loading')} layout="conversation" className="h-full min-h-0" />
            : activeProject?.status === 'missing' ? <EmptyState variant="page" icon={FolderX} title={t('agentChat.project.missing')} description={activeProject.path} action={{ label: t(dirBusy ? 'agentChat.project.selectingDirectory' : 'agentChat.project.relink'), onClick: () => void chooseProjectDirectory(activeProject) }} />
            : activeProject ? renderProjectLayers('primary', controls)
            : <EmptyState variant="page" icon={FolderPlus} title={t('agentChat.empty.noWorkspace')} action={{ label: t(dirBusy ? 'agentChat.project.selectingDirectory' : 'agentChat.project.add'), onClick: () => setAddProjectOpen(true) }} />}
        </AgentChatWorkspaceSurface>
      </AgentChatTabDragContext>

      <AgentChatAddProjectDialog
        open={addProjectOpen} novaDir={novaDir} imagePresets={imagePresets} defaultImagePresetId={composerSettings.values?.ide_image_preset_id || 'game-cg'}
        onOpenChange={setAddProjectOpen} onOpenDirectory={() => chooseProjectDirectory()} onBeforeCreateBook={onBeforeCreateBook} onBooksChange={onBooksChange ?? (() => undefined)}
        onBookCreated={async (ws, pid) => { const created = (await wb.refreshProjects())?.find((p) => p.id === pid || p.path === ws); if (created) wb.selectProject(created.id); await Promise.resolve(onBookCreated?.(ws)) }}
      />
      <AgentChatSessionHistoryDialog
        open={historyModal.open} projects={wb.projects} currentProjectId={activeProjectId} initialProjectId={historyModal.projectId}
        onOpenChange={(open) => setHistoryModal((cur) => ({ ...cur, open }))} onOpenSession={wb.openHistorySession}
        onRenameSession={(item, title) => wb.renameSession(item.project_id, item.session, title)} onDeleteSession={(item) => wb.deleteSession(item.project_id, item.session)}
      />
      <RenameDialog
        open={Boolean(renameKind)} initialValue={renameKind?.kind === 'renameProject' ? (renameKind.project.name || renameKind.project.path) : (renameKind?.session.title || '')}
        title={t(renameKind?.kind === 'renameProject' ? 'agentChat.project.renameTitle' : 'chat.renameSession')}
        description={t(renameKind?.kind === 'renameProject' ? 'agentChat.project.renameDescription' : 'agentChat.sidebar.renameSessionDescription')}
        label={t(renameKind?.kind === 'renameProject' ? 'agentChat.project.name' : 'chat.sessionTitle')}
        requiredMessage={t(renameKind?.kind === 'renameProject' ? 'agentChat.project.nameRequired' : 'agentChat.sidebar.sessionTitleRequired')}
        inputId={renameKind?.kind === 'renameProject' ? 'agent-chat-project-name' : 'agent-chat-session-title'}
        onOpenChange={(open) => { if (!open) setModal(null) }}
        onRename={async (value) => { if (!renameKind) return; if (renameKind.kind === 'renameProject') { await renameAgentChatProject(renameKind.project.id, value); await wb.refreshProjects() } else await wb.renameSession(renameKind.project.id, renameKind.session, value) }}
      />
      <ConfirmDialog
        open={Boolean(confirmKind)} onOpenChange={(open) => { if (!open) setModal(null) }} tone="danger"
        title={t(confirmKind?.kind === 'archiveProject' ? 'agentChat.project.archiveTitle' : 'agentChat.sidebar.deleteTitle')}
        description={confirmKind?.kind === 'archiveProject' ? t('agentChat.project.archiveDescription', { name: confirmKind.project.name || confirmKind.project.path }) : t('agentChat.sidebar.deleteDescription', { title: confirmKind?.kind === 'deleteSession' ? (confirmKind.session.title || t('chat.untitledSession')) : '' })}
        confirmLabel={t(confirmKind?.kind === 'archiveProject' ? 'agentChat.project.archive' : 'common.delete')}
        pendingLabel={confirmKind?.kind === 'archiveProject' ? t('agentChat.project.archiving') : undefined}
        detailContent={confirmKind?.kind === 'archiveProject' ? <div className="truncate rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-2 text-xs text-[var(--nova-text-faint)]">{confirmKind.project.path}</div> : null}
        onConfirm={async () => {
          if (!confirmKind) return false
          if (confirmKind.kind === 'deleteSession') { await wb.deleteSession(confirmKind.project.id, confirmKind.session); setModal(null); return true }
          if (!(await wb.flushProjectDrafts(confirmKind.project.id))) return false
          await archiveAgentChatProject(confirmKind.project.id); wb.bumpRefreshSeq()
          wb.applyReconciledProjects(wb.projectsRef.current.filter((p) => p.id !== confirmKind.project.id))
          return true
        }}
      />
    </>
  )
}

/** Keeps sidebar visibility state outside the live conversation tree. */
function AgentChatWorkspaceSurface({ sidebarProps, secondaryPane, children }: {
  sidebarProps: AgentChatActivitySidebarProps
  secondaryPane: { available: boolean; focused: boolean; onFocus: (f: boolean) => void; content: ReactNode; visible: boolean; expanded: boolean; layoutKey: string; onOpen: () => void; onClose: () => void }
  children: ReactNode | ((controls: AdaptiveSurfaceControls) => ReactNode)
}) {
  const { t } = useTranslation()
  const [sidebarVisible, setSidebarVisible] = useState(readSidebarVisible)
  const toggleSidebar = useCallback(() => setSidebarVisible((v) => !v), [])
  useEffect(() => { persistSidebarVisible(sidebarVisible) }, [sidebarVisible])
  const sidebar = useMemo(() => <AgentChatActivitySidebar {...sidebarProps} />, [sidebarProps])
  return (
    <div className="h-full min-h-0" data-agent-chat-surface data-sidebar-visible={sidebarVisible} data-secondary-expanded={secondaryPane.expanded && secondaryPane.visible}>
      <ResourceWorkspace
        title={t('workbench.activity.agentchat')} className="h-full min-h-0" collapseAt={720}
        secondaryView={{ available: secondaryPane.available, open: secondaryPane.focused, onOpenChange: secondaryPane.onFocus, returnToContentOnSelection: false, label: t('workbench.mobile.secondary') }}
        contentViews={{ value: 'content', items: [{ value: 'content', label: t('workbench.mobile.primary') }], onValueChange: () => {} }}
        desktopOverlay={<AgentChatSidebarToggle visible={sidebarVisible} onToggle={toggleSidebar} tree={sidebarProps} />}
        leftResize={{ layoutKey: 'nova-agent-chat-activity-layout', label: t('layout.resize.sidebar'), defaultSize: '260px', minSize: '200px', maxSize: '36%', mainMinSize: '320px' }}
        left={{ id: 'agent-chat-activity', side: 'left', title: t('agentChat.sidebar.projects'), content: sidebar, desktopClassName: 'h-full min-h-0 min-w-0', desktopVisible: sidebarVisible }}
        rightExpanded={secondaryPane.expanded}
        rightResize={{ layoutKey: secondaryPane.layoutKey, label: t('agentChat.tabs.resizeSplit'), defaultSize: '66%', minSize: '280px', maxSize: '75%', mainMinSize: '360px' }}
        right={{ id: 'agent-chat-secondary', side: 'right', title: t('agentChat.tabs.secondaryWorkspace'), content: secondaryPane.content, desktopClassName: 'h-full min-h-0 min-w-0', desktopVisible: secondaryPane.visible, onOpen: secondaryPane.onOpen, onClose: secondaryPane.onClose }}
      >{children}</ResourceWorkspace>
    </div>
  )
}

function TabContent({ tab, project, state, group, active, mobileControls, host }: {
  tab: AgentChatTab; project: AgentChatProject; state: AgentChatProjectTabState; group: AgentChatGroupId; active: boolean; mobileControls: AgentChatPaneControls
  host: {
    wb: ReturnType<typeof useAgentChatWorkbench>; loadingLabel: string; composerSettings: WritingComposerSettingsController; tellers: Teller[]; imagePresets: ImagePreset[]
    autoSaveEnabled: boolean; autoSaveDelayMs: number; renderPage: AgentChatViewProps['renderPage']; renderReview: AgentChatViewProps['renderReview']
    refreshSignals: { editor: ReadonlyMap<string, number>; tree: ReadonlyMap<string, number>; page: ReadonlyMap<string, number> }
    docReviewNav: AgentChatDocumentReviewNavigation | null; toolNavByProject: Record<string, ToolNavigationIntent>
    openProjectFile: (pid: string, path: string, g: AgentChatGroupId) => void; openToolTarget: (pid: string, g: AgentChatGroupId, t: ToolNavigationTarget) => void
    openDocReviewFeedback: (pid: string, sel: ReviewFeedbackSelection, c: ReviewFeedbackComment) => void
    handleWorkspaceChanged: (pid: string, ws: string, paths: string[], meta: WorkspaceChangeMetadata) => void | Promise<void>
    handleConversationStateChange: (pid: string, tid: string, s: AgentChatConversationState) => void
  }
}) {
  const { wb } = host
  const dev = useProjectDevelopment(tab.projectId, tab.kind === 'agent' && active)
  const messageTransform = useCallback((msg: string) => (dev.source ? buildDevelopmentMessage(msg, dev.source, dev.feedback) : msg), [dev.source, dev.feedback])
  useEffect(() => { if (active && tab.kind === 'agent' && !tab.draft) writeAgentChatActiveSession(tab.projectId, tab.sessionId) }, [active, tab])
  useEffect(() => {
    if (tab.kind !== 'agent') return
    const key = tabKey(tab.projectId, tab.id)
    return () => clearConversationState(key)
  }, [tab.id, tab.kind, tab.projectId])

  const docReview = useDocumentReview({ projectId: project.type === 'book' && (tab.kind === 'agent' || tab.kind === 'page') ? tab.projectId : '', agentVisible: true, onShowAgent: noop })
  const docReviewController = useMemo(() => ({ comments: docReview.visibleComments, onCreate: docReview.addComment, onUpdate: docReview.editComment, onDelete: docReview.removeComment }), [docReview.addComment, docReview.editComment, docReview.removeComment, docReview.visibleComments])
  const reviewFeedback = useMemo<ReviewFeedbackBatch | null>(() => (docReview.feedback ? [docReview.feedback] : null), [docReview.feedback])
  const handleFlush = useCallback((h: EditorFlushHandler | null) => wb.registerTabFlushHandler(tab.projectId, tab.id, h), [tab.id, tab.projectId, wb.registerTabFlushHandler])
  const handleWorkspace = useCallback((ws: string, paths: string[], meta: WorkspaceChangeMetadata) => host.handleWorkspaceChanged(tab.projectId, ws, paths, meta), [host.handleWorkspaceChanged, tab.projectId])
  const handleConvState = useCallback((s: AgentChatConversationState) => host.handleConversationStateChange(tab.projectId, tab.id, s), [host.handleConversationStateChange, tab.id, tab.projectId])
  const parentToolNav = useToolNavigation()
  const toolNav = useMemo(() => ({
    workspace: tab.workspace,
    open: (target: ToolNavigationTarget) => (target.kind === 'config_resource' && target.resource === 'agent_profile' ? parentToolNav?.open(target) : host.openToolTarget(tab.projectId, tab.group, target)),
  }), [host.openToolTarget, parentToolNav, tab.group, tab.projectId, tab.workspace])

  switch (tab.kind) {
    case 'agent': {
      const isBook = project.type === 'book'; const conv = project.sessions.find((s) => s.id === tab.sessionId); const bindKey = sessionKey(tab.projectId, tab.sessionId)
      const subTab = state.tabs.find((c): c is AgentChatSubAgentTab => c.kind === 'subagent' && c.parentTabId === tab.id)
      const activeSubAgent = subTab && state.activeTabIds[subTab.group] === subTab.id ? { parentSessionId: subTab.parentSessionId, sessionKey: subTab.sessionKey, name: subTab.title } : null
      return (
        <ToolNavigationProvider value={toolNav}>
          <AgentChatConversationTab
            projectId={tab.projectId} projectType={project.type} workspace={tab.workspace} sessionId={tab.sessionId} draft={tab.draft} active={active}
            syncRevision={`${conv?.updated_at ?? ''}:${conv?.message_count ?? 0}:${conv?.running ? 'running' : 'idle'}:${wb.syncSignals.get(bindKey) ?? 0}`}
            pendingAction={dev.isPending ? undefined : wb.pendingActions.get(bindKey)} onPendingActionConsumed={() => wb.consumePendingAction(bindKey)}
            messageTransform={messageTransform} quickPromptScope={dev.source ? 'extensions' : undefined} composerSettings={host.composerSettings} tellers={host.tellers} imagePresets={host.imagePresets}
            reviewFeedback={isBook ? reviewFeedback : null}
            onReviewFeedbackOpen={isBook ? (sel, c) => host.openDocReviewFeedback(tab.projectId, sel, c) : undefined}
            onReviewFeedbackRemove={isBook ? (_sel, id) => docReview.removeFeedback(id) : undefined}
            onReviewFeedbackSubmitted={isBook ? (b) => b.forEach(docReview.submitFeedback) : undefined}
            onReviewFeedbackSubmissionFailed={isBook ? (b) => b.forEach(docReview.restoreFeedback) : undefined}
            onOpenChangeReview={isBook ? (threadID, groupID) => wb.openTab({ kind: 'review', id: createTabId('review'), projectId: tab.projectId, workspace: tab.workspace, group: oppositeOfConversationGroup(wb.workbenchRef.current.projects[tab.projectId] ?? emptyProjectTabState()), threadID, groupID: groupID || undefined }) : undefined}
            onWorkspaceChanged={handleWorkspace} onRunningChange={wb.handleRunningChange} onConversationStateChange={handleConvState} activeSubAgentSession={activeSubAgent}
            onDraftCommitted={(msg) => { wb.patchProjectTabs(project.id, (t) => (t.id === tab.id && t.kind === 'agent' && t.draft ? { ...t, draft: undefined, pendingTitle: draftSessionTitle(msg) } : t)); void wb.refreshProjects() }}
            onCreateSession={(_title, id) => (id === undefined ? wb.openDraftSession(project, group) : wb.openConfiguredSession(project, id, group))}
            onBranchSession={(s) => { wb.setProjects((cur) => cur.map((c) => (c.id !== project.id ? c : { ...c, total: c.sessions.some((x) => x.id === s.id) ? c.total : c.total + 1, sessions: [s, ...c.sessions.filter((x) => x.id !== s.id)] }))); wb.openSessionTab(project, s, group); void wb.refreshProjects() }}
            onSubAgentSessionOpen={(target: AgentSubAgentSessionTarget) => {
              if (target.parentSessionId !== tab.sessionId) return
              wb.openTab({ kind: 'subagent', id: createTabId('subagent'), projectId: tab.projectId, workspace: tab.workspace, group: tab.group === 'primary' ? 'secondary' : 'primary', parentTabId: tab.id, parentSessionId: target.parentSessionId, sessionKey: target.sessionKey, title: target.name })
              if (mobileControls.isMobile) { if (tab.group === 'primary') mobileControls.openRight(); else mobileControls.closePane() }
            }}
          />
        </ToolNavigationProvider>
      )
    }
    case 'subagent':
      return <SubscribedAgentSubAgentTab parentKey={tabKey(project.id, tab.parentTabId)} projectId={tab.projectId} sessionKey={tab.sessionKey} />
    case 'terminal':
      return (
        <Suspense fallback={<LoadingState label={host.loadingLabel} variant="panel" className="h-full min-h-0" />}>
          <TerminalTabView tab={tab} active={active} onSessionEstablished={(id, s) => wb.bindTerminalSession(project.id, id, s)} onTitleChange={(id, title) => wb.updateTerminalTitle(project.id, id, title)} onStatusChange={wb.handleTerminalStatusChange} />
        </Suspense>
      )
    case 'files':
      return (
        <Suspense fallback={<LoadingState label={host.loadingLabel} variant="panel" className="h-full min-h-0" />}>
          <FilesTab projectId={tab.projectId} workspace={tab.workspace} selectedPath={tab.selectedPath ?? null} autoSaveEnabled={host.autoSaveEnabled} autoSaveDelayMs={host.autoSaveDelayMs}
            editorRefreshSignal={host.refreshSignals.editor.get(project.id) ?? 0} treeRefreshSignal={host.refreshSignals.tree.get(project.id) ?? 0}
            onSelectedPathChange={(path) => wb.patchProjectTabs(tab.projectId, (t) => (t.id === tab.id && t.kind === 'files' ? { ...t, selectedPath: path || undefined } : t))}
            onFlushHandlerChange={handleFlush} onWorkspaceChanged={handleWorkspace} />
        </Suspense>
      )
    case 'page':
      return (
        <ToolNavigationProvider value={toolNav}>
          {host.renderPage(tab.projectId, tab.workspace, tab.pageId, {
            projectType: project.type, navigationIntent: host.docReviewNav?.projectId === tab.projectId ? host.docReviewNav : null,
            toolNavigationIntent: host.toolNavByProject[tab.projectId] || null, documentReview: docReviewController,
            refreshSignal: host.refreshSignals.page.get(project.id) ?? 0, onFlushHandlerChange: handleFlush,
            openPage: (pageId) => wb.openProjectPage(project, tab.group, pageId), onWorkspaceChanged: (paths, meta) => host.handleWorkspaceChanged(tab.projectId, tab.workspace, paths, meta),
          })}
        </ToolNavigationProvider>
      )
    case 'review':
      return <>{host.renderReview(tab, project.sessions.some((s) => wb.isSessionRunning(project, s)), { openFile: (path) => host.openProjectFile(tab.projectId, path, tab.group), onWorkspaceChanged: (paths) => host.handleWorkspaceChanged(tab.projectId, tab.workspace, paths, { impact: 'structure', origin: 'external' }) })}</>
  }
}

function SubscribedAgentSubAgentTab({ parentKey, projectId, sessionKey }: { parentKey: string; projectId: string; sessionKey: string }) {
  const parent = useConversationState(parentKey)
  return <AgentSubAgentSessionPanel chrome="tab" projectId={projectId} messages={parent.messages} sessionKey={sessionKey} onResolveAsk={parent.onResolveAsk} />
}

/** Loads the heavy extension development toolchain only when the project has an active development source. */
function ProjectDevelopmentToolsGate(props: { projectId: string; visible: boolean; refreshSignal: number; beforeAction: () => Promise<boolean>; onOpenFile: (path: string) => void }) {
  const { source } = useProjectDevelopment(props.projectId, props.visible)
  if (!source) return null
  return (
    <Suspense fallback={<div aria-hidden="true" className="h-9 shrink-0 border-b border-[var(--nova-border)] bg-[var(--nova-surface)]" />}>
      <ProjectDevelopmentTools {...props} />
    </Suspense>
  )
}
