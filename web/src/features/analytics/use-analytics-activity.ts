import { useEffect } from 'react'
import { useInteractiveStore } from '@/features/interactive/stores/interactive-store'
import { useWorkspaceStore } from '@/stores/workspace-store'
import { ANALYTICS_PREFERENCES_CHANGED, fetchAnalyticsPreferences, recordActivity, type AnalyticsFeature, type AnalyticsPreferences } from './api'

const ROUTE_FEATURES: Readonly<Record<string, AnalyticsFeature>> = {
  ide: 'writing', interactive: 'game', agentchat: 'chat', lore: 'library',
  versions: 'versions', automations: 'automation', books: 'projects', market: 'resources',
}

/** Focused reading is a category-only milestone, not an input-event recorder. */
export function useAnalyticsActivity(blocked: boolean, hasWritingContent: boolean) {
  const mode = useWorkspaceStore(s => s.mode)
  const hasGameContent = useInteractiveStore(s => (s.snapshot?.turns.length ?? 0) > 0)

  useEffect(() => {
    const feature = ROUTE_FEATURES[mode]
    if (!feature || blocked || (mode === 'ide' && !hasWritingContent) || (mode === 'interactive' && !hasGameContent)) return
    let active = true, enabled = false, recorded = false, remaining = 30_000, started = 0
    let timer: ReturnType<typeof setTimeout> | undefined
    const pause = () => {
      if (timer === undefined) return
      clearTimeout(timer); timer = undefined
      remaining = Math.max(0, remaining - (performance.now() - started))
    }
    const resume = () => {
      pause()
      if (!active || !enabled || recorded || document.visibilityState !== 'visible' || !document.hasFocus()) return
      started = performance.now()
      timer = setTimeout(() => {
        timer = undefined; recorded = true
        void recordActivity(feature).catch(cause => console.warn('[analytics] Failed to record a reading milestone', cause))
      }, remaining)
    }
    const apply = (prefs: AnalyticsPreferences) => {
      enabled = prefs.available && prefs.enabled && prefs.notice_seen
      if (!enabled) { pause(); remaining = 30_000; recorded = false }
      resume()
    }
    const onChange = (e: Event) => apply((e as CustomEvent<AnalyticsPreferences>).detail)
    void fetchAnalyticsPreferences().then(v => { if (active) apply(v) }).catch(cause => console.warn('[analytics] Failed to load activity preferences', cause))
    const listeners: Array<[EventTarget, string, EventListener]> = [
      [window, ANALYTICS_PREFERENCES_CHANGED, onChange], [document, 'visibilitychange', resume],
      [window, 'focus', resume], [window, 'blur', pause],
    ]
    listeners.forEach(([t, ev, fn]) => t.addEventListener(ev, fn))
    return () => { active = false; pause(); listeners.forEach(([t, ev, fn]) => t.removeEventListener(ev, fn)) }
  }, [mode, blocked, hasWritingContent, hasGameContent])
}
