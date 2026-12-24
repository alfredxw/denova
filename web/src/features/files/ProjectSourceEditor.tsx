import type { OnChange, OnMount } from '@monaco-editor/react'
import { FileWarning, Maximize2 } from 'lucide-react'
import type { IDisposable, editor } from 'monaco-editor'
import { forwardRef, useCallback, useEffect, useImperativeHandle, useMemo, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { EmptyState } from '@/components/common/EmptyState'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import { DenovaMonacoEditor } from '@/components/monaco/DenovaMonaco'
import { projectFileAssetURL, type ProjectFileDocument } from '@/lib/api-client/project-files'
import { projectFileLanguage } from './file-language'

export interface ProjectSourceEditorProps {
  projectId: string; document: ProjectFileDocument; value: string; wordWrap: boolean; externalSyncVersion?: number
  onWordWrapToggle: () => void; onChange: (value: string) => void; onSave: () => void
}
export interface ProjectTextEditorHandle { getValue: () => string; replaceValue: (value: string) => void; revealLine: (line: number) => void; focus: () => void }
export interface ProjectTextEditorProps extends ProjectSourceEditorProps {
  syncExternalValue?: boolean
  onQuoteSelection?: (selection: { content: string; startLine: number; endLine: number }) => void
}

export function ProjectSourceEditor(props: ProjectSourceEditorProps) {
  if (props.document.kind === 'image') return <ProjectImagePreview {...props} />
  if (props.document.kind === 'binary') return <ProjectBinaryPreview />
  return <ProjectTextEditor {...props} />
}

export const ProjectTextEditor = forwardRef<ProjectTextEditorHandle, ProjectTextEditorProps>(function ProjectTextEditor({
  projectId, document, value, wordWrap, externalSyncVersion, onWordWrapToggle, onChange, onSave, syncExternalValue = true, onQuoteSelection,
}, forwardedRef) {
  const { t } = useTranslation()
  const editorRef = useRef<editor.IStandaloneCodeEditor | null>(null)
  const pendingRevealRef = useRef<number | null>(null)
  const disposablesRef = useRef<IDisposable[]>([])
  const modelPath = projectFileModelPath(projectId, document.path)
  const modelDefaultRef = useRef({ path: modelPath, value })
  if (modelDefaultRef.current.path !== modelPath) modelDefaultRef.current = { path: modelPath, value }
  const latestRef = useRef({ modelPath, value, onSave, onWordWrapToggle, onQuoteSelection })
  latestRef.current = { modelPath, value, onSave, onWordWrapToggle, onQuoteSelection }

  const syncCurrentModel = useCallback(() => {
    const model = editorRef.current?.getModel()
    if (!model || model.uri.toString() !== latestRef.current.modelPath) return false
    if (model.getValue() !== latestRef.current.value) model.setValue(latestRef.current.value)
    return true
  }, [])

  const revealLine = useCallback((line: number) => {
    const inst = editorRef.current, model = inst?.getModel()
    if (!inst || !model || model.uri.toString() !== latestRef.current.modelPath) { pendingRevealRef.current = line; return }
    pendingRevealRef.current = null
    const safeLine = Math.max(1, Math.min(line, model.getLineCount()))
    inst.revealLineInCenter(safeLine); inst.setPosition({ lineNumber: safeLine, column: 1 }); inst.focus()
  }, [])

  useImperativeHandle(forwardedRef, () => ({
    getValue: () => editorRef.current?.getValue() ?? latestRef.current.value,
    replaceValue: (next) => {
      latestRef.current.value = next
      const model = editorRef.current?.getModel()
      if (model?.uri.toString() === latestRef.current.modelPath && model.getValue() !== next) model.setValue(next)
    },
    revealLine,
    focus: () => editorRef.current?.focus(),
  }), [revealLine])

  const options = useMemo<editor.IStandaloneEditorConstructionOptions>(() => ({
    ariaLabel: t('files.editor.source', { path: document.path }), automaticLayout: true,
    bracketPairColorization: { enabled: true }, experimentalGpuAcceleration: 'off', fixedOverflowWidgets: true,
    folding: true, formatOnPaste: true, glyphMargin: true, guides: { bracketPairs: 'active', indentation: true },
    largeFileOptimizations: true, lineDecorationsWidth: 10, lineNumbers: 'on', lineNumbersMinChars: 3,
    minimap: { enabled: true, showSlider: 'mouseover', size: 'proportional' }, renderLineHighlight: 'line',
    readOnly: !document.editable, smoothScrolling: false, stickyScroll: { enabled: true }, tabSize: 2,
    wordWrap: wordWrap ? 'on' : 'off', wrappingStrategy: 'simple',
  }), [document.editable, document.path, t, wordWrap])

  const handleChange = useCallback<OnChange>((next, event) => { if (!event?.isFlush) onChange(next ?? '') }, [onChange])

  const handleMount = useCallback<OnMount>((inst, monaco) => {
    editorRef.current = inst
    disposablesRef.current.forEach((d) => d.dispose())
    const syncAndReveal = () => { if (syncCurrentModel() && pendingRevealRef.current !== null) revealLine(pendingRevealRef.current) }
    const disposables: IDisposable[] = [
      inst.onDidChangeModel(syncAndReveal),
      inst.addAction({ id: 'denova.project-file.save', label: t('files.editor.save'), keybindings: [monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS], run: () => latestRef.current.onSave() }),
      inst.addAction({ id: 'denova.project-file.toggle-word-wrap', label: t('files.editor.toggleWordWrap'), keybindings: [monaco.KeyMod.Alt | monaco.KeyCode.KeyZ], run: () => latestRef.current.onWordWrapToggle() }),
    ]
    if (latestRef.current.onQuoteSelection) {
      disposables.push(inst.addAction({
        id: 'denova.project-file.quote-selection', label: t('editor.quoteSelectionShortcut'), keybindings: [monaco.KeyMod.CtrlCmd | monaco.KeyMod.Shift | monaco.KeyCode.KeyL],
        run: () => {
          const sel = inst.getSelection(), content = sel ? inst.getModel()?.getValueInRange(sel) ?? '' : ''
          if (sel && content.trim()) latestRef.current.onQuoteSelection?.({ content, startLine: sel.startLineNumber, endLine: sel.endLineNumber })
        },
      }))
    }
    disposablesRef.current = disposables
    syncAndReveal()
  }, [revealLine, syncCurrentModel, t])

  const lastExternalSyncRef = useRef(externalSyncVersion)
  useEffect(() => () => { disposablesRef.current.forEach((d) => d.dispose()); disposablesRef.current = []; editorRef.current = null }, [])
  useEffect(() => {
    if (externalSyncVersion !== undefined) {
      if (lastExternalSyncRef.current === externalSyncVersion) return
      lastExternalSyncRef.current = externalSyncVersion
      syncCurrentModel()
      return
    }
    if (syncExternalValue) syncCurrentModel()
  }, [document.revision, externalSyncVersion, syncCurrentModel, syncExternalValue])

  return (
    <div className="h-full min-h-0 min-w-0 overflow-hidden" style={{ contain: 'size style' }}>
      <DenovaMonacoEditor height="100%" path={modelPath} language={projectFileLanguage(document.path)} defaultValue={modelDefaultRef.current.value} keepCurrentModel={false} saveViewState={false} onChange={handleChange} onMount={handleMount} options={options} />
    </div>
  )
})

function ProjectImagePreview({ projectId, document }: ProjectSourceEditorProps) {
  const { t } = useTranslation()
  const src = projectFileAssetURL(projectId, document.path, document.revision)
  const alt = t('files.editor.imageAlt', { path: document.path })
  return (
    <div className="flex min-h-0 flex-1 items-center justify-center overflow-auto bg-[var(--nova-surface-2)] p-4">
      <ImagePreviewDialog src={src} title={alt} alt={alt} path={document.path}>
        <button type="button" aria-label={alt} className="group relative flex max-h-full max-w-full items-center justify-center rounded-lg border border-[var(--nova-border)] bg-black/80 p-2 shadow-[var(--nova-shadow)] transition hover:border-[var(--nova-accent)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--nova-accent)]">
          <img src={src} alt={alt} className="max-h-[calc(100vh-9rem)] max-w-full rounded-md object-contain" />
          <span className="absolute right-3 top-3 rounded-md border border-white/20 bg-black/50 p-1.5 text-white opacity-0 backdrop-blur transition group-hover:opacity-100 group-focus-visible:opacity-100"><Maximize2 className="size-4" aria-hidden="true" /></span>
        </button>
      </ImagePreviewDialog>
    </div>
  )
}

export function ProjectBinaryPreview() {
  const { t } = useTranslation()
  return <EmptyState variant="page" icon={FileWarning} title={t('files.editor.binaryTitle')} description={t('files.editor.binaryDescription')} />
}

export const projectFileModelPath = (projectId: string, path: string) => `file:///denova-project/${encodeURIComponent(projectId)}/${path.split('/').map(encodeURIComponent).join('/')}`
