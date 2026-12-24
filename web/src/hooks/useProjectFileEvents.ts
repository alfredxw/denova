import { useEffect, useRef } from 'react'
import type { WorkspaceChangeEvent } from '@/features/changes/types'
import { subscribeProjectFileEvents } from '@/features/workspace-events/client'

type Consumer = (event: WorkspaceChangeEvent) => void | Promise<void>
const subscriptions = new Map<string, { consumers: Set<Consumer>; dispose: () => void }>()

/** Connects a mounted surface to the origin-wide Project event SharedWorker. */
export function useProjectFileEvents(projectId: string, onChange: Consumer) {
  const onChangeRef = useRef(onChange)
  onChangeRef.current = onChange
  useEffect(() => {
    if (!projectId) return
    let sub = subscriptions.get(projectId)
    if (!sub) {
      const consumers = new Set<Consumer>()
      sub = { consumers, dispose: () => {} }
      subscriptions.set(projectId, sub)
      try {
        sub.dispose = subscribeProjectFileEvents(projectId, async (event) => {
          window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail: event }))
          const results = await Promise.allSettled([...consumers].map((fn) => fn(event)))
          for (const r of results) if (r.status === 'rejected') console.error('[useProjectFileEvents.ts] Project event consumer failed', { projectId, error: r.reason })
        })
      } catch (error) { subscriptions.delete(projectId); throw error }
    }
    const consumer: Consumer = (event) => onChangeRef.current(event)
    sub.consumers.add(consumer)
    return () => {
      const cur = subscriptions.get(projectId)
      if (!cur) return
      cur.consumers.delete(consumer)
      if (cur.consumers.size === 0) { cur.dispose(); subscriptions.delete(projectId) }
    }
  }, [projectId])
}
