import { memo, Suspense, useDeferredValue, useEffect, useMemo, useState, type ComponentType, type ReactNode } from 'react'
import loadable from '@loadable/component'
import { useTranslation } from 'react-i18next'
import { LoadingState } from '@/components/common/LoadingState'
import { MobileWorkspaceHeaderScope } from '@/components/layout/mobile-workspace-header'
import { isPluginPageRoute, type RightPanel, type WorkspaceMode } from '@/stores/workspace-store'
import type { WorkbenchPresentedLayout } from './WorkbenchShell'

function WorkbenchLoadingState() {
  const { t } = useTranslation()
  return <LoadingState label={t('router.loading')} className="h-full min-h-0" />
}

export const workbenchLoadingOptions = { fallback: <WorkbenchLoadingState /> }
export const lazyWorkbenchView = <P extends object>(loader: () => Promise<ComponentType<P>>) =>
  memo(loadable(() => loader().then((c) => ({ default: c })), workbenchLoadingOptions))

export type WorkbenchRouteId =
  | 'plugin' | 'market' | 'settings' | 'skills' | 'agents' | 'automations' | 'agentchat'
  | 'trajectory' | 'statistics' | 'books' | 'interactive' | 'versions' | 'lore' | 'presets' | 'ide-writing'

export interface WorkbenchRoutePresentation {
  route: WorkbenchRouteId; rightPanel: RightPanel; layout: WorkbenchPresentedLayout; isMounted: (route: WorkbenchRouteId) => boolean
}

export const selectWorkbenchRoute = ({ mode, settingsOpen }: { mode: WorkspaceMode; rightPanel: RightPanel; settingsOpen: boolean }): WorkbenchRouteId =>
  settingsOpen ? 'settings' : isPluginPageRoute(mode) ? 'plugin' : mode === 'ide' ? 'ide-writing' : mode

/** Owns route selection, deferred presentation, and retained mounting for heavy routes. */
export function useWorkbenchRouteHost(selection: { mode: WorkspaceMode; rightPanel: RightPanel; settingsOpen: boolean }): WorkbenchRoutePresentation {
  const selectedRoute = selectWorkbenchRoute(selection)
  const presented = useDeferredValue(useMemo(() => ({ route: selectedRoute, rightPanel: selection.rightPanel }), [selection.rightPanel, selectedRoute]))
  const [mountedRoutes, setMountedRoutes] = useState<ReadonlySet<WorkbenchRouteId>>(() => new Set(['ide-writing', selectedRoute]))
  const renderedRoutes = useMemo(() => (mountedRoutes.has(presented.route) ? mountedRoutes : new Set([...mountedRoutes, presented.route])), [mountedRoutes, presented.route])

  useEffect(() => { setMountedRoutes((cur) => (cur.has(presented.route) ? cur : new Set([...cur, presented.route]))) }, [presented.route])

  return useMemo(() => ({
    route: presented.route,
    rightPanel: presented.rightPanel,
    layout: presented.route === 'ide-writing' ? 'writing' : presented.route === 'interactive' ? 'interactive' : 'full',
    isMounted: (route: WorkbenchRouteId) => renderedRoutes.has(route),
  }), [presented, renderedRoutes])
}

export function WorkbenchRouteLayer({ visible, loadingLabel, children }: { visible: boolean; loadingLabel: string; children: ReactNode; retentionKey?: string }) {
  return (
    <section hidden={!visible} aria-hidden={!visible} className="absolute inset-0 flex min-h-0 flex-col">
      <MobileWorkspaceHeaderScope visible={visible}>
        <Suspense fallback={<LoadingState label={loadingLabel} className="h-full min-h-0" />}>{children}</Suspense>
      </MobileWorkspaceHeaderScope>
    </section>
  )
}

export const RetainedWorkbenchRouteLayer = memo(WorkbenchRouteLayer, (prev, next) =>
  !prev.visible && !next.visible && prev.retentionKey === next.retentionKey && prev.loadingLabel === next.loadingLabel)
