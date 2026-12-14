import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Bot, BrainCircuit, ImagePlus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { DropdownMenuItem } from '@/components/ui/dropdown-menu'
import {
  createSettingsMergePatch, fetchProjectSettings, fetchSettings,
  patchProjectSettings, patchSettings, refreshProjectSettings, refreshSettings,
} from '@/features/settings/api'
import { GLOBAL_SETTINGS_TARGET, projectSettingsTarget, subscribeSettingsTarget } from '@/features/settings/query'
import { DEFAULT_IMAGE_API_PROFILE_ID, imageAPIProfileID, imageAPIProfileLabel, imageAPIProfilesWithDefault } from '@/features/settings/image-profiles'
import { DEFAULT_MODEL_PROFILE_ID, modelProfileID, modelProfileLabel, selectableModelProfiles } from '@/features/settings/model-profiles'
import type { LayeredSettings, Settings } from '@/features/settings/types'
import { customAgentsForRuntime } from '@/features/agents/CustomAgentSelect'
import { saveWithRevisionRecovery } from '@/lib/revision-conflict'
import { PersistedSettingsMenuSub, type PersistedSettingsMenuOption } from './ComposerMenuRow'

type Selection = { kind: 'language' | 'image' | 'agent'; value: string }
interface ModelMenuOption extends PersistedSettingsMenuOption { currentLabel: string }

const BUILTIN_IMAGE_AGENT_ID = '__builtin_image_agent__'

const resolveCurrentID = (settings: LayeredSettings | null, kind: Selection['kind']) => {
  if (kind === 'agent') return settings?.effective.default_image_agent_id?.trim() || BUILTIN_IMAGE_AGENT_ID
  if (kind === 'image') return settings?.effective.default_image_api_profile_id?.trim() || DEFAULT_IMAGE_API_PROFILE_ID
  return settings?.effective.agent_models?.image?.profile_id?.trim()
    || settings?.effective.agent_models?.default?.profile_id?.trim()
    || DEFAULT_MODEL_PROFILE_ID
}

const applySelection = (settings: Settings, selection: Selection): Settings => {
  if (selection.kind === 'agent') return { ...settings, default_image_agent_id: selection.value === BUILTIN_IMAGE_AGENT_ID ? '' : selection.value }
  if (selection.kind === 'image') return { ...settings, default_image_api_profile_id: selection.value }
  return { ...settings, agent_models: { ...settings.agent_models, image: { ...settings.agent_models?.image, profile_id: selection.value } } }
}

const includeCurrentOption = (options: ModelMenuOption[], currentID: string) =>
  (!currentID || options.some((o) => o.id === currentID)) ? options : [{ id: currentID, label: currentID, currentLabel: currentID }, ...options]

export function ImageAgentModelSettingsMenu({ disabled = false, projectId = '' }: { disabled?: boolean; projectId?: string }) {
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
        console.error('[ImageAgentModelSettingsMenu.tsx] failed to load Image Agent model settings', cause)
        setError(cause instanceof Error ? cause.message : String(cause))
      },
    )
    const unsub = subscribeSettingsTarget(projectId ? projectSettingsTarget(projectId) : GLOBAL_SETTINGS_TARGET, (snap) => {
      if (mountedRef.current) setSettings(snap)
    })
    return () => { mountedRef.current = false; seqRef.current += 1; unsub() }
  }, [projectId])

  const select = useCallback(async (selection: Selection) => {
    if (!settings || saving || resolveCurrentID(settings, selection.kind) === selection.value) return
    setSaving(selection)
    setError(null)
    const layer: 'user' | 'workspace' = selection.kind === 'agent'
      ? (projectId ? 'workspace' : 'user')
      : (!projectId || selection.kind === 'language') ? 'user'
      : (Boolean(settings.workspace.default_image_api_profile_id?.trim()) || settings.workspace.image_api_profiles?.some((p) => imageAPIProfileID(p) === selection.value))
        ? 'workspace' : 'user'
    let patchBaseline = settings[layer]
    try {
      const next = await saveWithRevisionRecovery({
        baseline: patchBaseline,
        draft: applySelection(patchBaseline, selection),
        revision: settings.revisions?.[layer],
        save: (draft, revision) => projectId
          ? patchProjectSettings(projectId, layer, createSettingsMergePatch(patchBaseline, draft), revision)
          : patchSettings(layer, createSettingsMergePatch(patchBaseline, draft), revision),
        loadLatest: async () => {
          const latest = projectId ? await refreshProjectSettings(projectId) : await refreshSettings()
          return { value: latest[layer], revision: latest.revisions?.[layer] }
        },
        rebase: (_prevBase, _prevDraft, latest) => { patchBaseline = latest; return applySelection(latest, selection) },
      })
      if (mountedRef.current) { seqRef.current += 1; setSettings(next) }
    } catch (cause) {
      if (!mountedRef.current) return
      console.error('[ImageAgentModelSettingsMenu.tsx] failed to save Image Agent model selection', { ...selection, error: cause })
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      if (mountedRef.current) setSaving(null)
    }
  }, [projectId, saving, settings])

  const formatProfileOption = useCallback((id: string, label: string, defaultID: string, meta?: string): ModelMenuOption => ({
    id, currentLabel: label, meta,
    label: id === defaultID ? t('chat.modelProfile.defaultProfile', { label }) : t('chat.modelProfile.profile', { id, label }),
  }), [t])

  const languageOptions = useMemo(() => (
    settings ? selectableModelProfiles(settings.effective)
      .map((p) => { const id = modelProfileID(p); return formatProfileOption(id, modelProfileLabel(p) || id, DEFAULT_MODEL_PROFILE_ID, p.model?.trim()) })
      .filter((o) => Boolean(o.id)) : []
  ), [formatProfileOption, settings])

  const imageOptions = useMemo(() => (
    settings ? includeCurrentOption(
      imageAPIProfilesWithDefault(settings.effective)
        .map((p) => { const id = imageAPIProfileID(p); return formatProfileOption(id, imageAPIProfileLabel(p) || id, DEFAULT_IMAGE_API_PROFILE_ID, p.model?.trim() || p.comfyui?.workflow_name?.trim()) })
        .filter((o) => Boolean(o.id)),
      resolveCurrentID(settings, 'image'),
    ) : []
  ), [formatProfileOption, settings])

  const agentOptions = useMemo(() => {
    const builtinLabel = t('agents.image.title')
    const options: ModelMenuOption[] = [
      { id: BUILTIN_IMAGE_AGENT_ID, label: builtinLabel, currentLabel: builtinLabel },
      ...customAgentsForRuntime(settings?.effective.custom_agents, 'image')
        .filter((a): a is typeof a & { id: string } => Boolean(a.id))
        .map((a) => ({ id: a.id, label: a.name || a.id, currentLabel: a.name || a.id, meta: a.description })),
    ]
    return includeCurrentOption(options, resolveCurrentID(settings, 'agent'))
  }, [settings, t])

  const controlsDisabled = disabled || !settings
  const menus = [
    { kind: 'language' as const, icon: BrainCircuit, label: t('chat.imageAgentModels.language'), emptyLabel: t('chat.imageAgentModels.languageEmpty'), options: languageOptions },
    { kind: 'agent' as const, icon: Bot, label: t('agents.custom.imageDefault'), emptyLabel: t('agents.image.title'), options: agentOptions },
    { kind: 'image' as const, icon: ImagePlus, label: t('chat.imageAgentModels.image'), emptyLabel: t('chat.imageAgentModels.imageEmpty'), options: imageOptions },
  ]

  return (
    <>
      {menus.map(({ kind, icon, label, emptyLabel, options }) => {
        const value = saving?.kind === kind ? saving.value : resolveCurrentID(settings, kind)
        return (
          <PersistedSettingsMenuSub
            key={kind}
            icon={icon}
            label={label}
            currentLabel={options.find((o) => o.id === value)?.currentLabel || value}
            value={value}
            options={options}
            saving={saving?.kind === kind}
            disabled={controlsDisabled}
            emptyLabel={emptyLabel}
            onValueChange={(nextValue) => select({ kind, value: nextValue })}
          />
        )
      })}
      {error ? (
        <DropdownMenuItem disabled className="text-xs text-[var(--nova-danger)]">
          {t('chat.imageAgentModels.saveFailed', { error })}
        </DropdownMenuItem>
      ) : null}
    </>
  )
}
