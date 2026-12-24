import {
  preparePresortedFileTreeInput, type ContextMenuItem as TreeContextMenuItem, type ContextMenuOpenContext,
  type FileTree, type FileTreeDirectoryHandle, type FileTreeDropResult, type FileTreeRenameEvent, type GitStatusEntry,
} from '@pierre/trees'
import {
  ClipboardPaste, Copy, CopyPlus, Eye, EyeOff, FilePlus, FilePlus2, FolderPlus, FolderSearch,
  ListCollapse, Loader2, LocateFixed, MoreHorizontal, Pencil, RefreshCw, Scissors, Trash2,
} from 'lucide-react'
import { memo, useCallback, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { LoadingState } from '@/components/common/LoadingState'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { FileTreeMenu, FileTreeMenuItem, FileTreeMenuSeparator, FileTreeMenuShortcut } from '@/components/file-tree/FileTreeMenu'
import '@/components/file-tree/FileTreeMenu.css'
import { NovaFileTree } from '@/components/file-tree/NovaFileTree'
import { applicationFileTreePath, canonicalFileTreePath, writeClipboardText } from '@/components/file-tree/paths'
import { fileTreeMenuPlatformPresentation } from '@/components/file-tree/platform'
import { DeleteConfirmDialog } from '@/components/Sidebar/DeleteConfirmDialog'
import { ContextMenu, ContextMenuContent, ContextMenuItem, ContextMenuSeparator, ContextMenuTrigger } from '@/components/ui/context-menu'
import { TooltipProvider } from '@/components/ui/tooltip'
import { revealProjectFile } from '@/lib/api-client/project-files'
import { projectFileTreeProjection, type ProjectExplorerExtensions, type ProjectFileExplorerNode } from './model'
import {
  absoluteProjectPath, buildProjectFileDuplicatePlan, buildProjectFilePastePlan, joinProjectPath,
  projectBaseName, projectParentPath, removeNestedProjectPaths, type ProjectFileClipboard, type ProjectFileTransfer,
} from './operations'

interface ProjectExplorerPaneProps {
  projectId: string; nodes: readonly ProjectFileExplorerNode[]; workspace: string; selectedPath: string | null
  expandedPaths: readonly string[]; gitStatus?: readonly GitStatusEntry[]; loading: boolean
  loadingPaths: ReadonlySet<string>; error: string | null; onSelectFile: (path: string) => void
  onDirectoryExpand: (path: string) => void | Promise<void>; onDirectoryExpandedChange: (path: string, expanded: boolean) => void
  onCollapseAll: () => void; onLoadMore: (path: string) => void | Promise<void>
  onCreateItem: (path: string, type: 'file' | 'dir') => Promise<void>; onDeleteItem: (path: string) => Promise<void>
  onRenameItem: (path: string, newName: string) => Promise<void>; onCopyItem: (from: string, to: string) => Promise<void>
  onMoveItem: (from: string, to: string) => Promise<void>; onRefresh: () => void | Promise<void>
  extensions?: ProjectExplorerExtensions
}

const ACTION_BTN_CLS = 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:pointer-events-auto'
const HIDDEN_CHAPTER_AFFIX_RE = /^(?:ch|s)\d{5}[-_ ]+(.+)\.(?:md|txt)$/i
const HIDDEN_VOLUME_PREFIX_RE = /^(?:v|ch)\d{5}[-_ ]+(.+)$/i
const hasTreeRowTarget = (e: { nativeEvent: Event }) => e.nativeEvent.composedPath().some((t) => t instanceof HTMLElement && t.hasAttribute('data-item-path'))

/** Virtualized editable project Explorer shared by Writing and Game layouts. */
export const ProjectExplorerPane = memo(function ProjectExplorerPane({
  projectId, nodes, workspace, selectedPath, expandedPaths, gitStatus = [], loading, loadingPaths, error,
  onSelectFile, onDirectoryExpand, onDirectoryExpandedChange, onCollapseAll, onLoadMore,
  onCreateItem, onDeleteItem, onRenameItem, onCopyItem, onMoveItem, onRefresh, extensions = {},
}: ProjectExplorerPaneProps) {
  const { t } = useTranslation()
  const treeRef = useRef<FileTree | null>(null)
  const authoritativeRef = useRef({ nodes, expandedPaths })
  authoritativeRef.current = { nodes, expandedPaths }
  const pendingDraftRef = useRef<{ path: string; type: 'file' | 'dir' } | null>(null)
  const pendingRootCreateRef = useRef<'file' | 'dir' | null>(null)
  const busyRef = useRef(false)
  const [busy, setBusy] = useState(false)
  const [hideAffixes, setHideAffixes] = useState(true)
  const [clipboard, setClipboard] = useState<ProjectFileClipboard | null>(null)
  const [deletePaths, setDeletePaths] = useState<string[]>([])

  const projection = useMemo(() => projectFileTreeProjection(nodes), [nodes])
  const platform = useMemo(fileTreeMenuPlatformPresentation, [])
  const canonicalExpanded = useMemo(() => expandedPaths.map((p) => canonicalFileTreePath(p, true)), [expandedPaths])
  const canonicalSelected = useMemo(() => (selectedPath ? [selectedPath] : []), [selectedPath])
  const mergedGitStatus = useMemo(() => {
    const map = new Map(gitStatus.map((e) => [e.path, e]))
    for (const node of projection.nodesByPath.values()) {
      if (!node.ignored) continue
      const p = canonicalFileTreePath(node.path, node.type === 'dir')
      map.set(p, { path: p, status: 'ignored' })
    }
    return [...map.values()]
  }, [gitStatus, projection.nodesByPath])

  const getDisplayName = useCallback((path: string) => {
    if (!hideAffixes) return null
    const node = projection.nodesByPath.get(applicationFileTreePath(path))
    if (!node?.path.startsWith('chapters/')) return null
    return (node.type === 'file' ? node.name.match(HIDDEN_CHAPTER_AFFIX_RE)?.[1] : node.type === 'dir' ? node.name.match(HIDDEN_VOLUME_PREFIX_RE)?.[1] : null) ?? null
  }, [hideAffixes, projection.nodesByPath])

  const resetToAuthoritative = useCallback(() => {
    const { nodes: curNodes, expandedPaths: curExp } = authoritativeRef.current
    treeRef.current?.resetPaths({ preparedInput: preparePresortedFileTreeInput(projectFileTreeProjection(curNodes).paths), initialExpandedPaths: curExp.map((p) => canonicalFileTreePath(p, true)) })
  }, [])

  const selectPaths = useCallback((paths: readonly string[]) => {
    const tree = treeRef.current
    if (!tree) return
    const { nodesByPath } = projectFileTreeProjection(authoritativeRef.current.nodes)
    const desired = paths.map((p) => canonicalFileTreePath(p, nodesByPath.get(p)?.type === 'dir'))
    for (const p of tree.getSelectedPaths()) tree.getItem(p)?.deselect()
    for (const p of desired) tree.getItem(p)?.select()
    const last = desired.at(-1)
    if (last) tree.scrollToPath(last, { focus: true, offset: 'nearest' })
  }, [])

  const runOp = useCallback(async (op: string, mutate: () => Promise<void>, nextSelection?: readonly string[]) => {
    if (busyRef.current) return
    busyRef.current = true; setBusy(true)
    try { await mutate(); if (nextSelection) selectPaths(nextSelection) }
    catch (cause) { console.error('[ProjectExplorerPane] tree operation failed', { op, cause }); resetToAuthoritative() }
    finally { busyRef.current = false; setBusy(false) }
  }, [resetToAuthoritative, selectPaths])

  const runTransfers = useCallback((op: string, transfers: readonly ProjectFileTransfer[], fn: (src: string, dst: string) => Promise<void>) => {
    if (!transfers.length) return
    void runOp(op, async () => {
      let firstError: unknown
      for (const { source, destination } of transfers) { try { await fn(source, destination) } catch (e) { if (firstError === undefined) firstError = e } }
      if (firstError !== undefined) throw firstError
    }, transfers.map((i) => i.destination))
  }, [runOp])

  const beginCreate = useCallback((type: 'file' | 'dir', explicitParent?: string) => {
    const tree = treeRef.current
    if (busyRef.current || !tree) return
    const focused = applicationFileTreePath(tree.getFocusedPath() ?? '')
    const parent = explicitParent ?? (projection.nodesByPath.get(focused)?.type === 'dir' ? focused : projectParentPath(focused))
    const baseName = t(type === 'dir' ? 'files.tree.newDirectoryName' : 'files.tree.newFileName')
    let placeholder = canonicalFileTreePath(joinProjectPath(parent, baseName), type === 'dir')
    for (let n = 2; tree.getItem(placeholder); n += 1) placeholder = canonicalFileTreePath(joinProjectPath(parent, `${baseName} ${n}`), type === 'dir')
    pendingDraftRef.current = { path: applicationFileTreePath(placeholder), type }
    tree.add(placeholder)
    if (!tree.startRenaming(placeholder, { removeIfCanceled: true })) {
      pendingDraftRef.current = null
      tree.remove(placeholder, type === 'dir' ? { recursive: true } : undefined)
    }
  }, [projection.nodesByPath, t])

  const stageClipboard = useCallback((mode: ProjectFileClipboard['mode'], paths: readonly string[]) => {
    const actionable = removeNestedProjectPaths(paths)
    if (actionable.length) setClipboard({ mode, paths: actionable })
  }, [])

  const pasteInto = useCallback((targetDir: string) => {
    if (!clipboard) return
    const transfers = buildProjectFilePastePlan(nodes, clipboard, targetDir)
    if (!transfers.length) return
    void runOp('paste', async () => {
      for (const { source, destination } of transfers) await (clipboard.mode === 'copy' ? onCopyItem : onMoveItem)(source, destination)
      if (clipboard.mode === 'cut') setClipboard(null)
    }, transfers.map((i) => i.destination))
  }, [clipboard, nodes, onCopyItem, onMoveItem, runOp])

  const copyPath = useCallback((path: string, relative: boolean) => {
    void writeClipboardText(relative ? path : absoluteProjectPath(workspace, path)).catch((cause) => {
      console.error('[ProjectExplorerPane] copying path failed', { path, relative, cause })
      toast.error(t('files.tree.copyPathFailed'))
    })
  }, [t, workspace])

  const revealItem = useCallback((path: string) => {
    void revealProjectFile(projectId, path).catch((cause) => {
      console.error('[ProjectExplorerPane] revealing file failed', { path, cause })
      toast.error(t('files.tree.revealFailed'), { description: cause instanceof Error ? cause.message : String(cause) })
    })
  }, [projectId, t])

  const renderContextMenu = useCallback((item: TreeContextMenuItem, ctx: ContextMenuOpenContext) => {
    const path = applicationFileTreePath(item.path), node = projection.nodesByPath.get(path)
    if (!node) return null
    const selected = treeRef.current?.getSelectedPaths() ?? []
    const actionPaths = selected.includes(item.path) ? removeNestedProjectPaths(selected.map(applicationFileTreePath)) : [path]
    const hasSymlink = actionPaths.some((p) => projection.nodesByPath.get(p)?.symlink)
    const createParent = node.type === 'dir' ? path : projectParentPath(path)
    const extActions = extensions.getNodeActions?.({ node, paths: actionPaths }) ?? []
    const run = (fn: () => void, restoreFocus = true) => { ctx.close({ restoreFocus }); fn() }
    return (
      <FileTreeMenu anchorRect={ctx.anchorRect}>
        {extActions.map((a) => <FileTreeMenuItem key={a.id} disabled={a.disabled || busy} onClick={() => run(a.onSelect)}>{a.icon}{a.label}</FileTreeMenuItem>)}
        {extActions.length > 0 && <FileTreeMenuSeparator />}
        <FileTreeMenuItem disabled={busy || (node.type === 'dir' && node.symlink)} onClick={() => run(() => beginCreate('file', createParent), false)}><FilePlus2 />{t('sidebar.createFile')}</FileTreeMenuItem>
        <FileTreeMenuItem disabled={busy || (node.type === 'dir' && node.symlink)} onClick={() => run(() => beginCreate('dir', createParent), false)}><FolderPlus />{t('sidebar.createDir')}</FileTreeMenuItem>
        <FileTreeMenuSeparator />
        <FileTreeMenuItem disabled={busy} onClick={() => run(() => stageClipboard('cut', actionPaths))}><Scissors />{t('sidebar.cut')}</FileTreeMenuItem>
        <FileTreeMenuItem disabled={busy || hasSymlink} onClick={() => run(() => stageClipboard('copy', actionPaths))}><Copy />{t('sidebar.copy')}<FileTreeMenuShortcut>{platform.copy}</FileTreeMenuShortcut></FileTreeMenuItem>
        {node.type === 'dir' && <FileTreeMenuItem disabled={busy || !clipboard} onClick={() => run(() => pasteInto(path))}><ClipboardPaste />{t('sidebar.paste')}</FileTreeMenuItem>}
        <FileTreeMenuSeparator />
        <FileTreeMenuItem onClick={() => run(() => copyPath(path, false))}><Copy />{t('sidebar.copyPath')}<FileTreeMenuShortcut>{platform.copyPath}</FileTreeMenuShortcut></FileTreeMenuItem>
        <FileTreeMenuItem onClick={() => run(() => copyPath(path, true))}><Copy />{t('sidebar.copyRelativePath')}<FileTreeMenuShortcut>{platform.copyRelativePath}</FileTreeMenuShortcut></FileTreeMenuItem>
        <FileTreeMenuItem disabled={busy || hasSymlink} onClick={() => run(() => runTransfers('duplicate', buildProjectFileDuplicatePlan(nodes, actionPaths), onCopyItem))}><CopyPlus />{t('sidebar.duplicate')}</FileTreeMenuItem>
        <FileTreeMenuItem onClick={() => run(() => revealItem(path))}><FolderSearch />{t(platform.revealKey)}</FileTreeMenuItem>
        <FileTreeMenuSeparator />
        <FileTreeMenuItem disabled={busy} onClick={() => run(() => { treeRef.current?.startRenaming(item.path) }, false)}><Pencil />{t('sidebar.rename')}</FileTreeMenuItem>
        <FileTreeMenuItem variant="destructive" disabled={busy} onClick={() => run(() => setDeletePaths(actionPaths))}><Trash2 />{t('sidebar.delete')}<FileTreeMenuShortcut>{platform.delete}</FileTreeMenuShortcut></FileTreeMenuItem>
      </FileTreeMenu>
    )
  }, [beginCreate, busy, clipboard, copyPath, extensions, nodes, onCopyItem, pasteInto, platform, projection.nodesByPath, revealItem, runTransfers, stageClipboard, t])

  const handleKeyDownCapture = useCallback((e: ReactKeyboardEvent<HTMLElement>) => {
    if (e.nativeEvent.composedPath().some((el) => el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement)) return
    const tree = treeRef.current
    if (!tree) return
    const focused = tree.getFocusedItem(), focusedPath = applicationFileTreePath(tree.getFocusedPath() ?? '')
    const rawSel = tree.getSelectedPaths().map(applicationFileTreePath)
    const selected = rawSel.length ? removeNestedProjectPaths(rawSel) : (focusedPath ? [focusedPath] : [])
    const cmd = e.metaKey || e.ctrlKey, key = e.key.toLowerCase(), consume = () => { e.preventDefault(); e.stopPropagation() }
    if (cmd && e.altKey && key === 'c' && focused) { consume(); copyPath(applicationFileTreePath(focused.getPath()), e.shiftKey); return }
    if (e.key === 'Enter' && focused) { consume(); if (focused.isDirectory()) (focused as FileTreeDirectoryHandle).toggle(); else onSelectFile(applicationFileTreePath(focused.getPath())); return }
    if ((e.key === 'Delete' || (e.key === 'Backspace' && cmd)) && selected.length) { consume(); setDeletePaths(selected); return }
    if (cmd && !e.altKey && key === 'c' && selected.length) { consume(); stageClipboard('copy', selected); return }
    if (cmd && key === 'x' && selected.length) { consume(); stageClipboard('cut', selected); return }
    if (cmd && key === 'v' && clipboard) { consume(); pasteInto(focused?.isDirectory() ? focusedPath : projectParentPath(focusedPath)) }
  }, [clipboard, copyPath, onSelectFile, pasteInto, stageClipboard])

  const toolbarActions = [
    { key: 'file', label: t('sidebar.createFile'), icon: <FilePlus />, cls: `${ACTION_BTN_CLS} ml-auto`, onClick: () => beginCreate('file') },
    { key: 'dir', label: t('sidebar.createDir'), icon: <FolderPlus />, cls: ACTION_BTN_CLS, onClick: () => beginCreate('dir') },
    { key: 'refresh', label: t('common.refresh'), icon: <RefreshCw className={loadingPaths.size > 0 ? 'animate-spin' : undefined} />, cls: ACTION_BTN_CLS, onClick: () => void onRefresh() },
    { key: 'affixes', label: t(hideAffixes ? 'files.tree.showWritingFilenameAffixes' : 'files.tree.hideWritingFilenameAffixes'), icon: hideAffixes ? <Eye /> : <EyeOff />, cls: ACTION_BTN_CLS, onClick: () => setHideAffixes((c) => !c) },
    { key: 'collapse', label: t('files.tree.collapseAll'), icon: <ListCollapse />, cls: ACTION_BTN_CLS, onClick: () => {
      const tree = treeRef.current
      if (tree) for (const row of [...tree.getVisibleRows(0, Math.max(0, tree.getVisibleCount() - 1))].reverse()) {
        const item = tree.getItem(row.path)
        if (item?.isDirectory() && (item as FileTreeDirectoryHandle).isExpanded()) (item as FileTreeDirectoryHandle).collapse()
      }
      onCollapseAll()
    } },
    { key: 'reveal', label: t('files.tree.revealCurrent'), icon: <LocateFixed />, cls: ACTION_BTN_CLS, disabled: !selectedPath, onClick: () => {
      const tree = treeRef.current
      if (!selectedPath || !tree || !projection.nodesByPath.has(selectedPath)) return
      const parts = selectedPath.split('/')
      for (let i = 1; i < parts.length; i += 1) {
        const item = tree.getItem(canonicalFileTreePath(parts.slice(0, i).join('/'), true))
        if (item?.isDirectory()) (item as FileTreeDirectoryHandle).expand()
      }
      tree.scrollToPath(selectedPath, { focus: true, offset: 'center' })
    } },
  ]

  const firstIncomplete = projection.incompletePaths[0]
  return (
    <aside className="flex h-full min-h-0 min-w-0 flex-col bg-[var(--nova-surface)] text-[var(--nova-text)]">
      <TooltipProvider>
        <div data-slot="project-explorer-toolbar" className="flex h-9 shrink-0 items-center gap-1 px-2">
          {toolbarActions.map(({ key, label, icon, cls, disabled, onClick }) => (
            <TooltipIconButton key={key} label={label} tooltipSide="bottom" useTooltipProvider={false} className={cls} disabled={disabled} onClick={onClick}>{icon}</TooltipIconButton>
          ))}
        </div>
      </TooltipProvider>
      {error && <div role="alert" className="shrink-0 border-b border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-[11px] text-[var(--nova-danger)]">{error}</div>}
      <div className="flex min-h-0 flex-1 flex-col">
        {loading ? <LoadingState label={t('files.tree.loading')} variant="panel" /> : (
          <ContextMenu>
            <ContextMenuTrigger asChild onContextMenu={(e) => { if (hasTreeRowTarget(e)) e.preventDefault() }}>
              <div className="relative flex h-full min-h-0 min-w-0 flex-1 px-1 pb-1" onPointerDownCapture={(e) => {
                if (!hasTreeRowTarget(e)) for (const p of treeRef.current?.getSelectedPaths() ?? []) treeRef.current?.getItem(p)?.deselect()
              }}>
                <NovaFileTree
                  ref={treeRef} paths={projection.paths} presorted ariaLabel={t('files.tree.title')} searchLabel={t('files.tree.search')}
                  initialExpandedPaths={canonicalExpanded} selectedPaths={canonicalSelected} gitStatus={mergedGitStatus} gitStatusPresentation="color-only"
                  dragAndDrop={{
                    canDrag: (paths) => !busyRef.current && paths.every((p) => projection.nodesByPath.has(applicationFileTreePath(p))),
                    canDrop: ({ draggedPaths, target }) => {
                      if (busyRef.current) return false
                      const parent = applicationFileTreePath(target.directoryPath ?? '')
                      if (projection.nodesByPath.get(parent)?.symlink) return false
                      const sources = draggedPaths.map(applicationFileTreePath)
                      return !sources.some((s) => parent === s || parent.startsWith(`${s}/`)) && sources.some((s) => projectParentPath(s) !== parent)
                    },
                    onDropComplete: (ev: FileTreeDropResult) => {
                      const parent = applicationFileTreePath(ev.target.directoryPath ?? '')
                      runTransfers('move', removeNestedProjectPaths(ev.draggedPaths.map(applicationFileTreePath)).map((source) => ({ source, destination: joinProjectPath(parent, projectBaseName(source)) })).filter((m) => m.source !== m.destination), onMoveItem)
                    },
                    onDropError: (err, drop) => { console.error('[ProjectExplorerPane] Pierre rejected drop', { err, drop }); resetToAuthoritative() },
                  }}
                  renaming={{
                    canRename: ({ path }) => !busyRef.current && (projection.nodesByPath.has(applicationFileTreePath(path)) || pendingDraftRef.current?.path === applicationFileTreePath(path)),
                    onRename: (ev: FileTreeRenameEvent) => {
                      const source = applicationFileTreePath(ev.sourcePath), dest = applicationFileTreePath(ev.destinationPath), draft = pendingDraftRef.current
                      if (draft?.path === source) { pendingDraftRef.current = null; void runOp('create', () => onCreateItem(dest, draft.type), [dest]) }
                      else void runOp('rename', () => onRenameItem(source, projectBaseName(dest)), [dest])
                    },
                    onError: (err) => console.error('[ProjectExplorerPane] Pierre rejected rename', { err }),
                  }}
                  getDisplayName={getDisplayName}
                  renderRowDecoration={({ item }) => (projection.nodesByPath.get(applicationFileTreePath(item.path))?.symlink ? { text: '↗' } : null)}
                  renderContextMenu={renderContextMenu} contextMenuTriggerMode="right-click"
                  onSelectionChange={(paths) => { const p = applicationFileTreePath(paths.at(-1) ?? ''); if (projection.nodesByPath.get(p)?.type === 'file') onSelectFile(p) }}
                  onDirectoryExpandedChange={(p, exp) => onDirectoryExpandedChange(applicationFileTreePath(p), exp)}
                  onDirectoryExpand={(p) => onDirectoryExpand(applicationFileTreePath(p))}
                  onKeyDownCapture={handleKeyDownCapture}
                />
                {projection.paths.length === 0 && <div className="pointer-events-none absolute inset-x-3 top-10 text-center text-xs text-[var(--nova-text-faint)]">{t('files.tree.empty')}</div>}
              </div>
            </ContextMenuTrigger>
            <ContextMenuContent className="nova-file-tree-menu-surface nova-file-tree-menu-radix" onCloseAutoFocus={(ev) => {
              const type = pendingRootCreateRef.current
              if (!type) return
              pendingRootCreateRef.current = null; ev.preventDefault(); beginCreate(type, '')
            }}>
              <div role="group">
                <ContextMenuItem className="nova-file-tree-menu-item" disabled={busy} onSelect={() => { pendingRootCreateRef.current = 'file' }}><FilePlus2 />{t('sidebar.createFile')}</ContextMenuItem>
                <ContextMenuItem className="nova-file-tree-menu-item" disabled={busy} onSelect={() => { pendingRootCreateRef.current = 'dir' }}><FolderPlus />{t('sidebar.createDir')}</ContextMenuItem>
              </div>
              <ContextMenuSeparator className="nova-file-tree-menu-separator" />
              <ContextMenuItem className="nova-file-tree-menu-item" disabled={busy || !clipboard} onSelect={() => pasteInto('')}><ClipboardPaste />{t('sidebar.paste')}</ContextMenuItem>
            </ContextMenuContent>
          </ContextMenu>
        )}
        {!loading && firstIncomplete && (
          <button type="button" disabled={loadingPaths.has(firstIncomplete)}
            className="mx-1 mb-1 mt-1 flex h-7 shrink-0 items-center justify-center gap-1 rounded text-[11px] text-[var(--nova-accent)] hover:bg-[var(--nova-hover)] disabled:opacity-50"
            onClick={() => void Promise.resolve(onLoadMore(firstIncomplete)).catch((cause) => console.error('[ProjectExplorerPane] loading project tree page failed', { path: firstIncomplete, cause }))}>
            {loadingPaths.has(firstIncomplete) ? <Loader2 className="size-3.5 animate-spin" /> : <MoreHorizontal className="size-3.5" />}
            {t(loadingPaths.has(firstIncomplete) ? 'files.tree.loadingMore' : 'files.tree.loadMore')}
          </button>
        )}
      </div>
      <DeleteConfirmDialog open={deletePaths.length > 0} path={deletePaths} recovery={extensions.deleteRecovery ?? 'none'} onOpenChange={(open) => { if (!open) setDeletePaths([]) }} onConfirm={async () => {
        const tree = treeRef.current, removed = removeNestedProjectPaths(deletePaths)
        const rows = tree ? tree.getVisibleRows(0, Math.max(0, tree.getVisibleCount() - 1)) : []
        const indices = removed.map((p) => rows.findIndex((r) => applicationFileTreePath(r.path) === p)).filter((i) => i >= 0)
        const first = indices.length ? Math.min(...indices) : -1
        const rem = rows.filter((r) => { const p = applicationFileTreePath(r.path); return !removed.some((root) => p === root || p.startsWith(`${root}/`)) })
        const fallback = first >= 0 ? (rem.find((r) => r.index > first) ?? rem.findLast((r) => r.index < first)) : undefined
        for (const p of removed) await onDeleteItem(p)
        setDeletePaths([])
        selectPaths(fallback ? [applicationFileTreePath(fallback.path)] : [])
      }} />
    </aside>
  )
})
