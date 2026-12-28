import { lazy, memo, Suspense, useCallback, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WritingComposerSettingsController } from '@/components/Chat/AgentPanel'
import type { ReadingTypographySettings } from '@/components/Editor/EditorSettingsPanel'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { LoadingState } from '@/components/common/LoadingState'
import type { WorkspaceChangeMetadata } from '@/features/changes/types'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import { AgentChatView } from './AgentChatView'
import type { AgentChatPageId, AgentChatPageRenderContext, AgentChatReviewRenderContext, AgentChatReviewTab } from './types'

const ChangeReviewWorkspace = lazy(() => import('@/features/changes/review/ChangeReviewWorkspace').then((m) => ({ default: m.ChangeReviewWorkspace })))
const ProjectWritingSurface = lazy(() => import('@/features/writing/ProjectWritingSurface').then((m) => ({ default: m.ProjectWritingSurface })))
const LoreWorkspaceTab = lazy(() => import('@/features/lore/LoreWorkspaceTab').then((m) => ({ default: m.LoreWorkspaceTab })))
const VersionPanel = lazy(() => import('@/components/Versions/VersionPanel').then((m) => ({ default: m.VersionPanel })))

export interface AgentChatRouteProps {
  visible?: boolean
  projectId: string; novaDir: string; composerSettings: WritingComposerSettingsController; tellers: Teller[]; imagePresets: ImagePreset[]
  autoSaveEnabled?: boolean; autoSaveDelayMs?: number; readingTypography: ReadingTypographySettings
  onBeforeCreateBook: () => Promise<boolean>; onBookCreated: (workspace: string) => void | Promise<void>; onBooksChange: () => void | Promise<void>
  onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
  onWorkspaceChanged?: (paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
}

/** Composes AgentChat project pages from the same focused workspaces used by Writing. */
export const AgentChatRoute = memo(function AgentChatRoute({
  visible = true, projectId: foregroundProjectId, novaDir, composerSettings, tellers, imagePresets,
  autoSaveEnabled = true, autoSaveDelayMs = 1200, readingTypography,
  onBeforeCreateBook, onBookCreated, onBooksChange, onFlushHandlerChange, onWorkspaceChanged,
}: AgentChatRouteProps) {
  const { t } = useTranslation()
  const renderPage = useCallback((projectId: string, ws: string, pageId: AgentChatPageId, ctx: AgentChatPageRenderContext): ReactNode => (
    <Suspense fallback={<LoadingState label={t('router.loading')} className="h-full min-h-0" />}>
      {pageId === 'reader' ? (
        <ProjectWritingSurface
          key={projectId} projectId={projectId} workspace={ws} autoSaveEnabled={autoSaveEnabled} autoSaveDelayMs={autoSaveDelayMs}
          readingTypography={readingTypography} documentReview={ctx.documentReview} refreshSignal={ctx.refreshSignal}
          navigationIntent={ctx.navigationIntent?.target.kind === 'workspace_file' ? ctx.navigationIntent : null}
          onOpenLoreTab={() => ctx.openPage('lore')} onFlushHandlerChange={ctx.onFlushHandlerChange} onWorkspaceChanged={ctx.onWorkspaceChanged}
        />
      ) : pageId === 'lore' ? (
        <LoreWorkspaceTab
          projectId={projectId} documentReview={ctx.documentReview} refreshSignal={ctx.refreshSignal}
          navigationIntent={ctx.navigationIntent?.target.kind === 'lore_item' ? ctx.navigationIntent : null}
          toolNavigationIntent={ctx.toolNavigationIntent} onEditorFlushHandlerChange={ctx.onFlushHandlerChange}
        />
      ) : (
        <VersionPanel embedded projectId={projectId} workspace={ws} refreshSignal={ctx.refreshSignal}
          onWorkspaceChanged={(paths) => ctx.onWorkspaceChanged(paths, { impact: 'structure', origin: 'project-page' })} />
      )}
    </Suspense>
  ), [autoSaveDelayMs, autoSaveEnabled, readingTypography, t])

  const renderReview = useCallback((tab: AgentChatReviewTab, disabled: boolean, ctx: AgentChatReviewRenderContext): ReactNode => (
    <Suspense fallback={<LoadingState label={t('router.loading')} className="h-full min-h-0" />}>
      <ChangeReviewWorkspace
        projectId={tab.projectId} threadID={tab.threadID} disabled={disabled} selectedPath={null}
        scopeRequest={tab.groupID ? { id: 0, threadID: tab.threadID, groupID: tab.groupID } : null}
        onOpenFile={ctx.openFile} onWorkspaceChanged={ctx.onWorkspaceChanged}
      />
    </Suspense>
  ), [t])

  return (
    <AgentChatView
      visible={visible}
      composerSettings={composerSettings} tellers={tellers} imagePresets={imagePresets} novaDir={novaDir}
      autoSaveEnabled={autoSaveEnabled} autoSaveDelayMs={autoSaveDelayMs} renderPage={renderPage} renderReview={renderReview}
      onFlushHandlerChange={onFlushHandlerChange} onBeforeCreateBook={onBeforeCreateBook} onBookCreated={onBookCreated} onBooksChange={onBooksChange}
      onWorkspaceChanged={(changedProjectId, _ws, paths, meta) => (changedProjectId === foregroundProjectId ? onWorkspaceChanged?.(paths, meta) : undefined)}
    />
  )
})
