import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { MobileWorkspaceHeaderScope } from '@/components/layout/mobile-workspace-header'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { StoryPicker, type StoryPickerProps } from '@/features/interactive/components/StoryPicker'
import { useLocalAccess } from '@/features/remote-access/api'
import { BUILTIN_GAME_ID, localized, management, managementBase, platformError, type CatalogEntry, type GamePreferences, type Instance, type RuntimeSnapshot } from './api'
import { useGameCreationRequest } from './extension-navigation'
import { GamePlayer } from './GamePlayer'
import { GameStoryContext, type GameChoice } from './game-story-context'

const instanceKey = (id: string) => `game:${id}`
const readSelection = (key: string) => { try { return localStorage.getItem(key) ?? '' } catch { return '' } }

/** Blends package saves into the existing story picker without introducing a game landing page. */
export function GameStories({ projectId, active, builtinPicker, createStoryNonce = 0, selectBuiltinStoryNonce = 0, children }: {
  projectId: string; active: boolean; builtinPicker: StoryPickerProps; createStoryNonce?: number; selectBuiltinStoryNonce?: number; children: ReactNode
}) {
  const { t, i18n } = useTranslation()
  const client = useQueryClient()
  const local = useLocalAccess()
  const storageKey = `denova.game-story-selection.${projectId}`
  const [selectedId, setSelectedId] = useState(() => readSelection(storageKey))
  const [creating, setCreating] = useState(false)
  const [choice, setChoice] = useState<string | null>(null)
  const requestedGame = useGameCreationRequest((s) => s.gameId)
  const catalog = useQuery({ queryKey: ['platform', 'catalog'], queryFn: () => management<CatalogEntry[]>('/catalog'), enabled: active && local, staleTime: 30_000 })
  const installed = useMemo(() => (catalog.data ?? []).filter((item) => item.kind === 'game'), [catalog.data])
  const needsInstances = active && local && (installed.length > 0 || Boolean(selectedId))
  const instances = useQuery({ queryKey: ['platform', 'instances'], queryFn: () => management<Instance[]>('/instances'), enabled: needsInstances, staleTime: 15_000 })
  const preferences = useQuery({ queryKey: ['platform', 'game-preferences'], queryFn: () => management<GamePreferences>('/game-preferences'), enabled: active && local && installed.length > 0, staleTime: 30_000 })
  const saves = useMemo(() => (instances.data ?? []).filter((item) => !item.preview && item.projectId === projectId), [instances.data, projectId])
  const selected = useMemo(() => saves.find((item) => item.instanceId === selectedId), [saves, selectedId])
  const choices = useMemo<GameChoice[]>(() => {
    const list: GameChoice[] = [{ id: BUILTIN_GAME_ID, name: t('platform.builtin.title') }]
    for (const item of installed) {
      if (!item.enabled || item.removed || item.unavailableReason) continue
      const release = item.releases.find((r) => r.ref.releaseId === item.currentRelease)
      if (release) list.push({ id: item.id, name: localized(release.manifest.name, i18n.language), manifest: release.manifest, releaseId: release.ref.releaseId })
    }
    return list
  }, [i18n.language, installed, t])
  const preferred = preferences.data?.defaultGameId ?? BUILTIN_GAME_ID
  const defaultGameId = choices.some((item) => item.id === preferred) ? preferred : BUILTIN_GAME_ID
  const selectedGameId = choices.some((item) => item.id === choice) ? choice! : defaultGameId

  useEffect(() => {
    if (!active || !projectId || !requestedGame || !catalog.isSuccess) return
    const available = catalog.data.some((item) => item.kind === 'game' && item.id === requestedGame && item.enabled && !item.removed && !item.unavailableReason && item.releases.some((r) => r.ref.releaseId === item.currentRelease))
    useGameCreationRequest.setState({ gameId: null })
    if (!available) { toast.error(t('platform.errors.DEPENDENCY_UNAVAILABLE')); return }
    setSelectedId(''); setChoice(requestedGame); setCreating(true)
    console.info('[game-stories] New story setup opened', { gameId: requestedGame, projectId })
  }, [active, projectId, requestedGame, catalog.isSuccess, catalog.data, t])

  useEffect(() => {
    try { if (selectedId) localStorage.setItem(storageKey, selectedId); else localStorage.removeItem(storageKey) }
    catch (error) { console.warn('[game-stories] Failed to store navigation preference', { error }) }
  }, [selectedId, storageKey])
  useEffect(() => { if (createStoryNonce > 0) { setSelectedId(''); setChoice(null); setCreating(true) } }, [createStoryNonce])
  useEffect(() => { if (selectBuiltinStoryNonce > 0) { setCreating(false); setSelectedId('') } }, [selectBuiltinStoryNonce])
  useEffect(() => { if (instances.isSuccess && selectedId && !selected) setSelectedId('') }, [instances.isSuccess, selectedId, selected])

  const refresh = useCallback(() => client.invalidateQueries({ queryKey: ['platform', 'instances'] }), [client])
  const picker = useMemo<StoryPickerProps>(() => ({
    ...builtinPicker,
    stories: [...builtinPicker.stories, ...saves.map((inst) => ({
      id: instanceKey(inst.instanceId), title: inst.title, updated_at: inst.createdAt,
      gameName: localized(installed.find((item) => item.id === inst.gameId)?.releases.find((r) => r.ref.releaseId === inst.releaseId)?.manifest.name, i18n.language) || t('platform.type.game'),
    }))].sort((a, b) => b.updated_at.localeCompare(a.updated_at)),
    currentStoryId: selected ? instanceKey(selected.instanceId) : builtinPicker.currentStoryId,
    onSelect: (id) => { setCreating(false); if (id.startsWith('game:')) setSelectedId(id.slice(5)); else { setSelectedId(''); builtinPicker.onSelect(id) } },
    onCreate: () => { setSelectedId(''); setChoice(null); setCreating(true) },
    onDeleteStories: async (ids) => {
      const builtin = ids.filter((id) => !id.startsWith('game:'))
      const ops = ids.filter((id) => id.startsWith('game:')).map((id) => management(`/instances/${id.slice(5)}`, 'DELETE'))
      if (builtin.length) ops.push(Promise.resolve(builtinPicker.onDeleteStories(builtin)))
      const results = await Promise.allSettled(ops)
      await refresh()
      const failure = results.find((r) => r.status === 'rejected')
      if (failure?.status === 'rejected') throw failure.reason
    },
    onRenameStory: async (id, title) => {
      if (id.startsWith('game:')) { await management(`/instances/${id.slice(5)}`, 'PATCH', { title }); await refresh() }
      else await builtinPicker.onRenameStory?.(id, title)
    },
  }), [builtinPicker, i18n.language, installed, refresh, saves, selected, t])
  const error = catalog.error || instances.error || preferences.error

  const contextValue = useMemo(() => ({
    projectId, creating, setCreating, selectedGameId, chooseGame: setChoice, defaultGameId, choices, picker,
    setDefault: async () => { await management('/game-preferences', 'PATCH', { defaultGameId: selectedGameId }); await client.invalidateQueries({ queryKey: ['platform', 'game-preferences'] }) },
    createInstalled: async (title: string, setup: { models: Record<string, string>; configuration: Record<string, unknown> }, storyId?: string) => {
      const game = choices.find((item) => item.id === selectedGameId)
      if (!game?.releaseId) throw new Error('Selected game is unavailable')
      const instance = await management<Instance>('/instances', 'POST', { gameId: game.id, releaseId: game.releaseId, title: title.trim() || game.name, projectId, models: setup.models, setup: setup.configuration, ...(storyId ? { storyId } : {}) })
      client.setQueryData<Instance[]>(['platform', 'instances'], (prev) => [...(prev ?? []), instance])
      setSelectedId(instance.instanceId); setCreating(false)
      await refresh()
    },
  }), [choices, client, creating, defaultGameId, picker, projectId, refresh, selectedGameId])

  return (
    <GameStoryContext.Provider value={contextValue}>
      {error && <InlineErrorNotice className="m-3" message={platformError(error)} />}
      {selected && <InstalledGameStory key={selected.instanceId} instance={selected} item={installed.find((item) => item.id === selected.gameId)} active={active} picker={picker} onRefresh={() => { void refresh() }} />}
      <MobileWorkspaceHeaderScope visible={!selected}>
        <div hidden={Boolean(selected)} className={selected ? 'hidden' : 'flex min-h-0 flex-1 flex-col'}>{children}</div>
      </MobileWorkspaceHeaderScope>
    </GameStoryContext.Provider>
  )
}

function InstalledGameStory({ instance, item, active, picker, onRefresh }: {
  instance: Instance; item?: CatalogEntry; active: boolean; picker: StoryPickerProps; onRefresh: () => void
}) {
  const { t, i18n } = useTranslation()
  const { resolvedTheme } = useTheme()
  const queryClient = useQueryClient()
  const hostLocal = useLocalAccess()
  const [runtime, setRuntime] = useState<RuntimeSnapshot | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [upgrade, setUpgrade] = useState<string | null>(null)
  const release = item?.releases.find((r) => r.ref.releaseId === instance.releaseId)
  const gameName = localized(release?.manifest.name, i18n.language) || t('platform.type.game')
  const available = Boolean(item?.enabled) && !item?.removed && !item?.unavailableReason

  const open = async () => {
    setBusy(true); setError('')
    try { setRuntime(await management(`/instances/${instance.instanceId}/open`, 'POST', { locale: i18n.language, theme: resolvedTheme })) }
    catch (cause) { setError(platformError(cause)) } finally { setBusy(false) }
  }

  useEffect(() => {
    if (!active || !available || !hostLocal) return
    let cancelled = false
    setBusy(true)
    void management<RuntimeSnapshot>(`/instances/${instance.instanceId}/open`, 'POST', { locale: i18n.language, theme: resolvedTheme })
      .then((value) => { if (!cancelled) { setRuntime(value); setError('') } })
      .catch((cause) => { if (!cancelled) setError(platformError(cause)) })
      .finally(() => { if (!cancelled) setBusy(false) })
    return () => { cancelled = true }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [instance.instanceId, active, available, hostLocal])

  const storyControls = (
    <div className="flex flex-wrap items-center gap-2">
      <StoryPicker {...picker} />
      <Badge variant="outline" className="max-w-full truncate">{gameName}{release ? ` · ${release.manifest.version}` : ''}</Badge>
      <Button size="sm" variant="ghost" onClick={() => {
        if (!hostLocal) { setError(t('platform.errors.LOCAL_HOST_ONLY')); return }
        window.location.href = `${managementBase}/instances/${instance.instanceId}/export`
      }}>{t('platform.exportSave')}</Button>
      {item && item.currentRelease !== instance.releaseId && (
        <Button size="sm" variant="outline" disabled={busy || !hostLocal || !available} onClick={() => { setError(''); setUpgrade(item.currentRelease) }}>{t('platform.github.useInstalledUpdate')}</Button>
      )}
    </div>
  )

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-background">
      {!runtime && <div data-slot="game-story-header" className="border-b px-3 py-2">{storyControls}</div>}
      {!runtime && error && <InlineErrorNotice className="m-3" message={error} />}
      {runtime ? (
        <GamePlayer runtime={runtime} title={instance.title} visible={active} menuContent={storyControls} onExit={() => setRuntime(null)} onOpenInstance={(created) => {
          queryClient.setQueryData<Instance[]>(['platform', 'instances'], (prev) => [...(prev ?? []).filter((i) => i.instanceId !== created.instanceId), created])
          picker.onSelect(instanceKey(created.instanceId))
        }} />
      ) : (
        <div className="flex flex-1 flex-col items-center justify-center gap-4 p-6 text-center">
          <h2 className="break-words text-lg font-semibold">{instance.title}</h2>
          {!available && <p className="max-w-md text-sm text-muted-foreground">{t('platform.savedGameUnavailable')}</p>}
          {!hostLocal && <p className="max-w-md text-sm text-muted-foreground">{t('platform.errors.LOCAL_HOST_ONLY')}</p>}
          <Button disabled={busy || !hostLocal || !available} onClick={() => void open()}>{t(busy ? 'common.loading' : 'platform.continue')}</Button>
        </div>
      )}
      <Dialog open={Boolean(upgrade)} onOpenChange={(next) => { if (!next && !busy) setUpgrade(null) }}>
        <DialogContent>
          <DialogHeader><DialogTitle>{t('platform.github.useInstalledUpdate')}</DialogTitle><DialogDescription>{t('platform.upgradeDescription')}</DialogDescription></DialogHeader>
          {error && <InlineErrorNotice message={error} />}
          <DialogFooter>
            <Button variant="outline" disabled={busy} onClick={() => setUpgrade(null)}>{t('common.cancel')}</Button>
            <Button disabled={busy} onClick={() => {
              setBusy(true)
              void management(`/instances/${instance.instanceId}/upgrade`, 'POST', { releaseId: upgrade })
                .then(() => { setUpgrade(null); setRuntime(null); onRefresh() })
                .catch((cause) => { console.error('[extensions] game update failed', { instanceId: instance.instanceId, releaseId: upgrade, error: cause }); setError(platformError(cause)) })
                .finally(() => setBusy(false))
            }}>{t('platform.confirm')}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
