import type { ImageAPIEndpointSettings, ImageAPIProfileSettings, Settings } from './types'

export const DEFAULT_IMAGE_API_PROFILE_ID = 'default'
export const DEFAULT_IMAGE_API_ENDPOINT_ID = 'default'
export const DEFAULT_IMAGE_API_PROVIDER = 'openai'
export const DEFAULT_IMAGE_API_PROTOCOL = 'openai-images'
export const DEFAULT_IMAGE_API_BASE_URL = 'https://api.openai.com/v1'
export const DEFAULT_IMAGE_API_MODEL = 'gpt-image-2'
export const IMAGE_API_PROTOCOLS = ['openai-images', 'xai-images', 'ark-images', 'gemini-images', 'comfyui-workflow', 'bailian-openai-images', 'bailian-multimodal-images'] as const
export type ImageAPIProvider = 'openai' | 'xai' | 'comfyui' | 'volcengine' | 'google' | 'custom' | 'bailian'

const PROVIDER_DEFAULTS: Record<ImageAPIProvider, { endpoint: ImageAPIEndpointSettings; profile: ImageAPIProfileSettings }> = {
  openai: { endpoint: { provider: 'openai', protocol: 'openai-images', base_url: DEFAULT_IMAGE_API_BASE_URL }, profile: { model: DEFAULT_IMAGE_API_MODEL, default_quality: 'auto', default_output_format: 'png' } },
  xai: { endpoint: { provider: 'xai', protocol: 'xai-images', base_url: 'https://api.x.ai/v1' }, profile: { model: 'grok-imagine-image-2.0', default_resolution: '1k', default_quality: 'medium' } },
  comfyui: { endpoint: { provider: 'comfyui', protocol: 'comfyui-workflow', base_url: 'http://127.0.0.1:8188' }, profile: { default_size: '1024x1024', comfyui: { workflow_mode: 'remote' } } },
  volcengine: { endpoint: { provider: 'volcengine', protocol: 'ark-images', base_url: 'https://ark.cn-beijing.volces.com/api/v3' }, profile: { model: 'doubao-seedream-5-0-260128', default_resolution: '2K', default_output_format: 'png' } },
  google: { endpoint: { provider: 'google', protocol: 'gemini-images', base_url: 'https://generativelanguage.googleapis.com/v1' }, profile: { model: 'gemini-3.1-flash-image', default_resolution: '1K' } },
  custom: { endpoint: { provider: 'custom', protocol: 'openai-images' }, profile: {} },
  bailian: { endpoint: { provider: 'bailian', protocol: 'bailian-multimodal-images', base_url: 'https://token-plan.cn-beijing.maas.aliyuncs.com' }, profile: { model: 'qwen-image-3.0-pro' } },
}

export const imageAPIProvider = (value?: string): ImageAPIProvider => value && value in PROVIDER_DEFAULTS ? value as ImageAPIProvider : 'openai'
export const imageAPIEndpointID = (e?: ImageAPIEndpointSettings) => e?.id?.trim() || ''
export const imageAPIEndpointLabel = (e?: ImageAPIEndpointSettings) => e?.name?.trim() || e?.provider?.trim() || imageAPIEndpointID(e)
export const newImageAPIEndpoint = (provider: ImageAPIProvider = 'openai'): ImageAPIEndpointSettings => ({ ...PROVIDER_DEFAULTS[provider].endpoint })
export const imageAPIEndpointDefaults = (provider?: string) => newImageAPIEndpoint(imageAPIProvider(provider))
export const imageAPIProtocolDefaults = (protocol?: string): ImageAPIProfileSettings => {
  switch (protocol) {
    case 'bailian-openai-images': return { model: 'qwen-image-3.0-pro' }
    case 'bailian-multimodal-images': return { model: 'wan2.7-image-pro' }
    default: return {}
  }
}
export const newImageAPIProfile = (provider: ImageAPIProvider = 'openai', endpointID = '', protocol?: string): ImageAPIProfileSettings => {
  const d = { ...PROVIDER_DEFAULTS[provider].profile, ...imageAPIProtocolDefaults(protocol) }
  return { ...d, endpoint_id: endpointID, comfyui: d.comfyui ? { ...d.comfyui } : undefined }
}
export const imageAPIProfileDefaults = (provider?: string, protocol?: string) => newImageAPIProfile(imageAPIProvider(provider), '', protocol)
export const imageAPIProfileID = (p?: ImageAPIProfileSettings) => p?.id?.trim() || p?.model?.trim() || ''
export const imageAPIProfileLabel = (p?: ImageAPIProfileSettings) => p?.name?.trim() || p?.comfyui?.workflow_name?.trim() || p?.model?.trim() || imageAPIProfileID(p)

function prependDefault<T extends { id?: string }>(items: T[], defaultId: string, selectedDefault: string | undefined, fallback: T): T[] {
  if (items.some(i => i.id === defaultId)) return items
  return items.length === 0 || (selectedDefault?.trim() || defaultId) === defaultId ? [fallback, ...items] : items
}

export const imageAPIEndpointsWithDefault = (s?: { image_api_endpoints?: ImageAPIEndpointSettings[]; default_image_api_profile_id?: string }): ImageAPIEndpointSettings[] =>
  prependDefault<ImageAPIEndpointSettings>(
    (s?.image_api_endpoints ?? []).map(e => ({ ...e, id: imageAPIEndpointID(e), provider: imageAPIProvider(e.provider) })).filter(e => e.id),
    DEFAULT_IMAGE_API_ENDPOINT_ID, s?.default_image_api_profile_id,
    { id: DEFAULT_IMAGE_API_ENDPOINT_ID, name: 'Default image endpoint', ...newImageAPIEndpoint() },
  )

export const imageAPIProfilesWithDefault = (s?: { default_image_api_profile_id?: string; image_api_profiles?: ImageAPIProfileSettings[] }): ImageAPIProfileSettings[] =>
  prependDefault<ImageAPIProfileSettings>(
    (s?.image_api_profiles ?? []).map(p => ({ ...p, id: imageAPIProfileID(p) })).filter(p => p.id),
    DEFAULT_IMAGE_API_PROFILE_ID, s?.default_image_api_profile_id,
    { id: DEFAULT_IMAGE_API_PROFILE_ID, name: 'Default image model', ...newImageAPIProfile('openai', DEFAULT_IMAGE_API_ENDPOINT_ID) },
  )

/** Whether a configured image model has the connection and model/workflow needed for generation. */
export function hasConfiguredImageModel(settings?: Settings): boolean {
  if (!settings) return false
  const endpoints = imageAPIEndpointsWithDefault(settings)
  return imageAPIProfilesWithDefault(settings).some(profile => {
    const ep = endpoints.find(e => e.id === (profile.endpoint_id?.trim() || DEFAULT_IMAGE_API_ENDPOINT_ID))
    if (!ep) return false
    const provider = imageAPIProvider(ep.provider), defaults = imageAPIEndpointDefaults(provider)
    if (!(ep.base_url?.trim() || defaults.base_url) || (provider !== 'custom' && provider !== 'comfyui' && !ep.api_key?.trim())) return false
    const protocol = ep.protocol || defaults.protocol
    return protocol === 'comfyui-workflow'
      ? Boolean(profile.comfyui?.workflow?.trim()) : Boolean(profile.model?.trim() || imageAPIProfileDefaults(provider, protocol).model)
  })
}
