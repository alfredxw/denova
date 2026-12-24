import { useCallback, useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ChevronDown, ChevronUp, MessageCircle, Plus, RotateCcw, SlidersHorizontal, Sparkles, Trash2, Zap } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ComposerMenuItem } from '@/components/Chat/ComposerMenuRow'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { patchSettings, refreshSettings } from '@/features/settings/api'
import { GLOBAL_SETTINGS_TARGET, settingsQueryOptions } from '@/features/settings/query'
import type { AgentQuickPromptBehavior, AgentQuickPromptSettings, LayeredSettings } from '@/features/settings/types'
import { queryClient } from '@/lib/query-client'
import { saveWithRevisionRecovery } from '@/lib/revision-conflict'
import { agentQuickPromptDefaults, type AgentQuickPromptScope } from './defaults'

const NO_PROMPTS: AgentQuickPromptSettings[] = []
type QuickPromptChanges = { prompts?: AgentQuickPromptSettings[] | null; showInCommands?: boolean }
const clonePrompts = (list: AgentQuickPromptSettings[]) => list.map((p) => ({ ...p }))
const newPromptId = () => `prompt-${(globalThis.crypto?.randomUUID?.().replaceAll('-', '') ?? `${Date.now().toString(36)}${Math.random().toString(36).slice(2)}`).toLowerCase()}`
const toSnapshot = (s: LayeredSettings, scope: string): QuickPromptChanges => ({ prompts: s.user.agent_quick_prompts?.[scope] ?? null, showInCommands: s.user.agent_quick_prompts_in_commands === true })

/** One page-scoped list owns the starter cards, persistent settings entry, and slash suggestions. */
export function useAgentQuickPromptControls({ scope, disabled, onFill, onSend }: { scope: AgentQuickPromptScope | undefined; disabled: boolean; onFill: (p: string) => void; onSend: (p: string) => void | Promise<unknown> }) {
  const { t } = useTranslation()
  const [settingsOpen, setSettingsOpen] = useState(false)
  const defaults = useMemo(() => (scope ? agentQuickPromptDefaults(t, scope) : null), [scope, t])
  const query = useQuery({ ...settingsQueryOptions(GLOBAL_SETTINGS_TARGET), enabled: Boolean(scope) }, queryClient)
  const registry = query.data?.user.agent_quick_prompts
  const customized = Boolean(scope && registry && Object.prototype.hasOwnProperty.call(registry, scope))
  const showInCommands = query.data?.user.agent_quick_prompts_in_commands === true
  const prompts = useMemo(() => clonePrompts(customized && scope ? registry?.[scope] ?? [] : (defaults?.prompts ?? NO_PROMPTS)), [customized, defaults?.prompts, registry, scope])
  const loading = disabled || query.isLoading

  const save = useCallback(async (changes: QuickPromptChanges): Promise<LayeredSettings> => {
    if (!scope) throw new Error('Quick prompt scope is required')
    const initial = await refreshSettings()
    return saveWithRevisionRecovery<QuickPromptChanges, LayeredSettings>({
      baseline: toSnapshot(initial, scope), draft: changes, revision: initial.revisions?.user,
      save: (draft, rev) => patchSettings('user', { ...(draft.prompts !== undefined ? { agent_quick_prompts: { [scope]: draft.prompts } } : {}), ...(draft.showInCommands !== undefined ? { agent_quick_prompts_in_commands: draft.showInCommands } : {}) }, rev),
      loadLatest: async () => { const latest = await refreshSettings(); return { value: toSnapshot(latest, scope), revision: latest.revisions?.user } },
      rebase: (_baseline, draft) => draft,
    })
  }, [scope])

  if (!defaults) return { commands: NO_PROMPTS, cards: null, menuItem: null, dialog: null }
  const visible = prompts.filter((p) => p.enabled)
  const openLabel = t('chat.quick.settings.open', { scope: defaults.scopeLabel })

  return {
    commands: showInCommands ? prompts : NO_PROMPTS,
    cards: (
      <section className="border-b bg-background p-3">
        <header className="mb-2 flex min-h-7 items-center gap-2">
          <Sparkles className="size-3.5 text-muted-foreground" aria-hidden="true" />
          <h2 className="min-w-0 flex-1 truncate text-xs font-medium text-muted-foreground">{defaults.title}</h2>
          <Button type="button" variant="ghost" size="icon-sm" onClick={() => setSettingsOpen(true)} disabled={loading} aria-label={openLabel} title={openLabel}><SlidersHorizontal /></Button>
        </header>
        {visible.length ? (
          <div className="grid grid-cols-2 gap-2">
            {visible.map((p) => {
              const label = t('chat.quick.runLabel', { name: p.name, behavior: t(`chat.quick.behavior.${p.behavior}`) })
              return (
                <Button key={p.id} type="button" variant="outline" disabled={loading} aria-label={label} title={label} className="h-auto min-w-0 justify-start px-3 py-2 text-left text-xs"
                  onClick={() => { if (p.behavior === 'send') void onSend(p.prompt); else onFill(p.prompt) }}>
                  <MessageCircle data-icon="inline-start" /><span className="min-w-0 flex-1 truncate">{p.name}</span>
                  {p.behavior === 'send' ? <Zap data-icon="inline-end" className="text-muted-foreground" /> : null}
                </Button>
              )
            })}
          </div>
        ) : (
          <button type="button" onClick={() => setSettingsOpen(true)} disabled={loading} className="flex min-h-14 w-full items-center justify-center rounded-lg border border-dashed px-3 text-xs text-muted-foreground hover:bg-accent hover:text-accent-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">{t('chat.quick.settings.emptySection')}</button>
        )}
      </section>
    ),
    menuItem: <ComposerMenuItem icon={Sparkles} label={openLabel} disabled={loading} onSelect={() => setSettingsOpen(true)} />,
    dialog: <QuickPromptSettingsDialog key={scope} open={settingsOpen} scopeLabel={defaults.scopeLabel} prompts={prompts} defaults={defaults.prompts} customized={customized} showInCommands={showInCommands} onOpenChange={setSettingsOpen} onSave={async (c) => { await save(c) }} />,
  }
}

function QuickPromptSettingsDialog({ open, scopeLabel, prompts, defaults, customized, showInCommands, onOpenChange, onSave }: {
  open: boolean; scopeLabel: string; prompts: AgentQuickPromptSettings[]; defaults: AgentQuickPromptSettings[]
  customized: boolean; showInCommands: boolean; onOpenChange: (open: boolean) => void; onSave: (changes: QuickPromptChanges) => Promise<void>
}) {
  const { t } = useTranslation()
  const [draft, setDraft] = useState<AgentQuickPromptSettings[]>([]); const [restoreDefaults, setRestoreDefaults] = useState(false)
  const [commandsDraft, setCommandsDraft] = useState(showInCommands); const [saving, setSaving] = useState(false); const [saveError, setSaveError] = useState('')
  useEffect(() => { if (open) { setDraft(clonePrompts(prompts)); setRestoreDefaults(false); setCommandsDraft(showInCommands); setSaveError('') } }, [open, prompts, showInCommands])

  const invalid = draft.some((p) => !p.name.trim() || !p.prompt.trim())
  const promptsDirty = restoreDefaults ? customized : JSON.stringify(draft) !== JSON.stringify(prompts)
  const dirty = promptsDirty || commandsDraft !== showInCommands
  const canRestore = customized || JSON.stringify(draft) !== JSON.stringify(defaults)
  const mutate = (fn: (cur: AgentQuickPromptSettings[]) => AgentQuickPromptSettings[]) => { setRestoreDefaults(false); setDraft(fn) }
  const update = (i: number, patch: Partial<AgentQuickPromptSettings>) => mutate((cur) => cur.map((p, idx) => (idx === i ? { ...p, ...patch } : p)))
  const move = (i: number, offset: -1 | 1) => { if (i + offset >= 0 && i + offset < draft.length) mutate((cur) => { const n = [...cur]; [n[i], n[i + offset]] = [n[i + offset], n[i]]; return n }) }
  const add = () => mutate((cur) => [...cur, { id: newPromptId(), name: t('chat.quick.settings.newPromptName'), prompt: '', behavior: 'fill', enabled: true }])

  const save = async () => {
    if (invalid || !dirty || saving) return
    setSaving(true); setSaveError('')
    try {
      await onSave({ ...(promptsDirty ? { prompts: restoreDefaults ? null : draft.map((p) => ({ ...p, name: p.name.trim(), prompt: p.prompt.trim() })) } : {}), ...(commandsDraft !== showInCommands ? { showInCommands: commandsDraft } : {}) })
      onOpenChange(false)
    } catch (error) { console.error('[agent-quick-prompts] saving quick prompts failed', { error }); setSaveError(t('chat.quick.settings.saveFailed')) }
    finally { setSaving(false) }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!saving) onOpenChange(next) }}>
      <DialogContent className="max-h-[min(90dvh,48rem)] grid-rows-[auto_minmax(0,1fr)_auto] gap-0 overflow-hidden p-0 sm:max-w-[44rem]">
        <DialogHeader className="border-b px-5 py-4 pr-12 text-left"><DialogTitle>{t('chat.quick.settings.title', { scope: scopeLabel })}</DialogTitle><DialogDescription>{t('chat.quick.settings.description')}</DialogDescription></DialogHeader>
        <div className="min-h-0 overflow-y-auto px-5 py-4">
          <label className="mb-4 flex cursor-pointer items-center gap-3 rounded-lg border p-3">
            <span className="min-w-0 flex-1"><span className="block text-sm font-medium">{t('chat.quick.settings.showInCommands')}</span><span className="mt-1 block text-xs text-muted-foreground">{t('chat.quick.settings.commandsHint')}</span></span>
            <Switch checked={commandsDraft} onCheckedChange={setCommandsDraft} disabled={saving} aria-label={t('chat.quick.settings.showInCommands')} />
          </label>
          {!draft.length ? (
            <Empty className="min-h-48 border">
              <EmptyHeader><EmptyMedia variant="icon"><Sparkles aria-hidden="true" /></EmptyMedia><EmptyTitle>{t('chat.quick.settings.emptyTitle')}</EmptyTitle><EmptyDescription>{t('chat.quick.settings.emptyDescription')}</EmptyDescription></EmptyHeader>
              <EmptyContent><Button type="button" variant="outline" size="sm" onClick={add}><Plus data-icon="inline-start" />{t('chat.quick.settings.add')}</Button></EmptyContent>
            </Empty>
          ) : (
            <div className="flex flex-col gap-3">
              {draft.map((prompt, index) => {
                const nameInvalid = !prompt.name.trim(); const promptInvalid = !prompt.prompt.trim(); const displayName = prompt.name.trim() || t('chat.quick.settings.unnamed')
                return (
                  <section key={prompt.id} className="overflow-hidden rounded-xl border bg-card text-card-foreground">
                    <div className="flex min-h-12 items-center gap-2 px-3 py-2">
                      <div className="flex min-w-0 flex-1 items-center gap-2">
                        <span className="truncate text-sm font-medium">{displayName}</span>
                        <Badge variant={prompt.behavior === 'send' ? 'secondary' : 'outline'} className="shrink-0">{prompt.behavior === 'send' ? <Zap data-icon="inline-start" /> : null}{t(`chat.quick.behavior.${prompt.behavior}`)}</Badge>
                      </div>
                      <Switch size="sm" checked={prompt.enabled} onCheckedChange={(enabled) => update(index, { enabled })} aria-label={t('chat.quick.settings.toggle', { name: displayName })} />
                      <div className="flex shrink-0 items-center gap-0.5">
                        <Button type="button" variant="ghost" size="icon-sm" disabled={index === 0} onClick={() => move(index, -1)} aria-label={t('chat.quick.settings.moveUp', { name: displayName })}><ChevronUp /></Button>
                        <Button type="button" variant="ghost" size="icon-sm" disabled={index === draft.length - 1} onClick={() => move(index, 1)} aria-label={t('chat.quick.settings.moveDown', { name: displayName })}><ChevronDown /></Button>
                        <Button type="button" variant="ghost" size="icon-sm" onClick={() => mutate((c) => c.filter((_, i) => i !== index))} aria-label={t('chat.quick.settings.delete', { name: displayName })}><Trash2 /></Button>
                      </div>
                    </div>
                    <Separator />
                    <FieldGroup className="gap-3 p-3">
                      <div className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_12rem]">
                        <Field data-invalid={nameInvalid}>
                          <FieldLabel htmlFor={`quick-prompt-name-${prompt.id}`}>{t('chat.quick.settings.name')}</FieldLabel>
                          <Input id={`quick-prompt-name-${prompt.id}`} value={prompt.name} maxLength={128} aria-invalid={nameInvalid} onChange={(e) => update(index, { name: e.target.value })} />
                          {nameInvalid ? <FieldError>{t('chat.quick.settings.required')}</FieldError> : null}
                        </Field>
                        <Field>
                          <FieldLabel htmlFor={`quick-prompt-behavior-${prompt.id}`}>{t('chat.quick.settings.behavior')}</FieldLabel>
                          <Select value={prompt.behavior} onValueChange={(b) => update(index, { behavior: b as AgentQuickPromptBehavior })}>
                            <SelectTrigger id={`quick-prompt-behavior-${prompt.id}`}><SelectValue /></SelectTrigger>
                            <SelectContent><SelectGroup><SelectItem value="fill">{t('chat.quick.behavior.fill')}</SelectItem><SelectItem value="send">{t('chat.quick.behavior.send')}</SelectItem></SelectGroup></SelectContent>
                          </Select>
                        </Field>
                      </div>
                      <Field data-invalid={promptInvalid}>
                        <FieldLabel htmlFor={`quick-prompt-content-${prompt.id}`}>{t('chat.quick.settings.prompt')}</FieldLabel>
                        <Textarea id={`quick-prompt-content-${prompt.id}`} value={prompt.prompt} rows={4} maxLength={65536} aria-invalid={promptInvalid} onChange={(e) => update(index, { prompt: e.target.value })} />
                        {promptInvalid ? <FieldError>{t('chat.quick.settings.required')}</FieldError> : null}
                        {prompt.behavior === 'send' ? <p className="text-xs text-muted-foreground">{t('chat.quick.settings.sendHint')}</p> : null}
                      </Field>
                    </FieldGroup>
                  </section>
                )
              })}
            </div>
          )}
          {saveError ? <p role="alert" className="mt-3 text-sm text-destructive">{saveError}</p> : null}
        </div>
        <DialogFooter className="m-0 flex-row items-center justify-between gap-2 border-t px-5 py-3 sm:justify-between">
          <div className="flex min-w-0 items-center gap-2">
            <Button type="button" variant="ghost" size="sm" disabled={!canRestore || saving} onClick={() => { setDraft(clonePrompts(defaults)); setRestoreDefaults(true); setSaveError('') }}><RotateCcw data-icon="inline-start" /><span className="hidden sm:inline">{t('chat.quick.settings.restore')}</span></Button>
            <Button type="button" variant="outline" size="sm" disabled={saving} onClick={add}><Plus data-icon="inline-start" />{t('chat.quick.settings.add')}</Button>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            <Button type="button" variant="ghost" size="sm" disabled={saving} onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button>
            <Button type="button" size="sm" disabled={invalid || !dirty || saving} onClick={() => void save()}>{saving ? t('common.saving') : t('common.save')}</Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
