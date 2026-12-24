export const MOBILE_PANES_CLOSE_EVENT = 'nova:mobile-close-panes'
export const MOBILE_NAVIGATION_OPEN_EVENT = 'nova:mobile-navigation-open'
export const MOBILE_PROJECT_OPEN_EVENT = 'nova:mobile-project-open'
export const MOBILE_WRITING_VIEW_EVENT = 'nova:mobile-writing-view'
export type MobileWritingView = 'editor' | 'agent'

const isMobileViewport = () => window.matchMedia('(max-width: 1023px)').matches

export function closeMobilePanes() {
  if (isMobileViewport()) window.dispatchEvent(new Event(MOBILE_PANES_CLOSE_EVENT))
}

export function showMobileWritingView(view: MobileWritingView) {
  if (isMobileViewport()) window.dispatchEvent(new CustomEvent(MOBILE_WRITING_VIEW_EVENT, { detail: view }))
}
