import { diffFileKind, type DiffFileNavigationItem } from '@/features/diff/types'
import type { ReviewThreadFile } from '../types'

export function reviewFileNavigationItems(files: readonly ReviewThreadFile[]): DiffFileNavigationItem[] {
  return files.map((file) => ({
    path: file.path,
    kind: diffFileKind(file),
    conflicted: file.continuity !== 'continuous' || file.apply_state === 'conflicted',
    accepted: file.review_status === 'accepted',
  }))
}
