import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { discoverModels, fetchModelCatalog } from './api'
import { ModelProfilesEditor } from './ProfileEditors'

vi.mock('./api', () => ({
  discoverModels: vi.fn(),
  fetchModelCatalog: vi.fn(),
  pingImageProfile: vi.fn(),
  pingModelProfile: vi.fn(),
}))

describe('ModelProfilesEditor model limits', () => {
  it('passes selected discovery limits into the profile draft', async () => {
    vi.mocked(fetchModelCatalog).mockResolvedValue({ providers: [], protocols: [], models: [] })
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
    const setDraft = vi.fn()
    const user = userEvent.setup()
    const draft = {
      model_endpoints: [{ id: 'shared', provider: 'openai', protocol: 'openai-chat-completions', base_url: 'https://models.example/v1' }],
      model_profiles: [{ id: 'profile', endpoint_id: 'shared', model: '' }],
    }
    render(<ModelProfilesEditor draft={draft} effective={{}} inherited={{}} setDraft={setDraft} />)

    await user.click(screen.getByRole('button', { name: /连接 1/ }))
    await user.click(await screen.findByRole('button', { name: '获取可用模型' }))
    const list = await screen.findByRole('listbox', { name: '可用模型' })
    await user.click(within(list).getByRole('option', { name: /Model A/ }))

    const updater = setDraft.mock.calls
      .map(([value]) => value)
      .reverse()
      .find((value) => typeof value === 'function') as ((current: typeof draft) => typeof draft) | undefined
    expect(updater).toBeDefined()
    expect(updater!(draft).model_profiles[0]).toMatchObject({
      id: 'profile',
      model: 'model-a',
      context_window_tokens: 400_000,
      max_tokens: 128_000,
    })
  })
})
