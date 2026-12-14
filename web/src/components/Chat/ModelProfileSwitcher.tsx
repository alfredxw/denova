import { useEffect, useMemo, useRef, useState } from 'react'
import { Check, ChevronDown, Loader2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { fetchEngineModels } from '@/features/agent-runtime/api'
import { useRuntimeProfiles } from '@/features/agent-runtime/api-profiles'
import { runtimeModel, runtimeModelFromKey, runtimeModelKey, type EngineModels } from '@/features/agent-runtime/types'
import type { VisibleAgentKey } from '@/features/agents/agent-registry'
import type { ConversationConfigController } from '@/features/conversation-config/types'
import { fetchSettings } from '@/features/settings/api'
import { buildModelProfileOptions } from '@/features/settings/model-profile-options'
import { GLOBAL_SETTINGS_TARGET, subscribeSettingsTarget } from '@/features/settings/query'
import { normalizeThinkingLevel, THINKING_LEVELS, type ThinkingLevel } from '@/features/settings/thinking-levels'
import type { LayeredSettings } from '@/features/settings/types'
import { toast } from '@/lib/toast'
import { ConversationRuntimeMenu } from './ConversationRuntimeMenu'
import { useToolNavigation } from './tool-navigation'

const LABEL_OVERFLOW = 'min-w-0 overflow-x-clip overflow-y-visible text-ellipsis whitespace-nowrap'

export function ModelProfileSwitcher({ agentKey, conversationConfig, disabled = false, runActive = false, onRuntimeChanged }: {
  agentKey?: VisibleAgentKey
  workspace?: string
  conversationConfig?: ConversationConfigController
  disabled?: boolean
  runActive?: boolean
  onRuntimeChanged?: () => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const [settings, setSettings] = useState<LayeredSettings | null>(null)
  const [savingSelection, setSavingSelection] = useState<{ kind: 'profile' | 'thinking'; value: string } | null>(null)
  const [catalogError, setCatalogError] = useState<string | null>(null)
  const [engineModels, setEngineModels] = useState<EngineModels | null>(null)
  const pendingNavigationRef = useRef<(() => void) | null>(null)
  const navigation = useToolNavigation()

  const runtime = conversationConfig?.snapshot?.runtime
  const engineKind = runtime?.kind ?? 'native'
  const engineSettings = runtimeModel(runtime)
  const external = Boolean(engineSettings)
  const { profiles, loaded: profilesLoaded, failed: profilesFailed } = useRuntimeProfiles(engineSettings?.profile_id ? engineKind : 'native')
  const enabled = Boolean(agentKey && conversationConfig)

  useEffect(() => {
    if (!enabled || external) return
    return subscribeSettingsTarget(GLOBAL_SETTINGS_TARGET, (snapshot) => { setSettings(snapshot); setCatalogError(null) })
  }, [enabled, external])

  useEffect(() => {
    if (!enabled) return
    let active = true
    setSettings(null); setEngineModels(null); setCatalogError(null)
    void (async () => {
      try {
        if (external && !engineSettings?.profile_id) {
          const catalog = await fetchEngineModels(engineKind)
          if (active) setEngineModels(catalog)
        } else if (!external) {
          const next = await fetchSettings()
          if (active) setSettings(next)
        }
      } catch (reason) {
        console.warn('[conversation-config] load model catalog failed', { external, reason })
        if (active) setCatalogError(t(external ? 'agentRuntime.connectionFailed' : 'chat.modelProfile.loadFailed'))
      }
    })()
    return () => { active = false }
  }, [enabled, external, engineKind, engineSettings?.profile_id, t])

  const options = useMemo(
    () => external
      ? engineSettings?.profile_id
        ? profiles.map((p) => ({ ...p, label: t('agentRuntime.apiModelLabel', { name: p.label }) }))
        : (engineModels?.items ?? []).map((m) => ({ id: `cli:${m.id}`, label: m.display_name, modelLabel: m.display_name }))
      : buildModelProfileOptions(settings, t),
    [settings, engineModels, profiles, external, engineSettings?.profile_id, t],
  )

  if (!enabled) return null

  const currentProfile = engineSettings ? runtimeModelKey(engineSettings) : (conversationConfig?.snapshot?.profile_id || 'default')
  const currentModelLabel = options.find((o) => o.id === currentProfile)?.modelLabel || engineSettings?.profile_id || engineSettings?.model || currentProfile
  const currentThinkingLevel = engineSettings ? (engineSettings.profile_id ? '' : engineSettings.effort || 'default') : normalizeThinkingLevel(conversationConfig?.snapshot?.thinking_level) ?? ''
  const engineModel = engineModels?.items.find((m) => m.id === engineSettings?.model)
  const thinkingLevels: readonly string[] = engineSettings ? (engineModel?.efforts.length ? ['default', ...engineModel.efforts] : []) : THINKING_LEVELS
  const thinkingOptions = thinkingLevels.map((value) => ({ value, label: t(`chat.modelProfile.thinking.${value}`, { defaultValue: value }) }))
  const currentThinkingLevelLabel = thinkingLevels.includes(currentThinkingLevel) ? t(`chat.modelProfile.thinking.${currentThinkingLevel}`, { defaultValue: currentThinkingLevel }) : ''
  const error = (engineSettings?.profile_id && profilesFailed ? t('agentRuntime.profilesFailed') : null) || (engineSettings?.profile_id ? null : catalogError) || conversationConfig?.error || null
  const saving = Boolean(conversationConfig?.saving) || Boolean(savingSelection)
  const selectionDisabled = disabled || !conversationConfig?.initialized || saving || (external && (runActive || (!engineModels && !profilesLoaded)))

  const saveSelection = async (selection: { kind: 'profile' | 'thinking'; value: string }) => {
    if (!conversationConfig || disabled || saving || (external && runActive)) return
    if (selection.kind === 'profile' && engineSettings && selection.value === runtimeModelKey(engineSettings)) return
    setSavingSelection(selection)
    try {
      const saved = await conversationConfig.patch(engineSettings
        ? {
            [engineKind]: {
              ...(runtime?.kind === 'codex' && runtime.codex.sandbox ? { sandbox: runtime.codex.sandbox } : {}),
              ...(runtime?.kind === 'grok' && runtime.grok.context_window ? { context_window: runtime.grok.context_window } : {}),
              ...(selection.kind === 'profile' ? runtimeModelFromKey(selection.value) : { model: engineSettings.model, ...(selection.value === 'default' ? {} : { effort: selection.value }) }),
            },
          }
        : selection.kind === 'profile'
          ? { profile_id: selection.value }
          : { thinking_level: selection.value as ThinkingLevel })
      if (!saved) toast.error(t('chat.modelProfile.saveFailed'))
      else void Promise.resolve(onRuntimeChanged?.()).catch((cause) => console.warn('[conversation-config] refresh Game runtime failed', cause))
    } finally {
      setSavingSelection(null)
    }
  }

  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          disabled={disabled || (!conversationConfig?.initialized && !conversationConfig?.error) || saving}
          className="group flex h-8 min-w-0 max-w-44 flex-[0_1_auto] items-center gap-1.5 rounded-md border-0 bg-transparent px-1.5 text-xs leading-none text-[var(--nova-text)] outline-none transition-colors hover:text-[var(--nova-text)] focus-visible:bg-[var(--nova-hover)] disabled:pointer-events-none disabled:opacity-50"
          aria-label={t('chat.modelProfile.switch', { model: [currentModelLabel, currentThinkingLevelLabel].filter(Boolean).join(' ') })}
          data-model-profile-trigger="true"
          data-current-model={currentModelLabel}
          data-current-thinking-level={currentThinkingLevel}
        >
          <span className={LABEL_OVERFLOW}>{(external || settings !== null || error) ? currentModelLabel : t('chat.modelProfile.loading')}</span>
          {currentThinkingLevelLabel ? <span className="shrink-0 font-normal text-[var(--nova-text-faint)]">{currentThinkingLevelLabel}</span> : null}
          <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)] transition-transform group-data-[state=open]:rotate-180" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        side="top"
        aria-label={t('chat.modelProfile.action')}
        className="w-60 border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-1.5 text-[var(--nova-text)]"
        onCloseAutoFocus={(event) => {
          const navigate = pendingNavigationRef.current
          if (!navigate) return
          pendingNavigationRef.current = null
          event.preventDefault()
          navigate()
        }}
      >
        {conversationConfig?.error && (
          <>
            <DropdownMenuGroup><DropdownMenuItem disabled={conversationConfig.loading} onSelect={() => void conversationConfig.reload()}>{t('common.retry')}</DropdownMenuItem></DropdownMenuGroup>
            <DropdownMenuSeparator />
          </>
        )}
        {runActive && (
          <>
            <div role="note" className="px-1.5 py-1 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t(external ? 'agentRuntime.modelChangeIdle' : 'chat.input.changesApplyNextTurn')}</div>
            <DropdownMenuSeparator className="bg-[var(--nova-border-soft)]" />
          </>
        )}
        <div className="px-1.5 pb-1 pt-0.5 text-[10px] font-medium text-[var(--nova-text-faint)]">{t('chat.modelProfile.modelSection')}</div>
        <DropdownMenuGroup>
          {options.map((option) => (
            <DropdownMenuItem key={option.id} disabled={selectionDisabled} onSelect={() => void saveSelection({ kind: 'profile', value: option.id })} className="cursor-pointer py-1.5 text-xs focus:bg-[var(--nova-active)] focus:text-[var(--nova-text)]">
              {savingSelection?.kind === 'profile' && savingSelection.value === option.id ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Check className={`h-3.5 w-3.5 ${option.id === currentProfile ? 'opacity-100' : 'opacity-0'}`} />}
              <span className={`${LABEL_OVERFLOW} flex-1`}>{option.label}</span>
            </DropdownMenuItem>
          ))}
          {!options.length && <DropdownMenuItem disabled className="text-xs">{t('chat.modelProfile.empty')}</DropdownMenuItem>}
        </DropdownMenuGroup>
        {thinkingOptions.length > 0 && (
          <>
            <DropdownMenuSeparator className="bg-[var(--nova-border-soft)]" />
            <div className="px-1.5 pb-1 pt-0.5 text-[10px] font-medium text-[var(--nova-text-faint)]">{t('chat.modelProfile.thinkingSection')}</div>
            <div role="group" aria-label={t('chat.modelProfile.thinkingSection')} className="grid grid-cols-4 gap-1 px-1 pb-1">
              {thinkingOptions.map(({ value: level, label }) => {
                const selected = level === currentThinkingLevel
                return (
                  <button
                    key={level}
                    type="button"
                    disabled={selectionDisabled}
                    aria-pressed={selected}
                    onClick={() => { setOpen(false); void saveSelection({ kind: 'thinking', value: level }) }}
                    className={`flex h-7 min-w-0 items-center justify-center rounded-md border px-1 text-[11px] transition-colors disabled:opacity-50 ${selected ? 'border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)]' : 'border-transparent text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}
                  >
                    {savingSelection?.kind === 'thinking' && savingSelection.value === level ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <span className="truncate">{label}</span>}
                  </button>
                )
              })}
            </div>
          </>
        )}
        {error && (
          <>
            <DropdownMenuSeparator className="bg-[var(--nova-border-soft)]" />
            <DropdownMenuGroup><DropdownMenuItem disabled className="text-xs text-red-400">{error}</DropdownMenuItem></DropdownMenuGroup>
          </>
        )}
        {conversationConfig && (
          <>
            <DropdownMenuSeparator />
            <ConversationRuntimeMenu
              controller={conversationConfig}
              runActive={runActive}
              disabled={disabled}
              onRuntimeChanged={onRuntimeChanged}
              configurationDisabled={!navigation}
              onConfigure={() => {
                pendingNavigationRef.current = () => navigation?.open({ kind: 'config_resource', resource: 'agent_profile', id: conversationConfig.snapshot?.custom_agent_id || agentKey, scope: 'user', section: 'runtime' })
                setOpen(false)
              }}
            />
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
