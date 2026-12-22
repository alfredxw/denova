import type { ModelCatalogModel, ModelEndpointSettings, ModelInfo, ModelProfileSettings, Settings } from './types'

export const DEFAULT_MODEL_PROFILE_ID = 'default'
export const DEFAULT_MODEL_ENDPOINT_ID = 'default'
export const MODEL_PROVIDER_OPENAI = 'openai'
export const MODEL_PROVIDER_DEEPSEEK = 'deepseek'
export const MODEL_PROVIDER_GOOGLE = 'google'
export const MODEL_PROVIDER_VOLCENGINE = 'volcengine'
export const MODEL_PROVIDER_OPENAI_COMPATIBLE = 'openai-compatible'
export const MODEL_PROTOCOL_CHAT_COMPLETIONS = 'openai-chat-completions'
export const MODEL_PROTOCOL_RESPONSES = 'openai-responses'
export const MODEL_PROTOCOL_ANTHROPIC_MESSAGES = 'anthropic-messages'
export const MODEL_PROTOCOL_GOOGLE_GENERATIVE_AI = 'google-generative-ai'

export const FALLBACK_MODEL_PROTOCOLS = [
  MODEL_PROTOCOL_CHAT_COMPLETIONS,
  MODEL_PROTOCOL_RESPONSES,
  MODEL_PROTOCOL_ANTHROPIC_MESSAGES,
  MODEL_PROTOCOL_GOOGLE_GENERATIVE_AI,
]

export function modelEndpointID(endpoint?: ModelEndpointSettings): string {
  return endpoint?.id?.trim() || ''
}

export function modelEndpointLabel(endpoint?: ModelEndpointSettings): string {
  return endpoint?.name?.trim() || endpoint?.provider?.trim() || modelEndpointID(endpoint)
}

/**
 * Match a model ID against the backend's ordered limits catalog using the same
 * case-insensitive exact/separator-boundary longest-prefix rule.
 */
export function modelCatalogEntryForModel(model: string | undefined, catalog: readonly ModelCatalogModel[] | undefined): ModelCatalogModel | undefined {
  const normalized = model?.trim().toLowerCase() ?? ''
  if (!normalized || !catalog?.length) return undefined
  let matched: ModelCatalogModel | undefined
  let matchedLength = 0
  for (const entry of catalog) {
    const id = entry.id.trim().toLowerCase()
    if (!id || (normalized !== id && !normalized.startsWith(`${id}-`) && !normalized.startsWith(`${id}.`))) continue
    if (id.length > matchedLength) {
      matched = entry
      matchedLength = id.length
    }
  }
  return matched
}

export interface ModelLimits {
  context_window_tokens?: number
  max_tokens?: number
}

/**
 * Resolve limits for a selected model: discovery values win, catalog fills gaps.
 * Unknown models return no limits rather than fabricated defaults.
 */
export function modelLimitsForModel(
  model: string | undefined,
  discovered?: Pick<ModelInfo, 'context_window_tokens' | 'max_output_tokens'> | null,
  catalog?: readonly ModelCatalogModel[],
): ModelLimits {
  const entry = modelCatalogEntryForModel(model, catalog)
  const contextWindow = positiveTokenLimit(discovered?.context_window_tokens) ?? positiveTokenLimit(entry?.context_window_tokens)
  const maxTokens = positiveTokenLimit(discovered?.max_output_tokens) ?? positiveTokenLimit(entry?.max_output_tokens)
  return {
    ...(contextWindow !== undefined ? { context_window_tokens: contextWindow } : {}),
    ...(maxTokens !== undefined ? { max_tokens: maxTokens } : {}),
  }
}

/**
 * Backfill missing limits on profiles once catalog limits are available.
 * `processed` is keyed by profile id/model so explicit values and intentional
 * user clears are not overwritten on later renders.
 */
export function fillModelProfileLimitsFromCatalog(
  profiles: ModelProfileSettings[],
  catalog: readonly ModelCatalogModel[] | undefined,
  processed: Set<string>,
): { profiles: ModelProfileSettings[]; changed: boolean } {
  let changed = false
  const next = profiles.map((profile) => {
    const model = profile.model?.trim() ?? ''
    if (!model) return profile
    const key = `${modelProfileID(profile)}\u0000${model}`
    if (processed.has(key)) return profile
    const limits = modelLimitsForModel(model, undefined, catalog)
    if (limits.context_window_tokens === undefined && limits.max_tokens === undefined) return profile
    processed.add(key)
    const patch: ModelLimits = {}
    if (limits.max_tokens !== undefined && profile.max_tokens == null) patch.max_tokens = limits.max_tokens
    if (limits.context_window_tokens !== undefined && profile.context_window_tokens == null) patch.context_window_tokens = limits.context_window_tokens
    if (patch.context_window_tokens === undefined && patch.max_tokens === undefined) return profile
    changed = true
    return { ...profile, ...patch }
  })
  return { profiles: changed ? next : profiles, changed }
}

function positiveTokenLimit(value: number | undefined): number | undefined {
  return value !== undefined && Number.isFinite(value) && value > 0 ? Math.trunc(value) : undefined
}

export function modelProfileID(profile?: ModelProfileSettings): string {
  return profile?.id?.trim() || profile?.model?.trim() || ''
}

export function modelProfileLabel(profile?: ModelProfileSettings): string {
  return profile?.name?.trim() || profile?.model?.trim() || modelProfileID(profile)
}

export function inferModelProvider(baseUrl?: string): string {
  const normalized = baseUrl?.trim().toLowerCase() ?? ''
  if (normalized.includes('api.deepseek.com')) return MODEL_PROVIDER_DEEPSEEK
  if (normalized.includes('api.openai.com')) return MODEL_PROVIDER_OPENAI
  if (normalized.includes('ark.cn-beijing.volces.com')) return MODEL_PROVIDER_VOLCENGINE
  if (normalized.includes('generativelanguage.googleapis.com')) return MODEL_PROVIDER_GOOGLE
  return MODEL_PROVIDER_OPENAI_COMPATIBLE
}

function defaultModelEndpointFromSettings(settings?: {
  openai_api_key?: string
  openai_base_url?: string
}): ModelEndpointSettings {
  return {
    id: DEFAULT_MODEL_ENDPOINT_ID,
    name: 'Default endpoint',
    provider: inferModelProvider(settings?.openai_base_url),
    protocol: MODEL_PROTOCOL_CHAT_COMPLETIONS,
    api_key: settings?.openai_api_key,
    base_url: settings?.openai_base_url,
  }
}

function defaultModelProfileFromSettings(settings?: {
  openai_model?: string
  openai_context_window_tokens?: number | null
}): ModelProfileSettings {
  return {
    id: DEFAULT_MODEL_PROFILE_ID,
    name: 'Default model',
    endpoint_id: DEFAULT_MODEL_ENDPOINT_ID,
    model: settings?.openai_model,
    context_window_tokens: settings?.openai_context_window_tokens,
  }
}

export function modelEndpointsWithDefault(settings?: {
  openai_api_key?: string
  openai_base_url?: string
  model_endpoints?: ModelEndpointSettings[]
  agent_models?: { default?: { profile_id?: string } }
}): ModelEndpointSettings[] {
  const endpoints = (settings?.model_endpoints ?? [])
    .map((endpoint) => ({ ...endpoint, id: modelEndpointID(endpoint) }))
    .filter((endpoint) => endpoint.id)
  if (endpoints.some((endpoint) => endpoint.id === DEFAULT_MODEL_ENDPOINT_ID)) return endpoints
  if (settings?.openai_api_key?.trim() || settings?.openai_base_url?.trim()) {
    return [defaultModelEndpointFromSettings(settings), ...endpoints]
  }
  return endpoints
}

export function modelProfilesWithDefault(settings?: {
  openai_model?: string
  openai_context_window_tokens?: number | null
  model_profiles?: ModelProfileSettings[]
  agent_models?: { default?: { profile_id?: string } }
}): ModelProfileSettings[] {
  const profiles = (settings?.model_profiles ?? [])
    .map((profile) => ({ ...profile, id: modelProfileID(profile) }))
    .filter((profile) => profile.id)
  if (profiles.some((profile) => profile.id === DEFAULT_MODEL_PROFILE_ID)) return profiles
  if (settings?.openai_model?.trim()) {
    return [defaultModelProfileFromSettings(settings), ...profiles]
  }
  return profiles
}

/** Pickers hide disabled models and connections without altering saved selections. */
export function selectableModelProfiles(settings?: Settings): ModelProfileSettings[] {
  const disabledEndpoints = new Set(modelEndpointsWithDefault(settings)
    .filter((endpoint) => endpoint.enabled === false).map(modelEndpointID))
  return modelProfilesWithDefault(settings).filter((profile) =>
    profile.enabled !== false && !disabledEndpoints.has(profile.endpoint_id?.trim() || ''))
}
