import { useCallback, useEffect, useMemo, useRef, useState, type ComponentProps } from 'react'
import { BookMarked, Bot, ChevronDown, Database, Folder, LayoutGrid, Sparkles, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { APIError, deleteProjectLoreItem, getProjectLoreItems, loreImageURL, readOptionalProjectFile, readProjectFile, saveProjectFile, updateProjectLoreItem, type LoreItem, type LoreItemInput } from '@/lib/api'
import { isSaveShortcut } from '@/lib/keyboard'
import { rebaseJSONValue, rebaseJSONWithRecovery, rebaseText, rebaseTextWithRecovery } from '@/lib/three-way-rebase'
import { isLoreItemsPath } from '@/lib/workspace-path'
import { useAutoSave } from '@/hooks/useAutoSave'
import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'
import { ConfigManagerChat } from '@/components/Chat/ConfigManagerChat'
import { ConfigManagerToggle } from '@/components/Chat/ConfigManagerToggle'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { LoadingState } from '@/components/common/LoadingState'
import type { DocumentReviewSnapshot } from '@/components/Editor/documentReviewAnchors'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { FeaturePageShell } from '@/components/layout/feature-page-shell'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { ResourceWorkspace, useResponsiveAgentOpen } from '@/components/layout/resource-workspace'
import { ResourceDirectory } from '@/components/resource-directory/ResourceDirectory'
import type { ResourceDirectoryBadge, ResourceDirectoryItem, ResourceDirectorySection } from '@/components/resource-directory/types'
import { applyResourceDirectoryOrder, useResourceDirectoryOrder } from '@/components/resource-directory/use-resource-directory-order'
import { isProjectChangeForProject, workspaceChangePaths, type WorkspaceChangeEvent } from '@/features/changes/types'
import type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'
import { LORE_UPDATED_EVENT, notifyLoreUpdated, type LoreUpdatedDetail } from '@/features/lore/events'
import { sectionItems, type KnowledgeSection } from '@/features/lore/knowledge-sections'
import { EMPTY_LORE_FILTERS, filterLoreItems, type LoreFilters } from '@/features/lore/lore-filters'
import { loreImageTaskInstruction } from '@/features/lore/lore-image-task'
import { LoreCreateEditor } from '@/features/lore/LoreCreateEditor'
import { LoreFiltersButton, LoreFilterSummary } from '@/features/lore/LoreFilters'
import { LoreIndexDocument, LORE_INDEX_ID } from '@/features/lore/LoreIndexDocument'
import { LoreLibrary, LORE_OVERVIEW_ID } from '@/features/lore/LoreLibrary'
import { loreImportanceLabel, loreLoadModeLabel, loreTypeLabel } from '@/features/lore/options'
import { hasLoreProtagonistTag } from '@/features/lore/tags'
import { useLoreCategories } from '@/features/lore/use-lore-categories'
import { loreAutosaveDraft, loreAutosavePayload, loreResourceSignature, type LoreAutosaveDraft } from '@/features/lore/use-lore-workspace'
import { ResourceExchangeActions } from '@/features/market/ResourceExchangeActions'
import { INTERACTIVE_OPENING_PRESET_ENTRY_ID, INTERACTIVE_OPENING_PRESET_PATH, INTERACTIVE_OPENING_PRESET_UPDATED_EVENT, LEGACY_INTERACTIVE_OPENING_PRESET_PATH, parseBookOpeningPresets, serializeBookOpeningPresets, type BookOpeningPreset } from '../opening'
import type { GamePlanningTemplate, ImagePreset, Teller } from '../types'
import { LoreClassificationDialog } from './LoreClassificationDialog'
import { presetIconActionClassName as iconActionClassName } from './preset-config/PresetEditorChrome'
import { LoreEditor } from './setting-panel/LoreEditor'
import { OpeningPresetEditor } from './setting-panel/OpeningPresetEditor'
import { EMPTY_IMAGE_PRESETS, EMPTY_STORY_DIRECTORS, EMPTY_TELLERS } from './setting-panel/presetResources'
import { PresetSettingsPanel } from './setting-panel/PresetSettingsPanel'

const CREATOR_PATH = 'CREATOR.md'
const CREATOR_ENTRY_ID = '__creator__'
const UTF8_ENCODER = new TextEncoder()
const SPECIAL_ENTRY_IDS = new Set([LORE_OVERVIEW_ID, LORE_INDEX_ID, CREATOR_ENTRY_ID, INTERACTIVE_OPENING_PRESET_ENTRY_ID])
const identityText = (v: string) => v
const EMPTY_OPENING_PRESETS: BookOpeningPreset[] = []

export type SettingPanelMode = 'lore' | 'creator' | 'teller'

interface SettingPanelProps {
  mode?: SettingPanelMode
  projectId: string
  tellers?: Teller[]
  storyDirectors?: GamePlanningTemplate[]
  imagePresets?: ImagePreset[]
  onTellersChange?: (tellers: Teller[]) => void
  onStoryDirectorsChange?: (directors: GamePlanningTemplate[]) => void
  onImagePresetsChange?: (presets: ImagePreset[]) => void
  documentReview?: DocumentReviewController
  documentReviewNavigationIntent?: DocumentReviewNavigationIntent | null
  refreshSignal?: number
  embedded?: boolean
  onFlushHandlerChange?: (handler: (() => Promise<boolean>) | null) => void
  toolNavigationIntent?: ToolNavigationIntent | null
}

export function SettingPanel({
  mode = 'lore', projectId, tellers = EMPTY_TELLERS, storyDirectors = EMPTY_STORY_DIRECTORS, imagePresets = EMPTY_IMAGE_PRESETS,
  onTellersChange, onStoryDirectorsChange, onImagePresetsChange, documentReview, documentReviewNavigationIntent,
  refreshSignal = 0, embedded = false, onFlushHandlerChange, toolNavigationIntent,
}: SettingPanelProps) {
  if (mode === 'teller') {
    return (
      <PresetSettingsPanel
        projectId={projectId} tellers={tellers} storyDirectors={storyDirectors} imagePresets={imagePresets}
        onTellersChange={onTellersChange} onStoryDirectorsChange={onStoryDirectorsChange} onImagePresetsChange={onImagePresetsChange}
        embedded={embedded} toolNavigationIntent={toolNavigationIntent}
      />
    )
  }
  return (
    <LoreSettingPanel
      mode={mode} projectId={projectId} documentReview={documentReview} documentReviewNavigationIntent={documentReviewNavigationIntent}
      refreshSignal={refreshSignal} embedded={embedded} onFlushHandlerChange={onFlushHandlerChange} toolNavigationIntent={toolNavigationIntent}
    />
  )
}

type ProjectFileDraft = { id: string; content: string; project_id: string; updated_at?: string }
const projectFileSig = (f: Partial<ProjectFileDraft>) => JSON.stringify({ content: f.content || '', project_id: f.project_id || '' })

function useRebasedProjectFile<T>({ projectId, path, legacyPath, active, emptyValue, parse, serialize, logScope, onSaved, onReconciled }: {
  projectId: string; path: string; legacyPath?: string; active: boolean; emptyValue: T
  parse: (content: string) => T; serialize: (value: T) => string; logScope: string
  onSaved?: () => void; onReconciled?: (value: T) => void
}) {
  const { t } = useTranslation()
  const [value, setValue] = useState<T>(emptyValue)
  const [revision, setRevision] = useState('')
  const [loadedProjectId, setLoadedProjectId] = useState('')
  const valueRef = useRef(value)
  valueRef.current = value
  const baselineRef = useRef({ content: serialize(emptyValue), revision: '' })
  const callbacksRef = useRef({ onSaved, onReconciled })
  callbacksRef.current = { onSaved, onReconciled }

  const serialized = serialize(value)
  const autosave = useAutoSave<ProjectFileDraft>({
    draft: projectId && loadedProjectId === projectId && revision ? { id: path, content: serialized, project_id: projectId, updated_at: revision } : null,
    active, scopeKey: projectId, baselineFromSaved: (s) => s, signature: projectFileSig,
    save: async (_id, file, baseRev) => {
      const saved = await saveProjectFile(file.project_id, path, file.content, baseRev || '')
      return { ...file, project_id: saved.project_id, updated_at: saved.revision || '' }
    },
    rebase: {
      kind: 'text', resource: 'project_file', scope: (s) => s.project_id,
      loadLatest: async (s) => {
        const latest = await readProjectFile(s.project_id, path)
        return { value: { ...s, content: latest.content || '', project_id: latest.project_id, updated_at: latest.revision || '' }, revision: latest.revision || '' }
      },
    },
    onSaved: (saved, _mode, submitted) => {
      if (saved.project_id !== projectId) return
      baselineRef.current = { content: saved.content, revision: saved.updated_at || '' }
      setValue((cur) => (serialize(cur) === submitted.content ? parse(saved.content) : cur))
      setRevision(saved.updated_at || '')
      callbacksRef.current.onSaved?.()
    },
    onAutoSaveError: (error) => {
      console.error(`${logScope} failed to autosave ${path}`, error)
      toast.error((error as Error).message || t('editor.saveFailed'))
    },
  })

  const { resetBaseline } = autosave
  const reconcile = useCallback(async (file: Awaited<ReturnType<typeof readProjectFile>>) => {
    if (file.project_id !== projectId) return
    const nextContent = serialize(parse(file.content || ''))
    const captured = serialize(valueRef.current)
    let rebased = await rebaseTextWithRecovery({
      resource: 'project_file', scope: file.project_id, id: path,
      baseline: { revision: baselineRef.current.revision, value: baselineRef.current.content },
      local: { revision: baselineRef.current.revision, value: captured },
      external: { revision: file.revision, value: nextContent },
    })
    const latest = serialize(valueRef.current)
    if (latest !== captured) rebased = rebaseText(captured, latest, rebased)
    const rebasedVal = parse(rebased)
    resetBaseline({ id: path, content: nextContent, project_id: file.project_id, updated_at: file.revision || '' })
    baselineRef.current = { content: nextContent, revision: file.revision || '' }
    setValue(rebasedVal); setRevision(file.revision || ''); setLoadedProjectId(file.project_id)
    callbacksRef.current.onReconciled?.(rebasedVal)
  }, [parse, path, projectId, resetBaseline, serialize])

  useEffect(() => {
    if (!active) return
    let cancelled = false
    valueRef.current = emptyValue
    baselineRef.current = { content: serialize(emptyValue), revision: '' }
    setValue(emptyValue); setRevision(''); setLoadedProjectId('')
    if (!projectId) return () => { cancelled = true }

    const applyMissing = (nextVal: T, ownerId: string) => {
      const content = serialize(nextVal)
      resetBaseline({ id: path, content, project_id: ownerId, updated_at: 'missing' })
      baselineRef.current = { content, revision: 'missing' }
      setValue(nextVal); setRevision('missing'); setLoadedProjectId(ownerId)
      callbacksRef.current.onReconciled?.(nextVal)
    }

    void (async () => {
      try {
        if (legacyPath) {
          const data = await readOptionalProjectFile(projectId, path)
          if (cancelled) return
          if (data) { await reconcile(data); return }
          const legacy = await readOptionalProjectFile(projectId, legacyPath)
          if (!cancelled) applyMissing(legacy ? parse(legacy.content || '') : emptyValue, legacy?.project_id || projectId)
        } else {
          const data = await readProjectFile(projectId, path)
          if (!cancelled) await reconcile(data)
        }
      } catch (error) {
        if (cancelled) return
        if (!legacyPath && error instanceof APIError && error.status === 404) applyMissing(emptyValue, projectId)
        else { setValue(emptyValue); setRevision(''); setLoadedProjectId('') }
      }
    })()
    return () => { cancelled = true }
  }, [active, emptyValue, legacyPath, parse, path, projectId, reconcile, resetBaseline, serialize])

  useEffect(() => {
    if (!active) return
    const onWorkspaceChange = (event: Event) => {
      const detail = (event as CustomEvent<WorkspaceChangeEvent>).detail
      if (isProjectChangeForProject(detail, projectId) && (!detail?.paths || detail.paths.includes(path))) {
        void readProjectFile(projectId, path).then(reconcile).catch((error) => console.warn(`${logScope} failed to reload external ${path} update`, error))
      }
    }
    window.addEventListener('nova:workspace-change', onWorkspaceChange)
    return () => window.removeEventListener('nova:workspace-change', onWorkspaceChange)
  }, [active, logScope, path, projectId, reconcile])

  return { value, setValue, autosave }
}

function LoreSettingPanel({
  mode: activeMode, projectId, documentReview, documentReviewNavigationIntent, refreshSignal, embedded, onFlushHandlerChange, toolNavigationIntent,
}: {
  mode: Exclude<SettingPanelMode, 'teller'>; projectId: string; documentReview?: DocumentReviewController
  documentReviewNavigationIntent?: DocumentReviewNavigationIntent | null; refreshSignal: number; embedded: boolean
  onFlushHandlerChange?: (handler: (() => Promise<boolean>) | null) => void; toolNavigationIntent?: ToolNavigationIntent | null
}) {
  const { t } = useTranslation()
  const { sections: categorySections } = useLoreCategories(projectId, refreshSignal)
  const directoryOrder = useResourceDirectoryOrder(`nova.lore-directory-order:${projectId}`)
  const [items, setItems] = useState<LoreItem[]>([])
  const [loading, setLoading] = useState(Boolean(projectId))
  const [loadError, setLoadError] = useState<string | null>(null)
  const [activeId, setActiveId] = useState(LORE_OVERVIEW_ID)
  const indexFlush = useRef<(() => Promise<boolean>) | null>(null)
  const [indexHeaderActionsTarget, setIndexHeaderActionsTarget] = useState<HTMLDivElement | null>(null)
  const handleIndexFlush = useCallback((handler: (() => Promise<boolean>) | null) => { indexFlush.current = handler }, [])
  const [creating, setCreating] = useState<KnowledgeSection | null>(null)
  const [createdId, setCreatedId] = useState('')
  const [draft, setDraft] = useState<LoreItem | null>(null)
  const [tagDraft, setTagDraft] = useState('')
  const [query, setQuery] = useState('')
  const [filters, setFilters] = useState<LoreFilters>(EMPTY_LORE_FILTERS)
  const filteredItems = useMemo(() => filterLoreItems(items, filters, query, projectId), [items, filters, query, projectId])
  const [activeOpeningPresetId, setActiveOpeningPresetId] = useState('')
  const [loreClassificationOpen, setLoreClassificationOpen] = useState(false)
  const [pendingLoreImageTask, setPendingLoreImageTask] = useState<{ key: string; instruction: string } | null>(null)
  const [agentOpen, setAgentOpen] = useResponsiveAgentOpen()
  const [deleteLoreTarget, setDeleteLoreTarget] = useState<LoreItem | null>(null)
  const [saving, setSaving] = useState(false)
  const loreDraftRef = useRef<LoreItem | null>(null)
  const loreTagDraftRef = useRef('')
  const loreBaselineRef = useRef<LoreAutosaveDraft | null>(null)
  const loreRebaseSeqRef = useRef(0)
  const refreshSignalRef = useRef(refreshSignal)

  const isCreatorActive = activeMode === 'creator' || (activeMode === 'lore' && activeId === CREATOR_ENTRY_ID)
  const isOpeningPresetActive = activeMode === 'lore' && activeId === INTERACTIVE_OPENING_PRESET_ENTRY_ID
  const isIndex = !creating && activeMode === 'lore' && activeId === LORE_INDEX_ID
  const isOverview = !creating && activeMode === 'lore' && activeId === LORE_OVERVIEW_ID

  const documentReviewLoreID = useMemo(() => {
    if (!documentReview || !documentReviewNavigationIntent) return ''
    const target = documentReview.comments.find((c) => c.id === documentReviewNavigationIntent.commentID)?.target
    return target?.kind === 'lore_item' ? target.id : ''
  }, [documentReview, documentReviewNavigationIntent])

  const selectedLoreBaseline = useMemo<LoreAutosaveDraft | null>(() => {
    const item = items.find((e) => e.id === activeId)
    return item ? loreAutosaveDraft(item) : null
  }, [activeId, items])

  const residentLoreBytes = useMemo(() => {
    const persisted = items
      .filter((i) => i.id !== draft?.id && i.enabled !== false && i.load_mode === 'resident')
      .reduce((sum, i) => sum + UTF8_ENCODER.encode((i.content || '').trim()).length, 0)
    return draft?.enabled === false || draft?.load_mode !== 'resident' ? persisted : persisted + UTF8_ENCODER.encode((draft.content || '').trim()).length
  }, [draft, items])

  const loreAutosaveDraftValue = useMemo<LoreAutosaveDraft | null>(() => (draft ? { ...draft, tag_draft: tagDraft } : null), [draft, tagDraft])
  const loreAutosave = useAutoSave<LoreAutosaveDraft, LoreItemInput, LoreItem>({
    draft: loreAutosaveDraftValue, baseline: selectedLoreBaseline,
    active: activeMode === 'lore' && Boolean(draft) && !SPECIAL_ENTRY_IDS.has(activeId),
    scopeKey: projectId, makePayload: loreAutosavePayload, baselineFromSaved: loreAutosaveDraft, signature: loreResourceSignature,
    save: (id, payload, baseRevision) => updateProjectLoreItem(projectId, id, payload, baseRevision),
    rebase: {
      kind: 'json', resource: 'lore_item', scope: projectId,
      loadLatest: async (submitted) => {
        const latest = (await getProjectLoreItems(projectId)).find((i) => i.id === submitted.id)
        if (!latest) throw new Error(`Lore item ${submitted.id} no longer exists`)
        return { value: loreAutosaveDraft(latest), revision: latest.updated_at }
      },
    },
    onSaved: (item, _mode, submitted) => {
      setItems((cur) => cur.map((e) => (e.id === item.id ? item : e)))
      const curDraft = loreDraftRef.current
      const savedBaseline = loreAutosaveDraft(item)
      const curAutosave = curDraft?.id === item.id ? { ...curDraft, tags: [...(curDraft.tags || [])], tag_draft: loreTagDraftRef.current } : submitted
      const { tag_draft: nextTagDraft, ...nextDraft } = rebaseJSONValue(submitted, curAutosave, savedBaseline)
      setDraft(nextDraft); setTagDraft(nextTagDraft); loreBaselineRef.current = savedBaseline
    },
    onAutoSaveError: (error) => {
      console.warn('[lore-editor] failed to autosave lore item', error)
      toast.error(error instanceof Error ? error.message : t('editor.saveFailed'))
    },
  })

  const notifyOpeningPresetUpdated = () => {
    if (typeof window !== 'undefined') window.dispatchEvent(new CustomEvent(INTERACTIVE_OPENING_PRESET_UPDATED_EVENT))
  }

  const creatorFile = useRebasedProjectFile<string>({
    projectId, path: CREATOR_PATH, active: isCreatorActive, emptyValue: '',
    parse: identityText, serialize: identityText, logScope: '[creator-editor]',
  })
  const openingFile = useRebasedProjectFile<BookOpeningPreset[]>({
    projectId, path: INTERACTIVE_OPENING_PRESET_PATH, legacyPath: LEGACY_INTERACTIVE_OPENING_PRESET_PATH,
    active: isOpeningPresetActive, emptyValue: EMPTY_OPENING_PRESETS,
    parse: parseBookOpeningPresets, serialize: serializeBookOpeningPresets, logScope: '[opening-preset-editor]',
    onSaved: notifyOpeningPresetUpdated,
    onReconciled: (next) => setActiveOpeningPresetId((cur) => (cur && next.some((p) => p.id === cur) ? cur : next[0]?.id || '')),
  })

  const preserveActive = (data: LoreItem[]) => (cur: string) =>
    SPECIAL_ENTRY_IDS.has(cur) || (cur && data.some((i) => i.id === cur)) ? cur : LORE_OVERVIEW_ID

  const loadLoreItems = useCallback(async () => {
    if (!projectId) { setItems([]); setActiveId(''); setLoadError(null); setLoading(false); return }
    setLoading(true); setLoadError(null)
    try {
      const data = await getProjectLoreItems(projectId)
      setItems(data); setActiveId(preserveActive(data))
    } catch (error) {
      setItems([]); setActiveId(''); setLoadError(error instanceof Error ? error.message : String(error))
    } finally {
      setLoading(false)
    }
  }, [projectId])

  const refreshItems = useCallback(async () => {
    const data = await getProjectLoreItems(projectId)
    setItems(data); setActiveId(preserveActive(data))
  }, [projectId])

  useEffect(() => {
    setItems([]); setActiveId(LORE_OVERVIEW_ID); setCreating(null); setCreatedId('')
    setDraft(null); setTagDraft(''); loreBaselineRef.current = null; setQuery(''); setFilters(EMPTY_LORE_FILTERS)
    void loadLoreItems()
  }, [loadLoreItems])

  useEffect(() => {
    const seq = ++loreRebaseSeqRef.current
    const item = items.find((e) => e.id === activeId) || null
    const nextBaseline = item ? loreAutosaveDraft(item) : null
    const curDraft = loreDraftRef.current
    const prevBaseline = loreBaselineRef.current
    const toDraft = (d: LoreItem, tag: string): LoreAutosaveDraft => ({ ...d, tags: [...(d.tags || [])], tag_draft: tag })
    const curAutosave = curDraft && item && curDraft.id === item.id ? toDraft(curDraft, loreTagDraftRef.current) : null

    void (async () => {
      if (curDraft && prevBaseline?.id === curDraft.id && !items.some((e) => e.id === curDraft.id)) {
        await rebaseJSONWithRecovery<LoreAutosaveDraft | null>({
          resource: 'lore_item', scope: projectId, id: curDraft.id,
          baseline: { revision: prevBaseline.updated_at, value: prevBaseline },
          local: { revision: prevBaseline.updated_at, value: toDraft(curDraft, loreTagDraftRef.current) },
          external: { revision: 'deleted', value: null },
        })
      }
      let fromDraft = curDraft, fromTag = loreTagDraftRef.current, fromAutosave = curAutosave
      let rebased = nextBaseline
        ? prevBaseline?.id === nextBaseline.id && curAutosave
          ? await rebaseJSONWithRecovery({
              resource: 'lore_item', scope: projectId, id: nextBaseline.id,
              baseline: { revision: prevBaseline.updated_at, value: prevBaseline },
              local: { revision: prevBaseline.updated_at, value: curAutosave },
              external: { revision: nextBaseline.updated_at, value: nextBaseline },
            })
          : nextBaseline
        : null
      while (seq === loreRebaseSeqRef.current && rebased && fromAutosave?.id === rebased.id) {
        const latestDraft = loreDraftRef.current, latestTag = loreTagDraftRef.current
        if (!latestDraft || latestDraft.id !== rebased.id || (Object.is(latestDraft, fromDraft) && latestTag === fromTag)) break
        const latestAutosave = toDraft(latestDraft, latestTag)
        rebased = await rebaseJSONWithRecovery({
          resource: 'lore_item', scope: projectId, id: rebased.id,
          baseline: { revision: fromAutosave.updated_at, value: fromAutosave },
          local: { revision: fromAutosave.updated_at, value: latestAutosave },
          external: { revision: nextBaseline?.updated_at, value: rebased },
        })
        fromDraft = latestDraft; fromTag = latestTag; fromAutosave = latestAutosave
      }
      if (seq !== loreRebaseSeqRef.current) return
      if (rebased) { const { tag_draft: nextTag, ...nextDraft } = rebased; setDraft(nextDraft); setTagDraft(nextTag) }
      else { setDraft(null); setTagDraft('') }
      loreBaselineRef.current = nextBaseline
    })().catch((error) => console.error('[lore-editor] failed to reconcile external lore update', error))

    return () => { if (loreRebaseSeqRef.current === seq) loreRebaseSeqRef.current += 1 }
  }, [activeId, items, projectId])

  useEffect(() => { loreDraftRef.current = draft; loreTagDraftRef.current = tagDraft }, [draft, tagDraft])

  useEffect(() => {
    const onLoreUpdated = (e: Event) => { if ((e as CustomEvent<LoreUpdatedDetail>).detail?.projectId === projectId) void refreshItems() }
    const onWorkspaceChange = (e: Event) => {
      const detail = (e as CustomEvent<WorkspaceChangeEvent>).detail
      if (isProjectChangeForProject(detail, projectId) && (detail.resync || workspaceChangePaths(detail).some(isLoreItemsPath))) {
        void refreshItems().catch((error) => console.warn('[lore-index] failed to refresh externally changed items', { projectId, error }))
      }
    }
    window.addEventListener(LORE_UPDATED_EVENT, onLoreUpdated)
    window.addEventListener('nova:workspace-change', onWorkspaceChange)
    return () => { window.removeEventListener(LORE_UPDATED_EVENT, onLoreUpdated); window.removeEventListener('nova:workspace-change', onWorkspaceChange) }
  }, [projectId, refreshItems])

  useEffect(() => {
    if (refreshSignalRef.current === refreshSignal) return
    refreshSignalRef.current = refreshSignal
    void refreshItems()
  }, [refreshItems, refreshSignal])

  const flushLoreAutosave = useCallback(async (force = false) =>
    loreAutosave.flushPending() ?? (force || loreAutosave.status === 'error' ? loreAutosave.saveNow(force ? 'manual' : 'auto') : null),
  [loreAutosave.flushPending, loreAutosave.saveNow, loreAutosave.status])

  const flushCurrent = useCallback(async (saveMode: 'manual' | 'auto') => {
    if (activeId === LORE_INDEX_ID) return await (indexFlush.current?.() ?? Promise.resolve(true))
    if (isCreatorActive) { await (creatorFile.autosave.flushPending() ?? creatorFile.autosave.saveNow(saveMode)); return true }
    if (isOpeningPresetActive) { await (openingFile.autosave.flushPending() ?? openingFile.autosave.saveNow(saveMode)); return true }
    const item = await flushLoreAutosave()
    if (item && saveMode === 'manual') notifyLoreUpdated({ projectId, ids: [item.id] })
    return true
  }, [activeId, creatorFile.autosave.flushPending, creatorFile.autosave.saveNow, flushLoreAutosave, isCreatorActive, isOpeningPresetActive, openingFile.autosave.flushPending, openingFile.autosave.saveNow, projectId])

  const flushActiveAutosave = useCallback(async () => {
    try { return await flushCurrent('manual') }
    catch (err) { toast.error((err as Error).message || t('editor.saveFailed')); return false }
  }, [flushCurrent, t])

  const prepareLoreReviewSnapshot = useCallback(async (): Promise<DocumentReviewSnapshot> => {
    const itemID = loreDraftRef.current?.id
    if (!itemID || !(await flushActiveAutosave())) throw new Error('The lore draft could not be saved')
    const canonical = (await getProjectLoreItems(projectId)).find((i) => i.id === itemID)
    if (!canonical?.updated_at) throw new Error('The canonical lore snapshot is unavailable')
    setItems((cur) => cur.map((i) => (i.id === canonical.id ? canonical : i)))
    return { content: canonical.content || '', revision: canonical.updated_at }
  }, [flushActiveAutosave, projectId])

  const handleCreateLore = useCallback(async (section: KnowledgeSection = categorySections[0]) => {
    if (!(await flushActiveAutosave())) return
    setCreating(section); setCreatedId(''); setActiveId(''); closeMobilePanes()
  }, [categorySections, flushActiveAutosave])

  const handleLibraryItemChanged = useCallback((saved: LoreItem) => setItems((cur) => cur.map((i) => (i.id === saved.id ? saved : i))), [])
  const organizeLoreTypes = useCallback(() => setLoreClassificationOpen(true), [])
  const generateLibraryImages = useCallback<ComponentProps<typeof LoreLibrary>['onGenerate']>(async (ids, request, batchMode) => {
    if (!(await flushActiveAutosave())) return false
    setPendingLoreImageTask({ key: `lore-images-${Date.now()}`, instruction: loreImageTaskInstruction(ids, request, batchMode) })
    setAgentOpen(true)
    return true
  }, [flushActiveAutosave, setAgentOpen])

  useEffect(() => {
    onFlushHandlerChange?.(flushActiveAutosave)
    return () => onFlushHandlerChange?.(null)
  }, [flushActiveAutosave, onFlushHandlerChange])

  const handleSelectLore = useCallback(async (id: string) => {
    setCreating(null); setCreatedId('')
    if (id === activeId) { closeMobilePanes(); return }
    try {
      if (!(await flushCurrent('auto'))) return
      setActiveId(id); closeMobilePanes()
    } catch (error) {
      console.error('[lore-editor] failed to flush autosave before switching resources', error)
      toast.error((error as Error).message || t('editor.saveFailed'))
    }
  }, [activeId, flushCurrent, t])

  const handledReviewNav = useRef('')
  const handledToolNav = useRef('')
  useEffect(() => {
    const key = `${projectId}:${documentReviewNavigationIntent?.nonce}`
    if (handledReviewNav.current === key || !documentReviewLoreID || !items.some((i) => i.id === documentReviewLoreID)) return
    handledReviewNav.current = key
    void handleSelectLore(documentReviewLoreID)
  }, [documentReviewLoreID, documentReviewNavigationIntent?.nonce, handleSelectLore, items, projectId])

  useEffect(() => {
    const key = `${projectId}:${toolNavigationIntent?.nonce}`
    const target = toolNavigationIntent?.target
    if (handledToolNav.current === key || target?.kind !== 'lore_item') return
    const targetID = target.id || items.find((i) => i.name === target.name)?.id || ''
    if (!targetID || !items.some((i) => i.id === targetID)) return
    handledToolNav.current = key
    void handleSelectLore(targetID)
  }, [handleSelectLore, items, projectId, toolNavigationIntent])

  const activeAutosave = isCreatorActive ? creatorFile.autosave : isOpeningPresetActive ? openingFile.autosave : loreAutosave
  const editorHeaderIcon = isOverview ? LayoutGrid : isCreatorActive ? BookMarked : isOpeningPresetActive ? Sparkles : Database
  const editorHeaderTitle = isIndex ? t('lore.index.title') : creating ? t('lore.library.create') : isOverview ? t('lore.library.title')
    : isCreatorActive ? CREATOR_PATH : isOpeningPresetActive ? t('settingPanel.openingPreset.title') : draft?.name || t('settingPanel.mode.lore')
  const categoryName = categorySections.find((s) => s.id === draft?.type)?.name
  const editorHeaderSubtitle = isIndex ? undefined : creating ? (creating.name || t(creating.labelKey)) : isOverview ? t('lore.library.subtitle')
    : isCreatorActive ? t('settingPanel.editor.creatorSubtitle') : isOpeningPresetActive ? t('settingPanel.openingPreset.subtitle')
    : draft ? `${draft.enabled === false ? t('settingPanel.disabled') : t('settingPanel.enabled')} · ${categoryName || loreTypeLabel(draft.type, t)} · ${loreImportanceLabel(draft.importance, t)} · ${loreLoadModeLabel(draft.load_mode, t)} · ${(draft.tags || []).join('，') || t('settingPanel.editor.noTags')}`
    : t('settingPanel.editor.loreSubtitle')

  const loreDirectorySections = useMemo(() => applyResourceDirectoryOrder(
    categorySections.filter((s) => filters.category === 'all' || s.id === filters.category).map((section): ResourceDirectorySection => ({
      id: section.id, label: section.name || t(section.labelKey), icon: section.icon, reorderable: true,
      items: sectionItems(filteredItems, section).map((item) => loreItemToDirectoryItem(item, projectId, t)),
      onCreate: () => void handleCreateLore(section), createLabel: `${t('chat.new')}${section.name || t(section.labelKey)}`,
    })),
    directoryOrder.order,
  ), [categorySections, directoryOrder.order, filteredItems, filters.category, handleCreateLore, projectId, t])

  const workspaceTitle = activeMode === 'creator' ? t('settingPanel.mode.creator') : t('settingPanel.mode.lore')
  const ModeGlyph = activeMode === 'creator' ? BookMarked : Database

  const creatorEditorView = (
    <div className="min-h-0 flex-1 overflow-y-auto p-4">
      <Textarea
        autoResize={false}
        className="nova-field h-full min-h-[520px] resize-none font-mono text-sm leading-7 shadow-none focus-visible:ring-0"
        value={creatorFile.value} onChange={(e) => creatorFile.setValue(e.target.value)}
        placeholder={t('settingPanel.placeholder.creator')}
        onKeyDown={(e) => { if (isSaveShortcut(e)) { e.preventDefault(); e.stopPropagation(); void flushActiveAutosave() } }}
      />
    </div>
  )

  return (
    <section className="h-full min-h-0 bg-[var(--nova-surface-2)] text-[var(--nova-text)]">
      <ResourceWorkspace
        title={workspaceTitle} embedded={embedded}
        secondaryView={{ label: t('workbench.mobile.agent'), available: true, open: agentOpen, onOpenChange: setAgentOpen }}
        left={{
          id: 'setting-directory', title: workspaceTitle, side: 'left',
          icon: <ModeGlyph className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />,
          desktopClassName: 'min-h-0 border-r border-[var(--nova-border)]',
          mobileClassName: embedded ? 'w-[min(86vw,320px)]' : 'w-[min(90vw,360px)]',
          content: (
            <div className="nova-sidebar flex h-full min-h-0 flex-col bg-[var(--nova-surface-2)]">
              {activeMode === 'lore' ? (
                loading ? <LoadingState label={t('common.loading')} variant="panel" className="h-full min-h-0" />
                  : loadError ? (
                    <div className="flex flex-col gap-2 p-3">
                      <InlineErrorNotice message={loadError} />
                      <Button variant="outline" size="sm" onClick={() => void loadLoreItems()}>{t('common.retry')}</Button>
                    </div>
                  ) : (
                    <ResourceDirectory
                      sections={loreDirectorySections} showExpandCollapseAll activeId={activeId || null} onSelect={handleSelectLore}
                      onReorderItems={(sectionId, orderedIds) => directoryOrder.reorderItems(sectionId, orderedIds, items.filter((i) => i.type === sectionId).map((i) => i.id))}
                      saving={saving} searchPlaceholder={t('settingPanel.searchLore')} query={query} onQueryChange={setQuery} filterItem={() => true}
                      pinnedEntries={[
                        { id: LORE_OVERVIEW_ID, label: t('lore.library.title'), icon: LayoutGrid },
                        { id: LORE_INDEX_ID, label: t('lore.index.title'), icon: BookMarked },
                        { id: CREATOR_ENTRY_ID, label: CREATOR_PATH, icon: BookMarked },
                        { id: INTERACTIVE_OPENING_PRESET_ENTRY_ID, label: t('settingPanel.openingPreset.title'), icon: Sparkles },
                      ]}
                      headerActions={<LoreFiltersButton projectId={projectId} presentation="icon" items={items} filters={filters} onChange={setFilters} />}
                      searchDetails={<LoreFilterSummary projectId={projectId} filters={filters} onChange={setFilters} query={query} onQueryChange={setQuery} matched={filteredItems.length} total={items.length} />}
                    />
                  )
              ) : (
                <div className="p-2">
                  <div className="flex h-8 items-center gap-2 rounded px-2 text-xs text-[var(--nova-text-muted)]">
                    <ChevronDown className="h-3.5 w-3.5 text-[var(--nova-text-faint)]" />
                    <Folder className="h-3.5 w-3.5 text-[var(--nova-text-faint)]" />
                    <span className="font-medium">{t('settingPanel.rootDirectory')}</span>
                  </div>
                  <div className="ml-5 border-l border-[var(--nova-border)] pl-2">
                    <div className="flex h-8 items-center gap-2 rounded-[var(--nova-radius)] bg-[var(--nova-active)] px-2 text-xs text-[var(--nova-text)]">
                      <BookMarked className="h-3.5 w-3.5 text-[var(--nova-text-muted)]" />
                      <span className="truncate">{CREATOR_PATH}</span>
                    </div>
                  </div>
                </div>
              )}
            </div>
          ),
        }}
        right={agentOpen ? {
          id: 'lore-config-manager', title: t('settingPanel.loreAgent.title'), side: 'right', icon: <Bot className="h-4 w-4" />,
          desktopClassName: 'min-h-0 border-l border-[var(--nova-border)]', mobileClassName: 'w-[min(92vw,420px)]',
          content: (
            <ConfigManagerChat
              projectId={projectId} origin="lore" resourceId={isIndex ? 'index' : isOverview ? 'lore' : activeId || 'lore'}
              context={{ ...(isIndex ? { resource: 'lore_index' } : {}), active_lore_id: draft?.id || '', active_lore_name: draft?.name || '', item_count: String(items.length) }}
              initialInstruction={pendingLoreImageTask?.instruction} initialInstructionKey={pendingLoreImageTask?.key}
              onInitialInstructionAccepted={() => setPendingLoreImageTask(null)}
              onMutated={() => { void refreshItems(); notifyLoreUpdated({ projectId }) }}
            />
          ),
        } : undefined}
        className="h-full" mainClassName="min-h-0 min-w-0"
        leftResize={{ layoutKey: embedded ? 'nova-embedded-setting-directory-layout' : 'nova-setting-directory-layout', label: t('layout.resize.sidebar'), defaultSize: embedded ? '224px' : '320px', minSize: embedded ? '180px' : '220px', maxSize: '42%' }}
        rightResize={{ layoutKey: embedded ? 'nova-embedded-lore-config-manager-layout' : 'nova-lore-config-manager-layout', label: t('layout.resize.right'), defaultSize: '420px', minSize: '300px', maxSize: '65%', mainMinSize: '240px' }}
      >
        {() => (
          <main className="flex h-full min-h-0 min-w-0 flex-1 flex-col bg-[var(--nova-surface-2)]">
            <FeaturePageShell
              icon={editorHeaderIcon} title={editorHeaderTitle} subtitle={editorHeaderSubtitle} onSaveShortcut={flushActiveAutosave}
              className="bg-[var(--nova-surface-2)] text-[var(--nova-text)]" topbarClassName="min-h-12"
              actions={(
                <>
                  {activeMode === 'lore' && !isOverview && <Button size="icon-sm" variant="ghost" aria-label={t('lore.library.back')} onClick={() => void handleSelectLore(LORE_OVERVIEW_ID)}><LayoutGrid /></Button>}
                  <ResourceExchangeActions
                    projectID={projectId}
                    resources={isOpeningPresetActive && activeOpeningPresetId ? [{ kind: 'game.openings', scope: 'project', project_id: projectId, id: 'all' }] : draft && !isCreatorActive && !isOverview ? [{ kind: 'lore.collection', scope: 'project', project_id: projectId, id: 'all' }] : undefined}
                    beforeOpen={flushActiveAutosave} onImported={async () => { await loadLoreItems(); notifyOpeningPresetUpdated() }}
                  />
                  {!isOverview && (isCreatorActive || isOpeningPresetActive || draft) && (
                    <AutosaveStatusIndicator status={activeAutosave.status} error={activeAutosave.error} onRetry={flushActiveAutosave} />
                  )}
                  {activeMode === 'lore' && !isOverview && !isCreatorActive && !isOpeningPresetActive && draft && (
                    <Button className={iconActionClassName} variant="outline" size="icon" disabled={saving} onClick={() => setDeleteLoreTarget(draft)} aria-label={t('settingPanel.deleteLore')}>
                      <Trash2 data-icon="inline-start" />
                    </Button>
                  )}
                  {isIndex && <div ref={setIndexHeaderActionsTarget} className="contents" />}
                  <ConfigManagerToggle open={agentOpen} label={t('settingPanel.loreAgent.title')} onToggle={() => setAgentOpen((open) => !open)} />
                </>
              )}
            >
              {activeMode === 'lore' ? (
                <>
                  {!loading && !loadError && (
                    <div className={isOverview ? 'h-full min-h-0' : 'hidden'}>
                      <LoreLibrary
                        key={projectId} projectId={projectId} items={items} filteredItems={filteredItems} filters={filters}
                        onFiltersChange={setFilters} onOrganizeTypes={organizeLoreTypes} organizingDisabled={saving}
                        query={query} onQueryChange={setQuery} onSelect={handleSelectLore} onCreate={handleCreateLore}
                        onChanged={handleLibraryItemChanged} onReload={refreshItems} onGenerate={generateLibraryImages}
                      />
                    </div>
                  )}
                  {loading ? <LoadingState label={t('common.loading')} className="h-full min-h-0" />
                    : creating ? (
                      <LoreCreateEditor
                        key={`${projectId}:${creating.id}`} projectId={projectId} category={creating.createType}
                        categoryLabel={creating.name || t(creating.labelKey)}
                        importance={creating.createType === 'character' ? 'major' : 'important'}
                        loadMode={creating.createType === 'character' ? 'resident' : 'auto'}
                        items={items} onCancel={() => { setCreating(null); setActiveId(LORE_OVERVIEW_ID) }}
                        onCreated={(item) => {
                          setCreating(null); setCreatedId(item.id)
                          setItems((cur) => [...cur.filter((e) => e.id !== item.id), item])
                          setActiveId(item.id); notifyLoreUpdated({ projectId, ids: [item.id] })
                        }}
                      />
                    ) : isIndex ? (
                      <LoreIndexDocument key={projectId} projectId={projectId} items={items} headerActionsTarget={indexHeaderActionsTarget} onSelect={(id) => void handleSelectLore(id)} onChanged={(item) => setItems((cur) => [...cur.filter((i) => i.id !== item.id), item])} onFlushHandlerChange={handleIndexFlush} />
                    ) : isOverview ? null
                    : items.length === 0 && !loadError && !activeId ? (
                      <EmptyState icon={Database} title={t('settingPanel.lore.emptyTitle')} description={t('settingPanel.lore.emptyDescription')} action={{ label: t('settingPanel.lore.emptyAction'), onClick: () => void handleCreateLore() }} variant="page" />
                    ) : activeId === CREATOR_ENTRY_ID ? creatorEditorView
                    : activeId === INTERACTIVE_OPENING_PRESET_ENTRY_ID ? (
                      <OpeningPresetEditor presets={openingFile.value} activeId={activeOpeningPresetId} setActiveId={setActiveOpeningPresetId} setPresets={openingFile.setValue} onSave={flushActiveAutosave} />
                    ) : (
                      <LoreEditor
                        autoFocusContent={createdId === draft?.id} projectId={projectId}
                        onInspectMaterial={(m) => {
                          setPendingLoreImageTask({ key: `lore-material-${Date.now()}`, instruction: `Read the selected image using the read tool and describe it as a creative reference. Do not modify lore. Selected material: ${JSON.stringify({ item_id: draft?.id, material_id: m.id, path: m.path, name: m.name, description: m.description })}` })
                          setAgentOpen(true)
                        }}
                        draft={draft} items={items} tagDraft={tagDraft} residentTotalBytes={residentLoreBytes} searchQuery={query}
                        setDraft={setDraft} setTagDraft={setTagDraft} onSave={flushActiveAutosave} onSelectItem={handleSelectLore}
                        documentReview={documentReview} documentReviewNavigationIntent={documentReviewNavigationIntent} onPrepareReviewSnapshot={prepareLoreReviewSnapshot}
                      />
                    )}
                </>
              ) : creatorEditorView}
            </FeaturePageShell>
          </main>
        )}
      </ResourceWorkspace>
      <LoreClassificationDialog
        open={loreClassificationOpen} projectId={projectId} onOpenChange={setLoreClassificationOpen}
        onApplied={(nextItems) => {
          setItems(nextItems)
          const selected = nextItems.find((i) => i.id === activeId)
          if (selected && loreDraftRef.current?.id === selected.id) {
            const { tag_draft: nextTag, ...nextDraft } = loreAutosaveDraft(selected)
            setDraft(nextDraft); setTagDraft(nextTag); loreBaselineRef.current = { ...nextDraft, tag_draft: nextTag }
          }
          notifyLoreUpdated({ projectId, ids: selected ? [selected.id] : [] })
        }}
      />
      <ConfirmDialog
        open={Boolean(deleteLoreTarget)} onOpenChange={(open) => { if (!open && !saving) setDeleteLoreTarget(null) }}
        title={t('settingPanel.deleteLore')} description={t('settingPanel.confirmDeleteLore', { name: deleteLoreTarget?.name || '' })}
        confirmLabel={t('common.delete')} tone="danger"
        onConfirm={async () => {
          if (!deleteLoreTarget) return
          setSaving(true)
          try {
            await flushLoreAutosave(); loreAutosave.cancelPending()
            await deleteProjectLoreItem(projectId, deleteLoreTarget.id)
            await refreshItems()
            notifyLoreUpdated({ projectId, ids: [deleteLoreTarget.id] })
            setDeleteLoreTarget(null)
          } finally { setSaving(false) }
        }}
      />
    </section>
  )
}

function loreItemToDirectoryItem(item: LoreItem, projectId: string, t: (key: string) => string): ResourceDirectoryItem {
  const badges: ResourceDirectoryBadge[] = [{
    label: t(item.load_mode === 'resident' ? 'settingPanel.lore.loadModeBadge.resident' : 'settingPanel.lore.loadModeBadge.onDemand'),
    title: loreLoadModeLabel(item.load_mode, t),
    tone: item.load_mode === 'resident' ? 'default' : 'outline',
  }]
  if (item.type === 'character' && hasLoreProtagonistTag(item.tags || [])) badges.unshift({ label: t('loreWorkspace.protagonistTag'), tone: 'warning' })
  if (item.enabled === false) badges.push({ label: t('settingPanel.disabled'), tone: 'muted' })
  return { id: item.id, title: item.name, thumbnailUrl: loreImageURL(projectId, item) || null, badges, disabled: item.enabled === false }
}
