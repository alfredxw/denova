import { forwardRef, useCallback, useEffect, useId, useImperativeHandle, useMemo, useState } from 'react'
import { Bot, ChevronDown, Download, FileCode2, FileText, Folder, Globe, LayoutGrid, List, ListFilter, Loader2, Plus, Search, Settings2, Sparkles, Store, Tags, Trash2, Upload } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { EmptyState } from '@/components/common/EmptyState'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { FormField } from '@/components/forms/form-field'
import { FormSectionHeader } from '@/components/forms/form-section-header'
import { EmbeddedSidebar } from '@/components/navigation/embedded-sidebar'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardAction, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuContent, DropdownMenuGroup, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput } from '@/components/ui/input-group'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import { SidebarContent, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarHeader, SidebarMenu, SidebarMenuBadge, SidebarMenuButton, SidebarMenuItem, SidebarMenuSkeleton, SidebarSeparator } from '@/components/ui/sidebar'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { AGENTS, type AgentViewDefinition, type VisibleAgentKey } from '@/features/agents/agent-registry'
import { exchange, type Installation, type LocalRef } from '@/features/market/api'
import { ExportDialog } from '@/features/market/MarketDialogs'
import { openResourceDestination } from '@/features/market/resource-navigation'
import { useAutoSave } from '@/hooks/useAutoSave'
import {
  createSkill, getSkillDocument, saveSkillDocument, setSkillPreference, skillCatalogTargetKey,
  type SkillCatalogTarget, type SkillDocument, type SkillPreferenceChange, type SkillScope,
  type SkillScopeInfo, type SkillSnapshot, type SkillSummary,
} from '@/lib/api'
import { saveWithRevisionRecovery } from '@/lib/revision-conflict'
import { rebaseTextWithRecovery } from '@/lib/three-way-rebase'
import { cn } from '@/lib/utils'

export type SkillsMode = 'library' | 'editor' | 'create' | 'config' | 'install'
export interface SkillConfigPanelHandle { flush: () => Promise<boolean> }
export const SKILL_ENTRY = 'SKILL.md'
export const WRITING_WORKFLOW = 'writing-workflow'
const SKILL_SCOPES: SkillScope[] = ['user', 'workspace', 'builtin', 'shared']
const SKILL_CATEGORIES = ['general', 'writing', 'game', 'image', 'research', 'configuration'] as const
const SKILL_NAME_RE = /^[\p{L}\p{N}][\p{L}\p{N}\p{M}\u200c\u200d_-]{0,63}$/u
const SKILL_AGENTS = AGENTS.filter((a) => a.capabilityMode === 'tools')
const AGENT_GROUPS = SKILL_AGENTS.reduce<Array<{ group: string; agents: AgentViewDefinition[] }>>((acc, a) => {
  const last = acc.at(-1)
  if (last?.group === a.groupKey) last.agents.push(a); else acc.push({ group: a.groupKey, agents: [a] })
  return acc
}, [])

export const keyOf = (skill: Pick<SkillSummary, 'scope' | 'name'>) => `${skill.scope}:${skill.name}`
export const scopeLabel = (scope: SkillScope, t: (key: string) => string) => t(`skills.scope.${scope}`)
export const skillCategory = (skill: Pick<SkillSummary, 'category'>) => skill.category?.trim() || 'general'
export const skillCategoryLabel = (category: string, t: (key: string) => string) => {
  const n = category.trim() || 'general'
  return SKILL_CATEGORIES.includes(n as typeof SKILL_CATEGORIES[number]) ? t(`skills.category.${n}`) : n
}
export const skillFilePath = (scope: SkillScopeInfo | undefined, name: string) => scope?.path ? `${scope.path.replace(/[\\/]+$/, '')}/${name}/SKILL.md` : ''
const isValidSkillName = (name: string) => SKILL_NAME_RE.test(name) && new TextEncoder().encode(name).length <= 240
const parseAgentKeys = (agentField?: string): VisibleAgentKey[] => {
  const allowed = new Set<string>(SKILL_AGENTS.map((a) => a.key))
  return [...new Set((agentField || '').split(/[,;\s]+/).filter((part): part is VisibleAgentKey => allowed.has(part)))]
}

function updateSkillConfigContent(content: string, name: string, description: string, agents: VisibleAgentKey[], category: string, capabilities: string[]) {
  const match = content.match(/^---\r?\n([\s\S]*?)\r?\n---(\r?\n?[\s\S]*)$/)
  if (!match) return content
  const nl = content.includes('\r\n') ? '\r\n' : '\n', seen = new Set<string>()
  const caps = [...new Set(capabilities.map((v) => v.trim()).filter(Boolean))]
  const reps: Record<string, string | null> = {
    name: `name: ${JSON.stringify(name)}`, description: `description: ${JSON.stringify(description)}`,
    category: `category: ${JSON.stringify(category.trim() || 'general')}`,
    capabilities: caps.length ? `capabilities: ${JSON.stringify(caps)}` : null,
    agent: agents.length ? `agent: ${JSON.stringify(agents.join(','))}` : null,
  }
  const lines = match[1].split(/\r?\n/), out: string[] = []
  for (let i = 0; i < lines.length; i++) {
    const key = lines[i].match(/^([A-Za-z_][A-Za-z0-9_-]*)\s*:/)?.[1]
    if (key && key in reps) {
      seen.add(key); if (reps[key]) out.push(reps[key]!)
      if (key === 'capabilities') while (i + 1 < lines.length && /^\s+/.test(lines[i + 1])) i++
      continue
    }
    out.push(lines[i])
  }
  if (!seen.has('name')) out.unshift(reps.name!)
  for (const key of ['description', 'category', 'capabilities', 'agent'] as const) if (!seen.has(key) && reps[key]) out.push(reps[key]!)
  return `---${nl}${out.join(nl)}${nl}---${match[2]}`
}

export function saveSkillWithRecovery(opts: {
  target: SkillCatalogTarget; document: SkillDocument; baseline: string; draft: string
  saveTarget: { scope: SkillScope; name: string }; resource: 'skill_document' | 'skill_config'; rebaseScope: string; rebaseID: string
}) {
  let baseRev = opts.document.revision, latestRev: string | undefined
  return saveWithRevisionRecovery({
    baseline: opts.baseline, draft: opts.draft, revision: opts.document.revision,
    save: (content, revision) => saveSkillDocument(opts.target, opts.document.scope, opts.document.name, content, opts.saveTarget, revision),
    loadLatest: async () => { const latest = await getSkillDocument(opts.target, opts.document.scope, opts.document.name); latestRev = latest.revision; return { value: latest.content, revision: latest.revision } },
    rebase: async (baseline, local, external) => {
      const merged = await rebaseTextWithRecovery({ resource: opts.resource, scope: opts.rebaseScope, id: opts.rebaseID, baseline: { revision: baseRev, value: baseline }, local: { revision: baseRev, value: local }, external: { revision: latestRev, value: external } })
      baseRev = latestRev || baseRev
      return merged
    },
  })
}

const PreviewRows = ({ rows }: { rows: Array<[string, string, boolean?]> }) => (
  <div className="grid gap-2 md:grid-cols-2">
    {rows.map(([label, value, wide]) => <div key={label} className={`rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2 ${wide ? 'md:col-span-2' : ''}`}>
      <div className="text-[10px] uppercase text-[var(--nova-text-faint)]">{label}</div>
      <div className="mt-1 truncate font-mono text-xs text-[var(--nova-text)]">{value}</div>
    </div>)}
  </div>
)

type MetadataPanelProps =
  | { mode: 'create'; target: SkillCatalogTarget; scopes: SkillScopeInfo[]; defaultScope: SkillScope; onCreated: (doc: SkillDocument) => void | Promise<void>; onAskAgent?: () => void }
  | { mode: 'config'; target: SkillCatalogTarget; document: SkillDocument; content: string; scopes: SkillScopeInfo[]; onUpdated: (doc: SkillDocument) => void; onIdentityChanged: (doc: SkillDocument) => void | Promise<void>; onCancel: () => void; onDelete: () => void }
interface ConfigDraft { id: string; updated_at?: string; content: string }
interface ConfigSaved { updated_at?: string; content: string; document: SkillDocument }

/** Unified Skill creation and metadata config panel; autosaves config edits while keeping rename/move explicit. */
export const SkillMetadataPanel = forwardRef<SkillConfigPanelHandle, MetadataPanelProps>(function SkillMetadataPanel(props, ref) {
  const { t } = useTranslation()
  const isConfig = props.mode === 'config', doc = isConfig ? props.document : undefined
  const nameId = useId(), descId = useId()
  const [name, setName] = useState(doc ? doc.name : '')
  const [scope, setScope] = useState<SkillScope>(doc ? doc.scope : (props.mode === 'create' ? props.defaultScope : 'user'))
  const [description, setDescription] = useState(doc ? doc.description : '')
  const [agents, setAgents] = useState<VisibleAgentKey[]>(() => doc ? parseAgentKeys(doc.agent) : ['ide'])
  const [category, setCategory] = useState(doc ? (doc.category || 'general') : 'general')
  const [capabilities, setCapabilities] = useState<string[]>(() => doc ? [...(doc.capabilities || [])] : [])
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const trimmedName = name.trim(), trimmedDesc = description.trim()
  const invalidName = trimmedName !== '' && !isValidSkillName(trimmedName)
  const targetName = trimmedName || (doc ? doc.name : t('skills.create.namePlaceholder'))
  const targetPath = skillFilePath(props.scopes.find((s) => s.scope === scope), targetName)
  const targetWritable = props.scopes.some((s) => s.scope === scope)
  const identityChanged = Boolean(doc && (trimmedName !== doc.name || scope !== doc.scope))
  const normCategory = category.trim() || 'general'
  const categories = SKILL_CATEGORIES.includes(normCategory as typeof SKILL_CATEGORIES[number]) ? SKILL_CATEGORIES : [...SKILL_CATEGORIES, normCategory]
  const writingWorkflow = capabilities.includes(WRITING_WORKFLOW)

  const configContent = useMemo(() => isConfig ? updateSkillConfigContent(props.content, props.document.name, trimmedDesc, agents, category, capabilities) : '', [agents, capabilities, category, isConfig, isConfig ? props.content : '', isConfig ? props.document.name : '', trimmedDesc])
  const configDraft = useMemo<ConfigDraft | null>(() => doc ? { id: `${doc.scope}:${doc.name}:config`, updated_at: doc.revision, content: configContent } : null, [configContent, doc?.name, doc?.revision, doc?.scope])
  const configBaseline = useMemo<ConfigDraft | null>(() => isConfig ? { id: `${props.document.scope}:${props.document.name}:config`, updated_at: props.document.revision, content: props.content } : null, [isConfig, isConfig ? props.content : '', isConfig ? props.document.name : '', isConfig ? props.document.revision : '', isConfig ? props.document.scope : ''])

  const autosave = useAutoSave<ConfigDraft, ConfigDraft, ConfigSaved>({
    draft: configDraft, baseline: configBaseline, active: Boolean(doc?.editable && !identityChanged),
    scopeKey: `${skillCatalogTargetKey(props.target)}\u0000${configDraft?.id || ''}`, valid: Boolean(trimmedDesc),
    baselineFromSaved: (saved, submitted) => ({ ...submitted, content: saved.content, updated_at: saved.updated_at }), signature: (v) => v.content || '',
    save: async (_id, payload, baseRev) => { const saved = await saveSkillDocument(props.target, doc!.scope, doc!.name, payload.content, undefined, baseRev); return { content: saved.content, document: saved, updated_at: saved.revision } },
    rebase: { kind: 'text', resource: 'skill_config', scope: doc?.scope || 'user', loadLatest: async (sub) => { const latest = await getSkillDocument(props.target, doc!.scope, doc!.name); return { value: { ...sub, content: latest.content, updated_at: latest.revision }, revision: latest.revision } } },
    onSaved: (saved) => { if (isConfig) props.onUpdated(saved.document) },
  })

  const flush = useCallback(async (force = false) => {
    if (!isConfig || identityChanged) return true
    try { const p = autosave.flushPending(); if (p) await p; else if (force || autosave.status === 'error') await autosave.saveNow('manual'); return true }
    catch (e) { setError(e instanceof Error ? e.message : String(e)); return false }
  }, [autosave.flushPending, autosave.saveNow, autosave.status, identityChanged, isConfig])
  useImperativeHandle(ref, () => ({ flush: () => flush(false) }), [flush])

  const submit = async () => {
    if (!isValidSkillName(trimmedName)) { setError(t('skills.create.invalidName')); return }
    if (isConfig && (!doc?.editable || !identityChanged)) return
    if (isConfig && !targetWritable) { setError(t('skills.config.scopeRequired')); return }
    if (isConfig && !trimmedDesc) { setError(t('skills.config.descriptionRequired')); return }
    setSaving(true); setError(null)
    try {
      if (props.mode === 'create') await props.onCreated(await createSkill(props.target, scope, trimmedName, trimmedDesc, agents, { category, capabilities }))
      else await props.onIdentityChanged(await saveSkillWithRecovery({ target: props.target, document: props.document, baseline: props.content, draft: updateSkillConfigContent(props.content, trimmedName, trimmedDesc, agents, category, capabilities), saveTarget: { scope, name: trimmedName }, resource: 'skill_config', rebaseScope: props.document.scope, rebaseID: `${props.document.scope}:${props.document.name}:identity` }))
    } catch (e) { setError(e instanceof Error ? e.message : String(e)) } finally { setSaving(false) }
  }

  const sectionCls = 'flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5'
  const basePreview: Array<[string, string, boolean?]> = [[t('skills.create.preview.command'), `/${targetName}`], [t('skills.create.preview.scope'), scopeLabel(scope, t)]]
  const pathPreview: [string, string, boolean] = [t('skills.create.preview.path'), targetPath || t('skills.agent.pathFallback'), true]

  return (
    <div className="min-h-0 flex-1 overflow-y-auto"><div className="mx-auto flex w-full min-w-0 max-w-5xl flex-col gap-5 px-4 py-5 sm:px-6">
      <section className="border-b border-[var(--nova-border)] pb-4"><div className="flex items-center gap-3">
        <div className="flex h-9 w-9 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]">{isConfig ? <Settings2 className="h-4 w-4 text-[var(--nova-text-muted)]" /> : <Plus className="h-4 w-4 text-[var(--nova-text-muted)]" />}</div>
        <div className="min-w-0 flex-1"><h1 className="truncate text-sm font-semibold">{t(isConfig ? 'skills.config.title' : 'skills.create.title')}</h1><div className="mt-1 text-[11px] text-[var(--nova-text-faint)]">{t(isConfig ? 'skills.config.subtitle' : 'skills.create.subtitle')}</div></div>
        {isConfig && !identityChanged && <AutosaveStatusIndicator status={autosave.status} error={autosave.error} onRetry={autosave.retry} />}
      </div></section>
      {error && <InlineErrorNotice message={error} title={t('skills.error')} />}
      {!isConfig && props.scopes.length === 0 ? (
        <EmptyState variant="compact" icon={FileCode2} title={t('skills.create.noWritableScope')} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-faint)]" />
      ) : <>
        <section className={sectionCls}>
          <FormSectionHeader icon={FileCode2} title={t('skills.create.section.identity')} />
          <div className="grid gap-3 md:grid-cols-2">
            <FieldSet className="min-w-0 gap-1.5 text-xs">
              <FieldLegend variant="label" className="mb-0 text-[11px] font-normal text-muted-foreground">{t('skills.create.scope')}</FieldLegend>
              <ToggleGroup type="single" value={scope} onValueChange={(v) => { if (v) setScope(v as SkillScope) }} variant="outline" size="sm" spacing={1} aria-label={t('skills.create.scope')} className="w-full">
                {props.scopes.map((item) => <ToggleGroupItem key={item.scope} value={item.scope} className={`nova-nav-item h-8 min-w-0 flex-1 rounded-[var(--nova-radius)] ${scope === item.scope ? 'is-active' : 'bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]'}`}>{scopeLabel(item.scope, t)}</ToggleGroupItem>)}
              </ToggleGroup>
            </FieldSet>
            <FormField htmlFor={nameId} label={t('skills.create.name')} description={invalidName ? undefined : t('skills.create.nameHint')} error={invalidName ? t('skills.create.invalidName') : undefined}>
              <Input id={nameId} value={name} onChange={(e) => setName(e.target.value)} aria-invalid={invalidName} placeholder={t('skills.create.namePlaceholder')} className="nova-field h-8 w-full rounded-[var(--nova-radius)] border px-2.5 font-mono outline-none aria-invalid:border-[var(--nova-danger)]" />
            </FormField>
          </div>
          {isConfig && <PreviewRows rows={[...basePreview, pathPreview]} />}
          <FormField htmlFor={descId} label={t('skills.create.description')} description={!isConfig || trimmedDesc ? t('skills.create.descriptionHint') : undefined} error={isConfig && !trimmedDesc ? t('skills.config.descriptionRequired') : undefined}>
            <Input id={descId} value={description} onChange={(e) => setDescription(e.target.value)} aria-invalid={isConfig && !trimmedDesc} placeholder={t('skills.create.descriptionPlaceholder')} className="nova-field h-8 w-full rounded-[var(--nova-radius)] border px-2.5 outline-none" />
          </FormField>
        </section>

        <section className={sectionCls}>
          <FormSectionHeader icon={Tags} title={t('skills.create.section.classification')} />
          <div className="grid gap-3 md:grid-cols-2">
            <label className="flex min-w-0 flex-col gap-1.5 text-xs text-[var(--nova-text-muted)]">
              <span className="font-medium text-[var(--nova-text)]">{t('skills.category.label')}</span>
              <Select value={normCategory} onValueChange={setCategory}>
                <SelectTrigger aria-label={t('skills.category.label')} className="w-full border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs"><SelectValue /></SelectTrigger>
                <SelectContent className="border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text)]">{categories.map((v) => <SelectItem key={v} value={v} className="text-xs">{skillCategoryLabel(v, t)}</SelectItem>)}</SelectContent>
              </Select>
              <span className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('skills.category.hint')}</span>
            </label>
            <div className="flex min-w-0 flex-col gap-1.5">
              <span className="text-xs font-medium text-[var(--nova-text)]">{t('skills.capabilities.label')}</span>
              <label className="flex min-h-9 cursor-pointer items-center justify-between gap-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
                <span className="min-w-0"><span className="block text-xs text-[var(--nova-text)]">{t('skills.capabilities.writingWorkflow')}</span><span className="mt-0.5 block text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('skills.capabilities.writingWorkflowHint')}</span></span>
                <Switch checked={writingWorkflow} onCheckedChange={(c) => setCapabilities(c ? [...new Set([...capabilities, WRITING_WORKFLOW])] : capabilities.filter((v) => v !== WRITING_WORKFLOW))} aria-label={t('skills.capabilities.writingWorkflow')} className="shrink-0" />
              </label>
            </div>
          </div>
        </section>

        <section className={sectionCls}>
          <FormSectionHeader icon={Bot} title={t('skills.create.section.agents')} />
          <div className="flex flex-col gap-3">{AGENT_GROUPS.map((g) => <div key={g.group}>
            <div className="mb-1.5 text-[11px] font-medium text-[var(--nova-text-faint)]">{t(g.group)}</div>
            <div className="grid gap-2 md:grid-cols-2">{g.agents.map((a) => {
              const Icon = a.icon, checked = agents.includes(a.key)
              return <label key={a.key} className={`nova-nav-item flex min-h-14 cursor-pointer items-center gap-3 rounded-[var(--nova-radius)] border px-3 py-2 ${checked ? 'is-active border-[var(--nova-border)]' : 'border-transparent bg-[var(--nova-surface)] text-[var(--nova-text-muted)] hover:border-[var(--nova-border)]'}`}>
                <input type="checkbox" checked={checked} onChange={(e) => setAgents(e.target.checked ? (checked ? agents : [...agents, a.key]) : agents.filter((k) => k !== a.key))} className="h-3.5 w-3.5" />
                <Icon className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
                <span className="min-w-0"><span className="block truncate font-medium text-[var(--nova-text)]">{t(a.titleKey)}</span><span className="block truncate text-[11px] text-[var(--nova-text-faint)]">{t(a.subtitleKey)}</span></span>
              </label>
            })}</div>
          </div>)}</div>
          <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-[11px] leading-5 text-[var(--nova-text-faint)]">{agents.length === 0 ? t('skills.create.agentsAllHint') : t('skills.create.agentsHint')}</div>
        </section>

        {props.mode === 'create' ? (
          <section className="flex flex-col gap-3 pb-5">
            <FormSectionHeader icon={Sparkles} title={t('skills.create.section.preview')} />
            <PreviewRows rows={[...basePreview, [t('skills.create.preview.category'), skillCategoryLabel(category, t)], [t('skills.create.preview.writingWorkflow'), t(writingWorkflow ? 'common.yes' : 'common.no')], pathPreview, [t('skills.create.preview.agents'), agents.length > 0 ? agents.map((a) => t(AGENTS.find((i) => i.key === a)?.titleKey || a)).join(', ') : t('skills.create.preview.allAgents'), true]]} />
            <div className="flex flex-wrap gap-2">
              <Button type="button" size="sm" variant="secondary" onClick={() => void submit()} disabled={saving || !trimmedName || invalidName} className="nova-nav-item h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-active)] px-3">{saving ? <Loader2 data-icon="inline-start" className="animate-spin" /> : <Plus data-icon="inline-start" />}{t('skills.create.submit')}</Button>
              {props.onAskAgent && <Button type="button" size="sm" variant="outline" onClick={props.onAskAgent} className="nova-nav-item h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3"><Bot data-icon="inline-start" />{t('skills.create.askAgent')}</Button>}
            </div>
          </section>
        ) : (
          <section className="flex flex-wrap items-center gap-2 pb-5">
            {identityChanged && <>
              <Button type="button" size="sm" variant="secondary" onClick={() => void submit()} disabled={saving || !trimmedName || invalidName || !trimmedDesc || !targetWritable} className="nova-nav-item h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-active)] px-3">{saving && <Loader2 data-icon="inline-start" className="animate-spin" />}{t('skills.config.applyIdentity')}</Button>
              <span className="text-[11px] text-[var(--nova-warning)]">{t('skills.config.identityHint')}</span>
            </>}
            <Button type="button" size="sm" variant="outline" onClick={async () => { if (await flush()) props.onCancel() }} className="nova-nav-item h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3">{t('common.cancel')}</Button>
            <Button type="button" size="sm" variant="destructive" onClick={props.onDelete} disabled={saving} className="nova-nav-item ml-auto h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] px-3"><Trash2 data-icon="inline-start" />{t('skills.delete.action')}</Button>
          </section>
        )}
      </>}
    </div></div>
  )
})

/** Browses skills and updates library preferences while SkillsView owns document editing. */
export function SkillLibrary({ target, snapshot, loading, onSelect, onChanged }: {
  target: SkillCatalogTarget; snapshot: SkillSnapshot; loading: boolean; onSelect: (key: string) => void; onChanged: () => Promise<void>
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const [status, setStatus] = useState('all')
  const [source, setSource] = useState('all')
  const [category, setCategory] = useState('all')
  const [view, setView] = useState('grid')
  const [pending, setPending] = useState<string | null>(null)
  const [installations, setInstallations] = useState<Installation[]>([])
  const [exporting, setExporting] = useState<LocalRef[]>()
  const hasFilters = query.trim() !== '' || status !== 'all' || source !== 'all' || category !== 'all'
  const categories = useMemo(() => [...new Set(snapshot.skills.map(skillCategory))].sort(), [snapshot.skills])

  useEffect(() => {
    let active = true
    void exchange<Installation[]>('/installations').then((items) => { if (active) setInstallations(items) }).catch(() => { if (active) toast.error(t('market.errors.operationFailed')) })
    return () => { active = false }
  }, [snapshot, t])

  const sources = useMemo(() => {
    const result = new Map<string, Installation>()
    for (const item of installations) {
      if (item.tracking !== 'tracked') continue
      for (const b of item.bindings) {
        if (b.local.kind !== 'skill' || (b.local.project_id && (target.kind !== 'project' || b.local.project_id !== target.projectId))) continue
        result.set(`${b.local.scope}:${b.local.id}`, item)
      }
    }
    return result
  }, [installations, target])

  const filtered = useMemo(() => snapshot.skills.filter((skill) => {
    const enabled = skill.active && skill.enabled !== false
    if ((status === 'enabled' && !enabled) || (status === 'disabled' && enabled)) return false
    if ((source === 'remote' && !sources.has(keyOf(skill))) || (source === 'denova' && skill.scope === 'shared') || (source === 'shared' && skill.scope !== 'shared')) return false
    if (category !== 'all' && skillCategory(skill) !== category) return false
    return `${skill.name} ${skill.description}`.toLocaleLowerCase().includes(query.trim().toLocaleLowerCase())
  }), [category, query, snapshot.skills, source, sources, status])

  const preference = async (id: string, change: SkillPreferenceChange) => {
    setPending(id)
    try { await setSkillPreference(target, change); await onChanged() }
    catch (e) { toast.error(e instanceof Error ? e.message : t('skills.library.preferenceFailed')) } finally { setPending(null) }
  }

  const sections = [{ id: 'denova', label: t('skills.library.denova'), skills: filtered.filter((s) => s.scope !== 'shared') }, { id: 'shared', label: t('skills.library.shared'), skills: filtered.filter((s) => s.scope === 'shared') }]

  return (
    <div className="h-full min-h-0 overflow-y-auto" data-testid="skill-library">
      <div className="mx-auto flex w-full min-w-0 max-w-[1600px] flex-col gap-6 p-4 sm:p-6">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-3"><h1 className="text-xl font-semibold tracking-tight">{t('skills.library.title')}</h1><Badge variant="outline">{snapshot.skills.length}</Badge></div>
          <Button variant="outline" size="sm" disabled={loading || snapshot.skills.length === 0} onClick={() => setExporting(snapshot.skills.map((s) => ({ kind: 'skill', scope: s.scope, id: s.name, project_id: s.scope === 'workspace' && target.kind === 'project' ? target.projectId : undefined })))}><Upload data-icon="inline-start" />{t('skills.library.export')}</Button>
        </div>
        <div className="@container flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-3">
            <InputGroup className="min-w-0 flex-1 basis-64"><InputGroupAddon><Search /></InputGroupAddon><InputGroupInput value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('skills.library.search')} aria-label={t('skills.searchPlaceholder')} /></InputGroup>
            <ToggleGroup type="single" value={status} onValueChange={(v) => v && setStatus(v)} variant="outline" size="sm" spacing={0} aria-label={t('skills.library.statusFilter')}>
              {['all', 'enabled', 'disabled'].map((i) => <ToggleGroupItem key={i} value={i}>{t(`skills.library.${i}`)}</ToggleGroupItem>)}
            </ToggleGroup>
            <div className="ml-auto flex flex-wrap items-center gap-2">
              <Button variant="outline" size="sm" onClick={() => openResourceDestination({ section: 'discover' })}><Store data-icon="inline-start" />{t('market.title')}</Button>
              <ToggleGroup type="single" value={view} onValueChange={(v) => v && setView(v)} variant="outline" size="sm" spacing={0} aria-label={t('skills.library.layout')}>
                <ToggleGroupItem value="grid" aria-label={t('skills.library.grid')}><LayoutGrid /></ToggleGroupItem>
                <ToggleGroupItem value="list" aria-label={t('skills.library.list')}><List /></ToggleGroupItem>
              </ToggleGroup>
            </div>
          </div>
          <div className="flex flex-col gap-3 @3xl:flex-row @3xl:items-center @3xl:gap-4">
            <ToggleGroup type="single" value={source} onValueChange={(v) => v && setSource(v)} size="sm" aria-label={t('skills.library.sourceFilter')} className="max-w-full flex-wrap @3xl:shrink-0">
              {['all', 'denova', 'shared', 'remote'].map((i) => <ToggleGroupItem key={i} value={i}>{t(`skills.library.${i}`)}</ToggleGroupItem>)}
            </ToggleGroup>
            {categories.length > 1 && <>
              <Separator className="@3xl:hidden" /><Separator orientation="vertical" className="my-1 hidden @3xl:block" />
              <ToggleGroup type="single" value={category} onValueChange={(v) => setCategory(v || 'all')} size="sm" aria-label={t('skills.category.filter')} className="min-w-0 max-w-full flex-wrap">
                {categories.map((i) => <ToggleGroupItem key={i} value={i}>{skillCategoryLabel(i, t)}</ToggleGroupItem>)}
              </ToggleGroup>
            </>}
          </div>
        </div>
        {!loading && hasFilters && filtered.length === 0 && <p role="status" className="text-sm text-muted-foreground">{t('skills.library.noMatches')}</p>}
        {loading && snapshot.skills.length === 0 ? (
          <div className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,280px),1fr))] gap-4" aria-label={t('skills.loading')}>{[0, 1, 2, 3, 4, 5].map((i) => <Skeleton key={i} className="h-44 rounded-xl" />)}</div>
        ) : sections.map((section) => {
          const shared = section.id === 'shared'
          if ((hasFilters && section.skills.length === 0) || (source === 'denova' && shared) || (source === 'shared' && !shared) || (source === 'remote' && shared)) return null
          return <section key={section.id} className="flex min-w-0 flex-col gap-3" aria-label={section.label}>
            <div className="flex flex-wrap items-center justify-between gap-3 border-b pb-3">
              <div className="flex min-w-0 flex-col gap-1">
                <div className="flex items-center gap-2">{shared ? <Globe className="size-4 text-muted-foreground" /> : <Sparkles className="size-4 text-muted-foreground" />}<h2 className="text-sm font-medium">{section.label}</h2><span className="text-xs text-muted-foreground">{section.skills.length}</span></div>
                {shared && <p className="text-xs leading-relaxed text-muted-foreground">{t('skills.library.sharedHint')}</p>}
              </div>
              {shared && <label className="flex cursor-pointer items-center gap-3 text-xs">{t('skills.library.useShared')}<Switch checked={snapshot.shared_enabled ?? false} disabled={Boolean(pending)} onCheckedChange={(c) => void preference('shared', { shared_enabled: c })} aria-label={t('skills.library.useShared')} /></label>}
            </div>
            {section.skills.length === 0 ? (
              <Empty className="py-8"><EmptyHeader><EmptyMedia variant="icon">{shared ? <Globe /> : <Search />}</EmptyMedia><EmptyTitle>{t('skills.library.noMatches')}</EmptyTitle><EmptyDescription>{t(shared ? 'skills.library.sharedEmpty' : 'skills.library.emptyHint')}</EmptyDescription></EmptyHeader></Empty>
            ) : <div className={cn('grid gap-3', view === 'grid' ? 'grid-cols-[repeat(auto-fill,minmax(min(100%,280px),1fr))]' : 'grid-cols-1')}>
              {section.skills.map((skill) => {
                const key = keyOf(skill), enabled = skill.active && skill.enabled !== false, remote = sources.get(key)
                return <Card key={key} size="sm" data-testid={`skill-card-${key}`} className="min-w-0 cursor-pointer transition-shadow hover:ring-foreground/25 focus-within:ring-ring" onClick={() => onSelect(key)}>
                  <CardHeader>
                    <CardTitle className="min-w-0"><button type="button" className="flex w-full min-w-0 items-center gap-2 text-left outline-none" onClick={(e) => { e.stopPropagation(); onSelect(key) }}><span aria-hidden className={cn('size-2 shrink-0 rounded-full', enabled ? 'bg-[var(--nova-success)]' : 'bg-muted-foreground/30')} /><span className="truncate" title={skill.name}>{skill.name}</span></button></CardTitle>
                    <CardAction onClick={(e) => e.stopPropagation()}><Switch size="sm" checked={enabled} disabled={Boolean(pending) || !skill.active || (shared && !snapshot.shared_enabled)} onCheckedChange={(c) => void preference(key, { scope: skill.scope, name: skill.name, enabled: c })} aria-label={t('skills.library.enableSkill', { name: skill.name })} /></CardAction>
                    <CardDescription className="line-clamp-2 min-h-10 break-words" title={skill.description}>{skill.description}</CardDescription>
                  </CardHeader>
                  <CardContent className="flex flex-1 flex-wrap items-start gap-1.5">
                    <Badge variant="secondary">{skillCategoryLabel(skillCategory(skill), t)}</Badge>
                    {!skill.active && (!shared || snapshot.shared_enabled) && <Badge variant="outline">{t('skills.shadowed')}</Badge>}
                    {remote && <Badge variant="outline">{t(`market.states.${remote.local_state || 'unchanged'}`)}</Badge>}
                  </CardContent>
                  <CardFooter className="flex flex-wrap justify-between gap-x-3 gap-y-2" onClick={(e) => e.stopPropagation()}>
                    <span className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground" title={remote?.source.url || skill.path}>{remote ? <Globe className="size-3.5 shrink-0" /> : <Folder className="size-3.5 shrink-0" />}{scopeLabel(skill.scope, t)}{remote && <> · {t('skills.library.remote')}</>}</span>
                    {remote && <Button size="sm" variant="ghost" onClick={() => openResourceDestination({ section: 'acquired', installationID: remote.installation_id })}>{t('market.acquired.sourceActions')}</Button>}
                  </CardFooter>
                </Card>
              })}
            </div>}
          </section>
        })}
        {exporting && <ExportDialog projectID={target.kind === 'project' ? target.projectId : undefined} initialResources={exporting} onClose={() => setExporting(undefined)} />}
      </div>
    </div>
  )
}

/** Skill library navigation composed from the shadcn Sidebar primitives. */
export function SkillListPanel({ snapshot, selectedKey, loading, mode, onLibrary, onCreate, onInstall, onSelect }: {
  snapshot: SkillSnapshot; selectedKey: string | null; loading: boolean; mode: SkillsMode
  onLibrary: () => void; onCreate: () => void; onInstall: () => void; onSelect: (key: string) => void
}) {
  const { t } = useTranslation()
  const [categoryFilter, setCategoryFilter] = useState('all')
  const [query, setQuery] = useState('')
  const [openScopes, setOpenScopes] = useState<Partial<Record<SkillScope, boolean>>>({})
  const selectedScope = snapshot.skills.find((s) => keyOf(s) === selectedKey)?.scope
  const selectingSkill = mode === 'editor' || mode === 'config'
  const revealSelected = useCallback((el: HTMLButtonElement | null) => { el?.scrollIntoView({ block: 'nearest' }) }, [])

  useEffect(() => { if (selectingSkill && selectedScope) { setQuery(''); setCategoryFilter('all'); setOpenScopes((cur) => ({ ...cur, [selectedScope]: true })) } }, [selectedKey, selectedScope, selectingSkill])

  const categories = useMemo(() => {
    const discovered = [...new Set(snapshot.skills.map(skillCategory))]
    return [...SKILL_CATEGORIES.filter((c) => discovered.includes(c)), ...discovered.filter((c) => !SKILL_CATEGORIES.includes(c as typeof SKILL_CATEGORIES[number])).sort()]
  }, [snapshot.skills])
  useEffect(() => { if (categoryFilter !== 'all' && !categories.includes(categoryFilter)) setCategoryFilter('all') }, [categories, categoryFilter])

  const searchWords = useMemo(() => query.trim().toLocaleLowerCase().split(/\s+/).filter(Boolean), [query])
  const visibleSkills = useMemo(() => snapshot.skills.filter((skill) => {
    if (categoryFilter !== 'all' && skillCategory(skill) !== categoryFilter) return false
    if (searchWords.length === 0) return true
    const text = `${skill.name}\n${skill.description}\n${skillCategoryLabel(skillCategory(skill), t)}`.toLocaleLowerCase()
    return searchWords.every((w) => text.includes(w))
  }), [categoryFilter, searchWords, snapshot.skills, t])

  const sections = useMemo(() => SKILL_SCOPES.map((scope) => ({
    scope, scopeInfo: snapshot.scopes.find((i) => i.scope === scope), skills: visibleSkills.filter((s) => s.scope === scope),
  })).filter((s) => (searchWords.length === 0 && categoryFilter === 'all') || s.skills.length > 0), [categoryFilter, searchWords.length, snapshot.scopes, visibleSkills])

  return (
    <EmbeddedSidebar>
      <SidebarHeader className="gap-3 p-3">
        <div className="grid grid-cols-2 gap-2">
          <Button type="button" size="sm" variant={mode === 'create' ? 'secondary' : 'default'} aria-pressed={mode === 'create'} onClick={onCreate}><Plus data-icon="inline-start" />{t('skills.create.newButton')}</Button>
          <Button type="button" size="sm" variant={mode === 'install' ? 'secondary' : 'outline'} aria-pressed={mode === 'install'} onClick={onInstall}><Download data-icon="inline-start" />{t('skills.install.action')}</Button>
        </div>
        <SidebarMenu><SidebarMenuItem>
          <SidebarMenuButton isActive={mode === 'library'} aria-current={mode === 'library' ? 'page' : undefined} onClick={onLibrary}><LayoutGrid aria-hidden="true" /><span>{t('skills.library.title')}</span></SidebarMenuButton>
          <SidebarMenuBadge>{snapshot.skills.length}</SidebarMenuBadge>
        </SidebarMenuItem></SidebarMenu>
        <InputGroup className="h-auto">
          <InputGroupAddon><Search aria-hidden="true" /></InputGroupAddon>
          <InputGroupInput value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('skills.searchPlaceholder')} aria-label={t('skills.searchPlaceholder')} />
          <InputGroupAddon align="inline-end" className="py-0.5">
            <DropdownMenu>
              <DropdownMenuTrigger asChild><InputGroupButton type="button" variant={categoryFilter === 'all' ? 'ghost' : 'secondary'} aria-label={t('skills.category.filter')} title={categoryFilter === 'all' ? t('skills.category.all') : skillCategoryLabel(categoryFilter, t)}><ListFilter aria-hidden="true" /></InputGroupButton></DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-max max-w-(--radix-dropdown-menu-content-available-width)"><DropdownMenuGroup>
                <DropdownMenuCheckboxItem checked={categoryFilter === 'all'} onSelect={() => setCategoryFilter('all')}>{t('skills.category.all')}</DropdownMenuCheckboxItem>
                {categories.map((c) => <DropdownMenuCheckboxItem key={c} checked={categoryFilter === c} onSelect={() => setCategoryFilter(c)}><span className="min-w-0 break-words">{skillCategoryLabel(c, t)}</span></DropdownMenuCheckboxItem>)}
              </DropdownMenuGroup></DropdownMenuContent>
            </DropdownMenu>
          </InputGroupAddon>
        </InputGroup>
      </SidebarHeader>
      <SidebarSeparator />
      <SidebarContent>
        {loading && snapshot.skills.length === 0 ? (
          <SidebarGroup><SidebarGroupLabel>{t('skills.loading')}</SidebarGroupLabel><SidebarGroupContent><SidebarMenu>{Array.from({ length: 6 }, (_, i) => <SidebarMenuItem key={i}><SidebarMenuSkeleton showIcon /></SidebarMenuItem>)}</SidebarMenu></SidebarGroupContent></SidebarGroup>
        ) : visibleSkills.length === 0 ? (
          <EmptyState variant="compact" title={searchWords.length > 0 ? t('common.searchNoResults') : categoryFilter === 'all' ? t('skills.empty') : t('skills.category.empty')} className="p-4 text-muted-foreground" />
        ) : sections.map(({ scope, scopeInfo, skills }) => {
          const open = openScopes[scope] ?? skills.length > 0, label = scopeLabel(scope, t)
          return <Collapsible key={scope} open={open} onOpenChange={(next) => setOpenScopes((cur) => ({ ...cur, [scope]: next }))}>
            <SidebarGroup className="py-1">
              <SidebarGroupLabel asChild title={scopeInfo?.path} className="gap-2">
                <CollapsibleTrigger aria-label={`${open ? t('common.collapse') : t('common.expand')}${label}`} aria-expanded={open}>
                  <ChevronDown className={cn('transition-transform', !open && '-rotate-90')} aria-hidden="true" />
                  <span className="min-w-0 flex-1 truncate">{label}</span>
                  <span className="text-sidebar-foreground/50">{skills.length}</span>
                  <span className="text-sidebar-foreground/50">{scopeInfo?.writable ? t('skills.scope.editable') : t('skills.scope.readonly')}</span>
                </CollapsibleTrigger>
              </SidebarGroupLabel>
              <CollapsibleContent><SidebarGroupContent><SidebarMenu>
                {skills.map((skill) => {
                  const key = keyOf(skill), active = selectingSkill && selectedKey === key
                  return <SidebarMenuItem key={key}>
                    <SidebarMenuButton type="button" size="lg" isActive={active} aria-current={active ? 'page' : undefined} ref={active ? revealSelected : undefined} className={cn((!skill.active || skill.enabled === false) && 'pr-20')} onClick={() => onSelect(key)}>
                      <FileText aria-hidden="true" />
                      <div className="grid min-w-0 flex-1 gap-0.5"><span className="truncate font-mono text-xs text-sidebar-foreground">/{skill.name}</span><span className="truncate text-[11px] text-sidebar-foreground/60">{skill.description || skillCategoryLabel(skillCategory(skill), t)}</span></div>
                    </SidebarMenuButton>
                    {(!skill.active || skill.enabled === false) && <SidebarMenuBadge>{t(skill.enabled === false ? 'skills.library.disabled' : 'skills.shadowed')}</SidebarMenuBadge>}
                  </SidebarMenuItem>
                })}
              </SidebarMenu></SidebarGroupContent></CollapsibleContent>
            </SidebarGroup>
          </Collapsible>
        })}
      </SidebarContent>
    </EmbeddedSidebar>
  )
}
