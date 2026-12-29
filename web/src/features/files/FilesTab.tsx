import { FileCode2, FileWarning, PanelRightClose, PanelRightOpen, Save, WrapText } from 'lucide-react'
import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { EmptyState } from '@/components/common/EmptyState'
import { LoadingState } from '@/components/common/LoadingState'
import { MarkdownViewToggle } from '@/components/common/MarkdownEditPreview'
import { EditorPersistenceNotices } from '@/components/Editor/EditorSettingsPanel'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { AdaptiveSurface } from '@/components/layout/adaptive-surface'
import { Button } from '@/components/ui/button'
import type { WorkspaceChangeMetadata } from '@/features/changes/types'
import { ProjectExplorerPane } from '@/features/project-explorer/ProjectExplorerPane'
import { useProjectExplorerPreferences } from '@/features/project-explorer/preferences'
import { useProjectExplorer } from '@/features/project-explorer/use-project-explorer'
import { toast } from '@/lib/toast'
import { isPreviewableMarkdown } from './file-language'
import { persistProjectFileEditorPreferences, readProjectFileEditorPreferences, type ProjectFileEditorPreferences } from './preferences'
import { ProjectFileBreadcrumb } from './ProjectFileBreadcrumb'
import { ProjectMarkdownPreview } from './ProjectMarkdownPreview'
import { ProjectSourceEditor } from './ProjectSourceEditor'
import { useProjectFileEditor } from './use-project-file-editor'

const GHOST_BTN = 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
const NOOP_CHANGE = () => {}

export function FilesTab({ projectId, workspace, selectedPath, autoSaveEnabled, autoSaveDelayMs, editorRefreshSignal = 0, treeRefreshSignal = 0, onSelectedPathChange, onFlushHandlerChange, onWorkspaceChanged }: {
  projectId: string; workspace: string; selectedPath: string | null; autoSaveEnabled: boolean; autoSaveDelayMs: number
  editorRefreshSignal?: number; treeRefreshSignal?: number; onSelectedPathChange: (path: string | null) => void
  onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
  onWorkspaceChanged?: (workspace: string, paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const { preferences, setTreeVisible, setDirectoryExpanded, collapseAll, removeBranch, relocateBranch } = useProjectExplorerPreferences(projectId)
  const [editorPreferences, setEditorPreferences] = useState<ProjectFileEditorPreferences>(readProjectFileEditorPreferences)
  const [markdownViews, setMarkdownViews] = useState<ReadonlyMap<string, boolean>>(() => new Map())
  const tree = useProjectExplorer({ projectId, expandedPaths: preferences.expandedPaths, selectedPath })
  const editor = useProjectFileEditor({
    projectId, selectedPath, autoSaveEnabled, autoSaveDelayMs,
    onSaved: (path) => onWorkspaceChanged?.(workspace, [path], { impact: 'content', origin: 'files-tab' }),
  })
  const signalsRef = useRef({ editor: editorRefreshSignal, tree: treeRefreshSignal })

  useEffect(() => { persistProjectFileEditorPreferences(editorPreferences) }, [editorPreferences])
  useEffect(() => { onFlushHandlerChange?.(editor.flush); return () => onFlushHandlerChange?.(null) }, [editor.flush, onFlushHandlerChange])
  useEffect(() => {
    if (signalsRef.current.editor !== editorRefreshSignal) {
      signalsRef.current.editor = editorRefreshSignal
      void editor.reload().catch((cause) => console.error('[features/files/FilesTab.tsx] synchronizing the selected file failed', { projectId, cause }))
    }
    if (signalsRef.current.tree !== treeRefreshSignal) {
      signalsRef.current.tree = treeRefreshSignal
      void tree.refresh().catch((cause) => console.error('[features/files/FilesTab.tsx] synchronizing the project tree failed', { projectId, cause }))
    }
  }, [editor.reload, editorRefreshSignal, projectId, tree.refresh, treeRefreshSignal])

  const refresh = useCallback(async () => {
    try { await Promise.all([tree.refresh(), editor.reload()]) }
    catch (cause) { console.error('[features/files/FilesTab.tsx] refreshing files failed', { projectId, cause }); toast.error(t('files.tree.refreshFailed'), { description: cause instanceof Error ? cause.message : String(cause) }) }
  }, [editor.reload, projectId, t, tree.refresh])

  const selectFile = useCallback(async (path: string) => {
    if (path !== selectedPath && await editor.flush()) onSelectedPathChange(path)
  }, [editor.flush, onSelectedPathChange, selectedPath])

  const runOp = useCallback(async <R,>(paths: string[], op: () => Promise<R>, flushPath?: string): Promise<R> => {
    if (flushPath && (selectedPath === flushPath || selectedPath?.startsWith(`${flushPath}/`)) && !await editor.flush()) throw new Error(t('files.operation.failed'))
    try {
      const result = await op()
      await onWorkspaceChanged?.(workspace, paths, { impact: 'structure', origin: 'files-tab' })
      return result
    } catch (cause) {
      console.error('[features/files/FilesTab.tsx] project file operation failed', { projectId, paths, cause })
      toast.error(t('files.operation.failed'), { description: cause instanceof Error ? cause.message : String(cause) })
      throw cause
    }
  }, [editor.flush, onWorkspaceChanged, projectId, selectedPath, t, workspace])

  const relocateSelection = (from: string, to: string | null) => {
    if (selectedPath === from) onSelectedPathChange(to)
    else if (selectedPath?.startsWith(`${from}/`)) onSelectedPathChange(to === null ? null : `${to}${selectedPath.slice(from.length)}`)
  }

  const markdownDoc = editor.document?.kind === 'text' && isPreviewableMarkdown(editor.document.path) ? editor.document : null
  const markdownPreview = markdownDoc ? (markdownViews.get(markdownDoc.path) ?? true) : false
  const toggleWordWrap = useCallback(() => setEditorPreferences((c) => ({ ...c, wordWrap: !c.wordWrap })), [])
  const isEditableText = editor.document?.kind === 'text' && editor.document.editable

  // Keep the mounted Monaco editor alive across text file switches instead of tearing down and re-initializing it.
  const retainedTextRef = useRef<{ projectId: string; document: NonNullable<typeof editor.document>; value: string } | null>(null)
  if (!selectedPath || editor.error || (editor.document && (editor.document.kind !== 'text' || Boolean(markdownDoc && markdownPreview)))) {
    retainedTextRef.current = null
  } else if (editor.document?.kind === 'text' && !(markdownDoc && markdownPreview)) {
    retainedTextRef.current = { projectId, document: editor.document, value: editor.draft }
  } else if (retainedTextRef.current && retainedTextRef.current.projectId !== projectId) {
    retainedTextRef.current = null
  }
  const activeTextEditor = editor.document?.kind === 'text' && !(markdownDoc && markdownPreview)
  const mountedTextDoc = activeTextEditor ? editor.document : (editor.loading ? retainedTextRef.current?.document ?? null : null)
  const mountedTextValue = activeTextEditor ? editor.draft : (retainedTextRef.current?.value ?? '')

  return (
    <AdaptiveSurface
      className="h-full min-h-0" collapseAt={700} mobilePaneScope="surface"
      rightResize={{ layoutKey: `nova-project-files-layout:v1:${projectId}`, label: t('layout.resize.right'), defaultSize: '280px', minSize: '210px', maxSize: '45%', mainMinSize: '300px' }}
      right={{
        id: `project-files-tree-${projectId}`, side: 'right', title: t('files.tree.title'), desktopVisible: preferences.treeVisible,
        desktopClassName: 'h-full min-h-0 min-w-0 border-l border-[var(--nova-border)]', mobileClassName: 'w-[min(88vw,360px)]',
        onOpen: () => setTreeVisible(true), onClose: () => setTreeVisible(false),
        content: (
          <ProjectExplorerPane
            projectId={projectId} nodes={tree.nodes} workspace={workspace} selectedPath={selectedPath} expandedPaths={preferences.expandedPaths}
            gitStatus={tree.gitStatus} loading={tree.loading} loadingPaths={tree.loadingPaths} error={tree.error}
            onSelectFile={selectFile} onDirectoryExpand={tree.loadDirectory} onDirectoryExpandedChange={setDirectoryExpanded}
            onCollapseAll={collapseAll} onLoadMore={tree.loadMore} onRefresh={refresh}
            onCreateItem={async (path, type) => { await runOp([path], () => tree.createItem(path, type)); if (type === 'file') onSelectedPathChange(path) }}
            onDeleteItem={async (path) => { await runOp([path], () => tree.deleteItem(path), path); removeBranch(path); relocateSelection(path, null) }}
            onRenameItem={async (path, newName) => { const renamed = await runOp([path], () => tree.renameItem(path, newName), path); relocateBranch(path, renamed); relocateSelection(path, renamed) }}
            onCopyItem={async (from, to) => { await runOp([from, to], () => tree.copyItem(from, to)) }}
            onMoveItem={async (from, to) => { await runOp([from, to], () => tree.moveItem(from, to), from); relocateBranch(from, to); relocateSelection(from, to) }}
          />
        ),
      }}
    >
      {(controls) => (
        <main className="flex h-full min-h-0 min-w-0 flex-col bg-[var(--nova-bg)] text-[var(--nova-text)]">
          <div className="nova-files-toolbar flex h-11 shrink-0 items-center gap-2 border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 sm:px-3">
            <ProjectFileBreadcrumb workspace={workspace} nodes={tree.nodes} selectedPath={selectedPath} loading={tree.loading} gitStatus={tree.gitStatus} onSelectFile={selectFile} onDirectoryExpand={tree.loadDirectory} onLoadMore={tree.loadMore} />
            {markdownDoc && <MarkdownViewToggle preview={markdownPreview} onPreviewChange={(p) => setMarkdownViews((c) => new Map(c).set(markdownDoc.path, p))} sourceLabel={t('files.editor.sourceMode')} />}
            {editor.document?.kind === 'text' && !markdownPreview && (
              <Button type="button" variant="ghost" size="icon-sm" aria-pressed={editorPreferences.wordWrap} onClick={toggleWordWrap}
                aria-label={t(editorPreferences.wordWrap ? 'files.editor.disableWordWrap' : 'files.editor.enableWordWrap')}
                className={editorPreferences.wordWrap ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : GHOST_BTN}><WrapText /></Button>
            )}
            {isEditableText ? (
              <>
                <AutosaveStatusIndicator className="nova-files-autosave" status={editor.status} error={editor.autoSaveError} onRetry={editor.retry} showSavedLabel={false} />
                <Button type="button" variant="ghost" size="icon-sm" disabled={!editor.dirty || editor.status === 'saving' || Boolean(editor.externalConflict)} onClick={() => void editor.flush(true)} aria-label={t('files.editor.save')} className={GHOST_BTN}><Save /></Button>
              </>
            ) : editor.document && (
              <span className="hidden shrink-0 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)] sm:inline">{t('files.editor.readOnly')}</span>
            )}
            <Button type="button" variant="ghost" size="icon-sm" className={GHOST_BTN}
              onClick={() => (controls.isMobile ? controls.openRight() : setTreeVisible(!preferences.treeVisible))}
              aria-label={t(preferences.treeVisible && !controls.isMobile ? 'files.tree.hide' : 'files.tree.open')}>
              {preferences.treeVisible && !controls.isMobile ? <PanelRightClose /> : <PanelRightOpen />}
            </Button>
          </div>
          <div className="flex min-h-0 min-w-0 flex-1 flex-col">
            {editor.document?.kind === 'text' && (
              <EditorPersistenceNotices
                workspace={projectId}
                fileName={editor.document.path}
                revision={editor.document.revision}
                externalConflict={editor.externalConflict}
                externalConflictSaving={editor.externalConflictSaving}
                onKeepLocal={editor.keepLocalVersion}
                onLoadExternal={editor.loadExternalVersion}
              />
            )}
            <div className="relative flex min-h-0 min-w-0 flex-1 flex-col">
              {mountedTextDoc && (
                <div
                  aria-hidden={!activeTextEditor || editor.loading || undefined}
                  className={activeTextEditor ? (editor.loading ? 'pointer-events-none invisible h-full min-h-0 min-w-0 flex-1 opacity-0' : 'h-full min-h-0 min-w-0 flex-1') : 'hidden'}
                >
                  <ProjectSourceEditor
                    key={`${projectId}:text`}
                    projectId={projectId}
                    document={mountedTextDoc}
                    value={mountedTextValue}
                    wordWrap={editorPreferences.wordWrap}
                    externalSyncVersion={editor.externalSyncVersion}
                    onWordWrapToggle={toggleWordWrap}
                    onChange={editor.loading ? NOOP_CHANGE : editor.setDraft}
                    onSave={() => { if (!editor.loading) void editor.flush(true) }}
                  />
                </div>
              )}
              {editor.loading ? <LoadingState label={t('files.editor.loading')} className={activeTextEditor && mountedTextDoc ? 'absolute inset-0 z-10 h-full min-h-0 bg-[var(--nova-bg)]' : 'h-full min-h-0'} />
                : editor.error ? <EmptyState variant="page" icon={FileWarning} title={t('files.editor.loadFailed')} description={editor.error} action={{ label: t('common.retry'), onClick: () => void editor.reload() }} />
                : markdownDoc && markdownPreview ? <ProjectMarkdownPreview projectId={projectId} path={markdownDoc.path} content={editor.draft} onOpenFile={(p) => void selectFile(p)} />
                : editor.document && editor.document.kind !== 'text' ? <ProjectSourceEditor key={`${projectId}:${editor.document.path}`} projectId={projectId} document={editor.document} value={editor.draft} wordWrap={editorPreferences.wordWrap} externalSyncVersion={editor.externalSyncVersion} onWordWrapToggle={toggleWordWrap} onChange={editor.setDraft} onSave={() => void editor.flush(true)} />
                : !mountedTextDoc ? <EmptyState variant="page" icon={FileCode2} title={t('files.editor.noSelection')} description={t('files.editor.noSelectionDescription')} /> : null}
            </div>
          </div>
        </main>
      )}
    </AdaptiveSurface>
  )
}
