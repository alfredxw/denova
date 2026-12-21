import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { AutosaveStatus } from '@/components/forms/autosave-status'
import { registerDirtyDraftGuard, useAutoSave } from '@/hooks/useAutoSave'
import { readProjectFile, saveProjectFile, type ProjectFileDocument } from '@/lib/api-client/project-files'
import { rebaseText, rebaseTextWithRecovery } from '@/lib/three-way-rebase'

interface ProjectFileDraft { id: string; content: string; updated_at?: string }

/** Serializes edits, CAS conflicts, and external rebases for one selected project file. */
export function useProjectFileEditor({ projectId, selectedPath, autoSaveEnabled, autoSaveDelayMs, onSaved }: {
  projectId: string; selectedPath: string | null; autoSaveEnabled: boolean; autoSaveDelayMs: number; onSaved?: (path: string) => void | Promise<void>
}) {
  const [document, setDocument] = useState<ProjectFileDocument | null>(null)
  const [draft, setDraft] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const readVersionRef = useRef(0)

  const dirty = Boolean(document?.kind === 'text' && draft !== (document.content ?? ''))
  const editableText = document?.kind === 'text' && document.editable ? document : null
  const autosaveDraft = useMemo<ProjectFileDraft | null>(() => (editableText ? { id: editableText.path, content: draft, updated_at: editableText.revision } : null), [editableText, draft])
  const baselineDraft = useMemo<ProjectFileDraft | null>(() => (editableText ? { id: editableText.path, content: editableText.content ?? '', updated_at: editableText.revision } : null), [editableText])

  const autosave = useAutoSave<ProjectFileDraft>({
    draft: autosaveDraft, baseline: baselineDraft, active: Boolean(autoSaveEnabled && autosaveDraft && dirty && !loading),
    scopeKey: `${projectId}\u0000${selectedPath || ''}`, delayMs: autoSaveDelayMs,
    baselineFromSaved: (saved) => saved, signature: (v) => v.content ?? '',
    save: async (path, payload, baseRev) => ({ ...payload, updated_at: (await saveProjectFile(projectId, path, payload.content, baseRev || '')).revision }),
    rebase: {
      kind: 'text', resource: 'project_file', scope: projectId,
      loadLatest: async (submitted) => {
        const latest = await readProjectFile(projectId, submitted.id)
        return latest.kind === 'text' && latest.editable ? { value: { ...submitted, content: latest.content ?? '', updated_at: latest.revision }, revision: latest.revision } : null
      },
    },
    onSaved: (saved, _mode, submitted) => {
      setDocument((cur) => (cur?.path === saved.id ? { ...cur, content: saved.content, revision: saved.updated_at || cur.revision } : cur))
      setDraft((cur) => (cur === submitted.content ? saved.content : rebaseText(submitted.content, cur, saved.content)))
      setError(null)
      void onSaved?.(saved.id)
    },
    onAutoSaveError: (cause) => console.error('[features/files/use-project-file-editor.ts] autosave failed', { projectId, path: selectedPath, cause }),
  })

  const stateRef = useRef({ document, draft, dirty, status: autosave.status, autoSaveEnabled })
  stateRef.current = { document, draft, dirty, status: autosave.status, autoSaveEnabled }
  const applyDocument = (next: ProjectFileDocument | null, nextDraft = next?.content ?? '') => { setDocument(next); setDraft(nextDraft); setError(null) }

  useEffect(() => {
    const version = ++readVersionRef.current
    if (!selectedPath) { applyDocument(null, ''); setLoading(false); return }
    setLoading(true); applyDocument(null, '')
    void readProjectFile(projectId, selectedPath)
      .then((next) => { if (readVersionRef.current === version) applyDocument(next) })
      .catch((cause) => { if (readVersionRef.current === version) setError(cause instanceof Error ? cause.message : String(cause)) })
      .finally(() => { if (readVersionRef.current === version) setLoading(false) })
  }, [projectId, selectedPath])

  const reload = useCallback(async () => {
    if (!selectedPath) return
    const current = stateRef.current.document, version = ++readVersionRef.current
    try {
      const latest = await readProjectFile(projectId, selectedPath)
      if (readVersionRef.current !== version) return
      if (!current || current.path !== selectedPath || latest.kind !== 'text' || current.kind !== 'text') { applyDocument(latest); return }
      if (latest.revision === current.revision) return
      const merged = await rebaseTextWithRecovery({
        resource: 'project_file', scope: projectId, id: selectedPath,
        baseline: { revision: current.revision, value: current.content ?? '' },
        local: { revision: current.revision, value: stateRef.current.draft },
        external: { revision: latest.revision, value: latest.content ?? '' },
      })
      if (readVersionRef.current === version) applyDocument(latest, merged)
    } catch (cause) {
      if (readVersionRef.current === version) setError(cause instanceof Error ? cause.message : String(cause))
      throw cause
    }
  }, [projectId, selectedPath])

  const flush = useCallback(async (force = false) => {
    const { document: doc, dirty: isDirty, status: saveStatus } = stateRef.current
    if (!doc || doc.kind !== 'text' || !doc.editable) return true
    try {
      if (!isDirty && saveStatus !== 'saving') { autosave.cancelPending(); setError(null); return true }
      const pending = autosave.flushPending()
      if (pending) await pending
      else if (force || isDirty || saveStatus === 'error') await autosave.saveNow('manual')
      setError(null)
      return true
    } catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)); return false }
  }, [autosave.cancelPending, autosave.flushPending, autosave.saveNow])

  useEffect(() => {
    if (!projectId || !selectedPath) return
    return registerDirtyDraftGuard({
      workspace: projectId, fileName: selectedPath,
      hasUnsavedChanges: () => {
        const { document: doc, dirty: isDirty, status: s } = stateRef.current
        return Boolean(doc?.kind === 'text' && doc.editable && (isDirty || s === 'saving' || s === 'error'))
      },
      quitState: () => {
        const { document: doc, dirty: isDirty, status: s, autoSaveEnabled } = stateRef.current
        if (!doc || doc.kind !== 'text' || !doc.editable || (!isDirty && s !== 'saving' && s !== 'error')) return 'clean'
        return autoSaveEnabled ? 'auto' : 'manual'
      },
      flush: () => flush(false),
      flushOnHide: () => (stateRef.current.autoSaveEnabled ? flush(false) : Promise.resolve(true)),
      discard: () => {
        autosave.cancelPending()
        const cleanContent = stateRef.current.document?.content ?? ''
        stateRef.current.draft = cleanContent
        stateRef.current.dirty = false
        setDraft(cleanContent)
        setError(null)
      },
    })
  }, [autosave.cancelPending, flush, projectId, selectedPath])

  const status: AutosaveStatus = dirty && autosave.status === 'saved' ? 'pending' : autosave.status
  return { document, draft, loading, error, dirty, status, autoSaveError: autosave.error, setDraft, flush, retry: autosave.retry, reload }
}
