import { lazy, memo, Suspense, useCallback, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { LoadingState } from '@/components/common/LoadingState'
import { closeMobilePanes, showMobileWritingView } from '@/components/layout/mobile-pane-events'
import { SearchPanel } from '@/components/Sidebar/SearchPanel'
import type { WorkspaceSearchResult } from '@/lib/api'
import { ChapterOutline, type ChapterOutlineProps, type OutlineRevealRequest } from './outline/ChapterOutline'

const WritingProjectExplorer = lazy(() => import('@/features/project-explorer/WritingProjectExplorer').then((m) => ({ default: m.WritingProjectExplorer })))

type RequiredOutlineKeys = 'workspace' | 'loreTabActive' | 'revealRequest' | 'onReferenceFile' | 'onRevealFile' | 'onRenameItem' | 'onDeleteItem' | 'onCreateItem' | 'onCopyItem' | 'onChangeStructure' | 'onRequestBookSettingCreate'

export interface WritingSidebarProps extends Omit<ChapterOutlineProps, RequiredOutlineKeys | 'onSelectFile' | 'onOpenLoreTab'>, Required<Pick<ChapterOutlineProps, RequiredOutlineKeys>> {
  sidebarView: 'outline' | 'files' | 'search'; loading: boolean; summaryAvailable: boolean
  searchQueryIntent?: { query: string; nonce: number } | null; projectExplorerRefreshSignal: number
  mobileOpenNonce?: number
  onSetSidebarView: (view: 'outline' | 'files' | 'search') => void
  onSelectOutlineFile: (path: string) => boolean | void | Promise<boolean | void>
  onOpenLoreTab: () => Promise<boolean>
  onSelectSearchResult: (result: WorkspaceSearchResult, query: string) => void
  onBeforeReplace: () => Promise<boolean>
  onExternalContentChange: (paths: string[]) => void | Promise<void>
  onSelectFile: (path: string) => boolean | void | Promise<boolean | void>
  onMoveItem: (from: string, to: string) => Promise<void>
  onRefreshWorkspace: () => void | Promise<void>
}
export type { OutlineRevealRequest }

export const WritingSidebar = memo(function WritingSidebar({
  sidebarView, loading, summaryAvailable, searchQueryIntent, projectExplorerRefreshSignal,
  onSetSidebarView, onSelectOutlineFile, onOpenLoreTab, onOpenInReference,
  onSelectSearchResult, onBeforeReplace, onExternalContentChange, onSelectFile, onMoveItem, onRefreshWorkspace,
  ...outlineProps
}: WritingSidebarProps) {
  const { projectId, workspace, tree, selectedFile } = outlineProps
  const { t } = useTranslation()
  const showLoading = Boolean(workspace) && (sidebarView === 'files' ? !projectId : sidebarView === 'outline' && loading && tree.length === 0 && !summaryAvailable)
  const closeToEditor = useCallback(() => { showMobileWritingView('editor'); closeMobilePanes() }, [])
  const handleSelectOutlineFile = useCallback(async (path: string) => { if ((await onSelectOutlineFile(path)) !== false) closeToEditor() }, [closeToEditor, onSelectOutlineFile])
  const handleOpenLoreTab = useCallback(async () => { const ok = await onOpenLoreTab(); if (ok) closeToEditor(); return ok }, [closeToEditor, onOpenLoreTab])
  const handleOpenInReference = useMemo(() => (onOpenInReference ? (path: string) => { onOpenInReference(path); closeMobilePanes() } : undefined), [onOpenInReference])
  const handleSelectSearchResult = useCallback((r: WorkspaceSearchResult, q: string) => { onSelectSearchResult(r, q); closeToEditor() }, [closeToEditor, onSelectSearchResult])
  const handleSelectExplorerFile = useCallback(async (path: string) => { const ok = await onSelectFile(path); if (ok !== false) closeToEditor(); return ok }, [closeToEditor, onSelectFile])

  return (
    <section className="nova-sidebar flex h-full flex-col border-r">
      <div data-slot="writing-sidebar-view-switcher" className="px-3 pt-2">
        <div className="grid grid-cols-3 gap-1">
          {(['outline', 'files', 'search'] as const).map((view) => (
            <button key={view} type="button" onClick={() => onSetSidebarView(view)} className={`nova-nav-item h-7 min-w-0 truncate whitespace-nowrap px-1 text-[11px] ${sidebarView === view ? 'is-active' : 'bg-[var(--nova-surface-2)]'}`}>{t(`router.${view}`)}</button>
          ))}
        </div>
      </div>
      <div className="min-h-0 flex-1 text-xs">
        {showLoading ? (
          <LoadingState label={t('router.loading')} variant="panel" className="h-full min-h-0" />
        ) : sidebarView === 'outline' ? (
          <ChapterOutline
            {...outlineProps}
            onSelectFile={handleSelectOutlineFile}
            onOpenLoreTab={handleOpenLoreTab}
            onOpenInReference={handleOpenInReference}
          />
        ) : sidebarView === 'search' ? (
          <div className="h-full overflow-y-auto p-2">
            <SearchPanel projectId={projectId} initialQueryIntent={searchQueryIntent} onSelectResult={handleSelectSearchResult} onBeforeReplace={onBeforeReplace} onWorkspaceChanged={onExternalContentChange} />
          </div>
        ) : !projectId ? (
          <LoadingState label={t('router.loading')} variant="panel" className="h-full min-h-0" />
        ) : (
          <Suspense fallback={<LoadingState label={t('router.loading')} variant="panel" className="h-full min-h-0" />}>
            <WritingProjectExplorer
              key={projectId} projectId={projectId} workspace={workspace} selectedPath={selectedFile} structureRefreshSignal={projectExplorerRefreshSignal}
              onSelectFile={handleSelectExplorerFile}
              onReferenceFile={outlineProps.onReferenceFile} onCreateItem={outlineProps.onCreateItem} onDeleteItem={outlineProps.onDeleteItem}
              onRenameItem={outlineProps.onRenameItem} onCopyItem={outlineProps.onCopyItem} onMoveItem={onMoveItem} onRefreshWorkspace={onRefreshWorkspace}
            />
          </Suspense>
        )}
      </div>
    </section>
  )
})
