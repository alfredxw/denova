import { useState } from 'react'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { DecisionSettingsEditor, EMPTY_DECISION_SETTINGS } from './DecisionSettingsEditor'
import type { DecisionSettings } from './types'

describe('DecisionSettingsEditor', () => {
  it('adds a connection from the only connection button', async () => {
    const user = userEvent.setup()
    let current: DecisionSettings = { ...EMPTY_DECISION_SETTINGS }
    function Harness() {
      const [value, setValue] = useState(current)
      return <DecisionSettingsEditor value={value} onChange={next => { current = next; setValue(next) }} />
    }
    render(<Harness />)
    expect(screen.getAllByRole('button', { name: '添加连接' })).toHaveLength(1)
    expect(screen.queryByRole('button', { name: '阿里云百炼' })).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '添加连接' }))
    expect(current.endpoints).toHaveLength(1)
    expect(current.endpoints?.[0]).toMatchObject({ name: '', endpoint: '' })
    expect(current.profiles).toHaveLength(0)
  })

  it('fills the Bailian preset from the service selector', async () => {
    const user = userEvent.setup()
    let current: DecisionSettings = { ...EMPTY_DECISION_SETTINGS }
    function Harness() {
      const [value, setValue] = useState(current)
      return <DecisionSettingsEditor value={value} onChange={next => { current = next; setValue(next) }} />
    }
    render(<Harness />)
    await user.click(screen.getByRole('button', { name: '添加连接' }))
    await user.click(screen.getByRole('combobox', { name: '服务类型' }))
    await user.click(screen.getByRole('option', { name: '阿里云百炼' }))
    const endpoints = current.endpoints ?? []
    const profiles = current.profiles ?? []
    expect(endpoints).toHaveLength(1)
    expect(endpoints[0]).toMatchObject({
      name: '阿里云百炼',
      endpoint: 'https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone',
    })
    expect(profiles).toHaveLength(1)
    expect(profiles[0]).toMatchObject({ endpoint_id: endpoints[0].id, model: 'decision-model' })
    expect(current.default_profile_id).toBe(profiles[0].id)
  })

  it('keeps an existing default profile and connection when adding the preset', async () => {
    const user = userEvent.setup()
    let current: DecisionSettings = {
      ...EMPTY_DECISION_SETTINGS,
      endpoints: [{ id: 'existing', name: 'TypeSafe', endpoint: 'https://api.typesafe.ai/v1/systemone', api_key: 'key' }],
      profiles: [{ id: 'existing-profile', name: '', endpoint_id: 'existing', model: 'jev-latest' }],
      default_profile_id: 'existing-profile',
    }
    function Harness() {
      const [value, setValue] = useState(current)
      return <DecisionSettingsEditor value={value} onChange={next => { current = next; setValue(next) }} />
    }
    render(<Harness />)
    await user.click(screen.getByRole('button', { name: '添加连接' }))
    const serviceSelectors = screen.getAllByRole('combobox', { name: '服务类型' })
    await user.click(serviceSelectors[serviceSelectors.length - 1])
    await user.click(screen.getByRole('option', { name: '阿里云百炼' }))
    const endpoints = current.endpoints ?? []
    const profiles = current.profiles ?? []
    expect(endpoints.map(endpoint => endpoint.id)).toContain('existing')
    expect(endpoints[1]).toMatchObject({
      endpoint: 'https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone',
    })
    expect(profiles.map(profile => profile.id)).toContain('existing-profile')
    expect(current.default_profile_id).toBe('existing-profile')
  })
})
