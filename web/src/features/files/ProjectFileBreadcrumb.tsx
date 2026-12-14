import type { FileTree, GitStatusEntry } from '@pierre/trees'
import { Copy, ExternalLink, Loader2, MoreHorizontal } from 'lucide-react'
import { Fragment, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { FileTreeMenu, FileTreeMenuItem, FileTreeMenuSeparator } from '@/components/file-tree/FileTreeMenu'
import { NovaFileTree } from '@/components/file-tree/NovaFileTree'
import { applicationFileTreePath, canonicalFileTreePath, writeClipboardText } from '@/components/file-tree/paths'
import { Breadcrumb, BreadcrumbItem, BreadcrumbLink, BreadcrumbList, BreadcrumbPage, BreadcrumbSeparator } from '@/components/ui/breadcrumb'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { projectFileTreeProjection, type ProjectFileExplorerNode } from '@/features/project-explorer/model'
import { absoluteProjectPath } from '@/features/project-explorer/operations'
import { toast } from '@/lib/toast'

const noop = () => {}

export function ProjectFileSnapshotBreadcrumb({ workspace, nodes, selectedPath, onSelectFile }: {
  workspace: string; nodes: readonly ProjectFileExplorerNode[]; selectedPath: string; onSelectFile: (path: string) => unknown
}) {
  return <ProjectFileBreadcrumb workspace={workspace} nodes={nodes} selectedPath={selectedPath} loading={false} onSelectFile={onSelectFile} onDirectoryExpand={noop} onLoadMore={noop} />
}

export function ProjectFileBreadcrumb({ workspace, nodes, selectedPath, loading, gitStatus = [], onSelectFile, onDirectoryExpand, onLoadMore }: {
  workspace: string; nodes: readonly ProjectFileExplorerNode[]; selectedPath: string | null; loading: boolean
  gitStatus?: readonly GitStatusEntry[]; onSelectFile: (path: string) => unknown
  onDirectoryExpand: (path: string) => void | Promise<void>; onLoadMore: (path: string) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [openSegment, setOpenSegment] = useState<string | null>(null)
  const breadcrumbRef = useRef<HTMLElement>(null)
  const normalizedWorkspace = workspace.replace(/[\\/]+$/, '')

  const { segments, selectedDirs } = useMemo(() => {
    const parts = selectedPath?.split('/').filter(Boolean) ?? []
    return {
      segments: [
        { key: 'workspace', label: normalizedWorkspace.split(/[\\/]/).at(-1) || t('files.title'), parentPath: null as string | null },
        ...parts.map((label, i) => ({ key: parts.slice(0, i + 1).join('/'), label, parentPath: parts.slice(0, i).join('/') })),
      ],
      selectedDirs: parts.slice(0, -1).map((_, i) => parts.slice(0, i + 1).join('/')),
    }
  }, [normalizedWorkspace, selectedPath, t])

  const directories = useMemo(() => {
    const index = new Map<string, ProjectFileExplorerNode>()
    const visit = (items: readonly ProjectFileExplorerNode[]) => {
      for (const item of items) { if (item.type === 'dir') index.set(item.path, item); if (item.children) visit(item.children) }
    }
    visit(nodes)
    return index
  }, [nodes])

  useEffect(() => {
    const el = breadcrumbRef.current
    if (!el) return
    const reveal = () => { el.scrollLeft = el.scrollWidth }
    reveal()
    const observer = new ResizeObserver(reveal)
    observer.observe(el)
    return () => observer.disconnect()
  }, [selectedPath])

  return (
    <Breadcrumb ref={breadcrumbRef} aria-label={t('files.breadcrumb.label')} title={selectedPath ? `${normalizedWorkspace}/${selectedPath}` : workspace} className="nova-file-breadcrumb min-w-0 flex-1 overflow-x-auto">
      <BreadcrumbList className="min-w-max flex-nowrap gap-0 text-xs">
        {segments.map((seg, idx) => {
          const isCurrent = idx === segments.length - 1
          const menuNodes = !seg.parentPath ? nodes : directories.get(seg.parentPath)?.children ?? []
          const defaultExpandedPath = seg.key === 'workspace' ? (selectedDirs[0] ?? null) : selectedDirs.includes(seg.key) ? seg.key : isCurrent ? seg.parentPath : null
          const child = defaultExpandedPath && selectedPath?.startsWith(`${defaultExpandedPath}/`) ? selectedPath.slice(defaultExpandedPath.length + 1).split('/')[0] : null
          const focusedPath = child ? `${defaultExpandedPath}/${child}` : selectedPath
          const triggerLabel = t('files.breadcrumb.browse', { name: seg.label })
          return (
            <Fragment key={seg.key}>
              {idx > 0 && <BreadcrumbSeparator className="mx-0.5 shrink-0" />}
              <BreadcrumbItem className="min-w-0 shrink-0 gap-0">
                <Popover open={openSegment === seg.key} onOpenChange={(open) => setOpenSegment(open ? seg.key : null)}>
                  <PopoverTrigger asChild>
                    {isCurrent ? (
                      <Button type="button" variant="ghost" size="sm" aria-current="page" aria-label={triggerLabel} className="min-w-0 justify-start px-1.5">
                        <BreadcrumbPage role="presentation" aria-current={undefined} aria-disabled={undefined} className="whitespace-nowrap font-medium">{seg.label}</BreadcrumbPage>
                      </Button>
                    ) : (
                      <BreadcrumbLink asChild>
                        <Button type="button" variant="ghost" size="sm" aria-label={triggerLabel} className="max-w-48 min-w-0 justify-start px-1.5"><span className="truncate">{seg.label}</span></Button>
                      </BreadcrumbLink>
                    )}
                  </PopoverTrigger>
                  <PopoverContent align="start" sideOffset={6} className="nova-panel w-[min(32rem,calc(100vw-1rem))] gap-0 border border-[var(--nova-border)] bg-[var(--nova-surface)] p-1.5 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
                    <div className="flex h-[min(60dvh,30rem)] min-h-40 flex-col overflow-hidden overscroll-contain">
                      {loading && !nodes.length ? <div className="px-3 py-5 text-center text-xs text-[var(--nova-text-faint)]">{t('files.tree.loading')}</div>
                        : menuNodes.length > 0 ? (
                          <ProjectBreadcrumbTree nodes={menuNodes} workspace={workspace} selectedPath={selectedPath} defaultExpandedPath={defaultExpandedPath} focusedPath={focusedPath}
                            onSelectFile={(p) => { setOpenSegment(null); return onSelectFile(p) }} onDirectoryExpand={onDirectoryExpand} onLoadMore={onLoadMore} gitStatus={gitStatus} />
                        ) : <div className="px-3 py-5 text-center text-xs text-[var(--nova-text-faint)]">{t('files.breadcrumb.empty')}</div>}
                    </div>
                  </PopoverContent>
                </Popover>
              </BreadcrumbItem>
            </Fragment>
          )
        })}
      </BreadcrumbList>
    </Breadcrumb>
  )
}

function ProjectBreadcrumbTree({ nodes, workspace, selectedPath, defaultExpandedPath, focusedPath, onSelectFile, onDirectoryExpand, onLoadMore, gitStatus }: {
  nodes: readonly ProjectFileExplorerNode[]; workspace: string; selectedPath: string | null; defaultExpandedPath: string | null; focusedPath: string | null
  onSelectFile: (path: string) => unknown; onDirectoryExpand: (path: string) => void | Promise<void>; onLoadMore: (path: string) => void | Promise<void>; gitStatus: readonly GitStatusEntry[]
}) {
  const { t } = useTranslation()
  const treeRef = useRef<FileTree | null>(null)
  const projection = useMemo(() => projectFileTreeProjection(nodes), [nodes])
  const initialExpandedPaths = useMemo(() => (defaultExpandedPath ? [canonicalFileTreePath(defaultExpandedPath, true)] : []), [defaultExpandedPath])
  const mergedGitStatus = useMemo(() => {
    const statuses = new Map(gitStatus.map((e) => [e.path, e]))
    for (const node of projection.nodesByPath.values()) {
      if (node.ignored) { const p = canonicalFileTreePath(node.path, node.type === 'dir'); statuses.set(p, { path: p, status: 'ignored' }) }
    }
    return [...statuses.values()]
  }, [gitStatus, projection.nodesByPath])
  const loadingMore = projection.incompletePaths.some((path) => findMoreNode(nodes, path)?.loading)
  const selectedPaths = useMemo(() => (selectedPath ? [selectedPath] : []), [selectedPath])

  useEffect(() => {
    if (!focusedPath) return
    const path = canonicalFileTreePath(focusedPath, projection.nodesByPath.get(focusedPath)?.type === 'dir')
    if (treeRef.current?.getItem(path)) treeRef.current.scrollToPath(path, { focus: false, offset: 'center' })
  }, [focusedPath, projection.nodesByPath])

  const copyPath = (value: string, path: string) => void writeClipboardText(value).catch((cause) => {
    console.error('[features/files/ProjectFileBreadcrumb.tsx] copying a breadcrumb path failed', { path, cause })
    toast.error(t('files.tree.copyPathFailed'))
  })

  return (
    <>
      <NovaFileTree ref={treeRef} paths={projection.paths} presorted ariaLabel={t('files.breadcrumb.browser')} searchLabel={t('files.tree.search')}
        initialExpansion="closed" initialExpandedPaths={initialExpandedPaths} selectedPaths={selectedPaths} gitStatus={mergedGitStatus}
        onSelectionChange={(paths) => { const p = applicationFileTreePath(paths.at(-1) ?? ''); if (projection.nodesByPath.get(p)?.type === 'file') void Promise.resolve(onSelectFile(p)) }}
        onDirectoryExpand={(path) => onDirectoryExpand(applicationFileTreePath(path))}
        renderContextMenu={(item, context) => {
          const path = applicationFileTreePath(item.path), node = projection.nodesByPath.get(path)
          if (!node) return null
          const run = (fn: () => void) => { context.close(); fn() }
          return (
            <FileTreeMenu anchorRect={context.anchorRect}>
              {node.type === 'file' && (<><FileTreeMenuItem onClick={() => run(() => { void Promise.resolve(onSelectFile(path)) })}><ExternalLink />{t('changes.openFile')}</FileTreeMenuItem><FileTreeMenuSeparator /></>)}
              <FileTreeMenuItem onClick={() => run(() => copyPath(absoluteProjectPath(workspace, path), path))}><Copy />{t('sidebar.copyPath')}</FileTreeMenuItem>
              <FileTreeMenuItem onClick={() => run(() => copyPath(path, path))}><Copy />{t('sidebar.copyRelativePath')}</FileTreeMenuItem>
            </FileTreeMenu>
          )
        }} />
      {projection.incompletePaths.length > 0 && (
        <button type="button" disabled={loadingMore} className="mt-1 flex h-7 shrink-0 items-center justify-center gap-1 rounded text-[11px] text-[var(--nova-accent)] hover:bg-[var(--nova-hover)] disabled:opacity-50"
          onClick={() => void Promise.resolve(onLoadMore(projection.incompletePaths[0])).catch((cause) => console.error('[features/files/ProjectFileBreadcrumb.tsx] loading a breadcrumb directory page failed', { path: projection.incompletePaths[0], cause }))}>
          {loadingMore ? <Loader2 className="size-3.5 animate-spin" /> : <MoreHorizontal className="size-3.5" />}
          {t(loadingMore ? 'files.tree.loadingMore' : 'files.tree.loadMore')}
        </button>
      )}
    </>
  )
}

function findMoreNode(nodes: readonly ProjectFileExplorerNode[], path: string): ProjectFileExplorerNode | null {
  for (const node of nodes) {
    if (node.type === 'more' && node.path === path) return node
    const child = node.children ? findMoreNode(node.children, path) : null
    if (child) return child
  }
  return null
}
