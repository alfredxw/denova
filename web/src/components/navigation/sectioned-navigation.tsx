import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import type { LucideIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { EmbeddedSidebar } from '@/components/navigation/embedded-sidebar'
import { cn } from '@/lib/utils'
import { SidebarContent, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarMenu, SidebarMenuButton, SidebarMenuItem } from '@/components/ui/sidebar'

export interface SectionedNavigationItem<TID extends string = string> {
  id: TID
  title: ReactNode
  description?: ReactNode
  icon?: LucideIcon
}

export interface SectionedNavigationGroup<TID extends string = string> {
  id: string
  title: ReactNode
  action?: ReactNode
  items: SectionedNavigationItem<TID>[]
}

/** Shared presentation for fixed or scroll-spy navigation; selection behavior stays with the caller. */
export function SectionedNavigation<TID extends string>({ groups, activeId, onSelect, header, emptyState, className }: {
  groups: SectionedNavigationGroup<TID>[]
  activeId: TID
  onSelect: (id: TID) => void
  header?: ReactNode
  emptyState?: ReactNode
  className?: string
}) {
  return (
    <EmbeddedSidebar className={className}>
      {header}
      <SidebarContent>
        <nav>
          {groups.map((group) => (
            <SidebarGroup key={group.id} className="py-1">
              <SidebarGroupLabel className={cn(group.action && 'pr-8')}>{group.title}</SidebarGroupLabel>
              {group.action}
              <SidebarGroupContent>
                <SidebarMenu>
                  {group.items.map(({ id, title, description, icon: Icon }) => (
                    <SidebarMenuItem key={id}>
                      <SidebarMenuButton
                        type="button"
                        size={description ? 'lg' : 'default'}
                        isActive={activeId === id}
                        aria-current={activeId === id ? 'page' : undefined}
                        onClick={() => { onSelect(id); closeMobilePanes() }}
                      >
                        {Icon ? <Icon aria-hidden="true" /> : null}
                        <span className="grid min-w-0 flex-1 gap-0.5">
                          <span className="truncate font-medium text-sidebar-foreground">{title}</span>
                          {description ? <span className="truncate text-[11px] text-sidebar-foreground/60">{description}</span> : null}
                        </span>
                      </SidebarMenuButton>
                    </SidebarMenuItem>
                  ))}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          ))}
          {groups.length === 0 ? emptyState : null}
        </nav>
      </SidebarContent>
    </EmbeddedSidebar>
  )
}
