import type { ComponentProps, ReactNode } from 'react'
import type { TFunction } from 'i18next'
import { cn } from '@/lib/utils'

export interface ToolDetailRenderProps { input: Record<string, unknown>; rawInput: string; result: string; t: TFunction }
export type ToolDetailRenderer = (props: ToolDetailRenderProps) => ReactNode
export type ToolDetailSummarizer = (props: ToolDetailRenderProps) => string
export type ToolDetailAdapter =
  | { layout: 'input' | 'output'; renderInput: ToolDetailRenderer; renderOutput: ToolDetailRenderer; summarize?: ToolDetailSummarizer }
  | { layout: 'unified'; render: ToolDetailRenderer; summarize?: ToolDetailSummarizer }

export const DetailPre = ({ children, className, ...props }: { children: ReactNode; className?: string } & ComponentProps<'pre'>) =>
  <pre className={cn('m-0 min-w-0 max-w-full whitespace-pre-wrap [overflow-wrap:anywhere]', className)} {...props}>{children}</pre>

export function MetaLine({ items }: { items: Array<string | null | undefined> }) {
  const visible = items.filter((item): item is string => Boolean(item))
  return visible.length ? <div className="flex min-w-0 flex-wrap gap-x-2 gap-y-0.5 text-[10px] text-[var(--nova-text-faint)]">{visible.map((item, i) => <span key={`${item}-${i}`}>{item}</span>)}</div> : null
}

export const DetailStack = ({ children, className }: { children: ReactNode; className?: string }) => <div className={cn('space-y-2', className)}>{children}</div>

export const DetailBlock = ({ title, children, tone = 'normal' }: { title?: string; children: ReactNode; tone?: 'normal' | 'muted' | 'danger' }) => (
  <div className={cn('min-w-0 space-y-0.5', tone === 'muted' && 'text-[var(--nova-text-muted)]', tone === 'danger' && 'text-[var(--nova-danger)]')}>
    {title && <div className="text-[10px] text-[var(--nova-text-faint)]">{title}</div>}
    {children}
  </div>
)

export const ExternalLink = ({ href, children }: { href: string; children: ReactNode }) =>
  /^https?:\/\//i.test(href.trim())
    ? <a href={href} target="_blank" rel="noreferrer" className="text-[var(--nova-text)] hover:underline focus-visible:underline focus-visible:outline-none" onClick={(e) => e.stopPropagation()}>{children}</a>
    : <span>{children}</span>

export const parseRecordValue = (v: unknown): Record<string, unknown> | null => (v && typeof v === 'object' && !Array.isArray(v) ? v as Record<string, unknown> : null)
export const parseRecord = (v: string): Record<string, unknown> | null => { try { return parseRecordValue(JSON.parse(v)) } catch { return null } }
export const recordValue = (v: unknown): Record<string, unknown> => parseRecordValue(v) || {}
export const recordArray = (v: unknown) => (Array.isArray(v) ? v.map(parseRecordValue).filter((x): x is Record<string, unknown> => x !== null) : [])
export const stringValue = (v: unknown) => (typeof v === 'string' ? v : '')
export const stringArray = (v: unknown) => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [])
export const numberValue = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : undefined)
export const numericMeta = (name: string, v: unknown, suffix = '') => { const n = numberValue(v); return n === undefined ? '' : `${name}=${n}${suffix}` }
export const booleanMeta = (name: string, v: unknown) => (typeof v === 'boolean' ? `${name}=${v}` : '')
export const inlinePreview = (v: string, limit = 48) => (v.length <= limit ? v : `${v.slice(0, limit - 3)}...`)
export const fieldMeta = (name: string, v: unknown) => { const s = stringValue(v); return s ? `${name}=${inlinePreview(s)}` : '' }
export const formatValue = (v: unknown) => (typeof v === 'string' ? v : v === undefined || v === null ? '' : (() => { try { return JSON.stringify(v, null, 2) } catch { return String(v) } })())
export const formatMaybeJSON = (v: string) => { if (!v) return ''; try { return JSON.stringify(JSON.parse(v), null, 2) } catch { return v } }

export function splitCanonicalResult(result: string) {
  const nl = result.indexOf('\n')
  return { metadata: parseRecord(nl >= 0 ? result.slice(0, nl) : result), payload: nl >= 0 ? result.slice(nl + 1) : '' }
}
