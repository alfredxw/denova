import { useCallback, useEffect, useRef, useState } from 'react'
import type { AutosaveStatus } from '@/components/forms/autosave-status'
import { useAutoSave } from '@/hooks/useAutoSave'
import { rebaseJSONValue, rebaseJSONWithRecovery } from '@/lib/three-way-rebase'
import { PRESET_RESOURCE_SCOPE, type PresetResourceKind } from '../../preset-ownership'
import type { PresetResourceBase } from '../../types'
import { cloneJSON, makeDefaultPresetPayload, PRESET_META, presetResourceDraftSignature } from './presetResources'

export interface PresetCollectionController<T extends PresetResourceBase = PresetResourceBase> {
  items: T[]
  activeId: string
  setActiveId: (id: string) => void
  draft: T | null
  setDraft: (draft: T | null) => void
  refresh: (nextActiveId?: string) => Promise<void>
  create: () => Promise<T>
  remove: (id: string) => Promise<void>
  autosave: {
    cancelPending: () => void
    flushPending: () => Promise<unknown> | null
    saveNow: (mode: 'manual' | 'auto') => Promise<unknown>
    status: AutosaveStatus
  }
}

interface UsePresetCollectionOptions<T extends PresetResourceBase> {
  kind: PresetResourceKind
  active: boolean
  valid?: boolean
  isValid?: (draft: T | null) => boolean
  externalItems?: T[]
  onItemsChange?: (items: T[]) => void
  load: () => Promise<T[]>
  createDraft: () => Partial<T>
  createApi: (input: Partial<T>) => Promise<T>
  updateApi: (id: string, input: Partial<T>, baseRevision?: string) => Promise<T>
  deleteApi: (id: string) => Promise<void>
  clone?: (value: T) => T
  makePayload?: (draft: T) => Partial<T>
  onAutoSaveError: (scope: string, err: unknown) => void
}

const EMPTY_LIST: never[] = []

/** Generic data, 3-way rebase draft sync, and autosave lifecycle for one preset resource kind. */
export function usePresetCollection<T extends PresetResourceBase>({
  kind,
  active,
  valid = true,
  isValid,
  externalItems = EMPTY_LIST,
  onItemsChange,
  load,
  createDraft,
  createApi,
  updateApi,
  deleteApi,
  clone = cloneJSON,
  makePayload = makeDefaultPresetPayload,
  onAutoSaveError,
}: UsePresetCollectionOptions<T>): PresetCollectionController<T> {
  const meta = PRESET_META[kind]
  const [items, setItems] = useState<T[]>(externalItems)
  const [activeId, setActiveId] = useState(externalItems[0]?.id || '')
  const [draft, setDraft] = useState<T | null>(null)

  const itemsRef = useRef(items)
  itemsRef.current = items
  const draftRef = useRef(draft)
  draftRef.current = draft
  const prevBaselineRef = useRef<T | null>(null)
  const scopeKeyRef = useRef(PRESET_RESOURCE_SCOPE)

  useEffect(() => {
    if (onItemsChange || externalItems.length > 0) return
    let cancelled = false
    load()
      .then((data) => {
        if (cancelled) return
        setItems(data)
        setActiveId((current) => current || data[0]?.id || '')
      })
      .catch(() => {
        if (!cancelled) setItems([])
      })
    return () => { cancelled = true }
  }, [externalItems.length, load, onItemsChange])

  useEffect(() => {
    if (externalItems === EMPTY_LIST) return
    setItems(externalItems)
    setActiveId((current) => (current && externalItems.some((item) => item.id === current) ? current : externalItems[0]?.id || ''))
  }, [externalItems])

  const mergeSaved = useCallback((saved: T) => {
    const next = itemsRef.current.map((entry) => (entry.id === saved.id ? saved : entry))
    setItems(next)
    onItemsChange?.(next)
  }, [onItemsChange])

  const refresh = useCallback(async (nextActiveId?: string) => {
    const data = await load()
    setItems(data)
    onItemsChange?.(data)
    setActiveId((current) => nextActiveId || (current && data.some((item) => item.id === current) ? current : data[0]?.id || ''))
  }, [load, onItemsChange])

  const autosave = useAutoSave<T, Partial<T>, T>({
    draft,
    scopeKey: PRESET_RESOURCE_SCOPE,
    active,
    valid: valid && (isValid ? isValid(draft) : true),
    getRevision: (value) => value.revision,
    makePayload,
    baselineFromSaved: (saved) => saved,
    signature: presetResourceDraftSignature,
    save: updateApi,
    rebase: {
      kind: 'json',
      resource: meta.autosaveResource,
      scope: PRESET_RESOURCE_SCOPE,
      loadLatest: async (submitted) => {
        const latest = (await load()).find((item) => item.id === submitted.id)
        if (!latest) throw new Error(`Preset ${submitted.id} no longer exists`)
        if (!latest.revision) throw new Error(`Preset ${submitted.id} has no content revision`)
        return { value: latest, revision: latest.revision }
      },
    },
    onSaved: mergeSaved,
    onAutoSaveError: (err) => onAutoSaveError(meta.logScope, err),
    onFlushError: (err) => console.warn(`${meta.logScope} Failed to autosave before selection change`, err),
  })

  const baseline = items.find((entry) => entry.id === activeId) || null
  const { isBaselineAcknowledged, resetBaseline } = autosave

  useEffect(() => {
    let cancelled = false
    if (scopeKeyRef.current !== PRESET_RESOURCE_SCOPE) {
      scopeKeyRef.current = PRESET_RESOURCE_SCOPE
      prevBaselineRef.current = null
    }
    const nextBaseline = baseline ? clone(baseline) : null
    const previousBaseline = prevBaselineRef.current
    const currentDraft = draftRef.current
    const acknowledged = isBaselineAcknowledged(nextBaseline)

    void (async () => {
      let rebasedFrom = currentDraft
      let nextDraft = nextBaseline
        ? previousBaseline?.id === nextBaseline.id && currentDraft?.id === nextBaseline.id
          ? acknowledged
            ? rebaseJSONValue(previousBaseline, currentDraft, nextBaseline)
            : await rebaseJSONWithRecovery({
                resource: meta.rebaseResource,
                scope: PRESET_RESOURCE_SCOPE,
                id: nextBaseline.id,
                baseline: { revision: previousBaseline.revision, value: previousBaseline },
                local: { revision: previousBaseline.revision, value: currentDraft },
                external: { revision: nextBaseline.revision, value: nextBaseline },
              })
          : nextBaseline
        : null
      // Fold any edits made while conflict recovery awaited storage before committing.
      while (!cancelled && nextDraft && rebasedFrom?.id === nextDraft.id) {
        const latestDraft = draftRef.current
        if (!latestDraft || latestDraft.id !== nextDraft.id || Object.is(latestDraft, rebasedFrom)) break
        nextDraft = await rebaseJSONWithRecovery({
          resource: meta.rebaseResource,
          scope: PRESET_RESOURCE_SCOPE,
          id: nextDraft.id,
          baseline: { revision: rebasedFrom.revision, value: rebasedFrom },
          local: { revision: rebasedFrom.revision, value: latestDraft },
          external: { revision: nextBaseline?.revision, value: nextDraft },
        })
        rebasedFrom = latestDraft
      }
      if (cancelled) return
      prevBaselineRef.current = nextBaseline
      resetBaseline(nextBaseline)
      setDraft(nextDraft)
    })().catch((error) => console.error(`[preset-autosave] failed to reconcile external ${meta.rebaseResource} update`, error))

    return () => { cancelled = true }
  }, [baseline, clone, isBaselineAcknowledged, meta.rebaseResource, resetBaseline])

  return {
    items,
    activeId,
    setActiveId,
    draft,
    setDraft,
    refresh,
    create: () => createApi(createDraft()),
    remove: deleteApi,
    autosave,
  }
}
