import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { APIError } from '@/lib/api-client/client'
import { readProjectFile, saveProjectFile, type ProjectFileDocument } from '@/lib/api-client/project-files'
import { configurationOverrides } from './ConfigurationForm'
import { SourceManifestEditor } from './DevelopmentDialogs'
import { extensionEntries } from './InstalledExtensions'
import { ExtensionConfiguration, InstalledExtensionSettings } from './InstalledExtensionSettings'
import { management, type CatalogEntry, type ConfigurationDocument, type DevelopmentSource, type Manifest, type Release } from './api'

vi.mock('./api', async (orig) => ({ ...(await orig<typeof import('./api')>()), management: vi.fn() }))
vi.mock('@/lib/api-client/project-files', () => ({ readProjectFile: vi.fn(), saveProjectFile: vi.fn() }))
const language = vi.hoisted(() => ({ value: 'en-US' }))
vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key, i18n: { language: language.value } }) }))
afterEach(() => { cleanup(); vi.resetAllMocks(); language.value = 'en-US' })

const configDoc: ConfigurationDocument = {
  revision: 'original', releaseId: 'release', overrides: {}, values: { enabled: false },
  form: { schema: { type: 'object', properties: { enabled: { type: 'boolean', title: 'Enable feature', description: 'Used at the next start.' } } }, defaults: { enabled: false }, uiSchema: {} },
}

const renderWithClient = (ui: React.ReactElement, client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) => ({ client, ...render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>) })

describe('extension directory and configuration', () => {
  it('lists installed releases, associates multiple sources, and omits removed or uninstalled drafts', () => {
    const manifest: Manifest = { id: 'test.game', version: '1.0.0', apiMajor: 1, minHostVersion: '0.6.0', name: { 'zh-CN': '游戏', 'en-US': 'Game' }, permissions: { required: [], optional: [] } }
    const source: DevelopmentSource = { developmentId: 'a', projectId: 'pa', relativePath: '.', kind: 'game', projectName: 'Source', manifest }
    const installed: CatalogEntry = { kind: 'game', id: manifest.id, enabled: true, currentRelease: 'release', grants: [], releases: [{ ref: { package: { kind: 'game', id: manifest.id }, releaseId: 'release' }, manifest, digest: 'abc', installedAt: '' }] }
    const broken = { ...source, developmentId: 'broken', manifest: undefined, messageKey: 'platform.sourceInvalid' }
    const copy = { ...source, developmentId: 'copy', projectId: 'pb' }
    expect(extensionEntries([source, copy, broken], [installed, { ...installed, kind: 'plugin' }])).toEqual([
      { key: 'installed:game:test.game', kind: 'game', sources: [source, copy], manifest, installed },
      { key: 'installed:plugin:test.game', kind: 'plugin', sources: [], manifest, installed: { ...installed, kind: 'plugin' } },
    ])
    expect(extensionEntries([source], [{ ...installed, removed: true }])).toEqual([])
    expect(configurationOverrides({ display: { scale: 2, theme: 'dark' }, tags: [], optional: {} }, { display: { scale: 1, theme: 'dark' }, tags: ['old'] })).toEqual({ display: { scale: 2 }, tags: [], optional: {} })
  })

  it('saves only changed values, advances revisions, preserves drafts across refresh/language, and resets on release change', async () => {
    const firstSave = { ...configDoc, revision: 'saved-once', values: { enabled: true }, overrides: { enabled: true } }
    vi.mocked(management).mockResolvedValueOnce(configDoc).mockResolvedValueOnce(firstSave).mockResolvedValueOnce({ ...configDoc, revision: 'saved-twice' })
    const saved = vi.fn()
    const { client, rerender } = renderWithClient(<ExtensionConfiguration kind="plugin" packageId="test.example" releaseId="release" onSaved={saved} />)
    const toggle = await screen.findByRole('switch', { name: 'Enable feature' })
    const save = screen.getByRole('button', { name: 'platform.settings.save' })
    expect(screen.getByText('Used at the next start.')).toBeVisible()
    fireEvent.click(toggle)
    await act(async () => { client.setQueryData(['platform', 'settings', 'plugin', 'test.example', 'release', 'en-US'], { ...configDoc, revision: 'external-change' }) })
    expect(toggle).toBeChecked()
    fireEvent.click(save)
    await waitFor(() => expect(saved).toHaveBeenCalledOnce())
    expect(management).toHaveBeenLastCalledWith('/packages/plugin/test.example/settings?locale=en-US', 'PUT', { releaseId: 'release', expectedRevision: 'original', overrides: { enabled: true } })
    expect(save).toBeDisabled()

    fireEvent.click(toggle)
    fireEvent.click(save)
    await waitFor(() => expect(saved).toHaveBeenCalledTimes(2))
    expect(management).toHaveBeenLastCalledWith('/packages/plugin/test.example/settings?locale=en-US', 'PUT', { releaseId: 'release', expectedRevision: 'saved-once', overrides: {} })

    vi.mocked(management).mockImplementation(() => new Promise(() => {}))
    fireEvent.click(toggle)
    language.value = 'zh-CN'
    rerender(<QueryClientProvider client={client}><ExtensionConfiguration kind="plugin" packageId="test.example" releaseId="release" onSaved={saved} /></QueryClientProvider>)
    expect(screen.getByRole('switch', { name: 'Enable feature' })).toBeChecked()
    rerender(<QueryClientProvider client={client}><ExtensionConfiguration kind="plugin" packageId="test.example" releaseId="new-release" onSaved={saved} /></QueryClientProvider>)
    expect(screen.getByRole('status')).toHaveTextContent('common.loading')
  })

  it('repairs invalid settings, edits range controls, and saves settings and permissions independently', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.mocked(management).mockResolvedValueOnce({ ...configDoc, problem: { messageKey: 'platform.errors.INVALID_TOML' } })
      .mockRejectedValueOnce(new APIError('conflict', { status: 409, payload: { messageKey: 'platform.errors.DOCUMENT_CONFLICT' } }))
    const saved = vi.fn()
    const first = renderWithClient(<ExtensionConfiguration kind="plugin" packageId="test.example" releaseId="release" onSaved={saved} />)
    fireEvent.click(await screen.findByRole('switch', { name: 'Enable feature' }))
    fireEvent.click(screen.getByRole('button', { name: 'platform.settings.save' }))
    await screen.findByText('platform.errors.DOCUMENT_CONFLICT')
    expect(saved).not.toHaveBeenCalled()
    first.unmount()

    vi.mocked(management).mockResolvedValueOnce({ ...configDoc, values: { volume: 60 }, form: { schema: { type: 'object', properties: { volume: { type: 'integer', title: 'Music volume', minimum: 0, maximum: 100, multipleOf: 5 } } }, defaults: { volume: 60 }, uiSchema: { volume: { 'ui:widget': 'range', 'ui:options': { suffix: '%' } } } } }).mockResolvedValueOnce(configDoc)
    const second = renderWithClient(<ExtensionConfiguration kind="plugin" packageId="test.example" releaseId="release" onSaved={saved} />)
    const slider = await screen.findByRole('slider', { name: 'Music volume' })
    expect(slider).toHaveAttribute('aria-valuetext', '60%')
    fireEvent.keyDown(slider, { key: 'ArrowRight' })
    fireEvent.click(screen.getByRole('button', { name: 'platform.settings.save' }))
    await waitFor(() => expect(management).toHaveBeenLastCalledWith('/packages/plugin/test.example/settings?locale=en-US', 'PUT', { releaseId: 'release', expectedRevision: 'original', overrides: { volume: 65 } }))
    second.unmount()

    const release: Release = {
      ref: { package: { kind: 'game', id: 'test.game' }, releaseId: 'r1' }, digest: 'digest', installedAt: '',
      manifest: { id: 'test.game', version: '1.0.0', apiMajor: 1, minHostVersion: '0.6.0', name: { 'en-US': 'Game', 'zh-CN': '游戏' }, settings: { schema: 'settings.json', defaults: 'defaults.toml' }, permissions: { required: ['gameData'], optional: ['tools.invoke'] } },
    }
    const item: CatalogEntry = { kind: 'game', id: 'test.game', enabled: true, currentRelease: 'r1', releases: [release], grants: ['gameData'] }
    const doc = { releaseId: 'r1', revision: 'original', values: { hints: true }, overrides: {}, form: { schema: { type: 'object', properties: { hints: { type: 'boolean', title: 'Show hints' } } }, defaults: { hints: true }, uiSchema: {} } }
    vi.mocked(management).mockResolvedValueOnce(doc).mockResolvedValueOnce({ ok: true }).mockResolvedValueOnce({ ...doc, revision: 'saved', values: { hints: false }, overrides: { hints: false } })
    const onDirty = vi.fn()
    renderWithClient(<InstalledExtensionSettings item={item} release={release} active onDirtyChange={onDirty} onSaved={vi.fn()} />)
    const setting = await screen.findByRole('switch', { name: 'Show hints' })
    const permission = screen.getByRole('switch', { name: 'platform.permission.tools.invoke' })
    fireEvent.click(setting); fireEvent.click(permission)
    fireEvent.click(screen.getByRole('button', { name: 'platform.settings.savePermissions' }))
    await waitFor(() => expect(management).toHaveBeenCalledWith('/packages/game/test.game/permissions', 'PUT', { releaseId: 'r1', grants: ['gameData', 'tools.invoke'] }))
    expect(onDirty).toHaveBeenLastCalledWith(true)
    fireEvent.click(screen.getByRole('button', { name: 'platform.settings.save' }))
    await waitFor(() => expect(onDirty).toHaveBeenLastCalledWith(false))
  })
})

describe('SourceManifestEditor', () => {
  it('finishes the initial read across refresh signals and preserves other languages and advanced fields on save', async () => {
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
    const flush = onFlushChange.mock.lastCall![0]
    await act(async () => { expect(await flush()).toBe(true) })
    const [project, path, content, revision] = vi.mocked(saveProjectFile).mock.lastCall!
    expect([project, path, revision]).toEqual(['project', 'denova.game.json', 'r1'])
    expect(JSON.parse(content)).toEqual({ ...manifest, name: { ...manifest.name, 'en-US': 'Garden revised' }, game: { ...manifest.game, cover: 'images/cover.png' } })
  })
})
