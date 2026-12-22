import { memo, useCallback, useEffect, useId, useMemo, useState, type Dispatch, type ReactNode, type SetStateAction } from 'react'
import { ChevronDown, ChevronUp, Loader2, Plus, TerminalSquare, Trash2, Volume2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { SettingsFieldRow } from '@/components/forms/settings-field-row'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import { Switch } from '@/components/ui/switch'
import { useAgentApprovalMode } from '@/features/agent-approval/AgentApprovalProvider'
import { AGENT_APPROVAL_MODES } from '@/features/agent-approval/modes'
import { AnalyticsSettings } from '@/features/analytics/AnalyticsPreferences'
import { ONBOARDING_OPEN_EVENT } from '@/features/onboarding/events'
import { SpeechPlayback } from '@/features/speech/SpeechPlayback'
import { speechConfigError, speechPlayer } from '@/features/speech/player'
import { LOCALE_OPTIONS } from '@/i18n'
import { withErrorLogID } from '@/lib/api-client'
import { desktopBridge } from '@/lib/desktop'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'
import { randomUUID } from '@/lib/uuid'
import { FontPicker } from './FontPicker'
import { speechModelDiscoveryFilter } from './bailian-model-discovery'
import { ProviderModelDiscoveryInput } from './ProviderModelDiscoveryInput'
import { DecisionSettingsEditor, EMPTY_DECISION_SETTINGS, ImageAPIProfilesEditor, ModelProfilesEditor } from './ProfileEditors'
import { LANAccessSettings, WebAccessSettingsEditor } from './SettingsNetworkEditors'
import { TextSizeControl } from './TextSizeControl'
import { UpdateSettings } from './UpdateSettings'
import { revokeAgentApprovalRule } from './api'
import { DEFAULT_READING_FONT_SIZE, DEFAULT_UI_FONT_SIZE, READING_FONT_SIZE_STEPS, UI_FONT_SIZE_STEPS } from './font-size-steps'
import { applyReadingTypographySettings, applyUIFontSize } from './font-variables'
import { ApiKeyInput, FieldRow, InheritedSelect, Num, ProfileField, ROW_CLS, SelectBox, SettingsPageVisibility, Text, type KeyedOption } from './settings-primitives'
import { SETTINGS_SECTIONS, type SettingsFieldRequest, type SettingsSectionId } from './settings-sections'
import type { AgentApprovalMode, AgentTraceDisplay, LabSettings, LayeredSettings, Settings, ShellEnvironmentMode, SpeechProvider, SpeechSettings, TerminalCommandSettings } from './types'

const EMPTY_SPEECH: SpeechSettings = { provider: '', endpoint: '', api_key: '', model: '', voice: '' }, PRESET_TERMINAL_IDS = new Set(['codex', 'claude'])
const BOOL_OPTS: readonly KeyedOption[] = [{ value: 'true', labelKey: 'settings.bool.true' }, { value: 'false', labelKey: 'settings.bool.false' }]
const GENERAL_SELECTS: ReadonlyArray<{ key: 'language' | 'theme' | 'motion_intensity'; labelKey: string; descKey?: string; options: readonly KeyedOption[]; fallbackValue: string; fallbackKey: string }> = [
  { key: 'language', labelKey: 'settings.appearance.language', options: LOCALE_OPTIONS, fallbackValue: 'auto', fallbackKey: 'locale.auto' },
  { key: 'theme', labelKey: 'settings.appearance.theme', options: [{ value: 'dark', labelKey: 'settings.theme.dark' }, { value: 'light', labelKey: 'settings.theme.light' }, { value: 'system', labelKey: 'settings.theme.system' }], fallbackValue: 'dark', fallbackKey: 'settings.theme.dark' },
  { key: 'motion_intensity', labelKey: 'settings.appearance.motionIntensity', descKey: 'settings.appearance.motionIntensityDescription', options: [{ value: 'system', labelKey: 'settings.motion.system' }, { value: 'full', labelKey: 'settings.motion.full' }, { value: 'reduced', labelKey: 'settings.motion.reduced' }, { value: 'off', labelKey: 'settings.motion.off' }], fallbackValue: 'system', fallbackKey: 'settings.motion.system' },
]
const SHELL_ENV_OPTS: readonly KeyedOption[] = [{ value: 'auto', labelKey: 'settings.agent.shellEnvironment.auto' }, { value: 'process', labelKey: 'settings.agent.shellEnvironment.process' }]
const TRACE_CAPTURE_OPTS: readonly KeyedOption[] = [{ value: 'summary', labelKey: 'settings.debug.traceCaptureSummary' }, { value: 'debug', labelKey: 'settings.debug.traceCaptureDebug' }, { value: 'off', labelKey: 'settings.debug.traceCaptureOff' }]
const TRACE_EXPORTER_OPTS: readonly KeyedOption[] = [{ value: 'local', labelKey: 'settings.debug.traceExporterLocal' }]
const EXECUTION_NUMS: ReadonlyArray<[keyof Settings, string, number?, number?]> = [
  ['max_iteration', 'settings.agent.maxIteration'], ['model_max_retries', 'settings.agent.modelMaxRetries'], ['agent_idle_timeout_seconds', 'settings.agent.idleTimeoutSeconds', 0],
  ['agent_tool_result_limit_kb', 'settings.agent.toolResultLimitKB', 1], ['agent_tool_parallelism', 'settings.agent.toolParallelism', 1, 64], ['agent_subagent_parallelism', 'settings.agent.subAgentParallelism', 1, 32], ['agent_script_timeout_seconds', 'settings.agent.scriptTimeoutSeconds', 0],
]
const HintBox = ({ children, className }: { children: ReactNode; className?: string }) =>
  <div className={cn('rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-xs leading-5 text-[var(--nova-text-faint)]', className)}>{children}</div>
const SettingsBlock = ({ title, children }: { title: string; children: ReactNode }) =>
  <div className="flex flex-col gap-2 border-b border-[var(--nova-border)] pb-4 last:border-b-0 last:pb-0"><h3 className="px-2 text-sm font-medium">{title}</h3>{children}</div>

/** Keep the form independent of route visibility, navigation, and autosave status. */
export const SettingsSections = memo(function SettingsSections({ layered, draft, setDraft, fieldRequest, onSelectSection, onSave }: {
  layered: LayeredSettings; draft: Settings; setDraft: Dispatch<SetStateAction<Settings>>; fieldRequest?: SettingsFieldRequest; onSelectSection: (id: SettingsSectionId) => void; onSave: () => Promise<unknown>
}) {
  const { t, i18n } = useTranslation(), id = useId(), approval = useAgentApprovalMode(), desktop = desktopBridge()
  const [revokingID, setRevokingID] = useState(''), [changingDir, setChangingDir] = useState(false)
  const effective = layered?.effective ?? {}, inherited = layered?.inherited?.user ?? {}, rules = draft.agent_approval_rules ?? []
  const revokeRule = useCallback(async (ruleId: string) => {
    if (revokingID) return; setRevokingID(ruleId)
    try { await revokeAgentApprovalRule(ruleId); toast.success(t('agentApproval.rules.revokeSucceeded')) }
    catch (cause) { console.error(`[settings] failed to revoke agent approval rule id=${ruleId}`, cause); toast.error(withErrorLogID(t('agentApproval.rules.revokeFailed'), cause)) }
    finally { setRevokingID('') }
  }, [revokingID, t])
  const changeDir = async () => {
    if (!desktop || changingDir) return; setChangingDir(true)
    try { await onSave(); await desktop.changeDataDirectory() }
    catch (error) { console.error('[settings] Failed to change the desktop data directory', error); toast.error(t('settings.paths.changeFailed')) }
    finally { setChangingDir(false) }
  }
  const dateTimeFormat = useMemo(
    () => new Intl.DateTimeFormat(i18n.resolvedLanguage || undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }),
    [i18n.resolvedLanguage],
  )
  const fmtDate = (v: string) => { const d = new Date(v); return Number.isNaN(d.getTime()) ? v : dateTimeFormat.format(d) }

  const setField = <K extends keyof Settings>(k: K, v: Settings[K]) => setDraft(d => ({ ...d, [k]: v }))
  const setLabField = <K extends keyof LabSettings>(k: K, v: LabSettings[K]) => setDraft(d => ({ ...d, labs: { ...d.labs, [k]: v } }))
  const ph = (k: keyof Settings) => { const v = inherited[k]; return v === undefined || v === null || v === '' ? t('common.notSet') : t('common.defaultValue', { value: String(v) }) }
  const numF = (k: keyof Settings, lk: string, min?: number, max?: number) => <Num key={k} label={t(lk)} value={(draft[k] as number | null | undefined) ?? null} placeholder={ph(k)} min={min} max={max} onChange={v => setField(k, v as never)} />
  const textF = (k: keyof Settings, lk: string) => <Text key={k} label={t(lk)} value={draft[k] as string | undefined} placeholder={ph(k)} onChange={v => setField(k, v as never)} />
  const boolRow = (label: string, value: boolean | null, inh: boolean | null | undefined, onChange: (v: boolean | null) => void, key?: string) =>
    <InheritedSelect key={key} label={label} ariaLabel={label} value={value === null ? '' : String(value)} inheritedLabel={inh == null ? t('common.notSet') : t(inh ? 'settings.bool.true' : 'settings.bool.false')} options={BOOL_OPTS} onChange={v => onChange(v === '' ? null : v === 'true')} />
  const boolF = (k: keyof Settings, lk: string) => boolRow(t(lk), (draft[k] as boolean | null | undefined) ?? null, inherited[k] as boolean | null | undefined, v => setField(k, v as never), k)
  const optRow = (k: keyof Settings, lk: string, opts: readonly KeyedOption[], fallbackValue: string, fallbackKey: string, descKey?: string, strict?: boolean) => {
    const val = draft[k] as string | undefined, inh = inherited[k] as string | undefined
    const resolved = strict ? (opts.some(o => o.value === inh) ? inh || fallbackValue : fallbackValue) : (inh || fallbackValue)
    return <InheritedSelect key={k} label={t(lk)} description={descKey ? t(descKey) : undefined} value={strict && !opts.some(o => o.value === val) ? '' : (val || '')} inheritedLabel={t(opts.find(o => o.value === resolved)?.labelKey || fallbackKey)} options={opts} onChange={v => setField(k, v as never)} />
  }
  const fontRow = (k: 'ui_font_family' | 'reading_font_family' | 'source_editor_font_family', lk: string, fallback?: string) =>
    <FieldRow label={t(lk)}><FontPicker value={draft[k]} inherited={inherited[k]} allowInherit fallback={fallback} onValueChange={v => setField(k, v)} /></FieldRow>
  const sizeRow = (k: 'ui_font_size' | 'reading_font_size', lk: string, steps: readonly number[], def: number, apply: (v: number) => void) => (
    <SettingsFieldRow title={t(lk)} description={t(`${lk}Description`)} className="nova-settings-row rounded-md border-0 bg-transparent px-2 py-2" contentClassName="sm:w-44 sm:flex-none" controlClassName="flex-1 sm:max-w-md">
      <TextSizeControl value={draft[k] ?? effective[k] ?? def} steps={steps} defaultValue={def} ariaLabel={t(lk)} disabled={!layered} onValueChange={v => { apply(v); setField(k, v) }} />
    </SettingsFieldRow>
  )
  const readOnlyRow = (label: string, value?: string, description?: string, action?: ReactNode) => (
    <SettingsFieldRow title={label} description={description} className={ROW_CLS} contentClassName="sm:w-44 sm:flex-none" controlClassName="flex-1 gap-2">
      <code title={value} className="min-h-7 min-w-0 flex-1 truncate rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-1.5 text-[var(--nova-text-muted)]">{value || t('common.notSet')}</code>{action}
    </SettingsFieldRow>
  )
  const reqFor = (sectionId: SettingsSectionId) => fieldRequest?.id === sectionId ? fieldRequest : undefined
  const market = draft.market, defaultMarketURL = layered?.default.market?.registry_url || '', inheritedMarketURL = inherited.market?.registry_url || ''

  const sections: Record<SettingsSectionId, ReactNode> = {
    general: (
      <>
        {GENERAL_SELECTS.map(s => optRow(s.key, s.labelKey, s.options, s.fallbackValue, s.fallbackKey, s.descKey))}
        <FieldRow label={t('settings.appearance.agentTraceDisplay')} description={t('settings.appearance.agentTraceDisplayDescription')}>
          <SelectBox value={draft.agent_trace_display || 'compact'} ariaLabel={t('settings.appearance.agentTraceDisplay')} options={[{ value: 'compact', label: t('settings.agentTrace.compact') }, { value: 'live', label: t('settings.agentTrace.live') }]} onValueChange={v => setField('agent_trace_display', v as AgentTraceDisplay)} />
        </FieldRow>
        {fontRow('ui_font_family', 'settings.appearance.uiFont')}
        {sizeRow('ui_font_size', 'settings.appearance.uiFontSize', UI_FONT_SIZE_STEPS, DEFAULT_UI_FONT_SIZE, applyUIFontSize)}
        {fontRow('reading_font_family', 'settings.appearance.readingFont')}
        {sizeRow('reading_font_size', 'settings.appearance.readingFontSize', READING_FONT_SIZE_STEPS, DEFAULT_READING_FONT_SIZE, v => applyReadingTypographySettings({ readingFont: draft.reading_font_family || effective.reading_font_family, readingFontSize: v }))}
        {fontRow('source_editor_font_family', 'settings.appearance.sourceEditorFont', 'mono')}
        <div data-onboarding-anchor="settings-onboarding"><SettingsFieldRow title={t('settings.onboarding.title')} description={t('settings.onboarding.description')} controlClassName="shrink-0"><Button type="button" size="xs" variant="ghost" className="shrink-0 text-[var(--nova-text-muted)]" onClick={() => { onSelectSection('model'); window.dispatchEvent(new CustomEvent(ONBOARDING_OPEN_EVENT)) }}>{t('settings.onboarding.reopen')}</Button></SettingsFieldRow></div>
        <div data-settings-field="settings.statistics.enabled"><SettingsFieldRow title={t('settings.statistics.enabled')} description={t('settings.statistics.description')} htmlFor="statistics-enabled" controlClassName="shrink-0"><Switch id="statistics-enabled" checked={draft.statistics_enabled ?? effective.statistics_enabled ?? true} onCheckedChange={v => setField('statistics_enabled', v)} /></SettingsFieldRow></div>
        <AnalyticsSettings />
      </>
    ),
    writing: <>{boolF('auto_save_enabled', 'settings.ide.autoSave')}{numF('auto_save_interval_ms', 'settings.ide.autoSaveInterval')}{textF('chapter_filename_format', 'settings.ide.chapterFilenameFormat')}{textF('volume_dir_format', 'settings.ide.volumeDirFormat')}{numF('max_open_tabs', 'settings.ide.maxOpenTabs')}</>,
    model: <ModelProfilesEditor draft={draft} effective={effective} inherited={inherited} fieldRequest={reqFor('model')} setDraft={setDraft} />,
    image: <ImageAPIProfilesEditor draft={draft} effective={effective} inherited={inherited} fieldRequest={reqFor('image')} setDraft={setDraft} />,
    decision: <DecisionSettingsEditor fieldRequest={reqFor('decision')} value={draft.decision ?? effective.decision ?? EMPTY_DECISION_SETTINGS} onChange={v => setField('decision', v)} />,
    speech: <SettingsPageVisibility.Consumer>{visible => <SpeechSettingsEditor value={draft.speech ?? effective.speech ?? EMPTY_SPEECH} onChange={v => setField('speech', v)} visible={visible} />}</SettingsPageVisibility.Consumer>,
    approvals: (
      <>
        <FieldRow label={t('settings.agent.approvalMode')}>
          <div className="grid gap-1.5">
            <SelectBox value={approval.mode} disabled={!approval.initialized || approval.saving} options={AGENT_APPROVAL_MODES.map(m => ({ value: m, label: t(`agentApproval.mode.${m}.label`) }))} onValueChange={v => { void approval.setMode(v as AgentApprovalMode).then(ok => { if (!ok) toast.error(t('agentApproval.input.changeFailed')) }) }} />
            <span className="text-[11px] leading-4 text-[var(--nova-text-faint)]">{t(`agentApproval.mode.${approval.mode}.description`)}</span>
          </div>
        </FieldRow>
        <SettingsFieldRow title={t('agentApproval.rules.title')} description={t('agentApproval.rules.description')} controlClassName="sm:max-w-xl sm:flex-1">
          <div className="grid w-full gap-2">
            {rules.length === 0 ? <div className="rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-3 text-xs text-[var(--nova-text-faint)]">{t('agentApproval.rules.empty')}</div> : rules.map(r => (
              <div key={r.id} className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2.5">
                <div className="grid min-w-0 gap-1">
                  <code className="min-w-0 overflow-hidden text-ellipsis whitespace-nowrap font-mono text-xs text-[var(--nova-text)]">{r.display_pattern || r.approved_input}</code>
                  <div className="flex min-w-0 flex-wrap gap-x-3 gap-y-0.5 text-[10px] leading-4 text-[var(--nova-text-faint)]"><span className="min-w-0 truncate">{t('agentApproval.rules.workspace')}: {r.workspace || r.project_id}</span><span>{r.tool_name}</span><span>{t('agentApproval.rules.created')}: {fmtDate(r.created_at)}</span></div>
                </div>
                <Button type="button" size="icon-sm" variant="ghost" className="text-[var(--nova-text-muted)] hover:text-[var(--nova-danger)]" aria-label={t('agentApproval.rules.remove')} disabled={Boolean(revokingID)} onClick={() => void revokeRule(r.id)}>{revokingID === r.id ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}</Button>
              </div>
            ))}
          </div>
        </SettingsFieldRow>
      </>
    ),
    terminal: (
      <>
        {boolF('terminal_enabled', 'settings.terminal.enabled')}
        <TerminalShellField value={draft.terminal_shell} inherited={inherited.terminal_shell} windows={layered?.runtime?.goos === 'windows'} onChange={v => setField('terminal_shell', v)} />
        <TerminalCommandsEditor commands={draft.terminal_commands ?? effective.terminal_commands ?? []} onChange={v => setField('terminal_commands', v)} />
        {numF('terminal_max_sessions', 'settings.terminal.maxSessions', 1, 64)}{numF('terminal_scrollback_kb', 'settings.terminal.scrollbackKB', 1, 4096)}
        <HintBox>{t('settings.terminal.hint')}</HintBox>
        {layered?.runtime?.goos !== 'windows' && (
          <>
            <InheritedSelect label={t('settings.agent.shellEnvironmentMode')} value={draft.shell_environment_mode || ''} inheritedLabel={t(`settings.agent.shellEnvironment.${inherited.shell_environment_mode || 'auto'}`)} options={SHELL_ENV_OPTS} onChange={v => setField('shell_environment_mode', v ? v as ShellEnvironmentMode : undefined)} />
            {textF('shell_environment_shell', 'settings.agent.shellEnvironmentShell')}{textF('agent_bash_path', 'settings.agent.bashPath')}<HintBox>{t('settings.agent.shellEnvironmentHint')}</HintBox>
          </>
        )}
      </>
    ),
    'web-access': <WebAccessSettingsEditor value={draft.web_access} inherited={inherited.web_access} fieldRequest={reqFor('web-access')} onChange={v => setField('web_access', v)} />,
    market: (
      <>
        <SettingsFieldRow title={t('settings.market.registryURL')} description={t('settings.market.hint')} htmlFor={`${id}-reg`} controlClassName="flex-1">
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            <Input id={`${id}-reg`} type="url" value={market?.registry_url || ''} placeholder={inheritedMarketURL} onChange={e => setField('market', { ...market, registry_url: e.target.value })} />
            <Button className="self-start" size="sm" variant="outline" disabled={(market?.registry_url || inheritedMarketURL) === defaultMarketURL} onClick={() => setField('market', { ...market, registry_url: defaultMarketURL })}>{t('settings.market.restoreDefault')}</Button>
          </div>
        </SettingsFieldRow>
        <SettingsFieldRow title={t('settings.market.githubToken')} description={t('settings.market.githubTokenHint')} htmlFor={`${id}-tok`} controlClassName="flex-1">
          <Input id={`${id}-tok`} type="password" autoComplete="off" value={market?.github_token || ''} placeholder={t('settings.market.githubTokenPlaceholder')} onChange={e => setField('market', { ...market, github_token: e.target.value })} />
        </SettingsFieldRow>
      </>
    ),
    paths: (
      <>
        {textF('skills_dir', 'settings.paths.skillsDir')}
        {readOnlyRow(t('settings.paths.novaDir'), layered?.paths?.denova_dir || layered?.paths?.nova_dir, desktop ? t('settings.paths.changeHint') : undefined, desktop ? <Button type="button" variant="outline" size="sm" disabled={changingDir} aria-busy={changingDir} onClick={() => void changeDir()}>{t('settings.paths.change')}</Button> : undefined)}
        {readOnlyRow(t('settings.paths.userConfig'), layered?.paths?.user_config)}
      </>
    ),
    versions: <>{boolF('version_timed_enabled', 'settings.versions.timedAuto')}{numF('version_timed_interval_minutes', 'settings.versions.timedInterval', 1)}</>,
    access: <SettingsPageVisibility.Consumer>{visible => visible && <LANAccessSettings draft={draft} inherited={inherited} onChange={patch => setDraft(c => ({ ...c, ...patch }))} />}</SettingsPageVisibility.Consumer>,
    updates: <>{!desktop && <>{boolF('update_check_enabled', 'settings.updates.autoCheck')}{boolF('update_download_enabled', 'settings.updates.autoDownload')}<p className="text-xs text-[var(--nova-text-muted)]">{t('settings.updates.autoHint')}</p></>}<UpdateSettings /></>,
    advanced: (
      <>
        <SettingsBlock title={t('settings.advanced.execution')}>{EXECUTION_NUMS.map(([k, lk, min, max]) => numF(k, lk, min, max))}<HintBox>{t('settings.agent.scriptIsolationHint')}</HintBox>{boolF('plan_mode_default', 'settings.agent.planModeDefault')}</SettingsBlock>
        <SettingsBlock title={t('settings.section.labs')}><HintBox className="mb-3 text-[11px] leading-4 text-[var(--nova-text-muted)]">{t('settings.labs.developerModeHint')}</HintBox>{boolRow(t('settings.labs.developerMode'), draft.labs?.developer_mode ?? null, inherited.labs?.developer_mode, v => setLabField('developer_mode', v))}</SettingsBlock>
        {layered?.runtime?.dev_mode === true && (
          <SettingsBlock title={t('settings.section.debug')}>
            {boolF('llm_input_log_enabled', 'settings.debug.llmInputLog')}
            {optRow('trace_capture_level', 'settings.debug.traceCaptureLevel', TRACE_CAPTURE_OPTS, 'summary', 'settings.debug.traceCaptureSummary')}
            {optRow('trace_exporter', 'settings.debug.traceExporter', TRACE_EXPORTER_OPTS, 'local', 'settings.debug.traceExporterLocal', undefined, true)}
            {numF('trace_retention_runs', 'settings.debug.traceRetentionRuns', 0)}<HintBox>{t('settings.debug.llmInputLogHelp')}</HintBox><HintBox>{t('settings.debug.traceHelp')}</HintBox>
          </SettingsBlock>
        )}
      </>
    ),
  }

  return (
    <div className="mx-auto flex w-full min-w-0 max-w-3xl flex-col gap-8">
      {/* Keep the final anchor able to align with the top of the viewport. */}
      {SETTINGS_SECTIONS.map(s => (
        <section key={s.id} data-settings-section={s.id} data-onboarding-anchor={s.id === 'model' ? 'settings-model' : undefined} className="flex min-w-0 flex-col gap-3 last:min-h-[calc(100cqh-2.5rem)]">
          <h2 className="text-lg font-semibold">{t(s.titleKey)}</h2>
          <div className="nova-settings-section-card flex flex-col gap-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-3 sm:p-4">{sections[s.id]}</div>
        </section>
      ))}
    </div>
  )
})

const BAILIAN_BASE_URL_PLACEHOLDER = 'https://token-plan.cn-beijing.maas.aliyuncs.com'
type NumericSpeechField = 'sample_rate' | 'rate' | 'volume' | 'pitch'

function SpeechSettingsEditor({ value, onChange, visible }: { value: SpeechSettings; onChange: (settings: SpeechSettings) => void; visible: boolean }) {
  const { t } = useTranslation(), id = useId()
  useEffect(() => { if (!visible) speechPlayer.stopOwner('preview'); return () => speechPlayer.stopOwner('preview') }, [visible])
  const provider: SpeechProvider = value.provider === 'bailian' ? 'bailian' : 'openai'
  const changeText = (key: 'endpoint' | 'base_url' | 'api_key' | 'model' | 'voice' | 'format' | 'instruction', text: string) => {
    speechPlayer.stopOwner('preview')
    onChange({ ...value, [key]: text })
  }
  const changeProvider = (next: SpeechProvider) => {
    speechPlayer.stopOwner('preview')
    onChange({ ...value, provider: next })
  }
  const changeNumber = (key: NumericSpeechField, raw: string) => {
    speechPlayer.stopOwner('preview')
    const parsed = raw.trim() === '' ? undefined : Number(raw)
    onChange({ ...value, [key]: parsed !== undefined && Number.isFinite(parsed) ? parsed : undefined })
  }
  const configError = speechConfigError(value)
  const address = provider === 'bailian' ? value.base_url ?? '' : value.endpoint ?? ''
  return (
    <FieldGroup className="gap-4">
      <p className="text-sm text-muted-foreground">{t('speech.description')}</p>
      <Field><FieldLabel htmlFor={`${id}-provider`}>{t('speech.provider')}</FieldLabel>
        <Select value={provider} onValueChange={next => changeProvider(next as SpeechProvider)}>
          <SelectTrigger id={`${id}-provider`} className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent className="nova-panel border text-[var(--nova-text)]">
            <SelectGroup>
              <SelectItem value="openai">{t('speech.providerOpenAI')}</SelectItem>
              <SelectItem value="bailian">{t('speech.providerBailian')}</SelectItem>
            </SelectGroup>
          </SelectContent>
        </Select>
      </Field>
      {provider === 'bailian' ? (
        <Field><FieldLabel htmlFor={`${id}-base-url`}>{t('speech.baseUrl')}</FieldLabel><Input id={`${id}-base-url`} value={value.base_url ?? ''} placeholder={BAILIAN_BASE_URL_PLACEHOLDER} onChange={e => changeText('base_url', e.target.value)} /><FieldDescription>{t('speech.baseUrlHelp')}</FieldDescription></Field>
      ) : (
        <Field><FieldLabel htmlFor={`${id}-endpoint`}>{t('speech.endpoint')}</FieldLabel><Input id={`${id}-endpoint`} value={value.endpoint ?? ''} placeholder="https://api.openai.com/v1/audio/speech" onChange={e => changeText('endpoint', e.target.value)} /><FieldDescription>{t('speech.endpointHelp')}</FieldDescription></Field>
      )}
      <Field><FieldLabel>{t('speech.apiKey')}</FieldLabel><ApiKeyInput label={t('speech.apiKey')} value={value.api_key ?? ''} placeholder={t(provider === 'bailian' ? 'speech.keyRequired' : 'speech.keyOptional')} onChange={text => changeText('api_key', text)} /></Field>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field>
          <FieldLabel htmlFor={`${id}-model`}>{t('speech.model')}</FieldLabel>
          <ProviderModelDiscoveryInput
            id={`${id}-model`}
            value={value.model}
            placeholder={provider === 'bailian' ? 'qwen-audio-3.0-tts-plus' : 'tts-1'}
            onChange={model => changeText('model', model)}
            enabled={provider === 'bailian'}
            baseURL={value.base_url?.trim() || ''}
            apiKey={value.api_key}
            filter={speechModelDiscoveryFilter}
          />
        </Field>
        <Field><FieldLabel htmlFor={`${id}-voice`}>{t('speech.voice')}</FieldLabel><Input id={`${id}-voice`} value={value.voice} placeholder={provider === 'bailian' ? 'longanhuan_v3.6' : 'alloy'} onChange={e => changeText('voice', e.target.value)} /></Field>
      </div>
      <FieldDescription>{t('speech.voiceHelp')}</FieldDescription>
      {provider === 'bailian' ? (
        <>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field><FieldLabel htmlFor={`${id}-format`}>{t('speech.format')}</FieldLabel><Input id={`${id}-format`} value={value.format ?? ''} placeholder="mp3" onChange={e => changeText('format', e.target.value)} /><FieldDescription>{t('speech.formatHelp')}</FieldDescription></Field>
            <Field><FieldLabel htmlFor={`${id}-sample-rate`}>{t('speech.sampleRate')}</FieldLabel><Input id={`${id}-sample-rate`} type="number" min={8000} max={48000} step={1} value={value.sample_rate ?? ''} placeholder="22050" onChange={e => changeNumber('sample_rate', e.target.value)} /></Field>
          </div>
          <div className="grid gap-4 sm:grid-cols-3">
            <Field><FieldLabel htmlFor={`${id}-synthesis-rate`}>{t('speech.synthesisRate')}</FieldLabel><Input id={`${id}-synthesis-rate`} type="number" min={0.5} max={2} step={0.1} value={value.rate ?? ''} placeholder="1.0" onChange={e => changeNumber('rate', e.target.value)} /></Field>
            <Field><FieldLabel htmlFor={`${id}-synthesis-volume`}>{t('speech.synthesisVolume')}</FieldLabel><Input id={`${id}-synthesis-volume`} type="number" min={0} max={100} step={1} value={value.volume ?? ''} placeholder="50" onChange={e => changeNumber('volume', e.target.value)} /></Field>
            <Field><FieldLabel htmlFor={`${id}-pitch`}>{t('speech.pitch')}</FieldLabel><Input id={`${id}-pitch`} type="number" min={0.5} max={2} step={0.1} value={value.pitch ?? ''} placeholder="1.0" onChange={e => changeNumber('pitch', e.target.value)} /></Field>
          </div>
          <Field><FieldLabel htmlFor={`${id}-instruction`}>{t('speech.instruction')}</FieldLabel><Input id={`${id}-instruction`} value={value.instruction ?? ''} onChange={e => changeText('instruction', e.target.value)} /><FieldDescription>{t('speech.instructionHelp')}</FieldDescription></Field>
        </>
      ) : null}
      <div><Button variant="outline" disabled={Boolean(configError)} onClick={() => speechPlayer.read({ owner: 'preview', turnId: 'preview', text: t('speech.sample'), settings: value, preview: true })}><Volume2 />{t('speech.preview')}</Button></div>
      {configError && configError !== 'speech.error.unconfigured' && (configError !== 'speech.error.url' || address.trim()) ? <p className="text-sm text-destructive" role="alert">{t(configError)}</p> : null}
      <SpeechPlayback owner="preview" />
    </FieldGroup>
  )
}

function TerminalShellField({ value = '', inherited, windows, onChange }: { value?: string; inherited?: string; windows: boolean; onChange: (value: string) => void }) {
  const { t } = useTranslation(), id = useId(), [editingCustom, setEditingCustom] = useState(false)
  const norm = value.trim().toLowerCase().replace(/\.exe$/, ''), selection = editingCustom ? 'custom' : !value ? 'auto' : (norm === 'pwsh' || norm === 'wsl' ? norm : 'custom')
  return (
    <SettingsFieldRow title={t('settings.terminal.shell')} htmlFor={id} className={ROW_CLS} contentClassName="sm:w-44 sm:flex-none" controlClassName="flex-1 flex-col gap-2">
      {windows && <SelectBox id={id} ariaDescribedBy={`${id}-hint`} value={selection} options={[{ value: 'auto', label: inherited ? t('common.defaultValue', { value: inherited }) : t('settings.terminal.shellAuto') }, { value: 'pwsh', label: t('settings.terminal.shellPwsh') }, { value: 'wsl', label: t('settings.terminal.shellWSL') }, { value: 'custom', label: t('settings.terminal.shellCustom') }]} onValueChange={next => { setEditingCustom(next === 'custom'); if (next !== 'custom') onChange(next === 'auto' ? '' : `${next}.exe`) }} />}
      {(!windows || selection === 'custom') && <Input id={windows ? undefined : id} aria-label={t('settings.terminal.shellCustom')} aria-describedby={`${id}-hint`} value={value} placeholder={inherited || t('settings.terminal.shellPathPlaceholder')} onChange={e => onChange(e.target.value)} />}
      <FieldDescription id={`${id}-hint`} className="text-[11px]">{t(windows ? 'settings.terminal.shellWindowsHint' : 'settings.terminal.shellHint')}</FieldDescription>
    </SettingsFieldRow>
  )
}

function TerminalCommandsEditor({ commands, onChange }: { commands: TerminalCommandSettings[]; onChange: (commands: TerminalCommandSettings[]) => void }) {
  const { t } = useTranslation()
  const update = (i: number, patch: Partial<TerminalCommandSettings>) => onChange(commands.map((c, idx) => idx === i ? { ...c, ...patch } : c))
  const move = (i: number, offset: -1 | 1) => { const target = i + offset; if (target < 0 || target >= commands.length) return; const next = [...commands]; [next[i], next[target]] = [next[target], next[i]]; onChange(next) }
  return (
    <div className="nova-settings-row rounded-md px-2 py-1.5">
      <div className="mb-1.5 text-[var(--nova-text-muted)]">{t('settings.terminal.commands')}</div>
      <div className="flex flex-col gap-2">
        {commands.length === 0 && <div className="rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-2 text-[var(--nova-text-faint)]">{t('settings.terminal.commandsEmpty')}</div>}
        {commands.map((cmd, i) => {
          const name = cmd.name.trim() || t('settings.terminal.unnamedCommand')
          const actions: Array<[string, ReactNode, boolean, () => void]> = [
            ['moveCommandUp', <ChevronUp />, i === 0, () => move(i, -1)], ['moveCommandDown', <ChevronDown />, i === commands.length - 1, () => move(i, 1)],
            ['deleteCommand', <Trash2 />, false, () => onChange(commands.filter((_, idx) => idx !== i))],
          ]
          return (
            <div key={cmd.id} data-testid="terminal-command-card" className="overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
              <div className="flex items-center gap-2 px-2.5 py-2">
                <span className="flex size-7 shrink-0 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-muted)]"><TerminalSquare className="size-3.5" aria-hidden="true" /></span>
                <div className="min-w-0 flex-1">
                  <div className="flex min-w-0 items-center gap-1.5"><span className="truncate text-xs font-medium text-[var(--nova-text)]">{name}</span><Badge variant="outline" className="shrink-0 px-1.5 py-0 text-[10px]">{t(PRESET_TERMINAL_IDS.has(cmd.id) ? 'settings.terminal.preset' : 'settings.terminal.custom')}</Badge></div>
                  <code className="block truncate text-[11px] text-[var(--nova-text-faint)]">$ {cmd.command.trim() || t('settings.terminal.commandMissing')}</code>
                </div>
                <Switch size="sm" checked={cmd.enabled} onCheckedChange={enabled => update(i, { enabled })} aria-label={t('settings.terminal.toggleCommand', { name })} />
                <div className="flex shrink-0 items-center gap-0.5">{actions.map(([key, icon, disabled, fn]) => <Button key={key} type="button" variant="ghost" size="icon-sm" disabled={disabled} onClick={fn} aria-label={t(`settings.terminal.${key}`, { name })}>{icon}</Button>)}</div>
              </div>
              <Separator />
              <div className="grid gap-2 p-2.5 sm:grid-cols-[minmax(10rem,0.8fr)_minmax(14rem,1.6fr)]">
                <ProfileField label={t('settings.terminal.commandName')}><Input value={cmd.name} maxLength={128} aria-invalid={!cmd.name.trim()} placeholder={t('settings.terminal.commandNamePlaceholder')} onChange={e => update(i, { name: e.target.value })} /></ProfileField>
                <ProfileField label={t('settings.terminal.launchCommand')}><Input value={cmd.command} aria-invalid={!cmd.command.trim()} className="font-mono" placeholder={t('settings.terminal.launchCommandPlaceholder')} onChange={e => update(i, { command: e.target.value })} /></ProfileField>
              </div>
              {(!cmd.name.trim() || !cmd.command.trim()) && <div className="border-t border-[var(--nova-border)] px-2.5 py-1.5 text-[11px] text-destructive">{t('settings.terminal.commandRequired')}</div>}
            </div>
          )
        })}
        <Button type="button" onClick={() => onChange([...commands, { id: `cli-${randomUUID().replaceAll('-', '').toLowerCase()}`, name: t('settings.terminal.newCommandName'), command: 'my-cli', enabled: false }])} variant="outline" size="sm"><Plus data-icon="inline-start" />{t('settings.terminal.addCommand')}</Button>
      </div>
    </div>
  )
}
