import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type HTMLAttributes,
  type KeyboardEvent as ReactKeyboardEvent,
} from 'react'
import { measureLongestLineWidth, parseCssPixels, resolveCompactTextWidth } from '@/lib/text-input-measurement'
import { cn } from '@/lib/utils'

type ComposerTokenKind = 'skill' | 'file' | 'lore' | 'style'
type ComposerTriggerKind = 'slash' | 'reference' | 'style'

export interface ComposerTokenSpec {
  kind: ComposerTokenKind
  value: string
  label?: string
}

export interface ComposerTrigger {
  kind: ComposerTriggerKind
  query: string
}

export interface ComposerTokenInputHandle {
  focus: () => void
  select: () => void
  setSelectionRange: (start: number, end: number) => void
  replaceActiveTriggerText: (text: string) => void
  replaceActiveTriggerWithToken: (token: ComposerTokenSpec) => void
  ensureTokens: (tokens: ComposerTokenSpec[]) => void
  deleteToLineStart: () => void
  deleteCurrentLine: () => void
  selectCurrentWord: () => void
  getValue: () => string
}

interface ComposerTokenInputProps {
  value: string
  onChange: (value: string, draftText: string) => void
  onTriggerChange?: (trigger: ComposerTrigger | null) => void
  onTokenRemove?: (token: ComposerTokenSpec) => void
  onEditorKeyDown?: (event: KeyboardEvent) => boolean
  knownSkills?: string[]
  knownFiles?: string[]
  knownLore?: Array<{ id: string; label: string }>
  knownStyleScenes?: string[]
  externalTokens?: ComposerTokenSpec[]
  placeholder?: string
  disabled?: boolean
  rows?: number
  minRows?: number
  maxRows?: number
  multilineMode?: 'auto' | 'sticky-until-empty' | 'always'
  inputMode?: HTMLAttributes<HTMLTextAreaElement>['inputMode']
  enterKeyHint?: HTMLAttributes<HTMLTextAreaElement>['enterKeyHint']
  autoCapitalize?: string
  className?: string
  style?: CSSProperties
}

interface TokenMatch extends ComposerTokenSpec {
  key: string
  from: number
  to: number
}

interface ActiveTriggerRange extends ComposerTrigger {
  from: number
  to: number
}

// Chinese keyboards commonly place `/` and `、` on the same key. Treat both
// as composer shortcuts while keeping the serialized Skill syntax canonical.
const slashTriggerPattern = /(^|\s)[/、]([^\s/、]*)$/

export const ComposerTokenInput = forwardRef<ComposerTokenInputHandle, ComposerTokenInputProps>(function ComposerTokenInput({
  value,
  onChange,
  onTriggerChange,
  onTokenRemove,
  onEditorKeyDown,
  knownSkills = [],
  knownFiles = [],
  knownLore = [],
  knownStyleScenes = [],
  externalTokens = [],
  placeholder = '',
  disabled = false,
  rows = 1,
  minRows = 1,
  maxRows = 10,
  multilineMode = 'auto',
  inputMode,
  enterKeyHint,
  autoCapitalize,
  className,
  style,
}, ref) {
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)
  const latestValueRef = useRef(value)
  const [multiline, setMultiline] = useState(multilineMode === 'always')
  const [containerWidth, setContainerWidth] = useState(0)

  const parseOptions = useMemo(() => ({
    skills: uniqueStrings([...knownSkills, ...externalTokens.filter((t) => t.kind === 'skill').map((t) => t.value)]),
    files: uniqueStrings([...knownFiles, ...externalTokens.filter((t) => t.kind === 'file').map((t) => t.value)]),
    lore: dedupeLore([...knownLore, ...externalTokens.filter((t) => t.kind === 'lore').map((t) => ({ id: t.value, label: t.label || t.value }))]),
    styleScenes: uniqueStrings([...knownStyleScenes, ...externalTokens.filter((t) => t.kind === 'style').map((t) => t.value)]),
  }), [externalTokens, knownFiles, knownLore, knownSkills, knownStyleScenes])

  const prevTokensRef = useRef<Map<string, ComposerTokenSpec>>(new Map())

  const commitValue = useCallback((next: string, cursor?: number) => {
    const prevTokens = prevTokensRef.current
    const nextMatches = findTokenMatches(next, parseOptions)
    const nextTokenMap = new Map<string, ComposerTokenSpec>()
    for (const match of nextMatches) nextTokenMap.set(match.key, { kind: match.kind, value: match.value, label: match.label })
    prevTokensRef.current = nextTokenMap

    if (onTokenRemove) {
      for (const [key, token] of prevTokens) {
        if (!nextTokenMap.has(key)) onTokenRemove({ kind: token.kind, value: token.value })
      }
    }

    latestValueRef.current = next
    const draftText = stripReferenceTokens(next, nextMatches)
    onChange(next, draftText)

    const el = textareaRef.current
    if (el && cursor !== undefined) {
      el.value = next
      el.setSelectionRange(cursor, cursor)
    }
    const pos = cursor ?? el?.selectionStart ?? next.length
    const trigger = findActiveTrigger(next, pos)
    onTriggerChange?.(trigger ? { kind: trigger.kind, query: trigger.query } : null)
  }, [onChange, onTokenRemove, onTriggerChange, parseOptions])

  // Sync external value updates without clobbering an in-flight synchronous edit.
  useEffect(() => {
    latestValueRef.current = value
    const nextMap = new Map<string, ComposerTokenSpec>()
    for (const m of findTokenMatches(value, parseOptions)) {
      nextMap.set(m.key, { kind: m.kind, value: m.value, label: m.label })
    }
    prevTokensRef.current = nextMap
  }, [parseOptions, value])

  // Auto-grow height and track multiline state for compact toolbar layout.
  const syncHeight = useCallback(() => {
    const el = textareaRef.current
    if (!el) return
    const computed = window.getComputedStyle(el)
    const lineHeight = parseCssPixels(computed.lineHeight) || 24
    const padY = parseCssPixels(computed.paddingTop) + parseCssPixels(computed.paddingBottom)
    const minH = Math.max(1, minRows) * lineHeight + padY
    const maxH = Math.max(minRows, maxRows) * lineHeight + padY
    el.style.height = 'auto'
    const nextHeight = Math.min(Math.max(el.scrollHeight, minH), maxH)
    el.style.height = `${nextHeight}px`
    el.style.overflowY = el.scrollHeight > maxH ? 'auto' : 'hidden'

    if (multilineMode === 'always') {
      setMultiline(true)
      return
    }
    const text = latestValueRef.current
    if (!text) {
      setMultiline(false)
      return
    }
    if (text.includes('\n')) {
      setMultiline(true)
      return
    }
    const availableWidth = resolveCompactTextWidth(el, computed)
    const longest = measureLongestLineWidth(text, computed)
    const wraps = availableWidth > 0 && longest > availableWidth
    setMultiline((current) => wraps || (multilineMode === 'sticky-until-empty' ? current : false))
  }, [maxRows, minRows, multilineMode])

  useLayoutEffect(() => {
    syncHeight()
  }, [containerWidth, syncHeight, value])

  useEffect(() => {
    const el = textareaRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver((entries) => {
      const width = Math.round(entries[0]?.contentRect.width || 0)
      setContainerWidth((prev) => (prev === width ? prev : width))
    })
    observer.observe(el)
    return () => observer.disconnect()
  }, [])

  const applyRangeEdit = useCallback((from: number, to: number, insertion: string) => {
    const current = latestValueRef.current
    const start = Math.max(0, Math.min(from, current.length))
    const end = Math.max(start, Math.min(to, current.length))
    const next = `${current.slice(0, start)}${insertion}${current.slice(end)}`
    commitValue(next, start + insertion.length)
  }, [commitValue])

  useImperativeHandle(ref, () => ({
    focus: () => textareaRef.current?.focus(),
    select: () => {
      const el = textareaRef.current
      if (!el) return
      el.focus()
      el.select()
    },
    setSelectionRange: (start: number, end: number) => {
      const el = textareaRef.current
      if (!el) return
      el.setSelectionRange(start, end)
      const trigger = start === end ? findActiveTrigger(latestValueRef.current, start) : null
      onTriggerChange?.(trigger ? { kind: trigger.kind, query: trigger.query } : null)
    },
    replaceActiveTriggerText: (text: string) => {
      const current = latestValueRef.current
      const el = textareaRef.current
      const pos = el && document.activeElement === el ? el.selectionStart : current.length
      const trigger = findActiveTrigger(current, pos)
      if (trigger) applyRangeEdit(trigger.from, trigger.to, text)
      else applyRangeEdit(pos, pos, text)
    },
    replaceActiveTriggerWithToken: (token: ComposerTokenSpec) => {
      const current = latestValueRef.current
      const el = textareaRef.current
      const pos = el && document.activeElement === el ? el.selectionStart : current.length
      const trigger = findActiveTrigger(current, pos)
      const insertion = `${tokenPlainText(token)} `
      if (trigger) applyRangeEdit(trigger.from, trigger.to, insertion)
      else applyRangeEdit(pos, pos, insertion)
      el?.focus()
    },
    ensureTokens: (tokens: ComposerTokenSpec[]) => {
      const current = latestValueRef.current
      const existing = new Set(findTokenMatches(current, parseOptions).map((m) => m.key))
      const missing = tokens.filter((t) => t.value.trim() && !existing.has(tokenKey(t)))
      if (missing.length === 0) return
      const suffix = missing.map((t) => `${tokenPlainText(t)} `).join('')
      const separator = current && !/\s$/.test(current) ? ' ' : ''
      commitValue(`${current}${separator}${suffix}`, current.length + separator.length + suffix.length)
      textareaRef.current?.focus()
    },
    deleteToLineStart: () => {
      const el = textareaRef.current
      if (!el) return
      const current = latestValueRef.current
      const pos = el.selectionStart
      const lineStart = current.lastIndexOf('\n', pos - 1) + 1
      applyRangeEdit(lineStart, pos, '')
    },
    deleteCurrentLine: () => {
      const el = textareaRef.current
      if (!el) return
      const current = latestValueRef.current
      const pos = el.selectionStart
      const lineStart = current.lastIndexOf('\n', pos - 1) + 1
      const nextNewline = current.indexOf('\n', pos)
      const lineEnd = nextNewline < 0 ? current.length : nextNewline + 1
      applyRangeEdit(lineStart, lineEnd, '')
    },
    selectCurrentWord: () => {
      const el = textareaRef.current
      if (!el) return
      const current = latestValueRef.current
      const pos = el.selectionStart
      let start = pos
      let end = pos
      while (start > 0 && !/\s/.test(current[start - 1])) start -= 1
      while (end < current.length && !/\s/.test(current[end])) end += 1
      el.setSelectionRange(start, end)
    },
    getValue: () => latestValueRef.current,
  }), [applyRangeEdit, commitValue, onTriggerChange, parseOptions])

  const handleKeyDown = (event: ReactKeyboardEvent<HTMLTextAreaElement>) => {
    const native = event.nativeEvent
    if (onEditorKeyDown?.(native)) return

    // Atomic deletion of recognized inline tokens when caret sits at a token edge.
    if (
      (event.key === 'Backspace' || event.key === 'Delete') &&
      !native.isComposing && native.keyCode !== 229 &&
      !event.metaKey && !event.ctrlKey && !event.altKey && !event.shiftKey
    ) {
      const el = event.currentTarget
      if (el.selectionStart === el.selectionEnd) {
        const pos = el.selectionStart
        const matches = findTokenMatches(latestValueRef.current, parseOptions)
        const target = event.key === 'Backspace'
          ? matches.find((m) => m.to === pos)
          : matches.find((m) => m.from === pos)
        if (target) {
          event.preventDefault()
          applyRangeEdit(target.from, target.to, '')
        }
      }
    }
  }

  return (
    <textarea
      ref={textareaRef}
      value={value}
      disabled={disabled}
      rows={rows}
      placeholder={placeholder}
      inputMode={inputMode}
      enterKeyHint={enterKeyHint}
      autoCapitalize={autoCapitalize}
      style={style}
      data-nova-multiline={multiline ? 'true' : undefined}
      data-empty={value.length === 0 ? 'true' : undefined}
      data-disabled={disabled ? 'true' : undefined}
      className={cn('w-full bg-transparent outline-none', className)}
      onChange={(event) => commitValue(event.target.value, event.target.selectionStart)}
      onSelect={(event) => {
        const el = event.currentTarget
        const trigger = el.selectionStart === el.selectionEnd ? findActiveTrigger(latestValueRef.current, el.selectionStart) : null
        onTriggerChange?.(trigger ? { kind: trigger.kind, query: trigger.query } : null)
      }}
      onKeyDown={handleKeyDown}
    />
  )
})

function findTokenMatches(text: string, options: {
  skills: string[]
  files: string[]
  lore: Array<{ id: string; label: string }>
  styleScenes: string[]
}): TokenMatch[] {
  const matches: TokenMatch[] = []
  const sortedSkills = sortLongestFirst(options.skills)
  const sortedFiles = sortLongestFirst(options.files)
  const sortedLore = [...options.lore].sort((a, b) => b.label.length - a.label.length)
  const sortedStyles = sortLongestFirst(options.styleScenes)

  let index = 0
  while (index < text.length) {
    const ch = text[index]
    if (ch === '/' || ch === '@' || ch === '#') {
      const before = index === 0 ? '' : text[index - 1]
      if (!before || /\s/.test(before)) {
        if (ch === '/') {
          const skill = matchPrefixValue(text, index, '/', sortedSkills)
          if (skill) {
            const to = index + 1 + skill.length
            matches.push({ kind: 'skill', value: skill, label: skill, key: `skill:${skill}`, from: index, to })
            index = to
            continue
          }
        } else if (ch === '@') {
          if (text.startsWith('@资料:', index)) {
            const lore = sortedLore.find((item) => text.startsWith(`@资料:${item.label}`, index) && isBoundaryAt(text, index + 4 + item.label.length))
            if (lore) {
              const to = index + 4 + lore.label.length
              matches.push({ kind: 'lore', value: lore.id, label: lore.label, key: `lore:${lore.id}`, from: index, to })
              index = to
              continue
            }
          }
          const file = matchPrefixValue(text, index, '@', sortedFiles)
          if (file) {
            const to = index + 1 + file.length
            matches.push({ kind: 'file', value: file, label: file, key: `file:${file}`, from: index, to })
            index = to
            continue
          }
        } else if (ch === '#') {
          const style = matchPrefixValue(text, index, '#', sortedStyles)
          if (style) {
            const to = index + 1 + style.length
            matches.push({ kind: 'style', value: style, label: style, key: `style:${style}`, from: index, to })
            index = to
            continue
          }
        }
      }
    }
    index += 1
  }
  return matches
}

function stripReferenceTokens(text: string, matches: TokenMatch[]): string {
  const toStrip = matches.filter((m) => m.kind !== 'skill')
  if (toStrip.length === 0) return text
  let out = ''
  let cursor = 0
  for (const m of toStrip) {
    out += text.slice(cursor, m.from)
    cursor = m.to
  }
  return out + text.slice(cursor)
}

function findActiveTrigger(text: string, cursor: number): ActiveTriggerRange | null {
  const before = text.slice(0, Math.max(0, Math.min(cursor, text.length)))
  const candidates: Array<{ kind: ComposerTriggerKind; match: RegExpExecArray | null }> = [
    { kind: 'slash', match: slashTriggerPattern.exec(before) },
    { kind: 'reference', match: /(^|\s)@([^\s@]*)$/.exec(before) },
    { kind: 'style', match: /(^|\s)#([^\s#]*)$/.exec(before) },
  ]
  for (const { kind, match } of candidates) {
    if (!match) continue
    const prefixLength = match[1]?.length || 0
    return {
      kind,
      query: match[2] || '',
      from: before.length - match[0].length + prefixLength,
      to: before.length,
    }
  }
  return null
}

function tokenPlainText(token: ComposerTokenSpec) {
  const label = token.label || token.value
  if (token.kind === 'skill') return `/${token.value}`
  if (token.kind === 'style') return `#${token.value}`
  if (token.kind === 'lore') return `@资料:${label}`
  return `@${token.value}`
}

function tokenKey(token: ComposerTokenSpec) {
  return `${token.kind}:${token.value}`
}

function matchPrefixValue(text: string, index: number, prefix: string, sortedValues: string[]) {
  for (const value of sortedValues) {
    if (text.startsWith(`${prefix}${value}`, index) && isBoundaryAt(text, index + prefix.length + value.length)) {
      return value
    }
  }
  return ''
}

function isBoundaryAt(text: string, pos: number) {
  const after = text[pos] || ''
  return !after || /\s|[,.;:!?，。！？、；：）)\]}]/.test(after)
}

function sortLongestFirst(values: string[]) {
  return uniqueStrings(values).sort((a, b) => b.length - a.length)
}

function uniqueStrings(values: string[]) {
  return Array.from(new Set(values.map((v) => v.trim()).filter(Boolean)))
}

function dedupeLore(items: Array<{ id: string; label: string }>) {
  const seen = new Set<string>()
  return items.filter((item) => {
    if (!item.id || !item.label || seen.has(item.id)) return false
    seen.add(item.id)
    return true
  })
}
