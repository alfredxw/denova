import { useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { BookPlus, ChevronRight, FolderOpen, FolderPlus, Loader2 } from 'lucide-react'
import { BookFormDialog } from '@/components/Home/BookFormDialog'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import type { ImagePreset } from '@/features/interactive/types'
import type { BookRecord } from '@/lib/api'
import { CreateProjectDirectoryDialog } from './CreateProjectDirectoryDialog'

interface AgentChatAddProjectDialogProps {
  open: boolean
  novaDir: string
  imagePresets: ImagePreset[]
  defaultImagePresetId: string
  onOpenChange: (open: boolean) => void
  onOpenDirectory: () => void | Promise<void>
  onBeforeCreateBook?: () => Promise<boolean>
  onBookCreated?: (workspace: string, projectId: string) => void | Promise<void>
  onBooksChange: () => void | Promise<void>
}

/** Separates the Project entry decision from the existing, full-featured Book creation flow. */
export function AgentChatAddProjectDialog({
  open, novaDir, imagePresets, defaultImagePresetId, onOpenChange, onOpenDirectory, onBeforeCreateBook, onBookCreated, onBooksChange,
}: AgentChatAddProjectDialogProps) {
  const { t } = useTranslation()
  const [step, setStep] = useState<'choose' | 'book' | 'directory'>('choose')
  const [preparingBook, setPreparingBook] = useState(false)
  const [coverVersions, setCoverVersions] = useState<Record<string, string>>({})
  const presetOptions = useMemo(() => {
    const valid = imagePresets.filter((p) => !p.invalid)
    return valid.length > 0 ? valid : [{ id: defaultImagePresetId || 'game-cg', name: t('home.coverDefaultPreset') } as ImagePreset]
  }, [defaultImagePresetId, imagePresets, t])

  useEffect(() => { if (!open) { setStep('choose'); setPreparingBook(false) } }, [open])

  const startBookCreation = async () => {
    if (preparingBook) return
    setPreparingBook(true)
    try { if (!onBeforeCreateBook || (await onBeforeCreateBook())) setStep('book') }
    catch (error) { console.error('[AgentChatAddProjectDialog] preparing Book creation failed', { error }) }
    finally { setPreparingBook(false) }
  }

  const choices = [
    { Icon: FolderPlus, title: t('platform.createDirectory'), desc: t('platform.createDirectoryChoice'), onClick: () => setStep('directory') },
    { Icon: FolderOpen, title: t('agentChat.project.openDirectory'), desc: t('agentChat.project.openDirectoryDescription'), onClick: () => { onOpenChange(false); void onOpenDirectory() } },
    { Icon: BookPlus, title: t('agentChat.project.createBook'), desc: t('agentChat.project.createBookDescription'), pending: preparingBook, onClick: () => { void startBookCreation() } },
  ]

  return (
    <>
      <Dialog open={open && step === 'choose'} onOpenChange={onOpenChange}>
        <DialogContent className="nova-panel w-[min(440px,calc(100vw-2rem))] gap-0 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)] sm:max-w-[440px]">
          <DialogHeader className="border-b border-[var(--nova-border)] px-4 py-3.5 text-left">
            <DialogTitle className="text-sm font-semibold">{t('agentChat.project.add')}</DialogTitle>
            <DialogDescription className="text-xs leading-5 text-[var(--nova-text-faint)]">{t('agentChat.project.addDescription')}</DialogDescription>
          </DialogHeader>
          <div className="grid gap-2 p-3">
            {choices.map(({ Icon, title, desc, pending, onClick }) => (
              <button key={title} type="button" disabled={preparingBook} onClick={onClick} className="group flex min-w-0 items-center gap-3 rounded-[var(--nova-radius)] border border-transparent bg-[var(--nova-surface-2)] px-3 py-3 text-left transition-colors hover:border-[var(--nova-border)] hover:bg-[var(--nova-hover)] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-[var(--nova-field-focus-border)] disabled:pointer-events-none disabled:opacity-60">
                <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-[var(--nova-radius)] bg-[var(--nova-surface-3)] text-[var(--nova-text-muted)]">
                  {pending ? <Loader2 className="h-4 w-4 animate-spin" /> : <Icon className="h-4 w-4" />}
                </span>
                <span className="min-w-0 flex-1">
                  <span className="block text-sm font-medium text-[var(--nova-text)]">{title}</span>
                  <span className="mt-0.5 block text-xs leading-5 text-[var(--nova-text-faint)]">{desc}</span>
                </span>
                <ChevronRight className="h-4 w-4 shrink-0 text-[var(--nova-text-faint)] transition-transform group-hover:translate-x-0.5 group-hover:text-[var(--nova-text-muted)]" />
              </button>
            ))}
          </div>
        </DialogContent>
      </Dialog>
      <CreateProjectDirectoryDialog open={open && step === 'directory'} onOpenChange={onOpenChange} />
      <BookFormDialog
        open={open && step === 'book'} mode="create" book={null} novaDir={novaDir}
        imagePresetOptions={presetOptions} defaultImagePresetId={defaultImagePresetId}
        coverVersion={(book: Pick<BookRecord, 'path' | 'cover_updated_at'>) => coverVersions[book.path] || book.cover_updated_at || ''}
        onOpenChange={onOpenChange} onCreated={(res) => onBookCreated?.(res.workspace, res.project_id)}
        onBooksChange={onBooksChange}
        onCoverUpdated={(path, version) => setCoverVersions((cur) => ({ ...cur, [path]: version }))}
      />
    </>
  )
}
