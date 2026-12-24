import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Bot, Brain, Cpu, FolderOpen, ScrollText, Wrench } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { useResponsiveAgentOpen } from '@/components/layout/resource-workspace'
import { ResourceManagerShell } from '@/components/resource-manager/ResourceManagerShell'
import { Input } from '@/components/ui/input'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { resolveRuntimePreferences, type ConfigurationSectionID, type EngineDescriptor, type RuntimePreferences } from '@/features/agent-runtime/types'
import type { AgentContextOverride, AgentModelOverride, AgentPromptOverride, AgentRuntimeKind, AgentSkillOverride, AgentSkillPolicy, AgentToolOverride, CustomAgentConfig, Settings, SettingsLayer } from '@/features/settings/types'
import { useLayeredSettingsDraft } from '@/features/settings/use-layered-settings-draft'
import { getSkills, resourceTargetKey, type ResourceTarget, type SkillSummary } from '@/lib/api'
import { AGENTS, runtimeKindForContract, toolDefinitionsFromManifest, type SubAgentParentKey, type ToolKey, type VisibleAgentKey } from './agent-registry'
import {
  AgentCheckpointSection, AgentConfigurationDisclosure, AgentContextSection, AgentEngineSection,
  AgentImageModelSection, AgentModelSection, AgentPromptSection, AgentRuntimeContextSection, AgentToolSection,
  mergeAgentModelOverride, mergeAgentPromptOverride,
} from './AgentSections'
import {
  AgentContextBindingsSection, AgentDelegationPolicySection, AgentHeader, AgentList, AgentSkillPolicySection,
  AgentSubAgentSection, AgentToolGuidanceSection, buildImageProfileOptions, buildProfileOptions, cloneBuiltInAgent,
  CreateCustomAgentDialog, CustomAgentBehaviorSection, findCustomAgent, isVisibleCustomAgent, mergeCustomAgentViews,
  resolveInheritedImageProfileID, skillOverrideToPolicy, updateCustomAgent, type AgentSelectionID,
} from './AgentSubAgentsAndCustom'

type ConfigurationTab = 'behavior' | 'runtime' | 'capabilities' | 'context'
const isCustom = (s: AgentSelectionID) => s.startsWith('custom:')
const isSubParent = (a: VisibleAgentKey): a is SubAgentParentKey => a === 'general' || a === 'ide' || a === 'interactive_story'
const isStandalone = (a: VisibleAgentKey) => a === 'image' || a === 'version_summary' || a === 'tool_agent'
const noop = () => undefined

export function AgentsView({ target, toolNavigationIntent }: { target: ResourceTarget; toolNavigationIntent?: ToolNavigationIntent | null }) {
  const { t } = useTranslation()
  const targetKind = target.kind, projectId = target.kind === 'project' ? target.projectId : ''
  const resourceTarget = useMemo<ResourceTarget>(() => targetKind === 'project' ? { kind: 'project', projectId } : { kind: 'global' }, [projectId, targetKind])
  const targetKey = resourceTargetKey(resourceTarget)

  const [activeSelection, setActiveSelection] = useState<AgentSelectionID>('ide'), [selectedLayer, setActiveLayer] = useState<SettingsLayer>('user')
  const activeLayer: SettingsLayer = isCustom(activeSelection) ? 'user' : (targetKind === 'project' ? selectedLayer : 'user')
  const { layered, draft, setDraft, error, autosaveStatus, autosaveError, reload, saveNow } = useLayeredSettingsDraft({ target: resourceTarget, layer: activeLayer, sourcePrefix: 'agents-view' })
  const [createOpen, setCreateOpen] = useState(false), [createRuntimeKind, setCreateRuntimeKind] = useState<AgentRuntimeKind>('ide')
  const [skills, setSkills] = useState<SkillSummary[]>([]), [engines, setEngines] = useState<EngineDescriptor[]>([])
  const [agentChatOpen, setAgentChatOpen] = useResponsiveAgentOpen(), [configurationTab, setConfigurationTab] = useState<ConfigurationTab>('behavior')
  const navNonceRef = useRef(0), configRef = useRef<HTMLElement>(null)

  useEffect(() => {
    const intent = toolNavigationIntent
    if (!intent || intent.nonce === navNonceRef.current || intent.target.kind !== 'config_resource' || intent.target.resource !== 'agent_profile') return
    const fixed = AGENTS.find((a) => a.key === intent.target.id)
    if (fixed) setActiveSelection(fixed.key)
    else if (layered?.effective.custom_agents?.some((a) => a.id === intent.target.id)) setActiveSelection(`custom:${intent.target.id}`)
    else return
    if (intent.target.section === 'runtime') setConfigurationTab('runtime')
    navNonceRef.current = intent.nonce
    if (intent.target.scope === 'workspace' && targetKind === 'project') setActiveLayer('workspace')
    else if (intent.target.scope === 'user') setActiveLayer('user')
  }, [layered?.effective.custom_agents, targetKind, toolNavigationIntent?.nonce])

  useEffect(() => {
    const nav = toolNavigationIntent?.target
    if (!layered || nav?.kind !== 'config_resource' || nav.resource !== 'agent_profile' || nav.section !== 'runtime' || nav.id !== activeSelection.replace(/^custom:/, '') || (nav.scope === 'user' && activeLayer !== 'user')) return
    const sec = configRef.current?.querySelector<HTMLElement>('[data-agent-configuration-section="runtime"], [data-agent-configuration-section="model"]')
    sec?.scrollIntoView({ block: 'start' }); sec?.querySelector<HTMLButtonElement>('button')?.focus({ preventScroll: true })
  }, [Boolean(layered), activeSelection, activeLayer, configurationTab, toolNavigationIntent?.nonce])

  useEffect(() => {
    let cancelled = false
    const loadSkills = () => getSkills(resourceTarget).then((snap) => { if (!cancelled) setSkills(snap.skills.filter((s) => s.active)) }).catch((err) => { if (!cancelled) console.warn('[agents] load skills failed', err) })
    const onUpdated = (e: Event) => { const c = (e as CustomEvent<{ targetKey?: string }>).detail?.targetKey; if (!c || c === targetKey || c === 'global') loadSkills() }
    loadSkills(); window.addEventListener('nova:skills-updated', onUpdated)
    return () => { cancelled = true; window.removeEventListener('nova:skills-updated', onUpdated) }
  }, [resourceTarget, targetKey])

  const effective = layered?.effective ?? {}, customID = isCustom(activeSelection) ? activeSelection.slice('custom:'.length) : ''
  const customAgents = mergeCustomAgentViews(effective.custom_agents, draft.custom_agents).filter(isVisibleCustomAgent)
  const selectedCustom = customAgents.find((a) => a.id === customID)
  const activeAgent = (runtimeKindForContract(selectedCustom?.contract) ?? (customID ? 'ide' : activeSelection)) as VisibleAgentKey
  const selected = AGENTS.find((a) => a.key === activeAgent) ?? AGENTS[0], layerCustom = findCustomAgent(draft, customID)
  const inheritedSettings = layered?.inherited?.[activeLayer] ?? {}
  const profileOptions = useMemo(() => buildProfileOptions(draft, effective, t), [draft, effective, t])
  const imageProfileOptions = useMemo(() => buildImageProfileOptions(draft, effective, t), [draft, effective, t])
  const modelValue = selectedCustom ? layerCustom?.model ?? selectedCustom.model ?? {} : draft.agent_models?.[activeAgent] ?? {}
  const inheritedModel = selectedCustom ? {} : mergeAgentModelOverride(inheritedSettings.agent_models?.default ?? {}, inheritedSettings.agent_models?.[activeAgent] ?? {})
  const engineAgent = isSubParent(activeAgent) ? activeAgent : null
  const engineValue = selectedCustom ? layerCustom?.runtime ?? selectedCustom.runtime ?? {} : (engineAgent ? draft.agent_runtimes?.[engineAgent] ?? {} : {})
  const inheritedEngine = selectedCustom ? {} : (engineAgent ? inheritedSettings.agent_runtimes?.[engineAgent] ?? {} : {})
  const resolvedEngine = resolveRuntimePreferences(inheritedEngine, engineValue)
  const cfg = layered?.agent_configuration?.[selectedCustom?.id ?? activeAgent]
  const sections = cfg && cfg.selected === resolvedEngine.selected ? cfg.sections : engines.find((e) => e.id === resolvedEngine.selected)?.configuration_sections
  const editable = (id: ConfigurationSectionID) => !engineAgent || sections?.some((s) => s.id === id && s.state === 'editable') === true
  const hasInactive = (id: ConfigurationSectionID) => Boolean(sections?.some((s) => s.id === id && s.state === 'inactive'))
  const toolValue = selectedCustom ? layerCustom?.tools ?? selectedCustom.tools ?? {} : draft.agent_tools?.[activeAgent] ?? {}
  const toolRows = useMemo(() => toolDefinitionsFromManifest(layered?.resolved_agent_tool_manifests?.[selectedCustom?.id ?? activeAgent] ?? layered?.resolved_agent_tool_manifests?.[activeAgent]), [activeAgent, layered?.resolved_agent_tool_manifests, selectedCustom?.id])
  const configuredTools = useMemo(() => toolRows.map((row) => ({ ...row, allowed: toolValue[row.key] ?? row.allowed })), [toolRows, toolValue])
  const activeTools = editable('native.permissions') ? configuredTools : toolDefinitionsFromManifest(cfg?.selected === resolvedEngine.selected ? cfg?.tool_manifest : undefined)
  const skillsAllowed = Boolean(configuredTools.find((r) => r.key === 'skills')?.allowed ?? false)
  const contextValue = selectedCustom ? layerCustom?.runtime_context ?? selectedCustom.runtime_context ?? {} : draft.agent_context?.[activeAgent] ?? {}
  const resolvedContext = layered?.resolved_agent_contexts?.[selectedCustom?.id ?? activeAgent] ?? layered?.resolved_agent_contexts?.[activeAgent]
  const promptSources = layered?.builtin_agent_prompt_sources?.[activeAgent]?.sources, compactionSources = layered?.builtin_agent_compaction_sources?.[activeAgent]?.sources
  const inheritedImageProfileID = (selectedCustom && findCustomAgent(inheritedSettings, customID)?.image_api_profile_id) || resolveInheritedImageProfileID(layered, activeLayer)
  const activeTitle = selectedCustom?.name || t(selected.titleKey)
  const visibleTab = configurationTab === 'capabilities' && selected.capabilityMode === 'model_only' ? 'behavior' : configurationTab
  const modelProfileID = modelValue.profile_id || inheritedModel.profile_id || 'default'
  const modelSummary = profileOptions.find((p) => p.id === modelProfileID)?.label ?? modelProfileID
  const contextSummary = resolvedContext ? t('agents.module.contextSummary', { threshold: Math.round(resolvedContext.compaction_threshold * 100), toolResults: t(resolvedContext.tool_result_context_enabled ? 'agents.option.on' : 'agents.option.off') }) : t('agents.module.contextFallbackSummary')
  const configContext = useMemo(() => ({ active_settings_layer: activeLayer, active_agent: selectedCustom?.id ?? activeAgent, active_agent_title: activeTitle, write_scope_required: 'true', write_scope_hint: activeLayer }), [activeAgent, activeLayer, activeTitle, selectedCustom?.id])

  const reloadAfterMutation = useCallback(() => { void saveNow().then(() => reload(true)).catch(() => undefined) }, [reload, saveNow])
  const mutateCustom = (fn: (a: CustomAgentConfig) => CustomAgentConfig) => { if (selectedCustom) setDraft((cur) => updateCustomAgent(cur, selectedCustom, fn)) }
  const patchBuiltIn = <K extends 'agent_models' | 'agent_prompts' | 'agent_context'>(key: K, patch: Partial<NonNullable<Settings[K]>[VisibleAgentKey]>) =>
    setDraft((cur) => ({ ...cur, [key]: { ...(cur[key] ?? {}), [activeAgent]: { ...(cur[key]?.[activeAgent] ?? {}), ...patch } } }))
  const setAgentModel = (p: Partial<AgentModelOverride>) => selectedCustom ? mutateCustom((a) => ({ ...a, model: { ...(a.model ?? {}), ...p } })) : patchBuiltIn('agent_models', p)
  const setAgentContext = (p: Partial<AgentContextOverride>) => selectedCustom ? mutateCustom((a) => ({ ...a, runtime_context: { ...(a.runtime_context ?? {}), ...p } })) : patchBuiltIn('agent_context', p)
  const setEngine = (runtime: RuntimePreferences) => selectedCustom ? mutateCustom((a) => ({ ...a, runtime })) : engineAgent && setDraft((cur) => ({ ...cur, agent_runtimes: { ...cur.agent_runtimes, [engineAgent]: runtime } }))
  const setAgentTool = (key: ToolKey, value: boolean | null) => {
    const patch = (base?: AgentToolOverride) => { const next: AgentToolOverride = { ...(base ?? {}) }; if (value === null) delete next[key]; else next[key] = value; return next }
    if (selectedCustom) mutateCustom((a) => ({ ...a, tools: patch(a.tools) }))
    else setDraft((cur) => ({ ...cur, agent_tools: { ...(cur.agent_tools ?? {}), [activeAgent]: patch(cur.agent_tools?.[activeAgent]) } }))
  }
  const setBuiltInSkillPolicy = (policy: AgentSkillPolicy) => {
    const next = new Map<string, boolean>()
    for (const n of policy.pinned ?? []) next.set(n, true)
    for (const n of policy.blocked ?? []) next.set(n, false)
    setDraft((cur) => ({ ...cur, agent_skills: { ...(cur.agent_skills ?? {}), [activeAgent]: Object.fromEntries(next) as AgentSkillOverride } }))
  }

  return (
    <ResourceManagerShell
      icon={Bot} title="Agents" titleAs="span" className="bg-[var(--nova-bg)]" topbarClassName="max-md:flex-wrap max-md:overflow-x-hidden"
      error={error} errorTitle={t('agents.saveError')} onSaveShortcut={() => saveNow().catch(() => undefined)} loading={!layered}
      headerContent={
        <ToggleGroup type="single" value={activeLayer} size="sm" spacing={1} aria-label={t('agents.layer.label')} className="rounded-[var(--nova-radius)] bg-[var(--nova-surface-2)] p-1" onValueChange={(layer) => { if ((layer === 'user' || layer === 'workspace') && layer !== activeLayer) void saveNow().then(() => setActiveLayer(layer)).catch(() => undefined) }}>
          {(targetKind === 'project' && !selectedCustom ? ['user', 'workspace'] as const : ['user'] as const).map((layer) => <ToggleGroupItem key={layer} value={layer} className="h-7 px-3 text-xs data-[state=on]:bg-[var(--nova-active)] data-[state=on]:text-[var(--nova-text)]">{t(`agents.layer.${layer}`)}</ToggleGroupItem>)}
        </ToggleGroup>
      }
      autosave={{ status: autosaveStatus, error: autosaveError, onRetry: () => saveNow().catch(() => undefined) }}
      sidebar={{
        id: 'agents-list', title: 'Agents', icon: <Bot className="h-4 w-4" />, mobileClassName: 'w-[min(88vw,340px)]',
        resize: { layoutKey: 'nova-agents-list-layout', label: t('layout.resize.sidebar'), defaultSize: '240px', minSize: '200px', maxSize: '40%' },
        content: <AgentList active={activeSelection} customAgents={customAgents}
          onSelect={(sel) => { void saveNow().then(() => { if (activeLayer === 'workspace' && isCustom(sel)) setActiveLayer('user'); setActiveSelection(sel); closeMobilePanes() }).catch(() => undefined) }}
          onCreate={(kind) => { const open = () => { setActiveLayer('user'); setCreateRuntimeKind(kind); closeMobilePanes(); setCreateOpen(true) }; if (activeLayer === 'workspace') void saveNow().then(open).catch(() => undefined); else open() }} />,
      }}
      agent={{
        available: activeLayer === 'user' || targetKind === 'project', open: agentChatOpen, onOpenChange: setAgentChatOpen,
        toggleLabel: t('agents.configAgent.button'), panelId: 'agents-config-manager', panelTitle: t('agents.configAgent.title'),
        panelMobileClassName: 'w-[min(92vw,420px)]', wrapSurface: true,
        resize: { layoutKey: 'nova-agents-config-manager-layout', label: t('layout.resize.right'), defaultSize: '360px', minSize: '300px', maxSize: '65%', mainMinSize: '360px' },
        chat: { projectId: activeLayer === 'user' ? 'agents' : projectId, origin: 'agents', resourceId: `${activeLayer}:${activeAgent}`, context: configContext, onMutated: reloadAfterMutation },
      }}
    >
      <main ref={configRef} className="h-full min-h-0 overflow-y-auto overflow-x-hidden">
        <div className="@container/agent-settings mx-auto flex w-full min-w-0 max-w-4xl flex-col gap-5 px-4 py-5 sm:px-6">
          <AgentHeader agent={selected} customAgent={selectedCustom} onArchive={selectedCustom ? () => { mutateCustom((a) => ({ ...a, enabled: false })); setActiveSelection(runtimeKindForContract(selectedCustom.contract) ?? 'ide') } : undefined} />
          <Tabs value={visibleTab} onValueChange={(v) => { setConfigurationTab(v as ConfigurationTab); configRef.current?.scrollTo({ top: 0 }) }} className="min-w-0 gap-4">
            <TabsList variant="line" aria-label={t('agents.tabs.label')} className="w-full justify-start gap-2 overflow-x-auto border-b border-[var(--nova-border)] p-0 group-data-horizontal/tabs:h-11">
              {(['behavior', 'runtime', 'capabilities', 'context'] as const).filter((tab) => tab !== 'capabilities' || selected.capabilityMode !== 'model_only').map((tab) => (
                <TabsTrigger key={tab} value={tab} onFocus={(e) => e.currentTarget.scrollIntoView({ block: 'nearest', inline: 'nearest' })} className="shrink-0 flex-none px-2 text-xs focus-visible:ring-inset group-data-horizontal/tabs:after:bottom-0 @xl/agent-settings:px-4">{t(`agents.tabs.${tab}`)}</TabsTrigger>
              ))}
            </TabsList>

            <TabsContent value="behavior" forceMount className="min-w-0 space-y-6 text-xs data-[state=inactive]:hidden">
              {selectedCustom && <section className="grid gap-3 border-b border-[var(--nova-border)] pb-5 @xl/agent-settings:grid-cols-2">
                <label className="grid gap-1.5 text-xs"><span className="font-medium">{t('agents.custom.name')}</span><Input value={layerCustom?.name ?? selectedCustom.name ?? ''} placeholder={selectedCustom.name} maxLength={80} onChange={(e) => mutateCustom((a) => ({ ...a, name: e.target.value }))} /></label>
                <label className="grid gap-1.5 text-xs"><span className="font-medium">{t('agents.custom.baseKind')}</span><Input value={t(AGENTS.find((i) => i.key === runtimeKindForContract(selectedCustom.contract))?.titleKey ?? 'agents.ide.title')} disabled /></label>
                <label className="col-span-full grid gap-1.5 text-xs"><span className="font-medium">{t('agents.custom.description')}</span><Textarea autoResize value={layerCustom?.description ?? selectedCustom.description ?? ''} placeholder={selectedCustom.description} maxLength={320} onChange={(e) => mutateCustom((a) => ({ ...a, description: e.target.value }))} /></label>
              </section>}
              <AgentConfigurationDisclosure key={`behavior:${activeSelection}`} id="behavior" icon={ScrollText} title={t('agents.module.behavior')} summary={t('agents.prompt.customHint')} defaultOpen>
                {selectedCustom ? <CustomAgentBehaviorSection instructions={layerCustom?.instructions ?? selectedCustom.instructions ?? ''} runtimeContract={promptSources?.find((s) => s.id === 'runtime_contract')?.content} outputProtocol={promptSources?.find((s) => s.id === 'output_protocol')?.content} onChange={(instructions) => mutateCustom((a) => ({ ...a, instructions }))} />
                  : <AgentPromptSection value={draft.agent_prompts?.[activeAgent] ?? {}} inherited={mergeAgentPromptOverride(inheritedSettings.agent_prompts?.default ?? {}, inheritedSettings.agent_prompts?.[activeAgent] ?? {})} builtin={layered?.builtin_agent_prompts?.[activeAgent]?.system_prompt ?? ''} blocks={layered?.builtin_agent_prompt_blocks?.[activeAgent]} sources={promptSources} onChange={(p: Partial<AgentPromptOverride>) => patchBuiltIn('agent_prompts', p)} />}
              </AgentConfigurationDisclosure>
            </TabsContent>

            <TabsContent value="runtime" forceMount className="min-w-0 space-y-6 text-xs data-[state=inactive]:hidden">
              {engineAgent ? <AgentEngineSection key={`engine:${targetKey}:${activeLayer}:${activeSelection}:${toolNavigationIntent?.nonce ?? 0}`} value={engineValue} inherited={inheritedEngine} onChange={setEngine} beforeSwitch={saveNow} onCatalog={setEngines} />
                : <AgentConfigurationDisclosure key={`runtime:${activeSelection}:${toolNavigationIntent?.nonce ?? 0}`} id="runtime" icon={Cpu} title={t('agentRuntime.title')} summary={t('agentRuntime.native')} defaultOpen><p className="text-xs text-muted-foreground">{t('agentRuntime.nativeOnly')}</p></AgentConfigurationDisclosure>}
              {(Boolean(selectedCustom) || isStandalone(activeAgent)) && editable('native.model') && (
                <AgentConfigurationDisclosure key={`model:${activeSelection}:${toolNavigationIntent?.nonce ?? 0}`} id="model" icon={Brain} title={t('agents.module.model')} summary={modelSummary} defaultOpen={!selectedCustom || (toolNavigationIntent?.target.kind === 'config_resource' && toolNavigationIntent.target.section === 'runtime')}>
                  {activeLayer === 'user' ? <AgentModelSection value={modelValue} inherited={inheritedModel} profiles={profileOptions} onChange={setAgentModel} /> : <section className="border-b border-[var(--nova-border)] pb-5 text-xs text-[var(--nova-text-muted)]">{t('agents.model.userScoped')}</section>}
                  {activeAgent === 'image' && activeLayer === 'user' && <AgentImageModelSection value={selectedCustom ? layerCustom?.image_api_profile_id ?? selectedCustom.image_api_profile_id ?? '' : draft.default_image_api_profile_id ?? ''} inherited={inheritedImageProfileID} profiles={imageProfileOptions} onChange={(id) => selectedCustom ? mutateCustom((a) => ({ ...a, image_api_profile_id: id })) : setDraft((cur) => ({ ...cur, default_image_api_profile_id: id }))} />}
                </AgentConfigurationDisclosure>
              )}
              {engineAgent && sections?.some((s) => s.state === 'inactive') && (
                <AgentConfigurationDisclosure key={`inactive:${activeSelection}:${resolvedEngine.selected}`} id="inactive-runtime" icon={Brain} title={t('agentRuntime.configuration.savedOtherRuntimes')} summary={t('agentRuntime.configuration.switchToEdit')}>
                  <fieldset disabled aria-label={t('agentRuntime.configuration.savedOtherRuntimes')} className="flex min-w-0 flex-col gap-5 opacity-70">
                    {resolvedEngine.selected !== 'native' && <p className="text-[11px] leading-relaxed text-[var(--nova-text-muted)]">{t('agentRuntime.nativeInactive')}</p>}
                    {hasInactive('native.model') && <AgentModelSection value={modelValue} inherited={inheritedModel} profiles={profileOptions} onChange={noop} />}
                    {hasInactive('native.permissions') && <AgentToolSection value={toolValue} rows={configuredTools} onChange={noop} />}
                    {resolvedContext && hasInactive('native.context_policy') && <AgentRuntimeContextSection value={contextValue} resolved={resolvedContext} inputBudget={false} onChange={noop} />}
                    {resolvedContext && hasInactive('native.checkpoint') && <AgentCheckpointSection value={contextValue} resolved={resolvedContext} sources={compactionSources} onChange={noop} />}
                    {hasInactive('native.subagents') && (selectedCustom ? <AgentDelegationPolicySection value={layerCustom?.delegation ?? selectedCustom.delegation ?? { mode: 'compatible' }} runtimeKind={activeAgent} subAgents={effective.sub_agents ?? []} onChange={noop} />
                      : <AgentSubAgentSection agent={engineAgent} toolRows={configuredTools} generalSettings={draft.general_sub_agents} effectiveGeneralSettings={effective.general_sub_agents} subAgents={draft.sub_agents ?? []} effectiveSubAgents={effective.sub_agents ?? []} profiles={profileOptions} onGeneralChange={noop} onChange={noop} />)}
                    {(['codex', 'claude', 'grok', 'antigravity'] as const).map((kind) => { const s = resolvedEngine[kind]; return s && hasInactive(`${kind}.model` as ConfigurationSectionID) ? <dl key={kind} className="grid grid-cols-2 gap-2"><dt>{t(`agentRuntime.${kind}`)} · {t('agentRuntime.model')}</dt><dd className="break-words">{s.profile_id ?? s.model}</dd><dt>{t('agentRuntime.effort')}</dt><dd>{s.effort ?? t('agentRuntime.defaultEffort')}</dd></dl> : null })}
                  </fieldset>
                </AgentConfigurationDisclosure>
              )}
            </TabsContent>

            <TabsContent value="capabilities" forceMount className="min-w-0 space-y-6 text-xs data-[state=inactive]:hidden">
              {selected.capabilityMode === 'tools' && (
                <AgentConfigurationDisclosure key={`capabilities:${activeSelection}`} id="capabilities" icon={Wrench} title={t('agents.module.capabilities')} summary={t('agents.module.capabilitiesSummary', { count: activeTools.filter((r) => r.allowed).length })} defaultOpen>
                  {editable('native.permissions') ? <AgentToolSection value={toolValue} rows={configuredTools} onChange={setAgentTool} /> : <ul className="grid gap-2 @xl/agent-settings:grid-cols-2">{activeTools.filter((r) => r.allowed).map((row) => <li key={row.key}><span className="font-medium">{t(row.titleKey)}</span><span className="ml-2 break-words text-muted-foreground">{row.toolNames.join(', ')}</span></li>)}</ul>}
                  {selectedCustom && <AgentToolGuidanceSection rows={activeTools} value={layerCustom?.tool_guidance ?? selectedCustom.tool_guidance ?? {}} onChange={(tool_guidance) => mutateCustom((a) => ({ ...a, tool_guidance }))} />}
                  {editable('shared.skills') && (skillsAllowed || !editable('native.permissions')) && <AgentSkillPolicySection skills={skills} value={selectedCustom ? (layerCustom?.skill_policy ?? selectedCustom.skill_policy ?? { mode: 'managed' }) : skillOverrideToPolicy(draft.agent_skills?.[activeAgent] ?? {})} allowExplicit={Boolean(selectedCustom)} onChange={selectedCustom ? (skill_policy) => mutateCustom((a) => ({ ...a, skill_policy })) : setBuiltInSkillPolicy} />}
                  {selectedCustom && editable('native.subagents') && <AgentDelegationPolicySection value={layerCustom?.delegation ?? selectedCustom.delegation ?? { mode: 'compatible' }} runtimeKind={activeAgent} subAgents={effective.sub_agents ?? []} onChange={(delegation) => mutateCustom((a) => ({ ...a, delegation }))} />}
                  {!selectedCustom && engineAgent && editable('native.subagents') && <AgentSubAgentSection agent={engineAgent} toolRows={configuredTools} generalSettings={draft.general_sub_agents} effectiveGeneralSettings={effective.general_sub_agents} subAgents={draft.sub_agents ?? []} effectiveSubAgents={effective.sub_agents ?? []} profiles={profileOptions}
                    onGeneralChange={(agent, value) => setDraft((cur) => ({ ...cur, general_sub_agents: { ...(cur.general_sub_agents ?? {}), [agent]: value } }))}
                    onChange={(updater: (cur: NonNullable<Settings['sub_agents']>) => NonNullable<Settings['sub_agents']>) => setDraft((cur) => ({ ...cur, sub_agents: updater(cur.sub_agents ?? []) }))} />}
                </AgentConfigurationDisclosure>
              )}
            </TabsContent>

            <TabsContent value="context" forceMount className="min-w-0 space-y-6 text-xs data-[state=inactive]:hidden">
              <AgentConfigurationDisclosure key={`context:${activeSelection}`} id="context" icon={FolderOpen} title={t('agents.module.context')} summary={editable('native.context_policy') ? contextSummary : t('agentRuntime.sharedInputBudget')} defaultOpen>
                {resolvedContext && editable('shared.input_budget') && <AgentRuntimeContextSection value={contextValue} resolved={resolvedContext} onChange={setAgentContext} contextPolicy={editable('native.context_policy')} />}
                {resolvedContext && editable('native.checkpoint') && <AgentCheckpointSection value={contextValue} resolved={resolvedContext} sources={compactionSources} onChange={setAgentContext} />}
                {selectedCustom && editable('shared.context_sources') && <AgentContextBindingsSection value={layerCustom?.context_bindings ?? selectedCustom.context_bindings ?? []} onChange={(context_bindings) => mutateCustom((a) => ({ ...a, context_bindings }))} />}
                {editable('native.context_policy') && <AgentContextSection agent={selected.key} effective={effective} resolved={resolvedContext} />}
              </AgentConfigurationDisclosure>
            </TabsContent>
          </Tabs>
        </div>
      </main>
      <CreateCustomAgentDialog open={createOpen} initialRuntimeKind={createRuntimeKind} onOpenChange={setCreateOpen} onCreate={(agent) => { if (!layered) return; setDraft((cur) => ({ ...cur, custom_agents: [...(cur.custom_agents ?? []), cloneBuiltInAgent(agent, layered, effective)] })); setActiveSelection(`custom:${agent.id}`) }} />
    </ResourceManagerShell>
  )
}
