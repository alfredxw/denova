import type { ModelEndpointSettings, ModelProfileSettings, Settings } from './types'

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

export const modelEndpointID = (endpoint?: ModelEndpointSettings) => endpoint?.id?.trim() || ''
export const modelEndpointLabel = (endpoint?: ModelEndpointSettings) => endpoint?.name?.trim() || endpoint?.provider?.trim() || modelEndpointID(endpoint)
export const modelProfileID = (profile?: ModelProfileSettings) => profile?.id?.trim() || profile?.model?.trim() || ''
export const modelProfileLabel = (profile?: ModelProfileSettings) => profile?.name?.trim() || profile?.model?.trim() || modelProfileID(profile)

export function inferModelProvider(baseUrl?: string): string {
  const n = baseUrl?.trim().toLowerCase() ?? ''
  if (n.includes('api.deepseek.com')) return MODEL_PROVIDER_DEEPSEEK
  if (n.includes('api.openai.com')) return MODEL_PROVIDER_OPENAI
  if (n.includes('ark.cn-beijing.volces.com')) return MODEL_PROVIDER_VOLCENGINE
  if (n.includes('generativelanguage.googleapis.com')) return MODEL_PROVIDER_GOOGLE
  return MODEL_PROVIDER_OPENAI_COMPATIBLE
}

export function modelEndpointsWithDefault(settings?: {
  openai_api_key?: string; openai_base_url?: string
  model_endpoints?: ModelEndpointSettings[]; agent_models?: { default?: { profile_id?: string } }
}): ModelEndpointSettings[] {
  const endpoints = (settings?.model_endpoints ?? []).map((e) => ({ ...e, id: modelEndpointID(e) })).filter((e) => e.id)
  if (endpoints.some((e) => e.id === DEFAULT_MODEL_ENDPOINT_ID)) return endpoints
  if (settings?.openai_api_key?.trim() || settings?.openai_base_url?.trim()) {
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
  const profiles = (settings?.model_profiles ?? []).map((p) => ({ ...p, id: modelProfileID(p) })).filter((p) => p.id)
  if (profiles.some((p) => p.id === DEFAULT_MODEL_PROFILE_ID)) return profiles
  if (settings?.openai_model?.trim()) {
    return [{
      id: DEFAULT_MODEL_PROFILE_ID, name: 'Default model', endpoint_id: DEFAULT_MODEL_ENDPOINT_ID,
      model: settings.openai_model, context_window_tokens: settings.openai_context_window_tokens,
    }, ...profiles]
  }
  return profiles
}

/** Pickers hide disabled models and connections without altering saved selections. */
export function selectableModelProfiles(settings?: Settings): ModelProfileSettings[] {
  const disabledEndpoints = new Set(modelEndpointsWithDefault(settings).filter((e) => e.enabled === false).map(modelEndpointID))
  return modelProfilesWithDefault(settings).filter((p) => p.enabled !== false && !disabledEndpoints.has(p.endpoint_id?.trim() || ''))
}
