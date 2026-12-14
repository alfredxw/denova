import type { CommandPaletteEntry, CommandPaletteGroupId, CommandPaletteScope, CommandPaletteSection } from './types'

type NonRecentGroup = Exclude<CommandPaletteGroupId, 'recent'>
const GROUP_ORDER: readonly NonRecentGroup[] = ['actions', 'chapters', 'lore', 'stories', 'routes', 'books', 'settings']
const GROUP_BONUS: Record<NonRecentGroup, number> = { actions: 14, chapters: 14, lore: 14, stories: 14, routes: 12, books: 10, settings: 4 }
const SCOPE_PREFIXES: Record<string, Exclude<CommandPaletteScope, 'all'>> = {
  '>': 'commands', '＞': 'commands',
  '@': 'lore', '＠': 'lore',
  '#': 'content', '＃': 'content',
  '/': 'navigate', '／': 'navigate',
}
const normalize = (value: string) => value.trim().toLowerCase()

export interface PreparedCommandEntry {
  entry: CommandPaletteEntry
  index: number
  titleNorm: string
  subtitleNorm: string
  badgeNorm: string
  keywordsNorm: readonly string[]
  combinedNorm: string
}

export interface ParsedCommandQuery {
  scope: CommandPaletteScope
  query: string
}

export function parseCommandQuery(raw: string): ParsedCommandQuery {
  const trimmed = raw.trimStart()
  if (!trimmed) return { scope: 'all', query: '' }
  const scope = SCOPE_PREFIXES[trimmed[0]]
  return scope
    ? { scope, query: trimmed.slice(1).trim().slice(0, 128) }
    : { scope: 'all', query: trimmed.trim().slice(0, 128) }
}

export function prepareCommandEntries(entries: readonly CommandPaletteEntry[]): PreparedCommandEntry[] {
  return entries.map((entry, index) => {
    const titleNorm = normalize(entry.title)
    const subtitleNorm = entry.subtitle ? normalize(entry.subtitle) : ''
    const badgeNorm = entry.badge ? normalize(entry.badge) : ''
    const keywordsNorm = (entry.keywords ?? []).map(normalize).filter(Boolean)
    return { entry, index, titleNorm, subtitleNorm, badgeNorm, keywordsNorm, combinedNorm: [titleNorm, subtitleNorm, badgeNorm, ...keywordsNorm].filter(Boolean).join(' ') }
  })
}

function subsequenceScore(text: string, query: string): number {
  if (query.length < 2 || query.length > text.length) return 0
  let qIdx = 0, consecutive = 0, maxConsecutive = 0, firstMatch = -1, lastMatch = -1
  for (let tIdx = 0; tIdx < text.length && qIdx < query.length; tIdx++) {
    if (text[tIdx] !== query[qIdx]) continue
    if (firstMatch < 0) firstMatch = tIdx
    consecutive = lastMatch === tIdx - 1 ? consecutive + 1 : 1
    if (consecutive > maxConsecutive) maxConsecutive = consecutive
    lastMatch = tIdx
    qIdx += 1
  }
  if (qIdx !== query.length) return 0
  return 180 + maxConsecutive * 20 + Math.max(0, 40 - (lastMatch - firstMatch + 1 - query.length) * 3) - Math.min(firstMatch, 30)
}

function scoreEntry(p: PreparedCommandEntry, queryNorm: string, tokens: readonly string[], recentRank: number): number {
  let base = 0
  if (tokens.length <= 1) {
    if (p.titleNorm === queryNorm) base = 1000
    else if (p.keywordsNorm.includes(queryNorm)) base = 880
    else if (p.titleNorm.startsWith(queryNorm)) base = 820 - Math.min(p.titleNorm.length, 60)
    else if (p.keywordsNorm.some((kw) => kw.startsWith(queryNorm))) base = 700
    else if (p.titleNorm.includes(queryNorm)) base = 620 - Math.min(p.titleNorm.indexOf(queryNorm), 80)
    else if (p.keywordsNorm.some((kw) => kw.includes(queryNorm))) base = 490
    else if (p.badgeNorm.includes(queryNorm)) base = 460
    else if (p.subtitleNorm.includes(queryNorm)) base = 380 - Math.min(p.subtitleNorm.indexOf(queryNorm), 80)
    else base = subsequenceScore(p.titleNorm, queryNorm)
  } else {
    for (const token of tokens) {
      if (!p.combinedNorm.includes(token)) return 0
      base += p.titleNorm.includes(token) ? 180 : (p.keywordsNorm.some((kw) => kw.includes(token)) || p.badgeNorm.includes(token) ? 130 : 90)
    }
    if (p.titleNorm.includes(queryNorm)) base += 180
  }
  if (base <= 0) return 0
  return base + (recentRank >= 0 ? Math.max(0, 64 - recentRank * 4) : 0) + GROUP_BONUS[p.entry.group] + (p.entry.disabled ? -120 : 0)
}

/** Filters, ranks, and caps entries into display sections so large novels stay responsive. */
export function buildCommandPaletteSections(
  preparedEntries: readonly PreparedCommandEntry[],
  rawQuery: string,
  recentIds: readonly string[],
  currentTargetId?: string | null,
): { scope: CommandPaletteScope; query: string; sections: CommandPaletteSection[] } {
  const { scope, query } = parseCommandQuery(rawQuery)
  const recentRankMap = new Map<string, number>()
  recentIds.forEach((id, i) => { if (!recentRankMap.has(id)) recentRankMap.set(id, i) })

  if (!query) {
    if (scope === 'all') {
      const byId = new Map<string, CommandPaletteEntry>()
      for (const { entry } of preparedEntries) if (!byId.has(entry.id)) byId.set(entry.id, entry)
      const recent: CommandPaletteEntry[] = []
      const shown = new Set<string>()
      for (const id of recentIds) {
        if (recent.length >= 6) break
        if (id === currentTargetId) continue
        const entry = byId.get(id)
        if (!entry || entry.disabled) continue
        recent.push(entry)
        shown.add(entry.id)
      }
      const pick = (group: NonRecentGroup, limit: number) =>
        preparedEntries.filter(({ entry }) => entry.group === group && !shown.has(entry.id)).slice(0, limit).map(({ entry }) => entry)
      const sections: CommandPaletteSection[] = [
        ...(recent.length ? [{ id: 'recent' as const, entries: recent }] : []),
        ...(['actions', 'routes'] as const).flatMap((group) => {
          const list = pick(group, group === 'actions' ? 8 : 6)
          return list.length ? [{ id: group, entries: list }] : []
        }),
      ]
      return { scope, query, sections }
    }

    const grouped = new Map<NonRecentGroup, CommandPaletteEntry[]>()
    const scoped = preparedEntries
      .filter(({ entry }) => entry.scope === scope)
      .sort((a, b) => (recentRankMap.get(a.entry.id) ?? Infinity) - (recentRankMap.get(b.entry.id) ?? Infinity) || a.index - b.index)
      .slice(0, 24)
    for (const { entry } of scoped) grouped.set(entry.group, [...(grouped.get(entry.group) ?? []), entry])
    return { scope, query, sections: GROUP_ORDER.filter((g) => grouped.has(g)).map((id) => ({ id, entries: grouped.get(id)! })) }
  }

  const queryNorm = normalize(query)
  const tokens = queryNorm.split(/\s+/).filter(Boolean)
  const scored: Array<{ prepared: PreparedCommandEntry; score: number }> = []
  for (const prepared of preparedEntries) {
    if (scope !== 'all' && prepared.entry.scope !== scope) continue
    const score = scoreEntry(prepared, queryNorm, tokens, recentRankMap.get(prepared.entry.id) ?? -1)
    if (score > 0) scored.push({ prepared, score })
  }
  scored.sort((a, b) => b.score - a.score || a.prepared.index - b.prepared.index)

  const grouped = new Map<NonRecentGroup, CommandPaletteEntry[]>()
  const bestByGroup = new Map<NonRecentGroup, number>()
  let total = 0
  for (const { prepared, score } of scored) {
    const group = prepared.entry.group
    if (!bestByGroup.has(group)) bestByGroup.set(group, score)
    if (total >= 40) continue
    const list = grouped.get(group) ?? []
    if (list.length >= 8) continue
    list.push(prepared.entry)
    grouped.set(group, list)
    total += 1
  }

  const sections = [...grouped.keys()]
    .sort((a, b) => (bestByGroup.get(b) ?? 0) - (bestByGroup.get(a) ?? 0) || GROUP_ORDER.indexOf(a) - GROUP_ORDER.indexOf(b))
    .map((id) => ({ id, entries: grouped.get(id)! }))
  return { scope, query, sections }
}
