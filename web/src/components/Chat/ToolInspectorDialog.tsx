import { useMemo, useRef, useState } from 'react'
import { ChevronDown, Search, X } from 'lucide-react'
import { applyEdits, format, visit } from 'jsonc-parser'
import { useTranslation } from 'react-i18next'
import type { editor } from 'monaco-editor'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { DenovaMonacoEditor } from '@/components/monaco/DenovaMonaco'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { DialogClose, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { toolCallRenderer } from '@/lib/tool-presentation'
import { decodeToolResultEnvelope } from '@/lib/tool-result-envelope'
import { cn } from '@/lib/utils'
import { ContextCopyButton, focusDialogContentOnOpen } from './ContextCopyButton'
import type { InspectableToolMessage } from './ToolInspector'
import { ChapterIllustrationBlock, InteractiveImageBlock } from './message-media'
import { TodoListBlock } from './message-todo'
import { stripToolResultMetadata, toolDisplayName, ToolStatusIcon } from './message-tool'
import { hasSpecializedToolDetail, ToolCallDetailBody } from './message-tool-detail'
import { DetailPre } from './tool-detail/shared'

/** Whitespace-only formatting preserves large integers, duplicate keys and escapes. */
export function formatToolJSON(source: string): { text: string; language: 'json' | 'plaintext' } {
  let invalid = !source.trim()
  visit(source, { onError: () => { invalid = true } }, { disallowComments: true, allowTrailingComma: false })
  if (invalid) return { text: source, language: 'plaintext' }
  return {
    text: applyEdits(source, format(source, undefined, { tabSize: 2, insertSpaces: true, eol: '\n' })),
    language: 'json',
  }
}

/** Inspection shows recorded display data, never reconstructs a tool call from an Ask. */
export function inspectToolMessage(message: InspectableToolMessage) {
  const interaction = 'ask' in message ? message.ask : undefined
  const name = message.role === 'ask'
    ? interaction?.approval?.tool_name || 'ask'
    : message.name || (message.role === 'tool_call' ? message.content?.split('\n')[0] : '') || 'unknown_tool'
  const input = message.role === 'tool_call' ? message.args ?? message.content?.split('\n').slice(1).join('\n') : undefined
  const output = message.role === 'ask' ? undefined : message.result ?? (message.role === 'tool_result' ? message.content : undefined)
  const envelope = decodeToolResultEnvelope(output || '')
  return {
    name,
    callId: interaction?.tool_call_id || message.id,
    input,
    output,
    inputPreview: message.role === 'tool_call' && message.args_preview === true,
    interaction,
    truncated: (message.role !== 'ask' && message.result_truncated === true)
      || envelope?.truncated === true || (output || '').endsWith('\n[tool result truncated]'),
  }
}

function ToolRawData({ title, source, emptyLabel, preview = false }: { title: string; source?: string; emptyLabel: string; preview?: boolean }) {
  const { t } = useTranslation()
  const [formatMode, setFormatMode] = useState('json')
  const [expanded, setExpanded] = useState(true)
  const formatted = useMemo(() => formatToolJSON(source || ''), [source])
  const editorRef = useRef<editor.IStandaloneCodeEditor | null>(null)
  return (
    <Collapsible open={expanded} onOpenChange={setExpanded} className={cn('flex min-h-0 min-w-0 flex-col overflow-hidden rounded-lg border', expanded ? 'flex-1' : 'shrink-0')}>
      <div className="flex min-h-11 shrink-0 flex-wrap items-center gap-2 border-b px-3 py-1.5">
        <CollapsibleTrigger asChild>
          <Button variant="ghost" size="sm" className="mr-auto min-w-0 flex-1 justify-start" aria-label={t(expanded ? 'chat.tool.inspector.collapseSection' : 'chat.tool.inspector.expandSection', { section: title })}>
            <ChevronDown className={cn('transition-transform', !expanded && '-rotate-90')} />
            {title}
          </Button>
        </CollapsibleTrigger>
        {preview && <span className="text-xs text-muted-foreground">{t('chat.tool.inspector.inputPreview')}</span>}
        {formatted.language === 'json' && (
          <ToggleGroup type="single" size="sm" value={formatMode} onValueChange={(v) => v && setFormatMode(v)} aria-label={t('chat.tool.inspector.format')}>
            <ToggleGroupItem value="json">JSON</ToggleGroupItem>
            <ToggleGroupItem value="text">{t('chat.tool.inspector.original')}</ToggleGroupItem>
          </ToggleGroup>
        )}
        <TooltipIconButton label={t('chat.tool.inspector.find')} disabled={!source || !expanded} onClick={() => void editorRef.current?.getAction('actions.find')?.run()}>
          <Search />
        </TooltipIconButton>
        <ContextCopyButton content={source || ''} label={t('chat.tool.inspector.copyOriginal')} copiedLabel={t('chat.contextAnalysis.copied')} failedLabel={t('chat.contextAnalysis.copyFailed')} />
      </div>
      <CollapsibleContent className="min-h-0 flex-1" data-nova-tool-raw={title}>
        {source ? (
          <DenovaMonacoEditor
            value={formatMode === 'json' ? formatted.text : source}
            language={formatted.language}
            loading={<div className="p-3 text-sm text-muted-foreground">{t('common.loading')}</div>}
            onMount={(instance) => { editorRef.current = instance }}
            options={{
              readOnly: true, domReadOnly: true, automaticLayout: true,
              minimap: { enabled: false }, scrollBeyondLastLine: false,
              wordWrap: 'on', fontSize: 12, lineNumbersMinChars: 3,
              folding: true, stickyScroll: { enabled: false },
              renderLineHighlight: 'none', ariaLabel: title,
            }}
          />
        ) : <p className="m-0 p-3 text-sm text-muted-foreground">{emptyLabel}</p>}
      </CollapsibleContent>
    </Collapsible>
  )
}

export default function ToolInspectorDialog({ message, projectId, onCloseAutoFocus }: { message: InspectableToolMessage; projectId: string; onCloseAutoFocus?: (event: Event) => void }) {
  const { t } = useTranslation()
  const inspected = inspectToolMessage(message)
  const { name, callId, input, output, interaction, truncated } = inspected
  const resultBody = stripToolResultMetadata(output || '')
  const severity = message.status === 'error' ? 'error' : decodeToolResultEnvelope(resultBody)?.severity || 'success'
  const status = message.status || (interaction?.status === 'pending' ? 'running' : interaction?.status === 'cancelled' ? 'cancelled' : interaction ? 'success' : 'running')
  const outputEmpty = status === 'running' ? t('chat.tool.inspector.awaitingOutput') : t('chat.tool.inspector.noOutput')

  let readable
  if (interaction) {
    readable = (
      <div className="flex flex-col gap-4">
        {interaction.questions.map((q) => (
          <section key={q.id} className="flex flex-col gap-2">
            <h3 className="font-medium">{q.question}</h3>
            {q.options?.map((o) => <p className="m-0 text-muted-foreground" key={o.id}>{o.label}{o.description ? ` · ${o.description}` : ''}</p>)}
          </section>
        ))}
        {interaction.approval && <DetailPre>{interaction.approval.command || interaction.approval.details}</DetailPre>}
        {interaction.answers?.length ? <DetailPre>{formatToolJSON(JSON.stringify(interaction.answers)).text}</DetailPre> : null}
      </div>
    )
  } else if (message.role !== 'ask' && message.illustration) {
    readable = <ChapterIllustrationBlock message={message} projectId={projectId} />
  } else if (message.role !== 'ask' && (message.interactive_image || message.interactive_images?.length)) {
    readable = <InteractiveImageBlock message={message} projectId={projectId} />
  } else if (message.role === 'tool_call' && !message.streaming && toolCallRenderer(message) === 'todo') {
    readable = <TodoListBlock message={message} />
  } else if (!message.streaming && hasSpecializedToolDetail(name)) {
    readable = <ToolCallDetailBody name={name} rawArgs={input || ''} result={resultBody} resultSeverity={severity} layout="inspector" />
  } else {
    readable = (
      <div className="flex flex-col gap-5">
        <section className="flex flex-col gap-2"><h3 className="font-medium">{t('chat.tool.inspector.input')}</h3><DetailPre>{formatToolJSON(input || '').text || t('chat.tool.inspector.noInput')}</DetailPre></section>
        <section className="flex flex-col gap-2"><h3 className="font-medium">{t('chat.tool.inspector.output')}</h3><DetailPre>{formatToolJSON(output || '').text || outputEmpty}</DetailPre></section>
      </div>
    )
  }

  return (
    <DialogContent
      showCloseButton={false}
      tabIndex={-1}
      onOpenAutoFocus={focusDialogContentOnOpen}
      onCloseAutoFocus={onCloseAutoFocus}
      className="flex h-[86dvh] max-h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] max-w-6xl flex-col gap-0 overflow-hidden p-0 sm:w-[90vw]"
      data-nova-tool-inspector
    >
      <DialogHeader className="shrink-0 border-b px-4 py-3">
        <div className="flex min-w-0 items-center gap-2">
          <ToolStatusIcon status={status} warning={severity === 'warning'} />
          <DialogTitle className="min-w-0 flex-1 truncate" title={name}>{toolDisplayName(name, t)}</DialogTitle>
          <Badge variant="secondary">{t(`chat.tool.inspector.status.${status}`)}</Badge>
          <DialogClose asChild><TooltipIconButton size="icon-sm" label={t('common.close')}><X /></TooltipIconButton></DialogClose>
        </div>
        <DialogDescription className="flex min-w-0 items-center gap-2 text-xs">
          <span className="min-w-0 flex-1 truncate" title={callId}>{name}{callId ? ` · ${callId}` : ''}</span>
          {callId && <ContextCopyButton content={callId} label={t('chat.tool.inspector.copyId')} copiedLabel={t('chat.contextAnalysis.copied')} failedLabel={t('chat.contextAnalysis.copyFailed')} />}
        </DialogDescription>
      </DialogHeader>
      <Tabs defaultValue="detail" className="min-h-0 flex-1 gap-0">
        <div className="flex shrink-0 flex-wrap items-center gap-2 border-b px-4 py-2">
          <TabsList>
            <TabsTrigger value="detail">{t('chat.tool.inspector.detail')}</TabsTrigger>
            <TabsTrigger value="raw">{t('chat.tool.inspector.raw')}</TabsTrigger>
          </TabsList>
          {truncated && <Badge variant="outline">{t('chat.tool.inspector.truncated')}</Badge>}
        </div>
        <TabsContent value="detail" className="min-h-0 overflow-y-auto p-4" data-nova-tool-inspector-readable>{readable}</TabsContent>
        <TabsContent value="raw" className="min-h-0 overflow-hidden data-[state=active]:flex data-[state=active]:flex-col">
          <p className="m-0 shrink-0 px-4 py-2 text-xs leading-5 text-muted-foreground">{t(interaction ? 'chat.tool.inspector.interactionSource' : 'chat.tool.inspector.source')}</p>
          <div className="flex min-h-0 flex-1 flex-col gap-3 px-4 pb-4">
            {interaction ? (
              <ToolRawData title={t('chat.tool.inspector.interaction')} source={JSON.stringify(interaction, null, 2)} emptyLabel={t('chat.tool.inspector.noInput')} />
            ) : (
              <>
                <ToolRawData title={t('chat.tool.inspector.input')} source={input} preview={inspected.inputPreview} emptyLabel={t('chat.tool.inspector.noInput')} />
                <ToolRawData title={t('chat.tool.inspector.output')} source={output} emptyLabel={outputEmpty} />
              </>
            )}
          </div>
        </TabsContent>
      </Tabs>
    </DialogContent>
  )
}
