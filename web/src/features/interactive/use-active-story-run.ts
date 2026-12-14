import { useEffect, useRef } from 'react'
import { isKnownAgentCommandOutcome } from '@/lib/agent-command'
import { getActiveInteractiveChat, type ActiveInteractiveChat } from './api'
import {
  isStoryStageProjectionRefreshError,
  storyStageProjectionFingerprint,
  waitForStoryStageReconnect,
} from './components/story-stage/story-stage-recovery-transport'

interface ActiveStoryRunRecoveryOptions {
  stageKey: string
  storyId: string
  branchId: string
  isStreaming: () => boolean
  onResume: (active: ActiveInteractiveChat, controller: AbortController, isDisposed: () => boolean) => Promise<void>
  onProject: (active: ActiveInteractiveChat) => void
  onDetach: () => void
}

const stageAbortControllers = new Map<string, AbortController>()
const stageResumeClaims = new Map<string, symbol>()
const STORY_RECOVERY_READY_EVENT = 'nova:interactive-agent-recovery-ready'

/** Owns only the view subscription; the backend task stays alive across unmounts. */
export function useActiveStoryRunRecovery({ stageKey, storyId, branchId, isStreaming, onResume, onProject, onDetach }: ActiveStoryRunRecoveryOptions) {
  const callbacksRef = useRef({ isStreaming, onResume, onProject, onDetach })
  callbacksRef.current = { isStreaming, onResume, onProject, onDetach }

  useEffect(() => {
    if (!storyId || callbacksRef.current.isStreaming() || stageResumeClaims.has(stageKey)) return
    const claim = Symbol(stageKey)
    stageResumeClaims.set(stageKey, claim)
    let disposed = false
    const abortController = new AbortController()
    let observationRegistered = false
    let lastImmediateRetry = ''
    let retryAttempt = 0
    const wakeup = {
      name: STORY_RECOVERY_READY_EVENT,
      match: (event: Event) => (event as CustomEvent<{ stageKey?: string }>).detail?.stageKey === stageKey,
    }

    // Defer one microtask so React Strict Mode's probe settles before claiming an SSE stream.
    void Promise.resolve().then(async () => {
      if (disposed || callbacksRef.current.isStreaming()) return
      while (!disposed && !abortController.signal.aborted) {
        let projectionFingerprint = ''
        try {
          const active = await getActiveInteractiveChat(storyId, branchId)
          projectionFingerprint = storyStageProjectionFingerprint(active)
          if (disposed) return
          retryAttempt = 0
          callbacksRef.current.onProject(active)
          if (!isObservableInteractiveRuntime(active)) return
          if (!observationRegistered) {
            observationRegistered = true
            registerStoryRunAbortController(stageKey, abortController)
          }
          await callbacksRef.current.onResume(active, abortController, () => disposed)
          return
        } catch (error) {
          if (disposed || abortController.signal.aborted) return
          console.error('[use-active-story-run.ts] failed to recover game Agent observation', error)
          if (isStoryStageProjectionRefreshError(error) && projectionFingerprint && projectionFingerprint !== lastImmediateRetry) {
            lastImmediateRetry = projectionFingerprint
            continue
          }
          if (isKnownAgentCommandOutcome(error)) return
          await waitForStoryStageReconnect(abortController.signal, () => disposed, retryAttempt, wakeup)
          retryAttempt += 1
        }
      }
    }).catch((error) => {
      if (!disposed && !abortController.signal.aborted) console.error('[use-active-story-run.ts] game Agent recovery loop failed', error)
    }).finally(() => {
      if (stageResumeClaims.get(stageKey) === claim) stageResumeClaims.delete(stageKey)
    })

    return () => {
      disposed = true
      abortController.abort()
      if (observationRegistered && clearStoryRunAbortController(stageKey, abortController)) callbacksRef.current.onDetach()
      if (stageResumeClaims.get(stageKey) === claim) stageResumeClaims.delete(stageKey)
    }
  }, [branchId, stageKey, storyId])
}

function isObservableInteractiveRuntime(active: ActiveInteractiveChat) {
  if (active.phase === 'suspended') return false
  if (active.active && active.task_id?.trim()) return true
  if (active.stream_attached && active.runtime_recoverable && active.task_id?.trim()) return true
  return Boolean(active.runtime_recoverable && active.recovery_actions?.length)
}

/** Wake the current projection loop after an explicit recovery action creates a task. */
export function wakeStoryRunRecovery(stageKey: string) {
  window.dispatchEvent(new CustomEvent(STORY_RECOVERY_READY_EVENT, { detail: { stageKey } }))
}

export function registerStoryRunAbortController(stageKey: string, controller: AbortController) {
  stageAbortControllers.set(stageKey, controller)
}

export function clearStoryRunAbortController(stageKey: string, controller: AbortController) {
  if (stageAbortControllers.get(stageKey) !== controller) return false
  stageAbortControllers.delete(stageKey)
  return true
}

export function abortStoryRunStream(stageKey: string) {
  stageAbortControllers.get(stageKey)?.abort()
}
