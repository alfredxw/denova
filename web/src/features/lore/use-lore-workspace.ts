import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { DocumentReviewSnapshot } from '@/components/Editor/documentReviewAnchors'
import { normalizeEditorText } from '@/components/Editor/editorDocument'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { useAutoSave } from '@/hooks/useAutoSave'
import { deleteProjectLoreItem, getProjectLoreItems, updateProjectLoreItem, type LoreItem, type LoreItemInput } from '@/lib/api'
import { rebaseJSONValue, rebaseJSONWithRecovery } from '@/lib/three-way-rebase'
import { toast } from '@/lib/toast'
import { LORE_UPDATED_EVENT, notifyLoreUpdated, type LoreUpdatedDetail } from './events'
import { firstVisibleLoreItemId } from './knowledge-sections'
import { splitLoreTags } from './tags'

export interface LoreAutosaveDraft extends LoreItem { tag_draft: string }

export function loreAutosavePayload(draft: LoreAutosaveDraft): LoreItemInput {
  const { tag_draft: tagDraft, created_at: _c, updated_at: _u, provenance: _p, image: _i, materials: _m, resolved_materials: _rm, ...item } = draft
  return { ...item, content: normalizeEditorText(item.content || '').trimEnd(), tags: splitLoreTags(tagDraft) }
}

/** Matches the rich Markdown editor's canonical text so format-only updates never look user-authored. */
export function loreAutosaveDraft(item: LoreItem): LoreAutosaveDraft {
  return { ...item, content: normalizeEditorText(item.content || ''), tags: [...(item.tags || [])], tag_draft: (item.tags || []).join('，') }
}

export function loreResourceSignature(value: Partial<LoreAutosaveDraft> | Partial<LoreItem>) {
  const { tag_draft: tagDraft, created_at: _c, updated_at: _u, provenance: _p, image: _i, materials: _m, resolved_materials: _rm, ...item } = value as Partial<LoreAutosaveDraft>
  return JSON.stringify({
    ...item,
    content: typeof item.content === 'string' ? normalizeEditorText(item.content) : item.content,
    tags: tagDraft === undefined ? item.tags || [] : splitLoreTags(tagDraft),
  })
}

const SELECTION_STORAGE_PREFIX = 'nova.lore.project.selection:'
let loreWorkspaceSourceSequence = 0
const toAutosave = (item: LoreItem, tagDraft: string): LoreAutosaveDraft => ({ ...item, tags: [...(item.tags || [])], tag_draft: tagDraft })
const readSelectedLoreID = (projectId: string) => (!projectId || typeof window === 'undefined' ? '' : window.localStorage.getItem(SELECTION_STORAGE_PREFIX + projectId) || '')
const persistSelectedLoreID = (projectId: string, id: string) => {
  if (!projectId || typeof window === 'undefined') return
  if (id) window.localStorage.setItem(SELECTION_STORAGE_PREFIX + projectId, id)
  else window.localStorage.removeItem(SELECTION_STORAGE_PREFIX + projectId)
}

/** State and persistence boundary for the focused writing-workspace lore tab. */
export function useLoreWorkspace({ active = true, projectId, refreshSignal = 0, onFlushHandlerChange }: {
  active?: boolean; projectId: string; refreshSignal?: number; onFlushHandlerChange: (handler: EditorFlushHandler | null) => void
}) {
  const { t } = useTranslation()
  const [items, setItems] = useState<LoreItem[]>([])
  const [activeId, setActiveId] = useState('')
  const [draft, setDraft] = useState<LoreItem | null>(null)
  const [tagDraft, setTagDraft] = useState('')
  const [baseline, setBaseline] = useState<LoreAutosaveDraft | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const requestRef = useRef(0)
  const refreshSignalRef = useRef(refreshSignal)
  const rebaseSequenceRef = useRef(0)
  const itemsRef = useRef<LoreItem[]>([]); itemsRef.current = items
  const draftRef = useRef<LoreItem | null>(null); draftRef.current = draft
  const tagDraftRef = useRef(''); tagDraftRef.current = tagDraft
  const baselineRef = useRef<LoreAutosaveDraft | null>(null); baselineRef.current = baseline
  const [eventSource] = useState(() => `project-lore-${++loreWorkspaceSourceSequence}`)

  const applyCanonicalItems = useCallback(async (nextItems: LoreItem[], preferredID?: string) => {
    const sequence = ++rebaseSequenceRef.current
    const storedID = preferredID || readSelectedLoreID(projectId)
    const nextID = nextItems.some(item => item.id === storedID) ? storedID : firstVisibleLoreItemId(nextItems) || ''
    const nextItem = nextItems.find(item => item.id === nextID) || null
    const nextBaseline = nextItem ? loreAutosaveDraft(nextItem) : null
    const current = draftRef.current
    const previousBaseline = baselineRef.current
    let rebasedFromDraft = current
    let rebasedFromTags = tagDraftRef.current
    let rebasedFromAutosave = current && nextItem && current.id === nextItem.id ? toAutosave(current, tagDraftRef.current) : null

    if (current && previousBaseline?.id === current.id && !nextItems.some(item => item.id === current.id)) {
      await rebaseJSONWithRecovery<LoreAutosaveDraft | null>({
        resource: 'lore_item', scope: projectId, id: current.id,
        baseline: { revision: previousBaseline.updated_at, value: previousBaseline },
        local: { revision: previousBaseline.updated_at, value: toAutosave(current, tagDraftRef.current) },
        external: { revision: 'deleted', value: null },
      })
    }
    let rebased = nextBaseline
      ? previousBaseline?.id === nextBaseline.id && rebasedFromAutosave
        ? await rebaseJSONWithRecovery({
            resource: 'lore_item', scope: projectId, id: nextBaseline.id,
            baseline: { revision: previousBaseline.updated_at, value: previousBaseline },
            local: { revision: previousBaseline.updated_at, value: rebasedFromAutosave },
            external: { revision: nextBaseline.updated_at, value: nextBaseline },
          })
        : nextBaseline
      : null
    while (sequence === rebaseSequenceRef.current && rebased && rebasedFromAutosave?.id === rebased.id) {
      const latestDraft = draftRef.current, latestTags = tagDraftRef.current
      if (!latestDraft || latestDraft.id !== rebased.id) break
      if (Object.is(latestDraft, rebasedFromDraft) && latestTags === rebasedFromTags) break
      const latestAutosave = toAutosave(latestDraft, latestTags)
      rebased = await rebaseJSONWithRecovery({
        resource: 'lore_item', scope: projectId, id: rebased.id,
        baseline: { revision: rebasedFromAutosave.updated_at, value: rebasedFromAutosave },
        local: { revision: rebasedFromAutosave.updated_at, value: latestAutosave },
        external: { revision: rebased.updated_at, value: rebased },
      })
      rebasedFromDraft = latestDraft; rebasedFromTags = latestTags; rebasedFromAutosave = latestAutosave
    }
    if (sequence !== rebaseSequenceRef.current) return
    setItems(nextItems); setActiveId(nextID); persistSelectedLoreID(projectId, nextID)
    if (rebased) { const { tag_draft: nextTags, ...nextDraft } = rebased; setDraft(nextDraft); setTagDraft(nextTags) }
    else { setDraft(null); setTagDraft('') }
    setBaseline(nextBaseline)
  }, [projectId])

  const reload = useCallback(async (preferredID?: string) => {
    const request = ++requestRef.current
    if (!projectId) { await applyCanonicalItems([]); setLoading(false); return }
    setError('')
    try {
      const nextItems = await getProjectLoreItems(projectId)
      if (request === requestRef.current) await applyCanonicalItems(nextItems, preferredID)
    } catch (cause) {
      if (request !== requestRef.current) return
      console.error('[LoreWorkspaceTab] failed to load lore items', { projectId, cause })
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      if (request === requestRef.current) setLoading(false)
    }
  }, [applyCanonicalItems, projectId])

  const autosaveDraft = useMemo<LoreAutosaveDraft | null>(() => (draft ? { ...draft, tag_draft: tagDraft } : null), [draft, tagDraft])
  const autosave = useAutoSave<LoreAutosaveDraft, LoreItemInput, LoreItem>({
    draft: autosaveDraft, baseline, active: Boolean(projectId && draft), scopeKey: projectId,
    makePayload: loreAutosavePayload, baselineFromSaved: loreAutosaveDraft, signature: loreResourceSignature,
    save: (id, payload, baseRevision) => updateProjectLoreItem(projectId, id, payload, baseRevision),
    rebase: {
      kind: 'json', resource: 'lore_item', scope: projectId,
      loadLatest: async submitted => {
        const latest = (await getProjectLoreItems(projectId)).find(item => item.id === submitted.id)
        if (!latest) throw new Error(`Lore item ${submitted.id} no longer exists`)
        return { value: loreAutosaveDraft(latest), revision: latest.updated_at }
      },
    },
    onSaved: (saved, _mode, submitted) => {
      const savedBaseline = loreAutosaveDraft(saved)
      const current = draftRef.current
      const local = current?.id === saved.id ? toAutosave(current, tagDraftRef.current) : submitted
      const { tag_draft: nextTags, ...nextDraft } = rebaseJSONValue(submitted, local, savedBaseline)
      setItems(cur => cur.map(item => item.id === saved.id ? saved : item))
      setDraft(nextDraft); setTagDraft(nextTags); setBaseline(savedBaseline)
      notifyLoreUpdated({ projectId, ids: [saved.id], source: eventSource })
    },
    onAutoSaveError: cause => {
      console.error('[LoreWorkspaceTab] failed to autosave lore item', { projectId, itemID: draftRef.current?.id, cause })
      toast.error(cause instanceof Error ? cause.message : t('editor.saveFailed'))
    },
  })

  const flush = useCallback(async () => {
    if (!draftRef.current) return true
    try { await autosave.saveNow('auto'); return true }
    catch (cause) {
      console.error('[LoreWorkspaceTab] failed to flush lore draft', { projectId, itemID: draftRef.current?.id, cause })
      toast.error(cause instanceof Error ? cause.message : t('editor.saveFailed'))
      return false
    }
  }, [autosave.saveNow, projectId, t])

  useEffect(() => { onFlushHandlerChange(flush); return () => onFlushHandlerChange(null) }, [flush, onFlushHandlerChange])
  useEffect(() => {
    refreshSignalRef.current = refreshSignal
    setItems([]); setActiveId(''); setDraft(null); setTagDraft(''); setBaseline(null); setLoading(true)
    rebaseSequenceRef.current += 1
    return () => { requestRef.current += 1; rebaseSequenceRef.current += 1 }
  }, [projectId])
  useEffect(() => { if (active) void reload() }, [active, reload])
  useEffect(() => { if (refreshSignalRef.current !== refreshSignal) { refreshSignalRef.current = refreshSignal; void reload(activeId) } }, [activeId, refreshSignal, reload])
  useEffect(() => {
    const onLoreUpdated = (event: Event) => {
      const detail = (event as CustomEvent<LoreUpdatedDetail>).detail
      if (detail?.projectId === projectId && detail?.source !== eventSource) void reload(activeId)
    }
    window.addEventListener(LORE_UPDATED_EVENT, onLoreUpdated)
    return () => window.removeEventListener(LORE_UPDATED_EVENT, onLoreUpdated)
  }, [activeId, eventSource, projectId, reload])

  const selectItem = useCallback(async (id: string) => {
    if (id === activeId) return true
    if (!(await flush())) return false
    const item = items.find(entry => entry.id === id)
    if (!item) return false
    rebaseSequenceRef.current += 1
    setActiveId(id); setDraft({ ...item, tags: [...(item.tags || [])] }); setTagDraft((item.tags || []).join('，'))
    setBaseline(loreAutosaveDraft(item)); persistSelectedLoreID(projectId, id)
    return true
  }, [activeId, flush, items, projectId])

  const acceptCreatedItem = useCallback((created: LoreItem) => {
    rebaseSequenceRef.current += 1
    setItems(cur => [...cur.filter(item => item.id !== created.id), created])
    setActiveId(created.id); setDraft({ ...created, tags: [...(created.tags || [])] }); setTagDraft((created.tags || []).join('，'))
    setBaseline(loreAutosaveDraft(created)); persistSelectedLoreID(projectId, created.id)
    notifyLoreUpdated({ projectId, ids: [created.id], source: eventSource })
  }, [eventSource, projectId])

  const deleteItem = useCallback(async (id: string) => {
    if (!id || draftRef.current?.id !== id) return false
    if (!(await flush()) || draftRef.current?.id !== id) return false
    autosave.cancelPending()
    try { await deleteProjectLoreItem(projectId, id) }
    catch (cause) { console.error('[LoreWorkspaceTab] failed to delete lore item', { projectId, itemID: id, cause }); throw cause }
    const nextItems = itemsRef.current.filter(item => item.id !== id)
    const nextID = firstVisibleLoreItemId(nextItems) || ''
    const nextItem = nextItems.find(item => item.id === nextID) || null
    const nextBaseline = nextItem ? loreAutosaveDraft(nextItem) : null
    const nextDraft = nextItem ? { ...nextItem, tags: [...(nextItem.tags || [])] } : null
    const nextTagDraft = (nextItem?.tags || []).join('，')
    requestRef.current += 1; rebaseSequenceRef.current += 1
    itemsRef.current = nextItems; draftRef.current = nextDraft; tagDraftRef.current = nextTagDraft; baselineRef.current = nextBaseline
    setItems(nextItems); setLoading(false); setError(''); setActiveId(nextID); setDraft(nextDraft); setTagDraft(nextTagDraft); setBaseline(nextBaseline)
    persistSelectedLoreID(projectId, nextID)
    notifyLoreUpdated({ projectId, ids: [id], source: eventSource })
    return true
  }, [autosave.cancelPending, eventSource, flush, projectId])

  const prepareSnapshot = useCallback(async (): Promise<DocumentReviewSnapshot> => {
    const itemID = draftRef.current?.id
    if (!itemID || !(await flush())) throw new Error('The lore draft could not be saved')
    const canonical = (await getProjectLoreItems(projectId)).find(item => item.id === itemID)
    if (!canonical?.updated_at) throw new Error('The canonical lore snapshot is unavailable')
    setItems(cur => cur.map(item => item.id === canonical.id ? canonical : item))
    return { content: canonical.content || '', revision: canonical.updated_at }
  }, [flush, projectId])

  return useMemo(() => ({
    items, activeId, draft, tagDraft, loading, error, autosaveStatus: autosave.status, autosaveError: autosave.error,
    setDraft, setTagDraft, selectItem, acceptCreatedItem, deleteItem, prepareSnapshot, flush, reload,
  }), [activeId, autosave.error, autosave.status, acceptCreatedItem, deleteItem, draft, error, flush, items, loading, prepareSnapshot, reload, selectItem, tagDraft])
}
