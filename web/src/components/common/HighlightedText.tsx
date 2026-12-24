import { cn } from '@/lib/utils'

export interface HighlightPart {
  text: string
  matched: boolean
}

export function splitByQuery(text: string, query: string): HighlightPart[] {
  const needle = query.trim().toLocaleLowerCase()
  if (!needle) return [{ text, matched: false }]
  const lower = text.toLocaleLowerCase()
  const parts: HighlightPart[] = []
  let cursor = 0
  for (let idx = lower.indexOf(needle, cursor); idx >= 0; idx = lower.indexOf(needle, cursor)) {
    if (idx > cursor) parts.push({ text: text.slice(cursor, idx), matched: false })
    parts.push({ text: text.slice(idx, idx + needle.length), matched: true })
    cursor = idx + needle.length
  }
  if (cursor < text.length) parts.push({ text: text.slice(cursor), matched: false })
  return parts.length > 0 ? parts : [{ text, matched: false }]
}

export interface HighlightedTextProps {
  text: string
  query: string
  className?: string
  highlightClassName?: string
}

export function HighlightedText({ text, query, className, highlightClassName = 'rounded bg-[var(--nova-warning-bg)] px-0.5 text-[var(--nova-warning)]' }: HighlightedTextProps) {
  return (
    <>
      {splitByQuery(text, query).map((part, i) => part.matched
        ? <mark key={`${part.text}:${i}`} className={cn(highlightClassName)}>{part.text}</mark>
        : <span key={`${part.text}:${i}`} className={className}>{part.text}</span>)}
    </>
  )
}
