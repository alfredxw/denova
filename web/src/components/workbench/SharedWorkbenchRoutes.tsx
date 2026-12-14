import { memo, type ComponentProps } from 'react'
import loadable from '@loadable/component'
import type { ResourceTarget } from '@/lib/api'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import type { AgentChatRoute as AgentChatRouteComponent } from '@/features/agent-chat/AgentChatRoute'
import type { HomeView as HomeViewComponent } from '@/components/Home/HomeView'
import type { AutomationsView as AutomationsViewComponent } from '@/features/automations/AutomationsView'
import type { InteractiveLayout as InteractiveLayoutComponent } from '@/features/interactive/components/InteractiveLayout'
import type { SettingPanel as SettingPanelComponent } from '@/features/interactive/components/SettingPanel'
import type { PluginPageWorkspace as PluginPageWorkspaceComponent } from '@/features/platform/PluginPageWorkspace'
import type { VersionPanel as VersionPanelComponent } from '@/components/Versions/VersionPanel'
import { RetainedWorkbenchRouteLayer, WorkbenchRouteLayer, workbenchLoadingOptions, type WorkbenchRouteId, type WorkbenchRoutePresentation } from './WorkbenchRouteHost'

const HomeView = memo(loadable(() => import('@/components/Home/HomeView').then((m) => ({ default: m.HomeView })), workbenchLoadingOptions))
const ResourceCenterView = memo(loadable(() => import('@/features/market/ResourceCenterView').then((m) => ({ default: m.ResourceCenterView })), workbenchLoadingOptions))
const AgentsView = memo(loadable(() => import('@/features/agents/AgentsView').then((m) => ({ default: m.AgentsView })), workbenchLoadingOptions))
const AutomationsView = memo(loadable(() => import('@/features/automations/AutomationsView').then((m) => ({ default: m.AutomationsView })), workbenchLoadingOptions))
const SkillsView = memo(loadable(() => import('@/features/skills/SkillsView').then((m) => ({ default: m.SkillsView })), workbenchLoadingOptions))
const SettingsView = memo(loadable(() => import('@/features/settings/SettingsView').then((m) => ({ default: m.SettingsView })), workbenchLoadingOptions))
const TrajectoryPage = memo(loadable(() => import('@/features/trajectory/TrajectoryPage').then((m) => ({ default: m.TrajectoryPage })), workbenchLoadingOptions))
const StatisticsPage = memo(loadable(() => import('@/features/statistics/StatisticsPage').then((m) => ({ default: m.StatisticsPage })), workbenchLoadingOptions))
const AgentChatRoute = memo(loadable(() => import('@/features/agent-chat/AgentChatRoute').then((m) => ({ default: m.AgentChatRoute })), workbenchLoadingOptions))
const PluginPageWorkspace = memo(loadable(() => import('@/features/platform/PluginPageWorkspace').then((m) => ({ default: m.PluginPageWorkspace })), workbenchLoadingOptions))
const InteractiveLayout = memo(loadable(() => import('@/features/interactive/components/InteractiveLayout').then((m) => ({ default: m.InteractiveLayout })), workbenchLoadingOptions))
const SettingPanel = memo(loadable(() => import('@/features/interactive/components/SettingPanel').then((m) => ({ default: m.SettingPanel })), workbenchLoadingOptions))
const VersionPanel = memo(loadable(() => import('@/components/Versions/VersionPanel').then((m) => ({ default: m.VersionPanel })), workbenchLoadingOptions))

interface SharedWorkbenchRoutesProps {
  route: WorkbenchRouteId
  isMounted: WorkbenchRoutePresentation['isMounted']
  loadingLabel: string
  resourceTarget: ResourceTarget
  toolNavigationIntent: ToolNavigationIntent | null
  interactive: ComponentProps<typeof InteractiveLayoutComponent>
  versions: ComponentProps<typeof VersionPanelComponent>
  lore: ComponentProps<typeof SettingPanelComponent>
  presets: ComponentProps<typeof SettingPanelComponent>
  plugin: ComponentProps<typeof PluginPageWorkspaceComponent>
  home: ComponentProps<typeof HomeViewComponent>
  automations: ComponentProps<typeof AutomationsViewComponent>
  agentChat: ComponentProps<typeof AgentChatRouteComponent> & { retentionKey: string }
}

/** Renders all lazy non-writing workbench routes with retained mounting. */
export function SharedWorkbenchRoutes({
  route, isMounted, loadingLabel, resourceTarget, toolNavigationIntent,
  interactive, versions, lore, presets, plugin, home, automations, agentChat,
}: SharedWorkbenchRoutesProps) {
  const retentionKey = resourceTarget.kind === 'project' ? resourceTarget.projectId : 'global'
  const { retentionKey: agentChatRetentionKey, ...agentChatProps } = agentChat
  return (
    <>
      {isMounted('interactive') ? (
        <WorkbenchRouteLayer visible={route === 'interactive'} loadingLabel={loadingLabel}>
          <InteractiveLayout {...interactive} />
        </WorkbenchRouteLayer>
      ) : null}
      {isMounted('versions') ? (
        <WorkbenchRouteLayer visible={route === 'versions'} loadingLabel={loadingLabel}>
          <VersionPanel {...versions} />
        </WorkbenchRouteLayer>
      ) : null}
      {isMounted('lore') ? (
        <WorkbenchRouteLayer visible={route === 'lore'} loadingLabel={loadingLabel}>
          <SettingPanel {...lore} />
        </WorkbenchRouteLayer>
      ) : null}
      {isMounted('presets') ? (
        <WorkbenchRouteLayer visible={route === 'presets'} loadingLabel={loadingLabel}>
          <SettingPanel {...presets} />
        </WorkbenchRouteLayer>
      ) : null}
      {isMounted('plugin') ? (
        <WorkbenchRouteLayer visible={route === 'plugin'} loadingLabel={loadingLabel}>
          <PluginPageWorkspace {...plugin} />
        </WorkbenchRouteLayer>
      ) : null}
      {isMounted('market') ? (
        <RetainedWorkbenchRouteLayer visible={route === 'market'} loadingLabel={loadingLabel} retentionKey={retentionKey}>
          <ResourceCenterView projectID={resourceTarget.kind === 'project' ? resourceTarget.projectId : undefined} visible={route === 'market'} />
        </RetainedWorkbenchRouteLayer>
      ) : null}
      {isMounted('books') ? (
        <RetainedWorkbenchRouteLayer visible={route === 'books'} loadingLabel={loadingLabel} retentionKey={home.workspace}>
          <HomeView {...home} />
        </RetainedWorkbenchRouteLayer>
      ) : null}
      {isMounted('skills') ? (
        <RetainedWorkbenchRouteLayer visible={route === 'skills'} loadingLabel={loadingLabel} retentionKey={retentionKey}>
          <SkillsView target={resourceTarget} toolNavigationIntent={toolNavigationIntent} />
        </RetainedWorkbenchRouteLayer>
      ) : null}
      {isMounted('agents') ? (
        <RetainedWorkbenchRouteLayer visible={route === 'agents'} loadingLabel={loadingLabel} retentionKey={retentionKey}>
          <AgentsView target={resourceTarget} toolNavigationIntent={toolNavigationIntent} />
        </RetainedWorkbenchRouteLayer>
      ) : null}
      {isMounted('automations') ? (
        <RetainedWorkbenchRouteLayer visible={route === 'automations'} loadingLabel={loadingLabel} retentionKey={retentionKey}>
          <AutomationsView {...automations} />
        </RetainedWorkbenchRouteLayer>
      ) : null}
      {isMounted('trajectory') ? (
        <RetainedWorkbenchRouteLayer visible={route === 'trajectory'} loadingLabel={loadingLabel}>
          <TrajectoryPage />
        </RetainedWorkbenchRouteLayer>
      ) : null}
      {isMounted('statistics') ? (
        <RetainedWorkbenchRouteLayer visible={route === 'statistics'} loadingLabel={loadingLabel}>
          <StatisticsPage visible={route === 'statistics'} />
        </RetainedWorkbenchRouteLayer>
      ) : null}
      {isMounted('settings') ? (
        <RetainedWorkbenchRouteLayer visible={route === 'settings'} loadingLabel={loadingLabel}>
          <SettingsView visible={route === 'settings'} />
        </RetainedWorkbenchRouteLayer>
      ) : null}
      {isMounted('agentchat') ? (
        <RetainedWorkbenchRouteLayer visible={route === 'agentchat'} loadingLabel={loadingLabel} retentionKey={agentChatRetentionKey}>
          <AgentChatRoute {...agentChatProps} />
        </RetainedWorkbenchRouteLayer>
      ) : null}
    </>
  )
}
