import { Building2, Folder, Globe, MapPin, Package, UserRound, type LucideIcon } from 'lucide-react'
import type { LoreCategory, LoreItem } from '@/lib/api'

export type LoreType = string
export interface KnowledgeSection { id: string; name?: string; labelKey: string; icon: LucideIcon; createType: string }

export const DEFAULT_LORE_CATEGORIES: LoreCategory[] = [
  { id: 'character' }, { id: 'location' }, { id: 'faction' }, { id: 'item' }, { id: 'world' },
]
const ICONS: Record<string, LucideIcon> = {
  character: UserRound, location: MapPin, faction: Building2, item: Package, world: Globe,
}

export const knowledgeSections = (categories: LoreCategory[]): KnowledgeSection[] =>
  categories.map(({ id, name }) => ({ id, name, labelKey: `lore.type.${id}`, icon: ICONS[id] || Folder, createType: id }))
export const sectionItems = (items: LoreItem[], section: KnowledgeSection) => items.filter(item => item.type === section.id)
export const firstVisibleLoreItemId = (items: LoreItem[]): string | null => items[0]?.id || null
