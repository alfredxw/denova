import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import { ArrowLeft, BookMarked, PanelRightClose, PanelRightOpen } from 'lucide-react'
import { WRITING_COMPOSER_SETTING_DEFAULTS, type AgentPanelProps } from '@/components/Chat/AgentPanel'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { LoadingState } from '@/components/common/LoadingState'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, PanelMotionGroup } from '@/components/layout/panel-motion'
import { resolvePanelInitialSize, usePersistedPanelLayout } from '@/components/layout/use-persisted-panel-layout'
import { Button } from '@/components/ui/button'
import type { AgentChatConversationState } from '@/features/agent-chat/AgentChatConversationTab'
import { getAgentChatProjects, type AgentChatProject } from '@/features/agent-chat/api'
import { WritingAgentWorkspace } from '@/features/agent-chat/WritingAgentWorkspace'
import type { DocumentReviewNavigationIntent } from '@/features/document-review/controller'
import { useDocumentReview } from '@/features/document-review/use-document-review'
import { LoreWorkspaceTab } from '@/features/lore/LoreWorkspaceTab'
import { useLocalAccess } from '@/features/remote-access/api'
import { useIsMobile } from '@/hooks/useIsMobile'
import { usePersistedUserSettings } from '@/hooks/usePersistedUserSettings'
import { buildAgentMessageViews } from '@/lib/agent-message-view'
import { randomUUID } from '@/lib/uuid'
import { isPluginPageRoute, type PluginPageRoute, type WorkspaceMode } from '@/stores/workspace-store'
import { localized, management, platformError, platformLocale, releasePluginConsumer, type PluginPage, type ProjectPlugin, type RuntimeSnapshot } from './api'
import { openInstalledExtension } from './extension-navigation'
import { GamePlayer, type GamePlayerHandle, type PagePresentation } from './GamePlayer'
import { usePluginPages } from './use-plugin-pages'

type LoreRefs = Pick<AgentPanelProps, 'loreReferenceLabels' | 'loreSuggestions'>
type LoreAgentProps = Pick<AgentPanelProps, 'loreReferences' | 'onLoreReferenceRemove' | 'reviewFeedback' | 'onReviewFeedbackOpen' | 'onReviewFeedbackRemove' | 'onReviewFeedbackSubmitted' | 'onReviewFeedbackSubmissionFailed'>
const noop = () => {}

/** Navigation selects a destination; its consumer and Agent remain bound to the same Project across route visits. */
export function PluginPageWorkspace({ projectId, route, visible, loreReferenceLabels, loreSuggestions, onFlushHandlerChange, onChooseProject }: {
  projectId?: string; route: WorkspaceMode; visible: boolean; onChooseProject: () => void; onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
} & LoreRefs) {
  const previous = useRef<PluginPageRoute | undefined>(undefined)
  if (isPluginPageRoute(route)) previous.current = route
  const identity = previous.current?.slice('plugin:'.length)
  const pages = usePluginPages()
  const page = pages.data?.find((p) => `${p.pluginId}/${p.id}` === identity)
  const { t } = useTranslation()
  if (!projectId) {
    return <div className="flex h-full flex-col items-center justify-center gap-3 p-6"><p>{t('platform.selectProject')}</p><Button onClick={onChooseProject}>{t('platform.project')}</Button></div>
  }
  if (!page) return <div className="p-6">{pages.isPending ? t('common.loading') : t('platform.pages.unavailable')}</div>
  return <ProjectPluginPage key={`${projectId}/${identity}/${page.releaseId}`} page={page} projectId={projectId} visible={visible} loreReferenceLabels={loreReferenceLabels} loreSuggestions={loreSuggestions} onFlushHandlerChange={onFlushHandlerChange} />
}

function ProjectPluginPage({ page, projectId, visible, loreReferenceLabels, loreSuggestions, onFlushHandlerChange }: {
  page: PluginPage; projectId: string; visible: boolean; onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
} & LoreRefs) {
  const { t, i18n } = useTranslation()
  const { resolvedTheme } = useTheme()
  const hostLocal = useLocalAccess()
  const isMobile = useIsMobile()
  const plugins = useQuery({
    queryKey: ['platform', 'project-plugins', projectId, 'general', i18n.language],
    queryFn: () => management<ProjectPlugin[]>(`/projects/${projectId}/plugins?context=general&locale=${platformLocale(i18n.language)}`),
  })
  const plugin = plugins.data?.find((item) => item.id === page.pluginId)
  const [runtime, setRuntime] = useState<RuntimeSnapshot>()
  const [error, setError] = useState('')
  const [agentBusy, setAgentBusy] = useState(false)
  const [activation, setActivation] = useState(0)
  const [pageContext, setPageContext] = useState<unknown>(null)
  const [presentation, setPresentation] = useState<PagePresentation>({})
  const [showAssistant, setShowAssistant] = useState(true)
  const [mobileAssistant, setMobileAssistant] = useState(false)
  const assistantVisible = Boolean(page.agent) && (isMobile ? mobileAssistant : showAssistant)
  const showAgent = useCallback(() => { setShowAssistant(true); setMobileAssistant(true) }, [])
  const showContent = useCallback(() => setMobileAssistant(false), [])

  // Lore tab state scoped to this plugin page.
  const [loreOpen, setLoreOpen] = useState(false)
  const [activeLoreId, setActiveLoreId] = useState<string | null>(null)
  const [loreRefs, setLoreRefs] = useState<string[]>([])
  const [loreNav, setLoreNav] = useState<DocumentReviewNavigationIntent | null>(null)
  const editorFlush = useRef<EditorFlushHandler | null>(null)
  const onEditorFlushHandlerChange = useCallback((h: EditorFlushHandler | null) => { editorFlush.current = h }, [])
  const flush = useCallback(async () => (editorFlush.current ? editorFlush.current() : true), [])
  useEffect(() => { onFlushHandlerChange?.(flush); return () => onFlushHandlerChange?.(null) }, [flush, onFlushHandlerChange])
  const closeLoreTab = useCallback(async () => { if (!(await flush())) return false; setLoreOpen(false); return true }, [flush])
  const referenceLore = useCallback(async (id: string) => { if (!(await flush())) return; setLoreRefs((c) => (c.includes(id) ? c : [...c, id])); showAgent() }, [flush, showAgent])
  const review = useDocumentReview({ projectId, agentVisible: visible && assistantVisible, onShowAgent: showAgent })
  const documentReview = useMemo(() => ({ comments: review.visibleComments, onCreate: review.addComment, onUpdate: review.editComment, onDelete: review.removeComment }), [review.visibleComments, review.addComment, review.editComment, review.removeComment])
  const loreFeedbackComments = review.feedback?.comments.filter((c) => c.target?.kind === 'lore_item') ?? []
  const loreAgentProps: LoreAgentProps = {
    loreReferences: loreRefs,
    onLoreReferenceRemove: useCallback((id: string) => setLoreRefs((c) => c.filter((v) => v !== id)), []),
    reviewFeedback: review.feedback && loreFeedbackComments.length ? [{ ...review.feedback, comments: loreFeedbackComments }] : [],
    onReviewFeedbackOpen: (_s, comment) => { setLoreNav((c) => ({ commentID: comment.id, nonce: (c?.nonce ?? 0) + 1 })); setLoreOpen(true); showContent() },
    onReviewFeedbackRemove: (_s, id) => review.removeFeedback(id),
    onReviewFeedbackSubmitted: (fb) => fb.forEach(review.submitFeedback),
    onReviewFeedbackSubmissionFailed: (fb) => fb.forEach(review.restoreFeedback),
  }

  const layoutKey = `nova-plugin-page-layout:${page.pluginId}/${page.id}`
  const layout = usePersistedPanelLayout({ storageKey: layoutKey, panelIds: ['main', 'right'] })
  const frame = useRef<GamePlayerHandle>(null)
  const ready = Boolean(plugin?.enabled) && !plugin?.problem

  useEffect(() => {
    if (!ready || !hostLocal) return
    let disposed = false, opened: RuntimeSnapshot | undefined
    setError('')
    void management<RuntimeSnapshot>('/plugin-actions/open', 'POST', {
      projectId, pluginId: page.pluginId, releaseId: page.releaseId, context: 'general', kind: 'page',
      actionId: page.id, consumerId: randomUUID(), locale: i18n.language, theme: resolvedTheme,
    }).then(async (value) => { opened = value; if (disposed) await releasePluginConsumer(value); else setRuntime(value) })
      .catch((cause) => { if (!disposed) setError(platformError(cause)) })
    return () => { disposed = true; setRuntime(undefined); if (opened) void releasePluginConsumer(opened).catch((e) => console.error('[plugins] release page failed', e)) }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ready, hostLocal, activation, page.id, page.pluginId, page.releaseId, projectId])

  const title = localized(page.title, i18n.language)
  return (
    <section className="relative flex h-full min-h-0 flex-col" aria-label={title}>
      {(error || plugins.error) && <InlineErrorNotice className="absolute inset-x-3 top-12 z-40" message={error || platformError(plugins.error)} />}
      {(!ready || !runtime) && (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6">
          <p>{plugins.isPending ? t('common.loading') : !hostLocal ? t('platform.errors.LOCAL_HOST_ONLY') : !plugin?.enabled ? t('platform.plugins.disabled') : plugin.problem ? t(plugin.problem.messageKey) : error || t('common.loading')}</p>
          {error && <Button variant="outline" onClick={() => setActivation((v) => v + 1)}>{t('common.retry')}</Button>}
          <Button variant="link" onClick={() => openInstalledExtension('plugin', page.pluginId)}>{t('platform.pages.manage')}</Button>
        </div>
      )}
      {runtime && ready ? (
        <>
          {page.agent && (
            <Button variant="ghost" size="icon-sm" className="absolute right-2 top-1 z-40"
              aria-label={t(assistantVisible ? 'platform.pages.hideAgent' : 'platform.pages.showAgent')}
              aria-expanded={assistantVisible} aria-controls="plugin-page-agent"
              onClick={() => (isMobile ? setMobileAssistant((v) => !v) : setShowAssistant((v) => !v))}>
              {assistantVisible ? <PanelRightClose /> : <PanelRightOpen />}
            </Button>
          )}
          <PanelMotionGroup id={layoutKey} orientation="horizontal" className="h-full min-h-0 min-w-0 flex-1"
            resizeTargetMinimumSize={{ coarse: 16, fine: 1 }} defaultLayout={!isMobile && page.agent ? layout.defaultLayout : undefined}
            onLayoutChanged={(value) => { if (!isMobile && assistantVisible) layout.persistUserLayout(value) }}>
            <CollapsibleResizablePanel id="main" visible={!isMobile || !assistantVisible} side="left" minSize={isMobile ? '0px' : '360px'} className="min-w-0" contentClassName="flex flex-col">
              <div hidden={loreOpen} className="flex h-full min-h-0 flex-col [&[hidden]]:hidden">
                <GamePlayer ref={frame} runtime={runtime} title={title} visible={visible && !loreOpen} variant="plugin" showMenu={false} externalBusy={agentBusy}
                  onContext={setPageContext} onPresentation={setPresentation} onOpenLore={() => setLoreOpen(true)}
                  onStop={() => releasePluginConsumer(runtime)} onExit={() => { setRuntime(undefined); openInstalledExtension('plugin', page.pluginId) }} />
              </div>
              {loreOpen && (
                <div className="flex h-full min-h-0 flex-col" data-plugin-host-tab="lore">
                  <header className="flex h-10 shrink-0 items-center gap-2 border-b px-3 pr-12">
                    <Button variant="ghost" size="sm" className="min-w-0 shrink" onClick={() => void closeLoreTab().then((saved) => { if (saved) frame.current?.refresh() })}><ArrowLeft /><span className="truncate">{t('platform.pages.backToPage', { title })}</span></Button>
                    <h2 className="truncate text-sm font-medium">{t('tab.lore')}</h2>
                  </header>
                  <div className="min-h-0 flex-1">
                    <LoreWorkspaceTab projectId={projectId} documentReview={documentReview} navigationIntent={loreNav}
                      onEditorFlushHandlerChange={onEditorFlushHandlerChange} onActiveItemChange={setActiveLoreId}
                      onReferenceItem={page.agent ? (id) => void referenceLore(id) : undefined} />
                  </div>
                </div>
              )}
            </CollapsibleResizablePanel>
            {page.agent && (
              <>
                <CollapsiblePanelSeparator visible={!isMobile && assistantVisible} aria-label={t('layout.resize.right')}
                  className="nova-resize-handle nova-resize-divider nova-resize-divider-vertical relative z-30 -mx-1 w-2 shrink-0 touch-none cursor-col-resize select-none"
                  {...layout.resizeHandleIntentProps}
                  onPointerDownCapture={(e) => { layout.resizeHandleIntentProps.onPointerDownCapture(e); e.currentTarget.setPointerCapture(e.pointerId) }} />
                <CollapsibleResizablePanel id="right" visible={assistantVisible} side="right"
                  defaultSize={isMobile ? '100%' : '380px'} initialExpandSize={isMobile ? '100%' : resolvePanelInitialSize(layout.defaultLayout, 'right', '380px')}
                  restorationKey={`${layoutKey}/${isMobile ? 'mobile' : 'desktop'}`} minSize={isMobile ? '0px' : '300px'} maxSize={isMobile ? '100%' : '60%'}
                  groupResizeBehavior="preserve-pixel-size" className="min-w-0">
                  <div id="plugin-page-agent" className="h-full min-h-0 [&_.nova-writing-agent-toolbar]:pr-11">
                    <PluginPageAgent projectId={projectId} active={visible && assistantVisible} page={page} context={pageContext} presentation={presentation}
                      loreReferenceLabels={loreReferenceLabels} loreSuggestions={loreSuggestions} lore={{ ...loreAgentProps, open: loreOpen, activeItemId: activeLoreId }}
                      onPageAction={(id) => { setMobileAssistant(false); frame.current?.pageAction(id) }} onBusyChange={setAgentBusy} onChange={() => frame.current?.refresh()} />
                  </div>
                </CollapsibleResizablePanel>
              </>
            )}
          </PanelMotionGroup>
        </>
      ) : ready ? <p className="p-6" role="status">{t('common.loading')}</p> : null}
    </section>
  )
}

function PluginPageAgent({ projectId, page, context, presentation, loreReferenceLabels, loreSuggestions, lore, active, onPageAction, onChange, onBusyChange }: {
  projectId: string; page: PluginPage; context: unknown; presentation: PagePresentation; active: boolean
  lore: LoreAgentProps & { open: boolean; activeItemId: string | null }; onPageAction: (id: string) => void; onChange: () => void; onBusyChange: (busy: boolean) => void
} & LoreRefs) {
  const { t } = useTranslation()
  const project = useQuery({
    queryKey: ['plugin-page-agent-project', projectId],
    queryFn: async () => { const m = (await getAgentChatProjects()).find((p) => p.id === projectId); if (!m) throw new Error(t('platform.selectProject')); return m },
  })
  useEffect(() => () => onBusyChange(false), [onBusyChange])
  if (project.isPending) return <LoadingState label={t('common.loading')} variant="panel" layout="conversation" />
  if (!project.data || project.error) return <div className="flex flex-col gap-3 p-4"><InlineErrorNotice message={platformError(project.error)} /><Button variant="outline" onClick={() => void project.refetch()}>{t('common.retry')}</Button></div>
  return <PageConversation project={project.data} page={page} context={context} presentation={presentation} active={active} loreReferenceLabels={loreReferenceLabels} loreSuggestions={loreSuggestions} lore={lore} onPageAction={onPageAction} onChange={onChange} onBusyChange={onBusyChange} />
}

function PageConversation({ project, page, context, presentation, loreReferenceLabels, loreSuggestions, lore, active, onPageAction, onChange, onBusyChange }: {
  project: AgentChatProject
} & Omit<Parameters<typeof PluginPageAgent>[0], 'projectId'>) {
  const [railVisible, setRailVisible] = useState(false)
  const { t } = useTranslation()
  const { open: loreOpen, activeItemId, ...loreAgentProps } = lore
  const settings = usePersistedUserSettings({ workspace: project.path, defaults: WRITING_COMPOSER_SETTING_DEFAULTS })
  const completedTools = useRef({ sessionId: '', keys: new Set<string>() })
  const handleState = useCallback((state: AgentChatConversationState) => {
    onBusyChange(state.isStreaming)
    const keys = new Set(buildAgentMessageViews(state.messages).filter((v) => (v.kind === 'tool' || v.kind === 'tool-result') && v.toolName?.startsWith('plugin_') && v.status && v.status !== 'running').map((v) => `${v.key}:${v.status}`))
    const prev = completedTools.current
    completedTools.current = { sessionId: state.sessionId, keys }
    if (prev.sessionId === state.sessionId && [...keys].some((k) => !prev.keys.has(k))) onChange()
  }, [onBusyChange, onChange])
  const pageInput = useMemo(() => (loreOpen
    ? { context: { plugin_id: page.pluginId, page_id: page.id, data: { surface: 'lore', itemId: activeItemId } }, label: activeItemId ? loreReferenceLabels?.[activeItemId] || t('tab.lore') : t('tab.lore'), icon: BookMarked, onAction: onPageAction }
    : { context: { plugin_id: page.pluginId, page_id: page.id, data: context }, label: presentation.contextLabel, referenceCount: presentation.referenceCount, actions: presentation.actions, suggestions: presentation.suggestions, onAction: onPageAction }),
  [context, onPageAction, page.id, page.pluginId, presentation, loreOpen, activeItemId, loreReferenceLabels, t])
  const scope = `plugin:${page.pluginId}/${page.id}`
  return (
    <WritingAgentWorkspace {...loreAgentProps} active={active} projectId={project.id} projectType={project.type} workspace={project.path}
      activeSessionPreferenceScope={scope} composerDraftScope={scope} composerSettings={settings} page={pageInput}
      tellers={[]} selectedFile={null} references={[]} loreReferenceLabels={loreReferenceLabels} loreSuggestions={loreSuggestions}
      styleScenes={[]} textSelections={[]} fileSuggestions={[]} onReferenceRemove={noop} onStyleSceneRemove={noop} onTextSelectionRemove={noop}
      sessionRailVisible={railVisible} onSessionRailVisibleChange={setRailVisible} onSettled={onChange} onWorkspaceChanged={onChange} onConversationStateChange={handleState} />
  )
}
