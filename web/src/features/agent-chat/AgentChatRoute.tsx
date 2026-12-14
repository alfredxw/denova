import { lazy, memo, Suspense, useCallback, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WritingComposerSettingsController } from '@/components/Chat/AgentPanel'
import type { ReadingTypographySettings } from '@/components/Editor/EditorSettingsPanel'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { LoadingState } from '@/components/common/LoadingState'
import type { WorkspaceChangeMetadata } from '@/features/changes/types'
import { ChangeReviewWorkspace } from '@/features/changes/review/ChangeReviewWorkspace'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import { ProjectWritingSurface } from '@/features/writing/ProjectWritingSurface'
import { AgentChatView } from './AgentChatView'
import type { AgentChatPageId, AgentChatPageRenderContext, AgentChatReviewRenderContext, AgentChatReviewTab } from './types'

const LoreWorkspaceTab = lazy(() => import('@/features/lore/LoreWorkspaceTab').then((m) => ({ default: m.LoreWorkspaceTab })))
const VersionPanel = lazy(() => import('@/components/Versions/VersionPanel').then((m) => ({ default: m.VersionPanel })))

export interface AgentChatRouteProps {
  projectId: string
  novaDir: string
  composerSettings: WritingComposerSettingsController
  tellers: Teller[]
  imagePresets: ImagePreset[]
  autoSaveEnabled?: boolean
  autoSaveDelayMs?: number
  readingTypography: ReadingTypographySettings
  onBeforeCreateBook: () => Promise<boolean>
  onBookCreated: (workspace: string) => void | Promise<void>
  onBooksChange: () => void | Promise<void>
  onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
  onWorkspaceChanged?: (paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
}

/** Composes AgentChat project pages from the same focused workspaces used by Writing. */
export const AgentChatRoute = memo(function AgentChatRoute({
  projectId: foregroundProjectId, novaDir, composerSettings, tellers, imagePresets,
  autoSaveEnabled = true, autoSaveDelayMs = 1200, readingTypography,
  onBeforeCreateBook, onBookCreated, onBooksChange, onFlushHandlerChange, onWorkspaceChanged,
}: AgentChatRouteProps) {
  const { t } = useTranslation()

  const renderPage = useCallback((projectId: string, tabWorkspace: string, pageId: AgentChatPageId, context: AgentChatPageRenderContext): ReactNode => (
    <Suspense fallback={<LoadingState label={t('router.loading')} className="h-full min-h-0" />}>
      {pageId === 'reader' ? (
        <ProjectWritingSurface
          key={projectId} projectId={projectId} workspace={tabWorkspace}
          autoSaveEnabled={autoSaveEnabled} autoSaveDelayMs={autoSaveDelayMs} readingTypography={readingTypography}
          documentReview={context.documentReview}
          navigationIntent={context.navigationIntent?.target.kind === 'workspace_file' ? context.navigationIntent : null}
          refreshSignal={context.refreshSignal} onOpenLoreTab={() => context.openPage('lore')}
          onFlushHandlerChange={context.onFlushHandlerChange} onWorkspaceChanged={context.onWorkspaceChanged}
        />
      ) : pageId === 'lore' ? (
        <LoreWorkspaceTab
          projectId={projectId} documentReview={context.documentReview}
          navigationIntent={context.navigationIntent?.target.kind === 'lore_item' ? context.navigationIntent : null}
          toolNavigationIntent={context.toolNavigationIntent} refreshSignal={context.refreshSignal}
          onEditorFlushHandlerChange={context.onFlushHandlerChange}
        />
      ) : (
        <VersionPanel
          embedded projectId={projectId} workspace={tabWorkspace} refreshSignal={context.refreshSignal}
          onWorkspaceChanged={(paths) => context.onWorkspaceChanged(paths, { impact: 'structure', origin: 'project-page' })}
        />
      )}
    </Suspense>
  ), [autoSaveDelayMs, autoSaveEnabled, readingTypography, t])

  const renderReview = useCallback((tab: AgentChatReviewTab, disabled: boolean, context: AgentChatReviewRenderContext): ReactNode => (
    <Suspense fallback={<LoadingState label={t('router.loading')} className="h-full min-h-0" />}>
      <ChangeReviewWorkspace
        projectId={tab.projectId} threadID={tab.threadID}
        scopeRequest={tab.groupID ? { id: 0, threadID: tab.threadID, groupID: tab.groupID } : null}
        disabled={disabled} selectedPath={null} onOpenFile={context.openFile} onWorkspaceChanged={context.onWorkspaceChanged}
      />
    </Suspense>
  ), [t])

  return (
    <AgentChatView
      composerSettings={composerSettings} tellers={tellers} imagePresets={imagePresets} novaDir={novaDir}
      autoSaveEnabled={autoSaveEnabled} autoSaveDelayMs={autoSaveDelayMs} renderPage={renderPage} renderReview={renderReview}
      onFlushHandlerChange={onFlushHandlerChange} onBeforeCreateBook={onBeforeCreateBook} onBookCreated={onBookCreated}
      onBooksChange={onBooksChange}
      onWorkspaceChanged={(changedProjectId, _ws, paths, meta) => (changedProjectId === foregroundProjectId ? onWorkspaceChanged?.(paths, meta) : undefined)}
    />
  )
})
