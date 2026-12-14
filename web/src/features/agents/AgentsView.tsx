import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Bot, Brain, Cpu, FolderOpen, ScrollText, Wrench } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { useResponsiveAgentOpen } from '@/components/layout/resource-workspace'
import { ResourceManagerShell } from '@/components/resource-manager/ResourceManagerShell'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { resolveRuntimePreferences, type ConfigurationSectionID, type EngineDescriptor, type RuntimePreferences } from '@/features/agent-runtime/types'
import type {
  AgentContextOverride, AgentModelOverride, AgentPromptOverride, AgentRuntimeKind, AgentSkillOverride,
  AgentSkillPolicy, AgentToolOverride, CustomAgentConfig, Settings, SettingsLayer,
} from '@/features/settings/types'
import { useLayeredSettingsDraft } from '@/features/settings/use-layered-settings-draft'
import { getSkills, resourceTargetKey, type ResourceTarget, type SkillSummary } from '@/lib/api'
import { AgentEngineSection } from './AgentEngineSection'
import { AgentCheckpointSection, AgentRuntimeContextSection } from './AgentRuntimeContextSection'
import {
  AgentContextSection, AgentImageModelSection, AgentModelSection, AgentPromptSection, AgentToolSection,
  mergeAgentModelOverride, mergeAgentPromptOverride,
} from './agent-configuration-sections'
import { buildImageProfileOptions, buildProfileOptions, cloneBuiltInAgent, resolveInheritedImageProfileID, skillOverrideToPolicy } from './agent-definition-state'
import { AgentConfigurationDisclosure } from './agent-form-controls'
import { AGENTS, runtimeKindForContract, toolDefinitionsFromManifest, type SubAgentParentKey, type ToolKey, type VisibleAgentKey } from './agent-registry'
import { AgentSubAgentSection } from './agent-subagent-section'
import { AgentContextBindingsSection, AgentDelegationPolicySection, AgentSkillPolicySection, AgentToolGuidanceSection, CustomAgentBehaviorSection } from './custom-agent-definition-sections'
import {
  AgentHeader, AgentList, CreateCustomAgentDialog, CustomAgentIdentitySection,
  findCustomAgent, isVisibleCustomAgent, mergeCustomAgentViews, updateCustomAgent, type AgentSelectionID,
} from './custom-agent-management'

type ConfigurationTab = 'behavior' | 'runtime' | 'capabilities' | 'context'
const isCustomSelection = (s: AgentSelectionID) => s.startsWith('custom:')
const isSubAgentParent = (a: VisibleAgentKey): a is SubAgentParentKey => a === 'general' || a === 'ide' || a === 'interactive_story'
const isStandaloneModelAgent = (a: VisibleAgentKey) => a === 'image' || a === 'version_summary' || a === 'tool_agent'

export function AgentsView({ target, toolNavigationIntent }: { target: ResourceTarget; toolNavigationIntent?: ToolNavigationIntent | null }) {
  const { t } = useTranslation()
  const targetKind = target.kind
  const projectId = target.kind === 'project' ? target.projectId : ''
  const resourceTarget = useMemo<ResourceTarget>(() => targetKind === 'project' ? { kind: 'project', projectId } : { kind: 'global' }, [projectId, targetKind])
  const targetKey = resourceTargetKey(resourceTarget)

  const [activeSelection, setActiveSelection] = useState<AgentSelectionID>('ide')
  const [selectedLayer, setActiveLayer] = useState<SettingsLayer>('user')
  const activeLayer: SettingsLayer = isCustomSelection(activeSelection) ? 'user' : (targetKind === 'project' ? selectedLayer : 'user')
  const agentAvailable = activeLayer === 'user' || targetKind === 'project'
  const { layered, draft, setDraft, error, autosaveStatus, autosaveError, reload, saveNow } = useLayeredSettingsDraft({ target: resourceTarget, layer: activeLayer, sourcePrefix: 'agents-view' })
  const [createOpen, setCreateOpen] = useState(false)
  const [createRuntimeKind, setCreateRuntimeKind] = useState<AgentRuntimeKind>('ide')
  const [skills, setSkills] = useState<SkillSummary[]>([])
  const [engines, setEngines] = useState<EngineDescriptor[]>([])
  const [agentChatOpen, setAgentChatOpen] = useResponsiveAgentOpen()
  const [configurationTab, setConfigurationTab] = useState<ConfigurationTab>('behavior')
  const toolNavigationNonceRef = useRef(0)
  const configurationRef = useRef<HTMLElement>(null)

  useEffect(() => {
    const intent = toolNavigationIntent
    if (!intent || intent.nonce === toolNavigationNonceRef.current || intent.target.kind !== 'config_resource' || intent.target.resource !== 'agent_profile') return
    const fixed = AGENTS.find((a) => a.key === intent.target.id)
    if (fixed) setActiveSelection(fixed.key)
    else if (layered?.effective.custom_agents?.some((a) => a.id === intent.target.id)) setActiveSelection(`custom:${intent.target.id}`)
    else return
    if (intent.target.section === 'runtime') setConfigurationTab('runtime')
    toolNavigationNonceRef.current = intent.nonce
    if (intent.target.scope === 'workspace' && targetKind === 'project') setActiveLayer('workspace')
    else if (intent.target.scope === 'user') setActiveLayer('user')
  }, [layered?.effective.custom_agents, targetKind, toolNavigationIntent?.nonce])

  useEffect(() => {
    const navTarget = toolNavigationIntent?.target
    if (!layered || navTarget?.kind !== 'config_resource' || navTarget.resource !== 'agent_profile' || navTarget.section !== 'runtime'
      || navTarget.id !== activeSelection.replace(/^custom:/, '') || (navTarget.scope === 'user' && activeLayer !== 'user')) return
    const section = configurationRef.current?.querySelector<HTMLElement>('[data-agent-configuration-section="runtime"], [data-agent-configuration-section="model"]')
    section?.scrollIntoView({ block: 'start' })
    section?.querySelector<HTMLButtonElement>('button')?.focus({ preventScroll: true })
  }, [Boolean(layered), activeSelection, activeLayer, configurationTab, toolNavigationIntent?.nonce])

  useEffect(() => {
    let cancelled = false
    const loadSkills = () => {
      getSkills(resourceTarget)
        .then((snap) => { if (!cancelled) setSkills(snap.skills.filter((s) => s.active)) })
        .catch((err) => { if (!cancelled) console.warn('[agents] load skills failed', err) })
    }
    const onSkillsUpdated = (e: Event) => {
      const changed = (e as CustomEvent<{ targetKey?: string }>).detail?.targetKey
      if (!changed || changed === targetKey || changed === 'global') loadSkills()
    }
    loadSkills()
    window.addEventListener('nova:skills-updated', onSkillsUpdated)
    return () => { cancelled = true; window.removeEventListener('nova:skills-updated', onSkillsUpdated) }
  }, [resourceTarget, targetKey])

  const effective = layered?.effective ?? {}
  const customAgentID = isCustomSelection(activeSelection) ? activeSelection.slice('custom:'.length) : ''
  const effectiveCustomAgents = mergeCustomAgentViews(effective.custom_agents, draft.custom_agents).filter(isVisibleCustomAgent)
  const selectedCustomAgent = effectiveCustomAgents.find((a) => a.id === customAgentID)
  const activeAgent = (runtimeKindForContract(selectedCustomAgent?.contract) ?? (customAgentID ? 'ide' : activeSelection)) as VisibleAgentKey
  const selected = AGENTS.find((a) => a.key === activeAgent) ?? AGENTS[0]
  const layerCustomAgent = findCustomAgent(draft, customAgentID)
  const inheritedSettings = layered?.inherited?.[activeLayer] ?? {}
  const inheritedCustomAgent = findCustomAgent(inheritedSettings, customAgentID)
  const profileOptions = useMemo(() => buildProfileOptions(draft, effective, t), [draft, effective, t])
  const imageProfileOptions = useMemo(() => buildImageProfileOptions(draft, effective, t), [draft, effective, t])
  const modelValue = selectedCustomAgent ? layerCustomAgent?.model ?? selectedCustomAgent.model ?? {} : draft.agent_models?.[activeAgent] ?? {}
  const inheritedModel = selectedCustomAgent ? {} : mergeAgentModelOverride(inheritedSettings.agent_models?.default ?? {}, inheritedSettings.agent_models?.[activeAgent] ?? {})
  const engineAgent = isSubAgentParent(activeAgent) ? activeAgent : null
  const engineValue = selectedCustomAgent ? layerCustomAgent?.runtime ?? selectedCustomAgent.runtime ?? {} : (engineAgent ? draft.agent_runtimes?.[engineAgent] ?? {} : {})
  const inheritedEngine = selectedCustomAgent ? {} : (engineAgent ? inheritedSettings.agent_runtimes?.[engineAgent] ?? {} : {})
  const resolvedEngine = resolveRuntimePreferences(inheritedEngine, engineValue)
  const configuration = layered?.agent_configuration?.[selectedCustomAgent?.id ?? activeAgent]
  const sections = configuration && configuration.selected === resolvedEngine.selected
    ? configuration.sections
    : engines.find((e) => e.id === resolvedEngine.selected)?.configuration_sections
  const editable = (id: ConfigurationSectionID) => !engineAgent || sections?.some((s) => s.id === id && s.state === 'editable') === true
  const promptValue = draft.agent_prompts?.[activeAgent] ?? {}
  const inheritedPrompt = mergeAgentPromptOverride(inheritedSettings.agent_prompts?.default ?? {}, inheritedSettings.agent_prompts?.[activeAgent] ?? {})
  const toolValue = selectedCustomAgent ? layerCustomAgent?.tools ?? selectedCustomAgent.tools ?? {} : draft.agent_tools?.[activeAgent] ?? {}
  const resolvedToolManifest = layered?.resolved_agent_tool_manifests?.[selectedCustomAgent?.id ?? activeAgent] ?? layered?.resolved_agent_tool_manifests?.[activeAgent]
  const toolRows = useMemo(() => toolDefinitionsFromManifest(resolvedToolManifest), [resolvedToolManifest])
  const configuredToolRows = useMemo(() => toolRows.map((row) => ({ ...row, allowed: toolValue[row.key] ?? row.allowed })), [toolRows, toolValue])
  const activeToolRows = editable('native.permissions') ? configuredToolRows : toolDefinitionsFromManifest(configuration?.selected === resolvedEngine.selected ? configuration?.tool_manifest : undefined)
  const skillsAllowed = Boolean(configuredToolRows.find((tool) => tool.key === 'skills')?.allowed ?? false)
  const contextValue = selectedCustomAgent ? layerCustomAgent?.runtime_context ?? selectedCustomAgent.runtime_context ?? {} : draft.agent_context?.[activeAgent] ?? {}
  const resolvedContext = layered?.resolved_agent_contexts?.[selectedCustomAgent?.id ?? activeAgent] ?? layered?.resolved_agent_contexts?.[activeAgent]
  const promptSources = layered?.builtin_agent_prompt_sources?.[activeAgent]?.sources
  const compactionSources = layered?.builtin_agent_compaction_sources?.[activeAgent]?.sources
  const inheritedImageProfileID = (selectedCustomAgent && inheritedCustomAgent?.image_api_profile_id) || resolveInheritedImageProfileID(layered, activeLayer)
  const activeAgentTitle = selectedCustomAgent?.name || t(selected.titleKey)
  const visibleTab = configurationTab === 'capabilities' && selected.capabilityMode === 'model_only' ? 'behavior' : configurationTab
  const modelProfileID = modelValue.profile_id || inheritedModel.profile_id || 'default'
  const modelSummary = profileOptions.find((p) => p.id === modelProfileID)?.label ?? modelProfileID
  const contextSummary = resolvedContext
    ? t('agents.module.contextSummary', { threshold: Math.round(resolvedContext.compaction_threshold * 100), toolResults: t(resolvedContext.tool_result_context_enabled ? 'agents.option.on' : 'agents.option.off') })
    : t('agents.module.contextFallbackSummary')

  const configurationContext = useMemo(() => ({
    active_settings_layer: activeLayer, active_agent: selectedCustomAgent?.id ?? activeAgent,
    active_agent_title: activeAgentTitle, write_scope_required: 'true', write_scope_hint: activeLayer,
  }), [activeAgent, activeAgentTitle, activeLayer, selectedCustomAgent?.id])

  const reloadAfterMutation = useCallback(() => { void saveNow().then(() => reload(true)).catch(() => undefined) }, [reload, saveNow])
  const mutateCustom = (mutate: (agent: CustomAgentConfig) => CustomAgentConfig) => {
    if (selectedCustomAgent) setDraft((cur) => updateCustomAgent(cur, selectedCustomAgent, mutate))
  }
  const setAgentModel = (patch: Partial<AgentModelOverride>) => selectedCustomAgent
    ? mutateCustom((a) => ({ ...a, model: { ...(a.model ?? {}), ...patch } }))
    : setDraft((cur) => ({ ...cur, agent_models: { ...(cur.agent_models ?? {}), [activeAgent]: { ...(cur.agent_models?.[activeAgent] ?? {}), ...patch } } }))
  const setAgentTool = (key: ToolKey, value: boolean | null) => {
    const patchTools = (base?: AgentToolOverride) => {
      const next: AgentToolOverride = { ...(base ?? {}) }
      if (value === null) delete next[key]; else next[key] = value
      return next
    }
    if (selectedCustomAgent) mutateCustom((a) => ({ ...a, tools: patchTools(a.tools) }))
    else setDraft((cur) => ({ ...cur, agent_tools: { ...(cur.agent_tools ?? {}), [activeAgent]: patchTools(cur.agent_tools?.[activeAgent]) } }))
  }
  const setAgentContext = (patch: Partial<AgentContextOverride>) => selectedCustomAgent
    ? mutateCustom((a) => ({ ...a, runtime_context: { ...(a.runtime_context ?? {}), ...patch } }))
    : setDraft((cur) => ({ ...cur, agent_context: { ...(cur.agent_context ?? {}), [activeAgent]: { ...(cur.agent_context?.[activeAgent] ?? {}), ...patch } } }))
  const setEngine = (runtime: RuntimePreferences) => selectedCustomAgent
    ? mutateCustom((a) => ({ ...a, runtime }))
    : engineAgent && setDraft((cur) => ({ ...cur, agent_runtimes: { ...cur.agent_runtimes, [engineAgent]: runtime } }))
  const setBuiltInSkillPolicy = (policy: AgentSkillPolicy) => {
    const next = new Map<string, boolean>()
    for (const name of policy.pinned ?? []) next.set(name, true)
    for (const name of policy.blocked ?? []) next.set(name, false)
    setDraft((cur) => ({ ...cur, agent_skills: { ...(cur.agent_skills ?? {}), [activeAgent]: Object.fromEntries(next) as AgentSkillOverride } }))
  }

  return (
    <ResourceManagerShell
      icon={Bot}
      title="Agents"
      titleAs="span"
      className="bg-[var(--nova-bg)]"
      topbarClassName="max-md:flex-wrap max-md:overflow-x-hidden"
      error={error}
      errorTitle={t('agents.saveError')}
      onSaveShortcut={() => saveNow().catch(() => undefined)}
      loading={!layered}
      headerContent={
        <ToggleGroup type="single" value={activeLayer} size="sm" spacing={1} aria-label={t('agents.layer.label')} className="rounded-[var(--nova-radius)] bg-[var(--nova-surface-2)] p-1" onValueChange={(layer) => {
          if ((layer === 'user' || layer === 'workspace') && layer !== activeLayer) void saveNow().then(() => setActiveLayer(layer)).catch(() => undefined)
        }}>
          {(targetKind === 'project' && !selectedCustomAgent ? ['user', 'workspace'] as const : ['user'] as const).map((layer) => (
            <ToggleGroupItem key={layer} value={layer} className="h-7 px-3 text-xs data-[state=on]:bg-[var(--nova-active)] data-[state=on]:text-[var(--nova-text)]">{t(`agents.layer.${layer}`)}</ToggleGroupItem>
          ))}
        </ToggleGroup>
      }
      autosave={{ status: autosaveStatus, error: autosaveError, onRetry: () => saveNow().catch(() => undefined) }}
      sidebar={{
        id: 'agents-list', title: 'Agents', icon: <Bot className="h-4 w-4" />, mobileClassName: 'w-[min(88vw,340px)]',
        resize: { layoutKey: 'nova-agents-list-layout', label: t('layout.resize.sidebar'), defaultSize: '240px', minSize: '200px', maxSize: '40%' },
        content: (
          <AgentList
            active={activeSelection}
            customAgents={effectiveCustomAgents}
            onSelect={(selection) => {
              void saveNow().then(() => {
                if (activeLayer === 'workspace' && isCustomSelection(selection)) setActiveLayer('user')
                setActiveSelection(selection); closeMobilePanes()
              }).catch(() => undefined)
            }}
            onCreate={(runtimeKind) => {
              const open = () => { setActiveLayer('user'); setCreateRuntimeKind(runtimeKind); closeMobilePanes(); setCreateOpen(true) }
              if (activeLayer === 'workspace') void saveNow().then(open).catch(() => undefined); else open()
            }}
          />
        ),
      }}
      agent={{
        available: agentAvailable, open: agentChatOpen, onOpenChange: setAgentChatOpen,
        toggleLabel: t('agents.configAgent.button'), panelId: 'agents-config-manager', panelTitle: t('agents.configAgent.title'),
        panelMobileClassName: 'w-[min(92vw,420px)]', wrapSurface: true,
        resize: { layoutKey: 'nova-agents-config-manager-layout', label: t('layout.resize.right'), defaultSize: '360px', minSize: '300px', maxSize: '65%', mainMinSize: '360px' },
        chat: { projectId: activeLayer === 'user' ? 'agents' : projectId, origin: 'agents', resourceId: `${activeLayer}:${activeAgent}`, context: configurationContext, onMutated: reloadAfterMutation },
      }}
    >
      <main ref={configurationRef} className="h-full min-h-0 overflow-y-auto overflow-x-hidden">
        <div className="@container/agent-settings mx-auto flex w-full min-w-0 max-w-4xl flex-col gap-5 px-4 py-5 sm:px-6">
          <AgentHeader
            agent={selected}
            customAgent={selectedCustomAgent}
            onArchive={selectedCustomAgent ? () => { mutateCustom((a) => ({ ...a, enabled: false })); setActiveSelection(runtimeKindForContract(selectedCustomAgent.contract) ?? 'ide') } : undefined}
          />
          <Tabs value={visibleTab} onValueChange={(v) => { setConfigurationTab(v as ConfigurationTab); configurationRef.current?.scrollTo({ top: 0 }) }} className="min-w-0 gap-4">
            <TabsList variant="line" aria-label={t('agents.tabs.label')} className="w-full justify-start gap-2 overflow-x-auto border-b border-[var(--nova-border)] p-0 group-data-horizontal/tabs:h-11">
              {(['behavior', 'runtime', 'capabilities', 'context'] as const).filter((tab) => tab !== 'capabilities' || selected.capabilityMode !== 'model_only').map((tab) => (
                <TabsTrigger key={tab} value={tab} onFocus={(e) => e.currentTarget.scrollIntoView({ block: 'nearest', inline: 'nearest' })} className="shrink-0 flex-none px-2 text-xs focus-visible:ring-inset group-data-horizontal/tabs:after:bottom-0 @xl/agent-settings:px-4">
                  {t(`agents.tabs.${tab}`)}
                </TabsTrigger>
              ))}
            </TabsList>

            <TabsContent value="behavior" forceMount className="min-w-0 space-y-6 text-xs data-[state=inactive]:hidden">
              {selectedCustomAgent && <CustomAgentIdentitySection agent={selectedCustomAgent} value={layerCustomAgent} onChange={(patch) => mutateCustom((a) => ({ ...a, ...patch }))} />}
              <AgentConfigurationDisclosure key={`behavior:${activeSelection}`} id="behavior" icon={ScrollText} title={t('agents.module.behavior')} summary={t('agents.prompt.customHint')} defaultOpen>
                {selectedCustomAgent ? (
                  <CustomAgentBehaviorSection
                    instructions={layerCustomAgent?.instructions ?? selectedCustomAgent.instructions ?? ''}
                    runtimeContract={promptSources?.find((s) => s.id === 'runtime_contract')?.content}
                    outputProtocol={promptSources?.find((s) => s.id === 'output_protocol')?.content}
                    onChange={(instructions) => mutateCustom((a) => ({ ...a, instructions }))}
                  />
                ) : (
                  <AgentPromptSection
                    value={promptValue} inherited={inheritedPrompt}
                    builtin={layered?.builtin_agent_prompts?.[activeAgent]?.system_prompt ?? ''}
                    blocks={layered?.builtin_agent_prompt_blocks?.[activeAgent]} sources={promptSources}
                    onChange={(patch: Partial<AgentPromptOverride>) => setDraft((cur) => ({ ...cur, agent_prompts: { ...(cur.agent_prompts ?? {}), [activeAgent]: { ...(cur.agent_prompts?.[activeAgent] ?? {}), ...patch } } }))}
                  />
                )}
              </AgentConfigurationDisclosure>
            </TabsContent>

            <TabsContent value="runtime" forceMount className="min-w-0 space-y-6 text-xs data-[state=inactive]:hidden">
              {engineAgent ? (
                <AgentEngineSection key={`engine:${targetKey}:${activeLayer}:${activeSelection}:${toolNavigationIntent?.nonce ?? 0}`} value={engineValue} inherited={inheritedEngine} onChange={setEngine} beforeSwitch={saveNow} onCatalog={setEngines} />
              ) : (
                <AgentConfigurationDisclosure key={`runtime:${activeSelection}:${toolNavigationIntent?.nonce ?? 0}`} id="runtime" icon={Cpu} title={t('agentRuntime.title')} summary={t('agentRuntime.native')} defaultOpen>
                  <p className="text-xs text-muted-foreground">{t('agentRuntime.nativeOnly')}</p>
                </AgentConfigurationDisclosure>
              )}
              {(Boolean(selectedCustomAgent) || isStandaloneModelAgent(activeAgent)) && editable('native.model') && (
                <AgentConfigurationDisclosure
                  key={`model:${activeSelection}:${toolNavigationIntent?.nonce ?? 0}`} id="model" icon={Brain} title={t('agents.module.model')} summary={modelSummary}
                  defaultOpen={!selectedCustomAgent || (toolNavigationIntent?.target.kind === 'config_resource' && toolNavigationIntent.target.section === 'runtime')}
                >
                  {activeLayer === 'user' ? <AgentModelSection value={modelValue} inherited={inheritedModel} profiles={profileOptions} onChange={setAgentModel} /> : (
                    <section className="border-b border-[var(--nova-border)] pb-5 text-xs text-[var(--nova-text-muted)]">{t('agents.model.userScoped')}</section>
                  )}
                  {activeAgent === 'image' && activeLayer === 'user' && (
                    <AgentImageModelSection
                      value={selectedCustomAgent ? layerCustomAgent?.image_api_profile_id ?? selectedCustomAgent.image_api_profile_id ?? '' : draft.default_image_api_profile_id ?? ''}
                      inherited={inheritedImageProfileID} profiles={imageProfileOptions}
                      onChange={(id) => selectedCustomAgent ? mutateCustom((a) => ({ ...a, image_api_profile_id: id })) : setDraft((cur) => ({ ...cur, default_image_api_profile_id: id }))}
                    />
                  )}
                </AgentConfigurationDisclosure>
              )}
              {engineAgent && sections?.some((s) => s.state === 'inactive') && (
                <AgentConfigurationDisclosure key={`inactive:${activeSelection}:${resolvedEngine.selected}`} id="inactive-runtime" icon={Brain} title={t('agentRuntime.configuration.savedOtherRuntimes')} summary={t('agentRuntime.configuration.switchToEdit')}>
                  <fieldset disabled aria-label={t('agentRuntime.configuration.savedOtherRuntimes')} className="flex min-w-0 flex-col gap-5 opacity-70">
                    {resolvedEngine.selected !== 'native' && <p className="text-[11px] leading-relaxed text-[var(--nova-text-muted)]">{t('agentRuntime.nativeInactive')}</p>}
                    {sections.some((s) => s.id === 'native.model' && s.state === 'inactive') && <AgentModelSection value={modelValue} inherited={inheritedModel} profiles={profileOptions} onChange={() => undefined} />}
                    {sections.some((s) => s.id === 'native.permissions' && s.state === 'inactive') && <AgentToolSection value={toolValue} rows={configuredToolRows} onChange={() => undefined} />}
                    {resolvedContext && sections.some((s) => s.id === 'native.context_policy' && s.state === 'inactive') && <AgentRuntimeContextSection value={contextValue} resolved={resolvedContext} inputBudget={false} onChange={() => undefined} />}
                    {resolvedContext && sections.some((s) => s.id === 'native.checkpoint' && s.state === 'inactive') && <AgentCheckpointSection value={contextValue} resolved={resolvedContext} sources={compactionSources} onChange={() => undefined} />}
                    {sections.some((s) => s.id === 'native.subagents' && s.state === 'inactive') && (selectedCustomAgent
                      ? <AgentDelegationPolicySection value={layerCustomAgent?.delegation ?? selectedCustomAgent.delegation ?? { mode: 'compatible' }} runtimeKind={activeAgent} subAgents={effective.sub_agents ?? []} onChange={() => undefined} />
                      : <AgentSubAgentSection agent={engineAgent} toolRows={configuredToolRows} generalSettings={draft.general_sub_agents} effectiveGeneralSettings={effective.general_sub_agents} subAgents={draft.sub_agents ?? []} effectiveSubAgents={effective.sub_agents ?? []} profiles={profileOptions} onGeneralChange={() => undefined} onChange={() => undefined} />)}
                    {(['codex', 'claude', 'grok', 'antigravity'] as const).map((kind) => {
                      const s = resolvedEngine[kind]
                      return s && sections.some((sec) => sec.id === `${kind}.model` && sec.state === 'inactive') ? (
                        <dl key={kind} className="grid grid-cols-2 gap-2">
                          <dt>{t(`agentRuntime.${kind}`)} · {t('agentRuntime.model')}</dt><dd className="break-words">{s.profile_id ?? s.model}</dd>
                          <dt>{t('agentRuntime.effort')}</dt><dd>{s.effort ?? t('agentRuntime.defaultEffort')}</dd>
                        </dl>
                      ) : null
                    })}
                  </fieldset>
                </AgentConfigurationDisclosure>
              )}
            </TabsContent>

            <TabsContent value="capabilities" forceMount className="min-w-0 space-y-6 text-xs data-[state=inactive]:hidden">
              {selected.capabilityMode === 'tools' && (
                <AgentConfigurationDisclosure key={`capabilities:${activeSelection}`} id="capabilities" icon={Wrench} title={t('agents.module.capabilities')} summary={t('agents.module.capabilitiesSummary', { count: activeToolRows.filter((r) => r.allowed).length })} defaultOpen>
                  {editable('native.permissions') ? <AgentToolSection value={toolValue} rows={configuredToolRows} onChange={setAgentTool} /> : (
                    <ul className="grid gap-2 @xl/agent-settings:grid-cols-2">
                      {activeToolRows.filter((r) => r.allowed).map((row) => <li key={row.key}><span className="font-medium">{t(row.titleKey)}</span><span className="ml-2 break-words text-muted-foreground">{row.toolNames.join(', ')}</span></li>)}
                    </ul>
                  )}
                  {selectedCustomAgent && <AgentToolGuidanceSection rows={activeToolRows} value={layerCustomAgent?.tool_guidance ?? selectedCustomAgent.tool_guidance ?? {}} onChange={(tool_guidance) => mutateCustom((a) => ({ ...a, tool_guidance }))} />}
                  {editable('shared.skills') && (skillsAllowed || !editable('native.permissions')) && (
                    <AgentSkillPolicySection
                      skills={skills}
                      value={selectedCustomAgent ? (layerCustomAgent?.skill_policy ?? selectedCustomAgent.skill_policy ?? { mode: 'managed' }) : skillOverrideToPolicy(draft.agent_skills?.[activeAgent] ?? {})}
                      allowExplicit={Boolean(selectedCustomAgent)}
                      onChange={selectedCustomAgent ? (skill_policy) => mutateCustom((a) => ({ ...a, skill_policy })) : setBuiltInSkillPolicy}
                    />
                  )}
                  {selectedCustomAgent && editable('native.subagents') && <AgentDelegationPolicySection value={layerCustomAgent?.delegation ?? selectedCustomAgent.delegation ?? { mode: 'compatible' }} runtimeKind={activeAgent} subAgents={effective.sub_agents ?? []} onChange={(delegation) => mutateCustom((a) => ({ ...a, delegation }))} />}
                  {!selectedCustomAgent && engineAgent && editable('native.subagents') && (
                    <AgentSubAgentSection
                      agent={engineAgent} toolRows={configuredToolRows}
                      generalSettings={draft.general_sub_agents} effectiveGeneralSettings={effective.general_sub_agents}
                      subAgents={draft.sub_agents ?? []} effectiveSubAgents={effective.sub_agents ?? []} profiles={profileOptions}
                      onGeneralChange={(agent, value) => setDraft((cur) => ({ ...cur, general_sub_agents: { ...(cur.general_sub_agents ?? {}), [agent]: value } }))}
                      onChange={(updater: (cur: NonNullable<Settings['sub_agents']>) => NonNullable<Settings['sub_agents']>) => setDraft((cur) => ({ ...cur, sub_agents: updater(cur.sub_agents ?? []) }))}
                    />
                  )}
                </AgentConfigurationDisclosure>
              )}
            </TabsContent>

            <TabsContent value="context" forceMount className="min-w-0 space-y-6 text-xs data-[state=inactive]:hidden">
              <AgentConfigurationDisclosure key={`context:${activeSelection}`} id="context" icon={FolderOpen} title={t('agents.module.context')} summary={editable('native.context_policy') ? contextSummary : t('agentRuntime.sharedInputBudget')} defaultOpen>
                {resolvedContext && editable('shared.input_budget') && <AgentRuntimeContextSection value={contextValue} resolved={resolvedContext} onChange={setAgentContext} contextPolicy={editable('native.context_policy')} />}
                {resolvedContext && editable('native.checkpoint') && <AgentCheckpointSection value={contextValue} resolved={resolvedContext} sources={compactionSources} onChange={setAgentContext} />}
                {selectedCustomAgent && editable('shared.context_sources') && <AgentContextBindingsSection value={layerCustomAgent?.context_bindings ?? selectedCustomAgent.context_bindings ?? []} onChange={(context_bindings) => mutateCustom((a) => ({ ...a, context_bindings }))} />}
                {editable('native.context_policy') && <AgentContextSection agent={selected.key} effective={effective} resolved={resolvedContext} />}
              </AgentConfigurationDisclosure>
            </TabsContent>
          </Tabs>
        </div>
      </main>
      <CreateCustomAgentDialog
        open={createOpen} initialRuntimeKind={createRuntimeKind} onOpenChange={setCreateOpen}
        onCreate={(agent) => {
          if (!layered) return
          setDraft((cur) => ({ ...cur, custom_agents: [...(cur.custom_agents ?? []), cloneBuiltInAgent(agent, layered, effective)] }))
          setActiveSelection(`custom:${agent.id}`)
        }}
      />
    </ResourceManagerShell>
  )
}
