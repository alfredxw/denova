import { memo } from 'react'
import { useTranslation } from 'react-i18next'
import { LoadingState } from '@/components/common/LoadingState'
import { closeMobilePanes, showMobileWritingView } from '@/components/layout/mobile-pane-events'
import { SearchPanel } from '@/components/Sidebar/SearchPanel'
import { WritingProjectExplorer } from '@/features/project-explorer/WritingProjectExplorer'
import type { WorkspaceSearchResult } from '@/lib/api'
import { ChapterOutline, type ChapterOutlineProps, type OutlineRevealRequest } from './outline/ChapterOutline'

type RequiredOutlineKeys = 'workspace' | 'loreTabActive' | 'revealRequest' | 'onReferenceFile' | 'onRevealFile' | 'onRenameItem' | 'onDeleteItem' | 'onCreateItem' | 'onCopyItem' | 'onChangeStructure' | 'onRequestBookSettingCreate'

export interface WritingSidebarProps extends Omit<ChapterOutlineProps, RequiredOutlineKeys | 'onSelectFile' | 'onOpenLoreTab'>, Required<Pick<ChapterOutlineProps, RequiredOutlineKeys>> {
  sidebarView: 'outline' | 'files' | 'search'; loading: boolean; summaryAvailable: boolean
  searchQueryIntent?: { query: string; nonce: number } | null; projectExplorerRefreshSignal: number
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
  const closeToEditor = () => { showMobileWritingView('editor'); closeMobilePanes() }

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
            onSelectFile={async (path) => { if ((await onSelectOutlineFile(path)) !== false) closeToEditor() }}
            onOpenLoreTab={async () => { const ok = await onOpenLoreTab(); if (ok) closeToEditor(); return ok }}
            onOpenInReference={onOpenInReference ? (path) => { onOpenInReference(path); closeMobilePanes() } : undefined}
          />
        ) : sidebarView === 'search' ? (
          <div className="h-full overflow-y-auto p-2">
            <SearchPanel projectId={projectId} initialQueryIntent={searchQueryIntent} onSelectResult={(r, q) => { onSelectSearchResult(r, q); closeToEditor() }} onBeforeReplace={onBeforeReplace} onWorkspaceChanged={onExternalContentChange} />
          </div>
        ) : !projectId ? (
          <LoadingState label={t('router.loading')} variant="panel" className="h-full min-h-0" />
        ) : (
          <WritingProjectExplorer
            key={projectId} projectId={projectId} workspace={workspace} selectedPath={selectedFile} structureRefreshSignal={projectExplorerRefreshSignal}
            onSelectFile={async (path) => { const ok = await onSelectFile(path); if (ok !== false) closeToEditor(); return ok }}
            onReferenceFile={outlineProps.onReferenceFile} onCreateItem={outlineProps.onCreateItem} onDeleteItem={outlineProps.onDeleteItem}
            onRenameItem={outlineProps.onRenameItem} onCopyItem={outlineProps.onCopyItem} onMoveItem={onMoveItem} onRefreshWorkspace={onRefreshWorkspace}
          />
        )}
      </div>
    </section>
  )
})
