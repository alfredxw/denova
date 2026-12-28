import { installDesktopFetch, installDesktopQuitHandshake } from './lib/desktop'
import { StrictMode, Suspense, useEffect } from 'react'
import loadable from '@loadable/component'
import { createRoot } from 'react-dom/client'
import { QueryClientProvider } from '@tanstack/react-query'
import { ThemeProvider, useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import { ensureLocaleLoaded, getResolvedLocale, setConfiguredLocale } from '@/i18n'
import './index.css'
import './mobile.css'
import './desktop.css'
import { LoadingState } from '@/components/common/LoadingState'
import { DesktopFrame } from '@/components/layout/DesktopFrame'
import { RuntimeErrorBoundary } from '@/components/RuntimeErrorBoundary'
import { Toaster } from '@/components/ui/sonner'
import { TooltipProvider } from '@/components/ui/tooltip'
import { AgentApprovalProvider } from '@/features/agent-approval/AgentApprovalProvider'
import { RemoteAccessGate } from '@/features/remote-access/RemoteAccessGate'
import { remoteAccessQuery } from '@/features/remote-access/api'
import { fetchSettings } from '@/features/settings/api'
import { applyFontSettings, fontSettingsFromEffective } from '@/features/settings/font-variables'
import { queryClient } from '@/lib/query-client'
import { installGlobalRuntimeLoggers, recordRuntimeLog, scheduleWhiteScreenCheck } from '@/lib/runtimeLog'

const App = loadable(() => import('./App'), { fallback: <AppLoadingState /> })
App.preload()
installGlobalRuntimeLoggers()
installDesktopFetch()
installDesktopQuitHandshake()
if (window.denovaDesktop) document.documentElement.dataset.desktopPlatform = window.denovaDesktop.platform

const root = document.getElementById('root')
if (!root) {
  recordRuntimeLog({ type: 'startup', message: 'Frontend bootstrap failed', reason: 'Missing root element' })
  throw new Error('Root element not found')
}

// Start authentication status probe in parallel with locale & App chunk loading
// so cold boot avoids waiting for locale JS before discovering auth state.
void queryClient.prefetchQuery(remoteAccessQuery)

void ensureLocaleLoaded(getResolvedLocale())
  .catch((error) => console.error('[startup] Failed to load initial locale catalog', error))
  .finally(() => {
    createRoot(root).render(
      <StrictMode>
        <QueryClientProvider client={queryClient}>
          <ThemeProvider attribute="data-theme" defaultTheme="dark" enableSystem themes={['light', 'dark']}>
            <TooltipProvider>
              <DesktopFrame>
                <RuntimeErrorBoundary>
                  <RemoteAccessGate><AuthenticatedApp /></RemoteAccessGate>
                  <Toaster richColors closeButton />
                </RuntimeErrorBoundary>
              </DesktopFrame>
            </TooltipProvider>
          </ThemeProvider>
        </QueryClientProvider>
      </StrictMode>,
    )
    scheduleWhiteScreenCheck(root)
  })

function AuthenticatedApp() {
  const { i18n } = useTranslation()
  const { resolvedTheme } = useTheme()
  useEffect(() => {
    void fetchSettings()
      .then((settings) => { setConfiguredLocale(settings?.effective?.language); applyFontSettings(fontSettingsFromEffective(settings?.effective)) })
      .catch((error) => console.warn('[startup] Failed to preload UI settings; using local cache or browser defaults', error))
  }, [])
  useEffect(() => {
    if (!window.denovaDesktop) return
    void window.denovaDesktop.setAppearance({ locale: i18n.language === 'zh-CN' ? 'zh-CN' : 'en-US', theme: resolvedTheme === 'light' ? 'light' : 'dark' })
      .catch((error) => console.warn('[desktop] appearance sync failed', error))
  }, [i18n.language, resolvedTheme])
  return <Suspense fallback={<AppLoadingState />}><AgentApprovalProvider><App /></AgentApprovalProvider></Suspense>
}

function AppLoadingState() {
  const { t } = useTranslation()
  return <LoadingState data-nova-app-shell="true" label={t('remoteAccess.connecting')} />
}
