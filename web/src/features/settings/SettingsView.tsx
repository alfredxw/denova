import { useCallback, useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { List, Search, Settings as SettingsIcon, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { LoadingState } from '@/components/common/LoadingState'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { AdaptiveSurface } from '@/components/layout/adaptive-surface'
import { FeaturePageShell } from '@/components/layout/feature-page-shell'
import { MobileWorkspaceHeader } from '@/components/layout/mobile-workspace-header'
import { SectionedNavigation, type SectionedNavigationGroup } from '@/components/navigation/sectioned-navigation'
import { Button } from '@/components/ui/button'
import { Empty, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput } from '@/components/ui/input-group'
import { SidebarHeader } from '@/components/ui/sidebar'
import { SETTINGS_SECTION_EVENT, takeSettingsSection, type SettingsSectionRequest } from '@/features/onboarding/events'
import { useIsMobile } from '@/hooks/useIsMobile'
import { withErrorLogID } from '@/lib/api-client'
import { SettingsSections } from './SettingsSections'
import { GLOBAL_SETTINGS_TARGET, settingsQueryOptions } from './query'
import { SettingsPageVisibility } from './settings-primitives'
import { SETTINGS_SECTIONS, type SettingsFieldRequest, type SettingsSectionId } from './settings-sections'
import { useLayeredSettingsDraft } from './use-layered-settings-draft'

const DEBUG_FIELD_KEYS = ['settings.debug.llmInputLog', 'settings.debug.traceCaptureLevel', 'settings.debug.traceExporter', 'settings.debug.traceRetentionRuns']
const NON_WIN_SHELL_KEYS = ['settings.agent.shellEnvironmentMode', 'settings.agent.shellEnvironmentShell', 'settings.agent.bashPath']

export function SettingsView({ visible = true }: { visible?: boolean }) {
  const { t } = useTranslation(), isMobile = useIsMobile(), contentRef = useRef<HTMLDivElement>(null)
  const { error: refreshError } = useQuery({ ...settingsQueryOptions(GLOBAL_SETTINGS_TARGET), enabled: visible, staleTime: 15_000, refetchOnWindowFocus: false })
  const { layered, draft, setDraft, error, autosaveStatus, autosaveError, saveNow } = useLayeredSettingsDraft({ target: GLOBAL_SETTINGS_TARGET, layer: 'user', sourcePrefix: 'settings-view' })
  const [activeSection, setActiveSection] = useState<SettingsSectionId>('general'), [fieldRequest, setFieldRequest] = useState<SettingsFieldRequest>(), [search, setSearch] = useState('')
  const ready = Boolean(layered), selectSection = useCallback((id: SettingsSectionId, fieldKey?: string) => setFieldRequest({ id, fieldKey }), [])

  useEffect(() => { if (refreshError) console.warn('[settings] failed to revalidate settings', refreshError) }, [refreshError])
  useEffect(() => {
    if (!visible || !ready) return
    const open = (id: unknown) => { const s = SETTINGS_SECTIONS.find(i => i.id === id); if (s) selectSection(s.id) }
    open(takeSettingsSection())
    const onReq = (e: Event) => { takeSettingsSection(); open((e as CustomEvent<SettingsSectionRequest>).detail?.section) }
    window.addEventListener(SETTINGS_SECTION_EVENT, onReq)
    return () => window.removeEventListener(SETTINGS_SECTION_EVENT, onReq)
  }, [visible, ready, selectSection])
  useEffect(() => {
    const c = contentRef.current; if (!visible || !ready || !fieldRequest || !c) return
    const frame = requestAnimationFrame(() => {
      const section = c.querySelector<HTMLElement>(`[data-settings-section="${fieldRequest.id}"]`)!
      const label = fieldRequest.fieldKey ? t(fieldRequest.fieldKey) : ''
      const target = label ? Array.from(section.querySelectorAll<HTMLElement>('label, [data-slot="field-title"]')).find(n => n.textContent?.trim() === label || n.querySelector(':scope > span')?.textContent?.trim() === label) : undefined
      c.scrollTo({ top: c.scrollTop + (target ?? section).getBoundingClientRect().top - c.getBoundingClientRect().top - 20 })
      if (target) { const cid = target.getAttribute('for'); ((cid ? document.getElementById(cid) : null) ?? target.querySelector<HTMLElement>('input, button, select, textarea') ?? target.closest('[data-slot="field"]')?.querySelector<HTMLElement>('input, button, select, textarea'))?.focus({ preventScroll: true }) }
      setFieldRequest(undefined)
    })
    return () => cancelAnimationFrame(frame)
  }, [visible, ready, fieldRequest, t])
  useEffect(() => {
    const c = contentRef.current; if (!visible || !ready || !c) return
    const sections = Array.from(c.querySelectorAll<HTMLElement>('[data-settings-section]')); let frame = 0
    const update = () => {
      frame = 0; const top = c.getBoundingClientRect().top + 48; let active = sections[0]
      for (const s of sections) { if (s.getBoundingClientRect().top > top) break; active = s }
      setActiveSection(active.dataset.settingsSection as SettingsSectionId)
    }
    const schedule = () => { if (!frame) frame = requestAnimationFrame(update) }
    c.addEventListener('scroll', schedule, { passive: true })
    const resize = new ResizeObserver(schedule); resize.observe(c); resize.observe(c.firstElementChild!); schedule()
    return () => { cancelAnimationFrame(frame); resize.disconnect(); c.removeEventListener('scroll', schedule) }
  }, [visible, ready])

  const title = t('settings.title'), actions = <AutosaveStatusIndicator status={autosaveStatus} error={autosaveError} onRetry={() => saveNow().catch(() => undefined)} />
  const navigation = layered && (
    <SettingsNavigation activeId={activeSection} search={search} onSearchChange={setSearch} onSelect={(id, fk) => { selectSection(id, fk); setSearch('') }} showDebug={layered.runtime?.dev_mode === true} goos={layered.runtime?.goos} />
  )
  return (
    <SettingsPageVisibility.Provider value={visible}>
      <FeaturePageShell icon={SettingsIcon} title={title} className="nova-settings-view"
        error={error || (refreshError ? withErrorLogID(t('settings.error.load'), refreshError) : null)} errorTitle={t(error ? 'settings.error.save' : 'settings.error.load')}
        onSaveShortcut={() => saveNow().catch(() => undefined)} actions={isMobile ? undefined : actions} topbarClassName={isMobile ? 'hidden' : undefined}>
        <AdaptiveSurface
          left={navigation ? { id: 'settings-nav', title: t('settings.categories'), side: 'right', icon: <List className="h-4 w-4" />, content: navigation, desktopClassName: 'min-h-0 border-r border-[var(--nova-border)]', mobileClassName: 'w-[min(86vw,340px)]' } : undefined}
          className="flex-1 text-xs" mainClassName="min-h-0 min-w-0"
          leftResize={{ layoutKey: 'nova-settings-navigation-layout', label: t('layout.resize.sidebar'), defaultSize: '224px', minSize: '200px', maxSize: '36%' }}>
          {({ openLeft, openPaneId }) => (
            <>
              {isMobile && visible && (
                <MobileWorkspaceHeader route="full">
                  <h2 className="nova-mobile-page-title min-w-0 flex-1 truncate text-center">{title}</h2>{actions}
                  <Button variant="ghost" size="icon" aria-label={t('settings.categories')} aria-haspopup="dialog" aria-expanded={openPaneId === 'settings-nav'} disabled={!navigation} onClick={openLeft}><List /></Button>
                </MobileWorkspaceHeader>
              )}
              {!layered ? <LoadingState label={t('common.loading')} className="min-h-0 flex-1" /> : (
                <div ref={contentRef} data-nova-settings-content="true" className="h-full min-h-0 overflow-y-auto overscroll-contain px-4 py-5 sm:px-6 [container-type:size]">
                  <SettingsSections layered={layered} draft={draft} setDraft={setDraft} fieldRequest={fieldRequest} onSelectSection={selectSection} onSave={saveNow} />
                </div>
              )}
            </>
          )}
        </AdaptiveSurface>
      </FeaturePageShell>
    </SettingsPageVisibility.Provider>
  )
}

function SettingsNavigation({ activeId, search, onSearchChange, onSelect, showDebug, goos }: {
  activeId: SettingsSectionId; search: string; onSearchChange: (v: string) => void; onSelect: (id: SettingsSectionId, fieldKey?: string) => void; showDebug: boolean; goos?: string
}) {
  const { t } = useTranslation(), q = search.trim().toLocaleLowerCase(), matches = (s: string) => s.toLocaleLowerCase().includes(q)
  const results = SETTINGS_SECTIONS.flatMap(section => {
    const title = t(section.titleKey)
    if (!q || matches(title)) return [{ id: section.id as string, section, title, fieldKey: '' }]
    const keys = section.id === 'advanced' && showDebug ? [...section.fieldKeys, ...DEBUG_FIELD_KEYS] : section.fieldKeys
    return keys.filter(k => !(goos === 'windows' && NON_WIN_SHELL_KEYS.includes(k)) && matches(t(k))).map(key => ({ id: `${section.id}:${key}`, section, title: t(key), fieldKey: key }))
  })
  const groupMap = new Map<string, SectionedNavigationGroup>()
  for (const r of results) {
    const g = groupMap.get(r.section.group) ?? groupMap.set(r.section.group, { id: r.section.group, title: t(`settings.group.${r.section.group}`), items: [] }).get(r.section.group)!
    g.items.push({ id: r.id, title: r.title, description: r.fieldKey ? t(r.section.titleKey) : undefined, icon: r.section.icon })
  }
  return (
    <SectionedNavigation groups={[...groupMap.values()]} activeId={activeId} onSelect={id => { const r = results.find(i => i.id === id)!; onSelect(r.section.id, r.fieldKey) }}
      header={<SidebarHeader><InputGroup><InputGroupAddon><Search aria-hidden="true" /></InputGroupAddon><InputGroupInput value={search} placeholder={t('settings.search.placeholder')} aria-label={t('settings.search.placeholder')} onChange={e => onSearchChange(e.target.value)} />{search && <InputGroupAddon align="inline-end"><InputGroupButton aria-label={t('settings.search.clear')} onClick={() => onSearchChange('')}><X /></InputGroupButton></InputGroupAddon>}</InputGroup></SidebarHeader>}
      emptyState={<Empty><EmptyHeader><EmptyTitle>{t('settings.search.empty')}</EmptyTitle></EmptyHeader></Empty>} />
  )
}
