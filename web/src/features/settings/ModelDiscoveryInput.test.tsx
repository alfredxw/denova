import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { discoverModels } from './api'
import { ModelDiscoveryInput } from './ModelDiscoveryInput'

vi.mock('./api', () => ({
  discoverModels: vi.fn(),
}))

describe('ModelDiscoveryInput', () => {
  it('passes the selected model limits to the parent', async () => {
    vi.mocked(discoverModels).mockResolvedValue({
      provider: 'openai',
      protocol: 'openai-chat-completions',
      base_url: 'https://models.example/v1',
      models: [
        {
          id: 'model-a',
          display_name: 'Model A',
          context_window_tokens: 400_000,
          max_output_tokens: 128_000,
        },
      ],
    })
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(
      <ModelDiscoveryInput
        endpoint={{ id: 'shared', provider: 'openai', protocol: 'openai-chat-completions', base_url: 'https://models.example/v1' }}
        profile={{ id: 'profile', endpoint_id: 'shared' }}
        value=""
        placeholder="model"
        onChange={onChange}
      />,
    )

    await user.click(screen.getByRole('button', { name: '获取可用模型' }))
    const list = await screen.findByRole('listbox', { name: '可用模型' })
    await user.click(within(list).getByRole('option', { name: /Model A/ }))

    expect(onChange).toHaveBeenCalledWith('model-a', {
      id: 'model-a',
      display_name: 'Model A',
      context_window_tokens: 400_000,
      max_output_tokens: 128_000,
    })
  })
})
