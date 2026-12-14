import { diffChars, diffWords } from 'diff'

export interface InlineEditDiffPart { value: string; kind: 'equal' | 'added' | 'removed' }

const segmenterCache = new Map<string, Intl.Segmenter>()

function resolveWordSegmenter(locale: string): Intl.Segmenter | null {
  if (typeof Intl === 'undefined' || typeof Intl.Segmenter !== 'function') return null
  const key = locale.trim() || 'zh'
  let seg = segmenterCache.get(key)
  if (!seg) {
    try { seg = new Intl.Segmenter(key, { granularity: 'word' }); segmenterCache.set(key, seg) } catch { return null }
  }
  return seg
}

/** Computes word-level prose diff with CJK-aware Intl.Segmenter tokenization. */
export function computeInlineEditDiff(original: string, proposed: string, locale = 'zh', segmenterOverride?: Intl.Segmenter | null): InlineEditDiffPart[] {
  if (original === proposed) return original ? [{ value: original, kind: 'equal' }] : []
  if (!original) return [{ value: proposed, kind: 'added' }]
  if (!proposed) return [{ value: original, kind: 'removed' }]
  const segmenter = segmenterOverride !== undefined ? segmenterOverride : resolveWordSegmenter(locale)
  const changes = segmenter ? diffWords(original, proposed, { intlSegmenter: segmenter }) : diffChars(original, proposed)
  const result: InlineEditDiffPart[] = []
  for (const c of changes) {
    if (!c.value) continue
    const kind: InlineEditDiffPart['kind'] = c.added ? 'added' : c.removed ? 'removed' : 'equal'
    const prev = result.at(-1)
    if (prev?.kind === kind) prev.value += c.value
    else result.push({ value: c.value, kind })
  }
  return result
}
