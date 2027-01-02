import { Fragment, forwardRef, useCallback, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type HTMLAttributes, type KeyboardEvent as ReactKeyboardEvent } from 'react'
import { measureLongestLineWidth, parseCssPixels, resolveCompactTextWidth } from '@/lib/text-input-measurement'
import { cn } from '@/lib/utils'

type ComposerTokenKind = 'skill' | 'file' | 'lore' | 'style'
type ComposerTriggerKind = 'slash' | 'reference' | 'style'

export interface ComposerTokenSpec { kind: ComposerTokenKind; value: string; label?: string }
export interface ComposerTrigger { kind: ComposerTriggerKind; query: string }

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
  value: string; onChange: (value: string, draftText: string) => void; onTriggerChange?: (trigger: ComposerTrigger | null) => void
  onTokenRemove?: (token: ComposerTokenSpec) => void; onEditorKeyDown?: (event: KeyboardEvent) => boolean
  knownSkills?: string[]; knownFiles?: string[]; knownLore?: Array<{ id: string; label: string }>; knownStyleScenes?: string[]
  externalTokens?: ComposerTokenSpec[]; placeholder?: string; disabled?: boolean; rows?: number; minRows?: number; maxRows?: number
  multilineMode?: 'auto' | 'sticky-until-empty' | 'always'; inputMode?: HTMLAttributes<HTMLTextAreaElement>['inputMode']
  enterKeyHint?: HTMLAttributes<HTMLTextAreaElement>['enterKeyHint']; autoCapitalize?: string; className?: string; style?: CSSProperties
}

interface TokenMatch extends ComposerTokenSpec { key: string; from: number; to: number }

// Chinese keyboards place `/` and `、` on the same key; treat both as slash shortcuts.
const TRIGGER_PATTERNS: Array<[ComposerTriggerKind, RegExp]> = [
  ['slash', /(^|\s)[/、]([^\s/、]*)$/],
  ['reference', /(^|\s)@([^\s@]*)$/],
  ['style', /(^|\s)#([^\s#]*)$/],
]

const uniqueStrings = (values: string[]) => Array.from(new Set(values.map((v) => v.trim()).filter(Boolean)))
const sortLongestFirst = (values: string[]) => uniqueStrings(values).sort((a, b) => b.length - a.length)
const tokenKey = (t: ComposerTokenSpec) => `${t.kind}:${t.value}`
const tokenPlainText = (t: ComposerTokenSpec) =>
  t.kind === 'skill' ? `/${t.value}` : t.kind === 'style' ? `#${t.value}` : t.kind === 'lore' ? `@资料:${t.label || t.value}` : `@${t.value}`
const isBoundaryAt = (text: string, pos: number) => !text[pos] || /\s|[,.;:!?，。！？、；：）)\]}]/.test(text[pos])

export const ComposerTokenInput = forwardRef<ComposerTokenInputHandle, ComposerTokenInputProps>(function ComposerTokenInput({
  value, onChange, onTriggerChange, onTokenRemove, onEditorKeyDown, knownSkills = [], knownFiles = [], knownLore = [],
  knownStyleScenes = [], externalTokens = [], placeholder = '', disabled = false, rows = 1, minRows = 1, maxRows = 10,
  multilineMode = 'auto', inputMode, enterKeyHint, autoCapitalize, className, style,
}, ref) {
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)
  const mirrorRef = useRef<HTMLDivElement | null>(null)
  const latestValueRef = useRef(value)
  const [multiline, setMultiline] = useState(multilineMode === 'always')
  const [containerWidth, setContainerWidth] = useState(0)

  const parseOptions = useMemo(() => {
    const seenLore = new Set<string>()
    const lore = [...knownLore, ...externalTokens.filter((t) => t.kind === 'lore').map((t) => ({ id: t.value, label: t.label || t.value }))]
      .filter((item) => Boolean(item.id && item.label && !seenLore.has(item.id) && seenLore.add(item.id)))
      .sort((a, b) => b.label.length - a.label.length)
    return {
      skills: sortLongestFirst([...knownSkills, ...externalTokens.filter((t) => t.kind === 'skill').map((t) => t.value)]),
      files: sortLongestFirst([...knownFiles, ...externalTokens.filter((t) => t.kind === 'file').map((t) => t.value)]),
      lore,
      styleScenes: sortLongestFirst([...knownStyleScenes, ...externalTokens.filter((t) => t.kind === 'style').map((t) => t.value)]),
    }
  }, [externalTokens, knownFiles, knownLore, knownSkills, knownStyleScenes])

  const prevTokensRef = useRef<Map<string, ComposerTokenSpec>>(new Map())
  const syncedExternalKeysRef = useRef<Set<string>>(new Set())
  const emitTrigger = useCallback((text: string, pos: number) => {
    const tr = findActiveTrigger(text, pos)
    onTriggerChange?.(tr ? { kind: tr.kind, query: tr.query } : null)
  }, [onTriggerChange])

  const commitValue = useCallback((next: string, cursor?: number) => {
    const prevTokens = prevTokensRef.current
    const nextMatches = findTokenMatches(next, parseOptions)
    const nextMap = new Map(nextMatches.map((m) => [m.key, { kind: m.kind, value: m.value, label: m.label }] as const))
    prevTokensRef.current = nextMap
    if (onTokenRemove) for (const [key, token] of prevTokens) if (!nextMap.has(key)) onTokenRemove({ kind: token.kind, value: token.value })
    latestValueRef.current = next
    onChange(next, stripReferenceTokens(next, nextMatches))
    const el = textareaRef.current
    if (el && cursor !== undefined) { el.value = next; el.setSelectionRange(cursor, cursor) }
    emitTrigger(next, cursor ?? el?.selectionStart ?? next.length)
  }, [emitTrigger, onChange, onTokenRemove, parseOptions])

  const tokenMatches = useMemo(() => findTokenMatches(value, parseOptions), [parseOptions, value])

  useEffect(() => {
    latestValueRef.current = value
    prevTokensRef.current = new Map(tokenMatches.map((m) => [m.key, { kind: m.kind, value: m.value, label: m.label }] as const))
  }, [tokenMatches, value])

  // Sync newly added external reference tokens (file/lore/style) into the composer draft.
  useEffect(() => {
    const activeExternalKeys = new Set(externalTokens.map(tokenKey))
    for (const key of syncedExternalKeysRef.current) {
      if (!activeExternalKeys.has(key)) syncedExternalKeysRef.current.delete(key)
    }
    if (!externalTokens.length) return
    const cur = latestValueRef.current
    const existing = new Set(findTokenMatches(cur, parseOptions).map((m) => m.key))
    const missing = externalTokens.filter((t) => {
      const k = tokenKey(t)
      if (!t.value.trim()) return false
      if (existing.has(k)) { syncedExternalKeysRef.current.add(k); return false }
      return !syncedExternalKeysRef.current.has(k)
    })
    if (!missing.length) return
    for (const t of missing) syncedExternalKeysRef.current.add(tokenKey(t))
    const suffix = missing.map((t) => `${tokenPlainText(t)} `).join('')
    const sep = cur && !/\s$/.test(cur) ? ' ' : ''
    commitValue(`${cur}${sep}${suffix}`, cur.length + sep.length + suffix.length)
  }, [commitValue, externalTokens, parseOptions])

  const syncHeight = useCallback(() => {
    const el = textareaRef.current
    if (!el) return
    const computed = window.getComputedStyle(el)
    const lineHeight = parseCssPixels(computed.lineHeight) || 24
    const padY = parseCssPixels(computed.paddingTop) + parseCssPixels(computed.paddingBottom)
    const minH = Math.max(1, minRows) * lineHeight + padY
    const maxH = Math.max(minRows, maxRows) * lineHeight + padY
    el.style.height = 'auto'
    el.style.height = `${Math.min(Math.max(el.scrollHeight, minH), maxH)}px`
    el.style.overflowY = el.scrollHeight > maxH ? 'auto' : 'hidden'
    const mirror = mirrorRef.current
    if (mirror) {
      if (el.clientWidth > 0) mirror.style.width = `${el.clientWidth}px`
      mirror.scrollTop = el.scrollTop
      mirror.scrollLeft = el.scrollLeft
    }
    if (multilineMode === 'always') { setMultiline(true); return }
    const text = latestValueRef.current
    if (!text) { setMultiline(false); return }
    if (text.includes('\n')) { setMultiline(true); return }
    const availableWidth = resolveCompactTextWidth(el, computed)
    const wraps = availableWidth > 0 && measureLongestLineWidth(text, computed) > availableWidth
    setMultiline((cur) => wraps || (multilineMode === 'sticky-until-empty' ? cur : false))
  }, [maxRows, minRows, multilineMode])

  useLayoutEffect(syncHeight, [containerWidth, syncHeight, value])
  useEffect(() => {
    const el = textareaRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver((entries) => { const w = Math.round(entries[0]?.contentRect.width || 0); setContainerWidth((p) => (p === w ? p : w)) })
    observer.observe(el)
    return () => observer.disconnect()
  }, [])

  const applyRangeEdit = useCallback((from: number, to: number, insertion: string) => {
    const cur = latestValueRef.current
    const start = Math.max(0, Math.min(from, cur.length))
    const end = Math.max(start, Math.min(to, cur.length))
    commitValue(`${cur.slice(0, start)}${insertion}${cur.slice(end)}`, start + insertion.length)
  }, [commitValue])

  const replaceActive = useCallback((insertion: string) => {
    const cur = latestValueRef.current
    const el = textareaRef.current
    const pos = el && document.activeElement === el ? el.selectionStart : cur.length
    const tr = findActiveTrigger(cur, pos)
    applyRangeEdit(tr ? tr.from : pos, tr ? tr.to : pos, insertion)
  }, [applyRangeEdit])

  useImperativeHandle(ref, () => ({
    focus: () => textareaRef.current?.focus(),
    select: () => { textareaRef.current?.focus(); textareaRef.current?.select() },
    setSelectionRange: (start, end) => {
      const el = textareaRef.current
      if (!el) return
      el.setSelectionRange(start, end)
      if (start === end) emitTrigger(latestValueRef.current, start)
      else onTriggerChange?.(null)
    },
    replaceActiveTriggerText: (text) => replaceActive(text),
    replaceActiveTriggerWithToken: (token) => { replaceActive(`${tokenPlainText(token)} `); textareaRef.current?.focus() },
    ensureTokens: (tokens) => {
      const cur = latestValueRef.current
      const existing = new Set(findTokenMatches(cur, parseOptions).map((m) => m.key))
      const missing = tokens.filter((t) => t.value.trim() && !existing.has(tokenKey(t)))
      if (!missing.length) return
      const suffix = missing.map((t) => `${tokenPlainText(t)} `).join('')
      const sep = cur && !/\s$/.test(cur) ? ' ' : ''
      commitValue(`${cur}${sep}${suffix}`, cur.length + sep.length + suffix.length)
      textareaRef.current?.focus()
    },
    deleteToLineStart: () => {
      const el = textareaRef.current
      if (!el) return
      applyRangeEdit(latestValueRef.current.lastIndexOf('\n', el.selectionStart - 1) + 1, el.selectionStart, '')
    },
    deleteCurrentLine: () => {
      const el = textareaRef.current
      if (!el) return
      const cur = latestValueRef.current, pos = el.selectionStart
      const nextNl = cur.indexOf('\n', pos)
      applyRangeEdit(cur.lastIndexOf('\n', pos - 1) + 1, nextNl < 0 ? cur.length : nextNl + 1, '')
    },
    selectCurrentWord: () => {
      const el = textareaRef.current
      if (!el) return
      const cur = latestValueRef.current
      let start = el.selectionStart, end = el.selectionStart
      while (start > 0 && !/\s/.test(cur[start - 1])) start -= 1
      while (end < cur.length && !/\s/.test(cur[end])) end += 1
      el.setSelectionRange(start, end)
    },
    getValue: () => latestValueRef.current,
  }), [applyRangeEdit, commitValue, emitTrigger, onTriggerChange, parseOptions, replaceActive])

  const handleKeyDown = (e: ReactKeyboardEvent<HTMLTextAreaElement>) => {
    const native = e.nativeEvent
    if (onEditorKeyDown?.(native)) return
    if ((e.key === 'Backspace' || e.key === 'Delete') && !native.isComposing && native.keyCode !== 229 && !e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey) {
      const el = e.currentTarget
      if (el.selectionStart === el.selectionEnd) {
        const pos = el.selectionStart
        const target = findTokenMatches(latestValueRef.current, parseOptions).find((m) => (e.key === 'Backspace' ? m.to === pos : m.from === pos))
        if (target) { e.preventDefault(); applyRangeEdit(target.from, target.to, '') }
      }
    }
  }

  const syncMirrorScroll = useCallback(() => {
    const el = textareaRef.current
    const mirror = mirrorRef.current
    if (!el || !mirror) return
    mirror.scrollTop = el.scrollTop
    mirror.scrollLeft = el.scrollLeft
  }, [])

  const hasTokens = tokenMatches.length > 0
  const highlightedSegments = useMemo(() => {
    if (!hasTokens) return null
    const parts: Array<{ text: string; token: boolean; key: string }> = []
    let cursor = 0
    for (const m of tokenMatches) {
      if (m.from > cursor) parts.push({ text: value.slice(cursor, m.from), token: false, key: `t-${cursor}` })
      parts.push({ text: value.slice(m.from, m.to), token: true, key: `tok-${m.from}-${m.key}` })
      cursor = m.to
    }
    if (cursor < value.length) parts.push({ text: value.slice(cursor), token: false, key: `t-${cursor}` })
    return parts
  }, [hasTokens, tokenMatches, value])

  return (
    <div className="relative w-full min-w-0">
      {hasTokens && highlightedSegments && (
        <div
          ref={mirrorRef}
          aria-hidden="true"
          style={style}
          className={cn(
            'nova-composer-token-mirror pointer-events-none absolute inset-y-0 left-0 w-full overflow-hidden whitespace-pre-wrap break-words bg-transparent text-[var(--nova-text)]',
            className,
          )}
        >
          {highlightedSegments.map((seg) => (
            seg.token
              ? <span key={seg.key} className="nova-composer-token">{seg.text}</span>
              : <Fragment key={seg.key}>{seg.text}</Fragment>
          ))}
          {value.endsWith('\n') ? '\n' : ''}
        </div>
      )}
      <textarea
        ref={textareaRef} value={value} disabled={disabled} rows={rows} placeholder={placeholder}
        inputMode={inputMode} enterKeyHint={enterKeyHint} autoCapitalize={autoCapitalize} style={style}
        data-nova-multiline={multiline ? 'true' : undefined} data-empty={value.length === 0 ? 'true' : undefined} data-disabled={disabled ? 'true' : undefined}
        className={cn(
          'relative z-10 block w-full break-words bg-transparent outline-none',
          className,
          hasTokens && 'text-transparent caret-[var(--nova-text)] selection:bg-[color-mix(in_srgb,var(--nova-accent-blue)_26%,transparent)] selection:text-transparent',
        )}
        onScroll={syncMirrorScroll}
        onChange={(e) => {
          // Leave native selection intact: collapsing the marked range cancels IME composition in WebKit.
          commitValue(e.currentTarget.value)
          syncMirrorScroll()
        }}
        onSelect={(e) => { const el = e.currentTarget; if (el.selectionStart === el.selectionEnd) emitTrigger(latestValueRef.current, el.selectionStart); else onTriggerChange?.(null) }}
        onKeyDown={handleKeyDown}
      />
    </div>
  )
})

function findTokenMatches(text: string, opts: { skills: string[]; files: string[]; lore: Array<{ id: string; label: string }>; styleScenes: string[] }): TokenMatch[] {
  const matches: TokenMatch[] = []
  const matchPrefix = (idx: number, prefix: string, vals: string[]) => vals.find((v) => text.startsWith(`${prefix}${v}`, idx) && isBoundaryAt(text, idx + prefix.length + v.length)) || ''
  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i]
    if ((ch !== '/' && ch !== '@' && ch !== '#') || (i > 0 && !/\s/.test(text[i - 1]))) continue
    if (ch === '/') {
      const v = matchPrefix(i, '/', opts.skills)
      if (v) { matches.push({ kind: 'skill', value: v, label: v, key: `skill:${v}`, from: i, to: i + 1 + v.length }); i += v.length }
    } else if (ch === '@') {
      const lore = text.startsWith('@资料:', i) ? opts.lore.find((l) => text.startsWith(`@资料:${l.label}`, i) && isBoundaryAt(text, i + 4 + l.label.length)) : undefined
      if (lore) { matches.push({ kind: 'lore', value: lore.id, label: lore.label, key: `lore:${lore.id}`, from: i, to: i + 4 + lore.label.length }); i += 3 + lore.label.length; continue }
      const v = matchPrefix(i, '@', opts.files)
      if (v) { matches.push({ kind: 'file', value: v, label: v, key: `file:${v}`, from: i, to: i + 1 + v.length }); i += v.length }
    } else {
      const v = matchPrefix(i, '#', opts.styleScenes)
      if (v) { matches.push({ kind: 'style', value: v, label: v, key: `style:${v}`, from: i, to: i + 1 + v.length }); i += v.length }
    }
  }
  return matches
}

function stripReferenceTokens(text: string, matches: TokenMatch[]): string {
  const toStrip = matches.filter((m) => m.kind !== 'skill')
  if (!toStrip.length) return text
  let out = '', cursor = 0
  for (const m of toStrip) { out += text.slice(cursor, m.from); cursor = m.to }
  return out + text.slice(cursor)
}

function findActiveTrigger(text: string, cursor: number): (ComposerTrigger & { from: number; to: number }) | null {
  const before = text.slice(0, Math.max(0, Math.min(cursor, text.length)))
  for (const [kind, pattern] of TRIGGER_PATTERNS) {
    const m = pattern.exec(before)
    if (m) return { kind, query: m[2] || '', from: before.length - m[0].length + (m[1]?.length || 0), to: before.length }
  }
  return null
}
