import {
  IMAGE_API_PROTOCOLS,
  hasConfiguredImageModel,
  imageAPIEndpointDefaults,
  imageAPIProfileDefaults,
  imageAPIProfileLabel,
  imageAPIProvider,
  newImageAPIEndpoint,
  newImageAPIProfile,
} from './image-profiles'

describe('image model availability', () => {
  it('does not treat built-in defaults without credentials as configured', () => {
    expect(hasConfiguredImageModel()).toBe(false)
    expect(hasConfiguredImageModel({})).toBe(false)
    expect(hasConfiguredImageModel({ image_api_endpoints: [{ id: 'default', api_key: '  ' }] })).toBe(false)
    expect(hasConfiguredImageModel({ image_api_endpoints: [{ id: 'default', api_key: 'key' }] })).toBe(true)
  })

  it('accepts a keyless custom model and rejects an incomplete connection or model', () => {
    const settings = {
      default_image_api_profile_id: 'local',
      image_api_endpoints: [{ id: 'local', provider: 'custom', base_url: 'http://localhost:8000/v1' }],
      image_api_profiles: [{ id: 'local', endpoint_id: 'local', model: 'image' }],
    }
    expect(hasConfiguredImageModel(settings)).toBe(true)
    expect(hasConfiguredImageModel({ ...settings, image_api_endpoints: [] })).toBe(false)
    expect(hasConfiguredImageModel({ ...settings, image_api_profiles: [{ id: 'local', endpoint_id: 'local' }] })).toBe(false)
  })

  it('requires a usable workflow for ComfyUI, without requiring an API key or model ID', () => {
    const settings = {
      default_image_api_profile_id: 'workflow',
      image_api_endpoints: [{ id: 'comfy', provider: 'comfyui' }],
      image_api_profiles: [{ id: 'workflow', endpoint_id: 'comfy', comfyui: { workflow: '{}' } }],
    }
    expect(hasConfiguredImageModel(settings)).toBe(true)
    expect(hasConfiguredImageModel({ ...settings, image_api_profiles: [{ id: 'workflow', endpoint_id: 'comfy' }] })).toBe(false)
  })
})

describe('ComfyUI image profiles', () => {
  it('defaults to discovering a saved user workflow', () => {
    expect(newImageAPIProfile('comfyui', 'comfy-endpoint')).toMatchObject({
      endpoint_id: 'comfy-endpoint',
      comfyui: { workflow_mode: 'remote' },
    })
  })

  it('uses the selected workflow name instead of a legacy model value', () => {
    expect(imageAPIProfileLabel({
      model: 'legacy-checkpoint.safetensors',
      comfyui: { workflow_mode: 'remote', workflow_name: 'Portrait' },
    })).toBe('Portrait')
  })
})

describe('Bailian image profiles', () => {
  it('registers the provider and both image protocols', () => {
    expect(imageAPIProvider('bailian')).toBe('bailian')
    expect(IMAGE_API_PROTOCOLS).toContain('bailian-openai-images')
    expect(IMAGE_API_PROTOCOLS).toContain('bailian-multimodal-images')
  })

  it('defaults the endpoint to Token Plan and the Qwen image protocol', () => {
    expect(newImageAPIEndpoint('bailian')).toEqual({
      provider: 'bailian',
      protocol: 'bailian-multimodal-images',
      base_url: 'https://token-plan.cn-beijing.maas.aliyuncs.com',
    })
    expect(imageAPIEndpointDefaults('bailian')).toEqual(newImageAPIEndpoint('bailian'))
  })

  it('selects the model default for each protocol', () => {
    expect(imageAPIProfileDefaults('bailian')).toMatchObject({ model: 'qwen-image-3.0-pro' })
    expect(imageAPIProfileDefaults('bailian', 'bailian-openai-images')).toMatchObject({ model: 'qwen-image-3.0-pro' })
    expect(imageAPIProfileDefaults('bailian', 'bailian-multimodal-images')).toMatchObject({ model: 'wan2.7-image-pro' })
    expect(newImageAPIProfile('bailian', 'endpoint', 'bailian-multimodal-images')).toMatchObject({
      endpoint_id: 'endpoint',
      model: 'wan2.7-image-pro',
    })
  })

  it('requires an API key for Bailian endpoints', () => {
    const settings = {
      default_image_api_profile_id: 'qwen',
      image_api_endpoints: [{ id: 'bailian', provider: 'bailian' }],
      image_api_profiles: [{ id: 'qwen', endpoint_id: 'bailian', model: 'qwen-image-3.0-pro' }],
    }
    expect(hasConfiguredImageModel(settings)).toBe(false)
    expect(hasConfiguredImageModel({
      ...settings,
      image_api_endpoints: [{ id: 'bailian', provider: 'bailian', api_key: 'sk-sp-test' }],
    })).toBe(true)
    expect(hasConfiguredImageModel({
      ...settings,
      image_api_endpoints: [{ id: 'bailian', provider: 'bailian', protocol: 'bailian-multimodal-images', api_key: 'sk-sp-test' }],
      image_api_profiles: [{ id: 'wan', endpoint_id: 'bailian' }],
    })).toBe(true)
  })
})
