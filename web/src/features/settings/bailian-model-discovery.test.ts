import {
  bailianCompatibleBaseURL,
  bailianDiscoveryEndpoint,
  decisionModelDiscoveryFilter,
  imageModelDiscoveryFilter,
  isBailianTokenPlanURL,
  speechModelDiscoveryFilter,
} from './bailian-model-discovery'

describe('Bailian model discovery helpers', () => {
  it('normalizes root, compatible, and System One URLs to the compatible base', () => {
    const origin = 'https://token-plan.cn-beijing.maas.aliyuncs.com'
    const compatible = `${origin}/compatible-mode/v1`
    expect(bailianCompatibleBaseURL(origin)).toBe(compatible)
    expect(bailianCompatibleBaseURL(`${origin}/`)).toBe(compatible)
    expect(bailianCompatibleBaseURL(compatible)).toBe(compatible)
    expect(bailianCompatibleBaseURL(`${compatible}/`)).toBe(compatible)
    expect(bailianCompatibleBaseURL(`${compatible}/systemone`)).toBe(compatible)
    expect(bailianCompatibleBaseURL(`${compatible}/systemone/`)).toBe(compatible)
    expect(bailianCompatibleBaseURL('https://ws-123.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/')).toBe(
      'https://ws-123.cn-beijing.maas.aliyuncs.com/compatible-mode/v1',
    )
  })

  it('rejects unsafe or unsupported URLs for discovery', () => {
    expect(bailianCompatibleBaseURL('')).toBeNull()
    expect(bailianCompatibleBaseURL('ftp://token-plan.cn-beijing.maas.aliyuncs.com')).toBeNull()
    expect(bailianCompatibleBaseURL('https://user:secret@token-plan.cn-beijing.maas.aliyuncs.com')).toBeNull()
    expect(bailianCompatibleBaseURL('https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1?key=1')).toBeNull()
    expect(bailianCompatibleBaseURL('https://token-plan.cn-beijing.maas.aliyuncs.com/api/v1')).toBeNull()
  })

  it('enables discovery only for Token Plan/Bailian hosts', () => {
    const origin = 'https://token-plan.cn-beijing.maas.aliyuncs.com'
    expect(isBailianTokenPlanURL(origin)).toBe(true)
    expect(isBailianTokenPlanURL(`${origin}/compatible-mode/v1`)).toBe(true)
    expect(isBailianTokenPlanURL(`${origin}/compatible-mode/v1/systemone`)).toBe(true)
    expect(isBailianTokenPlanURL('https://ws-123.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone')).toBe(true)
    expect(isBailianTokenPlanURL('https://dashscope.aliyuncs.com/compatible-mode/v1')).toBe(true)
    expect(isBailianTokenPlanURL('https://api.openai.com/compatible-mode/v1')).toBe(false)
    expect(isBailianTokenPlanURL('https://api.typesafe.ai/v1/systemone')).toBe(false)
    expect(isBailianTokenPlanURL('https://token-plan.cn-beijing.maas.aliyuncs.com/other')).toBe(false)
  })

  it('builds an inline OpenAI-compatible endpoint without changing manual input', () => {
    expect(bailianDiscoveryEndpoint(
      'https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone',
      '  sk-sp-test  ',
    )).toEqual({
      id: '__bailian_model_discovery__',
      name: 'Bailian Token Plan',
      provider: 'openai-compatible',
      protocol: 'openai-chat-completions',
      base_url: 'https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1',
      api_key: 'sk-sp-test',
    })
    expect(bailianDiscoveryEndpoint('https://token-plan.cn-beijing.maas.aliyuncs.com', '')).toBeNull()
    expect(bailianDiscoveryEndpoint('not a url', 'sk-sp-test')).toBeNull()
  })

  it('filters discovered model IDs per capability without excluding manual text', () => {
    const models = [
      { id: 'qwen-image-3.0-pro' },
      { id: 'wan2.7-image-pro' },
      { id: 'wan2.7-video-image' },
      { id: 'qwen-audio-3.0-tts-plus' },
      { id: 'decision-model' },
      { id: 'qwen-max' },
    ]
    expect(models.filter(imageModelDiscoveryFilter).map(model => model.id)).toEqual([
      'qwen-image-3.0-pro',
      'wan2.7-image-pro',
    ])
    expect(models.filter(speechModelDiscoveryFilter).map(model => model.id)).toEqual(['qwen-audio-3.0-tts-plus'])
    expect(models.filter(decisionModelDiscoveryFilter).map(model => model.id)).toEqual(['decision-model'])
  })
})
