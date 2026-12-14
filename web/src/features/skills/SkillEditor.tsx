import { useMemo } from 'react'
import { Copy, ExternalLink, FileCode2, FileText, ListTree, Loader2, Lock, RefreshCw, Settings2, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { MarkdownEditPreview, MarkdownViewToggle } from '@/components/common/MarkdownEditPreview'
import { FileTreeMenu, FileTreeMenuItem, FileTreeMenuSeparator } from '@/components/file-tree/FileTreeMenu'
import { NovaFileTree } from '@/components/file-tree/NovaFileTree'
import { applicationFileTreePath, canonicalFileTreePath, writeClipboardText } from '@/components/file-tree/paths'
import { InlineCollapsiblePane } from '@/components/layout/panel-motion'
import type { FileNode } from '@/hooks/useWorkspace'
import type { SkillDocument, SkillFileDocument, SkillScopeInfo, SkillSummary } from '@/lib/api'
import {
  collectSkillFileTreeDirs, isMarkdownSkillFile, keyOf, scopeLabel, skillCategory, skillCategoryLabel,
  skillDisplayPath, skillEntryFile, skillFileTreeForDocument, skillHasCapability, stripSkillMarkdownFrontmatter,
  writingWorkflowCapability, type SkillContentViewMode,
} from './skill-utils'

const fileNameCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })
const toolbarButtonClass = 'nova-nav-item inline-flex h-7 shrink-0 items-center gap-1 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 text-[11px] disabled:cursor-not-allowed disabled:opacity-45'

function SkillFileTree({ nodes, selectedFile, defaultExpandedPaths = [], onSelectFile }: {
  nodes: readonly FileNode[]; selectedFile: string; defaultExpandedPaths?: readonly string[]; onSelectFile: (path: string) => void
}) {
  const { t } = useTranslation()
  const projection = useMemo(() => {
    const paths: string[] = []
    const files = new Set<string>()
    const visit = (items: readonly FileNode[], parent = '') => {
      const sorted = [...items].sort((a, b) => a.type !== b.type ? (a.type === 'dir' ? -1 : 1) : fileNameCollator.compare(a.name, b.name))
      for (const node of sorted) {
        const path = parent ? `${parent}/${node.name}` : node.name
        paths.push(canonicalFileTreePath(path, node.type === 'dir'))
        if (node.type === 'dir') visit(node.children ?? [], path)
        else files.add(path)
      }
    }
    visit(nodes)
    return { paths, files }
  }, [nodes])
  const expanded = useMemo(() => defaultExpandedPaths.map((p) => canonicalFileTreePath(p, true)), [defaultExpandedPaths])
  const selected = useMemo(() => selectedFile ? [selectedFile] : [], [selectedFile])

  return (
    <NovaFileTree
      paths={projection.paths}
      presorted
      ariaLabel={t('skills.files.title')}
      searchLabel={t('files.tree.search')}
      initialExpandedPaths={expanded}
      selectedPaths={selected}
      onSelectionChange={(paths) => {
        const path = applicationFileTreePath(paths.at(-1) ?? '')
        if (projection.files.has(path)) onSelectFile(path)
      }}
      renderContextMenu={(item, context) => {
        const path = applicationFileTreePath(item.path)
        const closeThen = (action: () => void) => { context.close(); action() }
        return (
          <FileTreeMenu anchorRect={context.anchorRect}>
            {projection.files.has(path) && (
              <>
                <FileTreeMenuItem onClick={() => closeThen(() => onSelectFile(path))}><ExternalLink />{t('changes.openFile')}</FileTreeMenuItem>
                <FileTreeMenuSeparator />
              </>
            )}
            <FileTreeMenuItem onClick={() => closeThen(() => {
              void writeClipboardText(path).catch((cause) => {
                console.error('[features/skills/SkillEditor.tsx] copying Skill file path failed', { path, cause })
                toast.error(t('files.tree.copyPathFailed'))
              })
            })}><Copy />{t('sidebar.copyRelativePath')}</FileTreeMenuItem>
          </FileTreeMenu>
        )
      }}
    />
  )
}

/** Skill editor with a read-only package tree and Markdown source/preview surface. */
export function SkillEditor({
  document, fileDocument, draft, fileDraft, selectedFilePath, viewMode, fileTreeOpen, fileLoading, saving,
  builtinOverride, builtinOverrideScope, builtinPeer, onDraftChange, onFileDraftChange, onSelectFile,
  onToggleFileTree, onViewModeChange, onOpenConfig, onDelete, onRestoreBuiltin, onCreateBuiltinOverride,
}: {
  document: SkillDocument; fileDocument: SkillFileDocument | null; draft: string; fileDraft: string
  selectedFilePath: string; viewMode: SkillContentViewMode; fileTreeOpen: boolean; fileLoading: boolean; saving: boolean
  builtinOverride: SkillSummary | null; builtinOverrideScope: SkillScopeInfo | null; builtinPeer: SkillSummary | null
  onDraftChange: (v: string) => void; onFileDraftChange: (v: string) => void; onSelectFile: (p: string) => void
  onToggleFileTree: () => void; onViewModeChange: (m: SkillContentViewMode) => void
  onOpenConfig: () => void; onDelete: () => void; onRestoreBuiltin: () => void; onCreateBuiltinOverride: () => void
}) {
  const { t } = useTranslation()
  const editingEntryFile = selectedFilePath === skillEntryFile
  const activeContent = editingEntryFile ? draft : fileDraft
  const activeEditable = editingEntryFile ? Boolean(document.editable) : Boolean(fileDocument?.file.editable)
  const activeIsMarkdown = isMarkdownSkillFile(selectedFilePath)
  const activeViewMode: SkillContentViewMode = activeIsMarkdown ? viewMode : 'raw'
  const skillFileTree = useMemo(() => skillFileTreeForDocument(document), [document])
  const skillFileTreeExpandedPaths = useMemo(() => collectSkillFileTreeDirs(skillFileTree), [skillFileTree])

  return (
    <>
      <div className="flex min-h-12 shrink-0 items-center gap-3 overflow-x-auto border-b border-[var(--nova-border)] px-3 py-2 [scrollbar-width:none] sm:px-4">
        {editingEntryFile ? <FileCode2 className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" /> : <FileText className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />}
        <div className="min-w-min flex-1">
          <div className="flex items-center gap-2">
            <span className="w-0 min-w-16 flex-1 truncate font-mono text-sm text-[var(--nova-text)]">{editingEntryFile ? `/${document.name}` : selectedFilePath}</span>
            <span className="shrink-0 whitespace-nowrap rounded bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">{scopeLabel(document.scope, t)}</span>
            <span className="shrink-0 whitespace-nowrap rounded bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">{skillCategoryLabel(skillCategory(document), t)}</span>
            {skillHasCapability(document, writingWorkflowCapability) && <span className="shrink-0 whitespace-nowrap rounded bg-[var(--nova-active)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text)]">{t('skills.capabilities.writingWorkflowBadge')}</span>}
            {!editingEntryFile && <span className="shrink-0 whitespace-nowrap rounded bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">{t('skills.files.reference')}</span>}
            {!document.active && <span className="shrink-0 whitespace-nowrap rounded bg-[var(--nova-warning-bg)] px-1.5 py-0.5 text-[10px] text-[var(--nova-warning)]">{t('skills.shadowed')}</span>}
            {document.agent && <span className="shrink-0 whitespace-nowrap rounded bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">{document.agent}</span>}
            {!activeEditable && <Lock className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
          </div>
          <div className="mt-0.5 w-0 min-w-full truncate text-[11px] text-[var(--nova-text-faint)]">{skillDisplayPath(document, selectedFilePath)}</div>
        </div>
        <div className="flex shrink-0 items-center gap-2 whitespace-nowrap">
          {document.editable && (
            <>
              <button type="button" onClick={onOpenConfig} className={toolbarButtonClass}><Settings2 className="h-3.5 w-3.5" />{t('skills.config.action')}</button>
              {builtinPeer && <button type="button" onClick={onRestoreBuiltin} disabled={saving} className={toolbarButtonClass}><RefreshCw className="h-3.5 w-3.5" />{t('skills.restoreBuiltin.action')}</button>}
              <button type="button" onClick={onDelete} disabled={saving} className={`${toolbarButtonClass} text-[var(--nova-danger)]`}><Trash2 className="h-3.5 w-3.5" />{t('skills.delete.action')}</button>
            </>
          )}
          <button type="button" onClick={onToggleFileTree} aria-pressed={fileTreeOpen} className={`nova-nav-item inline-flex h-7 shrink-0 items-center gap-1 rounded border border-[var(--nova-border)] px-2 text-[11px] ${fileTreeOpen ? 'is-active' : 'bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]'}`}>
            <ListTree className="h-3.5 w-3.5" />{t('skills.files.title')}
          </button>
          <MarkdownViewToggle preview={activeViewMode === 'preview'} onPreviewChange={(p) => onViewModeChange(p ? 'preview' : 'raw')} previewDisabled={!activeIsMarkdown} />
          {document.scope === 'builtin' && (
            <button type="button" onClick={onCreateBuiltinOverride} disabled={saving || (!builtinOverrideScope && !builtinOverride)} className={toolbarButtonClass}>
              {saving ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : builtinOverride ? <FileCode2 className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
              {builtinOverride
                ? t('skills.override.open', { scope: scopeLabel(builtinOverride.scope, t) })
                : t('skills.override.create', { scope: scopeLabel(builtinOverrideScope?.scope || 'user', t) })}
            </button>
          )}
        </div>
      </div>
      <div className="flex min-h-0 flex-1">
        <InlineCollapsiblePane visible={fileTreeOpen} side="left" size="clamp(9rem, 42vw, 15rem)">
          <aside className="flex h-full min-h-0 w-[min(42vw,15rem)] min-w-36 shrink-0 flex-col border-r border-[var(--nova-border)] bg-[var(--nova-surface)]">
            <div className="flex h-9 shrink-0 items-center gap-2 border-b border-[var(--nova-border)] px-3 text-[10px] font-medium uppercase text-[var(--nova-text-faint)]">
              <FileText className="h-3.5 w-3.5" /><span className="truncate">{t('skills.files.title')}</span>
            </div>
            <div className="flex min-h-0 flex-1 overflow-hidden p-1">
              <SkillFileTree key={keyOf(document)} nodes={skillFileTree} selectedFile={selectedFilePath} onSelectFile={onSelectFile} defaultExpandedPaths={skillFileTreeExpandedPaths} />
            </div>
          </aside>
        </InlineCollapsiblePane>
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          {fileLoading ? (
            <div className="flex min-h-0 flex-1 items-center justify-center gap-2 text-xs text-[var(--nova-text-faint)]">
              <Loader2 className="h-3.5 w-3.5 animate-spin" />{t('skills.files.loading')}
            </div>
          ) : (
            <MarkdownEditPreview
              value={activeContent}
              onChange={(value) => editingEntryFile ? onDraftChange(value) : onFileDraftChange(value)}
              preview={activeViewMode === 'preview'}
              readOnly={!activeEditable}
              previewContent={stripSkillMarkdownFrontmatter(activeContent)}
            />
          )}
        </div>
      </div>
    </>
  )
}
