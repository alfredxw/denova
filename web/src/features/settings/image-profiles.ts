import type { ImageAPIEndpointSettings, ImageAPIProfileSettings, Settings } from './types'

export const DEFAULT_IMAGE_API_PROFILE_ID = 'default'
export const DEFAULT_IMAGE_API_ENDPOINT_ID = 'default'
export const DEFAULT_IMAGE_API_PROVIDER = 'openai'
export const DEFAULT_IMAGE_API_PROTOCOL = 'openai-images'
export const DEFAULT_IMAGE_API_BASE_URL = 'https://api.openai.com/v1'
export const DEFAULT_IMAGE_API_MODEL = 'gpt-image-2'
export const IMAGE_API_PROTOCOLS = ['openai-images', 'xai-images', 'ark-images', 'gemini-images', 'comfyui-workflow'] as const
export type ImageAPIProvider = 'openai' | 'xai' | 'comfyui' | 'volcengine' | 'google' | 'custom'

const ENDPOINT_DEFAULTS: Record<ImageAPIProvider, ImageAPIEndpointSettings> = {
  openai: { provider: 'openai', protocol: 'openai-images', base_url: DEFAULT_IMAGE_API_BASE_URL },
  xai: { provider: 'xai', protocol: 'xai-images', base_url: 'https://api.x.ai/v1' },
  comfyui: { provider: 'comfyui', protocol: 'comfyui-workflow', base_url: 'http://127.0.0.1:8188' },
  volcengine: { provider: 'volcengine', protocol: 'ark-images', base_url: 'https://ark.cn-beijing.volces.com/api/v3' },
  google: { provider: 'google', protocol: 'gemini-images', base_url: 'https://generativelanguage.googleapis.com/v1' },
  custom: { provider: 'custom', protocol: 'openai-images' },
}
const PROFILE_DEFAULTS: Record<ImageAPIProvider, ImageAPIProfileSettings> = {
  openai: { model: DEFAULT_IMAGE_API_MODEL, default_quality: 'auto', default_output_format: 'png' },
  xai: { model: 'grok-imagine-image-2.0', default_resolution: '1k', default_quality: 'medium' },
  comfyui: { default_size: '1024x1024', comfyui: { workflow_mode: 'remote' } },
  volcengine: { model: 'doubao-seedream-5-0-260128', default_resolution: '2K', default_output_format: 'png' },
  google: { model: 'gemini-3.1-flash-image', default_resolution: '1K' },
  custom: {},
}

export const imageAPIProvider = (value?: string): ImageAPIProvider =>
  value === 'xai' || value === 'comfyui' || value === 'volcengine' || value === 'google' || value === 'custom' ? value : 'openai'
export const imageAPIEndpointID = (endpoint?: ImageAPIEndpointSettings) => endpoint?.id?.trim() || ''
export const imageAPIEndpointLabel = (endpoint?: ImageAPIEndpointSettings) => endpoint?.name?.trim() || endpoint?.provider?.trim() || imageAPIEndpointID(endpoint)
export const newImageAPIEndpoint = (provider: ImageAPIProvider = 'openai'): ImageAPIEndpointSettings => ({ ...ENDPOINT_DEFAULTS[provider] })
export const imageAPIEndpointDefaults = (provider?: string) => newImageAPIEndpoint(imageAPIProvider(provider))
export function newImageAPIProfile(provider: ImageAPIProvider = 'openai', endpointID = ''): ImageAPIProfileSettings {
  const d = PROFILE_DEFAULTS[provider]
  return { ...d, endpoint_id: endpointID, comfyui: d.comfyui ? { ...d.comfyui } : undefined }
}
export const imageAPIProfileDefaults = (provider?: string) => newImageAPIProfile(imageAPIProvider(provider))
export const imageAPIProfileID = (profile?: ImageAPIProfileSettings) => profile?.id?.trim() || profile?.model?.trim() || ''
export const imageAPIProfileLabel = (profile?: ImageAPIProfileSettings) =>
  profile?.name?.trim() || profile?.comfyui?.workflow_name?.trim() || profile?.model?.trim() || imageAPIProfileID(profile)

export function imageAPIEndpointsWithDefault(settings?: { image_api_endpoints?: ImageAPIEndpointSettings[]; default_image_api_profile_id?: string }): ImageAPIEndpointSettings[] {
  const endpoints = (settings?.image_api_endpoints ?? []).map((e) => ({ ...e, id: imageAPIEndpointID(e), provider: imageAPIProvider(e.provider) })).filter((e) => e.id)
  if (endpoints.some((e) => e.id === DEFAULT_IMAGE_API_ENDPOINT_ID)) return endpoints
  const selectedDefaultID = settings?.default_image_api_profile_id?.trim() || DEFAULT_IMAGE_API_PROFILE_ID
  return endpoints.length === 0 || selectedDefaultID === DEFAULT_IMAGE_API_PROFILE_ID
    ? [{ id: DEFAULT_IMAGE_API_ENDPOINT_ID, name: 'Default image endpoint', ...newImageAPIEndpoint() }, ...endpoints]
    : endpoints
}

export function imageAPIProfilesWithDefault(settings?: { default_image_api_profile_id?: string; image_api_profiles?: ImageAPIProfileSettings[] }): ImageAPIProfileSettings[] {
  const profiles = (settings?.image_api_profiles ?? []).map((p) => ({ ...p, id: imageAPIProfileID(p) })).filter((p) => p.id)
  if (profiles.some((p) => p.id === DEFAULT_IMAGE_API_PROFILE_ID)) return profiles
  const selectedDefaultID = settings?.default_image_api_profile_id?.trim() || DEFAULT_IMAGE_API_PROFILE_ID
  return profiles.length === 0 || selectedDefaultID === DEFAULT_IMAGE_API_PROFILE_ID
    ? [{ id: DEFAULT_IMAGE_API_PROFILE_ID, name: 'Default image model', ...newImageAPIProfile('openai', DEFAULT_IMAGE_API_ENDPOINT_ID) }, ...profiles]
    : profiles
}

/** Whether a configured image model has the connection and model/workflow needed for generation. */
export function hasConfiguredImageModel(settings?: Settings): boolean {
  if (!settings) return false
  const endpoints = imageAPIEndpointsWithDefault(settings)
  return imageAPIProfilesWithDefault(settings).some((profile) => {
    const endpoint = endpoints.find((i) => i.id === (profile.endpoint_id?.trim() || DEFAULT_IMAGE_API_ENDPOINT_ID))
    if (!endpoint) return false
    const provider = imageAPIProvider(endpoint.provider)
    const defaults = imageAPIEndpointDefaults(provider)
    if (!(endpoint.base_url?.trim() || defaults.base_url)) return false
    if (provider !== 'custom' && provider !== 'comfyui' && !endpoint.api_key?.trim()) return false
    return (endpoint.protocol || defaults.protocol) === 'comfyui-workflow'
      ? Boolean(profile.comfyui?.workflow?.trim())
      : Boolean(profile.model?.trim() || imageAPIProfileDefaults(provider).model)
  })
}
