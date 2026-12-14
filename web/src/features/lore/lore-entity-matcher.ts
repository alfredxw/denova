import { createContext, useContext } from 'react'
import type { LoreItem } from '@/lib/api'

export const LORE_LENS_ATTR = 'data-lore-lens-id', LORE_LENS_CLASS = 'nova-lore-lens-mention'
export interface LoreEntityMatch { from: number; to: number; itemId: string; matchedTerm: string }
export interface LoreEntityMatcher {
  readonly signature: string; readonly hasTerms: boolean; readonly itemById: ReadonlyMap<string, LoreItem>
  findMatches(text: string, seenItemIds?: Set<string>): LoreEntityMatch[]
}
interface TrieNode { children: Map<number, TrieNode>; terminal?: { itemId: string; priority: number } }

const IMPORTANCE_RANK: Record<string, number> = { major: 0, important: 1, minor: 2 }
const fold = (c: number) => (c >= 65 && c <= 90 ? c + 32 : c)
const isAsciiWord = (c: number) => (c >= 48 && c <= 57) || (c >= 65 && c <= 90) || (c >= 97 && c <= 122) || c === 95
const cleanTerm = (raw: string) => { const t = raw.trim(); return !t || /[\r\n]/.test(t) || t.includes('[[') || t.includes(']]') ? '' : t }
const validBound = (text: string, from: number, to: number) =>
  !(isAsciiWord(text.charCodeAt(from)) && from > 0 && isAsciiWord(text.charCodeAt(from - 1)))
  && !(isAsciiWord(text.charCodeAt(to - 1)) && to < text.length && isAsciiWord(text.charCodeAt(to)))

export const LoreLensContext = createContext<LoreEntityMatcher | null>(null)
export const useLoreLensMatcher = (): LoreEntityMatcher | null => useContext(LoreLensContext)
export const isMatchableLoreTerm = (raw: string) => {
  const term = cleanTerm(raw)
  return Boolean(term) && (/^[A-Za-z0-9_]+$/.test(term) ? term.length >= 3 : Array.from(term).length >= 2)
}
export const canQuickCreateLoreName = (raw: string, items: readonly LoreItem[]) => {
  const term = cleanTerm(raw), len = Array.from(term).length
  return len >= 2 && len <= 24 && /[\p{L}\p{Nd}]/u.test(term) && !items.some(i => i.name.trim().toLowerCase() === term.toLowerCase())
}

/** Single-pass, longest-match-first entity matcher over enabled Lore items with exact UTF-16 offsets. */
export function createLoreEntityMatcher(items: readonly LoreItem[], options: { enabled: boolean; matchKeywords: boolean }): LoreEntityMatcher | null {
  if (!options.enabled || !items.length) return null
  const root: TrieNode = { children: new Map() }, itemById = new Map<string, LoreItem>(), sig: string[] = [options.matchKeywords ? 'kw1' : 'kw0']
  let count = 0
  items.forEach((item, idx) => {
    if (!item.enabled) return
    itemById.set(item.id, item)
    const imp = IMPORTANCE_RANK[item.importance] ?? 3
    const insert = (raw: string, kw: boolean) => {
      if (!isMatchableLoreTerm(raw)) return
      const term = raw.trim(), priority = (kw ? 1_000_000 : 0) + imp * 100_000 + idx
      let node = root
      for (let i = 0; i < term.length; i++) {
        const code = fold(term.charCodeAt(i))
        let next = node.children.get(code)
        if (!next) node.children.set(code, next = { children: new Map() })
        node = next
      }
      if (!node.terminal || priority < node.terminal.priority) node.terminal = { itemId: item.id, priority }
      count++; sig.push(`${item.id}:${kw ? 'k' : 'n'}:${term}`)
    }
    insert(item.name, false)
    if (options.matchKeywords && Array.isArray(item.keywords)) item.keywords.forEach(k => insert(k, true))
  })
  if (!count) return null
  return {
    signature: sig.join('\u0001'), hasTerms: true, itemById,
    findMatches(text: string, seen?: Set<string>): LoreEntityMatch[] {
      const matches: LoreEntityMatch[] = []
      for (let index = 0; index < text.length;) {
        let node = root.children.get(fold(text.charCodeAt(index))), bestEnd = -1, bestId = '', cursor = index + 1
        while (node) {
          if (node.terminal && validBound(text, index, cursor)) { bestEnd = cursor; bestId = node.terminal.itemId }
          if (cursor >= text.length) break
          node = node.children.get(fold(text.charCodeAt(cursor++)))
        }
        if (bestEnd > index) {
          if (!seen?.has(bestId)) { seen?.add(bestId); matches.push({ from: index, to: bestEnd, itemId: bestId, matchedTerm: text.slice(index, bestEnd) }) }
          index = bestEnd
        } else index++
      }
      return matches
    },
  }
}

export function loreLensExcerpt(item: LoreItem): string {
  const brief = item.brief_description.trim()
  if (brief) return brief
  const plain = item.content.trim()
    .replace(/```[\s\S]*?```/g, ' ').replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1').replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
    .replace(/\[\[([^\]]+)\]\]/g, '$1').replace(/^#{1,6}\s+/gm, '').replace(/^>\s?/gm, '').replace(/[*_`~]/g, '').replace(/\s+/g, ' ').trim()
  return plain.length <= 140 ? plain : `${plain.slice(0, 140).trimEnd()}…`
}
