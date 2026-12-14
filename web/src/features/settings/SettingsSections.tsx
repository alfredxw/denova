import { memo, useCallback, useState, type Dispatch, type ReactNode, type SetStateAction } from 'react'
import { useTranslation } from 'react-i18next'
import { SettingsFieldRow } from '@/components/forms/settings-field-row'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { useAgentApprovalMode } from '@/features/agent-approval/AgentApprovalProvider'
import { AnalyticsSettings } from '@/features/analytics/AnalyticsPreferences'
import { ONBOARDING_OPEN_EVENT } from '@/features/onboarding/events'
import { withErrorLogID } from '@/lib/api-client'
import { desktopBridge } from '@/lib/desktop'
import { toast } from '@/lib/toast'
import { DecisionSettingsEditor, EMPTY_DECISION_SETTINGS } from './DecisionSettingsEditor'
import { imageAPIEndpointsForEditor, imageAPIProfilesForEditor, modelEndpointsForEditor, modelProfilesForEditor } from './EndpointProfilesShell'
import { FontPicker } from './FontPicker'
import { ImageAPIProfilesEditor } from './ImageAPIProfilesEditor'
import { LANAccessSettings } from './LANAccessSettings'
import { ModelProfilesEditor } from './ModelProfilesEditor'
import { ApprovalRulesEditor, DataDirectorySetting, EMPTY_SPEECH_SETTINGS, MarketSettings, SpeechSettingsEditor, TerminalShellField } from './SettingsAuxControls'
import { AgentApprovalModeSelect, AgentTraceDisplaySelect, BoolTri, FieldRow, LanguageSelect, MotionIntensitySelect, Num, ReadOnly, ShellEnvironmentSelect, Text, TextSizeRow, ThemeSelect, TraceCaptureSelect, TraceExporterSelect } from './SettingsFields'
import { SettingsPageVisibility } from './SettingsPageFrame'
import { TerminalCommandsEditor, terminalCommandsForEditor } from './TerminalCommandsEditor'
import { TextSizeControl } from './TextSizeControl'
import { UpdateSettings } from './UpdateSettings'
import { WebAccessSettingsEditor } from './WebAccessSettingsEditor'
import { revokeAgentApprovalRule } from './api'
import { DEFAULT_READING_FONT_SIZE, DEFAULT_UI_FONT_SIZE, READING_FONT_SIZE_STEPS, UI_FONT_SIZE_STEPS } from './font-size-steps'
import { applyReadingTypographySettings, applyUIFontSize } from './font-variables'
import { DEFAULT_IMAGE_API_PROFILE_ID, imageAPIEndpointsWithDefault, imageAPIProfilesWithDefault } from './image-profiles'
import { DEFAULT_MODEL_PROFILE_ID, modelEndpointsWithDefault, modelProfilesWithDefault } from './model-profiles'
import { SETTINGS_SECTIONS, type SettingsFieldRequest, type SettingsSectionId } from './settings-sections'
import type { ImageAPIEndpointSettings, ImageAPIProfileSettings, LabSettings, LayeredSettings, ModelEndpointSettings, ModelProfileSettings, Settings } from './types'

interface SettingsSectionsProps {
  layered: LayeredSettings
  draft: Settings
  setDraft: Dispatch<SetStateAction<Settings>>
  fieldRequest?: SettingsFieldRequest
  onSelectSection: (id: SettingsSectionId) => void
  onSave: () => Promise<unknown>
}

const EXECUTION_NUM_FIELDS: Array<{ key: keyof Settings; labelKey: string; min?: number; max?: number }> = [
  { key: 'max_iteration', labelKey: 'settings.agent.maxIteration' },
  { key: 'model_max_retries', labelKey: 'settings.agent.modelMaxRetries' },
  { key: 'agent_idle_timeout_seconds', labelKey: 'settings.agent.idleTimeoutSeconds', min: 0 },
  { key: 'agent_tool_result_limit_kb', labelKey: 'settings.agent.toolResultLimitKB', min: 1 },
  { key: 'agent_tool_parallelism', labelKey: 'settings.agent.toolParallelism', min: 1, max: 64 },
  { key: 'agent_subagent_parallelism', labelKey: 'settings.agent.subAgentParallelism', min: 1, max: 32 },
  { key: 'agent_script_timeout_seconds', labelKey: 'settings.agent.scriptTimeoutSeconds', min: 0 },
]

/** Keep the form independent of route visibility, navigation, and autosave status. */
export const SettingsSections = memo(function SettingsSections({ layered, draft, setDraft, fieldRequest, onSelectSection, onSave }: SettingsSectionsProps) {
  const { t } = useTranslation()
  const approval = useAgentApprovalMode()
  const [revokingApprovalRuleID, setRevokingApprovalRuleID] = useState('')
  const effective = layered?.effective ?? {}
  const inherited = layered?.inherited?.user ?? {}
  const showDebugSettings = layered?.runtime?.dev_mode === true

  const revokeApprovalRule = useCallback(async (id: string) => {
    if (revokingApprovalRuleID) return
    setRevokingApprovalRuleID(id)
    try {
      await revokeAgentApprovalRule(id)
      toast.success(t('agentApproval.rules.revokeSucceeded'))
    } catch (cause) {
      console.error(`[settings] failed to revoke agent approval rule id=${id}`, cause)
      toast.error(withErrorLogID(t('agentApproval.rules.revokeFailed'), cause))
    } finally {
      setRevokingApprovalRuleID('')
    }
  }, [revokingApprovalRuleID, t])

  const setField = <K extends keyof Settings>(k: K, v: Settings[K]) => setDraft(d => ({ ...d, [k]: v }))
  const setLabField = <K extends keyof LabSettings>(key: K, value: LabSettings[K]) => setDraft(d => ({ ...d, labs: { ...d.labs, [key]: value } }))
  const setModelProfiles = (profiles: ModelProfileSettings[]) => setDraft(d => ({ ...d, openai_api_key: '', openai_base_url: '', openai_model: '', openai_context_window_tokens: null, model_profiles: profiles }))
  const setModelEndpoints = (endpoints: ModelEndpointSettings[]) => setDraft(d => ({ ...d, openai_api_key: '', openai_base_url: '', model_endpoints: endpoints }))
  const setDefaultModelProfile = (profileID: string) => setDraft(d => ({ ...d, agent_models: { ...d.agent_models, default: { ...d.agent_models?.default, profile_id: profileID } } }))
  const setImageAPIProfiles = (profiles: ImageAPIProfileSettings[]) => setField('image_api_profiles', profiles)
  const setImageAPIEndpoints = (endpoints: ImageAPIEndpointSettings[]) => setField('image_api_endpoints', endpoints)
  const placeholderFor = (k: keyof Settings) => {
    const v = inherited[k]
    return v === undefined || v === null || v === '' ? t('common.notSet') : t('common.defaultValue', { value: String(v) })
  }

  const sections: Record<SettingsSectionId, ReactNode> = {
    general: (
      <>
        <LanguageSelect label={t('settings.appearance.language')} value={draft.language} inherited={inherited.language} onChange={v => setField('language', v)} />
        <ThemeSelect label={t('settings.appearance.theme')} value={draft.theme} inherited={inherited.theme} onChange={v => setField('theme', v)} />
        <MotionIntensitySelect label={t('settings.appearance.motionIntensity')} value={draft.motion_intensity} inherited={inherited.motion_intensity} onChange={v => setField('motion_intensity', v)} />
        <AgentTraceDisplaySelect value={draft.agent_trace_display} onChange={v => setField('agent_trace_display', v)} />
        <FieldRow label={t('settings.appearance.uiFont')}>
          <FontPicker value={draft.ui_font_family} inherited={inherited.ui_font_family} allowInherit onValueChange={v => setField('ui_font_family', v)} />
        </FieldRow>
        <TextSizeRow label={t('settings.appearance.uiFontSize')} description={t('settings.appearance.uiFontSizeDescription')}>
          <TextSizeControl value={draft.ui_font_size ?? effective.ui_font_size ?? DEFAULT_UI_FONT_SIZE} steps={UI_FONT_SIZE_STEPS} defaultValue={DEFAULT_UI_FONT_SIZE}
            ariaLabel={t('settings.appearance.uiFontSize')} disabled={!layered} onValueChange={v => { applyUIFontSize(v); setField('ui_font_size', v) }} />
        </TextSizeRow>
        <FieldRow label={t('settings.appearance.readingFont')}>
          <FontPicker value={draft.reading_font_family} inherited={inherited.reading_font_family} allowInherit onValueChange={v => setField('reading_font_family', v)} />
        </FieldRow>
        <TextSizeRow label={t('settings.appearance.readingFontSize')} description={t('settings.appearance.readingFontSizeDescription')}>
          <TextSizeControl value={draft.reading_font_size ?? effective.reading_font_size ?? DEFAULT_READING_FONT_SIZE} steps={READING_FONT_SIZE_STEPS} defaultValue={DEFAULT_READING_FONT_SIZE}
            ariaLabel={t('settings.appearance.readingFontSize')} disabled={!layered}
            onValueChange={v => { applyReadingTypographySettings({ readingFont: draft.reading_font_family || effective.reading_font_family, readingFontSize: v }); setField('reading_font_size', v) }} />
        </TextSizeRow>
        <FieldRow label={t('settings.appearance.sourceEditorFont')}>
          <FontPicker value={draft.source_editor_font_family} inherited={inherited.source_editor_font_family} allowInherit fallback="mono" onValueChange={v => setField('source_editor_font_family', v)} />
        </FieldRow>
        <div data-onboarding-anchor="settings-onboarding">
          <SettingsFieldRow title={t('settings.onboarding.title')} description={t('settings.onboarding.description')} controlClassName="shrink-0">
            <Button type="button" size="xs" variant="ghost" className="shrink-0 text-[var(--nova-text-muted)]"
              onClick={() => { onSelectSection('model'); window.dispatchEvent(new CustomEvent(ONBOARDING_OPEN_EVENT)) }}>
              {t('settings.onboarding.reopen')}
            </Button>
          </SettingsFieldRow>
        </div>
        <div data-settings-field="settings.statistics.enabled">
          <SettingsFieldRow title={t('settings.statistics.enabled')} description={t('settings.statistics.description')} htmlFor="statistics-enabled" controlClassName="shrink-0">
            <Switch id="statistics-enabled" checked={draft.statistics_enabled ?? effective.statistics_enabled ?? true} onCheckedChange={enabled => setField('statistics_enabled', enabled)} />
          </SettingsFieldRow>
        </div>
        <AnalyticsSettings />
      </>
    ),
    writing: (
      <>
        <BoolTri label={t('settings.ide.autoSave')} value={draft.auto_save_enabled ?? null} inherited={inherited.auto_save_enabled} onChange={v => setField('auto_save_enabled', v)} />
        <Num label={t('settings.ide.autoSaveInterval')} value={draft.auto_save_interval_ms ?? null} placeholder={placeholderFor('auto_save_interval_ms')} onChange={v => setField('auto_save_interval_ms', v)} />
        <Text label={t('settings.ide.chapterFilenameFormat')} value={draft.chapter_filename_format} placeholder={placeholderFor('chapter_filename_format')} onChange={v => setField('chapter_filename_format', v)} />
        <Text label={t('settings.ide.volumeDirFormat')} value={draft.volume_dir_format} placeholder={placeholderFor('volume_dir_format')} onChange={v => setField('volume_dir_format', v)} />
        <Num label={t('settings.ide.maxOpenTabs')} value={draft.max_open_tabs ?? null} placeholder={placeholderFor('max_open_tabs')} onChange={v => setField('max_open_tabs', v)} />
      </>
    ),
    model: (
      <ModelProfilesEditor fieldRequest={fieldRequest?.id === 'model' ? fieldRequest : undefined}
        endpoints={modelEndpointsForEditor(draft, effective)} effectiveEndpoints={modelEndpointsWithDefault(effective)}
        profiles={modelProfilesForEditor(draft, effective)} effectiveProfiles={modelProfilesWithDefault(effective)}
        defaultProfileID={draft.agent_models?.default?.profile_id ?? ''} effectiveDefaultProfileID={inherited.agent_models?.default?.profile_id || DEFAULT_MODEL_PROFILE_ID}
        onDefaultProfileChange={setDefaultModelProfile} onEndpointsChange={setModelEndpoints} onProfilesChange={setModelProfiles} />
    ),
    image: (
      <ImageAPIProfilesEditor fieldRequest={fieldRequest?.id === 'image' ? fieldRequest : undefined}
        endpoints={imageAPIEndpointsForEditor(draft, effective)} effectiveEndpoints={imageAPIEndpointsWithDefault(effective)}
        profiles={imageAPIProfilesForEditor(draft, effective)} effectiveProfiles={imageAPIProfilesWithDefault(effective)}
        defaultProfileID={draft.default_image_api_profile_id ?? ''} effectiveDefaultProfileID={inherited.default_image_api_profile_id || DEFAULT_IMAGE_API_PROFILE_ID}
        onDefaultProfileChange={v => setField('default_image_api_profile_id', v)} onEndpointsChange={setImageAPIEndpoints} onProfilesChange={setImageAPIProfiles} />
    ),
    decision: <DecisionSettingsEditor fieldRequest={fieldRequest?.id === 'decision' ? fieldRequest : undefined} value={draft.decision ?? effective.decision ?? EMPTY_DECISION_SETTINGS} onChange={v => setField('decision', v)} />,
    speech: <SettingsPageVisibility.Consumer>{visible => <SpeechSettingsEditor value={draft.speech ?? effective.speech ?? EMPTY_SPEECH_SETTINGS} onChange={v => setField('speech', v)} visible={visible} />}</SettingsPageVisibility.Consumer>,
    approvals: (
      <>
        <AgentApprovalModeSelect value={approval.mode} disabled={!approval.initialized || approval.saving}
          onChange={value => { void approval.setMode(value).then(saved => { if (!saved) toast.error(t('agentApproval.input.changeFailed')) }) }} />
        <ApprovalRulesEditor rules={draft.agent_approval_rules} revokingRuleID={revokingApprovalRuleID} onRevoke={id => void revokeApprovalRule(id)} />
      </>
    ),
    terminal: (
      <>
        <BoolTri label={t('settings.terminal.enabled')} value={draft.terminal_enabled ?? null} inherited={inherited.terminal_enabled} onChange={v => setField('terminal_enabled', v)} />
        <TerminalShellField value={draft.terminal_shell} inherited={inherited.terminal_shell} windows={layered?.runtime?.goos === 'windows'} onChange={v => setField('terminal_shell', v)} />
        <TerminalCommandsEditor commands={terminalCommandsForEditor(draft, effective)} onChange={commands => setField('terminal_commands', commands)} />
        <Num label={t('settings.terminal.maxSessions')} value={draft.terminal_max_sessions ?? null} placeholder={placeholderFor('terminal_max_sessions')} min={1} max={64} onChange={v => setField('terminal_max_sessions', v)} />
        <Num label={t('settings.terminal.scrollbackKB')} value={draft.terminal_scrollback_kb ?? null} placeholder={placeholderFor('terminal_scrollback_kb')} min={1} max={4096} onChange={v => setField('terminal_scrollback_kb', v)} />
        <HintBox>{t('settings.terminal.hint')}</HintBox>
        {layered?.runtime?.goos !== 'windows' ? (
          <>
            <ShellEnvironmentSelect value={draft.shell_environment_mode} inherited={inherited.shell_environment_mode} onChange={v => setField('shell_environment_mode', v)} />
            <Text label={t('settings.agent.shellEnvironmentShell')} value={draft.shell_environment_shell} placeholder={placeholderFor('shell_environment_shell')} onChange={v => setField('shell_environment_shell', v)} />
            <Text label={t('settings.agent.bashPath')} value={draft.agent_bash_path} placeholder={placeholderFor('agent_bash_path')} onChange={v => setField('agent_bash_path', v)} />
            <HintBox>{t('settings.agent.shellEnvironmentHint')}</HintBox>
          </>
        ) : null}
      </>
    ),
    'web-access': <WebAccessSettingsEditor value={draft.web_access} inherited={inherited.web_access} fieldRequest={fieldRequest?.id === 'web-access' ? fieldRequest : undefined} onChange={v => setField('web_access', v)} />,
    market: <MarketSettings value={draft.market} defaultURL={layered?.default.market?.registry_url || ''} inheritedURL={inherited.market?.registry_url || ''} onChange={v => setField('market', v)} />,
    paths: (
      <>
        <Text label={t('settings.paths.skillsDir')} value={draft.skills_dir} placeholder={placeholderFor('skills_dir')} onChange={v => setField('skills_dir', v)} />
        <DataDirectorySetting value={layered?.paths?.denova_dir || layered?.paths?.nova_dir} onBeforeChange={onSave} />
        <ReadOnly label={t('settings.paths.userConfig')} value={layered?.paths?.user_config} />
      </>
    ),
    versions: (
      <>
        <BoolTri label={t('settings.versions.timedAuto')} value={draft.version_timed_enabled ?? null} inherited={inherited.version_timed_enabled} onChange={v => setField('version_timed_enabled', v)} />
        <Num label={t('settings.versions.timedInterval')} value={draft.version_timed_interval_minutes ?? null} placeholder={placeholderFor('version_timed_interval_minutes')} min={1} onChange={v => setField('version_timed_interval_minutes', v)} />
      </>
    ),
    access: <SettingsPageVisibility.Consumer>{visible => visible && <LANAccessSettings draft={draft} inherited={inherited} onChange={patch => setDraft(c => ({ ...c, ...patch }))} />}</SettingsPageVisibility.Consumer>,
    updates: (
      <>
        {!desktopBridge() && <>
          <BoolTri label={t('settings.updates.autoCheck')} value={draft.update_check_enabled ?? null} inherited={inherited.update_check_enabled} onChange={v => setField('update_check_enabled', v)} />
          <BoolTri label={t('settings.updates.autoDownload')} value={draft.update_download_enabled ?? null} inherited={inherited.update_download_enabled} onChange={v => setField('update_download_enabled', v)} />
          <p className="text-xs text-[var(--nova-text-muted)]">{t('settings.updates.autoHint')}</p>
        </>}
        <UpdateSettings />
      </>
    ),
    advanced: (
      <>
        <SettingsBlock title={t('settings.advanced.execution')}>
          {EXECUTION_NUM_FIELDS.map(field => (
            <Num key={field.key} label={t(field.labelKey)} value={(draft[field.key] as number | null | undefined) ?? null}
              placeholder={placeholderFor(field.key)} min={field.min} max={field.max} onChange={v => setField(field.key, v as never)} />
          ))}
          <HintBox>{t('settings.agent.scriptIsolationHint')}</HintBox>
          <BoolTri label={t('settings.agent.planModeDefault')} value={draft.plan_mode_default ?? null} inherited={inherited.plan_mode_default} onChange={v => setField('plan_mode_default', v)} />
        </SettingsBlock>
        <SettingsBlock title={t('settings.section.labs')}>
          <div className="mb-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-[11px] leading-4 text-[var(--nova-text-muted)]">
            {t('settings.labs.developerModeHint')}
          </div>
          <BoolTri label={t('settings.labs.developerMode')} value={draft.labs?.developer_mode ?? null} inherited={inherited.labs?.developer_mode} onChange={v => setLabField('developer_mode', v)} />
        </SettingsBlock>
        {showDebugSettings && (
          <SettingsBlock title={t('settings.section.debug')}>
            <BoolTri label={t('settings.debug.llmInputLog')} value={draft.llm_input_log_enabled ?? null} inherited={inherited.llm_input_log_enabled} onChange={v => setField('llm_input_log_enabled', v)} />
            <TraceCaptureSelect label={t('settings.debug.traceCaptureLevel')} value={draft.trace_capture_level} inherited={inherited.trace_capture_level} onChange={v => setField('trace_capture_level', v)} />
            <TraceExporterSelect label={t('settings.debug.traceExporter')} value={draft.trace_exporter} inherited={inherited.trace_exporter} onChange={v => setField('trace_exporter', v)} />
            <Num label={t('settings.debug.traceRetentionRuns')} value={draft.trace_retention_runs ?? null} placeholder={placeholderFor('trace_retention_runs')} min={0} onChange={v => setField('trace_retention_runs', v)} />
            <HintBox>{t('settings.debug.llmInputLogHelp')}</HintBox>
            <HintBox>{t('settings.debug.traceHelp')}</HintBox>
          </SettingsBlock>
        )}
      </>
    ),
  }

  return (
    <div className="mx-auto flex w-full min-w-0 max-w-3xl flex-col gap-8">
      {/* Keep the final anchor able to align with the top of the viewport. */}
      {SETTINGS_SECTIONS.map(section => (
        <section key={section.id} data-settings-section={section.id} data-onboarding-anchor={section.id === 'model' ? 'settings-model' : undefined} className="flex min-w-0 flex-col gap-3 last:min-h-[calc(100cqh-2.5rem)]">
          <h2 className="text-lg font-semibold">{t(section.titleKey)}</h2>
          <div className="nova-settings-section-card flex flex-col gap-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-3 sm:p-4">
            {sections[section.id]}
          </div>
        </section>
      ))}
    </div>
  )
})

function HintBox({ children }: { children: ReactNode }) {
  return <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-xs leading-5 text-[var(--nova-text-faint)]">{children}</div>
}

function SettingsBlock({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-2 border-b border-[var(--nova-border)] pb-4 last:border-b-0 last:pb-0">
      <h3 className="px-2 text-sm font-medium">{title}</h3>
      {children}
    </div>
  )
}
