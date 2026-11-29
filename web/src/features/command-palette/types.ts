import type { ReactNode } from 'react'
import type { InteractiveSubmode } from '@/features/interactive/types'

export type CommandPaletteScope = 'all' | 'commands' | 'lore' | 'content' | 'navigate'

export type CommandPaletteEntryScope = Exclude<CommandPaletteScope, 'all'>

export type CommandPaletteGroupId =
  | 'recent'
  | 'actions'
  | 'chapters'
  | 'lore'
  | 'stories'
  | 'routes'
  | 'books'
  | 'settings'

export interface CommandPaletteEntry {
  id: string
  group: Exclude<CommandPaletteGroupId, 'recent'>
  scope: CommandPaletteEntryScope
  title: string
  subtitle?: string
  badge?: string
  shortcut?: string
  keywords?: readonly string[]
  icon: ReactNode
  disabled?: boolean
  /** Navigable destinations opt in to MRU tracking for instant Cmd+K -> Enter flipping. */
  trackRecent?: boolean
  onSelect: () => void | Promise<void>
}

export interface CommandPaletteSection {
  id: CommandPaletteGroupId
  entries: readonly CommandPaletteEntry[]
}

/** One-shot navigation intent consumed by InteractiveLayout through its canonical story/branch handlers. */
export interface InteractiveNavigationIntent {
  storyId?: string
  branchId?: string
  submode?: InteractiveSubmode
  createNew?: boolean
  nonce: number
}
