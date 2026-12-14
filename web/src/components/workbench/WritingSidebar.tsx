import { closeMobilePanes, showMobileWritingView } from '@/components/layout/mobile-pane-events'
import { memo } from 'react'
import { useTranslation } from 'react-i18next'
import { LoadingState } from '@/components/common/LoadingState'
import { SearchPanel } from '@/components/Sidebar/SearchPanel'
import { WritingProjectExplorer } from '@/features/project-explorer/WritingProjectExplorer'
import type { FileNode } from '@/hooks/useWorkspace'
import type { ChapterStructure, ChapterSummary, DocumentPreview, ManuscriptInsertInput, ManuscriptMutationResult, ManuscriptNode, ManuscriptPathRename, WorkspaceSearchResult } from '@/lib/api'
import { ChapterOutline, type OutlineRevealRequest } from './outline/ChapterOutline'

const StableSearchPanel = memo(SearchPanel)
const StableChapterOutline = memo(ChapterOutline)
const StableWritingProjectExplorer = memo(WritingProjectExplorer)

export interface WritingSidebarProps {
  sidebarView: 'outline' | 'files' | 'search'
  loading: boolean
  projectId: string
  workspace: string
  tree: FileNode[]
  chapters: ChapterSummary[]
  structure?: ChapterStructure
  manuscript?: ManuscriptNode[]
  summaryAvailable: boolean
  ideas?: DocumentPreview
  outline?: DocumentPreview
  chapterPlans: DocumentPreview[]
  selectedFile: string | null
  loreTabActive: boolean
  revealRequest: OutlineRevealRequest | null
  searchQueryIntent?: { query: string; nonce: number } | null
  projectExplorerRefreshSignal: number
  onSetSidebarView: (view: 'outline' | 'files' | 'search') => void
  onSelectOutlineFile: (path: string) => boolean | void | Promise<boolean | void>
  onOpenLoreTab: () => Promise<boolean>
  onOpenInReference?: (path: string) => void
  onReferenceFile: (path: string) => void
  onRevealFile: (path: string) => void | Promise<void>
  onRenameItem: (path: string, newName: string) => Promise<void>
  onDeleteItem: (path: string) => Promise<void>
  onInsertManuscriptItem?: (input: ManuscriptInsertInput) => Promise<ManuscriptMutationResult>
  onDeleteManuscriptItem?: (path: string, renumber: boolean) => Promise<ManuscriptMutationResult | void>
  onRenumberChapters?: () => void
  onExportTxt?: (initialTargetPath?: string) => void
  manuscriptRenames?: { renames: readonly ManuscriptPathRename[]; nonce: number } | null
  onRequestBookSettingCreate: (item: { path: string; title: string }) => void
  onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>
  onSelectSearchResult: (result: WorkspaceSearchResult, query: string) => void
  onBeforeReplace: () => Promise<boolean>
  onChangeStructure: () => void
  onExternalContentChange: (paths: string[]) => void | Promise<void>
  onSelectFile: (path: string) => boolean | void | Promise<boolean | void>
  onCreateItem: (path: string, type: 'file' | 'dir') => Promise<void>
  onCopyItem: (from: string, to: string) => Promise<void>
  onMoveItem: (from: string, to: string) => Promise<void>
  onRefreshWorkspace: () => void | Promise<void>
}

export const WritingSidebar = memo(function WritingSidebar(props: WritingSidebarProps) {
  const { sidebarView, loading, projectId, workspace, tree, summaryAvailable, selectedFile, onSetSidebarView } = props
  const { t } = useTranslation()
  const showLoading = Boolean(workspace) && (
    sidebarView === 'files' ? !projectId : sidebarView === 'outline' && loading && tree.length === 0 && !summaryAvailable
  )

  return (
    <section className="nova-sidebar flex h-full flex-col border-r">
      <div data-slot="writing-sidebar-view-switcher" className="px-3 pt-2">
        <div className="grid grid-cols-3 gap-1">
          {(['outline', 'files', 'search'] as const).map((view) => (
            <button key={view} type="button" onClick={() => onSetSidebarView(view)} className={`nova-nav-item h-7 min-w-0 truncate whitespace-nowrap px-1 text-[11px] ${sidebarView === view ? 'is-active' : 'bg-[var(--nova-surface-2)]'}`}>
              {t(`router.${view}`)}
            </button>
          ))}
        </div>
      </div>
      <div className="min-h-0 flex-1 text-xs">
        {showLoading ? (
          <LoadingState label={t('router.loading')} variant="panel" className="h-full min-h-0" />
        ) : sidebarView === 'outline' ? (
          <StableChapterOutline
            projectId={projectId} workspace={workspace} tree={tree} chapters={props.chapters} structure={props.structure}
            manuscript={props.manuscript} ideas={props.ideas} outline={props.outline} chapterPlans={props.chapterPlans}
            selectedFile={selectedFile} loreTabActive={props.loreTabActive} revealRequest={props.revealRequest}
            onSelectFile={async (path) => { if ((await props.onSelectOutlineFile(path)) !== false) { showMobileWritingView('editor'); closeMobilePanes() } }}
            onOpenLoreTab={async () => { const ok = await props.onOpenLoreTab(); if (ok) { showMobileWritingView('editor'); closeMobilePanes() } return ok }}
            onOpenInReference={props.onOpenInReference ? (path) => { props.onOpenInReference!(path); closeMobilePanes() } : undefined}
            onReferenceFile={props.onReferenceFile} onRevealFile={props.onRevealFile} onRenameItem={props.onRenameItem}
            onDeleteItem={props.onDeleteItem} onDeleteManuscriptItem={props.onDeleteManuscriptItem} onCopyItem={props.onCopyItem}
            onCreateItem={props.onCreateItem} onInsertManuscriptItem={props.onInsertManuscriptItem}
            onRenumberChapters={props.onRenumberChapters} onExportTxt={props.onExportTxt} manuscriptRenames={props.manuscriptRenames}
            onChangeStructure={props.onChangeStructure} onRequestBookSettingCreate={props.onRequestBookSettingCreate}
            onSetChapterConfirmed={props.onSetChapterConfirmed}
          />
        ) : sidebarView === 'search' ? (
          <div className="h-full overflow-y-auto p-2">
            <StableSearchPanel
              projectId={projectId} initialQueryIntent={props.searchQueryIntent}
              onSelectResult={(result, query) => { props.onSelectSearchResult(result, query); showMobileWritingView('editor'); closeMobilePanes() }}
              onBeforeReplace={props.onBeforeReplace} onWorkspaceChanged={props.onExternalContentChange}
            />
          </div>
        ) : !projectId ? (
          <LoadingState label={t('router.loading')} variant="panel" className="h-full min-h-0" />
        ) : (
          <StableWritingProjectExplorer
            key={projectId} projectId={projectId} workspace={workspace} selectedPath={selectedFile}
            structureRefreshSignal={props.projectExplorerRefreshSignal}
            onSelectFile={async (path) => { const ok = await props.onSelectFile(path); if (ok !== false) { showMobileWritingView('editor'); closeMobilePanes() } return ok }}
            onReferenceFile={props.onReferenceFile} onCreateItem={props.onCreateItem} onDeleteItem={props.onDeleteItem}
            onRenameItem={props.onRenameItem} onCopyItem={props.onCopyItem} onMoveItem={props.onMoveItem}
            onRefreshWorkspace={props.onRefreshWorkspace}
          />
        )}
      </div>
    </section>
  )
})
