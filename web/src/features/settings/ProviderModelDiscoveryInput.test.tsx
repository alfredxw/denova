import { fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { discoverModels } from './api'
import { imageModelDiscoveryFilter } from './bailian-model-discovery'
import { ProviderModelDiscoveryInput } from './ProviderModelDiscoveryInput'

vi.mock('./api', () => ({
  discoverModels: vi.fn(),
}))

const baseURL = 'https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone'
const compatibleBaseURL = 'https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1'

describe('ProviderModelDiscoveryInput', () => {
  beforeEach(() => {
    vi.mocked(discoverModels).mockReset()
  })

  it('auto-loads Token Plan models on mount and keeps manual model text editable', async () => {
    vi.mocked(discoverModels).mockResolvedValue({
      provider: 'openai-compatible',
      protocol: 'openai-chat-completions',
      base_url: compatibleBaseURL,
      models: [
        { id: 'qwen-image-3.0-pro', display_name: 'Qwen Image 3.0 Pro' },
        { id: 'wan2.7-image-pro' },
        { id: 'wan2.7-video' },
        { id: 'qwen-max' },
      ],
    })
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(
      <ProviderModelDiscoveryInput
        value=""
        placeholder="模型名称"
        onChange={onChange}
        enabled
        baseURL={baseURL}
        apiKey="sk-sp-test"
        filter={imageModelDiscoveryFilter}
      />,
    )

    expect(await screen.findByText('已加载 2 个匹配模型，可选择或继续手动输入。')).toBeInTheDocument()
    expect(discoverModels).toHaveBeenCalledTimes(1)
    const [endpoint, profile, signal] = vi.mocked(discoverModels).mock.calls[0]
    expect(endpoint).toEqual({
      id: '__bailian_model_discovery__',
      name: 'Bailian Token Plan',
      provider: 'openai-compatible',
      protocol: 'openai-chat-completions',
      base_url: compatibleBaseURL,
      api_key: 'sk-sp-test',
    })
    expect(profile).toEqual({ endpoint_id: endpoint.id })
    expect(signal).toBeInstanceOf(AbortSignal)

    await user.click(screen.getByRole('button', { name: '获取可用模型' }))
    const list = await screen.findByRole('listbox', { name: '可用模型' })
    expect(within(list).getAllByRole('option').map(option => option.textContent)).toEqual([
      'Qwen Image 3.0 Proqwen-image-3.0-pro',
      'wan2.7-image-pro',
    ])
    expect(within(list).queryByText(/wan2.7-video/)).not.toBeInTheDocument()

    await user.click(within(list).getByRole('option', { name: /Qwen Image 3.0 Pro/ }))
    expect(onChange).toHaveBeenCalledWith('qwen-image-3.0-pro')

    const input = screen.getByRole('textbox')
    fireEvent.change(input, { target: { value: 'custom-image-model' } })
    expect(onChange).toHaveBeenLastCalledWith('custom-image-model')
  })

  it('shows a refresh action and reloads from the provider', async () => {
    vi.mocked(discoverModels)
      .mockResolvedValueOnce({ provider: 'openai-compatible', protocol: 'openai-chat-completions', base_url: compatibleBaseURL, models: [{ id: 'decision-model' }] })
      .mockResolvedValueOnce({ provider: 'openai-compatible', protocol: 'openai-chat-completions', base_url: compatibleBaseURL, models: [{ id: 'decision-model' }, { id: 'decision-model-mini' }] })
    const user = userEvent.setup()
    render(
      <ProviderModelDiscoveryInput
        value="decision-model"
        placeholder="decision-model"
        onChange={vi.fn()}
        enabled
        baseURL={baseURL}
        apiKey="sk-sp-test"
      />,
    )

    expect(await screen.findByText('已加载 1 个匹配模型，可选择或继续手动输入。')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '获取可用模型' }))
    await user.click(screen.getByRole('button', { name: '重新获取模型' }))
    expect(await screen.findByText('已加载 2 个匹配模型，可选择或继续手动输入。')).toBeInTheDocument()
    expect(discoverModels).toHaveBeenCalledTimes(2)
  })

  it('shows loading and safe failure states while manual entry stays available', async () => {
    let rejectRequest: (error: Error) => void = () => {}
    vi.mocked(discoverModels).mockImplementation(() => new Promise((_resolve, reject) => {
      rejectRequest = reject
    }))
    render(
      <ProviderModelDiscoveryInput
        value="manual-model"
        placeholder="模型名称"
        onChange={vi.fn()}
        enabled
        baseURL={baseURL}
        apiKey="sk-sp-test"
      />,
    )

    expect(screen.getByText('正在获取可用模型……')).toBeInTheDocument()
    rejectRequest(new Error('discovery failed'))
    expect(await screen.findByText('未能获取模型列表：discovery failed。仍可手动输入模型名。')).toBeInTheDocument()
    expect(screen.getByRole('textbox')).toHaveValue('manual-model')
  })

  it('waits for both base URL and API key and stays manual when disabled', () => {
    const { rerender } = render(
      <ProviderModelDiscoveryInput value="" placeholder="模型名称" onChange={vi.fn()} enabled baseURL={baseURL} apiKey="" />,
    )
    expect(screen.getByRole('button', { name: '填写 Base URL 和 API Key 后自动获取可用模型。' })).toBeDisabled()
    expect(discoverModels).not.toHaveBeenCalled()

    rerender(
      <ProviderModelDiscoveryInput value="manual" placeholder="模型名称" onChange={vi.fn()} enabled={false} baseURL={baseURL} apiKey="sk-sp-test" />,
    )
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
    expect(screen.getByRole('textbox')).toHaveValue('manual')
    expect(discoverModels).not.toHaveBeenCalled()
  })
})
