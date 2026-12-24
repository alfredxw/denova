import { useContext, useId, useState } from 'react'
import { Copy, ExternalLink, Eye, EyeOff, Loader2, Plus, RefreshCw, Search, Trash2 } from 'lucide-react'
import { nanoid } from 'nanoid'
import { useTranslation } from 'react-i18next'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Field, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput } from '@/components/ui/input-group'
import { RemoteAccessConnections } from '@/features/remote-access/RemoteAccessGate'
import { APIError } from '@/lib/api-client'
import { toast } from '@/lib/toast'
import { testWebSearch } from './api'
import { ApiKeyInput, Num, SelectBox, SettingsDisclosureCard, SettingsPageVisibility, Text, useAbortableRequest } from './settings-primitives'
import type { SettingsFieldRequest } from './settings-sections'
import type { SearchServiceSettings, Settings, WebAccessSettings, WebSearchProvider, WebSearchTestResult } from './types'

const SERVICES = [
  { id: 'deepseek', name: 'DeepSeek', host: 'api.deepseek.com', docs: 'https://api-docs.deepseek.com/guides/search/', hintKey: 'settings.webAccess.deepseekHint' },
  { id: 'perplexity', name: 'Perplexity', host: 'api.perplexity.ai', docs: 'https://docs.perplexity.ai/docs/search/quickstart', hintKey: 'settings.webAccess.perplexityHint', defaultMode: 'web', modes: ['web', 'fast'] },
  { id: 'tavily', name: 'Tavily', host: 'api.tavily.com', docs: 'https://docs.tavily.com/documentation/quickstart', hintKey: 'settings.webAccess.tavilyHint', defaultMode: 'basic', modes: ['basic', 'advanced'] },
  { id: 'searxng', name: 'SearXNG', host: '', docs: 'https://docs.searxng.org/' },
] as const
const EMPTY_WEB: WebAccessSettings = {}
const ADVANCED_FIELDS = ['searchMaxResults', 'searchProviderTimeoutSeconds', 'fallback', 'fetchMaxResponseKB', 'fetchMaxContentChars']
const SEARCH_NUMS: ReadonlyArray<[keyof WebAccessSettings, string, number, number?]> = [
  ['search_max_results', 'settings.webAccess.searchMaxResults', 1, 20], ['search_provider_timeout_seconds', 'settings.webAccess.searchProviderTimeoutSeconds', 0],
  ['fetch_max_response_kb', 'settings.webAccess.fetchMaxResponseKB', 1, 65536], ['fetch_max_content_chars', 'settings.webAccess.fetchMaxContentChars', 1, 262144],
]

function SearchSelect({ label, description, value, options, onChange }: { label: string; description?: string; value: string; options: { value: string; label: string }[]; onChange: (v: string) => void }) {
  const id = useId()
  return <Field><FieldLabel htmlFor={id}>{label}</FieldLabel><SelectBox id={id} size="default" value={value} options={options} onValueChange={onChange} />{description && <FieldDescription>{description}</FieldDescription>}</Field>
}

/** User-scoped search routing shared by writing and game; preview results belong to one exact draft. */
export function WebAccessSettingsEditor({ value = EMPTY_WEB, inherited = EMPTY_WEB, onChange, fieldRequest }: {
  value?: WebAccessSettings; inherited?: WebAccessSettings; onChange: (settings: WebAccessSettings) => void; fieldRequest?: SettingsFieldRequest
}) {
  const { t, i18n } = useTranslation(), visible = useContext(SettingsPageVisibility), id = useId()
  const [addingSearXNG, setAddingSearXNG] = useState(false), [query, setQuery] = useState('')
  const [result, setResult] = useState<WebSearchTestResult | null>(null), [error, setError] = useState(''), [pending, setPending] = useState(false)
  const settings = { ...inherited, ...value }, fieldKey = fieldRequest?.fieldKey || ''
  const selected = settings.search_provider || (settings.searxng_base_url?.trim() ? 'searxng' : 'builtin')
  const fallback = settings.search_fallback || (settings.search_provider ? 'none' : 'builtin')
  const added = SERVICES.filter(s => s.id === 'searxng' ? addingSearXNG || Boolean(settings.searxng_base_url) || selected === 'searxng' : Boolean(settings[s.id]) || selected === s.id)
  const available = SERVICES.filter(s => !added.includes(s))
  const providerLabel = (p: string) => p === 'builtin' ? t('settings.webAccess.builtin') : SERVICES.find(s => s.id === p)?.name || p
  const req = useAbortableRequest(`${JSON.stringify(settings)}\0${query}\0${visible}\0${i18n.language}`, () => { setPending(false); setResult(null); setError('') })
  const change = <K extends keyof WebAccessSettings>(k: K, next: WebAccessSettings[K]) => onChange({ ...value, [k]: next })
  const changeSvc = (s: 'deepseek' | 'perplexity' | 'tavily', patch: SearchServiceSettings) => change(s, { ...settings[s], ...patch })
  const add = (s: typeof SERVICES[number]['id']) => { if (s === 'searxng') setAddingSearXNG(true); onChange({ ...value, search_provider: selected, search_fallback: settings.search_fallback || (selected === 'searxng' ? 'builtin' : 'none'), ...(s === 'searxng' ? {} : { [s]: {} }) }) }
  const remove = (s: typeof SERVICES[number]['id']) => { if (s === 'searxng') { setAddingSearXNG(false); change('searxng_base_url', '') } else change(s, undefined) }
  const test = async () => {
    if (!query.trim() || pending) return
    const c = req.start(); setPending(true); setError(''); setResult(null)
    try { const res = await testWebSearch(settings, query.trim(), c.signal); if (!c.signal.aborted) setResult(res) }
    catch (cause) { if (!c.signal.aborted) { console.warn('[settings] search preview failed', { provider: selected, code: cause instanceof APIError ? cause.code : 'network' }); setError(cause instanceof APIError ? cause.summary : t('settings.webAccess.testFailed')) } }
    finally { if (req.clearIfCurrent(c)) setPending(false) }
  }
  const renderNum = ([k, lk, min, max]: typeof SEARCH_NUMS[number]) => <Num key={k} label={t(lk)} value={(value[k] as number | null | undefined) ?? null} placeholder={t('common.defaultValue', { value: String(inherited[k] ?? '') })} min={min} max={max} onChange={v => change(k, v as never)} />

  return (
    <div className="space-y-4" data-web-search-settings>
      <SearchSelect label={t('settings.webAccess.defaultService')} description={t('settings.webAccess.description')} value={selected}
        options={['builtin', ...added.map(s => s.id)].map(p => ({ value: p, label: providerLabel(p) }))}
        onChange={p => onChange({ ...value, search_provider: p as WebSearchProvider, search_fallback: settings.search_fallback || 'none' })} />
      <div className="space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="text-xs font-semibold">{t('settings.webAccess.services')}</h3>
          <DropdownMenu>
            <DropdownMenuTrigger asChild><Button variant="outline" size="sm" disabled={!available.length}><Plus />{t('settings.webAccess.addService')}</Button></DropdownMenuTrigger>
            <DropdownMenuContent align="end">{available.map(s => <DropdownMenuItem key={s.id} onSelect={() => add(s.id)}>{s.name}</DropdownMenuItem>)}</DropdownMenuContent>
          </DropdownMenu>
        </div>
        <div className="flex flex-wrap items-center gap-2 rounded-[var(--nova-radius)] border border-border bg-muted/30 px-3 py-2.5">
          <Badge variant="secondary">{t(selected === 'builtin' ? 'settings.webAccess.defaultBadge' : 'settings.webAccess.freeBadge')}</Badge>
          <div className="min-w-0 flex-1"><p className="text-xs font-semibold">{t('settings.webAccess.builtin')}</p><p className="text-[11px] text-muted-foreground">DuckDuckGo + Bing</p></div>
          <span className="text-[11px] text-muted-foreground">{t('settings.webAccess.noKey')}</span>
        </div>
        {!added.length && <p className="px-1 text-xs leading-5 text-muted-foreground">{t('settings.webAccess.emptyServices')}</p>}
        {added.map(s => {
          const configured = Boolean(s.id === 'searxng' ? settings.searxng_base_url?.trim() : settings[s.id]?.api_key?.trim()), svcField = `settings.webAccess.${s.id}Key`
          const reveal = fieldRequest && (fieldKey === svcField || (s.id === 'searxng' && fieldKey.endsWith('.searxngBaseUrl')) || (s.id !== 'searxng' && fieldKey.endsWith('.mode')))
          return (
            <SettingsDisclosureCard key={s.id} level="connection" badge={t(selected === s.id ? 'settings.webAccess.defaultBadge' : 'settings.webAccess.serviceBadge')}
              title={s.name} subtitle={`${t(configured ? 'settings.webAccess.configured' : 'settings.webAccess.needsConfiguration')} · ${s.host || settings.searxng_base_url || t('settings.webAccess.selfHosted')}`}
              defaultOpen={!configured} revealRequest={reveal ? fieldRequest : undefined}
              actions={<Button variant="ghost" size="icon-sm" aria-label={t('settings.webAccess.removeService', { service: s.name })} title={t(selected === s.id ? 'settings.webAccess.removeDefaultHint' : 'settings.webAccess.removeService', { service: s.name })} disabled={selected === s.id} onClick={() => remove(s.id)}><Trash2 className="size-3.5" /></Button>}>
              <FieldGroup className="gap-3 p-3">
                {s.id === 'searxng' ? <Text label={t('settings.webAccess.searxngBaseUrl')} value={value.searxng_base_url} placeholder="https://search.example.com" onChange={url => change('searxng_base_url', url)} /> : (
                  <>
                    <Field><FieldLabel>{t(svcField)}</FieldLabel><ApiKeyInput label={t(svcField)} value={settings[s.id]?.api_key || ''} placeholder={t('settings.webAccess.keyPlaceholder')} onChange={api_key => changeSvc(s.id, { api_key })} /></Field>
                    {'modes' in s ? <SearchSelect label={t('settings.webAccess.mode')} value={settings[s.id]?.mode || s.defaultMode} description={t(s.hintKey)} options={s.modes.map(m => ({ value: m, label: t(`settings.webAccess.mode.${m}`) }))} onChange={mode => changeSvc(s.id, { mode: mode as SearchServiceSettings['mode'] })} /> : <FieldDescription>{t(s.hintKey)}</FieldDescription>}
                  </>
                )}
                <a className="inline-flex w-fit items-center gap-1 text-xs text-muted-foreground underline underline-offset-4 hover:text-foreground" href={s.docs} target="_blank" rel="noreferrer">{t('settings.webAccess.serviceDocs', { service: s.name })}<ExternalLink className="size-3" aria-hidden="true" /></a>
              </FieldGroup>
            </SettingsDisclosureCard>
          )
        })}
      </div>
      <div className="space-y-3 rounded-[var(--nova-radius)] border border-border p-3">
        <Field>
          <FieldLabel htmlFor={`${id}-query`}>{t('settings.webAccess.testTitle')}</FieldLabel>
          <FieldDescription>{t('settings.webAccess.testHint', { service: providerLabel(selected) })}{selected !== 'builtin' && selected !== 'searxng' && ` ${t('settings.webAccess.testChargeHint')}`}</FieldDescription>
          <div className="flex flex-col gap-2 sm:flex-row">
            <Input id={`${id}-query`} value={query} placeholder={t('settings.webAccess.queryPlaceholder')} className="min-w-0 flex-1" onChange={e => setQuery(e.target.value)} onKeyDown={e => { if (e.key === 'Enter' && !e.nativeEvent.isComposing) { e.preventDefault(); void test() } }} />
            <Button variant="outline" disabled={pending || !query.trim()} onClick={() => void test()}>{pending ? <Loader2 className="animate-spin" /> : <Search />}{t(pending ? 'settings.webAccess.testing' : 'settings.webAccess.testButton')}</Button>
            {pending && <Button variant="ghost" onClick={() => { req.abort(); setPending(false) }}>{t('common.cancel')}</Button>}
          </div>
        </Field>
        <div aria-live="polite" aria-atomic="true">
          {error && <p role="alert" className="break-words text-xs text-destructive">{error}</p>}
          {result && <p className="text-xs text-muted-foreground">{t(result.status === 'no_results' ? 'settings.webAccess.noResults' : 'settings.webAccess.testSucceeded', { service: providerLabel(result.provider), count: result.results?.length || 0, ms: result.elapsed_ms })}</p>}
        </div>
        {!!result?.results?.length && (
          <ol className="space-y-3">{result.results.map(item => (
            <li key={item.url} className="min-w-0 border-t border-border pt-3">
              <a href={item.url} target="_blank" rel="noreferrer" className="break-words text-xs font-medium underline underline-offset-4">{item.title}</a>
              <p className="mt-1 truncate text-[11px] text-muted-foreground">{item.url}</p>
              {item.summary && <p className="mt-1 line-clamp-3 break-words text-xs leading-5 text-muted-foreground">{item.summary}</p>}
            </li>
          ))}</ol>
        )}
      </div>
      <SettingsDisclosureCard level="connection" badge={t('settings.webAccess.advancedBadge')} title={t('settings.webAccess.advancedTitle')} subtitle={t('settings.webAccess.advancedHint')} defaultOpen={false}
        revealRequest={ADVANCED_FIELDS.some(k => fieldKey === `settings.webAccess.${k}`) ? fieldRequest : undefined}>
        <div className="space-y-3 p-3">
          <SearchSelect label={t('settings.webAccess.fallback')} value={fallback} description={t(selected === 'searxng' && !settings.search_provider && !settings.search_fallback ? 'settings.webAccess.legacyFallbackHint' : 'settings.webAccess.fallbackHint')}
            options={['none', 'builtin'].map(o => ({ value: o, label: t(`settings.webAccess.fallback.${o}`) }))} onChange={o => onChange({ ...value, search_provider: selected, search_fallback: o as 'none' | 'builtin' })} />
          {SEARCH_NUMS.slice(0, 2).map(renderNum)}
          <div className="border-t border-border pt-3">{SEARCH_NUMS.slice(2).map(renderNum)}<p className="mt-2 text-xs leading-5 text-muted-foreground">{t('settings.webAccess.hint')}</p></div>
        </div>
      </SettingsDisclosureCard>
    </div>
  )
}

/** Edits user-level LAN credentials. onChange merges one atomic patch into the autosaved draft. */
export function LANAccessSettings({ draft, inherited, onChange }: { draft: Settings; inherited: Settings; onChange: (patch: Partial<Settings>) => void }) {
  const { t } = useTranslation(), id = useId()
  // Keep newly generated password mounted across autosave since the server only returns password_set.
  const [sessionPassword, setSessionPassword] = useState(''), [showPassword, setShowPassword] = useState(false)
  const password = draft.remote_access_password || sessionPassword
  const passwordSet = draft.remote_access_password_set || inherited.remote_access_password_set
  const changeAccess = (val: string) => {
    const enabled = val === 'inherit' ? null : val === 'true', patch: Partial<Settings> = { allow_lan_access: enabled }
    if (enabled ?? inherited.allow_lan_access) {
      if (!draft.remote_access_username?.trim()) patch.remote_access_username = inherited.remote_access_username?.trim() || `denova-${nanoid(6)}`
      if (!draft.remote_access_password?.trim() && !passwordSet) { patch.remote_access_password = nanoid(24); setSessionPassword(patch.remote_access_password); setShowPassword(true) }
    }
    onChange(patch); console.info('[settings] LAN access changed', { enabled, generatedPassword: Boolean(patch.remote_access_password) })
  }

  return (
    <FieldGroup>
      <SearchSelect label={t('settings.access.allowLan')} description={t('settings.access.credentialsHint')} value={draft.allow_lan_access == null ? 'inherit' : String(draft.allow_lan_access)}
        options={[{ value: 'inherit', label: t('common.defaultValue', { value: t(inherited.allow_lan_access ? 'settings.bool.true' : 'settings.bool.false') }) }, { value: 'true', label: t('settings.bool.true') }, { value: 'false', label: t('settings.bool.false') }]} onChange={changeAccess} />
      <Field><FieldLabel htmlFor={`${id}-username`}>{t('settings.access.username')}</FieldLabel><Input id={`${id}-username`} value={draft.remote_access_username ?? ''} placeholder={inherited.remote_access_username} autoComplete="off" spellCheck={false} onChange={e => onChange({ remote_access_username: e.target.value })} /></Field>
      <Field>
        <FieldLabel htmlFor={`${id}-password`}>{t('settings.access.password')}</FieldLabel>
        <InputGroup>
          <InputGroupInput id={`${id}-password`} type={showPassword ? 'text' : 'password'} value={password} autoComplete="new-password" spellCheck={false}
            placeholder={t(passwordSet ? 'settings.access.passwordSetPlaceholder' : 'settings.access.passwordPlaceholder')}
            onChange={e => { setSessionPassword(e.target.value); onChange({ remote_access_password: e.target.value }) }} />
          <InputGroupAddon align="inline-end">
            <InputGroupButton type="button" aria-label={t(showPassword ? 'settings.access.hidePassword' : 'settings.access.showPassword')} disabled={!password} onClick={() => setShowPassword(v => !v)}>{showPassword ? <EyeOff /> : <Eye />}</InputGroupButton>
            <InputGroupButton type="button" aria-label={t('settings.access.copyPassword')} disabled={!password} onClick={() => void navigator.clipboard.writeText(password).then(() => toast.success(t('settings.access.passwordCopied')), err => { console.warn('[settings] Failed to copy LAN access password', err); toast.error(t('settings.access.copyFailed')) })}><Copy /></InputGroupButton>
          </InputGroupAddon>
        </InputGroup>
        {password && <FieldDescription>{t('settings.access.passwordHint')}</FieldDescription>}
        <Button type="button" variant="outline" className="self-start" onClick={() => { const next = nanoid(24); setSessionPassword(next); setShowPassword(true); onChange({ remote_access_password: next }); console.info('[settings] Generated a new LAN access password') }}><RefreshCw data-icon="inline-start" />{t('settings.access.generatePassword')}</Button>
      </Field>
      <FieldDescription>{t('settings.access.restartHint')}</FieldDescription>
      <RemoteAccessConnections />
    </FieldGroup>
  )
}
