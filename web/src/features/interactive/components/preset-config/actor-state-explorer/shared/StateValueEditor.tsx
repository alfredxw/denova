import { AnimatePresence, motion } from 'motion/react'
import { useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Braces, Eye } from 'lucide-react'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { novaEase } from '@/features/motion/motion-tokens'
import { cn } from '@/lib/utils'
import { formatPresetJSON, parseNumberInput } from '../../utils'
import { KeyValEditor, type KeyValEntry } from './KeyValEditor'

const TYPE_DEFAULTS: Record<string, unknown> = { number: 0, string: '', bool: false, object: {}, list: [] }

function valueNeedsJsonEditor(type: string, value: unknown): boolean {
  if (type !== 'object' && type !== 'list') return false
  const entries = Array.isArray(value) ? value : value && typeof value === 'object' ? Object.values(value as Record<string, unknown>) : []
  return entries.some((entry) => entry !== null && typeof entry === 'object')
}

export function StateValueEditor({ type, value, onChange, options = [], min, max, maxLabel, label, compact = false }: {
  type: string
  value: unknown
  onChange: (value: unknown) => void
  options?: string[]
  min?: number
  max?: number
  maxLabel?: string
  label?: string
  compact?: boolean
}) {
  const { t } = useTranslation()
  const [viewMode, setViewMode] = useState<'structured' | 'json'>(() => (valueNeedsJsonEditor(type, value) ? 'json' : 'structured'))
  const [jsonText, setJsonText] = useState(() => formatPresetJSON(value ?? TYPE_DEFAULTS[type] ?? ''))
  const [jsonError, setJsonError] = useState('')

  useEffect(() => {
    setJsonText(formatPresetJSON(value ?? TYPE_DEFAULTS[type] ?? ''))
    setJsonError('')
  }, [type, value])

  const objectEntries = useMemo<KeyValEntry[]>(() => (value && typeof value === 'object' && !Array.isArray(value) ? Object.entries(value as Record<string, unknown>).map(([key, v]) => ({ key, value: v })) : []), [value])
  const listEntries = useMemo<KeyValEntry[]>(() => (Array.isArray(value) ? value.map((v) => ({ key: '', value: v })) : []), [value])

  const needsJsonFallback = type === 'object' || type === 'list'
  const requiresJson = valueNeedsJsonEditor(type, value)
  const displayedMode = requiresJson ? 'json' : viewMode

  const handleJsonChange = (text: string) => {
    setJsonText(text)
    try {
      const parsed = JSON.parse(text)
      if (type === 'list' && !Array.isArray(parsed)) throw new Error(t('settingPanel.actorState.explorer.arrayRequired'))
      if (type === 'object' && (typeof parsed !== 'object' || Array.isArray(parsed))) throw new Error(t('settingPanel.actorState.explorer.objectRequired'))
      setJsonError('')
      onChange(parsed)
    } catch (err) {
      setJsonError(err instanceof Error ? err.message : t('settingPanel.actorState.explorer.invalidJSON'))
    }
  }

  const inputCls = cn('nova-field h-8 text-xs focus-visible:ring-0', compact && 'h-7')
  const modeBtnCls = (active: boolean) => cn('flex h-7 items-center gap-1 rounded-full px-2 text-[10px] transition-colors', active ? 'bg-[var(--nova-text)] text-[var(--nova-surface)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]')

  const renderInput = () => {
    if (type === 'number') {
      return (
        <div className="space-y-1">
          <Input className={inputCls} inputMode="decimal" value={value !== undefined && value !== null ? String(value) : ''} onChange={(e) => onChange(parseNumberInput(e.target.value))} placeholder={t('settingPanel.actorState.explorer.numberPlaceholder')} />
          {(min !== undefined || max !== undefined || maxLabel) && (
            <div className="text-[10px] text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.range', { min: min ?? '-∞', max: maxLabel ?? max ?? '+∞' })}</div>
          )}
        </div>
      )
    }
    if (type === 'bool') {
      return (
        <div className="flex h-8 items-center gap-2 rounded-[10px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3">
          <Switch checked={value === true} onCheckedChange={onChange} />
          <span className="text-xs text-[var(--nova-text-muted)]">{value === true ? 'true' : 'false'}</span>
        </div>
      )
    }
    if (type === 'enum') {
      return options.length === 0 ? (
        <div className="rounded-[10px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-[10px] text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.addEnumFirst')}</div>
      ) : (
        <Select value={String(value ?? '')} onValueChange={onChange}>
          <SelectTrigger className={cn('nova-field h-8 text-xs focus:ring-0', compact && 'h-7')}><SelectValue placeholder={t('settingPanel.actorState.explorer.chooseValue')} /></SelectTrigger>
          <SelectContent className="nova-panel border text-[var(--nova-text)]">
            <SelectGroup>{options.map((o) => <SelectItem key={o} value={o}>{o}</SelectItem>)}</SelectGroup>
          </SelectContent>
        </Select>
      )
    }
    if (type === 'object') {
      return <KeyValEditor mode="object" entries={objectEntries} onChange={(next) => onChange(Object.fromEntries(next.filter((e) => e.key).map((e) => [e.key, e.value])))} />
    }
    if (type === 'list') {
      return <KeyValEditor mode="list" entries={listEntries} onChange={(next) => onChange(next.map((e) => e.value))} />
    }
    return (
      <Input className={inputCls} value={String(value ?? '')} onChange={(e) => onChange(e.target.value)} placeholder={t(type === 'string' ? 'settingPanel.actorState.explorer.textPlaceholder' : 'settingPanel.actorState.explorer.valuePlaceholder')} />
    )
  }

  return (
    <div className="space-y-1.5">
      {label && <span className="block text-[11px] text-[var(--nova-text-faint)]">{label}</span>}
      {needsJsonFallback && (
        <div className="flex items-center justify-end gap-1">
          <button type="button" className={modeBtnCls(displayedMode === 'structured')} disabled={requiresJson} onClick={() => setViewMode('structured')}>
            <Eye className="h-3 w-3" />{t('settingPanel.actorState.explorer.structured')}
          </button>
          <button type="button" className={modeBtnCls(displayedMode === 'json')} onClick={() => setViewMode('json')}>
            <Braces className="h-3 w-3" />JSON
          </button>
        </div>
      )}
      {needsJsonFallback && displayedMode === 'json' ? (
        <>
          <Textarea className="nova-field min-h-24 resize-y font-mono text-xs leading-5 shadow-none focus-visible:ring-0" value={jsonText} onChange={(e) => handleJsonChange(e.target.value)} />
          {jsonError && <div className="rounded-[var(--nova-radius)] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-2 py-1 text-[11px] text-[var(--nova-danger)]">{jsonError}</div>}
        </>
      ) : (
        <AnimatePresence mode="wait">
          <motion.div key={type} initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -4 }} transition={{ duration: 0.15, ease: novaEase }}>
            {renderInput()}
          </motion.div>
        </AnimatePresence>
      )}
    </div>
  )
}
