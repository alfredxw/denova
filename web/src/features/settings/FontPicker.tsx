import { ChevronDown, Laptop, Loader2 } from 'lucide-react'
import { memo, useId, useState, type CSSProperties } from 'react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from '@/components/ui/command'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { SELECT_TRIGGER_CLASS_NAME } from '@/components/ui/select'
import { cn } from '@/lib/utils'
import { customFontFamilyFromValue, customFontValue, FONT_OPTIONS, fontLabelKeyFor, fontStackFor, MAX_CUSTOM_FONT_FAMILY_LENGTH } from './font-size-steps'

type LocalFontStatus = 'idle' | 'loading' | 'ready' | 'unsupported' | 'denied' | 'failed'
const FEEDBACK_KEYS: Partial<Record<LocalFontStatus, string>> = { unsupported: 'settings.font.localUnsupported', denied: 'settings.font.localDenied', failed: 'settings.font.localFailed' }
const fontKey = (v: string) => v.trim().toLocaleLowerCase().replace(/[\s_-]+/g, '')

async function queryLocalFontFamilies(): Promise<{ status: Exclude<LocalFontStatus, 'idle' | 'loading'>; families: string[] }> {
  const query = typeof window === 'undefined' ? undefined : (window as Window & { queryLocalFonts?: () => Promise<Array<{ family: string }>> }).queryLocalFonts
  if (typeof query !== 'function') return { status: 'unsupported', families: [] }
  try {
    const byId = new Map<string, string>()
    for (const f of await query.call(window)) {
      const fam = customFontFamilyFromValue(typeof f?.family === 'string' ? customFontValue(f.family) : null)
      if (fam && !byId.has(fam.toLowerCase())) byId.set(fam.toLowerCase(), fam)
    }
    return { status: 'ready', families: [...byId.values()].sort((a, b) => a.localeCompare(b, undefined, { sensitivity: 'base' })) }
  } catch (cause) {
    const name = cause instanceof DOMException ? cause.name : ''
    if (name === 'NotAllowedError' || name === 'SecurityError') return { status: name === 'NotAllowedError' ? 'denied' : 'unsupported', families: [] }
    console.warn('[FontPicker] failed to enumerate local font families; manual entry remains available', cause)
    return { status: 'failed', families: [] }
  }
}

const LOCAL_FONT_ITEM_STYLE: CSSProperties = { contentVisibility: 'auto', containIntrinsicSize: 'auto 32px' }

const FontItem = ({ value, label, fontFamily, checked, onSelect, style }: { value: string; label: string; fontFamily: string; checked: boolean; onSelect: () => void; style?: CSSProperties }) =>
  <CommandItem value={value} data-checked={checked || undefined} style={style} onSelect={onSelect}><span className="truncate" style={{ fontFamily }}>{label}</span></CommandItem>

/** Shared preset, local, and custom font picker for global settings and editor controls. */
export const FontPicker = memo(function FontPicker({ id, value, inherited, allowInherit = false, fallback = 'apple-system', disabled = false, className, onValueChange }: {
  id?: string; value?: string; inherited?: string; allowInherit?: boolean; fallback?: string; disabled?: boolean; className?: string; onValueChange: (value: string) => void
}) {
  const { t } = useTranslation(), generatedID = useId(), [open, setOpen] = useState(false), [search, setSearch] = useState('')
  const [localStatus, setLocalStatus] = useState<LocalFontStatus>('idle'), [localFamilies, setLocalFamilies] = useState<string[]>([])
  const displayName = (v?: string) => customFontFamilyFromValue(v) ?? (fontLabelKeyFor(v) ? t(fontLabelKeyFor(v)!) : v?.startsWith('custom:') ? t('settings.font.invalidCustom') : (v || t('common.notSet')))
  const inheritedName = displayName(inherited), selectedName = allowInherit && !value ? t('common.defaultValue', { value: inheritedName }) : displayName(value)
  const currentCustom = customFontFamilyFromValue(value), searchCustom = customFontFamilyFromValue(customFontValue(search)), normSearch = searchCustom ? fontKey(searchCustom) : ''
  const hasExact = Boolean(normSearch) && (FONT_OPTIONS.some(f => fontKey(f.value) === normSearch || fontKey(t(f.labelKey)) === normSearch) || localFamilies.some(f => fontKey(f) === normSearch))
  const customFamily = searchCustom && !hasExact ? searchCustom : !search.trim() && currentCustom && !localFamilies.some(f => f.toLocaleLowerCase() === currentCustom.toLocaleLowerCase()) ? currentCustom : null
  const customVal = customFamily ? customFontValue(customFamily) : null, showLocalAction = localStatus !== 'unsupported' && !(localStatus === 'ready' && localFamilies.length > 0)
  const feedbackKey = FEEDBACK_KEYS[localStatus] ?? (localStatus === 'ready' && localFamilies.length === 0 ? 'settings.font.localEmpty' : '')
  const select = (next: string) => { onValueChange(next); setSearch(''); setOpen(false) }

  return (
    <Popover open={open} onOpenChange={next => { if (next) setSearch(''); setOpen(next) }}>
      <PopoverTrigger asChild>
        <Button id={id || generatedID} type="button" role="combobox" size="sm" variant="outline" disabled={disabled} aria-expanded={open} aria-label={t('settings.font.openPicker', { font: selectedName })}
          className={cn(SELECT_TRIGGER_CLASS_NAME, 'w-full min-w-0 font-normal hover:bg-transparent aria-expanded:bg-transparent aria-expanded:text-inherit dark:aria-expanded:bg-input/30', className)}>
          <span className="truncate">{selectedName}</span><ChevronDown className="pointer-events-none size-4 text-muted-foreground" />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" sideOffset={6} collisionPadding={8} className="nova-panel max-h-[var(--radix-popover-content-available-height)] w-[min(92vw,22rem)] gap-0 overflow-hidden border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
        <Command className="rounded-none bg-transparent">
          <CommandInput value={search} maxLength={MAX_CUSTOM_FONT_FAMILY_LENGTH} placeholder={t('settings.font.searchPlaceholder')} onValueChange={setSearch} />
          <CommandList className="max-h-[min(55dvh,22rem)]">
            <CommandEmpty>{t('settings.font.noMatches')}</CommandEmpty>
            {allowInherit && <CommandGroup><FontItem value={`${t('common.defaultValue', { value: inheritedName })} inherit`} label={t('common.defaultValue', { value: inheritedName })} fontFamily={fontStackFor(inherited, fallback)} checked={!value} onSelect={() => select('')} /></CommandGroup>}
            <CommandGroup heading={t('settings.font.builtinGroup')}>
              {FONT_OPTIONS.map(f => <FontItem key={f.value} value={`${t(f.labelKey)} ${f.value}`} label={t(f.labelKey)} fontFamily={f.stack} checked={value === f.value} onSelect={() => select(f.value)} />)}
            </CommandGroup>
            {localStatus === 'ready' && localFamilies.length > 0 && (
              <CommandGroup heading={t('settings.font.localGroup')}>
                {localFamilies.map(fam => { const fv = customFontValue(fam); return <FontItem key={fam} value={fam} label={fam} fontFamily={fontStackFor(fv, fallback)} style={LOCAL_FONT_ITEM_STYLE} checked={currentCustom?.toLocaleLowerCase() === fam.toLocaleLowerCase()} onSelect={() => { if (fv) select(fv) }} /> })}
              </CommandGroup>
            )}
            {customFamily && customVal && <CommandGroup heading={t('settings.font.customGroup')}><FontItem value={`${customFamily} custom`} label={customFamily} fontFamily={fontStackFor(customVal, fallback)} checked={currentCustom?.toLocaleLowerCase() === customFamily.toLocaleLowerCase()} onSelect={() => select(customVal)} /></CommandGroup>}
          </CommandList>
        </Command>
        {(showLocalAction || feedbackKey) && (
          <div className="border-t border-[var(--nova-border)] p-1.5" aria-live="polite">
            {showLocalAction && (
              <Button type="button" size="sm" variant="ghost" className="w-full justify-start text-[var(--nova-text-muted)]" disabled={localStatus === 'loading'}
                onClick={async () => { setLocalStatus('loading'); const res = await queryLocalFontFamilies(); setLocalStatus(res.status); setLocalFamilies(res.families) }}>
                {localStatus === 'loading' ? <Loader2 className="animate-spin" /> : <Laptop />}
                {t(localStatus === 'loading' ? 'settings.font.localLoading' : localStatus === 'idle' ? 'settings.font.localBrowse' : 'settings.font.localRetry')}
              </Button>
            )}
            {feedbackKey && <p className="px-2 py-1 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t(feedbackKey)}</p>}
          </div>
        )}
      </PopoverContent>
    </Popover>
  )
})
