import { createContext, useContext } from 'react'
import type { LoreItem } from '@/lib/api'

export const LORE_LENS_ATTR = 'data-lore-lens-id'
export const LORE_LENS_CLASS = 'nova-lore-lens-mention'

export interface LoreEntityMatch { from: number; to: number; itemId: string; matchedTerm: string }
export interface LoreEntityMatcher {
  readonly signature: string
  readonly hasTerms: boolean
  readonly itemById: ReadonlyMap<string, LoreItem>
  findMatches(text: string, seenItemIds?: Set<string>): LoreEntityMatch[]
}

interface TrieNode { children: Map<number, TrieNode>; terminal?: { itemId: string; priority: number } }

const ASCII_WORD_ONLY = /^[A-Za-z0-9_]+$/
const IMPORTANCE_RANK: Record<string, number> = { major: 0, important: 1, minor: 2 }

export const LoreLensContext = createContext<LoreEntityMatcher | null>(null)
export const useLoreLensMatcher = (): LoreEntityMatcher | null => useContext(LoreLensContext)

export function isMatchableLoreTerm(raw: string): boolean {
  const term = raw.trim()
  if (!term || /[\r\n]/.test(term) || term.includes('[[') || term.includes(']]')) return false
  return ASCII_WORD_ONLY.test(term) ? term.length >= 3 : Array.from(term).length >= 2
}

export function canQuickCreateLoreName(raw: string, items: readonly LoreItem[]): boolean {
  const term = raw.trim()
  if (!term || /[\r\n]/.test(term) || term.includes('[[') || term.includes(']]')) return false
  const len = Array.from(term).length
  if (len < 2 || len > 24 || !/[\p{L}\p{Nd}]/u.test(term)) return false
  const lower = term.toLowerCase()
  return !items.some(item => item.name.trim().toLowerCase() === lower)
}

/** Single-pass, longest-match-first entity matcher over enabled Lore items with exact UTF-16 offsets. */
export function createLoreEntityMatcher(items: readonly LoreItem[], options: { enabled: boolean; matchKeywords: boolean }): LoreEntityMatcher | null {
  if (!options.enabled || !items.length) return null
  const root: TrieNode = { children: new Map() }
  const itemById = new Map<string, LoreItem>()
  const signatureParts: string[] = [options.matchKeywords ? 'kw1' : 'kw0']
  let termCount = 0

  items.forEach((item, index) => {
    if (!item.enabled) return
    itemById.set(item.id, item)
    const importance = IMPORTANCE_RANK[item.importance] ?? 3
    const insertTerm = (rawTerm: string, isKeyword: boolean) => {
      if (!isMatchableLoreTerm(rawTerm)) return
      const term = rawTerm.trim()
      const priority = (isKeyword ? 1_000_000 : 0) + importance * 100_000 + index
      let node = root
      for (let i = 0; i < term.length; i++) {
        const code = foldCharCode(term.charCodeAt(i))
        let next = node.children.get(code)
        if (!next) { next = { children: new Map() }; node.children.set(code, next) }
        node = next
      }
      if (!node.terminal || priority < node.terminal.priority) node.terminal = { itemId: item.id, priority }
      termCount += 1
      signatureParts.push(`${item.id}:${isKeyword ? 'k' : 'n'}:${term}`)
    }
    insertTerm(item.name, false)
    if (options.matchKeywords && Array.isArray(item.keywords)) item.keywords.forEach(k => insertTerm(k, true))
  })
  if (!termCount) return null

  return {
    signature: signatureParts.join('\u0001'),
    hasTerms: true,
    itemById,
    findMatches(text: string, seenItemIds?: Set<string>): LoreEntityMatch[] {
      if (!text) return []
      const matches: LoreEntityMatch[] = []
      let index = 0
      while (index < text.length) {
        let node = root.children.get(foldCharCode(text.charCodeAt(index)))
        if (!node) { index++; continue }
        let bestEnd = -1, bestItemId = '', cursor = index + 1
        while (node) {
          if (node.terminal && hasValidBoundary(text, index, cursor)) { bestEnd = cursor; bestItemId = node.terminal.itemId }
          if (cursor >= text.length) break
          node = node.children.get(foldCharCode(text.charCodeAt(cursor++)))
        }
        if (bestEnd > index) {
          if (!seenItemIds?.has(bestItemId)) {
            seenItemIds?.add(bestItemId)
            matches.push({ from: index, to: bestEnd, itemId: bestItemId, matchedTerm: text.slice(index, bestEnd) })
          }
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
  const raw = item.content.trim()
  if (!raw) return ''
  const plain = raw
    .replace(/```[\s\S]*?```/g, ' ').replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1').replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
    .replace(/\[\[([^\]]+)\]\]/g, '$1').replace(/^#{1,6}\s+/gm, '').replace(/^>\s?/gm, '').replace(/[*_`~]/g, '').replace(/\s+/g, ' ').trim()
  return plain.length <= 140 ? plain : `${plain.slice(0, 140).trimEnd()}…`
}

const foldCharCode = (code: number) => (code >= 65 && code <= 90 ? code + 32 : code)
const isAsciiWordCode = (c: number) => (c >= 48 && c <= 57) || (c >= 65 && c <= 90) || (c >= 97 && c <= 122) || c === 95
const hasValidBoundary = (text: string, from: number, to: number) =>
  !(isAsciiWordCode(text.charCodeAt(from)) && from > 0 && isAsciiWordCode(text.charCodeAt(from - 1)))
  && !(isAsciiWordCode(text.charCodeAt(to - 1)) && to < text.length && isAsciiWordCode(text.charCodeAt(to)))
