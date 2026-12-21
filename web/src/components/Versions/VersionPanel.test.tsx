import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { registerDirtyDraftGuard } from '@/hooks/useAutoSave'
import { TestQueryClientProvider } from '@/test/query-client'
import type { VersionDiff, VersionEntry, VersionRestorePlan, VersionStatus } from '@/lib/api'
import { VersionPanel } from './VersionPanel'

const apiMocks = vi.hoisted(() => ({
  getVersionStatus: vi.fn(),
  getVersions: vi.fn(),
  getVersionDiff: vi.fn(),
  getVersionRestorePlan: vi.fn(),
  restoreVersion: vi.fn(),
  createVersion: vi.fn(),
}))

vi.mock('@/lib/api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/lib/api')>()
  return {
    ...actual,
    getVersionStatus: apiMocks.getVersionStatus,
    getVersions: apiMocks.getVersions,
    getVersionDiff: apiMocks.getVersionDiff,
    getVersionRestorePlan: apiMocks.getVersionRestorePlan,
    restoreVersion: apiMocks.restoreVersion,
    createVersion: apiMocks.createVersion,
  }
})

const v1: VersionEntry = {
  id: '1111111111111111111111111111111111111111',
  message: '第一章初稿',
  created_at: '2026-12-21T08:00:00Z',
  source: 'manual',
  file_count: 1,
  total_bytes: 120,
  changed_paths: ['chapters/ch01.md'],
}

const statusData: VersionStatus = {
  has_versions: true,
  clean: false,
  latest: v1,
  changes: [{ path: 'chapters/ch01.md', status: 'modified' }],
  auto: { timed_enabled: true, timed_interval_minutes: 10, retention: 100 },
}

const diffData: VersionDiff = {
  version: v1,
  comparison: 'parent',
  changes: [{ path: 'chapters/ch01.md', status: 'modified' }],
  files: [{ path: 'chapters/ch01.md', status: 'modified', original: 'old', modified: 'new', text: true, binary: false }],
  files_complete: true,
  text: true,
  binary: false,
}

const restorePlan: VersionRestorePlan = {
  target: v1,
  scope: 'workspace',
  paths: ['chapters/ch01.md'],
  changes: [{ path: 'chapters/ch01.md', status: 'modified', text: true, binary: false }],
  will_create_backup: true,
  current_dirty: true,
}

function renderPanel(onWorkspaceChanged = vi.fn()) {
  apiMocks.getVersionStatus.mockResolvedValue(statusData)
  apiMocks.getVersions.mockResolvedValue([v1])
  apiMocks.getVersionDiff.mockResolvedValue(diffData)
  apiMocks.getVersionRestorePlan.mockResolvedValue(restorePlan)
  apiMocks.restoreVersion.mockResolvedValue({
    message: 'ok',
    target: v1,
    restored_paths: ['chapters/ch01.md'],
    scope: 'workspace',
  })
  return render(
    <TestQueryClientProvider>
      <VersionPanel projectId="proj-1" workspace="/tmp/book" onWorkspaceChanged={onWorkspaceChanged} />
    </TestQueryClientProvider>,
  )
}

describe('VersionPanel draft coordination before restore', () => {
  afterEach(() => vi.clearAllMocks())

  it('flushes hidden auto-saved drafts before fetching restore plan and restoring', async () => {
    const user = userEvent.setup()
    const callOrder: string[] = []
    let dirty = true
    const off = registerDirtyDraftGuard({
      workspace: 'proj-1',
      fileName: 'chapters/ch01.md',
      hasUnsavedChanges: () => dirty,
      quitState: () => (dirty ? 'auto' : 'clean'),
      flush: vi.fn(async () => { callOrder.push('flush'); dirty = false; return true }),
    })

    try {
      const onWorkspaceChanged = vi.fn()
      renderPanel(onWorkspaceChanged)
      apiMocks.getVersionRestorePlan.mockImplementation(async () => { callOrder.push('plan'); return restorePlan })
      apiMocks.restoreVersion.mockImplementation(async () => {
        callOrder.push('restore')
        return { message: 'ok', target: v1, restored_paths: ['chapters/ch01.md'], scope: 'workspace' }
      })

      await user.click(await screen.findByRole('button', { name: '恢复版本' }))
      const confirm = await screen.findByRole('button', { name: '确认回滚' })
      await user.click(confirm)

      await waitFor(() => expect(apiMocks.restoreVersion).toHaveBeenCalledWith('proj-1', v1.id, undefined))
      expect(callOrder).toEqual(['flush', 'plan', 'restore'])
      expect(onWorkspaceChanged).toHaveBeenCalledWith(['chapters/ch01.md'])
    } finally {
      off()
    }
  })

  it('prompts on hidden manual drafts and discards them before restore when requested', async () => {
    const user = userEvent.setup()
    const callOrder: string[] = []
    let dirty = true
    const discard = vi.fn(() => { callOrder.push('discard'); dirty = false })
    const off = registerDirtyDraftGuard({
      workspace: 'proj-1',
      fileName: 'chapters/ch01.md',
      hasUnsavedChanges: () => dirty,
      quitState: () => (dirty ? 'manual' : 'clean'),
      flush: vi.fn(async () => { dirty = false; return true }),
      discard,
    })

    try {
      renderPanel()
      apiMocks.restoreVersion.mockImplementation(async () => {
        callOrder.push('restore')
        return { message: 'ok', target: v1, restored_paths: ['chapters/ch01.md'], scope: 'workspace' }
      })

      await user.click(await screen.findByRole('button', { name: '恢复版本' }))
      expect(await screen.findByRole('alert')).toHaveTextContent('chapters/ch01.md')
      await user.click(screen.getByRole('button', { name: '放弃草稿并恢复' }))

      await waitFor(() => expect(apiMocks.restoreVersion).toHaveBeenCalledTimes(1))
      expect(discard).toHaveBeenCalledTimes(1)
      expect(callOrder).toEqual(['discard', 'restore'])
    } finally {
      off()
    }
  })
})
