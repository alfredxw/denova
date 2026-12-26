import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { getBooks, getProjectLoreItems, type BookRecord } from '@/lib/api'
import { refreshProjectSettings, patchProjectSettings } from '@/features/settings/api'
import type { LayeredSettings } from '@/features/settings/types'
import { getActorStates, getEventPackages, getGamePlanningTemplates, getImagePresets, getInteractiveTellers, getRuleSystems } from '../api'
import { gamePlanningTemplateName } from '../story-helpers'
import { narrativeStyleName } from '../narrative-style'
import { gameDefaultFields, selectedGameDefaults, type GameCreationDefaults, type GameDefaultField } from '../game-creation-defaults'
import { GameDefaultsSelection, type GameDefaultOption } from './GameDefaultsSelection'

export function GameDefaultsDialog({ defaults, projectID: initialProjectID = '', onClose }: { defaults: GameCreationDefaults; projectID?: string; onClose: () => void }) {
  const { t } = useTranslation()
  const [projectID, setProjectID] = useState(initialProjectID)
  const [books, setBooks] = useState<BookRecord[]>([])
  const [loaded, setLoaded] = useState<{ projectID: string; settings: LayeredSettings; options: GameDefaultOption[] }>()
  const [selected, setSelected] = useState<GameDefaultField[]>([])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [reload, setReload] = useState(0)
  const defaultsKey = JSON.stringify(defaults)
  const defaultsRef = useRef(defaults)
  defaultsRef.current = defaults

  useEffect(() => {
    if (initialProjectID) return
    let alive = true
    void getBooks().then((b) => { if (alive) setBooks(b) }).catch((e) => { console.error('[game-defaults] failed to load books', e); if (alive) setError(t('gameDefaults.loadFailed')) })
    return () => { alive = false }
  }, [initialProjectID, t])

  useEffect(() => {
    if (!projectID) return
    const currentDefaults = defaultsRef.current
    let alive = true
    setLoaded(undefined); setError('')
    void Promise.all([refreshProjectSettings(projectID), getProjectLoreItems(projectID), getInteractiveTellers(), getImagePresets(), getGamePlanningTemplates(), getActorStates(), getRuleSystems(), getEventPackages()])
      .then(([settings, lore, narrative, images, planning, actors, rules, events]) => {
        if (!alive) return
        const catalogs: Partial<Record<GameDefaultField, { id: string; name: string; invalid?: boolean }[]>> = {
          narrative_style_id: narrative.map((i) => ({ ...i, name: narrativeStyleName(i, t) })), image_preset_id: images,
          planning_template_id: planning.map((i) => ({ ...i, name: gamePlanningTemplateName(i, t) })),
          actor_state_id: actors, rule_system_id: rules, event_package_ids: events,
        }
        const describe = (vals: GameCreationDefaults, field: GameDefaultField) => {
          if (field === 'default_background') {
            const bg = vals.default_background
            if (bg?.mode === 'none') return { name: t('gameDefaults.none'), available: true }
            const item = lore.find((i) => i.id === bg?.item_id && i.enabled)
            const asset = item?.resolved_materials?.find((a) => a.id === bg?.asset_id && a.path && a.mime_type.startsWith('image/'))
            return { name: asset ? `${item!.name} · ${asset.name}` : t('gameDefaults.unavailable'), available: !!asset }
          }
          const v = vals[field]
          const ids = Array.isArray(v) ? v : v === '' ? [] : [v as string]
          const found = ids.map((id) => catalogs[field]?.find((i) => i.id === id && !i.invalid))
          return { name: ids.length ? found.map((i) => i?.name || t('gameDefaults.unavailable')).join(' · ') : t('gameDefaults.none'), available: found.every(Boolean) }
        }
        const cur = settings.workspace?.game_creation_defaults
        const options = gameDefaultFields.filter((f) => currentDefaults[f] !== undefined).map((field) => ({
          field, ...describe(currentDefaults, field), previous: cur?.[field] !== undefined ? describe(cur, field).name : undefined,
        }))
        setLoaded({ projectID, settings, options })
        setSelected(options.filter((o) => o.available && o.previous === undefined).map((o) => o.field))
      }).catch((e) => { console.error('[game-defaults] failed to load resource choices', e); if (alive) setError(t('gameDefaults.loadFailed')) })
    return () => { alive = false }
  }, [defaultsKey, projectID, reload, t])

  const save = async (clear = false) => {
    if (loaded?.projectID !== projectID) return
    setBusy(true); setError('')
    try {
      await patchProjectSettings(projectID, 'workspace', { game_creation_defaults: clear ? null : selectedGameDefaults(defaults, selected) }, loaded.settings.revisions?.workspace)
      toast.success(t('gameDefaults.saved')); onClose()
    } catch (e) { console.error('[game-defaults] failed to save book defaults', e); setError(e instanceof Error ? e.message : t('gameDefaults.saveFailed')) }
    finally { setBusy(false) }
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose() }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader><DialogTitle>{t('gameDefaults.title')}</DialogTitle><DialogDescription>{t('gameDefaults.help')}</DialogDescription></DialogHeader>
        {!initialProjectID && (
          <Select value={projectID} onValueChange={setProjectID} disabled={busy}>
            <SelectTrigger aria-label={t('market.import.project')}><SelectValue placeholder={t('market.import.selectProject')} /></SelectTrigger>
            <SelectContent>{books.filter((b) => b.project_id).map((b) => <SelectItem key={b.project_id} value={b.project_id!}>{b.name}</SelectItem>)}</SelectContent>
          </Select>
        )}
        {loaded?.projectID === projectID && <GameDefaultsSelection options={loaded.options} selected={selected} onChange={setSelected} disabled={busy} />}
        {!loaded && projectID && !error && <p role="status" className="text-sm text-muted-foreground">{t('common.loading')}</p>}
        {error && <div role="alert" className="space-y-2 text-sm text-destructive"><p>{error}</p><Button variant="outline" onClick={() => setReload((v) => v + 1)} disabled={busy}>{t('common.retry')}</Button></div>}
        <DialogFooter className="flex-wrap">
          {loaded?.settings.workspace?.game_creation_defaults && <Button variant="ghost" disabled={busy} onClick={() => void save(true)}>{t('gameDefaults.clear')}</Button>}
          <Button variant="outline" disabled={busy} onClick={onClose}>{t('common.cancel')}</Button>
          <Button disabled={busy || loaded?.projectID !== projectID || !selected.length} onClick={() => void save()}>{t('common.save')}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
