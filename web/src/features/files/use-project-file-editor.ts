import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useEditorDraftPersistence, type EditorDraftAdapter } from '@/components/Editor/useEditorDraftPersistence'
import type { AutosaveStatus } from '@/components/forms/autosave-status'
import { WorkspaceFileRevisionConflictError } from '@/hooks/useAutoSave'
import { APIError } from '@/lib/api-client'
import { readProjectFile, saveProjectFile, type ProjectFileDocument } from '@/lib/api-client/project-files'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'

/** Serializes edits, CAS conflicts, and external rebases for one selected project file via the shared conflict state machine. */
export function useProjectFileEditor({ projectId, selectedPath, autoSaveEnabled, autoSaveDelayMs, onSaved }: {
  projectId: string
  selectedPath: string | null
  autoSaveEnabled: boolean
  autoSaveDelayMs: number
  onSaved?: (path: string) => void | Promise<void>
}) {
  const [document, setDocument] = useState<ProjectFileDocument | null>(null)
  const [draft, setDraftState] = useState('')
  const [externalSyncVersion, setExternalSyncVersion] = useState(0)
  const [loading, setLoading] = useState(false)
  const [loadError, setLoadError] = useState<string | null>(null)

  const readVersionRef = useRef(0)
  const draftRef = useRef('')
  const listenersRef = useRef(new Set<() => void>())
  const selectedPathRef = useRef(selectedPath)
  selectedPathRef.current = selectedPath
  const onSavedRef = useRef(onSaved)
  onSavedRef.current = onSaved

  const editableText = document?.kind === 'text' && document.editable ? document : null
  const editableTextRef = useRef(editableText)
  editableTextRef.current = editableText

  const draftAdapter = useMemo<EditorDraftAdapter>(() => ({
    isAvailable: () => editableTextRef.current !== null,
    readText: () => draftRef.current,
    subscribe: (onUpdate) => { listenersRef.current.add(onUpdate); return () => listenersRef.current.delete(onUpdate) },
  }), [])

  const applyExternalContent = useCallback((_fileName: string | null, nextContent: string) => {
    draftRef.current = nextContent
    setDraftState(nextContent)
    setExternalSyncVersion((v) => v + 1)
  }, [])

  const setDraft = useCallback((next: string) => {
    if (next === draftRef.current) return
    draftRef.current = next
    setDraftState(next)
    listenersRef.current.forEach((fn) => fn())
  }, [])

  const onSave = useCallback(async (path: string, content: string, baseRevision: string) => {
    try {
      const res = await saveProjectFile(projectId, path, content, baseRevision)
      setDocument((cur) => (cur?.path === path && cur.kind === 'text' ? { ...cur, content, revision: res.revision || cur.revision } : cur))
      void onSavedRef.current?.(path)
      return res
    } catch (cause) {
      if (cause instanceof APIError && cause.code === 'revision_conflict') {
        const latest = await readProjectFile(projectId, path)
        if (latest.project_id !== projectId || latest.kind !== 'text') throw cause
        if (selectedPathRef.current === path) setDocument(latest)
        throw new WorkspaceFileRevisionConflictError(cause, {
          workspace: projectId,
          content: latest.content ?? '',
          revision: latest.revision || '',
        })
      }
      throw cause
    }
  }, [projectId])

  const persistence = useEditorDraftPersistence({
    workspace: projectId,
    fileName: editableText?.path ?? null,
    content: editableText?.content ?? '',
    revision: editableText?.revision ?? '',
    editor: draftAdapter,
    onSave,
    autoSaveEnabled: Boolean(autoSaveEnabled && editableText),
    autoSaveDelayMs,
    applyExternalContent,
  })

  useEffect(() => {
    const version = ++readVersionRef.current
    if (!selectedPath) {
      setDocument(null)
      draftRef.current = ''
      setDraftState('')
      setLoadError(null)
      setLoading(false)
      return
    }
    setLoading(true)
    setDocument(null)
    draftRef.current = ''
    setDraftState('')
    setLoadError(null)
    void readProjectFile(projectId, selectedPath)
      .then((next) => {
        if (readVersionRef.current !== version) return
        const nextText = next.kind === 'text' ? (next.content ?? '') : ''
        draftRef.current = nextText
        setDraftState(nextText)
        setExternalSyncVersion((v) => v + 1)
        setDocument(next)
        setLoadError(null)
      })
      .catch((cause) => {
        if (readVersionRef.current === version) setLoadError(cause instanceof Error ? cause.message : String(cause))
      })
      .finally(() => {
        if (readVersionRef.current === version) setLoading(false)
      })
  }, [projectId, selectedPath])

  const reload = useCallback(async () => {
    if (!selectedPath) return
    const version = ++readVersionRef.current
    try {
      const latest = await readProjectFile(projectId, selectedPath)
      if (readVersionRef.current !== version) return
      setLoadError(null)
      if (latest.kind !== 'text' || !latest.editable) {
        const nextText = latest.kind === 'text' ? (latest.content ?? '') : ''
        draftRef.current = nextText
        setDraftState(nextText)
        setExternalSyncVersion((v) => v + 1)
      }
      setDocument((cur) => {
        if (cur && cur.path === latest.path && cur.kind === latest.kind && cur.revision === latest.revision && cur.content === latest.content && cur.editable === latest.editable) {
          return cur
        }
        return latest
      })
    } catch (cause) {
      if (readVersionRef.current !== version) return
      if (cause instanceof APIError && cause.status === 404) {
        setDocument((cur) => (cur && cur.path === selectedPath ? { ...cur, revision: MISSING_WORKSPACE_REVISION } : cur))
        return
      }
      setLoadError(cause instanceof Error ? cause.message : String(cause))
      throw cause
    }
  }, [projectId, selectedPath])

  const flush = useCallback(async (force = false) => {
    if (!editableTextRef.current) return true
    if (force) return persistence.saveManual()
    return persistence.flushCurrentDraft()
  }, [persistence.flushCurrentDraft, persistence.saveManual])

  const retry = useCallback(() => persistence.saveManual(), [persistence.saveManual])

  const dirty = Boolean(editableText && (persistence.dirty || persistence.externalConflict || draft !== (editableText.content ?? '')))
  const status: AutosaveStatus = persistence.externalConflict || document?.revision === MISSING_WORKSPACE_REVISION
    ? 'blocked'
    : persistence.saveStatus === 'auto-saving' || persistence.saveStatus === 'manual-saving'
      ? 'saving'
      : persistence.saveStatus === 'error'
        ? 'error'
        : dirty
          ? 'pending'
          : 'saved'

  return {
    document,
    draft,
    loading,
    error: loadError,
    dirty,
    status,
    autoSaveError: persistence.saveError,
    externalConflict: persistence.externalConflict,
    externalConflictSaving: persistence.externalConflictSaving,
    externalSyncVersion,
    setDraft,
    flush,
    retry,
    reload,
    keepLocalVersion: persistence.keepLocalVersion,
    loadExternalVersion: persistence.loadExternalVersion,
  }
}
