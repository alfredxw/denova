import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { GamePlayer } from './GamePlayer'
import { ProjectDevelopmentTools } from './ProjectDevelopmentTools'
import { management, type Instance, type RuntimeSnapshot } from './api'

vi.mock('./api', () => ({ management: vi.fn().mockResolvedValue([]), platformError: () => 'handoff failed' }))
vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key, i18n: { language: 'en-US' } }) }))
vi.mock('next-themes', () => ({ useTheme: () => ({ resolvedTheme: 'dark' }) }))
vi.mock('./development-context', () => ({
  useProjectDevelopment: () => ({ sources: [], source: { developmentId: 'source', projectId: 'project', relativePath: '.', kind: 'game', manifest: { id: 'test.game' } } }),
  useDevelopmentContext: { getState: () => ({ recordFeedback: vi.fn() }) },
}))
vi.mock('./DevelopmentDialogs', () => ({
  DevelopmentPreviewDialog: ({ onPlay, onClose }: { onPlay: (runtime: RuntimeSnapshot) => void; onClose: () => void }) => (
    <button onClick={() => { onPlay({ id: 'preview', viewUrl: 'http://127.0.0.1:18090/view', context: { environment: 'preview', scope: { projectId: 'project' }, source: { package: { id: 'test.game' } } } } as RuntimeSnapshot); onClose() }}>Open preview</button>
  ),
  BuildTerminal: () => null,
  SourceManifestEditor: () => null,
}))
vi.mock('./extension-navigation', () => ({ openInstalledExtension: vi.fn() }))

afterEach(() => { cleanup(); vi.resetAllMocks(); vi.mocked(management).mockResolvedValue([] as never) })

const id = '12345678-1234-1234-1234-123456789abc'
const runtime = (environment: 'preview' | 'installed') => ({
  id: 'current', viewUrl: 'http://127.0.0.1:18090/view',
  context: { environment, scope: { projectId: 'book' }, source: { package: { id: 'engine' } } },
}) as RuntimeSnapshot

function postFrameMessage(data: Record<string, unknown>, source?: MessageEventSource | null) {
  const frame = screen.getByTitle('platform.gameFrame') as HTMLIFrameElement
  fireEvent(window, new MessageEvent('message', { source: source ?? frame.contentWindow, origin: 'http://127.0.0.1:18090', data }))
}

describe('GamePlayer handoff and exit handshake', () => {
  it.each(['preview', 'installed'] as const)('opens another %s instance in the same project and engine', async (environment) => {
    const instance = { instanceId: id, projectId: 'book', gameId: 'engine', preview: environment === 'preview' } as Instance
    vi.mocked(management).mockImplementation(async (path) => {
      if (path === '/runtimes/current/stop') expect(screen.queryByTitle('platform.gameFrame')).toBeNull()
      return instance as never
    })
    const onOpenInstance = vi.fn()
    render(<GamePlayer runtime={runtime(environment)} visible onExit={vi.fn()} onOpenInstance={onOpenInstance} />)
    postFrameMessage({ type: 'denova:open-instance', instanceId: id })
    await waitFor(() => expect(onOpenInstance).toHaveBeenCalledWith(instance))
    expect(management).toHaveBeenCalledWith('/runtimes/current/stop', 'POST', {})
  })

  it.each([
    { projectId: 'other-book', gameId: 'engine', preview: true },
    { projectId: 'book', gameId: 'other-engine', preview: true },
    { projectId: 'book', gameId: 'engine', preview: false },
  ])('rejects a different scope: %j', async (instance) => {
    vi.mocked(management).mockResolvedValue(instance)
    const onOpenInstance = vi.fn()
    render(<GamePlayer runtime={runtime('preview')} visible onExit={vi.fn()} onOpenInstance={onOpenInstance} />)
    postFrameMessage({ type: 'denova:open-instance', instanceId: id })
    await screen.findByText('platform.errors.PERMISSION_DENIED')
    expect(onOpenInstance).not.toHaveBeenCalled()
    expect(management).not.toHaveBeenCalledWith('/runtimes/current/stop', 'POST', {})
  })

  it('shows navigation failure and keeps overlay menu controls mounted over the same frame', async () => {
    vi.mocked(management).mockResolvedValue({ instanceId: id, projectId: 'book', gameId: 'engine', preview: true })
    render(<GamePlayer runtime={runtime('preview')} visible onExit={vi.fn()} menuContent={<button>Saved stories</button>} onOpenInstance={async () => { throw new Error('Child runtime unavailable') }} />)
    postFrameMessage({ type: 'denova:open-instance', instanceId: id })
    await screen.findByText('handoff failed')
    const frame = screen.getByTitle('platform.gameFrame')
    fireEvent.click(screen.getByRole('button', { name: 'platform.storyMenu' }))
    expect(screen.getByText('Saved stories')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'common.close' }))
    expect(screen.getByTitle('platform.gameFrame')).toBe(frame)
  })

  it('protects host Agent work on plugin close and disposes clean frames before revoking runtimes', async () => {
    const onExit = vi.fn(), onStop = vi.fn().mockResolvedValue(undefined)
    const props = { runtime: runtime('installed'), visible: true, onExit, onStop, variant: 'plugin' as const }
    const view = render(<GamePlayer {...props} externalBusy />)
    const frame = screen.getByTitle('platform.plugins.frame')
    fireEvent.click(screen.getByRole('button', { name: 'platform.plugins.panelMenu' }))
    fireEvent.click(screen.getByRole('button', { name: 'platform.plugins.closePanel' }))
    expect(screen.getByRole('dialog', { name: 'platform.plugins.closePanel' })).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'common.cancel' }))
    expect(screen.getByTitle('platform.plugins.frame')).toBe(frame)
    expect(onStop).not.toHaveBeenCalled()
    view.rerender(<GamePlayer {...props} externalBusy={false} />)
    fireEvent.click(screen.getByRole('button', { name: 'platform.plugins.panelMenu' }))
    fireEvent.click(screen.getByRole('button', { name: 'platform.plugins.closePanel' }))
    await waitFor(() => expect(onExit).toHaveBeenCalledTimes(1))
    expect(onStop).toHaveBeenCalledTimes(1)
  })

  it('honors exit-guard handshake, rejects refusal without exiting, and rehydrates on failed stop', async () => {
    vi.mocked(management).mockResolvedValue(undefined)
    const onExit = vi.fn()
    render(<GamePlayer runtime={runtime('installed')} visible onExit={onExit} />)
    const frame = screen.getByTitle('platform.gameFrame') as HTMLIFrameElement
    const post = vi.spyOn(frame.contentWindow!, 'postMessage')
    postFrameMessage({ type: 'denova:ready', nonce: 'init', exitGuard: true })
    postFrameMessage({ type: 'denova:exit' })
    const firstReq = post.mock.calls.find(([v]) => v.type === 'denova:prepare-exit')![0]
    postFrameMessage({ type: 'denova:exit-ready', requestId: 'wrong', ok: true })
    postFrameMessage({ type: 'denova:exit-ready', requestId: firstReq.requestId, ok: true }, window)
    expect(management).not.toHaveBeenCalled()
    postFrameMessage({ type: 'denova:exit-ready', requestId: firstReq.requestId, ok: false })
    await screen.findByText('platform.exitNotReady')
    expect(screen.getByTitle('platform.gameFrame')).toBe(frame)

    vi.mocked(management).mockRejectedValueOnce(new Error('Stop failed'))
    postFrameMessage({ type: 'denova:exit' })
    const secondReq = post.mock.calls.filter(([v]) => v.type === 'denova:prepare-exit').at(-1)![0]
    postFrameMessage({ type: 'denova:exit-ready', requestId: secondReq.requestId, ok: true })
    await screen.findByText('handoff failed')
    expect(screen.getByTitle('platform.gameFrame')).not.toBe(frame)
    expect(onExit).not.toHaveBeenCalled()
  })
})

describe('ProjectDevelopmentTools', () => {
  it('saves before checking, allows stopping preview when save fails, and honors frame exit guard', async () => {
    const beforeAction = vi.fn().mockResolvedValue(false)
    const view = render(<QueryClientProvider client={new QueryClient()}><ProjectDevelopmentTools projectId="project" visible refreshSignal={0} beforeAction={beforeAction} onOpenFile={vi.fn()} /></QueryClientProvider>)
    fireEvent.click(screen.getByRole('button', { name: 'platform.preview' }))
    await waitFor(() => expect(beforeAction).toHaveBeenCalled())
    expect(vi.mocked(management).mock.calls.some(([path]) => path.endsWith('/check'))).toBe(false)

    beforeAction.mockResolvedValue(true)
    vi.mocked(management).mockImplementation(async (path) => (path.endsWith('/check') ? ({ candidateId: 'candidate', manifest: { id: 'test.game', version: '1.0.0' }, files: [] } as never) : ([] as never)))
    fireEvent.click(screen.getByRole('button', { name: 'platform.preview' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Open preview' }))
    const frame = await screen.findByTitle('platform.gameFrame') as HTMLIFrameElement
    const post = vi.spyOn(frame.contentWindow!, 'postMessage')
    postFrameMessage({ type: 'denova:ready', nonce: 'init', exitGuard: true })
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(post.mock.calls.some(([v]) => v.type === 'denova:prepare-exit')).toBe(true))
    const req = post.mock.calls.find(([v]) => v.type === 'denova:prepare-exit')![0]
    postFrameMessage({ type: 'denova:exit-ready', requestId: req.requestId, ok: false })
    await screen.findByText('platform.exitNotReady')
    expect(management).not.toHaveBeenCalledWith('/runtimes/preview/stop', 'POST', {})

    beforeAction.mockClear().mockResolvedValue(false)
    postFrameMessage({ type: 'denova:ready', nonce: 'init', exitGuard: false })
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(management).toHaveBeenCalledWith('/runtimes/preview/stop', 'POST', {}))
    expect(beforeAction).not.toHaveBeenCalled()
    view.unmount()
  })
})
