import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { BookOpen } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { BookExportDialog, type BookExportTarget } from '@/components/Home/BookExportDialog'
import { BookStructureDialog } from '@/components/Home/BookStructureDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { LoadingState } from '@/components/common/LoadingState'
import { SearchPanel } from '@/components/Sidebar/SearchPanel'
import { WritingDocumentEditor } from '@/components/Editor/WritingDocumentEditor'
import type { ReadingTypographySettings } from '@/components/Editor/EditorSettingsPanel'
import { WritingSourceEditor } from '@/components/Editor/WritingSourceEditor'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { ResourceWorkspace } from '@/components/layout/resource-workspace'
import { ChapterOutline } from '@/components/workbench/outline/ChapterOutline'
import { ChapterRenumberDialog } from '@/components/workbench/outline/ChapterRenumberDialog'
import { isManuscriptPathWithin, remapManuscriptPath } from '@/components/workbench/outline/manuscript-paths'
import type { AgentChatDocumentReviewNavigation } from '@/features/agent-chat/types'
import type { WorkspaceChangeMetadata } from '@/features/changes/types'
import type { DocumentReviewController } from '@/features/document-review/controller'
import { ProjectSourceEditor } from '@/features/files/ProjectSourceEditor'
import { isPreviewableMarkdown } from '@/features/files/file-language'
import { buildProjectFileTreeFromNodes } from '@/features/project-explorer/model'
import { WorkspaceFileRevisionConflictError } from '@/hooks/useAutoSave'
import { useIsMobile } from '@/hooks/useIsMobile'
import { APIError, deleteBookChapter, getProjectBookSnapshot, getProjectBookSummary, insertBookChapter, readProjectFile, saveProjectFile, setProjectChapterConfirmed, type ManuscriptMutationResult, type ManuscriptPathRename, type ProjectBookFileNode, type WorkspaceSummary } from '@/lib/api'
import { applyProjectFileOperations, type ProjectFileDocument } from '@/lib/api-client/project-files'
import { toast } from '@/lib/toast'

const errText = (cause: unknown) => (cause instanceof Error ? cause.message : String(cause))

/** Project-scoped manuscript surface shared by embedded Writing hosts. */
export function ProjectWritingSurface({
  projectId, workspace, initialPath, autoSaveEnabled = true, autoSaveDelayMs, readingTypography,
  documentReview, navigationIntent, refreshSignal = 0, onOpenLoreTab, onFlushHandlerChange, onWorkspaceChanged,
}: {
  projectId: string; workspace: string; initialPath?: string | null; autoSaveEnabled?: boolean; autoSaveDelayMs?: number
  readingTypography: ReadingTypographySettings; documentReview: DocumentReviewController
  navigationIntent?: AgentChatDocumentReviewNavigation | null; refreshSignal?: number; onOpenLoreTab?: () => void
  onFlushHandlerChange: (handler: EditorFlushHandler | null) => void
  onWorkspaceChanged?: (paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
}) {
  const isPhone = useIsMobile(); const { t } = useTranslation()
  const [tree, setTree] = useState<ProjectBookFileNode[]>([])
  const [summary, setSummary] = useState<WorkspaceSummary | null>(null)
  const [modal, setModal] = useState<{ kind: 'export'; target: BookExportTarget } | { kind: 'structure' } | { kind: 'renumber' } | null>(null)
  const [manuscriptRenames, setManuscriptRenames] = useState<{ renames: readonly ManuscriptPathRename[]; nonce: number } | null>(null)
  const [selectedPath, setSelectedPath] = useState(initialPath || '')
  const [document, setDocument] = useState<ProjectFileDocument | null>(null)
  const [sidebarView, setSidebarView] = useState<'outline' | 'search'>('outline')
  const [searchIntent, setSearchIntent] = useState<{ path: string; query: string; line: number; nonce: number } | null>(null)
  const [loading, setLoading] = useState({ book: Boolean(projectId), doc: false })
  const [error, setError] = useState('')
  const refs = useRef({ path: selectedPath, snap: 0, sum: 0, doc: 0, signal: 0, flush: null as EditorFlushHandler | null })

  const chapters = summary?.chapters || []; const projectFileTree = useMemo(() => buildProjectFileTreeFromNodes(tree), [tree])
  const bookName = summary?.title || t('bookStructure.manuscript')

  const loadSnapshot = useCallback(async () => {
    const req = ++refs.current.snap
    if (!projectId) { setTree([]); setSummary(null); setLoading((s) => ({ ...s, book: false })); return }
    setLoading((s) => ({ ...s, book: true })); setError('')
    try {
      const snap = await getProjectBookSnapshot(projectId)
      if (req !== refs.current.snap) return
      setTree(snap.tree); setSummary(snap.summary)
      setSelectedPath((cur) => { const p = cur || initialPath || ''; return (refs.current.path = p && treeContainsPath(snap.tree, p) ? p : snap.summary.chapters[0]?.path || '') })
    } catch (cause) {
      if (req !== refs.current.snap) return
      console.error('[ProjectWritingSurface] loading project Book failed', { projectId, cause })
      setError(errText(cause)); setTree([]); setSummary(null)
    } finally { if (req === refs.current.snap) setLoading((s) => ({ ...s, book: false })) }
  }, [initialPath, projectId])

  const loadSummary = useCallback(async () => {
    const req = ++refs.current.sum
    if (!projectId) { setSummary(null); return }
    try { const next = await getProjectBookSummary(projectId); if (req === refs.current.sum) setSummary(next) }
    catch (cause) { if (req === refs.current.sum) console.error('[ProjectWritingSurface] loading project Book summary failed', { projectId, cause }) }
  }, [projectId])

  const loadDocument = useCallback(async (path: string) => {
    const req = ++refs.current.doc
    if (!projectId || !path) { setDocument(null); return }
    setLoading((s) => ({ ...s, doc: true })); setError('')
    try { const file = await readProjectFile(projectId, path); if (req === refs.current.doc && file.project_id === projectId) setDocument(file) }
    catch (cause) {
      if (req !== refs.current.doc) return
      console.error('[ProjectWritingSurface] reading project file failed', { projectId, path, cause })
      setError(errText(cause)); setDocument(null)
    } finally { if (req === refs.current.doc) setLoading((s) => ({ ...s, doc: false })) }
  }, [projectId])

  useEffect(() => {
    setTree([]); setSummary(null); refs.current.path = initialPath || ''; setSelectedPath(refs.current.path); setDocument(null); refs.current.signal = refreshSignal
    void loadSnapshot()
    return () => { refs.current.snap += 1; refs.current.sum += 1; refs.current.doc += 1 }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [initialPath, loadSnapshot, projectId])

  useEffect(() => { void loadDocument(selectedPath) }, [loadDocument, selectedPath])
  useEffect(() => { if (refreshSignal > refs.current.signal) { refs.current.signal = refreshSignal; void Promise.all([loadSnapshot(), selectedPath ? loadDocument(selectedPath) : Promise.resolve()]) } }, [loadDocument, loadSnapshot, refreshSignal, selectedPath])

  const handleFlushChange = useCallback((h: EditorFlushHandler | null) => { refs.current.flush = h; onFlushHandlerChange(h) }, [onFlushHandlerChange])
  const flushDraft = () => refs.current.flush?.() ?? Promise.resolve(true)
  const requireFlushed = async () => { if (!(await flushDraft())) throw new Error(t('bookStructure.flushBeforeMutate')) }
  const selectFile = useCallback(async (path: string) => {
    if (!path || path === refs.current.path) return true
    if (refs.current.flush && !(await refs.current.flush())) return false
    refs.current.path = path; setSelectedPath(path); return true
  }, [])

  const navPath = navigationIntent?.projectId === projectId && navigationIntent.target.kind === 'workspace_file' ? navigationIntent.target.id : ''
  useEffect(() => { if (navPath) void selectFile(navPath) }, [navigationIntent?.nonce, navPath, selectFile])

  const save = useCallback(async (path: string, content: string, baseRevision: string) => {
    try {
      const res = await saveProjectFile(projectId, path, content, baseRevision)
      setDocument((cur) => (cur?.path === path ? { ...cur, content, revision: res.revision || cur.revision, size: new TextEncoder().encode(content).byteLength } : cur))
      void loadSummary(); await onWorkspaceChanged?.([path], { impact: 'content', origin: 'project-page' }); return res
    } catch (cause) {
      if (cause instanceof APIError && cause.code === 'revision_conflict') {
        const latest = await readProjectFile(projectId, path)
        if (latest.project_id !== projectId) throw cause
        if (refs.current.path === path) setDocument(latest)
        throw new WorkspaceFileRevisionConflictError(cause, { workspace: projectId, content: latest.content || '', revision: latest.revision })
      }
      throw cause
    }
  }, [loadSummary, onWorkspaceChanged, projectId])

  const syncAfterMutation = async ({ deleted_path: deletedPath, renames }: Pick<ManuscriptMutationResult, 'deleted_path' | 'renames'>) => {
    const current = refs.current.path; const headingUpdated = new Set(renames.filter((r) => r.heading_updated).map((r) => r.from)); let reloadPath = ''
    if (current) {
      if (deletedPath && isManuscriptPathWithin(deletedPath, current)) { refs.current.doc += 1; refs.current.path = ''; setSelectedPath(''); setDocument(null) }
      else {
        const mapped = remapManuscriptPath(current, renames); const needsReload = headingUpdated.has(current)
        if (mapped !== current || needsReload) {
          refs.current.doc += 1; refs.current.path = mapped; setSelectedPath(mapped)
          setDocument((doc) => (!needsReload && doc?.path === current ? { ...doc, path: mapped } : null))
          if (needsReload) reloadPath = mapped
        }
      }
    }
    await loadSnapshot(); if (reloadPath) await loadDocument(reloadPath)
    await onWorkspaceChanged?.(['chapters'], { impact: 'structure', origin: 'project-page' })
  }

  if (!projectId) return <EmptyState variant="page" icon={BookOpen} title={t('agentChat.reader.noWorkspace')} />

  const directory = (
    <div className="nova-sidebar flex h-full min-h-0 flex-col bg-[var(--nova-surface-2)]">
      <div className="grid shrink-0 grid-cols-2 gap-1 border-b border-[var(--nova-border)] p-2">
        {(['outline', 'search'] as const).map((view) => (
          <button key={view} type="button" onClick={() => setSidebarView(view)} className={`nova-nav-item h-7 min-w-0 truncate px-2 text-[11px] ${sidebarView === view ? 'is-active' : 'bg-[var(--nova-surface)]'}`}>{t(view === 'outline' ? 'router.outline' : 'router.search')}</button>
        ))}
      </div>
      <div className="min-h-0 flex-1">
        {sidebarView === 'search' ? (
          <div className="h-full min-h-0 p-2">
            <SearchPanel projectId={projectId} onBeforeReplace={flushDraft}
              onSelectResult={async (res, query) => { if (await selectFile(res.path)) setSearchIntent((c) => ({ path: res.path, query, line: res.line, nonce: (c?.nonce || 0) + 1 })) }}
              onWorkspaceChanged={async (paths) => { await onWorkspaceChanged?.(paths, { impact: 'content', origin: 'project-page' }); await Promise.all([loadSnapshot(), selectedPath && paths.includes(selectedPath) ? loadDocument(selectedPath) : Promise.resolve()]) }} />
          </div>
        ) : (
          <ChapterOutline
            projectId={projectId} tree={tree} chapters={chapters} structure={summary?.structure} manuscript={summary?.manuscript} ideas={summary?.ideas} outline={summary?.outline}
            chapterPlans={summary?.chapter_plans || []} selectedFile={selectedPath || null} manuscriptRenames={manuscriptRenames} onOpenLoreTab={onOpenLoreTab}
            onSelectFile={(path) => { void selectFile(path).then((ok) => { if (ok) closeMobilePanes() }) }}
            onCreateItem={async (path, type) => { const [res] = await applyProjectFileOperations(projectId, [{ kind: 'create', path, type, content: '' }]); if (!res?.ok) throw new Error(res?.error || t('files.operation.failed')); await loadSnapshot(); await onWorkspaceChanged?.([path], { impact: 'structure', origin: 'project-page' }) }}
            onInsertManuscriptItem={async (input) => { await requireFlushed(); const res = await insertBookChapter(projectId, input); await syncAfterMutation(res); return res }}
            onDeleteManuscriptItem={async (path, renumber) => { if (renumber || isManuscriptPathWithin(path, refs.current.path)) await requireFlushed(); const res = await deleteBookChapter(projectId, path, renumber); await syncAfterMutation(res); return res }}
            onRenumberChapters={() => setModal({ kind: 'renumber' })} onChangeStructure={() => setModal({ kind: 'structure' })}
            onExportTxt={(initialTargetPath) => setModal({ kind: 'export', target: { project_id: projectId, name: bookName, initialTargetPath } })}
            onSetChapterConfirmed={async (path, confirmed) => { await setProjectChapterConfirmed(projectId, path, confirmed); await loadSummary(); await onWorkspaceChanged?.([path], { impact: 'content', origin: 'project-page' }) }}
          />
        )}
      </div>
    </div>
  )

  return (
    <section className="h-full min-h-0 min-w-0 bg-[var(--nova-bg)]" aria-label={t('agentChat.page.reader')}>
      <ResourceWorkspace
        embedded title={t('agentChat.page.reader')} collapseAt={720}
        left={{ id: `project-writing-outline:${projectId}`, side: 'left', title: t('agentChat.page.reader'), icon: <BookOpen className="h-4 w-4" />, content: directory, desktopClassName: 'min-h-0 border-r border-[var(--nova-border)]', mobileClassName: 'w-[min(88vw,340px)]' }}
        leftResize={{ layoutKey: 'nova-project-writing-outline-layout', label: t('layout.resize.sidebar'), defaultSize: '240px', minSize: '200px', maxSize: '36%' }}
      >
        {({ isMobile, openLeft }) => (
          <div className="flex h-full min-h-0 min-w-0 flex-col">
            {error ? <div className="p-3"><InlineErrorNotice message={error} title={t('agentChat.reader.loadFailed')} /></div>
              : document?.path ? (
                <div className="relative flex min-h-0 flex-1 flex-col">
                  {document.kind === 'text' && isPreviewableMarkdown(document.path) ? (
                    <WritingDocumentEditor projectId={projectId} fileName={document.path} content={document.content ?? ''} revision={document.revision}
                      chapterSummary={chapters.find((c) => c.path === document.path)} searchIntent={searchIntent?.path === document.path ? searchIntent : null}
                      autoSaveEnabled={autoSaveEnabled} autoSaveDelayMs={autoSaveDelayMs} onSave={save} onFlushHandlerChange={handleFlushChange}
                      documentReview={documentReview} documentReviewNavigationIntent={navPath === document.path ? navigationIntent : null}
                      readingTypography={readingTypography} onOpenOutline={isMobile && !isPhone ? openLeft : undefined} />
                  ) : document.kind === 'text' ? (
                    <WritingSourceEditor projectId={projectId} workspace={workspace} fileTree={projectFileTree} document={document} onSelectFile={selectFile}
                      searchIntent={searchIntent?.path === document.path ? searchIntent : null} autoSaveEnabled={autoSaveEnabled} autoSaveDelayMs={autoSaveDelayMs}
                      onSave={save} onFlushHandlerChange={handleFlushChange} />
                  ) : <ProjectSourceEditor projectId={projectId} document={document} value={document.content ?? ''} wordWrap onWordWrapToggle={() => {}} onChange={() => {}} onSave={() => {}} />}
                  {loading.doc ? <LoadingState label={t('router.loading')} className="absolute inset-0 z-10 min-h-0 bg-[var(--nova-bg)]/80 backdrop-blur-[1px]" /> : null}
                </div>
              ) : selectedPath || loading.book || loading.doc ? <LoadingState label={t('router.loading')} className="h-full min-h-0" />
                : <EmptyState variant="page" icon={BookOpen} title={t('agentChat.reader.noSelection')} />}
          </div>
        )}
      </ResourceWorkspace>
      <BookExportDialog book={modal?.kind === 'export' ? modal.target : null} onClose={() => setModal(null)} onBeforeExport={flushDraft} />
      <BookStructureDialog book={modal?.kind === 'structure' ? { project_id: projectId, name: bookName } : null} onClose={() => setModal(null)} onBeforeApply={flushDraft}
        onApplied={async () => { refs.current.doc += 1; setDocument(null); await loadSnapshot(); await onWorkspaceChanged?.(['chapters'], { impact: 'structure', origin: 'project-page' }) }} />
      <ChapterRenumberDialog projectId={modal?.kind === 'renumber' ? projectId : null} bookName={bookName} structure={summary?.structure} onClose={() => setModal(null)} onBeforeApply={flushDraft}
        onApplied={async (res) => { if (res.renames.length) setManuscriptRenames((p) => ({ renames: res.renames, nonce: (p?.nonce ?? 0) + 1 })); await syncAfterMutation({ renames: res.renames }); if (res.renames.length) toast.success(t('bookStructure.renumberSuccess', { count: res.renames.length })) }} />
    </section>
  )
}

function treeContainsPath(tree: ProjectBookFileNode[], path: string): boolean {
  const segs = path.split('/').filter(Boolean)
  let level = tree
  for (let i = 0; i < segs.length; i += 1) {
    const node = level.find((e) => e.name === segs[i])
    if (!node) return false
    if (i === segs.length - 1) return node.type === 'file'
    if (node.type !== 'dir') return false
    level = node.children || []
  }
  return false
}
