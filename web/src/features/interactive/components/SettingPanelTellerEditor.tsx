import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Check, ChevronDown, Edit3, FileText, Loader2, Plus, Sparkles, Trash2, Upload } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { createAgentCommandID } from '@/lib/api'
import { createAgentChatSession, getAgentChatProjects, notifyAgentChatProjectUpdated, runAgentChatStream } from '@/features/agent-chat/api'
import { buildConfigurationAgentMessage } from '@/features/agent-chat/configuration-message'
import { readAgentChatActiveSession } from '@/features/agent-chat/session-preferences'
import { agentCommandRetryKey, isKnownAgentCommandOutcome, rememberAgentCommandID } from '@/lib/agent-command'
import { isSaveShortcut } from '@/lib/keyboard'
import { readTextFile } from '@/lib/text-file'
import { rebaseText, rebaseTextWithRecovery } from '@/lib/three-way-rebase'
import { useAutoSave } from '@/hooks/useAutoSave'
import { MessageList } from '@/components/Chat/MessageList'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { agentViewContent, buildAgentMessageViews } from '@/lib/agent-message-view'
import type { AgentUIMessage } from '@/lib/agent-ui'
import { applyTimelineBatch, TimelineStreamProjection } from '@/lib/agent-stream-projection'
import { createAgentDataMessage, createAgentTextMessage } from '@/lib/agent-ui-message'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogTitle } from '@/components/ui/dialog'
import { getStyleReferences, readStyleReferenceFile, saveStyleReference, updateStyleReferenceFile } from '../api'
import type { StyleReference, StyleReferenceFileDocument, StyleRule, Teller, TellerPromptSlot } from '../types'
import { presetActionButtonClassName as actionBtnCls, PresetEmptyState, PresetField as Field, presetIconActionClassName as iconBtnCls, presetInputClassName as inputCls, PresetMetadataPanel, presetSelectClassName as selectCls } from './preset-config/PresetEditorChrome'
import { PromptSlotEditor } from './setting-panel/PromptSlotEditor'

type TellerTarget = TellerPromptSlot['target']
const TELLER_TARGETS: TellerTarget[] = ['system', 'turn_context']
const TARGET_KEY_PREFIX: Record<TellerTarget, string> = { system: 'settingPanel.target.system', turn_context: 'settingPanel.target.turnContext' }
const STYLE_SOURCE_LIMIT = 40000
const STYLE_FILE_ACCEPT = '.txt,.md,.markdown,text/plain,text/markdown,text/x-markdown'
const STYLE_MARKDOWN_TAG = 'style_reference_markdown'
export const STYLE_REFERENCES_UPDATED_EVENT = 'nova:style-references-updated'
const DIALOG_PANEL_BASE = 'nova-panel flex max-h-[min(760px,calc(100vh-2rem))] flex-col overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]'

let nextStyleRefSourceID = 1
const notifyStyleRefsUpdated = (source: string, path: string) =>
  window.dispatchEvent(new CustomEvent<{ source?: string; paths?: string[] }>(STYLE_REFERENCES_UPDATED_EVENT, { detail: { source, paths: path ? [path] : undefined } }))

export function TellerEditor({ projectId, draft, setDraft, activeSlotId, setActiveSlotId, onSave }: {
  projectId: string; draft: Teller | null; setDraft: (draft: Teller | null) => void
  activeSlotId: string; setActiveSlotId: (id: string) => void; onSave: () => void
}) {
  const { t } = useTranslation()
  const activeSlot = draft?.slots?.find((s) => s.id === activeSlotId) || draft?.slots?.[0] || null
  const [targetPickerOpen, setTargetPickerOpen] = useState(false)
  const [styleReferences, setStyleReferences] = useState<StyleReference[]>([])

  const refreshStyleReferences = useCallback(async () => {
    try { const refs = await getStyleReferences(); setStyleReferences(refs); return refs }
    catch (err) { console.warn('[teller-editor] Failed to load shared style references', err); setStyleReferences([]); return [] }
  }, [])

  useEffect(() => { void refreshStyleReferences() }, [refreshStyleReferences])
  useEffect(() => { setTargetPickerOpen(false) }, [activeSlotId])

  if (!draft) return <PresetEmptyState title={t('settingPanel.editor.noTellerSelected')} description={t('settingPanel.editor.noTellerSelectedDesc')} />

  const slots = draft.slots || []
  const updateSlotById = (slotId: string, patch: Partial<TellerPromptSlot>) =>
    setDraft({ ...draft, slots: slots.map((s) => (s.id === slotId ? { ...s, ...patch } : s)) })
  const targetText = (target: TellerTarget, part: 'label' | 'summary' | 'detail') =>
    t(`${TARGET_KEY_PREFIX[target] || TARGET_KEY_PREFIX.turn_context}.${part}`)

  return (
    <div data-testid="teller-editor" className="teller-editor flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      <div data-testid="teller-content-scroll" className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto">
        <PresetMetadataPanel
          name={draft.name} description={draft.description}
          status={t(draft.custom ? 'settingPanel.custom' : draft.builtin_overridden ? 'settingPanel.builtInOverridden' : 'settingPanel.builtIn')}
          hint={t(draft.custom ? 'settingPanel.storyDirector.customEditable' : 'settingPanel.storyDirector.builtInEditHint')}
          onNameChange={(name) => setDraft({ ...draft, name })} onDescriptionChange={(description) => setDraft({ ...draft, description })}
        />

        <section className="shrink-0 border-b border-[var(--preset-line)] bg-[var(--preset-surface)] p-3 sm:p-4">
          <div className="mb-3">
            <div className="text-xs font-medium text-[var(--nova-text)]">{t('settingPanel.styleRules.title')}</div>
            <div className="mt-1 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('settingPanel.styleRules.desc')}</div>
          </div>
          <InteractiveStyleReferencesEditor
            projectId={projectId} references={styleReferences} refreshReferences={refreshStyleReferences}
            globalRefs={draft.style_refs ?? []} onGlobalRefsChange={(style_refs) => setDraft({ ...draft, style_refs })}
            rules={draft.style_rules ?? []} onRulesChange={(style_rules) => setDraft({ ...draft, style_rules })}
          />
        </section>

        <PromptSlotEditor<TellerTarget>
          slots={slots} activeSlot={activeSlot}
          layoutClassName="teller-injection-layout grid min-h-[320px] min-w-0 flex-1 shrink-0"
          asideClassName="teller-injection-rules" ruleGridClassName="teller-rule-grid" summaryClassName="teller-rule-summary"
          rulesTitle={t('settingPanel.injectRules.title')} emptyDescription={t('settingPanel.injectRules.emptyDesc')}
          targetLabel={(v) => targetText(v, 'label')} targetSummary={(v) => targetText(v, 'summary')} targetDetail={(v) => targetText(v, 'detail')}
          renderTargetPicker={(slot) => (
            <div className="grid gap-1.5">
              <span className="text-[11px] text-[var(--nova-text-faint)]">{t('settingPanel.field.injectTarget')}</span>
              <Popover open={targetPickerOpen} onOpenChange={setTargetPickerOpen}>
                <PopoverTrigger asChild>
                  <button type="button" aria-label={t('settingPanel.field.injectTarget')} className={`${selectCls} flex w-full items-center justify-between gap-2 px-3 text-left text-[var(--nova-text)]`}>
                    <span className="min-w-0 flex-1 truncate">{targetText(slot.target, 'label')}</span>
                    <ChevronDown className={`h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)] transition ${targetPickerOpen ? 'rotate-180' : ''}`} />
                  </button>
                </PopoverTrigger>
                <PopoverContent align="start" sideOffset={6} className="nova-panel w-[320px] border border-[var(--nova-border)] p-1.5 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
                  {TELLER_TARGETS.map((value) => (
                    <button
                      key={value} type="button" onClick={() => { updateSlotById(slot.id, { target: value }); setTargetPickerOpen(false) }}
                      className={`flex w-full items-start gap-2 rounded-md px-3 py-2.5 text-left transition ${slot.target === value ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}
                    >
                      <span className={`mt-0.5 flex h-4 w-4 shrink-0 items-center justify-center rounded-full border ${slot.target === value ? 'border-[var(--nova-accent)] bg-[var(--nova-accent)]/15 text-[var(--nova-accent)]' : 'border-[var(--nova-border)] text-transparent'}`}>
                        <Check className="h-3 w-3" />
                      </span>
                      <span className="min-w-0 flex-1">
                        <span className="block text-xs font-medium">{targetText(value, 'label')}</span>
                        <span className="mt-0.5 block text-[11px] leading-4 text-[var(--nova-text-faint)]">{targetText(value, 'summary')}</span>
                      </span>
                    </button>
                  ))}
                </PopoverContent>
              </Popover>
            </div>
          )}
          onSelectSlot={setActiveSlotId}
          onAddSlot={() => {
            const id = `slot-${Date.now()}`
            setDraft({ ...draft, slots: [...slots, { id, name: t('settingPanel.injectRules.newRuleName'), target: 'turn_context', enabled: true, content: '' }] })
            setActiveSlotId(id)
          }}
          onDeleteSlot={() => {
            if (!activeSlot) return
            const next = slots.filter((s) => s.id !== activeSlot.id)
            setDraft({ ...draft, slots: next }); setActiveSlotId(next[0]?.id || '')
          }}
          onToggleSlot={(id, enabled) => updateSlotById(id, { enabled })}
          onUpdateSlot={updateSlotById} onSave={onSave}
        />
      </div>
    </div>
  )
}

function InteractiveStyleReferencesEditor({ projectId, references, refreshReferences, globalRefs, onGlobalRefsChange, rules, onRulesChange }: {
  projectId: string; references: StyleReference[]; refreshReferences: () => Promise<StyleReference[]>
  globalRefs: string[]; onGlobalRefsChange: (refs: string[]) => void; rules: StyleRule[]; onRulesChange: (rules: StyleRule[]) => void
}) {
  const { t } = useTranslation()
  const updateRule = (index: number, patch: Partial<StyleRule>) => onRulesChange(rules.map((r, i) => (i === index ? { ...r, ...patch } : r)))

  return (
    <div className="flex flex-col gap-2">
      <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2">
        <StyleReferenceControls
          projectId={projectId} references={references} refreshReferences={refreshReferences}
          refs={globalRefs} onRefsChange={onGlobalRefsChange}
          prefix={<Input className={`${inputCls} cursor-default md:min-w-44 md:flex-1`} readOnly aria-label={t('settingPanel.style.scope')} value={t('settingPanel.style.scopeGlobal')} />}
        />
      </div>
      {rules.map((rule, index) => (
        <div key={index} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2">
          <StyleReferenceControls
            projectId={projectId} references={references} refreshReferences={refreshReferences}
            refs={rule.style_refs || []} contents={rule.style_contents || []}
            onRefsChange={(style_refs) => updateRule(index, { style_refs })}
            onContentsChange={(style_contents) => updateRule(index, { style_contents })}
            prefix={<Input className={`${inputCls} md:min-w-44 md:flex-1`} value={rule.scene} placeholder={t('settingPanel.placeholder.scene')} onChange={(e) => updateRule(index, { scene: e.target.value })} />}
            extraActions={(
              <Button className={`${actionBtnCls} justify-center hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]`} variant="outline" size="sm" onClick={() => onRulesChange(rules.filter((_, i) => i !== index))}>
                <Trash2 data-icon="inline-start" />{t('common.delete')}
              </Button>
            )}
          />
        </div>
      ))}
      <div className="flex flex-wrap items-center gap-2">
        <Button className={actionBtnCls} variant="outline" size="sm" onClick={() => onRulesChange([...rules, { scene: '', style_refs: [] }])}>
          <Plus data-icon="inline-start" />{t('settingPanel.style.addRule')}
        </Button>
      </div>
    </div>
  )
}

function useStyleDocAutoSave(
  doc: StyleReferenceFileDocument | null, content: string, active: boolean,
  onDocSaved: (saved: StyleReferenceFileDocument, submittedContent: string) => void, onDocError: (message: string) => void,
) {
  type StyleDraft = { id: string; updated_at?: string; path: string; content: string }
  type StyleSaved = StyleDraft & { document: StyleReferenceFileDocument }
  const errRef = useRef(onDocError)
  errRef.current = onDocError
  const draft = useMemo<StyleDraft | null>(() => (doc ? { id: doc.reference.display_path, updated_at: doc.revision, path: doc.reference.display_path, content } : null), [content, doc])
  const baseline = useMemo<StyleDraft | null>(() => (doc ? { id: doc.reference.display_path, updated_at: doc.revision, path: doc.reference.display_path, content: doc.content } : null), [doc])
  const autosave = useAutoSave<StyleDraft, StyleDraft, StyleSaved>({
    draft, baseline, active: active && Boolean(doc), scopeKey: doc?.reference.display_path || '', valid: Boolean(content.trim()),
    baselineFromSaved: (saved, submitted) => ({ ...submitted, content: saved.document.content, updated_at: saved.document.revision }),
    signature: (v) => `${(v as Partial<StyleDraft>).path || ''}\u0000${(v as Partial<StyleDraft>).content || ''}`,
    save: async (_id, payload, baseRevision) => {
      const saved = await updateStyleReferenceFile({ path: payload.path, content: payload.content, base_revision: baseRevision || payload.updated_at || '' })
      return { ...payload, document: saved, updated_at: saved.revision }
    },
    rebase: {
      kind: 'text', resource: 'style_reference', scope: 'user',
      loadLatest: async (submitted) => {
        const latest = await readStyleReferenceFile(submitted.path)
        return { value: { ...submitted, content: latest.content, updated_at: latest.revision }, revision: latest.revision }
      },
    },
    onSaved: (saved, _mode, submitted) => onDocSaved(saved.document, submitted.content),
  })
  const hasDoc = Boolean(doc)
  const flush = useCallback(async (force = false) => {
    if (!hasDoc) return true
    try {
      const pending = autosave.flushPending()
      if (pending) await pending
      else if (force || autosave.status === 'error') await autosave.saveNow('manual')
      return true
    } catch (err) { errRef.current(err instanceof Error ? err.message : String(err)); return false }
  }, [autosave.flushPending, autosave.saveNow, autosave.status, hasDoc])
  return { status: autosave.status, error: autosave.error, retry: autosave.retry, flush }
}

interface StyleUploadDraft { name: string; description: string; filename: string; content: string }

function StyleReferenceControls({
  projectId, references, refreshReferences, refs, contents = [], onRefsChange, onContentsChange, prefix, extraActions,
}: {
  projectId: string; references: StyleReference[]; refreshReferences: () => Promise<StyleReference[]>
  refs: string[]; contents?: string[]; onRefsChange: (refs: string[]) => void; onContentsChange?: (contents: string[]) => void
  prefix?: ReactNode; extraActions?: ReactNode
}) {
  const { t } = useTranslation()
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const [pickerOpen, setPickerOpen] = useState(false)
  const [uploadOpen, setUploadOpen] = useState(false)
  const [uploadDraft, setUploadDraft] = useState<StyleUploadDraft | null>(null)
  const [uploading, setUploading] = useState<'extract' | 'direct' | null>(null)
  const [uploadError, setUploadError] = useState('')
  const [uploadNotice, setUploadNotice] = useState('')
  const [extractMessages, setExtractMessages] = useState<AgentUIMessage[]>([])
  const [uploadDocument, setUploadDocument] = useState<StyleReferenceFileDocument | null>(null)
  const [editOpen, setEditOpen] = useState(false)
  const [editLoading, setEditLoading] = useState(false)
  const [editError, setEditError] = useState('')
  const [editDocument, setEditDocument] = useState<StyleReferenceFileDocument | null>(null)
  const [editContent, setEditContent] = useState('')
  const [editPath, setEditPath] = useState('')
  const [eventSource] = useState(() => `style-reference-controls-${nextStyleRefSourceID++}`)
  const editBaselineRef = useRef({ content: '', revision: '' })
  const editLatestRef = useRef({ content: '', path: '' })
  editLatestRef.current = { content: editContent, path: editPath }
  const extractionCommandIDsRef = useRef(new Map<string, string>())

  const summary = !refs.length && !contents.length ? t('settingPanel.style.noSelected') : t('settingPanel.style.button', { count: refs.length + contents.length })

  const uploadAutosave = useStyleDocAutoSave(uploadDocument, uploadDraft?.content || '', uploadOpen && uploading === null, (saved, submitted) => {
    setUploadDocument(saved)
    setUploadDraft((cur) => (cur?.content === submitted ? { ...cur, content: saved.content } : cur))
    notifyStyleRefsUpdated(eventSource, saved.reference.display_path); void refreshReferences()
  }, setUploadError)

  const editAutosave = useStyleDocAutoSave(editDocument, editContent, editOpen && !editLoading, (saved, submitted) => {
    editBaselineRef.current = { content: saved.content, revision: saved.revision }
    setEditDocument(saved)
    setEditContent((cur) => (cur === submitted ? saved.content : cur))
    notifyStyleRefsUpdated(eventSource, saved.reference.display_path); void refreshReferences()
  }, setEditError)

  const addRef = (path: string) => { const n = path.trim(); if (n && !refs.includes(n)) onRefsChange([...refs, n]) }
  const removeRef = (path: string) => onRefsChange(refs.filter((i) => i !== path))
  const toggleRef = (path: string) => (refs.includes(path) ? removeRef(path) : addRef(path))

  const openUploadDialog = (draft: StyleUploadDraft = { name: '', description: '', filename: markdownFilename(`style-${Date.now()}.md`), content: '' }) => {
    setUploadDraft(draft); setUploadError(''); setUploadNotice(''); setExtractMessages([]); setUploadDocument(null); setUploadOpen(true)
  }

  const openStyleEditor = async (path: string) => {
    const normalized = path.trim()
    if (!normalized) return
    setPickerOpen(false); setEditOpen(true); setEditLoading(true); setEditError(''); setEditDocument(null); setEditContent(''); setEditPath(normalized)
    try {
      const doc = await readStyleReferenceFile(normalized)
      editBaselineRef.current = { content: doc.content, revision: doc.revision }
      setEditDocument(doc); setEditContent(doc.content); setEditPath(doc.reference.display_path || normalized)
    } catch (err) { setEditError(err instanceof Error ? err.message : t('settingPanel.style.editLoadFailed')) }
    finally { setEditLoading(false) }
  }

  const closeStyleEditor = async () => {
    if (!await editAutosave.flush()) return
    setEditOpen(false); setEditError(''); setEditDocument(null); setEditContent(''); setEditPath('')
    editBaselineRef.current = { content: '', revision: '' }
  }

  useEffect(() => {
    if (!editOpen || !editPath) return
    const onUpdated = (event: Event) => {
      const detail = (event as CustomEvent<{ source?: string; paths?: string[] }>).detail
      if (detail?.source === eventSource || (detail?.paths && !detail.paths.includes(editPath))) return
      const requestedPath = editPath
      void readStyleReferenceFile(requestedPath).then(async (latest) => {
        if (editLatestRef.current.path !== requestedPath) return
        const captured = editLatestRef.current.content
        let rebased = await rebaseTextWithRecovery({
          resource: 'style_reference', scope: 'user', id: requestedPath,
          baseline: { revision: editBaselineRef.current.revision, value: editBaselineRef.current.content },
          local: { revision: editBaselineRef.current.revision, value: captured },
          external: { revision: latest.revision, value: latest.content },
        })
        if (editLatestRef.current.path !== requestedPath) return
        if (editLatestRef.current.content !== captured) rebased = rebaseText(captured, editLatestRef.current.content, rebased)
        setEditContent(rebased); editBaselineRef.current = { content: latest.content, revision: latest.revision }; setEditDocument(latest)
        void refreshReferences()
      }).catch((error) => console.warn('[teller-editor] failed to reload an external style reference update', error))
    }
    window.addEventListener(STYLE_REFERENCES_UPDATED_EVENT, onUpdated)
    return () => window.removeEventListener(STYLE_REFERENCES_UPDATED_EVENT, onUpdated)
  }, [editOpen, editPath, eventSource, refreshReferences])

  const closeUploadDialog = async () => {
    if (uploading || !await uploadAutosave.flush()) return
    setUploadOpen(false); setUploadError(''); setUploadNotice(''); setUploadDraft(null); setUploadDocument(null)
  }

  const handleFileSelected = async (file?: File) => {
    if (!file) return
    try {
      openUploadDialog({ name: filenameTitle(file.name), description: t('settingPanel.style.uploadDescription', { filename: file.name }), filename: markdownFilename(file.name), content: limitStyleSource(await readTextFile(file)) })
    } catch (err) { console.warn('[teller-editor] Failed to read style content file', err) }
    finally { if (fileInputRef.current) fileInputRef.current.value = '' }
  }

  const saveUploadDraft = async () => {
    if (!uploadDraft || uploadDocument || uploading) return
    setUploading('direct'); setUploadError(''); setUploadNotice('')
    try {
      const ref = await saveStyleReference(normalizeStyleUploadDraft(uploadDraft))
      notifyStyleRefsUpdated(eventSource, ref.display_path); await refreshReferences(); addRef(ref.display_path)
      setUploadOpen(false); setUploadDraft(null); setUploadDocument(null)
    } catch (err) { setUploadError(err instanceof Error ? err.message : t('settingPanel.style.uploadFailed')) }
    finally { setUploading(null) }
  }

  const extractWithAgent = async () => {
    if (!uploadDraft || uploading) return
    let retryKey = ''
    setUploading('extract'); setUploadError(''); setUploadNotice(''); setUploadDocument(null)
    try {
      const request = normalizeStyleUploadDraft(uploadDraft)
      const targetPath = `.denova/styles/${request.filename}`
      retryKey = agentCommandRetryKey('configuration:style-extraction', 'start', { targetPath, ...request })
      const commandID = rememberAgentCommandID(extractionCommandIDsRef.current, retryKey, createAgentCommandID)
      const displayMessage = `${t('settingPanel.style.extractSave')}: ${request.name}`
      setExtractMessages([
        createAgentTextMessage({ role: 'user', text: displayMessage }),
        createAgentTextMessage({ role: 'system', text: t('settingPanel.style.extractProgress.connecting') }),
      ])
      const sessionID = await resolveConfigurationSession(projectId)
      const stream = await runAgentChatStream(projectId, {
        command_id: commandID, session_id: sessionID, display_message: displayMessage,
        message: buildConfigurationAgentMessage(buildStyleExtractionInstruction(request), {
          origin: 'teller', resourceId: '__style_reference_extract__',
          context: { style_reference_target: targetPath, style_reference_name: request.name, style_reference_mode: 'extract_and_write_markdown' },
        }),
      })
      extractionCommandIDsRef.current.delete(retryKey)
      notifyAgentChatProjectUpdated(projectId)

      const toolArgsByKey: Record<string, { name: string; args: string }> = {}
      let generated = ''
      const projection = new TimelineStreamProjection()
      const reader = stream.getReader()
      try {
        while (true) {
          const { done, value } = await reader.read()
          if (done) break
          const { turnEvent } = projection.consume(value)
          const batch = projection.takeBatch()
          if (batch.retractIDs.length || batch.updates.size || batch.patches.size) {
            setExtractMessages((cur) => applyTimelineBatch(cur, batch))
            for (const item of batch.updates.values()) {
              for (const view of buildAgentMessageViews([item])) {
                if (view.kind === 'assistant') generated = agentViewContent(view)
                else if (view.kind === 'tool' && view.toolName) toolArgsByKey[view.partId] = { name: view.toolName, args: typeof view.input === 'string' ? view.input : JSON.stringify(view.input ?? '') }
                else if (view.kind === 'error') throw new Error(agentViewContent(view) || t('settingPanel.style.extractFailed'))
              }
            }
          }
          if (turnEvent?.event === 'error') throw new Error((typeof turnEvent.data?.message === 'string' && turnEvent.data.message) || t('settingPanel.style.extractFailed'))
        }
      } finally {
        projection.finish()
        const finalBatch = projection.takeBatch()
        if (finalBatch.updates.size || finalBatch.patches.size) setExtractMessages((cur) => applyTimelineBatch(cur, finalBatch))
        reader.releaseLock()
      }

      const fallbackMarkdown = normalizeExtractedStyleMarkdown(extractStyleMarkdownFromTools(toolArgsByKey) || generated, request)
      let doc: StyleReferenceFileDocument
      try { doc = await readStyleReferenceFile(targetPath) }
      catch {
        if (!fallbackMarkdown) throw new Error(t('settingPanel.style.extractMissing'))
        doc = await readStyleReferenceFile((await saveStyleReference({ ...request, content: fallbackMarkdown })).display_path)
      }
      notifyStyleRefsUpdated(eventSource, doc.reference.display_path)
      const created = (await refreshReferences()).find((i) => i.display_path === doc.reference.display_path) || doc.reference
      addRef(created.display_path)
      setUploadDocument(doc)
      setUploadDraft({
        ...request, name: created.name || request.name, description: created.description || request.description,
        filename: markdownFilename((created.display_path || targetPath).split('/').pop() || targetPath), content: limitStyleSource(doc.content),
      })
      setUploadNotice(t('settingPanel.style.extractSaved', { path: created.display_path }))
      setExtractMessages((cur) => [...cur, createAgentDataMessage({ type: 'agent-system', data: { content: `${t('settingPanel.style.extractProgress.saved')}: ${created.display_path}` } })])
    } catch (err) {
      if (retryKey && isKnownAgentCommandOutcome(err)) extractionCommandIDsRef.current.delete(retryKey)
      const message = err instanceof Error ? err.message : t('settingPanel.style.extractFailed')
      setUploadError(message)
      setExtractMessages((cur) => [...cur, createAgentDataMessage({ type: 'agent-error', data: { content: message } })])
    } finally {
      notifyAgentChatProjectUpdated(projectId)
      setUploading(null)
    }
  }

  return (
    <div className="min-w-0">
      <input ref={fileInputRef} type="file" accept={STYLE_FILE_ACCEPT} className="hidden" onChange={(e) => void handleFileSelected(e.target.files?.[0])} />
      <div className="flex flex-col gap-2 md:flex-row md:flex-wrap md:items-center">
        {prefix}
        <Popover open={pickerOpen} onOpenChange={setPickerOpen}>
          <PopoverTrigger asChild>
            <Button className={`${actionBtnCls} justify-center`} variant="outline" size="sm"><FileText data-icon="inline-start" />{t('settingPanel.style.pickReference')}</Button>
          </PopoverTrigger>
          <PopoverContent align="start" className="nova-panel max-h-72 w-72 overflow-y-auto border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-1 text-[var(--nova-text)]">
            {references.length === 0 ? (
              <div className="px-2 py-3 text-xs text-[var(--nova-text-faint)]">{t('settingPanel.style.noReferences')}</div>
            ) : references.map((ref) => (
              <div key={ref.display_path} className="flex w-full min-w-0 items-start gap-1 rounded-md text-xs hover:bg-[var(--nova-hover)]">
                <button type="button" className="flex min-w-0 flex-1 items-start gap-2 px-2 py-2 text-left" onClick={() => toggleRef(ref.display_path)}>
                  <Check className={`mt-0.5 h-3.5 w-3.5 shrink-0 ${refs.includes(ref.display_path) ? 'opacity-100' : 'opacity-0'}`} />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-[var(--nova-text)]">{ref.name || ref.display_path}</span>
                    <span className="mt-0.5 block truncate text-[11px] text-[var(--nova-text-faint)]">{ref.description || ref.display_path}</span>
                  </span>
                </button>
                <Button className={`${iconBtnCls} m-1 shrink-0`} variant="outline" size="icon" onClick={() => void openStyleEditor(ref.display_path)} aria-label={t('settingPanel.style.editReference', { name: ref.name || ref.display_path })}>
                  <Edit3 data-icon="inline-start" />
                </Button>
              </div>
            ))}
          </PopoverContent>
        </Popover>
        <Button className={`${actionBtnCls} justify-center`} variant="outline" size="sm" onClick={() => openUploadDialog()}><Upload data-icon="inline-start" />{t('settingPanel.style.upload')}</Button>
        {extraActions}
      </div>

      <div className="mt-1 truncate px-1 text-xs text-[var(--nova-text-faint)]">→ {summary}</div>
      {(refs.length > 0 || contents.length > 0) && (
        <div className="mt-2 grid gap-1.5">
          {refs.map((path) => {
            const ref = references.find((i) => i.display_path === path)
            return (
              <div key={path} className="flex min-w-0 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 py-1.5 text-xs">
                <button type="button" className="flex min-w-0 flex-1 items-center gap-2 text-left" onClick={() => void openStyleEditor(path)} aria-label={t('settingPanel.style.editReference', { name: ref?.name || path })}>
                  <FileText className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                  <span className="min-w-0 flex-1 truncate text-[var(--nova-text-muted)]">{ref?.name || path}</span>
                  <span className="hidden max-w-56 truncate text-[11px] text-[var(--nova-text-faint)] md:block">{path}</span>
                </button>
                <Button className={`${iconBtnCls} hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]`} variant="outline" size="icon" onClick={() => removeRef(path)} aria-label={t('common.delete')}><Trash2 data-icon="inline-start" /></Button>
              </div>
            )
          })}
          {contents.map((content, index) => {
            const normalized = content.replace(/\s+/g, ' ').trim()
            return (
              <div key={`legacy-${index}`} className="flex min-w-0 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 py-1.5 text-xs">
                <span className="rounded border border-[var(--nova-border)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{t('settingPanel.style.legacyInline')}</span>
                <span className="min-w-0 flex-1 truncate text-[var(--nova-text-muted)]">{normalized.length > 80 ? `${normalized.slice(0, 80)}...` : normalized}</span>
                {onContentsChange && (
                  <Button className={`${iconBtnCls} hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]`} variant="outline" size="icon" onClick={() => onContentsChange(contents.filter((_, i) => i !== index))} aria-label={t('common.delete')}><Trash2 data-icon="inline-start" /></Button>
                )}
              </div>
            )
          })}
        </div>
      )}

      <Dialog open={uploadOpen} onOpenChange={(open) => { if (open) setUploadOpen(true); else void closeUploadDialog() }}>
        <DialogContent className={`${DIALOG_PANEL_BASE} w-[min(980px,calc(100vw-2rem))] max-w-[min(980px,calc(100vw-2rem))]`} onKeyDownCapture={(e) => { if (uploadDocument && isSaveShortcut(e)) { e.preventDefault(); e.stopPropagation(); void uploadAutosave.flush(true) } }}>
          <div className="border-b border-[var(--nova-border)] px-4 py-3">
            <DialogTitle className="text-sm font-semibold text-[var(--nova-text)]">{t('settingPanel.style.uploadDialogTitle')}</DialogTitle>
            <DialogDescription className="mt-1 text-xs text-[var(--nova-text-faint)]">{t('settingPanel.style.uploadDialogDesc')}</DialogDescription>
          </div>
          <div className="grid min-h-0 flex-1 gap-4 overflow-y-auto p-4 md:grid-cols-[minmax(0,1fr)_minmax(260px,320px)] md:overflow-hidden">
            <div className="flex flex-col md:min-h-0">
              <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                <Button className={actionBtnCls} variant="outline" size="sm" onClick={() => fileInputRef.current?.click()}><Upload data-icon="inline-start" />{t('settingPanel.style.selectFile')}</Button>
                <span className="text-[11px] text-[var(--nova-text-faint)]">{(uploadDraft?.content || '').length}/{STYLE_SOURCE_LIMIT}</span>
              </div>
              <div className="grid gap-3 md:grid-cols-[minmax(0,1fr)_180px]">
                <Field label={t('settingPanel.field.name')}><Input className={inputCls} value={uploadDraft?.name || ''} onChange={(e) => setUploadDraft((d) => (d ? { ...d, name: e.target.value } : d))} /></Field>
                <Field label={t('settingPanel.style.filename')}><Input className={inputCls} value={uploadDraft?.filename || ''} disabled={Boolean(uploadDocument)} onChange={(e) => setUploadDraft((d) => (d ? { ...d, filename: markdownFilename(e.target.value) } : d))} /></Field>
              </div>
              <Field className="mt-3" label={t('settingPanel.field.description')}><Input className={inputCls} value={uploadDraft?.description || ''} onChange={(e) => setUploadDraft((d) => (d ? { ...d, description: e.target.value } : d))} /></Field>
              <Textarea autoResize={false} className="nova-field mt-3 h-[min(34vh,280px)] min-h-[160px] resize-none overflow-y-auto text-sm leading-6 shadow-none [field-sizing:fixed] focus-visible:ring-0 md:h-[min(42vh,360px)] md:min-h-0" value={uploadDraft?.content || ''} onChange={(e) => { setUploadNotice(''); setUploadDraft((d) => (d ? { ...d, content: limitStyleSource(e.target.value) } : d)) }} placeholder={t('settingPanel.style.pastePlaceholder')} />
              <div className="mt-2 flex items-center justify-between gap-3 text-[11px] text-[var(--nova-text-faint)]">
                <span className={`min-w-0 truncate text-left ${uploadError ? 'text-[var(--nova-danger)]' : uploadNotice ? 'text-[var(--nova-accent-green)]' : ''}`}>{uploadError || uploadNotice}</span>
              </div>
            </div>
            <aside className="flex min-h-[220px] min-w-0 flex-col overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)]/75">
              <div className="flex h-10 shrink-0 items-center gap-2 border-b border-[var(--nova-border)] px-3 text-xs font-medium text-[var(--nova-text)]">
                {uploading === 'extract' ? <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-[var(--nova-accent)]" /> : <Sparkles className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
                <span className="truncate">{t('settingPanel.style.extractProgress.title')}</span>
              </div>
              <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
                {!extractMessages.length && uploading !== 'extract'
                  ? <div className="m-2 rounded-md border border-dashed border-[var(--nova-border)] px-3 py-4 text-xs leading-5 text-[var(--nova-text-faint)]">{t('settingPanel.style.extractProgress.empty')}</div>
                  : <MessageList projectId={projectId} messages={extractMessages} isStreaming={uploading === 'extract'} activityContent="" scrollResetKey="style-extraction-progress" bottomPaddingClassName="pb-4" messageStyle={{ fontSize: '12px', lineHeight: 1.55 }} collapseTraceGroups />}
              </div>
            </aside>
          </div>
          <DialogFooter className="!mx-0 !mb-0 rounded-none border-t border-[var(--nova-border)] bg-[var(--nova-surface)]/95 !px-4 !py-3">
            <Button className={actionBtnCls} variant="outline" size="sm" onClick={() => void closeUploadDialog()} disabled={uploading !== null}>{t(uploadDocument ? 'common.close' : 'common.cancel')}</Button>
            {uploadDocument ? (
              <AutosaveStatusIndicator status={uploadAutosave.status} error={uploadAutosave.error} onRetry={uploadAutosave.retry} />
            ) : (
              <Button className={actionBtnCls} variant="outline" size="sm" onClick={() => void saveUploadDraft()} disabled={!uploadDraft?.content.trim() || uploading !== null}>
                {uploading === 'direct' ? <Loader2 data-icon="inline-start" className="animate-spin" /> : <Upload data-icon="inline-start" />}{t('settingPanel.style.directSave')}
              </Button>
            )}
            <Button className="nova-nav-item gap-1.5 border border-[var(--nova-accent)]/45 bg-[var(--nova-active)] text-[var(--nova-text)] hover:border-[var(--nova-accent)] hover:bg-[var(--nova-hover)]" size="sm" onClick={() => void extractWithAgent()} disabled={!uploadDraft?.content.trim() || uploading !== null}>
              {uploading === 'extract' ? <Loader2 data-icon="inline-start" className="animate-spin" /> : <Sparkles data-icon="inline-start" />}{t('settingPanel.style.extractSave')}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={editOpen} onOpenChange={(open) => { if (open) setEditOpen(true); else void closeStyleEditor() }}>
        <DialogContent className={`${DIALOG_PANEL_BASE} w-[min(860px,calc(100vw-2rem))] max-w-[min(860px,calc(100vw-2rem))]`}>
          <div className="border-b border-[var(--nova-border)] px-4 py-3">
            <DialogTitle className="text-sm font-semibold text-[var(--nova-text)]">{t('settingPanel.style.editDialogTitle')}</DialogTitle>
            <DialogDescription className="mt-1 truncate text-xs text-[var(--nova-text-faint)]">{editDocument?.reference.display_path || editPath || t('settingPanel.style.editDialogDesc')}</DialogDescription>
          </div>
          <div className="flex min-h-0 flex-1 flex-col overflow-hidden p-4">
            {editLoading ? (
              <div className="flex min-h-[320px] items-center justify-center rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] text-xs text-[var(--nova-text-faint)]">
                <Loader2 className="mr-2 h-3.5 w-3.5 animate-spin" />{t('common.loading')}
              </div>
            ) : (
              <>
                <Textarea autoResize={false} className="nova-field h-[min(52vh,460px)] min-h-[320px] resize-none overflow-y-auto font-mono text-sm leading-6 shadow-none [field-sizing:fixed] focus-visible:ring-0" value={editContent} onChange={(e) => { setEditError(''); setEditContent(e.target.value) }} onKeyDown={(e) => { if (isSaveShortcut(e)) { e.preventDefault(); e.stopPropagation(); void editAutosave.flush(true) } }} placeholder={t('settingPanel.style.editPlaceholder')} />
                <div className="mt-2 flex min-h-5 items-center justify-between gap-3 text-[11px] text-[var(--nova-text-faint)]">
                  <span className={`min-w-0 truncate text-left ${editError ? 'text-[var(--nova-danger)]' : ''}`}>{editError}</span>
                  <span className="shrink-0">{editContent.length}</span>
                </div>
              </>
            )}
          </div>
          <DialogFooter className="!mx-0 !mb-0 rounded-none border-t border-[var(--nova-border)] bg-[var(--nova-surface)]/95 !px-4 !py-3">
            {!editLoading && editDocument && <AutosaveStatusIndicator status={editAutosave.status} error={editAutosave.error} onRetry={editAutosave.retry} />}
            <Button className={actionBtnCls} variant="outline" size="sm" onClick={() => void closeStyleEditor()}>{t('common.close')}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}

async function resolveConfigurationSession(projectId: string) {
  const project = (await getAgentChatProjects()).find((c) => c.id === projectId)
  if (!project) throw new Error(`Project Agent is unavailable: ${projectId}`)
  const stored = readAgentChatActiveSession(projectId, 'configuration')
  const session = project.sessions.find((c) => c.id === stored) || project.sessions.find((c) => c.active) || project.sessions[0]
  return session ? session.id : (await createAgentChatSession(projectId)).id
}

const limitStyleSource = (value: string) => Array.from(value).slice(0, STYLE_SOURCE_LIMIT).join('')
const filenameTitle = (filename: string) => filename.replace(/\.[^.]+$/, '').replace(/[-_]+/g, ' ').trim() || 'style-reference'

function markdownFilename(filename: string) {
  const base = filenameTitle(filename).replace(/[\\/:*?"<>|]+/g, '').replace(/\s+/g, '-').replace(/^\.+|\.+$/g, '').trim() || `style-${Date.now()}`
  return `${base.replace(/\.(md|markdown|txt)$/i, '')}.md`
}

function normalizeStyleUploadDraft(draft: StyleUploadDraft): StyleUploadDraft {
  const filename = markdownFilename(draft.filename || draft.name || `style-${Date.now()}.md`)
  return { name: draft.name.trim() || filenameTitle(filename), description: draft.description.trim(), filename, content: limitStyleSource(draft.content) }
}

function buildStyleExtractionInstruction(draft: StyleUploadDraft) {
  return `请把用户提供的源文件提炼为共享小说文风参考 Markdown，并写入目标文风参考文件。

要求：
1. 使用 Markdown，标题为「${draft.name}」。
2. 内容以从源文件中提炼出的典型参考段落为主，辅以少量风格总结、写法引导和硬性规则。
3. 不出现现实作者名、作品名或来源说明。
4. 不要直接保存原文，不要堆砌华丽辞藻，不要写成口号。
5. 参考结构可以包含「总体原则」「场景/心理/对白/感情/战斗/日常/出场/转折/结尾」等小节，但只保留源文件能支持的内容。
6. 必须调用 config_apply，参数为 operation="create"、resource="style_reference"，value 中写入 filename="${draft.filename}"、name="${draft.name}"、description="${draft.description}"，content 为最终提炼后的 Markdown。
7. 不要修改 narrative_style 或其他配置资源；本次只处理 style_reference。
8. 如果 config_apply 工具不可用，才输出以下 XML 标签包裹的 Markdown 作为回退，不要在标签外写解释：

<${STYLE_MARKDOWN_TAG}>
# ${draft.name}

...
</${STYLE_MARKDOWN_TAG}>

源文件内容如下：

\`\`\`text
${draft.content}
\`\`\``
}

function extractStyleMarkdownFromTools(toolArgsByKey: Record<string, { name: string; args: string }>) {
  for (const call of Object.values(toolArgsByKey)) {
    if (call.name !== 'config_apply' || !call.args.trim()) continue
    try {
      const input = JSON.parse(call.args) as { operation?: unknown; resource?: unknown; value?: { content?: unknown } }
      if (input?.operation === 'create' && input.resource === 'style_reference' && typeof input.value?.content === 'string' && input.value.content) return input.value.content
    } catch { /* ignore invalid tool args */ }
  }
  return ''
}

function normalizeExtractedStyleMarkdown(value: string, draft: StyleUploadDraft) {
  const envelope = value.match(new RegExp(`<${STYLE_MARKDOWN_TAG}>\\s*([\\s\\S]*?)\\s*</${STYLE_MARKDOWN_TAG}>`, 'i'))?.[1] || value
  let markdown = envelope.trim().match(/^```(?:markdown|md)?\s*\n([\s\S]*?)\n```$/i)?.[1]?.trim() || envelope.trim()
  if (!markdown) return ''
  if (!/^#\s+/m.test(markdown)) markdown = `# ${draft.name}\n\n${markdown}`
  return limitStyleSource(markdown)
}
