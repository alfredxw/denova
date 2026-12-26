import { diffLines } from 'diff'

export interface LineDiffStats { additions: number; deletions: number }

const logicalLines = (value: string) => (value ? value.split('\n').length - (value.endsWith('\n') ? 1 : 0) : 0)

/** Counts logical lines changed between two server-provided snapshots. */
export function lineDiffStats(before: string, after: string): LineDiffStats {
  if (before === after) return { additions: 0, deletions: 0 }
  if (!before) return { additions: logicalLines(after), deletions: 0 }
  if (!after) return { additions: 0, deletions: logicalLines(before) }
  let additions = 0, deletions = 0
  for (const part of diffLines(before, after)) {
    if (part.added) additions += part.count ?? logicalLines(part.value)
    if (part.removed) deletions += part.count ?? logicalLines(part.value)
  }
  return { additions, deletions }
}
