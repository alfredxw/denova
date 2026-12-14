import { useEffect, useMemo, useRef, useState } from 'react'
import { Check, ChevronDown, Loader2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuSub, DropdownMenuSubContent, DropdownMenuSubTrigger, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { checkAgentEngine, fetchAgentEngines, fetchEngineModels } from '@/features/agent-runtime/api'
import { runtimeProfileOptions, useRuntimeProfiles } from '@/features/agent-runtime/api-profiles'
import { AGENT_ENGINE_IDS, runtimeModel, runtimeModelFromKey, runtimeModelKey, type AgentEngineID, type EngineModels } from '@/features/agent-runtime/types'
import type { VisibleAgentKey } from '@/features/agents/agent-registry'
import type { ConversationConfigChanges, ConversationConfigController } from '@/features/conversation-config/types'
import { fetchModelCatalog, fetchProjectSettings, fetchSettings } from '@/features/settings/api'
import { buildModelProfileOptions } from '@/features/settings/model-profile-options'
import { selectableModelProfiles } from '@/features/settings/model-profiles'
import { GLOBAL_SETTINGS_TARGET, projectSettingsTarget, subscribeSettingsTarget } from '@/features/settings/query'
import { normalizeThinkingLevel, THINKING_LEVELS, type ThinkingLevel } from '@/features/settings/thinking-levels'
import type { LayeredSettings } from '@/features/settings/types'
import { useIsMobile } from '@/hooks/useIsMobile'
import { errorMessage } from '@/lib/error-diagnostics'
import { toast } from '@/lib/toast'
import { useToolNavigation } from './tool-navigation'

const LABEL_OVERFLOW = 'min-w-0 overflow-x-clip overflow-y-visible text-ellipsis whitespace-nowrap'
type RuntimeChoice = { kind: AgentEngineID; changes?: ConversationConfigChanges; reason?: string; unchecked?: boolean }

async function loadRuntimeChoices(controller: ConversationConfigController, only?: AgentEngineID): Promise<RuntimeChoice[]> {
  const projectID = controller.binding?.project_id
  const [settings, { items }] = await Promise.all([projectID ? fetchProjectSettings(projectID) : fetchSettings(), fetchAgentEngines()])
  const { effective } = settings
  const snapshot = controller.snapshot
  const agentKind = snapshot?.agent_kind
  const prefs = snapshot?.custom_agent_id
    ? effective.custom_agents?.find((a) => a.id === snapshot.custom_agent_id)?.runtime
    : agentKind === 'ide' || agentKind === 'general' || agentKind === 'interactive_story' ? effective.agent_runtimes?.[agentKind] : undefined

  return Promise.all((only ? [only] : AGENT_ENGINE_IDS).map(async (kind): Promise<RuntimeChoice> => {
    try {
      if (kind === 'native') {
        const profiles = selectableModelProfiles(effective).filter((i) => i.model?.trim())
        const current = profiles.find((i) => i.id === snapshot?.profile_id)
        const profile = current ?? profiles.find((i) => i.id === (effective.agent_models?.default?.profile_id || 'default')) ?? profiles.find((i) => i.id === 'default')
        if (!profile) return { kind, reason: 'agentRuntime.modelUnavailable' }
        return { kind, changes: { runtime: { kind }, ...(!current ? { profile_id: profile.id, thinking_level: 'default' } : !normalizeThinkingLevel(snapshot?.thinking_level) ? { thinking_level: 'default' } : {}) } }
      }
      const engine = items.find((i) => i.id === kind)
      const status = engine?.status ?? 'unchecked'
      const model = prefs?.[kind]
      if (status === 'unchecked') return { kind, reason: 'agentRuntime.status.unchecked', unchecked: true }
      if (status !== 'ready' && !(model?.profile_id && status === 'auth_required')) return { kind, reason: engine?.reason_key || `agentRuntime.status.${status}` }
      if ((kind === 'codex' || kind === 'claude') && model?.profile_id) {
        const catalog = await fetchModelCatalog()
        if (runtimeProfileOptions(kind, settings, catalog).some((i) => i.id === `profile:${model.profile_id}`)) {
          return { kind, changes: { runtime: kind === 'codex' ? { kind, codex: model } : { kind, claude: model } } }
        }
      }
      if (status !== 'ready') return { kind, reason: engine?.reason_key || `agentRuntime.status.${status}` }
      const catalog = await fetchEngineModels(kind)
      const found = catalog.items.find((i) => i.id === model?.model) ?? catalog.items.find((i) => i.id === catalog.default_id) ?? catalog.items[0]
      if (!found) return { kind, reason: 'agentRuntime.modelUnavailable' }
      const resolved = { model: found.id, ...(found.id === model?.model && model.effort && found.efforts.includes(model.effort) ? { effort: model.effort } : {}) }
      switch (kind) {
        case 'codex': return { kind, changes: { runtime: { kind, codex: { ...resolved, ...(prefs?.codex?.sandbox ? { sandbox: prefs.codex.sandbox } : {}) } } } }
        case 'claude': return { kind, changes: { runtime: { kind, claude: resolved } } }
        case 'grok': return { kind, changes: { runtime: { kind, grok: { ...resolved, ...(prefs?.grok?.context_window ? { context_window: prefs.grok.context_window } : {}) } } } }
        case 'antigravity': return { kind, changes: { runtime: { kind, antigravity: resolved } } }
      }
    } catch (cause) {
      console.warn('[conversation-config] load runtime choice failed', { kind, cause })
      return { kind, reason: 'agentRuntime.connectionFailed' }
    }
  }))
}

/** Model-menu selector. Opening reads cached engine state and never probes until explicitly clicked. */
export function ConversationRuntimeMenu({ controller, runActive, disabled = false, onConfigure, configurationDisabled = false, onRuntimeChanged }: {
  controller: ConversationConfigController; runActive: boolean; disabled?: boolean; onConfigure: () => void; configurationDisabled?: boolean; onRuntimeChanged?: () => void | Promise<void>
}) {
  const { t } = useTranslation()
  const narrow = useIsMobile('(max-width: 700px)')
  const [open, setOpen] = useState(false)
  const [choices, setChoices] = useState<RuntimeChoice[]>([])
  const [loading, setLoading] = useState(false)
  const [pending, setPending] = useState<AgentEngineID | null>(null)
  const [error, setError] = useState('')
  const [revision, setRevision] = useState(0)
  const current = controller.snapshot?.runtime?.kind ?? 'native'
  const draftStory = controller.binding?.mode === 'interactive' && !controller.binding.story_id
  const selectionDisabled = disabled || !controller.initialized || controller.loading || runActive || controller.saving || Boolean(pending) || (loading && !choices.length) || draftStory

  useEffect(() => {
    let prev = ''
    return subscribeSettingsTarget(controller.binding?.project_id ? projectSettingsTarget(controller.binding.project_id) : GLOBAL_SETTINGS_TARGET, (snap) => {
      const sig = JSON.stringify(snap.effective ?? {})
      if (sig !== prev) { prev = sig; setRevision((v) => v + 1) }
    })
  }, [controller.binding?.project_id])

  useEffect(() => {
    if (!open) return
    let active = true
    setLoading(true); setError('')
    void loadRuntimeChoices(controller)
      .then((next) => { if (active) setChoices(next) })
      .catch((cause) => { console.warn('[conversation-config] load runtime choices failed', { cause }); if (active) { setChoices([]); setError(errorMessage(cause, t('agentRuntime.connectionFailed'))) } })
      .finally(() => { if (active) setLoading(false) })
    return () => { active = false }
  }, [open, revision, controller.binding, controller.snapshot?.custom_agent_id, controller.snapshot?.agent_kind, controller.snapshot?.profile_id, t])

  const act = async (choice: RuntimeChoice) => {
    if (selectionDisabled || (choice.kind === current && !controller.error)) return
    setPending(choice.kind); setError('')
    try {
      if (choice.unchecked) {
        try { await checkAgentEngine(choice.kind) } finally { setRevision((v) => v + 1) }
      } else if (choice.changes) {
        const fresh = (await loadRuntimeChoices(controller, choice.kind))[0]
        if (!fresh?.changes) { setError(t(fresh?.reason || 'agentRuntime.notReady')); setRevision((v) => v + 1); return }
        if (await controller.patch(fresh.changes)) {
          console.info('[conversation-config] runtime switched', { from: current, to: choice.kind, binding: controller.binding })
          setOpen(false)
          void Promise.resolve(onRuntimeChanged?.()).catch((c) => console.warn('[conversation-config] refresh Game runtime failed', c))
        }
      }
    } catch (cause) {
      console.warn('[conversation-config] switch or check runtime failed', { kind: choice.kind, cause })
      setError(errorMessage(cause, t('agentRuntime.connectionFailed')))
    } finally { setPending(null) }
  }

  return (
    <DropdownMenuGroup className="flex min-w-0 items-center gap-1">
      <DropdownMenuSub open={open} onOpenChange={setOpen}>
        <DropdownMenuSubTrigger className="min-w-0 flex-1 cursor-pointer text-xs" disabled={disabled || !controller.initialized}>
          <span className="truncate">{t('agentRuntime.currentRuntime', { runtime: t(`agentRuntime.${current}`) })}</span>
        </DropdownMenuSubTrigger>
        <DropdownMenuSubContent align="end" avoidCollisions={!narrow} className="max-h-(--radix-dropdown-menu-content-available-height) overflow-y-auto w-64 max-w-[calc(100vw-1rem)] border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-1.5 text-[var(--nova-text)] max-[700px]:w-56 max-[700px]:[translate:calc(-1*var(--radix-popper-anchor-width))_0]">
          <DropdownMenuGroup>
            {choices.map((choice) => (
              <div key={choice.kind}>
                <DropdownMenuItem disabled={selectionDisabled || (choice.kind === current && !controller.error) || (!choice.changes && !choice.unchecked)} aria-label={t(`agentRuntime.${choice.kind}`)} aria-current={choice.kind === current ? 'true' : undefined} onSelect={(e) => { e.preventDefault(); void act(choice) }}>
                  <span className="min-w-0 flex-1">{t(`agentRuntime.${choice.kind}`)}</span>
                  {pending === choice.kind ? <Loader2 className="animate-spin" /> : choice.kind === current ? <Check /> : choice.unchecked ? <span className="text-xs">{t('agentRuntime.check')}</span> : null}
                </DropdownMenuItem>
                {choice.reason && <p className="px-1.5 pb-1 text-xs text-muted-foreground">{t(choice.reason)}</p>}
              </div>
            ))}
            {loading && !choices.length && <p role="status" className="px-1.5 py-1 text-xs">{t('agentRuntime.checking')}</p>}
            <DropdownMenuItem disabled={configurationDisabled} onSelect={onConfigure}>{t('agentRuntime.configure')}</DropdownMenuItem>
          </DropdownMenuGroup>
          <p className="whitespace-normal px-1.5 py-1 text-[11px] text-muted-foreground">{t(draftStory ? 'agentRuntime.switchAfterStoryCreated' : runActive ? 'agentRuntime.switchWhenIdle' : 'agentRuntime.switchConversationHint')}</p>
          {(error || controller.error) && <InlineErrorNotice message={error || controller.error} />}
        </DropdownMenuSubContent>
      </DropdownMenuSub>
      <DropdownMenuItem disabled={configurationDisabled} className="shrink-0 cursor-pointer text-xs text-muted-foreground" onSelect={onConfigure}>{t('agentRuntime.configure')}</DropdownMenuItem>
    </DropdownMenuGroup>
  )
}

export function ModelProfileSwitcher({ agentKey, conversationConfig, disabled = false, runActive = false, onRuntimeChanged }: {
  agentKey?: VisibleAgentKey; workspace?: string; conversationConfig?: ConversationConfigController
  disabled?: boolean; runActive?: boolean; onRuntimeChanged?: () => void | Promise<void>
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
    return subscribeSettingsTarget(GLOBAL_SETTINGS_TARGET, (snap) => { setSettings(snap); setCatalogError(null) })
  }, [enabled, external])

  useEffect(() => {
    if (!enabled) return
    let active = true
    setSettings(null); setEngineModels(null); setCatalogError(null)
    void (async () => {
      try {
        if (external && !engineSettings?.profile_id) { const cat = await fetchEngineModels(engineKind); if (active) setEngineModels(cat) }
        else if (!external) { const next = await fetchSettings(); if (active) setSettings(next) }
      } catch (reason) {
        console.warn('[conversation-config] load model catalog failed', { external, reason })
        if (active) setCatalogError(t(external ? 'agentRuntime.connectionFailed' : 'chat.modelProfile.loadFailed'))
      }
    })()
    return () => { active = false }
  }, [enabled, external, engineKind, engineSettings?.profile_id, t])

  const options = useMemo(() => external
    ? engineSettings?.profile_id
      ? profiles.map((p) => ({ ...p, label: t('agentRuntime.apiModelLabel', { name: p.label }) }))
      : (engineModels?.items ?? []).map((m) => ({ id: `cli:${m.id}`, label: m.display_name, modelLabel: m.display_name }))
    : buildModelProfileOptions(settings, t), [settings, engineModels, profiles, external, engineSettings?.profile_id, t])

  if (!enabled) return null

  const currentProfile = engineSettings ? runtimeModelKey(engineSettings) : (conversationConfig?.snapshot?.profile_id || 'default')
  const currentModelLabel = options.find((o) => o.id === currentProfile)?.modelLabel || engineSettings?.profile_id || engineSettings?.model || currentProfile
  const currentThinkingLevel = engineSettings ? (engineSettings.profile_id ? '' : engineSettings.effort || 'default') : normalizeThinkingLevel(conversationConfig?.snapshot?.thinking_level) ?? ''
  const engineModel = engineModels?.items.find((m) => m.id === engineSettings?.model)
  const thinkingLevels: readonly string[] = engineSettings ? (engineModel?.efforts.length ? ['default', ...engineModel.efforts] : []) : THINKING_LEVELS
  const thinkingOptions = thinkingLevels.map((value) => ({ value, label: t(`chat.modelProfile.thinking.${value}`, { defaultValue: value }) }))
  const currentThinkingLabel = thinkingLevels.includes(currentThinkingLevel) ? t(`chat.modelProfile.thinking.${currentThinkingLevel}`, { defaultValue: currentThinkingLevel }) : ''
  const error = (engineSettings?.profile_id && profilesFailed ? t('agentRuntime.profilesFailed') : null) || (engineSettings?.profile_id ? null : catalogError) || conversationConfig?.error || null
  const saving = Boolean(conversationConfig?.saving) || Boolean(savingSelection)
  const selectionDisabled = disabled || !conversationConfig?.initialized || saving || (external && (runActive || (!engineModels && !profilesLoaded)))

  const saveSelection = async (sel: { kind: 'profile' | 'thinking'; value: string }) => {
    if (!conversationConfig || disabled || saving || (external && runActive)) return
    if (sel.kind === 'profile' && engineSettings && sel.value === runtimeModelKey(engineSettings)) return
    setSavingSelection(sel)
    try {
      const saved = await conversationConfig.patch(engineSettings
        ? {
            [engineKind]: {
              ...(runtime?.kind === 'codex' && runtime.codex.sandbox ? { sandbox: runtime.codex.sandbox } : {}),
              ...(runtime?.kind === 'grok' && runtime.grok.context_window ? { context_window: runtime.grok.context_window } : {}),
              ...(sel.kind === 'profile' ? runtimeModelFromKey(sel.value) : { model: engineSettings.model, ...(sel.value === 'default' ? {} : { effort: sel.value }) }),
            },
          }
        : sel.kind === 'profile' ? { profile_id: sel.value } : { thinking_level: sel.value as ThinkingLevel })
      if (!saved) toast.error(t('chat.modelProfile.saveFailed'))
      else void Promise.resolve(onRuntimeChanged?.()).catch((c) => console.warn('[conversation-config] refresh Game runtime failed', c))
    } finally { setSavingSelection(null) }
  }

  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger asChild>
        <button
          type="button" disabled={disabled || (!conversationConfig?.initialized && !conversationConfig?.error) || saving}
          className="group flex h-8 min-w-0 max-w-44 flex-[0_1_auto] items-center gap-1.5 rounded-md border-0 bg-transparent px-1.5 text-xs leading-none text-[var(--nova-text)] outline-none transition-colors hover:text-[var(--nova-text)] focus-visible:bg-[var(--nova-hover)] disabled:pointer-events-none disabled:opacity-50"
          aria-label={t('chat.modelProfile.switch', { model: [currentModelLabel, currentThinkingLabel].filter(Boolean).join(' ') })}
          data-model-profile-trigger="true" data-current-model={currentModelLabel} data-current-thinking-level={currentThinkingLevel}
        >
          <span className={LABEL_OVERFLOW}>{(external || settings !== null || error) ? currentModelLabel : t('chat.modelProfile.loading')}</span>
          {currentThinkingLabel && <span className="shrink-0 font-normal text-[var(--nova-text-faint)]">{currentThinkingLabel}</span>}
          <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)] transition-transform group-data-[state=open]:rotate-180" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end" side="top" aria-label={t('chat.modelProfile.action')}
        className="w-60 border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-1.5 text-[var(--nova-text)]"
        onCloseAutoFocus={(e) => { const nav = pendingNavigationRef.current; if (!nav) return; pendingNavigationRef.current = null; e.preventDefault(); nav() }}
      >
        {conversationConfig?.error && (<><DropdownMenuGroup><DropdownMenuItem disabled={conversationConfig.loading} onSelect={() => void conversationConfig.reload()}>{t('common.retry')}</DropdownMenuItem></DropdownMenuGroup><DropdownMenuSeparator /></>)}
        {runActive && (<><div role="note" className="px-1.5 py-1 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t(external ? 'agentRuntime.modelChangeIdle' : 'chat.input.changesApplyNextTurn')}</div><DropdownMenuSeparator className="bg-[var(--nova-border-soft)]" /></>)}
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
                  <button key={level} type="button" disabled={selectionDisabled} aria-pressed={selected} onClick={() => { setOpen(false); void saveSelection({ kind: 'thinking', value: level }) }} className={`flex h-7 min-w-0 items-center justify-center rounded-md border px-1 text-[11px] transition-colors disabled:opacity-50 ${selected ? 'border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)]' : 'border-transparent text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}>
                    {savingSelection?.kind === 'thinking' && savingSelection.value === level ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <span className="truncate">{label}</span>}
                  </button>
                )
              })}
            </div>
          </>
        )}
        {error && (<><DropdownMenuSeparator className="bg-[var(--nova-border-soft)]" /><DropdownMenuGroup><DropdownMenuItem disabled className="text-xs text-red-400">{error}</DropdownMenuItem></DropdownMenuGroup></>)}
        {conversationConfig && (
          <>
            <DropdownMenuSeparator />
            <ConversationRuntimeMenu
              controller={conversationConfig} runActive={runActive} disabled={disabled} onRuntimeChanged={onRuntimeChanged} configurationDisabled={!navigation}
              onConfigure={() => { pendingNavigationRef.current = () => navigation?.open({ kind: 'config_resource', resource: 'agent_profile', id: conversationConfig.snapshot?.custom_agent_id || agentKey, scope: 'user', section: 'runtime' }); setOpen(false) }}
            />
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
