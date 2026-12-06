import { Download, Ellipsis, ListOrdered, ListTree } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import '@/components/file-tree/FileTreeMenu.css'

export function ManuscriptStructureMenu({
  onExportTxt,
  onRenumberChapters,
  onChangeStructure,
}: {
  onExportTxt?: () => void
  onRenumberChapters?: () => void
  onChangeStructure?: () => void
}) {
  const { t } = useTranslation()
  if (!onExportTxt && !onRenumberChapters && !onChangeStructure) return null

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <TooltipIconButton label={t('bookStructure.actions')} tooltipSide="bottom"><Ellipsis /></TooltipIconButton>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="nova-file-tree-menu-surface nova-file-tree-menu-radix">
        <DropdownMenuGroup>
          {onExportTxt ? (
            <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={onExportTxt}>
              <Download />{t('home.exportTxt')}
            </DropdownMenuItem>
          ) : null}
          {onRenumberChapters ? (
            <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={onRenumberChapters}>
              <ListOrdered />{t('bookStructure.renumber')}
            </DropdownMenuItem>
          ) : null}
          {onChangeStructure ? (
            <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={onChangeStructure}>
              <ListTree />{t('bookStructure.change')}
            </DropdownMenuItem>
          ) : null}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
