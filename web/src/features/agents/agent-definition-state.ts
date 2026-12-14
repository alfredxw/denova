import { imageAPIProfileID, imageAPIProfileLabel, imageAPIProfilesWithDefault } from '@/features/settings/image-profiles'
import { modelEndpointID, modelProfileID, modelProfileLabel, modelProfilesWithDefault, selectableModelProfiles } from '@/features/settings/model-profiles'
import type {
  AgentSkillOverride, AgentSkillPolicy, AgentToolOverride, CustomAgentConfig,
  LayeredSettings, Settings, SettingsLayer,
} from '@/features/settings/types'
import { mergeAgentModelOverride, mergeAgentPromptOverride } from './agent-configuration-sections'
import { runtimeKindForContract } from './agent-registry'

type Translate = (key: string, options?: Record<string, unknown>) => string
type ProfileOption = { id: string; label: string }

const formatProfileOptions = (profiles: Map<string, string>, t: Translate): ProfileOption[] =>
  Array.from(profiles.entries()).map(([id, label]) => ({
    id, label: id === 'default' ? t('agents.option.defaultProfile', { label }) : t('agents.option.profile', { id, label }),
  }))

export function resolveInheritedImageProfileID(layered: LayeredSettings | null, layer: SettingsLayer): string {
  const layers = layer === 'workspace' ? [layered?.default, layered?.global, layered?.user] : [layered?.default, layered?.global]
  let value = 'default'
  for (const s of layers) { const c = s?.default_image_api_profile_id?.trim(); if (c) value = c }
  return value
}

export function buildProfileOptions(draft: Settings, effective: Settings, t: Translate): ProfileOption[] {
  const profiles = new Map<string, string>()
  const endpoints = new Map((effective.model_endpoints ?? []).map((e) => [modelEndpointID(e), e]))
  const models = new Map(modelProfilesWithDefault(effective).map((p) => [modelProfileID(p), p]))
  for (const e of draft.model_endpoints ?? []) { const id = modelEndpointID(e); endpoints.set(id, { ...endpoints.get(id), ...e }) }
  for (const p of draft.model_profiles ?? []) { const id = modelProfileID(p); models.set(id, { ...models.get(id), ...p }) }
  const settings = { ...effective, model_endpoints: [...endpoints.values()], model_profiles: [...models.values()] }
  selectableModelProfiles(settings).forEach((p) => { const id = modelProfileID(p); if (id) profiles.set(id, modelProfileLabel(p)) })
  if (modelProfilesWithDefault(settings).length === 0) profiles.set('default', t('agents.option.defaultModel'))
  return formatProfileOptions(profiles, t)
}

export function buildImageProfileOptions(draft: Settings, effective: Settings, t: Translate): ProfileOption[] {
  const profiles = new Map<string, string>()
  for (const p of [...imageAPIProfilesWithDefault(effective), ...(draft.image_api_profiles ?? [])]) {
    const id = imageAPIProfileID(p)
    if (id) profiles.set(id, imageAPIProfileLabel(p))
  }
  return formatProfileOptions(profiles, t)
}

export function skillOverrideToPolicy(value: AgentSkillOverride): AgentSkillPolicy {
  const pinned: string[] = []
  const blocked: string[] = []
  for (const [name, enabled] of Object.entries(value)) {
    if (enabled) pinned.push(name)
    else if (enabled === false) blocked.push(name)
  }
  return { mode: 'managed', pinned, blocked }
}

export function cloneBuiltInAgent(
  seed: CustomAgentConfig & { id: string }, layered: LayeredSettings, effective: Settings,
): CustomAgentConfig & { id: string } {
  const runtimeKind = runtimeKindForContract(seed.contract) ?? 'ide'
  const prompt = mergeAgentPromptOverride(effective.agent_prompts?.default ?? {}, effective.agent_prompts?.[runtimeKind] ?? {})
  const builtInFlow = layered.builtin_agent_prompt_sources?.[runtimeKind]?.sources?.find((s) => s.field === 'flow_prompt')?.content
    ?? layered.builtin_agent_prompt_blocks?.[runtimeKind]?.editable_system_prompt ?? ''
  const instructions = [prompt.flow_prompt?.trim() || builtInFlow.trim(), prompt.system_prompt?.trim()].filter(Boolean).join('\n\n## Additional Agent Rules\n\n')
  const model = mergeAgentModelOverride(effective.agent_models?.default ?? {}, effective.agent_models?.[runtimeKind] ?? {})
  const tools = Object.fromEntries((layered.resolved_agent_tool_manifests?.[runtimeKind] ?? []).map((e) => [e.capability, e.allowed])) as AgentToolOverride
  const ctx = layered.resolved_agent_contexts?.[runtimeKind]

  return {
    ...seed,
    runtime: runtimeKind === 'ide' || runtimeKind === 'general' || runtimeKind === 'interactive_story'
      ? structuredClone(effective.agent_runtimes?.[runtimeKind] ?? { selected: 'native' })
      : undefined,
    instructions,
    model: { ...model, profile_id: model.profile_id || 'default' },
    tools,
    tool_guidance: {},
    skill_policy: skillOverrideToPolicy({ ...(effective.agent_skills?.default ?? {}), ...(effective.agent_skills?.[runtimeKind] ?? {}) }),
    runtime_context: ctx ? {
      compaction_enabled: ctx.compaction_enabled, compaction_threshold: ctx.compaction_threshold,
      checkpoint_guidance: ctx.checkpoint_guidance, tool_result_context_enabled: ctx.tool_result_context_enabled,
      max_fragment_bytes: ctx.max_fragment_bytes, max_total_injected_bytes: ctx.max_total_injected_bytes,
      max_fragments: ctx.max_fragments, max_metadata_field_bytes: ctx.max_metadata_field_bytes,
      max_provider_input_bytes: ctx.max_provider_input_bytes,
    } : {},
    context_bindings: [],
    delegation: { mode: 'compatible', agent_ids: [] },
    image_api_profile_id: runtimeKind === 'image' ? effective.default_image_api_profile_id || 'default' : undefined,
  }
}
