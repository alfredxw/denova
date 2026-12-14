import { useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Gamepad2, Puzzle } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldGroup, FieldLabel, FieldTitle } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { management, platformError, type PackageKind } from '@/features/platform/api'
import { jsonHeaders, requestJSON } from '@/lib/api-client/client'
import { randomUUID } from '@/lib/uuid'
import { useWorkspaceStore } from '@/stores/workspace-store'
import { createAgentChatSession, notifyAgentChatProjectUpdated } from './api'
import { requestAgentChatSessionNavigation } from './session-navigation'
import { writeAgentChatActiveSession } from './session-preferences'

/** Extension creation adds a neutral scaffold to an ordinary Project. */
export function CreateProjectDirectoryDialog({ open, onOpenChange, extension = false, initialKind = 'plugin' }: {
  open: boolean; onOpenChange: (open: boolean) => void; extension?: boolean; initialKind?: PackageKind
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const emptyForm = { name: '', parent: '', kind: initialKind, packageId: '', instruction: '' }
  const [form, setForm] = useState(emptyForm)
  const [busy, setBusy] = useState(false)
  const created = useRef<{ id: string; hasGuide: boolean; sessionId?: string } | null>(null)
  const locked = busy || Boolean(created.current)
  useEffect(() => { if (!open) { created.current = null; setForm(emptyForm) } /* eslint-disable-next-line react-hooks/exhaustive-deps */ }, [open, initialKind])
  const patch = (next: Partial<typeof form>) => setForm((cur) => ({ ...cur, ...next }))

  const create = async () => {
    setBusy(true)
    const name = form.name.trim()
    try {
      let project = created.current
      if (!project) {
        const record = await requestJSON<{ id: string }>('/api/agent-chat/projects/directory', { method: 'POST', headers: jsonHeaders, body: JSON.stringify({ name, parent_directory: form.parent.trim() }) })
        project = created.current = { id: record.id, hasGuide: false }
        if (extension) {
          try {
            await management('/development', 'POST', { kind: form.kind, projectId: project.id, relativePath: '.', id: form.packageId.trim() || `extension.${randomUUID()}`, name: { 'zh-CN': name, 'en-US': name } })
            project.hasGuide = true
          } catch (error) { console.error('[create-project] Source initialization failed; retaining the new Project for repair', { projectId: project.id, error }); toast.error(t('platform.sourceInitFailed')) }
        }
      }
      if (!project.sessionId) project.sessionId = (await createAgentChatSession(project.id, extension ? t('platform.developConversation', { name }) : '')).id
      await queryClient.invalidateQueries({ queryKey: ['platform'] })
      notifyAgentChatProjectUpdated(project.id); writeAgentChatActiveSession(project.id, project.sessionId)
      requestAgentChatSessionNavigation({ projectId: project.id, sessionId: project.sessionId, ...(project.hasGuide ? { sourcePath: 'DEVELOPMENT.md', initialInstruction: form.instruction.trim() } : {}) })
      useWorkspaceStore.getState().setMode('agentchat'); onOpenChange(false)
    } catch (error) { toast.error(platformError(error)) } finally { setBusy(false) }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!busy) onOpenChange(next) }}>
      <DialogContent className="max-h-[85dvh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t(extension ? 'platform.createExtension' : 'platform.createDirectory')}</DialogTitle>
          <DialogDescription>{t(extension ? 'platform.createDescription' : 'platform.createDirectoryDescription')}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field><FieldLabel htmlFor="new-project-name">{t(extension ? 'platform.extensionName' : 'platform.projectName')}</FieldLabel><Input id="new-project-name" autoFocus value={form.name} disabled={locked} onChange={(e) => patch({ name: e.target.value })} /></Field>
          {extension ? (
            <>
              <Field data-disabled={locked}>
                <FieldTitle id="new-extension-kind-label">{t('platform.extensionType')}</FieldTitle>
                <ToggleGroup type="single" variant="outline" size="lg" className="w-full" aria-labelledby="new-extension-kind-label" value={form.kind} onValueChange={(v) => { if (v === 'plugin' || v === 'game') patch({ kind: v }) }} disabled={locked}>
                  <ToggleGroupItem value="plugin" className="min-w-0 flex-1" title={t('platform.developPlugin')}><Puzzle data-icon="inline-start" />{t('platform.type.plugin')}</ToggleGroupItem>
                  <ToggleGroupItem value="game" className="min-w-0 flex-1" title={t('platform.developGame')}><Gamepad2 data-icon="inline-start" />{t('platform.type.game')}</ToggleGroupItem>
                </ToggleGroup>
              </Field>
              <Field><FieldLabel htmlFor="new-extension-instruction">{t('platform.idea')}</FieldLabel><Textarea id="new-extension-instruction" value={form.instruction} maxLength={16000} disabled={busy} placeholder={t('platform.ideaPlaceholder')} onChange={(e) => patch({ instruction: e.target.value })} /></Field>
            </>
          ) : null}
          <details open={!extension}>
            <summary className="cursor-pointer text-sm text-muted-foreground">{t('platform.advancedDevelopment')}</summary>
            <FieldGroup className="mt-3">
              {extension ? <Field><FieldLabel htmlFor="new-project-package">{t('platform.packageId')}</FieldLabel><Input id="new-project-package" value={form.packageId} placeholder={t('platform.automaticId')} disabled={locked} onChange={(e) => patch({ packageId: e.target.value })} /></Field> : null}
              <details>
                <summary className="cursor-pointer text-sm text-muted-foreground">{t('platform.directoryLocation')}</summary>
                <Field className="mt-3"><FieldLabel htmlFor="new-project-parent">{t('platform.parentDirectory')}</FieldLabel><Input id="new-project-parent" value={form.parent} placeholder={t('platform.managedDirectory')} disabled={locked} onChange={(e) => patch({ parent: e.target.value })} /></Field>
              </details>
            </FieldGroup>
          </details>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button>
          <Button disabled={busy || !form.name.trim()} onClick={() => { void create() }}>{t('platform.createAndDevelop')}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
