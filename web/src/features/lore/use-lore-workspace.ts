import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { DocumentReviewSnapshot } from '@/components/Editor/documentReviewAnchors'
import { normalizeEditorText } from '@/components/Editor/editorDocument'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { registerDirtyDraftGuard, useAutoSave } from '@/hooks/useAutoSave'
import { deleteProjectLoreItem, getProjectLoreItems, updateProjectLoreItem, type LoreItem, type LoreItemInput } from '@/lib/api'
import { rebaseJSONValue, rebaseJSONWithRecovery } from '@/lib/three-way-rebase'
import { toast } from '@/lib/toast'
import { notifyLoreUpdated, subscribeLoreInvalidation } from './events'
import { firstVisibleLoreItemId } from './knowledge-sections'
import { splitLoreTags } from './tags'

export interface LoreAutosaveDraft extends LoreItem { tag_draft: string }
const stripMeta = (v: Partial<LoreAutosaveDraft> | Partial<LoreItem>) => { const { tag_draft: tagDraft, created_at: _c, updated_at: _u, provenance: _p, image: _i, materials: _m, resolved_materials: _rm, ...item } = v as Partial<LoreAutosaveDraft>; return { item, tagDraft } }
export const loreAutosavePayload = (draft: LoreAutosaveDraft): LoreItemInput => { const { item, tagDraft } = stripMeta(draft); return { ...(item as LoreItem), content: normalizeEditorText(item.content || '').trimEnd(), tags: splitLoreTags(tagDraft ?? '') } }
/** Matches the rich Markdown editor's canonical text so format-only updates never look user-authored. */
export const loreAutosaveDraft = (item: LoreItem): LoreAutosaveDraft => ({ ...item, content: normalizeEditorText(item.content || ''), tags: [...(item.tags || [])], tag_draft: (item.tags || []).join('，') })
export const loreResourceSignature = (value: Partial<LoreAutosaveDraft> | Partial<LoreItem>) => { const { item, tagDraft } = stripMeta(value); return JSON.stringify({ ...item, content: typeof item.content === 'string' ? normalizeEditorText(item.content) : item.content, tags: tagDraft === undefined ? item.tags || [] : splitLoreTags(tagDraft) }) }

const SELECTION_KEY = 'nova.lore.project.selection:'
let sourceSeq = 0
const toAutosave = (item: LoreItem, tagDraft: string): LoreAutosaveDraft => ({ ...item, tags: [...(item.tags || [])], tag_draft: tagDraft })
const readSelectedID = (id: string) => (!id || typeof window === 'undefined' ? '' : window.localStorage.getItem(SELECTION_KEY + id) || '')
const writeSelectedID = (projectId: string, id: string) => { if (projectId && typeof window !== 'undefined') { if (id) window.localStorage.setItem(SELECTION_KEY + projectId, id); else window.localStorage.removeItem(SELECTION_KEY + projectId) } }

/** State and persistence boundary for the focused writing-workspace lore tab. */
export function useLoreWorkspace({ active = true, projectId, refreshSignal = 0, onFlushHandlerChange }: {
  active?: boolean; projectId: string; refreshSignal?: number; onFlushHandlerChange: (handler: EditorFlushHandler | null) => void
}) {
  const { t } = useTranslation(), [items, setItems] = useState<LoreItem[]>([]), [activeId, setActiveId] = useState('')
  const [draft, setDraft] = useState<LoreItem | null>(null), [tagDraft, setTagDraft] = useState(''), [baseline, setBaseline] = useState<LoreAutosaveDraft | null>(null)
  const [loading, setLoading] = useState(true), [error, setError] = useState(''), seq = useRef({ request: 0, refresh: refreshSignal, rebase: 0 })
  const stateRef = useRef({ items, draft, tagDraft, baseline }); stateRef.current = { items, draft, tagDraft, baseline }
  const [eventSource] = useState(() => `project-lore-${++sourceSeq}`)

  const setSelection = useCallback((item: LoreItem | null, override?: LoreAutosaveDraft | null) => {
    const id = item?.id || '', nextBase = item ? loreAutosaveDraft(item) : null
    const src = override === undefined ? (item ? { ...item, tags: [...(item.tags || [])], tag_draft: (item.tags || []).join('，') } : null) : override
    const nextDraft = src ? (({ tag_draft: _t, ...rest }) => rest)(src) : null, nextTags = src?.tag_draft ?? ''
    setActiveId(id); setDraft(nextDraft); setTagDraft(nextTags); setBaseline(nextBase); writeSelectedID(projectId, id)
    return { nextDraft, nextTags, nextBase }
  }, [projectId])

  const rebaseItem = useCallback(<T,>(id: string, baseRev: string, baseVal: T, localVal: T, extRev: string, extVal: T) =>
    rebaseJSONWithRecovery<T>({ resource: 'lore_item', scope: projectId, id, baseline: { revision: baseRev, value: baseVal }, local: { revision: baseRev, value: localVal }, external: { revision: extRev, value: extVal } }), [projectId])

  const applyCanonicalItems = useCallback(async (nextItems: LoreItem[], preferredID?: string) => {
    const rebaseSeq = ++seq.current.rebase, storedID = preferredID || readSelectedID(projectId)
    const nextID = nextItems.some(i => i.id === storedID) ? storedID : firstVisibleLoreItemId(nextItems) || ''
    const nextItem = nextItems.find(i => i.id === nextID) || null, nextBase = nextItem ? loreAutosaveDraft(nextItem) : null
    const { draft: cur, tagDraft: curTags, baseline: prevBase } = stateRef.current
    let fromDraft = cur, fromTags = curTags, fromAuto = cur && nextItem && cur.id === nextItem.id ? toAutosave(cur, curTags) : null
    if (cur && prevBase?.id === cur.id && !nextItems.some(i => i.id === cur.id)) await rebaseItem<LoreAutosaveDraft | null>(cur.id, prevBase.updated_at, prevBase, toAutosave(cur, curTags), 'deleted', null)
    let rebased = nextBase && prevBase?.id === nextBase.id && fromAuto ? await rebaseItem(nextBase.id, prevBase.updated_at, prevBase, fromAuto, nextBase.updated_at, nextBase) : nextBase
    while (rebaseSeq === seq.current.rebase && rebased && fromAuto?.id === rebased.id) {
      const { draft: ld, tagDraft: lt } = stateRef.current
      if (!ld || ld.id !== rebased.id || (Object.is(ld, fromDraft) && lt === fromTags)) break
      const latestAuto = toAutosave(ld, lt)
      rebased = await rebaseItem(rebased.id, fromAuto.updated_at, fromAuto, latestAuto, rebased.updated_at, rebased)
      fromDraft = ld; fromTags = lt; fromAuto = latestAuto
    }
    if (rebaseSeq === seq.current.rebase) { setItems(nextItems); setSelection(nextItem, rebased) }
  }, [projectId, rebaseItem, setSelection])

  const reload = useCallback(async (preferredID?: string) => {
    const req = ++seq.current.request
    if (!projectId) { await applyCanonicalItems([]); setLoading(false); return }
    setError('')
    try { const next = await getProjectLoreItems(projectId); if (req === seq.current.request) await applyCanonicalItems(next, preferredID) }
    catch (cause) { if (req === seq.current.request) { console.error('[LoreWorkspaceTab] failed to load lore items', { projectId, cause }); setError(cause instanceof Error ? cause.message : String(cause)) } }
    finally { if (req === seq.current.request) setLoading(false) }
  }, [applyCanonicalItems, projectId])

  const reportErr = useCallback((label: string, cause: unknown) => { console.error(`[LoreWorkspaceTab] ${label}`, { projectId, itemID: stateRef.current.draft?.id, cause }); toast.error(cause instanceof Error ? cause.message : t('editor.saveFailed')) }, [projectId, t])
  const autosaveDraft = useMemo<LoreAutosaveDraft | null>(() => (draft ? { ...draft, tag_draft: tagDraft } : null), [draft, tagDraft])
  const autosave = useAutoSave<LoreAutosaveDraft, LoreItemInput, LoreItem>({
    draft: autosaveDraft, baseline, active: Boolean(projectId && draft), scopeKey: projectId, makePayload: loreAutosavePayload, baselineFromSaved: loreAutosaveDraft, signature: loreResourceSignature,
    save: (id, payload, baseRev) => updateProjectLoreItem(projectId, id, payload, baseRev),
    rebase: { kind: 'json', resource: 'lore_item', scope: projectId, loadLatest: async sub => { const l = (await getProjectLoreItems(projectId)).find(i => i.id === sub.id); if (!l) throw new Error(`Lore item ${sub.id} no longer exists`); return { value: loreAutosaveDraft(l), revision: l.updated_at } } },
    onSaved: (saved, _m, submitted) => {
      const savedBase = loreAutosaveDraft(saved), { draft: cur, tagDraft: curTags } = stateRef.current
      const { tag_draft: nextTags, ...nextDraft } = rebaseJSONValue(submitted, cur?.id === saved.id ? toAutosave(cur, curTags) : submitted, savedBase)
      setItems(list => list.map(i => (i.id === saved.id ? saved : i))); setDraft(nextDraft); setTagDraft(nextTags); setBaseline(savedBase)
      notifyLoreUpdated({ projectId, ids: [saved.id], source: eventSource })
    },
    onAutoSaveError: cause => reportErr('failed to autosave lore item', cause),
  })

  const flush = useCallback(async () => { if (!stateRef.current.draft) return true; try { await autosave.saveNow('auto'); return true } catch (cause) { reportErr('failed to flush lore draft', cause); return false } }, [autosave.saveNow, reportErr])
  useEffect(() => { onFlushHandlerChange(flush); return () => onFlushHandlerChange(null) }, [flush, onFlushHandlerChange])
  useEffect(() => {
    if (!projectId) return
    return registerDirtyDraftGuard({
      workspace: projectId,
      fileName: 'setting/lore/items.json',
      hasUnsavedChanges: () => autosave.hasUnsavedChanges(),
      flush,
      discard: () => {
        autosave.cancelPending()
        const base = stateRef.current.baseline
        if (!base) return
        const { tag_draft: baseTags, ...baseItem } = base
        stateRef.current.draft = baseItem
        stateRef.current.tagDraft = baseTags
        setDraft(baseItem); setTagDraft(baseTags)
      },
    })
  }, [autosave.cancelPending, autosave.hasUnsavedChanges, flush, projectId])
  useEffect(() => { seq.current.refresh = refreshSignal; setItems([]); setActiveId(''); setDraft(null); setTagDraft(''); setBaseline(null); setLoading(true); seq.current.rebase++; return () => { seq.current.request++; seq.current.rebase++ } }, [projectId])
  useEffect(() => { if (active) void reload() }, [active, reload])
  useEffect(() => { if (seq.current.refresh !== refreshSignal) { seq.current.refresh = refreshSignal; void reload(activeId) } }, [activeId, refreshSignal, reload])
  useEffect(() => subscribeLoreInvalidation(projectId, () => { void reload(activeId) }, { workspace: true, ignoreSource: eventSource }), [activeId, eventSource, projectId, reload])

  const selectItem = useCallback(async (id: string) => {
    if (id === activeId) return true
    if (!(await flush())) return false
    const item = items.find(i => i.id === id); if (!item) return false
    seq.current.rebase++; setSelection(item); return true
  }, [activeId, flush, items, setSelection])

  const acceptCreatedItem = useCallback((created: LoreItem) => {
    seq.current.rebase++; setItems(cur => [...cur.filter(i => i.id !== created.id), created]); setSelection(created)
    notifyLoreUpdated({ projectId, ids: [created.id], source: eventSource })
  }, [eventSource, projectId, setSelection])

  const deleteItem = useCallback(async (id: string) => {
    if (!id || stateRef.current.draft?.id !== id || !(await flush()) || stateRef.current.draft?.id !== id) return false
    autosave.cancelPending()
    try { await deleteProjectLoreItem(projectId, id) } catch (cause) { console.error('[LoreWorkspaceTab] failed to delete lore item', { projectId, itemID: id, cause }); throw cause }
    const nextItems = stateRef.current.items.filter(i => i.id !== id), nextItem = nextItems.find(i => i.id === firstVisibleLoreItemId(nextItems)) || null
    seq.current.request++; seq.current.rebase++; setItems(nextItems); setLoading(false); setError('')
    const { nextDraft, nextTags, nextBase } = setSelection(nextItem)
    stateRef.current = { items: nextItems, draft: nextDraft, tagDraft: nextTags, baseline: nextBase }
    notifyLoreUpdated({ projectId, ids: [id], source: eventSource }); return true
  }, [autosave.cancelPending, eventSource, flush, projectId, setSelection])

  const prepareSnapshot = useCallback(async (): Promise<DocumentReviewSnapshot> => {
    const itemID = stateRef.current.draft?.id
    if (!itemID || !(await flush())) throw new Error('The lore draft could not be saved')
    const canonical = (await getProjectLoreItems(projectId)).find(i => i.id === itemID)
    if (!canonical?.updated_at) throw new Error('The canonical lore snapshot is unavailable')
    setItems(cur => cur.map(i => (i.id === canonical.id ? canonical : i)))
    return { content: canonical.content || '', revision: canonical.updated_at }
  }, [flush, projectId])

  return useMemo(() => ({ items, activeId, draft, tagDraft, loading, error, autosaveStatus: autosave.status, autosaveError: autosave.error, setDraft, setTagDraft, selectItem, acceptCreatedItem, deleteItem, prepareSnapshot, flush, reload }), [activeId, autosave.error, autosave.status, acceptCreatedItem, deleteItem, draft, error, flush, items, loading, prepareSnapshot, reload, selectItem, tagDraft])
}
