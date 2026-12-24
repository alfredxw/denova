import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { APIError } from '@/lib/api-client'
import { useConversationConfig } from './use-conversation-config'
import type { ConversationConfigSnapshot } from './types'

const mocks = vi.hoisted(() => ({ requestJSON: vi.fn(), settingsListeners: new Set<() => void>() }))
vi.mock('@/lib/api-client', async (actual) => ({ ...(await actual<typeof import('@/lib/api-client')>()), requestJSON: mocks.requestJSON }))
vi.mock('@/features/settings/query', () => ({
  GLOBAL_SETTINGS_TARGET: 'global', settingsQueryKeys: { all: ['settings'] },
  subscribeSettingsTarget: (_target: unknown, listener: () => void) => {
    mocks.settingsListeners.add(listener)
    return () => { mocks.settingsListeners.delete(listener) }
  },
}))

const native: ConversationConfigSnapshot = { agent_kind: 'ide', profile_id: 'default', thinking_level: 'medium', approval_mode: 'write', revision: 1 }
const external: ConversationConfigSnapshot = { ...native, revision: 2, runtime: { kind: 'codex', codex: { model: 'external-model' } } }

describe('conversation runtime application', () => {
  beforeEach(() => {
    mocks.requestJSON.mockReset().mockImplementation((_url: string, init?: RequestInit) => Promise.resolve(init?.method === 'PATCH' ? external : native))
  })

  it('recovers a failed configuration when settings are repaired without overwriting saved selections', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    mocks.requestJSON.mockRejectedValueOnce(new Error('Saved configuration is unavailable'))
    try {
      const view = renderHook(() => useConversationConfig({ mode: 'interactive', project_id: 'book', story_id: 'story' }))
      await waitFor(() => expect(view.result.current.error).toContain('unavailable'))
      await act(async () => { mocks.settingsListeners.forEach((fn) => fn()) })
      await waitFor(() => expect(view.result.current.snapshot).toEqual(native))
      expect(view.result.current.error).toBeNull()
      mocks.requestJSON.mockClear()
      await act(async () => { mocks.settingsListeners.forEach((fn) => fn()) })
      expect(mocks.requestJSON).not.toHaveBeenCalled()
    } finally { warn.mockRestore() }
  })

  it('refreshes the same Writing session when Agents applies its runtime through AgentChat', async () => {
    const agents = renderHook(() => useConversationConfig({ mode: 'agent_chat', project_id: 'book', session_id: 'scene' }))
    const writing = renderHook(() => useConversationConfig({ mode: 'writing', project_id: 'book', session_id: 'scene' }))
    const other = renderHook(() => useConversationConfig({ mode: 'writing', project_id: 'other-book', session_id: 'scene' }))
    await waitFor(() => expect([writing, agents, other].every((h) => h.result.current.snapshot === native)).toBe(true))
    await act(async () => { expect(await agents.result.current.patch({ runtime: external.runtime })).toBe(true) })
    expect(writing.result.current.snapshot).toEqual(external)
    expect(other.result.current.snapshot).toEqual(native)
    expect(mocks.requestJSON.mock.calls.filter(([, init]) => init?.method === 'PATCH')).toHaveLength(1)
  })

  it('shows a conflicting runtime application without silently retrying against the new revision', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    try {
      const view = renderHook(() => useConversationConfig({ mode: 'agent_chat', project_id: 'book', session_id: 'scene' }))
      await waitFor(() => expect(view.result.current.snapshot).toEqual(native))
      mocks.requestJSON.mockImplementation((_url: string, init?: RequestInit) =>
        init?.method === 'PATCH' ? Promise.reject(new APIError('Configuration changed', { status: 409 })) : Promise.resolve({ ...native, revision: 3 }))
      await act(async () => { expect(await view.result.current.patch({ runtime: external.runtime })).toBe(false) })
      expect(mocks.requestJSON.mock.calls.filter(([, init]) => init?.method === 'PATCH')).toHaveLength(1)
      expect(view.result.current.snapshot?.revision).toBe(3)
      expect(view.result.current.error).toContain('Configuration changed')
    } finally { warn.mockRestore() }
  })
})
