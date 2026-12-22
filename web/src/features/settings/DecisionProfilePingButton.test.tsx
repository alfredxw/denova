import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { pingDecisionProfile } from './api'
import { DecisionProfilePingButton } from './DecisionProfilePingButton'

vi.mock('./api', () => ({
  pingDecisionProfile: vi.fn(),
}))

const endpoint = {
  id: 'bailian',
  name: '阿里云百炼',
  endpoint: 'https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone',
  api_key: 'sk-sp-test',
}
const profile = { id: 'profile', name: '', endpoint_id: 'bailian', model: 'decision-model' }

describe('DecisionProfilePingButton', () => {
  beforeEach(() => {
    vi.mocked(pingDecisionProfile).mockReset()
  })

  it('shows loading and success states', async () => {
    let resolvePing: (result: { ok: boolean; latency_ms: number; model: string }) => void = () => {}
    vi.mocked(pingDecisionProfile).mockImplementation(() => new Promise(resolve => {
      resolvePing = resolve
    }))
    const user = userEvent.setup()
    render(<DecisionProfilePingButton endpoint={endpoint} profile={profile} />)

    expect(screen.getByText('用当前配置发送一条最小决策请求，保存前也可测试。')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '测试连接' }))
    expect(screen.getByRole('button', { name: '测试中…' })).toBeDisabled()
    expect(pingDecisionProfile).toHaveBeenCalledWith(endpoint, profile, expect.any(AbortSignal))

    resolvePing({ ok: true, latency_ms: 123, model: 'decision-model' })
    expect(await screen.findByText('连接成功，耗时 123 ms · decision-model')).toBeInTheDocument()
  })

  it('shows a safe error state', async () => {
    vi.mocked(pingDecisionProfile).mockRejectedValue(new Error('decision HTTP status 401'))
    const user = userEvent.setup()
    render(<DecisionProfilePingButton endpoint={endpoint} profile={profile} />)

    await user.click(screen.getByRole('button', { name: '测试连接' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('连接失败：decision HTTP status 401')
  })
})
