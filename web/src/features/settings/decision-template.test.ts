import { bailianSystemOneURL, DEFAULT_BAILIAN_BASE_URL } from './decision-template'

describe('bailianSystemOneURL', () => {
  it('derives the System One endpoint from the Token Plan base URL', () => {
    expect(bailianSystemOneURL()).toBe('https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone')
    expect(bailianSystemOneURL(DEFAULT_BAILIAN_BASE_URL)).toBe('https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone')
  })

  it('normalizes trailing slashes and the compatible-mode suffix', () => {
    const want = 'https://ws-123.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone'
    expect(bailianSystemOneURL('https://ws-123.cn-beijing.maas.aliyuncs.com/')).toBe(want)
    expect(bailianSystemOneURL('https://ws-123.cn-beijing.maas.aliyuncs.com/compatible-mode/v1')).toBe(want)
    expect(bailianSystemOneURL('https://ws-123.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/')).toBe(want)
  })
})
