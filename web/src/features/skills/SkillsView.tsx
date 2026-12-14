import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Download, RefreshCw, Sparkles } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import { EmptyState } from '@/components/common/EmptyState'
import { LoadingState } from '@/components/common/LoadingState'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { useResponsiveAgentOpen } from '@/components/layout/resource-workspace'
import { ResourceManagerShell } from '@/components/resource-manager/ResourceManagerShell'
import { Button } from '@/components/ui/button'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { ImportDialog } from '@/features/market/ImportDialog'
import { useAutoSave } from '@/hooks/useAutoSave'
import {
  deleteSkillDocument, getSkillDocument, getSkillFileDocument, getSkills, saveSkillDocument, saveSkillFileDocument,
  skillCatalogTargetKey, type SkillCatalogTarget, type SkillDocument, type SkillFileDocument, type SkillInstallResult,
  type SkillScope, type SkillScopeInfo, type SkillSnapshot, type SkillSummary,
} from '@/lib/api'
import { SkillConfigPanel, type SkillConfigPanelHandle } from './SkillConfigPanel'
import { SkillCreatePanel } from './SkillCreatePanel'
import { SkillEditor } from './SkillEditor'
import { SkillLibrary } from './SkillLibrary'
import { SkillListPanel } from './SkillListPanel'
import {
  keyOf, preferredBuiltinOverrideScope, saveSkillWithRecovery, scopeLabel, skillEntryFile, skillFilePath,
  skillHasSupportingFiles, type SkillContentViewMode, type SkillsMode,
} from './skill-utils'

interface SkillContentDraft { id: string; updated_at?: string; scope: SkillScope; name: string; path: string; content: string }
interface SkillContentSaved extends SkillContentDraft { document?: SkillDocument; fileDocument?: SkillFileDocument }
type ConfirmRequest = { kind: 'delete'; name: string } | { kind: 'restore'; name: string; scope: string }

let nextSkillsViewSourceID = 1

const skillContentDraft = (doc: SkillDocument, path: string, content: string, updatedAt = doc.revision): SkillContentDraft =>
  ({ id: `${doc.scope}:${doc.name}:${path}`, updated_at: updatedAt, scope: doc.scope, name: doc.name, path, content })
const skillContentSignature = (v: Partial<SkillContentDraft>) => `${v.scope || ''}\u0000${v.name || ''}\u0000${v.path || ''}\u0000${v.content || ''}`
const skillSummaryOf = ({ name, description, category, capabilities, context, agent, model, scope, path, editable, active, enabled, updated_at }: SkillSummary): SkillSummary =>
  ({ name, description, category, capabilities, context, agent, model, scope, path, editable, active, enabled, updated_at })
const isSkillScope = (v: string | undefined): v is SkillScope => v === 'builtin' || v === 'user' || v === 'workspace' || v === 'shared'

function SkillInstallPanel({ target, scopes, defaultScope, onInstalled }: {
  target: SkillCatalogTarget; scopes: SkillScopeInfo[]; defaultScope: SkillScope
  onInstalled: (result: SkillInstallResult) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(true)
  return (
    <div className="min-h-0 flex-1 overflow-auto">
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon"><Download /></EmptyMedia>
          <EmptyTitle>{t('market.import.title')}</EmptyTitle>
          <EmptyDescription>{t('market.import.help')}</EmptyDescription>
        </EmptyHeader>
        <Button disabled={!scopes.length} onClick={() => setOpen(true)}>{t('market.import.title')}</Button>
      </Empty>
      {open && (
        <ImportDialog
          initialScope={defaultScope === 'workspace' ? 'workspace' : 'user'}
          projectID={target.kind === 'project' ? target.projectId : undefined}
          onClose={() => setOpen(false)}
          onInstalled={async (installation) => {
            const snapshot = await getSkills(target)
            const installed = snapshot.skills.filter((s) => installation.bindings.some((b) => b.local.kind === 'skill' && b.local.id === s.name && b.local.scope === s.scope))
            await onInstalled({ installed })
          }}
        />
      )}
    </div>
  )
}

export function SkillsView({ target, toolNavigationIntent }: { target: SkillCatalogTarget; toolNavigationIntent?: ToolNavigationIntent | null }) {
  const { t } = useTranslation()
  const targetKind = target.kind
  const projectId = target.kind === 'project' ? target.projectId : ''
  const catalogTarget = useMemo<SkillCatalogTarget>(() => targetKind === 'project' ? { kind: 'project', projectId } : { kind: 'global' }, [projectId, targetKind])
  const targetKey = skillCatalogTargetKey(catalogTarget)
  const agentAvailable = targetKind === 'project'

  const [snapshot, setSnapshot] = useState<SkillSnapshot>({ scopes: [], skills: [] })
  const [selectedKey, setSelectedKey] = useState<string | null>(null)
  const [document, setDocument] = useState<SkillDocument | null>(null)
  const [draft, setDraft] = useState('')
  const [selectedFilePath, setSelectedFilePath] = useState(skillEntryFile)
  const [fileDocument, setFileDocument] = useState<SkillFileDocument | null>(null)
  const [fileDraft, setFileDraft] = useState('')
  const [contentViewMode, setContentViewMode] = useState<SkillContentViewMode>('preview')
  const [fileTreeOpen, setFileTreeOpen] = useState(false)
  const [fileLoading, setFileLoading] = useState(false)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [mode, setMode] = useState<SkillsMode>('library')
  const [agentOpen, setAgentOpen] = useResponsiveAgentOpen()
  const [sidebarVisible, setSidebarVisible] = useState(true)
  const [confirmRequest, setConfirmRequest] = useState<ConfirmRequest | null>(null)
  const [documentReloadVersion, setDocumentReloadVersion] = useState(0)
  const [eventSource] = useState(() => `skills-view-${nextSkillsViewSourceID++}`)
  const configPanelRef = useRef<SkillConfigPanelHandle | null>(null)
  const fileTreePreferences = useRef(new Map<string, boolean>())
  const toolNavigationNonceRef = useRef(0)

  const notifySkillsUpdated = useCallback((overrideTargetKey = targetKey) => {
    window.dispatchEvent(new CustomEvent('nova:skills-updated', { detail: { source: eventSource, targetKey: overrideTargetKey } }))
  }, [eventSource, targetKey])

  const selectedSkill = useMemo(() => snapshot.skills.find((s) => keyOf(s) === selectedKey) ?? null, [selectedKey, snapshot.skills])
  const selectedDocumentPending = Boolean(selectedSkill && (!document || document.scope !== selectedSkill.scope || document.name !== selectedSkill.name))
  const editingEntryFile = selectedFilePath === skillEntryFile
  const activeEditable = editingEntryFile ? Boolean(document?.editable) : Boolean(fileDocument?.file.editable)
  const writableScopes = useMemo(() => snapshot.scopes.filter((s) => s.writable), [snapshot.scopes])
  const builtinOverrideScope = useMemo(() => preferredBuiltinOverrideScope(snapshot.scopes), [snapshot.scopes])
  const defaultWritableScope: SkillScope = builtinOverrideScope?.scope || 'user'
  const builtinOverride = useMemo(() => document && builtinOverrideScope ? snapshot.skills.find((s) => s.scope === builtinOverrideScope.scope && s.name === document.name) ?? null : null, [builtinOverrideScope, document, snapshot.skills])
  const builtinPeer = useMemo(() => document && document.scope !== 'builtin' ? snapshot.skills.find((s) => s.scope === 'builtin' && s.name === document.name) ?? null : null, [document, snapshot.skills])

  const autosaveDraft = useMemo<SkillContentDraft | null>(() => {
    if (!document || mode !== 'editor') return null
    if (editingEntryFile) return skillContentDraft(document, skillEntryFile, draft)
    return fileDocument ? skillContentDraft(document, selectedFilePath, fileDraft, fileDocument.revision) : null
  }, [document, draft, editingEntryFile, fileDocument, fileDraft, mode, selectedFilePath])

  const baselineDraft = useMemo<SkillContentDraft | null>(() => {
    if (!document) return null
    if (editingEntryFile) return skillContentDraft(document, skillEntryFile, document.content)
    return fileDocument ? skillContentDraft(document, selectedFilePath, fileDocument.content, fileDocument.revision) : null
  }, [document, editingEntryFile, fileDocument, selectedFilePath])

  const contentAutosave = useAutoSave<SkillContentDraft, SkillContentDraft, SkillContentSaved>({
    draft: autosaveDraft,
    baseline: baselineDraft,
    active: Boolean(autosaveDraft && activeEditable && !fileLoading),
    scopeKey: `${targetKey}\u0000${autosaveDraft?.id || selectedKey || ''}`,
    baselineFromSaved: (saved) => saved,
    signature: skillContentSignature,
    save: async (_id, payload, baseRevision) => {
      if (payload.path === skillEntryFile) {
        const saved = await saveSkillDocument(catalogTarget, payload.scope, payload.name, payload.content, undefined, baseRevision)
        return { ...payload, updated_at: saved.revision, document: saved }
      }
      const saved = await saveSkillFileDocument(catalogTarget, payload.scope, payload.name, payload.path, payload.content, baseRevision)
      return { ...payload, updated_at: saved.revision, fileDocument: saved }
    },
    rebase: {
      kind: 'text',
      resource: editingEntryFile ? 'skill_document' : 'skill_file',
      scope: (submitted) => `${targetKey}:${submitted.scope}`,
      loadLatest: async (submitted) => {
        const latest = submitted.path === skillEntryFile
          ? await getSkillDocument(catalogTarget, submitted.scope, submitted.name)
          : await getSkillFileDocument(catalogTarget, submitted.scope, submitted.name, submitted.path)
        return { value: { ...submitted, content: latest.content, updated_at: latest.revision }, revision: latest.revision }
      },
    },
    onSaved: (saved, _mode, submitted) => {
      if (saved.document) {
        setDocument(saved.document)
        setDraft((cur) => cur === submitted.content ? saved.document!.content : cur)
      } else if (saved.fileDocument) {
        setFileDocument(saved.fileDocument)
        setFileDraft((cur) => cur === submitted.content ? saved.fileDocument!.content : cur)
        setDocument((cur) => !cur || cur.scope !== saved.scope || cur.name !== saved.name ? cur : {
          ...cur, ...saved.fileDocument!.skill, content: cur.content,
          files: cur.files?.map((f) => f.path === saved.path ? saved.fileDocument!.file : f),
        })
      }
      const summary = saved.document ? skillSummaryOf(saved.document) : saved.fileDocument?.skill
      if (summary) setSnapshot((cur) => ({ ...cur, skills: cur.skills.map((s) => keyOf(s) === keyOf(summary) ? { ...s, ...summary } : s) }))
      notifySkillsUpdated()
    },
  })

  const flushContentAutosave = useCallback(async (force = false) => {
    try {
      const pending = contentAutosave.flushPending()
      if (pending) await pending
      else if (force || contentAutosave.status === 'error') await contentAutosave.saveNow('manual')
      return true
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      return false
    }
  }, [contentAutosave.flushPending, contentAutosave.saveNow, contentAutosave.status])

  const flushActiveAutosave = useCallback(async (force = false) =>
    mode === 'config' ? (configPanelRef.current?.flush() ?? true) : flushContentAutosave(force),
  [flushContentAutosave, mode])

  const load = useCallback(async (): Promise<SkillSnapshot | null> => {
    setLoading(true); setError(null)
    try {
      const data = await getSkills(catalogTarget)
      setSnapshot(data)
      setSelectedKey((cur) => cur && data.skills.some((s) => keyOf(s) === cur) ? cur : null)
      return data
    } catch (e) {
      setError((e as Error).message)
      return null
    } finally { setLoading(false) }
  }, [catalogTarget])

  useEffect(() => { void load() }, [load])

  const resetFileState = () => { setSelectedFilePath(skillEntryFile); setFileDocument(null); setFileDraft('') }

  useEffect(() => {
    let cancelled = false
    const scope = selectedSkill?.scope
    const name = selectedSkill?.name
    if (!scope || !name) {
      setDocument(null); setDraft(''); resetFileState(); setFileTreeOpen(false)
      return () => { cancelled = true }
    }
    setError(null)
    getSkillDocument(catalogTarget, scope, name)
      .then((doc) => {
        if (cancelled) return
        setDocument(doc); setDraft(doc.content); resetFileState(); setContentViewMode('preview')
        setFileTreeOpen(fileTreePreferences.current.get(`${targetKey}\u0000${keyOf(doc)}`) ?? skillHasSupportingFiles(doc))
      })
      .catch((e) => {
        if (!cancelled) { setDocument(null); setDraft(''); resetFileState(); setFileTreeOpen(false); setError((e as Error).message) }
      })
    return () => { cancelled = true }
  }, [catalogTarget, documentReloadVersion, selectedSkill?.name, selectedSkill?.scope, targetKey])

  const selectSkillFile = async (path: string) => {
    if (!document || path === selectedFilePath) return
    if (!await flushContentAutosave()) return
    setError(null)
    if (path === skillEntryFile) { resetFileState(); return }
    setFileLoading(true)
    try {
      const doc = await getSkillFileDocument(catalogTarget, document.scope, document.name, path)
      setFileDocument(doc); setFileDraft(doc.content); setSelectedFilePath(path)
    } catch (e) { setError((e as Error).message) }
    finally { setFileLoading(false) }
  }

  const onCreateBuiltinOverride = async () => {
    if (!document) return
    if (builtinOverride) { setSelectedKey(keyOf(builtinOverride)); setMode('editor'); setError(null); return }
    if (!builtinOverrideScope) { setError(t('skills.override.noWritable')); return }
    setSaving(true); setError(null)
    try {
      const doc = await saveSkillWithRecovery({
        target: catalogTarget, document, baseline: document.content, draft,
        saveTarget: { scope: builtinOverrideScope.scope, name: document.name },
        resource: 'skill_document', rebaseScope: `${targetKey}:${document.scope}`, rebaseID: `${document.scope}:${document.name}:override`,
      })
      setDocument(doc); setDraft(doc.content); resetFileState(); setSelectedKey(keyOf(doc)); setMode('editor')
      notifySkillsUpdated(); await load()
    } catch (e) { setError((e as Error).message) }
    finally { setSaving(false) }
  }

  const deleteCurrentDocument = async (): Promise<SkillSnapshot | null> => {
    if (!document?.editable) return null
    setSaving(true); setError(null)
    try {
      await deleteSkillDocument(catalogTarget, document.scope, document.name)
      setDocument(null); setDraft(''); resetFileState(); setMode('library'); notifySkillsUpdated()
      return await load()
    } catch (e) { setError((e as Error).message); throw e }
    finally { setSaving(false) }
  }

  const refreshSkills = useCallback(async () => {
    if (!await flushActiveAutosave()) return
    if (await load()) setDocumentReloadVersion((v) => v + 1)
  }, [flushActiveAutosave, load])

  useEffect(() => {
    const onSkillsUpdated = (event: Event) => {
      const detail = (event as CustomEvent<{ source?: string; targetKey?: string }>).detail
      if (detail?.source === eventSource) return
      if (detail?.targetKey && detail.targetKey !== targetKey && detail.targetKey !== 'global') return
      void refreshSkills()
    }
    window.addEventListener('nova:skills-updated', onSkillsUpdated)
    return () => window.removeEventListener('nova:skills-updated', onSkillsUpdated)
  }, [eventSource, refreshSkills, targetKey])

  const openMode = async (nextMode: SkillsMode) => {
    if (!await flushActiveAutosave()) return
    setMode(nextMode); closeMobilePanes(); setError(null)
  }

  const selectSkill = async (key: string) => {
    if (!await flushActiveAutosave()) return
    setSelectedKey(key); setMode('editor'); setSidebarVisible(true); setError(null); closeMobilePanes()
  }

  useEffect(() => {
    const intent = toolNavigationIntent
    if (!intent || intent.nonce === toolNavigationNonceRef.current || intent.target.kind !== 'config_resource' || intent.target.resource !== 'skill') return
    const id = intent.target.id || ''
    if (!id) { toolNavigationNonceRef.current = intent.nonce; return }
    const scope = isSkillScope(intent.target.scope) ? intent.target.scope : null
    const skill = snapshot.skills.find((item) => (!scope || item.scope === scope) && (item.name === id || item.path === id || keyOf(item) === id))
    if (!skill) return
    toolNavigationNonceRef.current = intent.nonce
    void selectSkill(keyOf(skill))
  }, [snapshot.skills, toolNavigationIntent?.nonce])

  const agentContext = useMemo(() => {
    const targetName = document?.name || 'new-skill'
    const scope = document?.scope === 'builtin' && builtinOverrideScope ? builtinOverrideScope.scope : document?.scope || defaultWritableScope
    return { mode, skill_name: targetName, skill_scope: scope, skill_source_scope: document?.scope || scope, skill_path: skillFilePath(snapshot.scopes.find((s) => s.scope === scope), targetName) || '' }
  }, [builtinOverrideScope, defaultWritableScope, document?.name, document?.scope, mode, snapshot.scopes])

  return (
    <ResourceManagerShell
      icon={Sparkles}
      title={t('skills.title')}
      subtitle={t('skills.subtitle')}
      error={error}
      errorTitle={t('skills.error')}
      onSaveShortcut={() => flushActiveAutosave(true)}
      sidebarVisible={sidebarVisible}
      onSidebarVisibleChange={setSidebarVisible}
      autosave={mode === 'editor' && document && activeEditable ? { status: contentAutosave.status, error: contentAutosave.error, onRetry: contentAutosave.retry } : null}
      actions={
        <Button type="button" variant="outline" size="sm" onClick={() => void refreshSkills()} disabled={loading} className="nova-nav-item border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
          <RefreshCw data-icon="inline-start" className={loading ? 'animate-spin' : undefined} />
          {t('common.refresh')}
        </Button>
      }
      sidebar={{
        id: 'skills-list',
        title: t('skills.title'),
        icon: <Sparkles className="size-4" />,
        mobileClassName: 'w-[min(90vw,380px)]',
        resize: { layoutKey: 'nova-skills-list-layout', label: t('layout.resize.sidebar'), defaultSize: '320px', minSize: '240px', maxSize: '42%' },
        content: (
          <SkillListPanel
            snapshot={snapshot} selectedKey={selectedKey} loading={loading} mode={mode}
            onLibrary={() => void openMode('library')} onCreate={() => void openMode('create')}
            onInstall={() => void openMode('install')} onSelect={(key) => void selectSkill(key)}
          />
        ),
      }}
      agent={{
        available: agentAvailable,
        open: agentOpen,
        onOpenChange: setAgentOpen,
        toggleLabel: t('skills.agent.button'),
        panelId: 'skills-agent',
        panelTitle: t('skills.agent.button'),
        wrapSurface: true,
        resize: { layoutKey: 'nova-skills-config-agent-layout', label: t('layout.resize.right'), defaultSize: '420px', minSize: '300px', maxSize: '65%', mainMinSize: '240px' },
        chat: {
          projectId, origin: 'skills', resourceId: agentContext.skill_name, context: agentContext,
          onMutated: () => { notifySkillsUpdated(); void refreshSkills() },
        },
      }}
      confirm={confirmRequest ? {
        open: true,
        onOpenChange: (open) => { if (!open) setConfirmRequest(null) },
        title: t(confirmRequest.kind === 'delete' ? 'skills.delete.action' : 'skills.restoreBuiltin.action'),
        description: confirmRequest.kind === 'delete'
          ? t('skills.delete.confirm', { name: confirmRequest.name })
          : t('skills.restoreBuiltin.confirm', { name: confirmRequest.name, scope: confirmRequest.scope }),
        confirmLabel: t(confirmRequest.kind === 'delete' ? 'skills.delete.action' : 'skills.restoreBuiltin.action'),
        tone: 'danger',
        onConfirm: async () => {
          if (confirmRequest.kind === 'delete') { await deleteCurrentDocument(); return }
          if (!builtinPeer) return
          const name = document?.name
          const data = await deleteCurrentDocument()
          const revealed = data?.skills.find((s) => s.name === name && s.active) || data?.skills.find((s) => s.name === name && s.scope === 'builtin')
          setSelectedKey(revealed ? keyOf(revealed) : null)
        },
      } : null}
    >
      <main className="flex h-full min-h-0 flex-col">
        {mode === 'library' ? (
          <SkillLibrary target={catalogTarget} snapshot={snapshot} loading={loading} onSelect={(key) => void selectSkill(key)} onChanged={async () => { notifySkillsUpdated('global'); await load() }} />
        ) : mode === 'create' ? (
          <SkillCreatePanel target={catalogTarget} scopes={writableScopes} defaultScope={defaultWritableScope} onCreated={async (doc) => { setMode('editor'); notifySkillsUpdated(); await load(); setSelectedKey(keyOf(doc)) }} onAskAgent={agentAvailable ? () => setAgentOpen((v) => !v) : undefined} />
        ) : mode === 'install' ? (
          <SkillInstallPanel target={catalogTarget} scopes={writableScopes} defaultScope={defaultWritableScope} onInstalled={async (result) => { setMode('editor'); notifySkillsUpdated(); await load(); if (result.installed[0]) setSelectedKey(keyOf(result.installed[0])) }} />
        ) : mode === 'config' && document ? (
          <SkillConfigPanel
            ref={configPanelRef} target={catalogTarget} document={document} content={draft} scopes={writableScopes}
            onUpdated={(doc) => {
              const summary = skillSummaryOf(doc)
              setDocument(doc); setDraft(doc.content)
              setSnapshot((cur) => ({ ...cur, skills: cur.skills.map((s) => keyOf(s) === keyOf(summary) ? { ...s, ...summary } : s) }))
              notifySkillsUpdated()
            }}
            onIdentityChanged={async (doc) => { setDocument(doc); setDraft(doc.content); resetFileState(); setMode('editor'); notifySkillsUpdated(); await load(); setSelectedKey(keyOf(doc)) }}
            onCancel={() => setMode('editor')}
            onDelete={async () => { if (document.editable && await flushActiveAutosave()) setConfirmRequest({ kind: 'delete', name: document.name }) }}
          />
        ) : document ? (
          <SkillEditor
            document={document} fileDocument={fileDocument} draft={draft} fileDraft={fileDraft} selectedFilePath={selectedFilePath}
            viewMode={contentViewMode} fileTreeOpen={fileTreeOpen} fileLoading={fileLoading} saving={saving || contentAutosave.status === 'saving'}
            builtinOverride={builtinOverride} builtinOverrideScope={builtinOverrideScope} builtinPeer={builtinPeer}
            onDraftChange={setDraft} onFileDraftChange={setFileDraft} onSelectFile={(p) => void selectSkillFile(p)}
            onToggleFileTree={() => setFileTreeOpen((cur) => { const next = !cur; fileTreePreferences.current.set(`${targetKey}\u0000${keyOf(document)}`, next); return next })}
            onViewModeChange={setContentViewMode}
            onOpenConfig={() => { if (document.editable) void openMode('config') }}
            onDelete={async () => { if (document.editable && await flushActiveAutosave()) setConfirmRequest({ kind: 'delete', name: document.name }) }}
            onRestoreBuiltin={async () => { if (document.editable && builtinPeer && await flushActiveAutosave()) setConfirmRequest({ kind: 'restore', name: document.name, scope: scopeLabel(document.scope, t) }) }}
            onCreateBuiltinOverride={() => void onCreateBuiltinOverride()}
          />
        ) : loading || selectedDocumentPending ? (
          <LoadingState label={t('skills.loading')} className="h-full min-h-0" />
        ) : (
          <EmptyState icon={Sparkles} title={t('skills.empty')} variant="page" className="h-full text-xs text-[var(--nova-text-faint)]" />
        )}
      </main>
    </ResourceManagerShell>
  )
}
