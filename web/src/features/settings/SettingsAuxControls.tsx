import { useEffect, useId, useState } from 'react'
import { Loader2, Trash2, Volume2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { SettingsFieldRow } from '@/components/forms/settings-field-row'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { SpeechPlayback } from '@/features/speech/SpeechPlayback'
import { speechConfigError, speechPlayer } from '@/features/speech/player'
import { desktopBridge } from '@/lib/desktop'
import { toast } from '@/lib/toast'
import { ApiKeyInput } from './ApiKeyInput'
import { ReadOnly } from './SettingsFields'
import type { AgentApprovalRule, Settings, SpeechSettings } from './types'

export const EMPTY_SPEECH_SETTINGS: SpeechSettings = { endpoint: '', api_key: '', model: '', voice: '' }

export function MarketSettings({ value, defaultURL, inheritedURL, onChange }: {
  value: Settings['market']; defaultURL: string; inheritedURL: string; onChange: (value: Settings['market']) => void
}) {
  const { t } = useTranslation()
  const id = useId()
  return (
    <>
      <SettingsFieldRow title={t('settings.market.registryURL')} description={t('settings.market.hint')} htmlFor={id} controlClassName="flex-1">
        <div className="flex min-w-0 flex-1 flex-col gap-2">
          <Input id={id} type="url" value={value?.registry_url || ''} placeholder={inheritedURL}
            onChange={e => onChange({ ...value, registry_url: e.target.value })} />
          <Button className="self-start" size="sm" variant="outline" disabled={(value?.registry_url || inheritedURL) === defaultURL}
            onClick={() => onChange({ ...value, registry_url: defaultURL })}>
            {t('settings.market.restoreDefault')}
          </Button>
        </div>
      </SettingsFieldRow>
      <SettingsFieldRow title={t('settings.market.githubToken')} description={t('settings.market.githubTokenHint')} htmlFor={`${id}-token`} controlClassName="flex-1">
        <Input id={`${id}-token`} type="password" autoComplete="off" value={value?.github_token || ''}
          placeholder={t('settings.market.githubTokenPlaceholder')}
          onChange={e => onChange({ ...value, github_token: e.target.value })} />
      </SettingsFieldRow>
    </>
  )
}

export function SpeechSettingsEditor({ value, onChange, visible }: { value: SpeechSettings; onChange: (settings: SpeechSettings) => void; visible: boolean }) {
  const { t } = useTranslation()
  const id = useId()
  useEffect(() => { if (!visible) speechPlayer.stopOwner('preview'); return () => speechPlayer.stopOwner('preview') }, [visible])
  const change = (key: keyof SpeechSettings, text: string) => { speechPlayer.stopOwner('preview'); onChange({ ...value, [key]: text }) }
  return (
    <FieldGroup className="gap-4">
      <p className="text-sm text-muted-foreground">{t('speech.description')}</p>
      <Field>
        <FieldLabel htmlFor={`${id}-endpoint`}>{t('speech.endpoint')}</FieldLabel>
        <Input id={`${id}-endpoint`} value={value.endpoint} placeholder="https://api.openai.com/v1/audio/speech" onChange={e => change('endpoint', e.target.value)} />
        <FieldDescription>{t('speech.endpointHelp')}</FieldDescription>
      </Field>
      <Field><FieldLabel>{t('speech.apiKey')}</FieldLabel><ApiKeyInput label={t('speech.apiKey')} value={value.api_key} placeholder={t('speech.keyOptional')} onChange={text => change('api_key', text)} /></Field>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field><FieldLabel htmlFor={`${id}-model`}>{t('speech.model')}</FieldLabel><Input id={`${id}-model`} value={value.model} placeholder="tts-1" onChange={e => change('model', e.target.value)} /></Field>
        <Field><FieldLabel htmlFor={`${id}-voice`}>{t('speech.voice')}</FieldLabel><Input id={`${id}-voice`} value={value.voice} placeholder="alloy" onChange={e => change('voice', e.target.value)} /></Field>
      </div>
      <FieldDescription>{t('speech.voiceHelp')}</FieldDescription>
      <div><Button variant="outline" disabled={Boolean(speechConfigError(value))} onClick={() => speechPlayer.read({ owner: 'preview', turnId: 'preview', text: t('speech.sample'), settings: value, preview: true })}><Volume2 />{t('speech.preview')}</Button></div>
      {value.endpoint && speechConfigError(value) === 'speech.error.url' ? <p className="text-sm text-destructive" role="alert">{t('speech.error.url')}</p> : null}
      <SpeechPlayback owner="preview" />
    </FieldGroup>
  )
}

/** Flush settings before the desktop shell can stop the backend and relaunch. */
export function DataDirectorySetting({ value, onBeforeChange }: { value?: string; onBeforeChange: () => Promise<unknown> }) {
  const { t } = useTranslation()
  const desktop = desktopBridge()
  const [changing, setChanging] = useState(false)
  const changeDirectory = async () => {
    if (!desktop || changing) return
    setChanging(true)
    try {
      await onBeforeChange()
      await desktop.changeDataDirectory()
    } catch (error) {
      console.error('[settings] Failed to change the desktop data directory', error)
      toast.error(t('settings.paths.changeFailed'))
    } finally {
      setChanging(false)
    }
  }
  return (
    <ReadOnly
      label={t('settings.paths.novaDir')}
      value={value}
      description={desktop ? t('settings.paths.changeHint') : undefined}
      action={desktop ? <Button type="button" variant="outline" size="sm" disabled={changing} aria-busy={changing} onClick={() => void changeDirectory()}>{t('settings.paths.change')}</Button> : undefined}
    />
  )
}

/** Edits the existing user shell preference; host detection must come from the backend. */
export function TerminalShellField({ value = '', inherited, windows, onChange }: {
  value?: string; inherited?: string; windows: boolean; onChange: (value: string) => void
}) {
  const { t } = useTranslation()
  const id = useId()
  const [editingCustom, setEditingCustom] = useState(false)
  const normalized = value.trim().toLowerCase().replace(/\.exe$/, '')
  const preset = normalized === 'pwsh' || normalized === 'wsl' ? normalized : undefined
  const selection = editingCustom ? 'custom' : !value ? 'auto' : preset || 'custom'
  return (
    <SettingsFieldRow title={t('settings.terminal.shell')} htmlFor={id} className="nova-settings-row rounded-md border-0 bg-transparent px-2 py-1.5" contentClassName="sm:w-44 sm:flex-none" controlClassName="flex-1 flex-col gap-2">
      {windows && (
        <Select value={selection} onValueChange={next => { setEditingCustom(next === 'custom'); if (next !== 'custom') onChange(next === 'auto' ? '' : `${next}.exe`) }}>
          <SelectTrigger id={id} aria-describedby={`${id}-hint`} size="sm" className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectGroup>
              <SelectItem value="auto">{inherited ? t('common.defaultValue', { value: inherited }) : t('settings.terminal.shellAuto')}</SelectItem>
              <SelectItem value="pwsh">{t('settings.terminal.shellPwsh')}</SelectItem>
              <SelectItem value="wsl">{t('settings.terminal.shellWSL')}</SelectItem>
              <SelectItem value="custom">{t('settings.terminal.shellCustom')}</SelectItem>
            </SelectGroup>
          </SelectContent>
        </Select>
      )}
      {(!windows || selection === 'custom') && (
        <Input id={windows ? undefined : id} aria-label={t('settings.terminal.shellCustom')} aria-describedby={`${id}-hint`}
          value={value} placeholder={inherited || t('settings.terminal.shellPathPlaceholder')} onChange={e => onChange(e.target.value)} />
      )}
      <FieldDescription id={`${id}-hint`} className="text-[11px]">{t(windows ? 'settings.terminal.shellWindowsHint' : 'settings.terminal.shellHint')}</FieldDescription>
    </SettingsFieldRow>
  )
}

export function ApprovalRulesEditor({ rules = [], revokingRuleID = '', onRevoke }: {
  rules?: AgentApprovalRule[]; revokingRuleID?: string; onRevoke: (id: string) => void
}) {
  const { t, i18n } = useTranslation()
  const formatDate = (value: string) => {
    const date = new Date(value)
    return Number.isNaN(date.getTime()) ? value : new Intl.DateTimeFormat(i18n.resolvedLanguage || undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }).format(date)
  }
  return (
    <SettingsFieldRow title={t('agentApproval.rules.title')} description={t('agentApproval.rules.description')} controlClassName="sm:max-w-xl sm:flex-1">
      <div className="grid w-full gap-2">
        {rules.length === 0 ? (
          <div className="rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-3 text-xs text-[var(--nova-text-faint)]">
            {t('agentApproval.rules.empty')}
          </div>
        ) : rules.map(rule => (
          <div key={rule.id} className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2.5">
            <div className="grid min-w-0 gap-1">
              <code className="min-w-0 overflow-hidden text-ellipsis whitespace-nowrap font-mono text-xs text-[var(--nova-text)]">{rule.display_pattern || rule.approved_input}</code>
              <div className="flex min-w-0 flex-wrap gap-x-3 gap-y-0.5 text-[10px] leading-4 text-[var(--nova-text-faint)]">
                <span className="min-w-0 truncate">{t('agentApproval.rules.workspace')}: {rule.workspace || rule.project_id}</span>
                <span>{rule.tool_name}</span>
                <span>{t('agentApproval.rules.created')}: {formatDate(rule.created_at)}</span>
              </div>
            </div>
            <Button type="button" size="icon-sm" variant="ghost" className="text-[var(--nova-text-muted)] hover:text-[var(--nova-danger)]"
              aria-label={t('agentApproval.rules.remove')} disabled={Boolean(revokingRuleID)} onClick={() => onRevoke(rule.id)}>
              {revokingRuleID === rule.id ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
            </Button>
          </div>
        ))}
      </div>
    </SettingsFieldRow>
  )
}
