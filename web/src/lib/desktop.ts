import { fetch as nativeFetch } from '@mygo-plugins/fetch'
import type { UpdateStatus } from '@/features/settings/types'
import { prepareDesktopQuit, type DesktopQuitFlushResult } from '@/hooks/useAutoSave'

/** Optional shell capabilities. Business data and Agent operations always use HTTP API. */
export interface DesktopBridge {
  readonly platform: string
  readonly backendOrigin: string
  openMenu(id: 'application' | 'edit' | 'view', position: { x: number; y: number }): Promise<void>
  chooseDirectory(initialPath?: string): Promise<{ path: string; canceled: boolean }>
  changeDataDirectory(): Promise<void>
  setAppearance(appearance: { locale: 'en-US' | 'zh-CN'; theme: 'dark' | 'light' | 'system' }): Promise<void>
  updates: {
    status(): Promise<UpdateStatus>
    open(): Promise<void>
    preferences(): Promise<{ automaticChecks: boolean; automaticDownloads: boolean }>
    setPreferences(value: { automaticChecks: boolean; automaticDownloads: boolean }): Promise<void>
  }
}

declare global {
  interface Window {
    denovaDesktop?: DesktopBridge
    __denovaPrepareQuit?: (mode?: 'auto' | 'force') => Promise<DesktopQuitFlushResult>
  }
}

export const desktopBridge = (): DesktopBridge | undefined => window.denovaDesktop

/** Routes WKWebView `/api/` requests through native fetch so POST bodies and streaming are preserved. */
export function installDesktopFetch() {
  if (!desktopBridge()) return
  const webviewFetch = window.fetch.bind(window)
  window.fetch = (input, init) => {
    const url = new URL(input instanceof Request ? input.url : String(input), location.href)
    if (url.origin !== location.origin || !url.pathname.startsWith('/api/')) return webviewFetch(input, init)
    const target = `http://mygo.localhost${url.pathname}${url.search}`
    return nativeFetch(input instanceof Request ? new Request(target, input) : target, init)
  }
}

/** Exposes the unified draft-flush handshake invoked by the native desktop shell before shutdown. */
export function installDesktopQuitHandshake() {
  if (!desktopBridge()) return
  window.__denovaPrepareQuit = (mode = 'auto') => prepareDesktopQuit(mode)
}
