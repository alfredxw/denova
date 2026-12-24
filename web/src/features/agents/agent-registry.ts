import type { LucideIcon } from 'lucide-react'
import { BookOpen, Bot, Database, FileText, FolderOpen, Globe2, ImagePlus, ListChecks, MessageCircle, MessageCircleQuestion, PenLine, Search, Settings2, Terminal, Wrench } from 'lucide-react'
import type { AgentContractID, AgentModelSettings, AgentRuntimeKind, AgentSkillSettings, AgentToolAvailability, AgentToolCapability, AgentToolDescriptorSummary, ResolvedAgentToolCapability } from '@/features/settings/types'
import type { SkillSummary } from '@/lib/api'

// config_manager is a persistence tombstone for settings written by v0.3.3.
export type VisibleAgentKey = Exclude<keyof AgentModelSettings, 'default' | 'config_manager'>
export type ToolKey = AgentToolCapability
export type SubAgentParentKey = Extract<VisibleAgentKey, 'general' | 'ide' | 'interactive_story'>

export interface AgentViewDefinition {
  key: VisibleAgentKey; titleKey: string; subtitleKey: string; groupKey: string; capabilityMode: 'tools' | 'model_only'; icon: LucideIcon
}

export interface AgentToolDefinition {
  key: ToolKey; titleKey: string; subtitleKey: string; toolNames: string[]; allowed: boolean
  availability: AgentToolAvailability; unavailableReasonKey?: string; descriptor: AgentToolDescriptorSummary; availableToSubAgents: boolean; icon: LucideIcon
}

export const AGENTS: AgentViewDefinition[] = [
  { key: 'general', titleKey: 'agents.general.title', subtitleKey: 'agents.general.subtitle', groupKey: 'agents.group.general', capabilityMode: 'tools', icon: Bot },
  { key: 'ide', titleKey: 'agents.ide.title', subtitleKey: 'agents.ide.subtitle', groupKey: 'agents.group.writing', capabilityMode: 'tools', icon: PenLine },
  { key: 'interactive_story', titleKey: 'agents.interactiveStory.title', subtitleKey: 'agents.interactiveStory.subtitle', groupKey: 'agents.group.interactive', capabilityMode: 'tools', icon: MessageCircle },
  { key: 'image', titleKey: 'agents.image.title', subtitleKey: 'agents.image.subtitle', groupKey: 'agents.group.utility', capabilityMode: 'tools', icon: ImagePlus },
  { key: 'version_summary', titleKey: 'agents.versionSummary.title', subtitleKey: 'agents.versionSummary.subtitle', groupKey: 'agents.group.version', capabilityMode: 'model_only', icon: ListChecks },
  { key: 'tool_agent', titleKey: 'agents.toolAgent.title', subtitleKey: 'agents.toolAgent.subtitle', groupKey: 'agents.group.utility', capabilityMode: 'model_only', icon: Wrench },
]

export const SUB_AGENT_PARENT_KEYS: SubAgentParentKey[] = ['general', 'ide', 'interactive_story']

export const AGENT_CONTRACT_BY_KIND: Record<AgentRuntimeKind, AgentContractID> = {
  general: 'project.general.v1', ide: 'writing.primary.v1', interactive_story: 'game.narrator.v1', image: 'image.creator.v1',
}

export const contractForRuntimeKind = (kind: AgentRuntimeKind): AgentContractID => AGENT_CONTRACT_BY_KIND[kind]
export const runtimeKindForContract = (contract?: string): AgentRuntimeKind | undefined =>
  (Object.entries(AGENT_CONTRACT_BY_KIND) as Array<[AgentRuntimeKind, AgentContractID]>).find(([, id]) => id === contract)?.[0]

const TOOL_ICONS: Partial<Record<AgentToolCapability, LucideIcon>> = {
  filesystem_read: Search, workspace_write: FileText, shell: Terminal, web_search: Globe2, web_fetch: Globe2, browser: Globe2,
  ask: MessageCircleQuestion, todo: ListChecks, skills: FolderOpen, delegation: Wrench, config_read: Settings2, config_apply: Settings2,
  event_read: BookOpen, lore_read: Database, lore_write: Wrench, image_generation: ImagePlus,
}

// Backend manifest owns capability identity, order, policy and tool names; icons are UI-only.
export const toolDefinitionsFromManifest = (manifest?: readonly ResolvedAgentToolCapability[]): AgentToolDefinition[] =>
  (manifest ?? []).map((e) => ({
    key: e.capability, titleKey: e.title_key, subtitleKey: e.description_key, toolNames: [...e.tool_names], allowed: e.allowed,
    availability: e.availability, unavailableReasonKey: e.unavailable_reason_key, descriptor: e.descriptor, availableToSubAgents: e.available_to_subagents,
    icon: TOOL_ICONS[e.capability] ?? Wrench,
  }))

export function skillAvailableForAgent(skill: Pick<SkillSummary, 'name' | 'agent' | 'enabled'>, agentKey: VisibleAgentKey, settings?: AgentSkillSettings) {
  if (skill.enabled === false) return false
  const explicit = settings?.[agentKey]?.[skill.name] ?? settings?.default?.[skill.name]
  return explicit !== undefined ? explicit : skillAgentFieldMatches(skill.agent, agentKey)
}

export function skillAgentFieldMatches(agentField: string | undefined, agentKey: VisibleAgentKey) {
  const value = (agentField || '').trim()
  return !value || value.split(/[,\s;]+/).map((p) => p.trim()).filter(Boolean).some((p) => p === '*' || p.toLowerCase() === 'all' || p === agentKey)
}
