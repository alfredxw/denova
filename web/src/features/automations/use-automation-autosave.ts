import { useCallback, useEffect, useRef, useState } from 'react'
import type { AutosaveStatus } from '@/components/forms/autosave-status'
import { updateAutomation, type AutomationTask } from '@/lib/api'
import { automationTaskKey } from './automation-catalog'
import {
  automationTaskDraftSignature,
  automationTaskUpdate,
  normalizeAutomationTaskShape,
} from './automation-task-draft'

const AUTOSAVE_DELAY_MS = 600

interface AutomationAutosaveOptions {
  activeId: string
  creating: boolean
  draft: AutomationTask
  tasks: AutomationTask[]
  fallbackTarget: NonNullable<AutomationTask['target']>
  onSaved: (saved: AutomationTask, submitted: AutomationTask, submittedIsCurrent: boolean) => void
  onError: (error: unknown) => void
}

/** Debounced last-write-wins autosave for an existing automation task definition. */
export function useAutomationAutosave({
  activeId,
  creating,
  draft,
  tasks,
  fallbackTarget,
  onSaved,
  onError,
}: AutomationAutosaveOptions) {
  const [status, setStatus] = useState<AutosaveStatus>('saved')
  const [error, setError] = useState<string | null>(null)

  const activeIdRef = useRef(activeId)
  const creatingRef = useRef(creating)
  const draftRef = useRef(draft)
  const fallbackTargetRef = useRef(fallbackTarget)
  const onSavedRef = useRef(onSaved)
  const onErrorRef = useRef(onError)
  const savedSignatureRef = useRef('')
  const timerRef = useRef<number | null>(null)
  const inFlightRef = useRef<Promise<boolean> | null>(null)

  activeIdRef.current = activeId
  creatingRef.current = creating
  draftRef.current = draft
  fallbackTargetRef.current = fallbackTarget
  onSavedRef.current = onSaved
  onErrorRef.current = onError

  const clearTimer = useCallback(() => {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current)
      timerRef.current = null
    }
  }, [])

  // Reset the baseline signature whenever the selected task changes.
  useEffect(() => {
    clearTimer()
    setError(null)
    if (!activeId || creating) {
      savedSignatureRef.current = ''
      setStatus('saved')
      return
    }
    const baseline = tasks.find((task) => automationTaskKey(task) === activeId)
    savedSignatureRef.current = baseline ? automationTaskDraftSignature(baseline) : automationTaskDraftSignature(draftRef.current)
    setStatus('saved')
  }, [activeId, clearTimer, creating])

  const persistCurrent = useCallback(async (): Promise<boolean> => {
    clearTimer()
    const id = activeIdRef.current
    if (!id || creatingRef.current) return true
    const submitted = draftRef.current
    const signature = automationTaskDraftSignature(submitted)
    if (signature === savedSignatureRef.current) {
      setStatus('saved')
      return true
    }

    setStatus('saving')
    setError(null)
    const run = (async () => {
      try {
        const saved = await updateAutomation(id, automationTaskUpdate(submitted))
        const target = submitted.target?.kind ? submitted.target : fallbackTargetRef.current
        const normalized = normalizeAutomationTaskShape(saved, target)
        savedSignatureRef.current = signature
        const currentSig = automationTaskDraftSignature(draftRef.current)
        const submittedIsCurrent = currentSig === signature
        setStatus(submittedIsCurrent ? 'saved' : 'pending')
        onSavedRef.current(normalized, submitted, submittedIsCurrent)
        return true
      } catch (cause) {
        const message = cause instanceof Error ? cause.message : String(cause)
        setError(message)
        setStatus('error')
        onErrorRef.current(cause)
        return false
      } finally {
        inFlightRef.current = null
      }
    })()

    inFlightRef.current = run
    return run
  }, [clearTimer])

  const draftSignature = activeId && !creating ? automationTaskDraftSignature(draft) : ''

  useEffect(() => {
    if (!activeId || creating) return
    if (draftSignature === savedSignatureRef.current) {
      clearTimer()
      if (!inFlightRef.current) setStatus('saved')
      return
    }
    setStatus('pending')
    clearTimer()
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null
      void persistCurrent()
    }, AUTOSAVE_DELAY_MS)
    return clearTimer
  }, [activeId, clearTimer, creating, draftSignature, persistCurrent])

  const flush = useCallback(async (): Promise<boolean> => {
    if (inFlightRef.current) {
      const ok = await inFlightRef.current
      if (!ok) return false
    }
    return persistCurrent()
  }, [persistCurrent])

  return {
    status,
    error,
    flush,
  }
}
