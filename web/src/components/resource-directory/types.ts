import type { LucideIcon } from 'lucide-react'
import type { ReactNode } from 'react'

export interface ResourceDirectoryBadge {
  label: string
  title?: string
  tone?: 'default' | 'outline' | 'warning' | 'muted'
}

export interface ResourceDirectoryItem {
  id: string
  title: string
  summary?: string
  icon?: LucideIcon
  thumbnailUrl?: string | null
  badges?: ResourceDirectoryBadge[]
  disabled?: boolean
  searchText?: string
  status?: { label: string; tone?: 'default' | 'success' | 'warning' | 'danger' | 'muted' }
}

export interface ResourceDirectorySection {
  id: string
  label: string
  description?: string
  icon?: LucideIcon
  items: ResourceDirectoryItem[]
  onCreate?: () => void
  createLabel?: string
  defaultCollapsed?: boolean
  headerMeta?: ReactNode
  reorderable?: boolean
}

export interface ResourceDirectoryPinnedEntry {
  id: string
  label: string
  icon: LucideIcon
  summary?: string
}
