import { diffLines } from 'diff'

export interface LineDiffStats { additions: number; deletions: number }

const logicalLines = (value: string) => (value ? value.split('\n').length - (value.endsWith('\n') ? 1 : 0) : 0)

/** Counts logical lines changed between two server-provided snapshots. */
export function lineDiffStats(before: string, after: string): LineDiffStats {
  let additions = 0, deletions = 0
  for (const part of diffLines(before, after)) {
    if (part.added) additions += part.count ?? logicalLines(part.value)
    if (part.removed) deletions += part.count ?? logicalLines(part.value)
  }
  return { additions, deletions }
}
