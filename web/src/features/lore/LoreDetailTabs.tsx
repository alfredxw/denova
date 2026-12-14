import { useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { loreImageURL, type LoreItem, type LoreMaterial } from '@/lib/api'
import { LoreMaterialsPanel } from './LoreMaterialsPanel'
import { LoreMentions } from './LoreMentions'

/** Both editors share detail tabs; media responses never replace text being edited in flight. */
export function LoreDetailTabs({ projectId, item, onChange, onInspectMaterial, children }: {
  projectId: string; item: LoreItem; onChange: (item: LoreItem) => void; onInspectMaterial?: (material: LoreMaterial) => void; children: ReactNode
}) {
  const { t } = useTranslation()
  const current = useRef(item); current.current = item
  const applyMedia = (saved: LoreItem) => {
    if (saved.id === current.current.id) onChange({ ...current.current, image: saved.image, materials: saved.materials, resolved_materials: saved.resolved_materials })
  }
  return (
    <Tabs key={item.id} defaultValue="setting" className="flex min-h-0 min-w-0 flex-1 flex-col gap-0">
      <div className="flex shrink-0 flex-wrap items-center gap-3 border-b px-3 py-1">
        {item.image && <img referrerPolicy="no-referrer" src={loreImageURL(projectId, item)} alt="" className="size-8 rounded object-cover" />}
        <TabsList variant="line" className="max-w-full flex-wrap justify-start gap-x-3 gap-y-2 group-data-horizontal/tabs:h-auto">
          <TabsTrigger value="setting" className="flex-none">{t('lore.materials.settingTab')}</TabsTrigger>
          <TabsTrigger value="materials" className="flex-none">{t('lore.materials.tab', { count: item.resolved_materials?.length ?? 0 })}</TabsTrigger>
          <TabsTrigger value="mentions" className="flex-none">{t('lore.mentions.tab')}</TabsTrigger>
        </TabsList>
      </div>
      <TabsContent value="setting" className="flex min-h-0 flex-1 flex-col">{children}</TabsContent>
      <TabsContent value="mentions" className="flex min-h-0 flex-1 flex-col"><LoreMentions key={`${projectId}:${item.id}`} projectId={projectId} item={item} /></TabsContent>
      <TabsContent value="materials" className="min-h-0 flex-1 overflow-y-auto">
        <LoreMaterialsPanel key={`${projectId}:${item.id}`} projectId={projectId} item={item} onChanged={applyMedia} onInspectMaterial={onInspectMaterial} />
      </TabsContent>
    </Tabs>
  )
}
