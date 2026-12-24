import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { ArrowUpRight, Check, Columns2, Copy } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { loreImageURL, type LoreItem } from '@/lib/api'
import { MaterialImage } from './MaterialImage'
import { LORE_LENS_ATTR, loreLensExcerpt } from './lore-entity-matcher'
import { useOptionalLoreCategories } from './lore-lens-preferences'
import { loreImportanceLabel, loreTypeLabel } from './options'

interface ActiveLorePreview { itemId: string; anchorElement: HTMLElement; anchorRect: DOMRect; pinned: boolean }
export interface LoreLensOverlayProps {
  containerRef: RefObject<HTMLElement | null>; projectId: string; items: readonly LoreItem[]; enabled: boolean
  editable?: boolean; onOpenItem?: (id: string) => void; onPinToReference?: (id: string) => void; getActorSummary?: (item: LoreItem) => string | null
}

/** Delegated singleton hover/click preview card for Lore Lens mentions. */
export function LoreLensOverlay({ containerRef, projectId, items, enabled, editable = false, onOpenItem, onPinToReference, getActorSummary }: LoreLensOverlayProps) {
  const { t } = useTranslation(), categories = useOptionalLoreCategories(projectId)
  const [preview, setPreview] = useState<ActiveLorePreview | null>(null), [copiedId, setCopiedId] = useState<string | null>(null)
  const cardRef = useRef<HTMLDivElement | null>(null), timers = useRef<{ open: number | null; close: number | null; hovered: HTMLElement | null }>({ open: null, close: null, hovered: null })
  const previewRef = useRef<ActiveLorePreview | null>(null); previewRef.current = preview
  const itemById = useMemo(() => new Map(items.filter(i => i.enabled).map(i => [i.id, i])), [items])

  const clearTimer = (k: 'open' | 'close') => { if (timers.current[k] !== null) { window.clearTimeout(timers.current[k]!); timers.current[k] = null } }
  const closePreview = useCallback(() => { clearTimer('open'); clearTimer('close'); timers.current.hovered = null; setPreview(null) }, [])
  const scheduleClose = useCallback(() => {
    if (previewRef.current?.pinned) return
    clearTimer('open'); clearTimer('close')
    timers.current.close = window.setTimeout(() => { timers.current.close = null; timers.current.hovered = null; setPreview(c => (c?.pinned ? c : null)) }, 180)
  }, [])

  useEffect(() => { if (!enabled || (preview && !itemById.has(preview.itemId))) closePreview() }, [closePreview, enabled, itemById, preview])
  useEffect(() => {
    const container = enabled ? containerRef.current : null
    if (!container) return
    const findMention = (target: EventTarget | null) => { const m = target instanceof Element ? target.closest<HTMLElement>(`[${LORE_LENS_ATTR}]`) : null; return m && container.contains(m) ? m : null }
    const bindings: Array<[EventTarget, string, EventListener, boolean?]> = [
      [container, 'mouseover', ((e: MouseEvent) => {
        const mention = findMention(e.target), itemId = mention?.getAttribute(LORE_LENS_ATTR) || ''
        if (!mention || !itemById.has(itemId)) return
        clearTimer('close')
        if (timers.current.hovered === mention && previewRef.current?.itemId === itemId) return
        timers.current.hovered = mention; clearTimer('open')
        timers.current.open = window.setTimeout(() => { timers.current.open = null; if (mention.isConnected) setPreview({ itemId, anchorElement: mention, anchorRect: mention.getBoundingClientRect(), pinned: false }) }, 220)
      }) as EventListener],
      [container, 'mouseout', ((e: MouseEvent) => {
        const m = findMention(e.target), rel = e.relatedTarget instanceof Node ? e.relatedTarget : null
        if (m && !(rel && (m.contains(rel) || cardRef.current?.contains(rel)))) scheduleClose()
      }) as EventListener],
      [container, 'click', ((e: MouseEvent) => {
        const m = findMention(e.target)
        if (!m) { if (previewRef.current?.pinned) closePreview(); return }
        const itemId = m.getAttribute(LORE_LENS_ATTR) || ''
        if (!itemById.has(itemId)) return
        if ((e.metaKey || e.ctrlKey) && onOpenItem) { e.preventDefault(); closePreview(); console.info('[lore-lens] navigating to lore item via modifier click', { projectId, itemId }); onOpenItem(itemId); return }
        if (!editable) { clearTimer('open'); clearTimer('close'); setPreview({ itemId, anchorElement: m, anchorRect: m.getBoundingClientRect(), pinned: true }) }
      }) as EventListener],
      [container, 'scroll', (e: Event) => {
        const cur = previewRef.current
        if (!cur || (e.target instanceof Node && !e.target.contains(cur.anchorElement))) return
        if (!cur.anchorElement.isConnected) { closePreview(); return }
        const r = cur.anchorElement.getBoundingClientRect(), moved = Math.abs(r.top - cur.anchorRect.top) >= 1 || Math.abs(r.left - cur.anchorRect.left) >= 1
        if (!cur.pinned) { if (moved) closePreview(); return }
        const cr = container.getBoundingClientRect()
        if (r.bottom <= cr.top || r.top >= cr.bottom || r.right <= cr.left || r.left >= cr.right) { closePreview(); return }
        if (moved) setPreview(prev => (prev && prev.anchorElement === cur.anchorElement ? { ...prev, anchorRect: r } : prev))
      }, true],
      [document, 'keydown', ((e: KeyboardEvent) => { if (e.key === 'Escape' && previewRef.current) closePreview() }) as EventListener],
      [document, 'pointerdown', ((e: PointerEvent) => { const target = e.target instanceof Node ? e.target : null; if (previewRef.current && target && !cardRef.current?.contains(target) && !findMention(target)) closePreview() }) as EventListener],
    ]
    bindings.forEach(([t, ev, fn, cap]) => t.addEventListener(ev, fn, cap))
    return () => { clearTimer('open'); clearTimer('close'); bindings.forEach(([t, ev, fn, cap]) => t.removeEventListener(ev, fn, cap)) }
  }, [closePreview, containerRef, editable, enabled, itemById, onOpenItem, projectId, scheduleClose])

  const item = enabled && preview ? itemById.get(preview.itemId) : undefined
  if (!preview || !item) return null
  const vw = window.innerWidth, vh = window.innerHeight, r = preview.anchorRect
  const left = Math.max(12, Math.min(r.left, vw - Math.min(312, vw - 24) - 12)), below = vh - r.bottom - 12
  const top = below >= 200 || below >= r.top ? Math.min(r.bottom + 8, vh - 92) : Math.max(12, r.top - 208)
  const image = loreImageURL(projectId, item), excerpt = loreLensExcerpt(item), actorSummary = getActorSummary?.(item) || null
  const categoryLabel = categories.find(c => c.id === item.type)?.name || loreTypeLabel(item.type, t)
  const copyName = async () => { try { await navigator.clipboard.writeText(item.name); setCopiedId(item.id); window.setTimeout(() => setCopiedId(c => (c === item.id ? null : c)), 1500) } catch (error) { console.warn('[lore-lens] failed to copy lore name', error) } }

  return createPortal(
    <div ref={cardRef} role="dialog" aria-label={t('lore.lens.previewTitle', { name: item.name })} data-testid="lore-lens-card" data-lore-lens-card-id={item.id}
      className="fixed z-50 w-[min(312px,calc(100vw-24px))] rounded-lg border border-[var(--nova-border)] bg-[var(--nova-menu-bg)] p-3 text-[var(--nova-text)] shadow-xl backdrop-blur"
      style={{ top, left }} onMouseEnter={() => clearTimer('close')} onMouseLeave={scheduleClose} onPointerDown={e => { if (editable) e.preventDefault() }}>
      <div className="flex items-start gap-2.5">
        {image && <div className="h-14 w-11 shrink-0 overflow-hidden rounded-md border border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)]"><MaterialImage src={image} alt={item.image?.alt_text || item.name} className="h-full w-full object-cover" /></div>}
        <div className="min-w-0 flex-1 space-y-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="min-w-0 truncate text-sm font-medium text-[var(--nova-text)]">{item.name}</span>
            <Badge variant="secondary" className="h-5 px-1.5 text-[10px] font-normal">{categoryLabel}</Badge>
            {item.importance === 'major' && <Badge variant="outline" className="h-5 px-1.5 text-[10px] font-normal">{loreImportanceLabel(item.importance, t)}</Badge>}
          </div>
          {excerpt ? <p className="line-clamp-3 whitespace-pre-wrap text-xs leading-relaxed text-[var(--nova-text-muted)] [overflow-wrap:anywhere]">{excerpt}</p> : <p className="text-xs text-[var(--nova-text-faint)]">{t('lore.lens.emptyBrief')}</p>}
        </div>
      </div>
      {actorSummary && <div className="mt-2 truncate rounded-md bg-[var(--nova-surface-2)] px-2 py-1 text-[11px] text-[var(--nova-text-muted)]" title={actorSummary}>{actorSummary}</div>}
      <div className="mt-2.5 flex items-center justify-end gap-1.5 border-t border-[var(--nova-border-soft)] pt-2">
        <Button type="button" variant="ghost" size="xs" onClick={() => void copyName()}>{copiedId === item.id ? <Check data-icon="inline-start" /> : <Copy data-icon="inline-start" />}{t(copiedId === item.id ? 'common.copied' : 'lore.lens.copyName')}</Button>
        {onPinToReference && <Button type="button" variant="ghost" size="xs" onClick={() => { closePreview(); console.info('[lore-lens] pinning lore item to reference pane', { projectId, itemId: item.id }); onPinToReference(item.id) }}><Columns2 data-icon="inline-start" />{t('lore.lens.pinToReference')}</Button>}
        {onOpenItem && <Button type="button" variant="outline" size="xs" onClick={() => { closePreview(); console.info('[lore-lens] opening lore item from preview card', { projectId, itemId: item.id }); onOpenItem(item.id) }}>{t('lore.lens.openItem')}<ArrowUpRight data-icon="inline-end" /></Button>}
      </div>
    </div>, document.body,
  )
}
