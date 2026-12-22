import type { ModelCatalogModel, ModelEndpointSettings, ModelProfileSettings, Settings } from './types'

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
  MODEL_PROTOCOL_CHAT_COMPLETIONS, MODEL_PROTOCOL_RESPONSES,
  MODEL_PROTOCOL_ANTHROPIC_MESSAGES, MODEL_PROTOCOL_GOOGLE_GENERATIVE_AI,
]

export const modelEndpointID = (e?: ModelEndpointSettings) => e?.id?.trim() || ''
export const modelEndpointLabel = (e?: ModelEndpointSettings) => e?.name?.trim() || e?.provider?.trim() || modelEndpointID(e)
export const modelProfileID = (p?: ModelProfileSettings) => p?.id?.trim() || p?.model?.trim() || ''
export const modelProfileLabel = (p?: ModelProfileSettings) => p?.name?.trim() || p?.model?.trim() || modelProfileID(p)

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

const PROVIDER_HOSTS: ReadonlyArray<[string, string]> = [
  ['api.deepseek.com', MODEL_PROVIDER_DEEPSEEK], ['api.openai.com', MODEL_PROVIDER_OPENAI],
  ['ark.cn-beijing.volces.com', MODEL_PROVIDER_VOLCENGINE], ['generativelanguage.googleapis.com', MODEL_PROVIDER_GOOGLE],
]

export function inferModelProvider(baseUrl?: string): string {
  const n = baseUrl?.trim().toLowerCase() ?? ''
  return PROVIDER_HOSTS.find(([host]) => n.includes(host))?.[1] ?? MODEL_PROVIDER_OPENAI_COMPATIBLE
}

export function modelEndpointsWithDefault(settings?: {
  openai_api_key?: string; openai_base_url?: string
  model_endpoints?: ModelEndpointSettings[]; agent_models?: { default?: { profile_id?: string } }
}): ModelEndpointSettings[] {
  const endpoints = (settings?.model_endpoints ?? []).map(e => ({ ...e, id: modelEndpointID(e) })).filter(e => e.id)
  if (!endpoints.some(e => e.id === DEFAULT_MODEL_ENDPOINT_ID) && (settings?.openai_api_key?.trim() || settings?.openai_base_url?.trim())) {
    return [{
      id: DEFAULT_MODEL_ENDPOINT_ID, name: 'Default endpoint', provider: inferModelProvider(settings.openai_base_url),
      protocol: MODEL_PROTOCOL_CHAT_COMPLETIONS, api_key: settings.openai_api_key, base_url: settings.openai_base_url,
    }, ...endpoints]
  }
  return endpoints
}

export function modelProfilesWithDefault(settings?: {
  openai_model?: string; openai_context_window_tokens?: number | null
  model_profiles?: ModelProfileSettings[]; agent_models?: { default?: { profile_id?: string } }
}): ModelProfileSettings[] {
  const profiles = (settings?.model_profiles ?? []).map(p => ({ ...p, id: modelProfileID(p) })).filter(p => p.id)
  if (!profiles.some(p => p.id === DEFAULT_MODEL_PROFILE_ID) && settings?.openai_model?.trim()) {
    return [{
      id: DEFAULT_MODEL_PROFILE_ID, name: 'Default model', endpoint_id: DEFAULT_MODEL_ENDPOINT_ID,
      model: settings.openai_model, context_window_tokens: settings.openai_context_window_tokens,
    }, ...profiles]
  }
  return profiles
}

/** Pickers hide disabled models and connections without altering saved selections. */
export function selectableModelProfiles(settings?: Settings): ModelProfileSettings[] {
  const disabled = new Set(modelEndpointsWithDefault(settings).filter(e => e.enabled === false).map(modelEndpointID))
  return modelProfilesWithDefault(settings).filter(p => p.enabled !== false && !disabled.has(p.endpoint_id?.trim() || ''))
}

export function hasUsableLanguageModel(settings: Settings | undefined): boolean {
  const endpoints = new Map(modelEndpointsWithDefault(settings).map(e => [e.id?.trim(), e]))
  return selectableModelProfiles(settings).some(p => Boolean(endpoints.get(p.endpoint_id?.trim())?.api_key?.trim()) && Boolean(p.model?.trim()))
}
