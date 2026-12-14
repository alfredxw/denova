import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { setConfiguredLocale } from '@/i18n'
import { LANAccessSettings } from './SettingsNetworkEditors'
import type { Settings } from './types'

vi.mock('@/features/remote-access/RemoteAccessGate', () => ({ RemoteAccessConnections: () => null }))
beforeEach(() => setConfiguredLocale('en-US'))

const setup = (draft: Settings = {}) => {
  const user = userEvent.setup(), onChange = vi.fn()
  return { user, onChange, view: render(<LANAccessSettings draft={draft} inherited={{}} onChange={onChange} />) }
}
const selectAccess = async (user: ReturnType<typeof userEvent.setup>, opt: 'On' | 'Off') => {
  await user.click(screen.getByRole('combobox', { name: 'Allow LAN Access' }))
  await user.click(screen.getByRole('option', { name: opt }))
}

describe('LANAccessSettings', () => {
  it('enables access and fills credentials atomically, keeping password available after autosave', async () => {
    const { user, onChange, view } = setup()
    await selectAccess(user, 'On')
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ allow_lan_access: true, remote_access_username: expect.stringMatching(/^denova-.+/), remote_access_password: expect.stringMatching(/^[\w-]{24}$/) })
    const patch = onChange.mock.calls[0][0]
    view.rerender(<LANAccessSettings draft={{ allow_lan_access: true, remote_access_username: patch.remote_access_username, remote_access_password_set: true }} inherited={{}} onChange={onChange} />)
    const password = screen.getByLabelText('Remote Access Password')
    expect(password).toHaveValue(patch.remote_access_password); expect(password).toHaveAttribute('type', 'text')
    await user.click(screen.getByRole('button', { name: 'Hide password' })); expect(password).toHaveAttribute('type', 'password')
    const copy = vi.spyOn(navigator.clipboard, 'writeText')
    await user.click(screen.getByRole('button', { name: 'Copy password' }))
    expect(copy).toHaveBeenCalledWith(patch.remote_access_password); expect(onChange).toHaveBeenCalledTimes(1)
    view.unmount()
    setup({ remote_access_password_set: true })
    expect(screen.getByLabelText('Remote Access Password')).toHaveValue('')
    expect(screen.getByRole('button', { name: 'Copy password' })).toBeDisabled()
  })

  it.each([
    { name: 'saved credentials', draft: { remote_access_username: 'reader', remote_access_password_set: true }, extra: {} },
    { name: 'entered credentials', draft: { remote_access_username: 'reader', remote_access_password: 'my-password' }, extra: {} },
    { name: 'existing username', draft: { remote_access_username: 'reader' }, extra: { remote_access_password: expect.any(String) } },
    { name: 'existing password', draft: { remote_access_password_set: true }, extra: { remote_access_username: expect.any(String) } },
  ])('preserves $name while filling only missing credentials', async ({ draft, extra }) => {
    const { user, onChange } = setup(draft)
    await selectAccess(user, 'On')
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ allow_lan_access: true, ...extra })
  })

  it('skips credentials on disable and allows editing a generated password', async () => {
    const a = setup(); await selectAccess(a.user, 'Off')
    expect(a.onChange).toHaveBeenCalledExactlyOnceWith({ allow_lan_access: false }); a.view.unmount()
    const b = setup({ remote_access_password_set: true })
    await b.user.click(screen.getByRole('button', { name: 'Generate new password' }))
    expect(b.onChange).toHaveBeenCalledExactlyOnceWith({ remote_access_password: expect.stringMatching(/^[\w-]{24}$/) })
    fireEvent.change(screen.getByLabelText('Remote Access Password'), { target: { value: 'owner-edited-password' } })
    expect(b.onChange).toHaveBeenLastCalledWith({ remote_access_password: 'owner-edited-password' })
    expect(screen.getByLabelText('Remote Access Password')).toHaveValue('owner-edited-password')
  })
})
