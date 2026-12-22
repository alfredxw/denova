import type { ModelEndpointSettings, ModelInfo } from './types'

export const BAILIAN_TOKEN_PLAN_HOST = 'token-plan.cn-beijing.maas.aliyuncs.com'

const COMPATIBLE_PATH = '/compatible-mode/v1'
const SYSTEM_ONE_PATH = `${COMPATIBLE_PATH}/systemone`

function parseBailianURL(rawURL: string): URL | null {
  const trimmed = rawURL.trim()
  if (!trimmed) return null
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return null
  }
  if (!['http:', 'https:'].includes(parsed.protocol)) return null
  if (parsed.username || parsed.password || parsed.search || parsed.hash) return null
  return parsed
}

/** Normalizes a Bailian root, compatible base, or System One URL to its OpenAI-compatible base. */
export function bailianCompatibleBaseURL(rawURL: string): string | null {
  const parsed = parseBailianURL(rawURL)
  if (!parsed) return null
  const path = parsed.pathname.replace(/\/+$/, '')
  if (path === SYSTEM_ONE_PATH) return `${parsed.origin}${COMPATIBLE_PATH}`
  if (path === '' || path === COMPATIBLE_PATH) return `${parsed.origin}${COMPATIBLE_PATH}`
  return null
}

function isBailianHost(hostname: string): boolean {
  const host = hostname.toLowerCase()
  return host === BAILIAN_TOKEN_PLAN_HOST
    || host.endsWith('.maas.aliyuncs.com')
    || host === 'dashscope.aliyuncs.com'
    || host.endsWith('.dashscope.aliyuncs.com')
}

/** Limits discovery to Token Plan/Bailian routes so other providers keep manual input. */
export function isBailianTokenPlanURL(rawURL: string): boolean {
  const parsed = parseBailianURL(rawURL)
  if (!parsed || !bailianCompatibleBaseURL(rawURL)) return false
  return isBailianHost(parsed.hostname)
}

/** Builds the inline compatible model endpoint used only for discovery requests. */
export function bailianDiscoveryEndpoint(rawURL: string, apiKey: string): ModelEndpointSettings | null {
  const baseURL = bailianCompatibleBaseURL(rawURL)
  const key = apiKey.trim()
  if (!baseURL || !key) return null
  return {
    id: '__bailian_model_discovery__',
    name: 'Bailian Token Plan',
    provider: 'openai-compatible',
    protocol: 'openai-chat-completions',
    base_url: baseURL,
    api_key: key,
  }
}

/** Filters provider catalogue IDs without restricting manual model text. */
export const imageModelDiscoveryFilter = (model: ModelInfo) => {
  const id = model.id.toLowerCase()
  return id.includes('image') && !id.includes('video')
}

export const speechModelDiscoveryFilter = (model: ModelInfo) => model.id.toLowerCase().includes('tts')

export const decisionModelDiscoveryFilter = (model: ModelInfo) => model.id.toLowerCase().includes('decision')
