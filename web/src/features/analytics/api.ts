import { requestJSON } from '@/lib/api-client'

export interface AnalyticsPreferences { enabled: boolean; notice_seen: boolean; available: boolean }
export type AnalyticsFeature = 'writing' | 'game' | 'chat' | 'image' | 'library' | 'versions' | 'automation' | 'projects' | 'resources'
export type AnalyticsClientError = 'react_error' | 'window_error' | 'unhandled_rejection' | 'white_screen' | 'startup'
export const ANALYTICS_PREFERENCES_CHANGED = 'denova:analytics-preferences-changed'

const jsonHeaders = { 'Content-Type': 'application/json' }
const postAnalytics = (path: string, body: unknown) =>
  requestJSON(path, { suppressBackendUnavailableToast: true, method: 'POST', headers: jsonHeaders, body: JSON.stringify(body) })

export const fetchAnalyticsPreferences = () => requestJSON<AnalyticsPreferences>('/api/analytics')

export async function setAnalyticsEnabled(enabled: boolean) {
  const preferences = await requestJSON<AnalyticsPreferences>('/api/analytics', {
    method: 'PATCH', headers: jsonHeaders, body: JSON.stringify({ enabled }),
  })
  window.dispatchEvent(new CustomEvent(ANALYTICS_PREFERENCES_CHANGED, { detail: preferences }))
  return preferences
}

// Only a category or fixed failure kind is sent; content and diagnostics never cross this boundary.
export const recordActivity = (feature: AnalyticsFeature) => postAnalytics('/api/analytics/activity', { feature })
export const recordAppOpened = () => postAnalytics('/api/analytics/open', {})
export const reportClientError = (code: AnalyticsClientError) => postAnalytics('/api/analytics/error', { error_code: code })
