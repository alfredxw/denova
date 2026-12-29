import {
  prepareFileTreeInput, preparePresortedFileTreeInput,
  type ContextMenuItem, type ContextMenuOpenContext, type ContextMenuTriggerMode, type FileTree as FileTreeModel,
  type FileTreeDragAndDropConfig, type FileTreeInitialExpansion, type FileTreeRenamingConfig,
  type FileTreeRowDecorationRenderer, type GitStatusEntry,
} from '@pierre/trees'
import { FileTree, useFileTree } from '@pierre/trees/react'
import { useTheme } from 'next-themes'
import { forwardRef, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, type KeyboardEventHandler, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import { expandedFileTreePathsForReset } from './paths'
import './NovaFileTree.css'

const BASE_CSS = `[data-type="item"][data-item-focused="true"]:not(:focus-visible)::before{outline:none}
[data-type="item"]:not([data-item-git-status]):not([data-item-contains-git-change="true"])>[data-item-section="git"]{display:none}
[data-type="item"][data-item-context-menu-button-visibility="when-needed"]:not(:hover):not(:focus-visible):not([data-item-context-hover="true"])>[data-item-section="action"]{display:none}
[data-nova-file-tree-display-name]>:not([data-nova-file-tree-display-name-value]){display:none}[data-nova-file-tree-display-name-value]{white-space:nowrap}`
const COLOR_ONLY_CSS = '\n[data-type="item"]>[data-item-section="git"]{display:none}'

export interface NovaFileTreeProps {
  paths: readonly string[]; presorted?: boolean; ariaLabel: string; searchLabel: string; className?: string
  initialExpansion?: FileTreeInitialExpansion; initialExpandedPaths?: readonly string[]; selectedPaths?: readonly string[]
  gitStatus?: readonly GitStatusEntry[]; gitStatusPresentation?: 'lane' | 'color-only'
  dragAndDrop?: false | FileTreeDragAndDropConfig; renaming?: false | FileTreeRenamingConfig
  getDisplayName?: (path: string) => string | null; renderRowDecoration?: FileTreeRowDecorationRenderer
  renderContextMenu?: (item: ContextMenuItem, context: ContextMenuOpenContext) => ReactNode
  contextMenuTriggerMode?: ContextMenuTriggerMode; onSelectionChange?: (paths: readonly string[]) => void
  onDirectoryExpandedChange?: (path: string, expanded: boolean) => void; onDirectoryExpand?: (path: string) => void | Promise<void>
  onScrollOffsetChange?: (offset: number) => void; onKeyDownCapture?: KeyboardEventHandler<HTMLElement>
}

const setAttr = (el: Element | null, name: string, value: string) => { if (el?.getAttribute(name) !== value) el?.setAttribute(name, value) }
const baseName = (path: string) => { const v = path.endsWith('/') ? path.slice(0, -1) : path; return v.slice(v.lastIndexOf('/') + 1) }
const rememberExpansion = (model: FileTreeModel, state: Map<string, boolean>) => {
  for (const row of model.getVisibleRows(0, Math.max(0, model.getVisibleCount() - 1))) if (row.kind === 'directory') state.set(row.path, row.isExpanded)
}

function whenHostReady<T>(getTarget: () => T | null | undefined, attach: (target: T) => (() => void) | void) {
  let retry = 0, cleanup: (() => void) | void
  const connect = () => {
    const target = getTarget()
    if (!target) { retry = window.setTimeout(connect, 0); return }
    cleanup = attach(target)
  }
  connect()
  return () => { window.clearTimeout(retry); cleanup?.() }
}

function setDisplayName(container: HTMLElement | null, displayName: string | null) {
  if (!container) return
  const current = [...container.children].find((c) => c.hasAttribute('data-nova-file-tree-display-name-value'))
  if (!displayName || container.querySelector('[data-item-rename-input]')) { current?.remove(); container.removeAttribute('data-nova-file-tree-display-name'); return }
  const node = current ?? container.ownerDocument.createElement('span')
  if (!current) { node.setAttribute('data-nova-file-tree-display-name-value', ''); container.append(node) }
  if (node.textContent !== displayName) node.textContent = displayName
  container.setAttribute('data-nova-file-tree-display-name', '')
}

function localizeTree(host: HTMLElement, labels: { ariaLabel: string; searchLabel: string; optionsLabel: string; renameLabel: string; getDisplayName?: (p: string) => string | null; git: Record<string, string> }) {
  const root = host.shadowRoot
  if (!root) return
  setAttr(root.querySelector('[role="tree"]'), 'aria-label', labels.ariaLabel)
  const search = root.querySelector<HTMLInputElement>('[data-file-tree-search-input]')
  if (search) { if (search.placeholder !== labels.searchLabel) search.placeholder = labels.searchLabel; setAttr(search, 'aria-label', labels.searchLabel) }
  setAttr(root.querySelector('[data-type="context-menu-trigger"]'), 'aria-label', labels.optionsLabel)
  for (const input of root.querySelectorAll<HTMLInputElement>('[data-item-rename-input]')) {
    setAttr(input, 'aria-label', labels.renameLabel.replace('{{name}}', input.closest<HTMLElement>('[data-item-path]')?.dataset.itemPath ?? ''))
  }
  for (const row of root.querySelectorAll<HTMLElement>('[data-item-path]')) {
    const flattened = row.querySelectorAll<HTMLElement>('[data-item-flattened-subitem]')
    if (flattened.length > 0) {
      setAttr(row, 'aria-label', [...flattened].map((seg) => {
        const p = seg.dataset.itemFlattenedSubitem ?? '', d = labels.getDisplayName?.(p) ?? null
        setDisplayName(seg, d); return d ?? baseName(p)
      }).join(' / '))
    } else {
      const p = row.dataset.itemPath ?? '', d = labels.getDisplayName?.(p) ?? null
      setDisplayName(row.querySelector<HTMLElement>('[data-item-section="content"]'), d)
      setAttr(row, 'aria-label', d ?? baseName(p))
    }
    const git = row.querySelector('[data-item-section="git"]')
    if (git) setAttr(git, 'title', (row.dataset.itemGitStatus && labels.git[row.dataset.itemGitStatus]) || labels.git.descendant)
  }
}

export const NovaFileTree = forwardRef<FileTreeModel, NovaFileTreeProps>(function NovaFileTree({
  paths, presorted = false, ariaLabel, searchLabel, className, initialExpansion = 'closed', initialExpandedPaths = [], selectedPaths = [],
  gitStatus = [], gitStatusPresentation = 'lane', dragAndDrop = false, renaming = false, getDisplayName, renderRowDecoration,
  renderContextMenu, contextMenuTriggerMode = 'both', onSelectionChange, onDirectoryExpandedChange, onDirectoryExpand, onScrollOffsetChange, onKeyDownCapture,
}, ref) {
  const { t } = useTranslation()
  const { resolvedTheme } = useTheme()
  const preparedInput = useMemo(() => (presorted ? preparePresortedFileTreeInput(paths) : prepareFileTreeInput(paths)), [paths, presorted])
  const live = useRef({ dragAndDrop, renaming, renderRowDecoration, onSelectionChange, onDirectoryExpandedChange, onDirectoryExpand })
  live.current = { dragAndDrop, renaming, renderRowDecoration, onSelectionChange, onDirectoryExpandedChange, onDirectoryExpand }
  const flagsRef = useRef({ syncingSelection: false, syncingPaths: false })
  const expandedStateRef = useRef(new Map<string, boolean>())
  const initialPreparedRef = useRef(preparedInput)

  const { model } = useFileTree({
    preparedInput, density: 'default', flattenEmptyDirectories: true, initialExpansion, initialExpandedPaths, initialSelectedPaths: selectedPaths,
    fileTreeSearchMode: 'hide-non-matches', icons: { set: 'complete', colored: true }, search: true, searchBlurBehavior: 'retain', stickyFolders: true,
    unsafeCSS: gitStatusPresentation === 'color-only' ? `${BASE_CSS}${COLOR_ONLY_CSS}` : BASE_CSS,
    composition: renderContextMenu ? { contextMenu: { enabled: true, triggerMode: contextMenuTriggerMode, buttonVisibility: 'when-needed' } } : undefined,
    dragAndDrop: dragAndDrop ? {
      canDrag: (p) => (live.current.dragAndDrop || null)?.canDrag?.(p) ?? true,
      canDrop: (e) => (live.current.dragAndDrop || null)?.canDrop?.(e) ?? true,
      onDropComplete: (e) => (live.current.dragAndDrop || null)?.onDropComplete?.(e),
      onDropError: (err, e) => (live.current.dragAndDrop || null)?.onDropError?.(err, e),
    } : false,
    renaming: renaming ? {
      canRename: (i) => (live.current.renaming || null)?.canRename?.(i) ?? true,
      onRename: (e) => (live.current.renaming || null)?.onRename?.(e),
      onError: (err) => (live.current.renaming || null)?.onError?.(err),
    } : false,
    renderRowDecoration: (ctx) => live.current.renderRowDecoration?.(ctx) ?? null,
    onSelectionChange: (next) => { if (!flagsRef.current.syncingSelection) live.current.onSelectionChange?.(next) },
  })
  useImperativeHandle(ref, () => model, [model])

  useLayoutEffect(() => {
    if (initialPreparedRef.current === preparedInput) return
    initialPreparedRef.current = preparedInput
    flagsRef.current.syncingPaths = true
    try {
      expandedStateRef.current.clear()
      model.resetPaths({ preparedInput, initialExpandedPaths: expandedFileTreePathsForReset(paths, initialExpansion, initialExpandedPaths) })
      rememberExpansion(model, expandedStateRef.current)
    } finally { flagsRef.current.syncingPaths = false }
  }, [initialExpandedPaths, initialExpansion, model, paths, preparedInput])

  useLayoutEffect(() => { model.setGitStatus(gitStatus) }, [gitStatus, model])

  useLayoutEffect(() => {
    flagsRef.current.syncingSelection = true
    try {
      const desired = new Set(selectedPaths)
      for (const p of model.getSelectedPaths()) if (!desired.has(p)) model.getItem(p)?.deselect()
      for (const p of desired) { const item = model.getItem(p); if (item && !item.isSelected()) item.select() }
    } finally { flagsRef.current.syncingSelection = false }
  }, [model, selectedPaths])

  useEffect(() => {
    rememberExpansion(model, expandedStateRef.current)
    return model.subscribe(() => {
      if (flagsRef.current.syncingPaths || model.isSearchOpen()) return
      for (const row of model.getVisibleRows(0, Math.max(0, model.getVisibleCount() - 1))) {
        if (row.kind !== 'directory') continue
        const prev = expandedStateRef.current.get(row.path)
        expandedStateRef.current.set(row.path, row.isExpanded)
        if (prev === undefined || prev === row.isExpanded) continue
        live.current.onDirectoryExpandedChange?.(row.path, row.isExpanded)
        if (row.isExpanded) void Promise.resolve(live.current.onDirectoryExpand?.(row.path)).catch((cause) => console.error('[components/file-tree/NovaFileTree.tsx] expanding a directory failed', { path: row.path, cause }))
      }
    })
  }, [model])

  useEffect(() => whenHostReady(() => model.getFileTreeContainer(), (host) => {
    host.style.colorScheme = resolvedTheme === 'light' ? 'light' : 'dark'
    const git = Object.fromEntries(['added', 'deleted', 'ignored', 'modified', 'renamed', 'untracked', 'descendant'].map((k) => [k, t(`files.tree.git.${k}`)]))
    const observeOpts: MutationObserverInit = { attributes: true, attributeFilter: ['data-item-path', 'data-item-flattened-subitem'], childList: true, subtree: true }
    let observer: MutationObserver | null = null
    let queued = false
    let disposed = false
    const localize = () => {
      queued = false
      if (disposed) return
      observer?.disconnect()
      try {
        localizeTree(host, { ariaLabel, searchLabel, optionsLabel: t('sidebar.moreActions'), renameLabel: t('files.tree.renameInput'), getDisplayName, git })
      } finally {
        if (observer && host.shadowRoot) observer.observe(host.shadowRoot, observeOpts)
      }
    }
    // Coalesce burst mutations before paint via microtask so raw filenames never flash for 1 frame.
    const scheduleLocalize = () => {
      if (queued || disposed) return
      queued = true
      queueMicrotask(localize)
    }
    observer = new MutationObserver(scheduleLocalize)
    localize()
    return () => { disposed = true; observer?.disconnect(); observer = null }
  }), [ariaLabel, getDisplayName, model, resolvedTheme, searchLabel, t])

  useEffect(() => {
    if (!onScrollOffsetChange) return
    return whenHostReady(() => model.getFileTreeContainer()?.shadowRoot?.querySelector<HTMLElement>('[data-file-tree-virtualized-scroll]'), (scroll) => {
      const report = () => onScrollOffsetChange(scroll.scrollTop)
      scroll.addEventListener('scroll', report, { passive: true })
      report()
      return () => scroll.removeEventListener('scroll', report)
    })
  }, [model, onScrollOffsetChange])

  return <FileTree model={model} aria-label={ariaLabel} className={cn('nova-file-tree', className)} renderContextMenu={renderContextMenu} onKeyDownCapture={onKeyDownCapture} />
})
