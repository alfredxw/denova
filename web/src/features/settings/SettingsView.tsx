import { useCallback, useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Search, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { LoadingState } from '@/components/common/LoadingState'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { SectionedNavigation, type SectionedNavigationGroup } from '@/components/navigation/sectioned-navigation'
import { Empty, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput } from '@/components/ui/input-group'
import { SidebarHeader } from '@/components/ui/sidebar'
import { SETTINGS_SECTION_EVENT, takeSettingsSection, type SettingsSectionRequest } from '@/features/onboarding/events'
import { withErrorLogID } from '@/lib/api-client'
import { SettingsPageFrame } from './SettingsPageFrame'
import { SettingsSections } from './SettingsSections'
import { GLOBAL_SETTINGS_TARGET, settingsQueryOptions } from './query'
import { SETTINGS_SECTIONS, type SettingsFieldRequest, type SettingsSectionId } from './settings-sections'
import { useLayeredSettingsDraft } from './use-layered-settings-draft'

const DEBUG_FIELD_KEYS = ['settings.debug.llmInputLog', 'settings.debug.traceCaptureLevel', 'settings.debug.traceExporter', 'settings.debug.traceRetentionRuns']
const NON_WIN_SHELL_KEYS = ['settings.agent.shellEnvironmentMode', 'settings.agent.shellEnvironmentShell', 'settings.agent.bashPath']

export function SettingsView({ visible = true }: { visible?: boolean }) {
  const { t } = useTranslation()
  const { error: refreshError } = useQuery({ ...settingsQueryOptions(GLOBAL_SETTINGS_TARGET), enabled: visible, staleTime: 0, refetchOnWindowFocus: 'always' })
  const { layered, draft, setDraft, error, autosaveStatus, autosaveError, saveNow } = useLayeredSettingsDraft({ target: GLOBAL_SETTINGS_TARGET, layer: 'user', sourcePrefix: 'settings-view' })
  const { contentRef, activeSection, fieldRequest, selectSection } = useSettingsNavigation(visible, Boolean(layered))
  const [search, setSearch] = useState('')
  const showDebug = layered?.runtime?.dev_mode === true
  useEffect(() => { if (refreshError) console.warn('[settings] failed to revalidate settings', refreshError) }, [refreshError])

  return (
    <SettingsPageFrame
      visible={visible}
      title={t('settings.title')}
      className="nova-settings-view"
      error={error || (refreshError ? withErrorLogID(t('settings.error.load'), refreshError) : null)}
      errorTitle={t(error ? 'settings.error.save' : 'settings.error.load')}
      navigation={layered ? (
        <SettingsNavigation activeId={activeSection} search={search} onSearchChange={setSearch}
          onSelect={(id, fieldKey) => { selectSection(id, fieldKey); setSearch('') }} showDebug={showDebug} goos={layered.runtime?.goos} />
      ) : undefined}
      onSaveShortcut={() => saveNow().catch(() => undefined)}
      actions={<AutosaveStatusIndicator status={autosaveStatus} error={autosaveError} onRetry={() => saveNow().catch(() => undefined)} />}
    >
      {!layered ? (
        <LoadingState label={t('common.loading')} className="min-h-0 flex-1" />
      ) : (
        <div ref={contentRef} data-nova-settings-content="true" className="h-full min-h-0 overflow-y-auto overscroll-contain px-4 py-5 sm:px-6 [container-type:size]">
          <SettingsSections layered={layered} draft={draft} setDraft={setDraft} fieldRequest={fieldRequest} onSelectSection={selectSection} onSave={saveNow} />
        </div>
      )}
    </SettingsPageFrame>
  )
}

function useSettingsNavigation(visible: boolean, ready: boolean) {
  const { t } = useTranslation()
  const contentRef = useRef<HTMLDivElement>(null)
  const [activeSection, setActiveSection] = useState<SettingsSectionId>('general')
  const [fieldRequest, setFieldRequest] = useState<SettingsFieldRequest>()
  const selectSection = useCallback((id: SettingsSectionId, fieldKey?: string) => setFieldRequest({ id, fieldKey }), [])

  useEffect(() => {
    if (!visible || !ready) return
    const openSection = (id: unknown) => { const s = SETTINGS_SECTIONS.find(item => item.id === id); if (s) selectSection(s.id) }
    openSection(takeSettingsSection())
    const onRequest = (event: Event) => { takeSettingsSection(); openSection((event as CustomEvent<SettingsSectionRequest>).detail?.section) }
    window.addEventListener(SETTINGS_SECTION_EVENT, onRequest)
    return () => window.removeEventListener(SETTINGS_SECTION_EVENT, onRequest)
  }, [visible, ready, selectSection])

  useEffect(() => {
    const container = contentRef.current
    if (!visible || !ready || !fieldRequest || !container) return
    const frame = requestAnimationFrame(() => {
      const section = container.querySelector<HTMLElement>(`[data-settings-section="${fieldRequest.id}"]`)!
      const label = fieldRequest.fieldKey ? t(fieldRequest.fieldKey) : ''
      const target = label ? Array.from(section.querySelectorAll<HTMLElement>('label, [data-slot="field-title"]'))
        .find(n => n.textContent?.trim() === label || n.querySelector(':scope > span')?.textContent?.trim() === label) : undefined
      container.scrollTo({ top: container.scrollTop + (target ?? section).getBoundingClientRect().top - container.getBoundingClientRect().top - 20 })
      if (target) {
        const controlID = target.getAttribute('for')
        const control = (controlID ? document.getElementById(controlID) : null)
          ?? target.querySelector<HTMLElement>('input, button, select, textarea')
          ?? target.closest('[data-slot="field"]')?.querySelector<HTMLElement>('input, button, select, textarea')
        control?.focus({ preventScroll: true })
      }
      setFieldRequest(undefined)
    })
    return () => cancelAnimationFrame(frame)
  }, [visible, ready, fieldRequest, t])

  useEffect(() => {
    const container = contentRef.current
    if (!visible || !ready || !container) return
    const sections = Array.from(container.querySelectorAll<HTMLElement>('[data-settings-section]'))
    let frame = 0
    const update = () => {
      frame = 0
      const top = container.getBoundingClientRect().top + 48
      let active = sections[0]
      for (const s of sections) { if (s.getBoundingClientRect().top > top) break; active = s }
      setActiveSection(active.dataset.settingsSection as SettingsSectionId)
    }
    const schedule = () => { if (!frame) frame = requestAnimationFrame(update) }
    container.addEventListener('scroll', schedule, { passive: true })
    const resize = new ResizeObserver(schedule)
    resize.observe(container); resize.observe(container.firstElementChild!)
    schedule()
    return () => { cancelAnimationFrame(frame); resize.disconnect(); container.removeEventListener('scroll', schedule) }
  }, [visible, ready])

  return { contentRef, activeSection, fieldRequest, selectSection }
}

function SettingsNavigation({ activeId, search, onSearchChange, onSelect, showDebug, goos }: {
  activeId: SettingsSectionId; search: string; onSearchChange: (v: string) => void; onSelect: (id: SettingsSectionId, fieldKey?: string) => void; showDebug: boolean; goos?: string
}) {
  const { t } = useTranslation()
  const query = search.trim().toLocaleLowerCase()
  const matches = (text: string) => text.toLocaleLowerCase().includes(query)
  const results = SETTINGS_SECTIONS.flatMap(section => {
    const title = t(section.titleKey)
    if (!query || matches(title)) return [{ id: section.id as string, section, title, fieldKey: '' }]
    const keys = section.id === 'advanced' && showDebug ? [...section.fieldKeys, ...DEBUG_FIELD_KEYS] : section.fieldKeys
    return keys.filter(k => !(goos === 'windows' && NON_WIN_SHELL_KEYS.includes(k)) && matches(t(k)))
      .map(key => ({ id: `${section.id}:${key}`, section, title: t(key), fieldKey: key }))
  })
  const groups: SectionedNavigationGroup[] = []
  for (const r of results) {
    let group = groups.find(item => item.id === r.section.group)
    if (!group) { group = { id: r.section.group, title: t(`settings.group.${r.section.group}`), items: [] }; groups.push(group) }
    group.items.push({ id: r.id, title: r.title, description: r.fieldKey ? t(r.section.titleKey) : undefined, icon: r.section.icon })
  }
  return (
    <SectionedNavigation groups={groups} activeId={activeId} onSelect={id => { const r = results.find(item => item.id === id)!; onSelect(r.section.id, r.fieldKey) }}
      header={
        <SidebarHeader>
          <InputGroup>
            <InputGroupAddon><Search aria-hidden="true" /></InputGroupAddon>
            <InputGroupInput value={search} placeholder={t('settings.search.placeholder')} aria-label={t('settings.search.placeholder')} onChange={e => onSearchChange(e.target.value)} />
            {search && <InputGroupAddon align="inline-end"><InputGroupButton aria-label={t('settings.search.clear')} onClick={() => onSearchChange('')}><X /></InputGroupButton></InputGroupAddon>}
          </InputGroup>
        </SidebarHeader>
      }
      emptyState={<Empty><EmptyHeader><EmptyTitle>{t('settings.search.empty')}</EmptyTitle></EmptyHeader></Empty>}
    />
  )
}
