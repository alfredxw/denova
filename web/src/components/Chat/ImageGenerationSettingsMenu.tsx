import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Bot, BrainCircuit, ImagePlus, Images } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { DropdownMenuGroup, DropdownMenuItem, DropdownMenuSub, DropdownMenuSubContent } from '@/components/ui/dropdown-menu'
import { customAgentsForRuntime } from '@/features/agents/CustomAgentSelect'
import { createSettingsMergePatch, fetchProjectSettings, fetchSettings, patchProjectSettings, patchSettings, refreshProjectSettings, refreshSettings } from '@/features/settings/api'
import { DEFAULT_IMAGE_API_PROFILE_ID, imageAPIProfileID, imageAPIProfileLabel, imageAPIProfilesWithDefault } from '@/features/settings/image-profiles'
import { DEFAULT_MODEL_PROFILE_ID, modelProfileID, modelProfileLabel, selectableModelProfiles } from '@/features/settings/model-profiles'
import { GLOBAL_SETTINGS_TARGET, projectSettingsTarget, subscribeSettingsTarget } from '@/features/settings/query'
import type { LayeredSettings, Settings } from '@/features/settings/types'
import { saveWithRevisionRecovery } from '@/lib/revision-conflict'
import { ComposerMenuSubTrigger, PersistedSettingsMenuSub, type PersistedSettingsMenuOption } from './ComposerMenuRow'

type Selection = { kind: 'language' | 'image' | 'agent'; value: string }
interface ModelMenuOption extends PersistedSettingsMenuOption { currentLabel: string }
const BUILTIN_IMAGE_AGENT_ID = '__builtin_image_agent__'

const resolveCurrentID = (settings: LayeredSettings | null, kind: Selection['kind']) =>
  kind === 'agent' ? settings?.effective.default_image_agent_id?.trim() || BUILTIN_IMAGE_AGENT_ID
    : kind === 'image' ? settings?.effective.default_image_api_profile_id?.trim() || DEFAULT_IMAGE_API_PROFILE_ID
      : settings?.effective.agent_models?.image?.profile_id?.trim() || settings?.effective.agent_models?.default?.profile_id?.trim() || DEFAULT_MODEL_PROFILE_ID

const applySelection = (s: Settings, sel: Selection): Settings =>
  sel.kind === 'agent' ? { ...s, default_image_agent_id: sel.value === BUILTIN_IMAGE_AGENT_ID ? '' : sel.value }
    : sel.kind === 'image' ? { ...s, default_image_api_profile_id: sel.value }
      : { ...s, agent_models: { ...s.agent_models, image: { ...s.agent_models?.image, profile_id: sel.value } } }

const includeCurrent = (options: ModelMenuOption[], id: string) =>
  !id || options.some((o) => o.id === id) ? options : [{ id, label: id, currentLabel: id }, ...options]

/** Groups every image-generation choice under one composer entry in Writing and Game modes. */
export function ImageGenerationSettingsMenu({ children, disabled = false, projectId = '' }: { children: ReactNode; disabled?: boolean; projectId?: string }) {
  const { t } = useTranslation()
  const [settings, setSettings] = useState<LayeredSettings | null>(null)
  const [saving, setSaving] = useState<Selection | null>(null)
  const [error, setError] = useState<string | null>(null)
  const mountedRef = useRef(true)
  const seqRef = useRef(0)

  useEffect(() => {
    mountedRef.current = true
    const seq = ++seqRef.current
    ;(projectId ? fetchProjectSettings(projectId) : fetchSettings()).then(
      (next) => { if (mountedRef.current && seq === seqRef.current) { setSettings(next); setError(null) } },
      (cause) => {
        if (!mountedRef.current || seq !== seqRef.current) return
        console.error('[ImageGenerationSettingsMenu] failed to load Image Agent model settings', cause)
        setError(cause instanceof Error ? cause.message : String(cause))
      },
    )
    const unsub = subscribeSettingsTarget(projectId ? projectSettingsTarget(projectId) : GLOBAL_SETTINGS_TARGET, (snap) => { if (mountedRef.current) setSettings(snap) })
    return () => { mountedRef.current = false; seqRef.current += 1; unsub() }
  }, [projectId])

  const select = useCallback(async (sel: Selection) => {
    if (!settings || saving || resolveCurrentID(settings, sel.kind) === sel.value) return
    setSaving(sel); setError(null)
    const layer: 'user' | 'workspace' = sel.kind === 'agent' ? (projectId ? 'workspace' : 'user')
      : (!projectId || sel.kind === 'language') ? 'user'
        : (Boolean(settings.workspace.default_image_api_profile_id?.trim()) || settings.workspace.image_api_profiles?.some((p) => imageAPIProfileID(p) === sel.value)) ? 'workspace' : 'user'
    let patchBaseline = settings[layer]
    try {
      const next = await saveWithRevisionRecovery({
        baseline: patchBaseline, draft: applySelection(patchBaseline, sel), revision: settings.revisions?.[layer],
        save: (draft, rev) => projectId ? patchProjectSettings(projectId, layer, createSettingsMergePatch(patchBaseline, draft), rev) : patchSettings(layer, createSettingsMergePatch(patchBaseline, draft), rev),
        loadLatest: async () => { const latest = projectId ? await refreshProjectSettings(projectId) : await refreshSettings(); return { value: latest[layer], revision: latest.revisions?.[layer] } },
        rebase: (_b, _d, latest) => { patchBaseline = latest; return applySelection(latest, sel) },
      })
      if (mountedRef.current) { seqRef.current += 1; setSettings(next) }
    } catch (cause) {
      if (!mountedRef.current) return
      console.error('[ImageGenerationSettingsMenu] failed to save Image Agent model selection', { ...sel, error: cause })
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally { if (mountedRef.current) setSaving(null) }
  }, [projectId, saving, settings])

  const formatOpt = useCallback((id: string, label: string, defaultID: string, meta?: string): ModelMenuOption => ({
    id, currentLabel: label, meta, label: id === defaultID ? t('chat.modelProfile.defaultProfile', { label }) : t('chat.modelProfile.profile', { id, label }),
  }), [t])

  const menus = useMemo(() => [
    {
      kind: 'language' as const, icon: BrainCircuit, label: t('chat.imageAgentModels.language'), emptyLabel: t('chat.imageAgentModels.languageEmpty'),
      options: settings ? selectableModelProfiles(settings.effective).map((p) => { const id = modelProfileID(p); return formatOpt(id, modelProfileLabel(p) || id, DEFAULT_MODEL_PROFILE_ID, p.model?.trim()) }).filter((o) => Boolean(o.id)) : [],
    },
    {
      kind: 'agent' as const, icon: Bot, label: t('agents.custom.imageDefault'), emptyLabel: t('agents.image.title'),
      options: includeCurrent([
        { id: BUILTIN_IMAGE_AGENT_ID, label: t('agents.image.title'), currentLabel: t('agents.image.title') },
        ...customAgentsForRuntime(settings?.effective.custom_agents, 'image').filter((a): a is typeof a & { id: string } => Boolean(a.id)).map((a) => ({ id: a.id, label: a.name || a.id, currentLabel: a.name || a.id, meta: a.description })),
      ], resolveCurrentID(settings, 'agent')),
    },
    {
      kind: 'image' as const, icon: ImagePlus, label: t('chat.imageAgentModels.image'), emptyLabel: t('chat.imageAgentModels.imageEmpty'),
      options: settings ? includeCurrent(imageAPIProfilesWithDefault(settings.effective).map((p) => { const id = imageAPIProfileID(p); return formatOpt(id, imageAPIProfileLabel(p) || id, DEFAULT_IMAGE_API_PROFILE_ID, p.model?.trim() || p.comfyui?.workflow_name?.trim()) }).filter((o) => Boolean(o.id)), resolveCurrentID(settings, 'image')) : [],
    },
  ], [formatOpt, settings, t])

  return (
    <DropdownMenuGroup>
      <DropdownMenuSub>
        <ComposerMenuSubTrigger icon={Images} label={t('chat.imageGenerationOptions')} disabled={disabled} aria-label={t('chat.imageGenerationOptions')} />
        <DropdownMenuSubContent className="w-72 max-w-[calc(100vw-1rem)] border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2 text-[var(--nova-text)] max-[700px]:[translate:calc(-100%+0.5rem)_0]">
          {menus.map(({ kind, icon, label, emptyLabel, options }) => {
            const value = saving?.kind === kind ? saving.value : resolveCurrentID(settings, kind)
            return <PersistedSettingsMenuSub key={kind} icon={icon} label={label} currentLabel={options.find((o) => o.id === value)?.currentLabel || value} value={value} options={options} saving={saving?.kind === kind} disabled={disabled || !settings} emptyLabel={emptyLabel} onValueChange={(v) => select({ kind, value: v })} />
          })}
          {error && <DropdownMenuItem disabled className="text-xs text-[var(--nova-danger)]">{t('chat.imageAgentModels.saveFailed', { error })}</DropdownMenuItem>}
          {children}
        </DropdownMenuSubContent>
      </DropdownMenuSub>
    </DropdownMenuGroup>
  )
}
