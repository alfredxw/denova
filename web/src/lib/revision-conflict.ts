import { APIError } from '@/lib/api-client'

const MAX_REVISION_SAVE_ATTEMPTS = 3

/** Revision mismatches are internal concurrency signals that callers may reload and rebase. */
export function isRevisionConflict(error: unknown): error is APIError {
  if (!(error instanceof APIError)) return false
  return error.code ? error.code === 'revision_conflict' || error.code === 'api.resource.revisionConflict' : error.status === 409 || error.status === 412
}

/** Retries an explicit revisioned write after replaying its local change over the latest snapshot. */
export async function saveWithRevisionRecovery<Value, Saved>(options: {
  baseline: Value; draft: Value; revision?: string
  save: (draft: Value, revision?: string) => Promise<Saved>
  loadLatest: () => Promise<{ value: Value; revision?: string }>
  rebase: (baseline: Value, draft: Value, latest: Value) => Value | Promise<Value>
}): Promise<Saved> {
  let { baseline, draft, revision } = options
  for (let attempt = 1; ; attempt += 1) {
    try { return await options.save(draft, revision) } catch (error) {
      if (!isRevisionConflict(error) || attempt >= MAX_REVISION_SAVE_ATTEMPTS) throw error
      const latest = await options.loadLatest()
      draft = await options.rebase(baseline, draft, latest.value)
      baseline = latest.value
      revision = latest.revision
    }
  }
}
