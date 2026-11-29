import type {
  CommandPaletteEntry,
  CommandPaletteGroupId,
  CommandPaletteScope,
  CommandPaletteSection,
} from './types'

const MAX_RECENT_EMPTY = 6
const MAX_ACTIONS_EMPTY = 8
const MAX_ROUTES_EMPTY = 6
const MAX_SCOPED_EMPTY = 24
const MAX_PER_GROUP = 8
const MAX_TOTAL_RESULTS = 40
const MAX_QUERY_LENGTH = 128

const GROUP_DISPLAY_ORDER: readonly Exclude<CommandPaletteGroupId, 'recent'>[] = [
  'actions',
  'chapters',
  'lore',
  'stories',
  'routes',
  'books',
  'settings',
]

const GROUP_PRIORITY_BONUS: Record<Exclude<CommandPaletteGroupId, 'recent'>, number> = {
  actions: 14,
  chapters: 14,
  lore: 14,
  stories: 14,
  routes: 12,
  books: 10,
  settings: 4,
}

const SCOPE_PREFIXES: Record<string, Exclude<CommandPaletteScope, 'all'>> = {
  '>': 'commands',
  '＞': 'commands',
  '@': 'lore',
  '＠': 'lore',
  '#': 'content',
  '＃': 'content',
  '/': 'navigate',
  '／': 'navigate',
}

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

function normalizeText(value: string): string {
  return value.trim().toLowerCase()
}

export function parseCommandQuery(raw: string): ParsedCommandQuery {
  const trimmedStart = raw.trimStart()
  if (!trimmedStart) return { scope: 'all', query: '' }
  const prefixScope = SCOPE_PREFIXES[trimmedStart[0]]
  if (prefixScope) {
    return {
      scope: prefixScope,
      query: trimmedStart.slice(1).trim().slice(0, MAX_QUERY_LENGTH),
    }
  }
  return {
    scope: 'all',
    query: trimmedStart.trim().slice(0, MAX_QUERY_LENGTH),
  }
}

export function prepareCommandEntries(entries: readonly CommandPaletteEntry[]): PreparedCommandEntry[] {
  return entries.map((entry, index) => {
    const titleNorm = normalizeText(entry.title)
    const subtitleNorm = entry.subtitle ? normalizeText(entry.subtitle) : ''
    const badgeNorm = entry.badge ? normalizeText(entry.badge) : ''
    const keywordsNorm = (entry.keywords ?? []).map(normalizeText).filter(Boolean)
    const combinedNorm = [titleNorm, subtitleNorm, badgeNorm, ...keywordsNorm].filter(Boolean).join(' ')
    return {
      entry,
      index,
      titleNorm,
      subtitleNorm,
      badgeNorm,
      keywordsNorm,
      combinedNorm,
    }
  })
}

/** Ordered subsequence score for short abbreviations (e.g. "ch12", "st"); returns 0 on miss. */
function subsequenceScore(text: string, query: string): number {
  if (query.length < 2 || query.length > text.length) return 0
  let qIdx = 0
  let consecutive = 0
  let maxConsecutive = 0
  let firstMatch = -1
  let lastMatch = -1
  for (let tIdx = 0; tIdx < text.length && qIdx < query.length; tIdx++) {
    if (text[tIdx] === query[qIdx]) {
      if (firstMatch < 0) firstMatch = tIdx
      if (lastMatch === tIdx - 1) consecutive += 1
      else consecutive = 1
      if (consecutive > maxConsecutive) maxConsecutive = consecutive
      lastMatch = tIdx
      qIdx += 1
    }
  }
  if (qIdx !== query.length) return 0
  const span = lastMatch - firstMatch + 1
  const compactness = Math.max(0, 40 - (span - query.length) * 3)
  return 180 + maxConsecutive * 20 + compactness - Math.min(firstMatch, 30)
}

function scoreSingleToken(prepared: PreparedCommandEntry, token: string): number {
  const { titleNorm, subtitleNorm, badgeNorm, keywordsNorm } = prepared
  if (titleNorm === token) return 1000
  if (keywordsNorm.includes(token)) return 880
  if (titleNorm.startsWith(token)) return 820 - Math.min(titleNorm.length, 60)
  if (keywordsNorm.some((kw) => kw.startsWith(token))) return 700

  const titlePos = titleNorm.indexOf(token)
  if (titlePos >= 0) return 620 - Math.min(titlePos, 80)

  if (keywordsNorm.some((kw) => kw.includes(token))) return 490
  if (badgeNorm.includes(token)) return 460

  const subtitlePos = subtitleNorm.indexOf(token)
  if (subtitlePos >= 0) return 380 - Math.min(subtitlePos, 80)

  return subsequenceScore(titleNorm, token)
}

function scorePreparedEntry(
  prepared: PreparedCommandEntry,
  queryNorm: string,
  tokens: readonly string[],
  recentRank: number,
): number {
  let base = 0
  if (tokens.length <= 1) {
    base = scoreSingleToken(prepared, queryNorm)
  } else {
    let total = 0
    for (const token of tokens) {
      if (!prepared.combinedNorm.includes(token)) return 0
      if (prepared.titleNorm.includes(token)) total += 180
      else if (prepared.keywordsNorm.some((kw) => kw.includes(token)) || prepared.badgeNorm.includes(token)) total += 130
      else total += 90
    }
    if (prepared.titleNorm.includes(queryNorm)) total += 180
    base = total
  }
  if (base <= 0) return 0

  const mruBoost = recentRank >= 0 ? Math.max(0, 64 - recentRank * 4) : 0
  const groupBonus = GROUP_PRIORITY_BONUS[prepared.entry.group]
  const disabledPenalty = prepared.entry.disabled ? -120 : 0
  return base + mruBoost + groupBonus + disabledPenalty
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
  recentIds.forEach((id, index) => {
    if (!recentRankMap.has(id)) recentRankMap.set(id, index)
  })

  if (!query) {
    if (scope === 'all') {
      return {
        scope,
        query,
        sections: buildEmptyAllSections(preparedEntries, recentIds, currentTargetId),
      }
    }
    return {
      scope,
      query,
      sections: buildEmptyScopedSections(preparedEntries, scope, recentRankMap),
    }
  }

  const queryNorm = normalizeText(query)
  const tokens = queryNorm.split(/\s+/).filter(Boolean)
  const scored: Array<{ prepared: PreparedCommandEntry; score: number }> = []

  for (const prepared of preparedEntries) {
    if (scope !== 'all' && prepared.entry.scope !== scope) continue
    const score = scorePreparedEntry(prepared, queryNorm, tokens, recentRankMap.get(prepared.entry.id) ?? -1)
    if (score > 0) scored.push({ prepared, score })
  }

  scored.sort((a, b) => b.score - a.score || a.prepared.index - b.prepared.index)

  const grouped = new Map<Exclude<CommandPaletteGroupId, 'recent'>, CommandPaletteEntry[]>()
  let total = 0
  for (const { prepared } of scored) {
    if (total >= MAX_TOTAL_RESULTS) break
    const list = grouped.get(prepared.entry.group) ?? []
    if (list.length >= MAX_PER_GROUP) continue
    list.push(prepared.entry)
    grouped.set(prepared.entry.group, list)
    total += 1
  }

  // Order groups by their strongest hit so the best match is always the first highlighted item.
  const bestScoreByGroup = new Map<Exclude<CommandPaletteGroupId, 'recent'>, number>()
  for (const { prepared, score } of scored) {
    if (!bestScoreByGroup.has(prepared.entry.group)) {
      bestScoreByGroup.set(prepared.entry.group, score)
    }
  }

  const orderedGroups = Array.from(grouped.keys()).sort((a, b) => {
    const scoreDiff = (bestScoreByGroup.get(b) ?? 0) - (bestScoreByGroup.get(a) ?? 0)
    if (scoreDiff !== 0) return scoreDiff
    return GROUP_DISPLAY_ORDER.indexOf(a) - GROUP_DISPLAY_ORDER.indexOf(b)
  })

  const sections: CommandPaletteSection[] = orderedGroups.map((group) => ({
    id: group,
    entries: grouped.get(group) ?? [],
  }))

  return { scope, query, sections }
}

function buildEmptyAllSections(
  preparedEntries: readonly PreparedCommandEntry[],
  recentIds: readonly string[],
  currentTargetId?: string | null,
): CommandPaletteSection[] {
  const byId = new Map<string, CommandPaletteEntry>()
  for (const { entry } of preparedEntries) {
    if (!byId.has(entry.id)) byId.set(entry.id, entry)
  }

  const recentEntries: CommandPaletteEntry[] = []
  const shownIds = new Set<string>()
  for (const id of recentIds) {
    if (recentEntries.length >= MAX_RECENT_EMPTY) break
    if (id === currentTargetId) continue
    const entry = byId.get(id)
    if (!entry || entry.disabled) continue
    recentEntries.push(entry)
    shownIds.add(entry.id)
  }

  const actionEntries = preparedEntries
    .filter(({ entry }) => entry.group === 'actions' && !shownIds.has(entry.id))
    .slice(0, MAX_ACTIONS_EMPTY)
    .map(({ entry }) => entry)

  const routeEntries = preparedEntries
    .filter(({ entry }) => entry.group === 'routes' && !shownIds.has(entry.id))
    .slice(0, MAX_ROUTES_EMPTY)
    .map(({ entry }) => entry)

  const sections: CommandPaletteSection[] = []
  if (recentEntries.length > 0) sections.push({ id: 'recent', entries: recentEntries })
  if (actionEntries.length > 0) sections.push({ id: 'actions', entries: actionEntries })
  if (routeEntries.length > 0) sections.push({ id: 'routes', entries: routeEntries })
  return sections
}

function buildEmptyScopedSections(
  preparedEntries: readonly PreparedCommandEntry[],
  scope: Exclude<CommandPaletteScope, 'all'>,
  recentRankMap: ReadonlyMap<string, number>,
): CommandPaletteSection[] {
  const scoped = preparedEntries
    .filter(({ entry }) => entry.scope === scope)
    .sort((a, b) => {
      const rankA = recentRankMap.get(a.entry.id)
      const rankB = recentRankMap.get(b.entry.id)
      if (rankA !== undefined && rankB !== undefined) return rankA - rankB
      if (rankA !== undefined) return -1
      if (rankB !== undefined) return 1
      return a.index - b.index
    })

  const grouped = new Map<Exclude<CommandPaletteGroupId, 'recent'>, CommandPaletteEntry[]>()
  let total = 0
  for (const { entry } of scoped) {
    if (total >= MAX_SCOPED_EMPTY) break
    const list = grouped.get(entry.group) ?? []
    list.push(entry)
    grouped.set(entry.group, list)
    total += 1
  }

  return GROUP_DISPLAY_ORDER
    .filter((group) => (grouped.get(group)?.length ?? 0) > 0)
    .map((group) => ({ id: group, entries: grouped.get(group)! }))
}
