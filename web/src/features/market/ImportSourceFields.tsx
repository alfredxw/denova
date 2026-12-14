import { ExternalLink } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Field, FieldDescription, FieldGroup, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { importExtensionSource } from '@/features/platform/extension-navigation'
import type { Source } from './api'

export type ResourceInput =
  | { kind: 'github' | 'https_zip'; url: string; ref?: string; path?: string }
  | { kind: 'file'; file?: File }
  | { kind: 'directory'; directory: string }

/** Source selection is shared by resource bundles and standalone extensions. */
export function ImportSourceFields({ value, onChange, source, busy, run, onImportedSource }: {
  value: ResourceInput; source?: Source; onChange: (value: ResourceInput) => void
  busy: boolean; run: (action: () => Promise<void>) => Promise<void>; onImportedSource: () => void
}) {
  const { t } = useTranslation()
  const downloadURL = source?.kind === 'github' && source.url
    ? `${source.url.replace(/\/$/, '')}/archive/${encodeURIComponent(source.ref || 'HEAD')}.zip`
    : source?.kind === 'https_zip' ? source.url : undefined

  return (
    <FieldGroup>
      <FieldSet>
        <FieldLegend id="resource-source-kind" variant="label">{t('market.import.source')}</FieldLegend>
        <ToggleGroup
          type="single"
          variant="outline"
          className="w-full flex-wrap justify-start"
          aria-labelledby="resource-source-kind"
          value={value.kind}
          disabled={busy}
          onValueChange={(kind) => {
            if (kind === 'github' || kind === 'https_zip') onChange(source?.kind === kind ? { ...source, kind, url: source.url || '' } : { kind, url: '' })
            else if (kind === 'file') onChange({ kind })
            else if (kind === 'directory') onChange({ kind, directory: '' })
          }}
        >
          <ToggleGroupItem value="github">GitHub</ToggleGroupItem>
          <ToggleGroupItem value="https_zip">{t('market.import.url')}</ToggleGroupItem>
          <ToggleGroupItem value="file">{t('market.import.file')}</ToggleGroupItem>
          <ToggleGroupItem value="directory">{t('market.import.directory')}</ToggleGroupItem>
        </ToggleGroup>
      </FieldSet>
      {value.kind === 'file' ? (
        <Field key="file">
          <FieldLabel htmlFor="market-file">{t('market.import.file')}</FieldLabel>
          <Input id="market-file" type="file" accept=".zip,.png,.json" disabled={busy} onChange={(e) => onChange({ kind: 'file', file: e.target.files?.[0] })} />
          <div className="flex min-w-0 flex-col gap-2 text-sm text-muted-foreground">
            <p>{t('market.import.fileHelp')}</p>
            {downloadURL && (
              <>
                <Button asChild variant="outline" className="h-auto min-h-9 w-fit max-w-full whitespace-normal">
                  <a href={downloadURL} target="_blank" rel="noreferrer"><ExternalLink data-icon="inline-start" />{t('market.import.downloadZip')}</a>
                </Button>
                {source?.path && source.path !== '.' && <p className="[overflow-wrap:anywhere]">{t('market.import.archivePath', { path: source.path })}</p>}
              </>
            )}
          </div>
        </Field>
      ) : value.kind === 'directory' ? (
        <Field key="directory">
          <FieldLabel htmlFor="package-directory">{t('platform.directory')}</FieldLabel>
          <Input id="package-directory" value={value.directory} disabled={busy} onChange={(e) => onChange({ ...value, directory: e.target.value })} />
          <FieldDescription>{t('market.import.directoryHelp')}</FieldDescription>
        </Field>
      ) : (
        <>
          <Field>
            <FieldLabel htmlFor="market-url">{t(value.kind === 'github' ? 'platform.github.repository' : 'market.import.url')}</FieldLabel>
            <Input id="market-url" type="url" value={value.url} disabled={busy} placeholder={value.kind === 'github' ? 'https://github.com/owner/repository' : 'https://example.com/package.zip'} onChange={(e) => onChange({ ...value, url: e.target.value })} />
          </Field>
          {value.kind === 'github' && (
            <details>
              <summary className="cursor-pointer text-sm text-muted-foreground">{t('market.import.advanced')}</summary>
              <FieldGroup className="mt-3">
                <Field>
                  <FieldLabel htmlFor="market-ref">{t('market.import.ref')}</FieldLabel>
                  <Input id="market-ref" value={value.ref ?? ''} disabled={busy} placeholder={t('platform.github.defaultBranch')} onChange={(e) => onChange({ ...value, ref: e.target.value })} />
                </Field>
                <Field>
                  <FieldLabel htmlFor="market-path">{t('market.import.path')}</FieldLabel>
                  <Input id="market-path" value={value.path ?? ''} disabled={busy} placeholder={t('platform.github.root')} onChange={(e) => onChange({ ...value, path: e.target.value })} />
                </Field>
                <FieldDescription>{t('platform.github.buildHelp')}</FieldDescription>
                <Button variant="outline" disabled={busy || !value.url.trim()} onClick={() => void run(async () => {
                  await importExtensionSource({ url: value.url.trim(), ref: value.ref?.trim() || '', path: value.path?.trim() || '' })
                  onImportedSource()
                })}>{t('platform.github.importSource')}</Button>
              </FieldGroup>
            </details>
          )}
        </>
      )}
    </FieldGroup>
  )
}
