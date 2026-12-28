import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, type ReactNode } from 'react'
import { DEFAULT_THEMES, parseDiffFromFile } from '@pierre/diffs'
import { CodeView, type CodeViewHandle, type CodeViewItem, type DiffLineAnnotation, type FileDiffMetadata, type SelectedLineRange } from '@pierre/diffs/react'
import { createFileTreeIconResolver, getBuiltInSpriteSheet, type FileTreeRowDecoration } from '@pierre/trees'
import { ChevronDown, ChevronLeft, ChevronRight, Copy } from 'lucide-react'
import { useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import { NovaFileTree } from '@/components/file-tree/NovaFileTree'
import { applicationFileTreePath } from '@/components/file-tree/paths'
import { InlineCollapsiblePane } from '@/components/layout/panel-motion'
import { Button } from '@/components/ui/button'
import { toast } from '@/lib/toast'
import type { DiffFileDocument, DiffFileNavigationItem, DiffLayout } from './types'
import type { MultiFileDiffNavigation } from './use-multi-file-diff-navigation'
import '@/features/changes/review/review-diff.css'

export const LARGE_DIFF_LINE_LIMIT = 3_000
const PARSE_CACHE_MAX_ENTRIES = 48
const VERSION_CACHE_MAX_ENTRIES = 128
const DIFF_ICON_SPRITE_ID = 'nova-pierre-file-icon-sprite'
const REVIEW_GUTTER_CSS = '[data-gutter-utility-slot]{overflow:hidden}[data-utility-button]{margin-right:0}'
const fileIconResolver = createFileTreeIconResolver({ set: 'complete', colored: true })
let cachedFileIconSprite: string | null = null

function ensureDiffIconSpriteMounted() {
  if (typeof document === 'undefined' || document.getElementById(DIFF_ICON_SPRITE_ID)) return
  if (cachedFileIconSprite === null) cachedFileIconSprite = getBuiltInSpriteSheet('complete')
  const host = document.createElement('span')
  host.id = DIFF_ICON_SPRITE_ID
  host.setAttribute('aria-hidden', 'true')
  host.className = 'absolute size-0 overflow-hidden'
  host.innerHTML = cachedFileIconSprite
  document.body.appendChild(host)
}

function countLines(text: string): number {
  let lines = 1
  for (let i = 0; i < text.length; i += 1) if (text.charCodeAt(i) === 10) lines += 1
  return lines
}

function setBoundedMapEntry<K, V>(map: Map<K, V>, key: K, value: V, maxEntries: number) {
  map.delete(key)
  map.set(key, value)
  while (map.size > maxEntries) {
    const oldest = map.keys().next().value
    if (oldest === undefined) break
    map.delete(oldest)
  }
}

export interface CodeDiffSurfaceFile extends DiffFileDocument { unavailableContent?: string }

interface ParsedCacheEntry {
  source: CodeDiffSurfaceFile; diff: FileDiffMetadata; stats: { additions: number; deletions: number }
  before: string; after: string; beforeExists: boolean; afterExists: boolean
}

export function CodeDiffSurface<Annotation>({ files, navigatorFiles, navigation, layout, ariaLabel, empty, annotationsByPath, annotationRevisionByPath, renderHeaderMeta, renderHeaderAction, renderAnnotation, onLineSelectionEnd, singleFile = false }: {
  singleFile?: boolean; files: readonly CodeDiffSurfaceFile[]; navigatorFiles: readonly DiffFileNavigationItem[]; navigation: MultiFileDiffNavigation
  layout: DiffLayout; ariaLabel: string; empty: ReactNode; annotationsByPath?: ReadonlyMap<string, readonly DiffLineAnnotation<Annotation>[]>
  annotationRevisionByPath?: ReadonlyMap<string, string>; renderHeaderMeta?: (file: CodeDiffSurfaceFile) => ReactNode
  renderHeaderAction?: (file: CodeDiffSurfaceFile) => ReactNode; renderAnnotation?: (annotation: DiffLineAnnotation<Annotation>, file: CodeDiffSurfaceFile) => ReactNode
  onLineSelectionEnd?: (file: CodeDiffSurfaceFile, range: SelectedLineRange) => void
}) {
  const { t } = useTranslation()
  const { resolvedTheme } = useTheme()
  const codeViewRef = useRef<CodeViewHandle<Annotation> | null>(null)
  const pendingScrollRef = useRef<string | null>(null)
  const parseCacheRef = useRef(new Map<string, ParsedCacheEntry>())
  const versionCacheRef = useRef(new Map<string, { signature: string; version: number }>())

  useEffect(() => { ensureDiffIconSpriteMounted() }, [])

  const singleFileMode = useMemo(() => {
    if (singleFile) return true
    let lines = 0, bytes = 0
    for (const f of files) {
      bytes += f.before_content.length + f.after_content.length
      lines += Math.max(countLines(f.before_content), countLines(f.after_content))
      if (lines > LARGE_DIFF_LINE_LIMIT || bytes > 256_000) return true
    }
    return false
  }, [files, singleFile])

  const activeIndex = Math.max(0, files.findIndex((f) => f.path === navigation.activePath))
  const parsedFiles = useMemo(() => (singleFileMode ? files.slice(activeIndex, activeIndex + 1) : files).map((file) => {
    const beforeExists = file.before_exists !== false, afterExists = file.after_exists !== false
    const cached = parseCacheRef.current.get(file.path)
    if (cached && cached.before === file.before_content && cached.after === file.after_content && cached.beforeExists === beforeExists && cached.afterExists === afterExists) {
      setBoundedMapEntry(parseCacheRef.current, file.path, cached, PARSE_CACHE_MAX_ENTRIES)
      return { ...cached, source: file }
    }
    const diff = parseDiffFromFile(
      beforeExists ? { name: file.path, contents: file.before_content, cacheKey: `${file.path}:before:${file.base_revision}` } : null,
      afterExists ? { name: file.path, contents: file.after_content, cacheKey: `${file.path}:after:${file.revision}` } : null,
    )
    const stats = diff.hunks.reduce((a, h) => ({ additions: a.additions + h.additionLines, deletions: a.deletions + h.deletionLines }), { additions: 0, deletions: 0 })
    const entry: ParsedCacheEntry = { source: file, diff, stats, before: file.before_content, after: file.after_content, beforeExists, afterExists }
    setBoundedMapEntry(parseCacheRef.current, file.path, entry, PARSE_CACHE_MAX_ENTRIES)
    return entry
  }), [activeIndex, files, singleFileMode])

  const { fileByPath, parsedByPath, navigationByPath, treePaths, treeGitStatus } = useMemo(() => {
    const pMap = new Map(parsedFiles.map((f) => [f.source.path, f]))
    const navFiles = navigatorFiles.map((f) => ({ ...f, additions: pMap.get(f.path)?.stats.additions ?? f.additions, deletions: pMap.get(f.path)?.stats.deletions ?? f.deletions }))
    return {
      fileByPath: new Map(files.map((f) => [f.path, f])),
      parsedByPath: pMap,
      navigationByPath: new Map(navFiles.map((f) => [f.path, f])),
      treePaths: navFiles.map((f) => f.path),
      treeGitStatus: navFiles.map((f) => ({ path: f.path, status: f.kind })),
    }
  }, [files, navigatorFiles, parsedFiles])
  const selectedPaths = useMemo(() => (navigation.activePath ? [navigation.activePath] : []), [navigation.activePath])

  const items = useMemo<readonly CodeViewItem<Annotation>[]>(() => parsedFiles.map(({ source, diff }) => {
    const collapsed = navigation.collapsedPaths.has(source.path)
    const signature = `${source.base_revision}:${source.revision}:${collapsed ? 1 : 0}:${annotationRevisionByPath?.get(source.path) ?? ''}:${source.unavailableContent ?? ''}`
    const prev = versionCacheRef.current.get(source.path)
    const version = prev?.signature === signature ? prev.version : (prev?.version ?? 0) + 1
    setBoundedMapEntry(versionCacheRef.current, source.path, { signature, version }, VERSION_CACHE_MAX_ENTRIES)
    if (source.unavailableContent !== undefined) return { id: source.path, type: 'file', file: { name: source.path, contents: source.unavailableContent, cacheKey: `${source.path}:unavailable:${source.revision}` }, collapsed, version }
    const ann = annotationsByPath?.get(source.path)
    return { id: source.path, type: 'diff', fileDiff: diff, annotations: ann ? [...ann] : undefined, collapsed, version }
  }), [annotationRevisionByPath, annotationsByPath, navigation.collapsedPaths, parsedFiles])

  const selectFile = useCallback((path: string) => {
    const needsCommit = navigation.activePath !== path || navigation.collapsedPaths.has(path)
    pendingScrollRef.current = !singleFileMode && needsCommit ? path : null
    navigation.selectFile(path)
    if (!singleFileMode && !needsCommit) codeViewRef.current?.scrollTo({ type: 'item', id: path, align: 'start', behavior: 'instant' })
  }, [navigation, singleFileMode])

  const prevSingleFile = useRef(singleFileMode)
  useLayoutEffect(() => {
    const path = pendingScrollRef.current ?? (prevSingleFile.current ? navigation.activePath : null)
    pendingScrollRef.current = null
    if (!singleFileMode && path) codeViewRef.current?.scrollTo({ type: 'item', id: path, align: 'start', behavior: 'instant' })
    prevSingleFile.current = singleFileMode
  }, [navigation.activePath, navigation.collapsedPaths, singleFileMode])

  const syncActiveFile = useCallback((scrollTop: number, viewer: NonNullable<ReturnType<CodeViewHandle<Annotation>['getInstance']>>) => {
    if (singleFileMode || !files.length) return
    let nextPath = files[0].path
    for (const f of files) {
      const top = viewer.getTopForItem(f.path)
      if (top === undefined || top > scrollTop + 48) break
      nextPath = f.path
    }
    if (nextPath !== navigation.activePath) navigation.setActivePath(nextPath)
  }, [files, navigation, singleFileMode])

  const renderCustomHeader = useCallback((item: CodeViewItem<Annotation>) => {
    const file = fileByPath.get(item.id)
    if (!file) return null
    const parsed = parsedByPath.get(item.id)
    const collapsed = navigation.collapsedPaths.has(file.path)
    const slash = file.path.lastIndexOf('/')
    const dir = slash >= 0 ? file.path.slice(0, slash + 1) : ''
    const icon = fileIconResolver.resolveIcon('file-tree-icon-file', file.path)
    return (
      <div data-code-diff-header={file.path} className={`nova-code-diff-header group/file-header flex min-h-8 min-w-0 items-center border-l-2 pr-1.5 transition-colors hover:bg-[var(--nova-hover)] focus-within:bg-[var(--nova-hover)] ${navigation.activePath === file.path ? 'border-l-[var(--nova-accent-blue)]' : 'border-l-transparent'}`}>
        <button type="button" aria-expanded={!collapsed} aria-label={t(collapsed ? 'changes.expandFile' : 'changes.collapseFile', { path: file.path })} onClick={() => navigation.toggleFile(file.path)}
          className="flex min-w-0 flex-1 items-center gap-1.5 self-stretch px-2 text-left focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-[var(--nova-accent-blue)]">
          <ChevronDown className={`size-3 shrink-0 text-[var(--nova-text-faint)] transition-transform ${collapsed ? '-rotate-90' : ''}`} />
          <svg aria-hidden="true" data-diff-file-kind={navigationByPath.get(file.path)?.kind ?? 'modified'} data-icon-token={icon.token} viewBox={icon.viewBox ?? '0 0 16 16'} className="nova-code-diff-file-icon size-3.5 shrink-0"><use href={`#${icon.name}`} /></svg>
          <span className="min-w-0 flex-1 truncate font-mono text-[11px]"><span className="text-[var(--nova-text-faint)]">{dir}</span><span className="text-[var(--nova-text)]">{file.path.slice(dir.length)}</span></span>
        </button>
        {parsed && <span className="mr-1.5 font-mono text-[10px] text-[var(--nova-success)]">+{parsed.stats.additions}</span>}
        {parsed && <span className="mr-1.5 font-mono text-[10px] text-[var(--nova-danger)]">−{parsed.stats.deletions}</span>}
        <span className="nova-code-diff-header-meta contents">{renderHeaderMeta?.(file)}</span>
        {file.after_exists === false && <span className="mr-2 text-[10px] text-[var(--nova-danger)]">{t('changes.fileDeleted')}</span>}
        <span className="nova-code-diff-header-actions flex shrink-0 items-center gap-0.5">
          <Button type="button" size="icon-xs" variant="ghost" aria-label={t('changes.copyPath')} onClick={() => void navigator.clipboard.writeText(file.path).then(() => toast.success(t('changes.copyPathSuccess'))).catch((error) => { console.error('[features/diff/CodeDiffSurface.tsx] copying changed file path failed', { path: file.path, error }); toast.error(t('changes.copyPathFailed')) })}><Copy /></Button>
          {renderHeaderAction?.(file)}
        </span>
      </div>
    )
  }, [fileByPath, navigation, navigationByPath, parsedByPath, renderHeaderAction, renderHeaderMeta, t])

  const options = useMemo(() => ({
    theme: DEFAULT_THEMES, themeType: resolvedTheme === 'light' ? 'light' as const : 'dark' as const, diffStyle: layout,
    overflow: 'wrap' as const, diffIndicators: 'bars' as const, hunkSeparators: 'line-info-basic' as const,
    collapsedContextThreshold: 8, expansionLineCount: 20, lineDiffType: 'word-alt' as const, lineHoverHighlight: 'line' as const,
    enableGutterUtility: Boolean(onLineSelectionEnd), enableLineSelection: Boolean(onLineSelectionEnd),
    unsafeCSS: onLineSelectionEnd ? REVIEW_GUTTER_CSS : undefined, stickyHeaders: true, pointerEventsOnScroll: true,
    layout: { paddingTop: 0, paddingBottom: 0, gap: 0 }, itemMetrics: { lineHeight: 20, diffHeaderHeight: 32, spacing: 0 },
    onGutterUtilityClick: onLineSelectionEnd ? (range: SelectedLineRange, ctx: { item: CodeViewItem<Annotation> }) => { const f = fileByPath.get(ctx.item.id); if (f) onLineSelectionEnd(f, range) } : undefined,
    onLineSelectionEnd: onLineSelectionEnd ? (range: SelectedLineRange | null, ctx: { item: CodeViewItem<Annotation> }) => { const f = fileByPath.get(ctx.item.id); if (f && range) onLineSelectionEnd(f, range); codeViewRef.current?.clearSelectedLines() } : undefined,
  }), [fileByPath, layout, onLineSelectionEnd, resolvedTheme])

  const prevFile = activeIndex > 0 ? files[activeIndex - 1] : null
  const nextFile = activeIndex < files.length - 1 ? files[activeIndex + 1] : null

  return (
    <div className="nova-review-container min-h-0 flex-1">
      <div className="nova-review-layout flex h-full min-h-0">
        <main className="min-h-0 min-w-0 flex-1 overflow-hidden bg-[var(--nova-bg)]" aria-label={ariaLabel}>
          {files.length ? (
            <div className="flex h-full min-h-0 flex-col">
              {singleFileMode && (
                <div role="status" className="flex min-h-10 shrink-0 items-center gap-2 border-b border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 text-[11px] text-[var(--nova-text-muted)]">
                  <span className="min-w-0 flex-1 truncate">{t('changes.largeDiffSingleFile')}</span>
                  <span className="font-mono text-[10px] tabular-nums text-[var(--nova-text-faint)]">{activeIndex + 1}/{files.length}</span>
                  <Button type="button" size="icon-xs" variant="ghost" disabled={!prevFile} onClick={() => prevFile && selectFile(prevFile.path)} aria-label={t('changes.previousFile')}><ChevronLeft /></Button>
                  <Button type="button" size="icon-xs" variant="ghost" disabled={!nextFile} onClick={() => nextFile && selectFile(nextFile.path)} aria-label={t('changes.nextFile')}><ChevronRight /></Button>
                </div>
              )}
              <CodeView<Annotation> ref={codeViewRef} items={items} options={options} className="nova-code-diff-view min-h-0 flex-1" renderCustomHeader={renderCustomHeader} onScroll={syncActiveFile}
                renderAnnotation={renderAnnotation ? (ann, item) => { if (!('side' in ann)) return null; const f = fileByPath.get(item.id); return f ? renderAnnotation(ann, f) : null } : undefined} />
            </div>
          ) : empty}
        </main>
        <InlineCollapsiblePane visible={navigation.navigatorVisible} side="right" size="clamp(14rem, 19vw, 17rem)" className="nova-review-file-navigator-motion">
          <aside data-review-file-navigator role="complementary" aria-label={t('changes.fileNavigator')} className="nova-review-file-navigator">
            <NovaFileTree paths={treePaths} ariaLabel={t('changes.fileNavigator')} searchLabel={t('changes.filterFiles')} initialExpansion="open" selectedPaths={selectedPaths} gitStatus={treeGitStatus}
              renderRowDecoration={({ item }): FileTreeRowDecoration | null => {
                const f = navigationByPath.get(item.path)
                if (!f) return null
                const parts: { text: string; color: string }[] = []
                if (f.additions) parts.push({ text: `+${f.additions}`, color: 'light-dark(#0f9d6b, #34d399)' })
                if (f.deletions) parts.push({ text: `${parts.length ? '\u00a0' : ''}−${f.deletions}`, color: 'light-dark(#dc2626, #f87171)' })
                return parts.length ? { text: parts.map((p) => p.text).join(''), title: `+${f.additions ?? 0} −${f.deletions ?? 0}`, parts } : null
              }}
              onSelectionChange={(sel) => { const p = applicationFileTreePath(sel.at(-1) ?? ''); if (navigationByPath.has(p)) selectFile(p) }} />
          </aside>
        </InlineCollapsiblePane>
      </div>
    </div>
  )
}
