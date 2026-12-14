import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import i18n from '@/i18n'
import { fetchSettings } from '@/features/settings/api'
import { remoteAccessQuery } from '@/features/remote-access/api'
import { APIError } from '@/lib/api-client/client'
import { readProjectFile, saveProjectFile, type ProjectFileDocument } from '@/lib/api-client/project-files'
import { queryClient as appQueryClient } from '@/lib/query-client'
import { configurationOverrides } from './ConfigurationForm'
import { GamePlayer } from './GamePlayer'
import { ExtensionConfiguration, extensionEntries, InstalledExtensionSettings } from './InstalledExtensions'
import { ProjectDevelopmentTools, SourceManifestEditor } from './ProjectDevelopmentTools'
import { hostOnlyManagement, management, platformError, type CatalogEntry, type ConfigurationDocument, type DevelopmentSource, type Instance, type Manifest, type Release, type RuntimeSnapshot } from './api'

vi.mock('./api', async (orig) => ({ ...(await orig<typeof import('./api')>()), management: vi.fn().mockResolvedValue([]) }))
vi.mock('@/lib/api-client/project-files', () => ({ readProjectFile: vi.fn(), saveProjectFile: vi.fn() }))
vi.mock('@/features/settings/api', () => ({ fetchSettings: vi.fn().mockResolvedValue({ effective: {} }) }))
vi.mock('next-themes', () => ({ useTheme: () => ({ resolvedTheme: 'dark' }) }))
vi.mock('./development-context', () => ({
  useProjectDevelopment: () => ({ sources: [], source: { developmentId: 'source', projectId: 'project', relativePath: '.', kind: 'game', manifest: { id: 'test.game' } } }),
  useDevelopmentContext: { getState: () => ({ recordFeedback: vi.fn() }) },
}))
vi.mock('./extension-navigation', () => ({ openInstalledExtension: vi.fn(), importExtensionSource: vi.fn(), openExtensionSource: vi.fn(), startExtensionGame: vi.fn() }))
const language = vi.hoisted(() => ({ value: 'en-US' }))
vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key, i18n: { language: language.value } }) }))

const originalLanguage = i18n.language
afterEach(async () => {
  cleanup(); vi.resetAllMocks(); vi.unstubAllGlobals()
  vi.mocked(management).mockResolvedValue([] as never)
  vi.mocked(fetchSettings).mockResolvedValue({ effective: {} } as never)
  language.value = 'en-US'
  appQueryClient.removeQueries({ queryKey: remoteAccessQuery.queryKey })
  await i18n.changeLanguage(originalLanguage)
})

const renderWithClient = (ui: React.ReactElement, client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) =>
  ({ client, ...render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>) })

const id = '12345678-1234-1234-1234-123456789abc'
const makeRuntime = (environment: 'preview' | 'installed') => ({
  id: 'current', viewUrl: 'http://127.0.0.1:18090/view',
  context: { environment, scope: { projectId: 'book' }, source: { package: { id: 'engine' } } },
}) as RuntimeSnapshot
const postFrame = (data: Record<string, unknown>, source?: MessageEventSource | null) => {
  const frame = screen.getByTitle('platform.gameFrame') as HTMLIFrameElement
  fireEvent(window, new MessageEvent('message', { source: source ?? frame.contentWindow, origin: 'http://127.0.0.1:18090', data }))
}

describe('platform API diagnostics and host-only routes', () => {
  it.each(['zh-CN', 'en-US'])('localizes and sanitizes platformError diagnostics in %s', async (lang) => {
    await i18n.changeLanguage(lang)
    const msg = platformError(new APIError('HTTP 503', {
      status: 503, code: 'RUNTIME_FAILED', requestID: 'request-story',
      details: { operation: 'GET /api/platform/manage/instances', backend_version: 'dev', platform: 'darwin/arm64' },
      payload: { messageKey: 'platform.errors.RUNTIME_FAILED', diagnostic: 'batch identity conflict', document: 'private story content' },
    }))
    expect(msg).toContain(i18n.t('platform.errors.RUNTIME_FAILED'))
    for (const part of ['identity conflict', 'RUNTIME_FAILED', '503', 'request-story', 'darwin/arm64']) expect(msg).toContain(part)
    expect(msg).not.toContain('private story content')

    const sanitized = platformError(new APIError('HTTP 503', { status: 503, payload: { messageKey: 'unknown.key', diagnostic: 'open /Users/alice/story.jsonl: denied; api_key=secret-value' } }))
    expect(sanitized).toContain(i18n.t('platform.errors.RUNTIME_FAILED')); expect(sanitized).toContain('denied')
    expect(sanitized).not.toContain('/Users/alice'); expect(sanitized).not.toContain('secret-value')
    expect(platformError(new Error('Connection closed'))).toContain('Connection closed')
    expect(platformError(undefined)).toBe(i18n.t('platform.errors.RUNTIME_FAILED'))
  })

  it('classifies LAN-allowed vs host-only management routes and blocks remote browsers fast', async () => {
    for (const [p, m] of [['/runtimes', 'GET'], ['/catalog', 'GET'], ['/development', 'GET'], ['/development/dev1/build', 'GET'], ['/packages/plugin', 'GET'], ['/instances/one', 'PATCH'], ['/instances/one', 'DELETE'], ['/runtimes/one/consumers/two', 'DELETE'], ['/projects/p1/plugins/example/content', 'POST'], ['/instances/one/stop', 'POST'], ['/runtimes/one/stop', 'POST'], ['/game-preferences', 'PATCH'], ['/projects/p1/extensions', 'PUT']]) {
      expect(hostOnlyManagement(p, m), `${m} ${p}`).toBe(false)
    }
    for (const [p, m] of [['/', 'POST'], ['', 'GET'], ['/instances/one/export', 'GET'], ['/development/dev1/check', 'GET'], ['/packages/plugin/example/update', 'GET'], ['/instances', 'POST'], ['/instances/one/open', 'POST'], ['/instances/one/upgrade', 'POST'], ['/plugin-actions/open', 'POST'], ['/runtimes/plugin', 'POST'], ['/packages/install', 'POST'], ['/packages/plugin/example', 'PATCH'], ['/development/link', 'POST'], ['/candidates/one', 'DELETE']]) {
      expect(hostOnlyManagement(p, m), `${m} ${p}`).toBe(true)
    }
    const actual = await vi.importActual<typeof import('./api')>('./api')
    appQueryClient.setQueryData(remoteAccessQuery.queryKey, { local: false, authenticated: true })
    const fetchMock = vi.fn(); vi.stubGlobal('fetch', fetchMock)
    await expect(actual.management('/instances/one/open', 'POST', {})).rejects.toMatchObject({ code: 'LOCAL_HOST_ONLY' })
    expect(fetchMock).not.toHaveBeenCalled()
  })
})

describe('GamePlayer handoff, plugin close guard, and ProjectDevelopmentTools', () => {
  it('hands off same-scope instances, rejects cross-scope requests, and preserves frame menu on error', async () => {
    const inst = { instanceId: id, projectId: 'book', gameId: 'engine', preview: true } as Instance
    vi.mocked(management).mockImplementation(async (p) => { if (p === '/runtimes/current/stop') expect(screen.queryByTitle('platform.gameFrame')).toBeNull(); return inst as never })
    const onOpen = vi.fn()
    const v1 = render(<GamePlayer runtime={makeRuntime('preview')} visible onExit={vi.fn()} onOpenInstance={onOpen} />)
    postFrame({ type: 'denova:open-instance', instanceId: id })
    await waitFor(() => expect(onOpen).toHaveBeenCalledWith(inst))
    expect(management).toHaveBeenCalledWith('/runtimes/current/stop', 'POST', {})
    v1.unmount()

    for (const bad of [{ projectId: 'other', gameId: 'engine', preview: true }, { projectId: 'book', gameId: 'other', preview: true }, { projectId: 'book', gameId: 'engine', preview: false }]) {
      vi.mocked(management).mockResolvedValue(bad); const spy = vi.fn()
      const v = render(<GamePlayer runtime={makeRuntime('preview')} visible onExit={vi.fn()} onOpenInstance={spy} />)
      postFrame({ type: 'denova:open-instance', instanceId: id })
      await screen.findByText('platform.errors.PERMISSION_DENIED')
      expect(spy).not.toHaveBeenCalled(); v.unmount()
    }

    vi.mocked(management).mockResolvedValue(inst)
    render(<GamePlayer runtime={makeRuntime('preview')} visible onExit={vi.fn()} menuContent={<button>Saved stories</button>} onOpenInstance={async () => { throw new Error('Child runtime unavailable') }} />)
    postFrame({ type: 'denova:open-instance', instanceId: id })
    await screen.findByText(/Child runtime unavailable/)
    const frame = screen.getByTitle('platform.gameFrame')
    fireEvent.click(screen.getByRole('button', { name: 'platform.storyMenu' }))
    expect(screen.getByText('Saved stories')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'common.close' }))
    expect(screen.getByTitle('platform.gameFrame')).toBe(frame)
  })

  it('guards plugin close while busy and honors exit-guard handshake with rehydration on failed stop', async () => {
    const onExit = vi.fn(), onStop = vi.fn().mockResolvedValue(undefined)
    const props = { runtime: makeRuntime('installed'), visible: true, onExit, onStop, variant: 'plugin' as const }
    const v1 = render(<GamePlayer {...props} externalBusy />)
    fireEvent.click(screen.getByRole('button', { name: 'platform.plugins.panelMenu' }))
    fireEvent.click(screen.getByRole('button', { name: 'platform.plugins.closePanel' }))
    expect(screen.getByRole('dialog', { name: 'platform.plugins.closePanel' })).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'common.cancel' }))
    expect(onStop).not.toHaveBeenCalled()
    v1.rerender(<GamePlayer {...props} externalBusy={false} />)
    fireEvent.click(screen.getByRole('button', { name: 'platform.plugins.panelMenu' }))
    fireEvent.click(screen.getByRole('button', { name: 'platform.plugins.closePanel' }))
    await waitFor(() => expect(onExit).toHaveBeenCalledOnce())
    v1.unmount()

    vi.mocked(management).mockResolvedValue(undefined)
    const onExit2 = vi.fn()
    render(<GamePlayer runtime={makeRuntime('installed')} visible onExit={onExit2} />)
    const frame = screen.getByTitle('platform.gameFrame') as HTMLIFrameElement
    const post = vi.spyOn(frame.contentWindow!, 'postMessage')
    postFrame({ type: 'denova:ready', nonce: 'init', exitGuard: true })
    postFrame({ type: 'denova:exit' })
    const firstReq = post.mock.calls.find(([v]) => v.type === 'denova:prepare-exit')![0]
    postFrame({ type: 'denova:exit-ready', requestId: 'wrong', ok: true })
    postFrame({ type: 'denova:exit-ready', requestId: firstReq.requestId, ok: true }, window)
    expect(management).not.toHaveBeenCalled()
    postFrame({ type: 'denova:exit-ready', requestId: firstReq.requestId, ok: false })
    await screen.findByText('platform.exitNotReady')

    vi.mocked(management).mockRejectedValueOnce(new Error('Stop failed'))
    postFrame({ type: 'denova:exit' })
    const secondReq = post.mock.calls.filter(([v]) => v.type === 'denova:prepare-exit').at(-1)![0]
    postFrame({ type: 'denova:exit-ready', requestId: secondReq.requestId, ok: true })
    await screen.findByText(/Stop failed/)
    expect(screen.getByTitle('platform.gameFrame')).not.toBe(frame)
    expect(onExit2).not.toHaveBeenCalled()
  })

  it('saves before preview check and honors exit guard when closing development preview', async () => {
    const beforeAction = vi.fn().mockResolvedValue(false)
    const view = renderWithClient(<ProjectDevelopmentTools projectId="project" visible refreshSignal={0} beforeAction={beforeAction} onOpenFile={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'platform.preview' }))
    await waitFor(() => expect(beforeAction).toHaveBeenCalled())
    expect(vi.mocked(management).mock.calls.some(([p]) => p.endsWith('/check'))).toBe(false)

    beforeAction.mockResolvedValue(true)
    const manifest = { id: 'test.game', version: '1.0.0', name: { 'en-US': 'Test', 'zh-CN': '测试' }, permissions: { required: [], optional: [] } }
    vi.mocked(management).mockImplementation(async (p, method) => {
      if (p.endsWith('/check')) return { candidateId: 'cand-1', kind: 'game', manifest, files: [] } as never
      if (p.includes('/setup')) return { revision: 'r1', releaseId: '', form: null, overrides: {}, values: {}, models: [] } as never
      if (p.endsWith('/prepare-preview')) return { ref: { releaseId: 'rel-1' }, manifest } as never
      if (p === '/instances' && method === 'POST') return { instanceId: 'inst-1' } as never
      if (p === '/instances/inst-1/open') return { id: 'preview', viewUrl: 'http://127.0.0.1:18090/view', context: { environment: 'preview', scope: { projectId: 'project' }, source: { package: { id: 'test.game' } } } } as never
      return [] as never
    })
    fireEvent.click(screen.getByRole('button', { name: 'platform.preview' }))
    fireEvent.click(await screen.findByRole('button', { name: 'platform.startPreview' }))
    const frame = await screen.findByTitle('platform.gameFrame') as HTMLIFrameElement
    const post = vi.spyOn(frame.contentWindow!, 'postMessage')
    postFrame({ type: 'denova:ready', nonce: 'init', exitGuard: true })
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(post.mock.calls.some(([v]) => v.type === 'denova:prepare-exit')).toBe(true))
    const req = post.mock.calls.find(([v]) => v.type === 'denova:prepare-exit')![0]
    postFrame({ type: 'denova:exit-ready', requestId: req.requestId, ok: false })
    await screen.findByText('platform.exitNotReady')
    expect(management).not.toHaveBeenCalledWith('/runtimes/preview/stop', 'POST', {})

    beforeAction.mockClear().mockResolvedValue(false)
    postFrame({ type: 'denova:ready', nonce: 'init', exitGuard: false })
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(management).toHaveBeenCalledWith('/runtimes/preview/stop', 'POST', {}))
    expect(beforeAction).not.toHaveBeenCalled()
    view.unmount()
  })
})

describe('extension directory, settings, permissions, and SourceManifestEditor', () => {
  const configDoc: ConfigurationDocument = {
    revision: 'original', releaseId: 'release', overrides: {}, values: { enabled: false },
    form: { schema: { type: 'object', properties: { enabled: { type: 'boolean', title: 'Enable feature', description: 'Used at the next start.' } } }, defaults: { enabled: false }, uiSchema: {} },
  }

  it('indexes installed entries, computes configuration overrides, and saves settings/permissions independently', async () => {
    const manifest: Manifest = { id: 'test.game', version: '1.0.0', apiMajor: 1, minHostVersion: '0.6.0', name: { 'zh-CN': '游戏', 'en-US': 'Game' }, permissions: { required: [], optional: [] } }
    const source: DevelopmentSource = { developmentId: 'a', projectId: 'pa', relativePath: '.', kind: 'game', projectName: 'Source', manifest }
    const installed: CatalogEntry = { kind: 'game', id: manifest.id, enabled: true, currentRelease: 'release', grants: [], releases: [{ ref: { package: { kind: 'game', id: manifest.id }, releaseId: 'release' }, manifest, digest: 'abc', installedAt: '' }] }
    expect(extensionEntries([source, { ...source, developmentId: 'copy', projectId: 'pb' }, { ...source, developmentId: 'broken', manifest: undefined }], [installed, { ...installed, kind: 'plugin' }])).toHaveLength(2)
    expect(extensionEntries([source], [{ ...installed, removed: true }])).toEqual([])
    expect(configurationOverrides({ display: { scale: 2, theme: 'dark' }, tags: [], optional: {} }, { display: { scale: 1, theme: 'dark' }, tags: ['old'] })).toEqual({ display: { scale: 2 }, tags: [], optional: {} })

    const firstSave = { ...configDoc, revision: 'saved-once', values: { enabled: true }, overrides: { enabled: true } }
    vi.mocked(management).mockResolvedValueOnce(configDoc).mockResolvedValueOnce(firstSave).mockResolvedValueOnce({ ...configDoc, revision: 'saved-twice' })
    const saved = vi.fn()
    const { client, rerender, unmount } = renderWithClient(<ExtensionConfiguration kind="plugin" packageId="test.example" releaseId="release" onSaved={saved} />)
    const toggle = await screen.findByRole('switch', { name: 'Enable feature' })
    fireEvent.click(toggle)
    await act(async () => { client.setQueryData(['platform', 'settings', 'plugin', 'test.example', 'release', 'en-US'], { ...configDoc, revision: 'external' }) })
    expect(toggle).toBeChecked()
    fireEvent.click(screen.getByRole('button', { name: 'platform.settings.save' }))
    await waitFor(() => expect(saved).toHaveBeenCalledOnce())
    expect(management).toHaveBeenLastCalledWith('/packages/plugin/test.example/settings?locale=en-US', 'PUT', { releaseId: 'release', expectedRevision: 'original', overrides: { enabled: true } })

    vi.mocked(management).mockImplementation(() => new Promise(() => {}))
    fireEvent.click(toggle); language.value = 'zh-CN'
    rerender(<QueryClientProvider client={client}><ExtensionConfiguration kind="plugin" packageId="test.example" releaseId="release" onSaved={saved} /></QueryClientProvider>)
    expect(screen.getByRole('switch', { name: 'Enable feature' })).not.toBeChecked()
    rerender(<QueryClientProvider client={client}><ExtensionConfiguration kind="plugin" packageId="test.example" releaseId="new-release" onSaved={saved} /></QueryClientProvider>)
    expect(screen.getByRole('status')).toHaveTextContent('common.loading')
    unmount()

    vi.spyOn(console, 'error').mockImplementation(() => {})
    const release: Release = {
      ref: { package: { kind: 'game', id: 'test.game' }, releaseId: 'r1' }, digest: 'd', installedAt: '',
      manifest: { ...manifest, settings: { schema: 's.json', defaults: 'd.toml' }, permissions: { required: ['gameData'], optional: ['tools.invoke'] } },
    }
    const item: CatalogEntry = { kind: 'game', id: 'test.game', enabled: true, currentRelease: 'r1', releases: [release], grants: ['gameData'] }
    const doc = { releaseId: 'r1', revision: 'original', values: { hints: true }, overrides: {}, form: { schema: { type: 'object', properties: { hints: { type: 'boolean', title: 'Show hints' } } }, defaults: { hints: true }, uiSchema: {} } }
    vi.mocked(management).mockResolvedValueOnce(doc).mockResolvedValueOnce({ ok: true }).mockResolvedValueOnce({ ...doc, revision: 'saved', values: { hints: false }, overrides: { hints: false } })
    const onDirty = vi.fn()
    renderWithClient(<InstalledExtensionSettings item={item} release={release} active onDirtyChange={onDirty} onSaved={vi.fn()} />)
    fireEvent.click(await screen.findByRole('switch', { name: 'Show hints' }))
    fireEvent.click(screen.getByRole('switch', { name: 'platform.permission.tools.invoke' }))
    fireEvent.click(screen.getByRole('button', { name: 'platform.settings.savePermissions' }))
    await waitFor(() => expect(management).toHaveBeenCalledWith('/packages/game/test.game/permissions', 'PUT', { releaseId: 'r1', grants: ['gameData', 'tools.invoke'] }))
    expect(onDirty).toHaveBeenLastCalledWith(true)
    fireEvent.click(screen.getByRole('button', { name: 'platform.settings.save' }))
    await waitFor(() => expect(onDirty).toHaveBeenLastCalledWith(false))
  })

  it('preserves other languages and advanced fields in SourceManifestEditor across refresh signals', async () => {
    const manifest = { id: 'test.game', version: '1.0.0', name: { 'zh-CN': '花园', 'en-US': 'Garden' }, permissions: { required: ['gameData'] }, game: { viewId: 'stage', storage: { kind: 'self', saveFormat: 'garden-v1' } }, development: { build: { command: 'node', args: ['--check', 'game.mjs'] } } }
    const doc: ProjectFileDocument = { project_id: 'project', path: 'denova.game.json', content: JSON.stringify(manifest), revision: 'r1', kind: 'text', mime_type: 'application/json', editable: true, size: 200 }
    const onFlushChange = vi.fn()
    let finish!: (value: ProjectFileDocument) => void
    vi.mocked(readProjectFile).mockReturnValueOnce(new Promise((resolve) => { finish = resolve })).mockResolvedValue(doc)
    vi.mocked(saveProjectFile).mockResolvedValue({ project_id: 'project', path: doc.path, revision: 'r2', changed: true })
    const props = { source: { developmentId: 'project', projectId: 'project', projectName: 'Garden', relativePath: '.', kind: 'game' as const }, onSaved: vi.fn(), onOpenFile: vi.fn(), onFlushChange }

    const view = render(<SourceManifestEditor {...props} refreshSignal={0} />)
    view.rerender(<SourceManifestEditor {...props} refreshSignal={1} />)
    expect(readProjectFile).toHaveBeenCalledTimes(1)
    await act(async () => finish(doc))
    await waitFor(() => expect(screen.getByLabelText('platform.extensionName')).toHaveValue('Garden'))
    fireEvent.change(screen.getByLabelText('platform.extensionName'), { target: { value: 'Garden revised' } })
    fireEvent.change(screen.getByLabelText('platform.sourceCover'), { target: { value: 'images/cover.png' } })
    await act(async () => { expect(await onFlushChange.mock.lastCall![0]()).toBe(true) })
    const [project, path, content, revision] = vi.mocked(saveProjectFile).mock.lastCall!
    expect([project, path, revision]).toEqual(['project', 'denova.game.json', 'r1'])
    expect(JSON.parse(content)).toEqual({ ...manifest, name: { ...manifest.name, 'en-US': 'Garden revised' }, game: { ...manifest.game, cover: 'images/cover.png' } })
  })
})
