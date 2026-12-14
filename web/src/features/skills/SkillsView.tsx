import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Copy, Download, ExternalLink, FileCode2, FileText, ListTree, Loader2, Lock, RefreshCw, Settings2, Sparkles, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import { EmptyState } from '@/components/common/EmptyState'
import { LoadingState } from '@/components/common/LoadingState'
import { MarkdownEditPreview, MarkdownViewToggle } from '@/components/common/MarkdownEditPreview'
import { FileTreeMenu, FileTreeMenuItem, FileTreeMenuSeparator } from '@/components/file-tree/FileTreeMenu'
import { NovaFileTree } from '@/components/file-tree/NovaFileTree'
import { applicationFileTreePath, canonicalFileTreePath, writeClipboardText } from '@/components/file-tree/paths'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { InlineCollapsiblePane } from '@/components/layout/panel-motion'
import { useResponsiveAgentOpen } from '@/components/layout/resource-workspace'
import { ResourceManagerShell } from '@/components/resource-manager/ResourceManagerShell'
import { Button } from '@/components/ui/button'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { ImportDialog } from '@/features/market/MarketDialogs'
import { useAutoSave } from '@/hooks/useAutoSave'
import {
  deleteSkillDocument, getSkillDocument, getSkillFileDocument, getSkills, saveSkillDocument, saveSkillFileDocument,
  skillCatalogTargetKey, type SkillCatalogTarget, type SkillDocument, type SkillFile, type SkillFileDocument,
  type SkillScope, type SkillSnapshot, type SkillSummary,
} from '@/lib/api'
import {
  keyOf, saveSkillWithRecovery, scopeLabel, SKILL_ENTRY, skillCategory, skillCategoryLabel, skillFilePath,
  SkillLibrary, SkillListPanel, SkillMetadataPanel, WRITING_WORKFLOW, type SkillConfigPanelHandle, type SkillsMode,
} from './SkillPanels'

interface ContentDraft { id: string; updated_at?: string; scope: SkillScope; name: string; path: string; content: string }
interface ContentSaved extends ContentDraft { document?: SkillDocument; fileDocument?: SkillFileDocument }
type ConfirmRequest = { kind: 'delete'; name: string } | { kind: 'restore'; name: string; scope: string }

let nextSourceID = 1
const fileNameCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })
const toolbarBtnCls = 'nova-nav-item inline-flex h-7 shrink-0 items-center gap-1 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 text-[11px] disabled:cursor-not-allowed disabled:opacity-45'
const pillCls = 'shrink-0 whitespace-nowrap rounded bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]'
const makeDraft = (doc: SkillDocument, path: string, content: string, updatedAt = doc.revision): ContentDraft => ({ id: `${doc.scope}:${doc.name}:${path}`, updated_at: updatedAt, scope: doc.scope, name: doc.name, path, content })
const contentSig = (v: Partial<ContentDraft>) => `${v.scope || ''}\u0000${v.name || ''}\u0000${v.path || ''}\u0000${v.content || ''}`
const summaryOf = ({ name, description, category, capabilities, context, agent, model, scope, path, editable, active, enabled, updated_at }: SkillSummary): SkillSummary => ({ name, description, category, capabilities, context, agent, model, scope, path, editable, active, enabled, updated_at })
const isSkillScope = (v: string | undefined): v is SkillScope => v === 'builtin' || v === 'user' || v === 'workspace' || v === 'shared'

function projectSkillFiles(doc: SkillDocument) {
  const files: SkillFile[] = doc.files?.some((f) => f.path === SKILL_ENTRY) ? doc.files : [{ path: SKILL_ENTRY, size: new Blob([doc.content]).size, entry: true, editable: doc.editable, updated_at: doc.updated_at }, ...(doc.files || [])]
  const paths: string[] = [], fileSet = new Set<string>(), dirs: string[] = [], byParent = new Map<string, Set<string>>()
  for (const f of files) {
    const parts = f.path.split('/').filter(Boolean)
    for (let i = 0; i < parts.length; i++) {
      const parent = parts.slice(0, i).join('/'), child = i + 1 < parts.length ? `${parts[i]}/` : parts[i]
      ;(byParent.get(parent) ?? (byParent.set(parent, new Set()), byParent.get(parent)!)).add(child)
    }
  }
  const visit = (parent = '') => {
    const entries = [...(byParent.get(parent) ?? [])].sort((a, b) => a.endsWith('/') !== b.endsWith('/') ? (a.endsWith('/') ? -1 : 1) : fileNameCollator.compare(a.replace(/\/$/, ''), b.replace(/\/$/, '')))
    for (const entry of entries) {
      const isDir = entry.endsWith('/'), full = parent ? `${parent}/${isDir ? entry.slice(0, -1) : entry}` : (isDir ? entry.slice(0, -1) : entry)
      paths.push(canonicalFileTreePath(full, isDir))
      if (isDir) { dirs.push(canonicalFileTreePath(full, true)); visit(full) } else fileSet.add(full)
    }
  }
  visit()
  return { paths, files: fileSet, dirs }
}

export function SkillsView({ target, toolNavigationIntent }: { target: SkillCatalogTarget; toolNavigationIntent?: ToolNavigationIntent | null }) {
  const { t } = useTranslation()
  const targetKind = target.kind, projectId = target.kind === 'project' ? target.projectId : ''
  const catalogTarget = useMemo<SkillCatalogTarget>(() => targetKind === 'project' ? { kind: 'project', projectId } : { kind: 'global' }, [projectId, targetKind])
  const targetKey = skillCatalogTargetKey(catalogTarget)
  const agentAvailable = targetKind === 'project'

  const [snapshot, setSnapshot] = useState<SkillSnapshot>({ scopes: [], skills: [] })
  const [selectedKey, setSelectedKey] = useState<string | null>(null)
  const [document, setDocument] = useState<SkillDocument | null>(null)
  const [draft, setDraft] = useState('')
  const [selectedFilePath, setSelectedFilePath] = useState(SKILL_ENTRY)
  const [fileDocument, setFileDocument] = useState<SkillFileDocument | null>(null)
  const [fileDraft, setFileDraft] = useState('')
  const [contentViewMode, setContentViewMode] = useState<'preview' | 'raw'>('preview')
  const [fileTreeOpen, setFileTreeOpen] = useState(false)
  const [fileLoading, setFileLoading] = useState(false)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [mode, setMode] = useState<SkillsMode>('library')
  const [installOpen, setInstallOpen] = useState(true)
  const [agentOpen, setAgentOpen] = useResponsiveAgentOpen()
  const [sidebarVisible, setSidebarVisible] = useState(true)
  const [confirmRequest, setConfirmRequest] = useState<ConfirmRequest | null>(null)
  const [reloadVer, setReloadVer] = useState(0)
  const [eventSource] = useState(() => `skills-view-${nextSourceID++}`)
  const configPanelRef = useRef<SkillConfigPanelHandle | null>(null)
  const fileTreePrefs = useRef(new Map<string, boolean>())
  const navNonceRef = useRef(0)

  const notifyUpdated = useCallback((overrideKey = targetKey) => window.dispatchEvent(new CustomEvent('nova:skills-updated', { detail: { source: eventSource, targetKey: overrideKey } })), [eventSource, targetKey])
  const selectedSkill = useMemo(() => snapshot.skills.find((s) => keyOf(s) === selectedKey) ?? null, [selectedKey, snapshot.skills])
  const selectedDocumentPending = Boolean(selectedSkill && (!document || document.scope !== selectedSkill.scope || document.name !== selectedSkill.name))
  const editingEntry = selectedFilePath === SKILL_ENTRY
  const activeEditable = editingEntry ? Boolean(document?.editable) : Boolean(fileDocument?.file.editable)
  const writableScopes = useMemo(() => snapshot.scopes.filter((s) => s.writable), [snapshot.scopes])
  const overrideScope = useMemo(() => snapshot.scopes.find((s) => s.scope === 'user' && s.writable) ?? snapshot.scopes.find((s) => s.scope === 'workspace' && s.writable) ?? null, [snapshot.scopes])
  const defaultScope: SkillScope = overrideScope?.scope || 'user'
  const builtinOverride = useMemo(() => document && overrideScope ? snapshot.skills.find((s) => s.scope === overrideScope.scope && s.name === document.name) ?? null : null, [overrideScope, document, snapshot.skills])
  const builtinPeer = useMemo(() => document && document.scope !== 'builtin' ? snapshot.skills.find((s) => s.scope === 'builtin' && s.name === document.name) ?? null : null, [document, snapshot.skills])

  const autosaveDraft = useMemo<ContentDraft | null>(() => !document || mode !== 'editor' ? null : editingEntry ? makeDraft(document, SKILL_ENTRY, draft) : fileDocument ? makeDraft(document, selectedFilePath, fileDraft, fileDocument.revision) : null, [document, draft, editingEntry, fileDocument, fileDraft, mode, selectedFilePath])
  const baselineDraft = useMemo<ContentDraft | null>(() => !document ? null : editingEntry ? makeDraft(document, SKILL_ENTRY, document.content) : fileDocument ? makeDraft(document, selectedFilePath, fileDocument.content, fileDocument.revision) : null, [document, editingEntry, fileDocument, selectedFilePath])
  const patchSnapshotSummary = (summary: SkillSummary) => setSnapshot((cur) => ({ ...cur, skills: cur.skills.map((s) => keyOf(s) === keyOf(summary) ? { ...s, ...summary } : s) }))

  const contentAutosave = useAutoSave<ContentDraft, ContentDraft, ContentSaved>({
    draft: autosaveDraft, baseline: baselineDraft, active: Boolean(autosaveDraft && activeEditable && !fileLoading),
    scopeKey: `${targetKey}\u0000${autosaveDraft?.id || selectedKey || ''}`, baselineFromSaved: (saved) => saved, signature: contentSig,
    save: async (_id, p, baseRev) => p.path === SKILL_ENTRY
      ? saveSkillDocument(catalogTarget, p.scope, p.name, p.content, undefined, baseRev).then((d) => ({ ...p, updated_at: d.revision, document: d }))
      : saveSkillFileDocument(catalogTarget, p.scope, p.name, p.path, p.content, baseRev).then((f) => ({ ...p, updated_at: f.revision, fileDocument: f })),
    rebase: {
      kind: 'text', resource: editingEntry ? 'skill_document' : 'skill_file', scope: (sub) => `${targetKey}:${sub.scope}`,
      loadLatest: async (sub) => {
        const latest = sub.path === SKILL_ENTRY ? await getSkillDocument(catalogTarget, sub.scope, sub.name) : await getSkillFileDocument(catalogTarget, sub.scope, sub.name, sub.path)
        return { value: { ...sub, content: latest.content, updated_at: latest.revision }, revision: latest.revision }
      },
    },
    onSaved: (saved, _m, sub) => {
      if (saved.document) { setDocument(saved.document); setDraft((cur) => cur === sub.content ? saved.document!.content : cur) }
      else if (saved.fileDocument) {
        setFileDocument(saved.fileDocument); setFileDraft((cur) => cur === sub.content ? saved.fileDocument!.content : cur)
        setDocument((cur) => !cur || cur.scope !== saved.scope || cur.name !== saved.name ? cur : { ...cur, ...saved.fileDocument!.skill, content: cur.content, files: cur.files?.map((f) => f.path === saved.path ? saved.fileDocument!.file : f) })
      }
      const summary = saved.document ? summaryOf(saved.document) : saved.fileDocument?.skill
      if (summary) patchSnapshotSummary(summary)
      notifyUpdated()
    },
  })

  const flushContent = useCallback(async (force = false) => {
    try { const p = contentAutosave.flushPending(); if (p) await p; else if (force || contentAutosave.status === 'error') await contentAutosave.saveNow('manual'); return true }
    catch (e) { setError(e instanceof Error ? e.message : String(e)); return false }
  }, [contentAutosave.flushPending, contentAutosave.saveNow, contentAutosave.status])
  const flushActive = useCallback(async (force = false) => mode === 'config' ? (configPanelRef.current?.flush() ?? true) : flushContent(force), [flushContent, mode])

  const load = useCallback(async (): Promise<SkillSnapshot | null> => {
    setLoading(true); setError(null)
    try { const data = await getSkills(catalogTarget); setSnapshot(data); setSelectedKey((cur) => cur && data.skills.some((s) => keyOf(s) === cur) ? cur : null); return data }
    catch (e) { setError((e as Error).message); return null } finally { setLoading(false) }
  }, [catalogTarget])
  useEffect(() => { void load() }, [load])

  const resetFile = () => { setSelectedFilePath(SKILL_ENTRY); setFileDocument(null); setFileDraft('') }
  useEffect(() => {
    let cancelled = false
    const scope = selectedSkill?.scope, name = selectedSkill?.name
    if (!scope || !name) { setDocument(null); setDraft(''); resetFile(); setFileTreeOpen(false); return () => { cancelled = true } }
    setError(null)
    getSkillDocument(catalogTarget, scope, name)
      .then((doc) => {
        if (cancelled) return
        setDocument(doc); setDraft(doc.content); resetFile(); setContentViewMode('preview')
        setFileTreeOpen(fileTreePrefs.current.get(`${targetKey}\u0000${keyOf(doc)}`) ?? (doc.files || []).some((f) => !f.entry))
      })
      .catch((e) => { if (!cancelled) { setDocument(null); setDraft(''); resetFile(); setFileTreeOpen(false); setError((e as Error).message) } })
    return () => { cancelled = true }
  }, [catalogTarget, reloadVer, selectedSkill?.name, selectedSkill?.scope, targetKey])

  const selectFile = async (path: string) => {
    if (!document || path === selectedFilePath || !(await flushContent())) return
    setError(null)
    if (path === SKILL_ENTRY) { resetFile(); return }
    setFileLoading(true)
    try { const doc = await getSkillFileDocument(catalogTarget, document.scope, document.name, path); setFileDocument(doc); setFileDraft(doc.content); setSelectedFilePath(path) }
    catch (e) { setError((e as Error).message) } finally { setFileLoading(false) }
  }

  const onCreateOverride = async () => {
    if (!document) return
    if (builtinOverride) { setSelectedKey(keyOf(builtinOverride)); setMode('editor'); setError(null); return }
    if (!overrideScope) { setError(t('skills.override.noWritable')); return }
    setSaving(true); setError(null)
    try {
      const doc = await saveSkillWithRecovery({ target: catalogTarget, document, baseline: document.content, draft, saveTarget: { scope: overrideScope.scope, name: document.name }, resource: 'skill_document', rebaseScope: `${targetKey}:${document.scope}`, rebaseID: `${document.scope}:${document.name}:override` })
      setDocument(doc); setDraft(doc.content); resetFile(); setSelectedKey(keyOf(doc)); setMode('editor'); notifyUpdated(); await load()
    } catch (e) { setError((e as Error).message) } finally { setSaving(false) }
  }

  const deleteCurrent = async (): Promise<SkillSnapshot | null> => {
    if (!document?.editable) return null
    setSaving(true); setError(null)
    try { await deleteSkillDocument(catalogTarget, document.scope, document.name); setDocument(null); setDraft(''); resetFile(); setMode('library'); notifyUpdated(); return await load() }
    catch (e) { setError((e as Error).message); throw e } finally { setSaving(false) }
  }

  const refreshSkills = useCallback(async () => { if (await flushActive() && await load()) setReloadVer((v) => v + 1) }, [flushActive, load])
  useEffect(() => {
    const onUpdated = (e: Event) => {
      const d = (e as CustomEvent<{ source?: string; targetKey?: string }>).detail
      if (d?.source !== eventSource && (!d?.targetKey || d.targetKey === targetKey || d.targetKey === 'global')) void refreshSkills()
    }
    window.addEventListener('nova:skills-updated', onUpdated)
    return () => window.removeEventListener('nova:skills-updated', onUpdated)
  }, [eventSource, refreshSkills, targetKey])

  const openMode = async (next: SkillsMode) => { if (await flushActive()) { setMode(next); if (next === 'install') setInstallOpen(true); closeMobilePanes(); setError(null) } }
  const selectSkill = async (key: string) => { if (await flushActive()) { setSelectedKey(key); setMode('editor'); setSidebarVisible(true); setError(null); closeMobilePanes() } }

  useEffect(() => {
    const intent = toolNavigationIntent
    if (!intent || intent.nonce === navNonceRef.current || intent.target.kind !== 'config_resource' || intent.target.resource !== 'skill') return
    const id = intent.target.id || ''
    if (!id) { navNonceRef.current = intent.nonce; return }
    const scope = isSkillScope(intent.target.scope) ? intent.target.scope : null
    const skill = snapshot.skills.find((i) => (!scope || i.scope === scope) && (i.name === id || i.path === id || keyOf(i) === id))
    if (skill) { navNonceRef.current = intent.nonce; void selectSkill(keyOf(skill)) }
  }, [snapshot.skills, toolNavigationIntent?.nonce])

  const agentContext = useMemo(() => {
    const name = document?.name || 'new-skill', scope = document?.scope === 'builtin' && overrideScope ? overrideScope.scope : document?.scope || defaultScope
    return { mode, skill_name: name, skill_scope: scope, skill_source_scope: document?.scope || scope, skill_path: skillFilePath(snapshot.scopes.find((s) => s.scope === scope), name) || '' }
  }, [defaultScope, document?.name, document?.scope, mode, overrideScope, snapshot.scopes])

  const fileTree = useMemo(() => document ? projectSkillFiles(document) : null, [document])
  const selectedTreePaths = useMemo(() => selectedFilePath ? [selectedFilePath] : [], [selectedFilePath])
  const requestDelete = async () => { if (document?.editable && await flushActive()) setConfirmRequest({ kind: 'delete', name: document.name }) }
  const editorSaving = saving || contentAutosave.status === 'saving'
  const activeContent = editingEntry ? draft : fileDraft
  const activeIsMd = /\.(?:md|markdown)$/i.test(selectedFilePath)
  const activeView = activeIsMd ? contentViewMode : 'raw'

  return (
    <ResourceManagerShell
      icon={Sparkles} title={t('skills.title')} subtitle={t('skills.subtitle')} error={error} errorTitle={t('skills.error')}
      onSaveShortcut={() => flushActive(true)} sidebarVisible={sidebarVisible} onSidebarVisibleChange={setSidebarVisible}
      autosave={mode === 'editor' && document && activeEditable ? { status: contentAutosave.status, error: contentAutosave.error, onRetry: contentAutosave.retry } : null}
      actions={<Button type="button" variant="outline" size="sm" onClick={() => void refreshSkills()} disabled={loading} className="nova-nav-item border-[var(--nova-border)] bg-[var(--nova-surface-2)]"><RefreshCw data-icon="inline-start" className={loading ? 'animate-spin' : undefined} />{t('common.refresh')}</Button>}
      sidebar={{
        id: 'skills-list', title: t('skills.title'), icon: <Sparkles className="size-4" />, mobileClassName: 'w-[min(90vw,380px)]',
        resize: { layoutKey: 'nova-skills-list-layout', label: t('layout.resize.sidebar'), defaultSize: '320px', minSize: '240px', maxSize: '42%' },
        content: <SkillListPanel snapshot={snapshot} selectedKey={selectedKey} loading={loading} mode={mode} onLibrary={() => void openMode('library')} onCreate={() => void openMode('create')} onInstall={() => void openMode('install')} onSelect={(key) => void selectSkill(key)} />,
      }}
      agent={{
        available: agentAvailable, open: agentOpen, onOpenChange: setAgentOpen, toggleLabel: t('skills.agent.button'),
        panelId: 'skills-agent', panelTitle: t('skills.agent.button'), wrapSurface: true,
        resize: { layoutKey: 'nova-skills-config-agent-layout', label: t('layout.resize.right'), defaultSize: '420px', minSize: '300px', maxSize: '65%', mainMinSize: '240px' },
        chat: { projectId, origin: 'skills', resourceId: agentContext.skill_name, context: agentContext, onMutated: () => { notifyUpdated(); void refreshSkills() } },
      }}
      confirm={confirmRequest ? {
        open: true, onOpenChange: (open) => { if (!open) setConfirmRequest(null) },
        title: t(confirmRequest.kind === 'delete' ? 'skills.delete.action' : 'skills.restoreBuiltin.action'),
        description: confirmRequest.kind === 'delete' ? t('skills.delete.confirm', { name: confirmRequest.name }) : t('skills.restoreBuiltin.confirm', { name: confirmRequest.name, scope: confirmRequest.scope }),
        confirmLabel: t(confirmRequest.kind === 'delete' ? 'skills.delete.action' : 'skills.restoreBuiltin.action'), tone: 'danger',
        onConfirm: async () => {
          if (confirmRequest.kind === 'delete') { await deleteCurrent(); return }
          if (!builtinPeer) return
          const name = document?.name, data = await deleteCurrent()
          const revealed = data?.skills.find((s) => s.name === name && s.active) || data?.skills.find((s) => s.name === name && s.scope === 'builtin')
          setSelectedKey(revealed ? keyOf(revealed) : null)
        },
      } : null}
    >
      <main className="flex h-full min-h-0 flex-col">
        {mode === 'library' ? (
          <SkillLibrary target={catalogTarget} snapshot={snapshot} loading={loading} onSelect={(key) => void selectSkill(key)} onChanged={async () => { notifyUpdated('global'); await load() }} />
        ) : mode === 'create' ? (
          <SkillMetadataPanel key="create" mode="create" target={catalogTarget} scopes={writableScopes} defaultScope={defaultScope} onCreated={async (doc) => { setMode('editor'); notifyUpdated(); await load(); setSelectedKey(keyOf(doc)) }} onAskAgent={agentAvailable ? () => setAgentOpen((v) => !v) : undefined} />
        ) : mode === 'install' ? (
          <div className="min-h-0 flex-1 overflow-auto">
            <Empty><EmptyHeader><EmptyMedia variant="icon"><Download /></EmptyMedia><EmptyTitle>{t('market.import.title')}</EmptyTitle><EmptyDescription>{t('market.import.help')}</EmptyDescription></EmptyHeader><Button disabled={!writableScopes.length} onClick={() => setInstallOpen(true)}>{t('market.import.title')}</Button></Empty>
            {installOpen && <ImportDialog initialScope={defaultScope === 'workspace' ? 'workspace' : 'user'} projectID={projectId || undefined} onClose={() => setInstallOpen(false)} onInstalled={async (inst) => {
              const snap = await getSkills(catalogTarget)
              const first = snap.skills.find((s) => inst.bindings.some((b) => b.local.kind === 'skill' && b.local.id === s.name && b.local.scope === s.scope))
              setMode('editor'); notifyUpdated(); await load(); if (first) setSelectedKey(keyOf(first))
            }} />}
          </div>
        ) : mode === 'config' && document ? (
          <SkillMetadataPanel key={`config:${keyOf(document)}`} ref={configPanelRef} mode="config" target={catalogTarget} document={document} content={draft} scopes={writableScopes}
            onUpdated={(doc) => { setDocument(doc); setDraft(doc.content); patchSnapshotSummary(summaryOf(doc)); notifyUpdated() }}
            onIdentityChanged={async (doc) => { setDocument(doc); setDraft(doc.content); resetFile(); setMode('editor'); notifyUpdated(); await load(); setSelectedKey(keyOf(doc)) }}
            onCancel={() => setMode('editor')} onDelete={requestDelete} />
        ) : document && fileTree ? <>
          <div className="flex min-h-12 shrink-0 items-center gap-3 overflow-x-auto border-b border-[var(--nova-border)] px-3 py-2 [scrollbar-width:none] sm:px-4">
            {editingEntry ? <FileCode2 className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" /> : <FileText className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />}
            <div className="min-w-min flex-1">
              <div className="flex items-center gap-2">
                <span className="w-0 min-w-16 flex-1 truncate font-mono text-sm text-[var(--nova-text)]">{editingEntry ? `/${document.name}` : selectedFilePath}</span>
                <span className={pillCls}>{scopeLabel(document.scope, t)}</span>
                <span className={pillCls}>{skillCategoryLabel(skillCategory(document), t)}</span>
                {(document.capabilities || []).some((c) => c.trim() === WRITING_WORKFLOW) && <span className="shrink-0 whitespace-nowrap rounded bg-[var(--nova-active)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text)]">{t('skills.capabilities.writingWorkflowBadge')}</span>}
                {!editingEntry && <span className={pillCls}>{t('skills.files.reference')}</span>}
                {!document.active && <span className="shrink-0 whitespace-nowrap rounded bg-[var(--nova-warning-bg)] px-1.5 py-0.5 text-[10px] text-[var(--nova-warning)]">{t('skills.shadowed')}</span>}
                {document.agent && <span className={pillCls}>{document.agent}</span>}
                {!activeEditable && <Lock className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
              </div>
              <div className="mt-0.5 w-0 min-w-full truncate text-[11px] text-[var(--nova-text-faint)]">{editingEntry ? document.path : `${document.path.replace(/[\\/]SKILL\.md$/, '')}/${selectedFilePath}`}</div>
            </div>
            <div className="flex shrink-0 items-center gap-2 whitespace-nowrap">
              {document.editable && <>
                <button type="button" onClick={() => void openMode('config')} className={toolbarBtnCls}><Settings2 className="h-3.5 w-3.5" />{t('skills.config.action')}</button>
                {builtinPeer && <button type="button" onClick={async () => { if (await flushActive()) setConfirmRequest({ kind: 'restore', name: document.name, scope: scopeLabel(document.scope, t) }) }} disabled={editorSaving} className={toolbarBtnCls}><RefreshCw className="h-3.5 w-3.5" />{t('skills.restoreBuiltin.action')}</button>}
                <button type="button" onClick={requestDelete} disabled={editorSaving} className={`${toolbarBtnCls} text-[var(--nova-danger)]`}><Trash2 className="h-3.5 w-3.5" />{t('skills.delete.action')}</button>
              </>}
              <button type="button" onClick={() => setFileTreeOpen((cur) => { const next = !cur; fileTreePrefs.current.set(`${targetKey}\u0000${keyOf(document)}`, next); return next })} aria-pressed={fileTreeOpen} className={`nova-nav-item inline-flex h-7 shrink-0 items-center gap-1 rounded border border-[var(--nova-border)] px-2 text-[11px] ${fileTreeOpen ? 'is-active' : 'bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]'}`}><ListTree className="h-3.5 w-3.5" />{t('skills.files.title')}</button>
              <MarkdownViewToggle preview={activeView === 'preview'} onPreviewChange={(p) => setContentViewMode(p ? 'preview' : 'raw')} previewDisabled={!activeIsMd} />
              {document.scope === 'builtin' && <button type="button" onClick={() => void onCreateOverride()} disabled={editorSaving || (!overrideScope && !builtinOverride)} className={toolbarBtnCls}>
                {editorSaving ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : builtinOverride ? <FileCode2 className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
                {builtinOverride ? t('skills.override.open', { scope: scopeLabel(builtinOverride.scope, t) }) : t('skills.override.create', { scope: scopeLabel(overrideScope?.scope || 'user', t) })}
              </button>}
            </div>
          </div>
          <div className="flex min-h-0 flex-1">
            <InlineCollapsiblePane visible={fileTreeOpen} side="left" size="clamp(9rem, 42vw, 15rem)">
              <aside className="flex h-full min-h-0 w-[min(42vw,15rem)] min-w-36 shrink-0 flex-col border-r border-[var(--nova-border)] bg-[var(--nova-surface)]">
                <div className="flex h-9 shrink-0 items-center gap-2 border-b border-[var(--nova-border)] px-3 text-[10px] font-medium uppercase text-[var(--nova-text-faint)]"><FileText className="h-3.5 w-3.5" /><span className="truncate">{t('skills.files.title')}</span></div>
                <div className="flex min-h-0 flex-1 overflow-hidden p-1">
                  <NovaFileTree key={keyOf(document)} paths={fileTree.paths} presorted ariaLabel={t('skills.files.title')} searchLabel={t('files.tree.search')} initialExpandedPaths={fileTree.dirs} selectedPaths={selectedTreePaths}
                    onSelectionChange={(paths) => { const p = applicationFileTreePath(paths.at(-1) ?? ''); if (fileTree.files.has(p)) void selectFile(p) }}
                    renderContextMenu={(item, ctx) => {
                      const p = applicationFileTreePath(item.path), run = (fn: () => void) => { ctx.close(); fn() }
                      return <FileTreeMenu anchorRect={ctx.anchorRect}>
                        {fileTree.files.has(p) && <><FileTreeMenuItem onClick={() => run(() => void selectFile(p))}><ExternalLink />{t('changes.openFile')}</FileTreeMenuItem><FileTreeMenuSeparator /></>}
                        <FileTreeMenuItem onClick={() => run(() => void writeClipboardText(p).catch((cause) => { console.error('[features/skills/SkillEditor.tsx] copying Skill file path failed', { path: p, cause }); toast.error(t('files.tree.copyPathFailed')) }))}><Copy />{t('sidebar.copyRelativePath')}</FileTreeMenuItem>
                      </FileTreeMenu>
                    }} />
                </div>
              </aside>
            </InlineCollapsiblePane>
            <div className="flex min-h-0 min-w-0 flex-1 flex-col">
              {fileLoading ? <div className="flex min-h-0 flex-1 items-center justify-center gap-2 text-xs text-[var(--nova-text-faint)]"><Loader2 className="h-3.5 w-3.5 animate-spin" />{t('skills.files.loading')}</div>
                : <MarkdownEditPreview value={activeContent} onChange={(v) => editingEntry ? setDraft(v) : setFileDraft(v)} preview={activeView === 'preview'} readOnly={!activeEditable} previewContent={activeContent.replace(/^\uFEFF?---[ \t]*\r?\n[\s\S]*?\r?\n---[ \t]*(?:\r?\n|$)/, '')} />}
            </div>
          </div>
        </> : loading || selectedDocumentPending ? (
          <LoadingState label={t('skills.loading')} className="h-full min-h-0" />
        ) : (
          <EmptyState icon={Sparkles} title={t('skills.empty')} variant="page" className="h-full text-xs text-[var(--nova-text-faint)]" />
        )}
      </main>
    </ResourceManagerShell>
  )
}
