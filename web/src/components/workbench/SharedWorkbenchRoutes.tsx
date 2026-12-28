import type { ComponentProps, ReactNode } from 'react'
import type { ResourceTarget } from '@/lib/api'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import type { AgentChatRoute as AgentChatRouteComponent } from '@/features/agent-chat/AgentChatRoute'
import type { HomeView as HomeViewComponent } from '@/components/Home/HomeView'
import type { AutomationsView as AutomationsViewComponent } from '@/features/automations/AutomationsView'
import type { InteractiveLayout as InteractiveLayoutComponent } from '@/features/interactive/components/InteractiveLayout'
import type { LoreSettingPanel as LoreSettingPanelComponent } from '@/features/interactive/components/SettingPanel'
import type { PresetSettingsPanel as PresetSettingsPanelComponent } from '@/features/interactive/components/setting-panel/PresetSettingsPanel'
import type { PluginPageWorkspace as PluginPageWorkspaceComponent } from '@/features/platform/PluginPageWorkspace'
import type { VersionPanel as VersionPanelComponent } from '@/components/Versions/VersionPanel'
import { lazyWorkbenchView, RetainedWorkbenchRouteLayer, WorkbenchRouteLayer, type WorkbenchRouteId, type WorkbenchRoutePresentation } from './WorkbenchRouteHost'

const HomeView = lazyWorkbenchView(() => import('@/components/Home/HomeView').then((m) => m.HomeView))
const ResourceCenterView = lazyWorkbenchView(() => import('@/features/market/ResourceCenterView').then((m) => m.ResourceCenterView))
const AgentsView = lazyWorkbenchView(() => import('@/features/agents/AgentsView').then((m) => m.AgentsView))
const AutomationsView = lazyWorkbenchView(() => import('@/features/automations/AutomationsView').then((m) => m.AutomationsView))
const SkillsView = lazyWorkbenchView(() => import('@/features/skills/SkillsView').then((m) => m.SkillsView))
const SettingsView = lazyWorkbenchView(() => import('@/features/settings/SettingsView').then((m) => m.SettingsView))
const TrajectoryPage = lazyWorkbenchView(() => import('@/features/trajectory/TrajectoryPage').then((m) => m.TrajectoryPage))
const StatisticsPage = lazyWorkbenchView(() => import('@/features/statistics/StatisticsPage').then((m) => m.StatisticsPage))
const AgentChatRoute = lazyWorkbenchView(() => import('@/features/agent-chat/AgentChatRoute').then((m) => m.AgentChatRoute))
const PluginPageWorkspace = lazyWorkbenchView(() => import('@/features/platform/PluginPageWorkspace').then((m) => m.PluginPageWorkspace))
const InteractiveLayout = lazyWorkbenchView(() => import('@/features/interactive/components/InteractiveLayout').then((m) => m.InteractiveLayout))
const LoreSettingPanel = lazyWorkbenchView(() => import('@/features/interactive/components/SettingPanel').then((m) => m.LoreSettingPanel))
const PresetSettingsPanel = lazyWorkbenchView(() => import('@/features/interactive/components/setting-panel/PresetSettingsPanel').then((m) => m.PresetSettingsPanel))
const VersionPanel = lazyWorkbenchView(() => import('@/components/Versions/VersionPanel').then((m) => m.VersionPanel))

interface SharedWorkbenchRoutesProps {
  route: WorkbenchRouteId; isMounted: WorkbenchRoutePresentation['isMounted']; loadingLabel: string
  resourceTarget: ResourceTarget; toolNavigationIntent: ToolNavigationIntent | null
  interactive: ComponentProps<typeof InteractiveLayoutComponent>; versions: ComponentProps<typeof VersionPanelComponent>
  lore: ComponentProps<typeof LoreSettingPanelComponent>; presets: ComponentProps<typeof PresetSettingsPanelComponent> & { mode?: 'teller' }
  plugin: ComponentProps<typeof PluginPageWorkspaceComponent>; home: ComponentProps<typeof HomeViewComponent>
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
  const projectID = resourceTarget.kind === 'project' ? resourceTarget.projectId : undefined

  const { mode: _presetMode, ...presetProps } = presets
  const layers: Array<[WorkbenchRouteId, ReactNode, boolean?, string?]> = [
    ['interactive', <InteractiveLayout {...interactive} />, true, retentionKey],
    ['versions', <VersionPanel {...versions} />, true, retentionKey],
    ['lore', <LoreSettingPanel {...lore} />, true, retentionKey],
    ['presets', <PresetSettingsPanel {...presetProps} />, true, retentionKey],
    ['plugin', <PluginPageWorkspace {...plugin} />, true, retentionKey],
    ['market', <ResourceCenterView projectID={projectID} visible={route === 'market'} />, true, retentionKey],
    ['books', <HomeView {...home} />, true, home.workspace],
    ['skills', <SkillsView target={resourceTarget} toolNavigationIntent={toolNavigationIntent} />, true, retentionKey],
    ['agents', <AgentsView target={resourceTarget} toolNavigationIntent={toolNavigationIntent} />, true, retentionKey],
    ['automations', <AutomationsView {...automations} />, true, retentionKey],
    ['trajectory', <TrajectoryPage />, true],
    ['statistics', <StatisticsPage visible={route === 'statistics'} />, true],
    ['settings', <SettingsView visible={route === 'settings'} />, true],
    ['agentchat', <AgentChatRoute {...agentChatProps} visible={route === 'agentchat'} />, true, agentChatRetentionKey],
  ]

  return (
    <>
      {layers.map(([id, node, retained, key]) => {
        if (!isMounted(id)) return null
        const Layer = retained ? RetainedWorkbenchRouteLayer : WorkbenchRouteLayer
        return <Layer key={id} visible={route === id} loadingLabel={loadingLabel} retentionKey={key}>{node}</Layer>
      })}
    </>
  )
}
