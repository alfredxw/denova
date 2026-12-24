import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { DndContext, DragOverlay, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import type { OnMount } from '@monaco-editor/react'
import { Braces, ChevronDown, ChevronRight, Eye, GripVertical, Layers3, Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { EmptyState } from '@/components/common/EmptyState'
import { DenovaMonacoEditor } from '@/components/monaco/DenovaMonaco'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Field, FieldError, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { cn } from '@/lib/utils'
import { isRecord } from '../../story-helpers'

export type PresetConfigViewMode = 'visual' | 'json'
const VIEW_STORAGE_KEY = 'nova.settingPanel.presetConfigView.v1'

export const formatPresetJSON = (value: unknown) => JSON.stringify(value || {}, null, 2)
export const parseNumberInput = (value: string) => { const s = value.trim(); if (!s) return undefined; const n = Number(s); return Number.isFinite(n) ? n : undefined }
export const splitListInput = (value: string) => value.split(/[，,\n]/).map((s) => s.trim()).filter(Boolean)
export const joinListInput = (value: string[] | undefined) => (value || []).join('，')
export const nextPresetId = (prefix: string) => `${prefix}-${Date.now().toString(36)}`
export const itemKey = (item: { id?: string }, index: number, prefix: string) => item.id || `${prefix}-${index}`
export const cloneWithNewId = <T extends { id?: string; name?: string }>(item: T, fallbackPrefix: string): T => ({
  ...item, id: `${item.id || fallbackPrefix}-copy-${Date.now().toString(36)}`, name: item.name ? `${item.name} Copy` : undefined,
})

const loadViewMode = (sectionId: string): PresetConfigViewMode => {
  try { return (JSON.parse(window.localStorage.getItem(VIEW_STORAGE_KEY) || '{}') as Record<string, PresetConfigViewMode>)[sectionId] === 'json' ? 'json' : 'visual' }
  catch { return 'visual' }
}
const saveViewMode = (sectionId: string, mode: PresetConfigViewMode) => {
  try { window.localStorage.setItem(VIEW_STORAGE_KEY, JSON.stringify({ ...(JSON.parse(window.localStorage.getItem(VIEW_STORAGE_KEY) || '{}') as Record<string, PresetConfigViewMode>), [sectionId]: mode })) }
  catch { /* view preference is optional */ }
}

export function useTabbedCollection<T extends { id?: string }>(items: T[], prefix: string, onChange: (items: T[]) => void) {
  const [activeId, setActiveId] = useState('')
  useEffect(() => { if (!items.some((item, i) => itemKey(item, i, prefix) === activeId)) setActiveId(items[0] ? itemKey(items[0], 0, prefix) : '') }, [activeId, items, prefix])
  const activeIndex = items.findIndex((item, i) => itemKey(item, i, prefix) === activeId)
  const active = activeIndex >= 0 ? items[activeIndex] : null
  const patchActive = (patch: Partial<T>) => {
    if (!active) return
    const next = { ...active, ...patch }
    if (patch.id !== undefined) setActiveId(itemKey(next, activeIndex, prefix))
    onChange(items.map((item, i) => (i === activeIndex ? next : item)))
  }
  const appendItem = (item: T) => { onChange([...items, item]); setActiveId(item.id || '') }
  const deleteActive = () => { if (!active) return; const next = items.filter((_, i) => i !== activeIndex); onChange(next); setActiveId(next[0] ? itemKey(next[0], 0, prefix) : '') }
  return { activeId, setActiveId, active, patchActive, appendItem, deleteActive }
}

export const presetInputClassName = 'nova-field h-8 text-xs focus-visible:ring-0'
export const presetSelectClassName = 'nova-field h-8 w-full text-xs focus:ring-0'
export const presetIconActionClassName = 'nova-nav-item rounded-[10px] border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
export const presetActionButtonClassName = 'nova-nav-item gap-1.5 rounded-[10px] border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
export const presetFieldGridClassName = 'grid grid-cols-[repeat(auto-fit,minmax(min(100%,14rem),1fr))] gap-3'
export const presetNestedEditorShellClassName = 'grid min-h-0 grid-cols-[repeat(auto-fit,minmax(min(100%,16rem),1fr))] gap-2'
export const presetDetailScrollPaneClassName = 'min-w-0 overflow-hidden rounded-[14px] bg-[var(--nova-surface)] p-3'

export const presetStatusLabel = (item: { custom?: boolean; builtin_overridden?: boolean }, t: (key: string) => string) =>
  t(item.custom ? 'settingPanel.custom' : item.builtin_overridden ? 'settingPanel.builtInOverridden' : 'settingPanel.builtIn')

export const PresetEmptyState = ({ title, description, action }: { title: string; description: string; action?: ReactNode }) => (
  <EmptyState icon={Layers3} title={title} description={description} variant="dashed" content={action} className="m-5 min-h-48 w-auto flex-1 self-stretch bg-[var(--nova-surface)] sm:m-8" />
)

export const PresetField = ({ label, children, htmlFor, error, errorId, className }: { label: ReactNode; children: ReactNode; htmlFor?: string; error?: ReactNode; errorId?: string; className?: string }) => (
  <Field data-invalid={Boolean(error)} className={cn('min-w-0 gap-1.5 text-xs', className)}>
    {htmlFor
      ? <><FieldLabel htmlFor={htmlFor} className="min-w-0 truncate font-normal text-[11px] text-[var(--nova-text-faint)]">{label}</FieldLabel>{children}</>
      : <FieldLabel className="grid w-full min-w-0 gap-1.5 font-normal text-[var(--nova-text-muted)]"><span className="truncate text-[11px] text-[var(--nova-text-faint)]">{label}</span>{children}</FieldLabel>}
    {error && <FieldError id={errorId} className="text-[11px]">{error}</FieldError>}
  </Field>
)

export const PresetSelect = ({ label, ariaLabel, value, options, disabled, onChange, size }: { label: string; ariaLabel?: string; value: string; options: Array<{ value: string; label: string }>; disabled?: boolean; onChange: (value: string) => void; size?: 'sm' | 'default' }) => (
  <PresetField label={label}>
    <Select value={value} onValueChange={onChange} disabled={disabled}>
      <SelectTrigger size={size} aria-label={ariaLabel} className={presetSelectClassName}><SelectValue /></SelectTrigger>
      <SelectContent className="nova-panel border text-[var(--nova-text)]"><SelectGroup>{options.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectGroup></SelectContent>
    </Select>
  </PresetField>
)

export function PresetMetadataPanel({ name, description, status, onNameChange, onDescriptionChange, hint }: {
  name: string; description: string; status: string; onNameChange: (value: string) => void; onDescriptionChange: (value: string) => void; hint?: string
}) {
  const { t } = useTranslation()
  const nameId = useId(), descriptionId = useId(), cls = `${presetInputClassName} min-w-0 shadow-none`
  return (
    <section className="preset-metadata-shell shrink-0" data-testid="preset-metadata">
      <div className="preset-metadata-grid">
        <PresetField className="preset-metadata-name" label={t('settingPanel.field.name')} htmlFor={nameId}><Input id={nameId} className={cls} value={name} onChange={(e) => onNameChange(e.target.value)} /></PresetField>
        <PresetField className="preset-metadata-description" label={t('settingPanel.field.description')} htmlFor={descriptionId}><Input id={descriptionId} className={cls} value={description} onChange={(e) => onDescriptionChange(e.target.value)} placeholder={t('settingPanel.placeholder.description')} /></PresetField>
        <div className="preset-metadata-status grid min-w-0 gap-1.5">
          <span className="preset-field-label">{t('settingPanel.presetConfig.status')}</span>
          <span className="preset-status-badge"><span className="preset-status-dot" aria-hidden="true" /><span className="truncate">{status}</span></span>
        </div>
      </div>
      {hint && <p className="preset-metadata-hint">{hint}</p>}
    </section>
  )
}

export function PresetModuleEditorShell<T extends { name: string; description: string; custom: boolean; builtin_overridden?: boolean }>({
  draft, setDraft, contentClassName = 'grid min-h-0 flex-1 gap-4 overflow-y-auto p-3 sm:p-4', children,
}: { draft: T; setDraft: (draft: T | null) => void; contentClassName?: string; children: ReactNode }) {
  const { t } = useTranslation()
  return (
    <div className="preset-module-editor flex min-h-0 flex-1 flex-col overflow-hidden">
      <PresetMetadataPanel name={draft.name} description={draft.description} status={presetStatusLabel(draft, t)} hint={t(draft.custom ? 'settingPanel.storyDirector.customEditable' : 'settingPanel.storyDirector.builtInEditHint')} onNameChange={(name) => setDraft({ ...draft, name })} onDescriptionChange={(description) => setDraft({ ...draft, description })} />
      <div className={contentClassName}>{children}</div>
    </div>
  )
}

const itemRowCls = (active: boolean) => cn('group flex min-h-11 items-center gap-0.5 rounded-[9px] px-1.5 py-1 text-xs transition-colors', active ? 'bg-[var(--nova-active)] text-[var(--nova-text)] shadow-[inset_0_0_0_1px_var(--nova-border)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]')
const ItemLabel = ({ title, subtitle }: { title: string; subtitle: string }) => <span className="block min-w-0 flex-1"><span className="block truncate font-semibold">{title}</span>{subtitle && <span className="mt-px block truncate text-[10px] leading-4 text-[var(--nova-text-faint)]">{subtitle}</span>}</span>

export function PresetTabsList<T>({
  items, activeId, getId, getTitle, getSubtitle, addLabel, emptyLabel, layout = 'panel', testIdPrefix = 'preset-tabs-list', onAdd, onActiveIdChange, onItemsChange,
}: {
  items: T[]; activeId: string; getId: (item: T, index: number) => string; getTitle: (item: T, index: number) => string
  getSubtitle?: (item: T, index: number) => string; addLabel: string; emptyLabel: string; layout?: 'panel' | 'rail'; testIdPrefix?: string
  onAdd: () => void; onActiveIdChange: (id: string) => void; onItemsChange: (items: T[]) => void
}) {
  const { t } = useTranslation()
  const [draggingId, setDraggingId] = useState<string | null>(null)
  const sensors = useSensors(useSensor(PointerSensor, { activationConstraint: { distance: 4 } }), useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }))
  const entries = items.map((item, i) => ({ id: getId(item, i), title: getTitle(item, i), subtitle: getSubtitle?.(item, i) || '' }))
  const ids = entries.map((e) => e.id), draggingEntry = draggingId ? entries.find((e) => e.id === draggingId) : null
  const handleDragEnd = ({ active, over }: DragEndEvent) => {
    setDraggingId(null)
    if (!over || active.id === over.id) return
    const [from, to] = [ids.indexOf(String(active.id)), ids.indexOf(String(over.id))]
    if (from >= 0 && to >= 0) onItemsChange(arrayMove(items, from, to))
  }
  return (
    <aside className={cn('flex min-h-0 flex-col overflow-hidden rounded-[12px] border border-[var(--nova-border-soft)] bg-transparent', layout === 'rail' && 'h-full')}>
      <div className="flex min-h-10 items-center justify-between gap-2 border-b border-[var(--nova-border-soft)] px-3 py-2">
        <div className="flex min-w-0 items-center gap-2"><span className="truncate text-xs font-semibold text-[var(--nova-text)]">{emptyLabel}</span><span className="rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{items.length}</span></div>
        <Button className="nova-nav-item rounded-[10px] border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" variant="outline" size="icon-sm" onClick={onAdd} aria-label={addLabel}><Plus /></Button>
      </div>
      <ScrollArea className="min-h-0 flex-1">
        {!items.length ? (
          <div className="m-3 flex min-h-32 items-center justify-center rounded-[12px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-5 text-center text-xs leading-5 text-[var(--nova-text-faint)]">{emptyLabel}</div>
        ) : (
          <Tabs value={activeId} onValueChange={onActiveIdChange} orientation="vertical" activationMode="automatic" className="min-h-0 gap-0">
            <DndContext sensors={sensors} collisionDetection={closestCenter} onDragStart={(e) => setDraggingId(String(e.active.id))} onDragCancel={() => setDraggingId(null)} onDragEnd={handleDragEnd}>
              <SortableContext items={ids} strategy={verticalListSortingStrategy}>
                <TabsList variant="line" aria-label={emptyLabel} className="flex h-auto w-full flex-col items-stretch justify-start gap-0.5 rounded-none bg-transparent p-1.5">
                  {entries.map((entry) => <SortableTabItem key={entry.id} {...entry} active={entry.id === activeId} testIdPrefix={testIdPrefix} dragLabel={t('settingPanel.presetConfig.dragItem', { name: entry.title })} />)}
                </TabsList>
              </SortableContext>
              <DragOverlay>
                {draggingEntry && (
                  <div className={cn(itemRowCls(draggingEntry.id === activeId), 'w-[280px] shadow-[0_18px_45px_rgba(0,0,0,0.22)] ring-1 ring-[var(--nova-accent)]/25')}>
                    <div className="flex size-5 shrink-0 items-center justify-center text-[var(--nova-text-faint)]"><GripVertical className="size-3" /></div>
                    <div className="min-w-0 flex-1 px-1.5 py-1"><ItemLabel title={draggingEntry.title} subtitle={draggingEntry.subtitle} /></div>
                  </div>
                )}
              </DragOverlay>
            </DndContext>
          </Tabs>
        )}
      </ScrollArea>
    </aside>
  )
}

function SortableTabItem({ id, title, subtitle, active, testIdPrefix, dragLabel }: { id: string; title: string; subtitle: string; active: boolean; testIdPrefix: string; dragLabel: string }) {
  const { attributes, listeners, setActivatorNodeRef, setNodeRef, transform, transition, isDragging } = useSortable({ id })
  return (
    <div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} className={cn(itemRowCls(active), isDragging && 'opacity-35')} data-testid={`${testIdPrefix}-item-${id}`}>
      <button ref={setActivatorNodeRef} type="button" className="flex size-5 shrink-0 cursor-grab items-center justify-center rounded text-[var(--nova-text-faint)] opacity-45 transition-[opacity,color,background] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] hover:opacity-100 focus-visible:opacity-100 active:cursor-grabbing" aria-label={dragLabel} onClick={(e) => e.stopPropagation()} {...attributes} {...listeners}><GripVertical className="size-3" /></button>
      <TabsTrigger value={id} className="h-auto min-h-9 min-w-0 flex-1 justify-start rounded-[8px] border-0 bg-transparent px-1.5 py-1 text-left text-xs font-normal text-inherit shadow-none whitespace-normal transition-none after:hidden data-[state=active]:bg-transparent data-[state=active]:text-inherit dark:data-[state=active]:bg-transparent dark:data-[state=active]:text-inherit" data-testid={`${testIdPrefix}-trigger-${id}`}><ItemLabel title={title} subtitle={subtitle} /></TabsTrigger>
    </div>
  )
}

export function PresetConfigSectionEditor<T extends object>({
  sectionId, resetKey, title, description, summary, value, onChange, onSave, onValidityChange, layout = 'card', children,
}: {
  sectionId: string; resetKey: string; title: string; description: string; summary: string; value: T
  onChange: (value: T) => void; onSave: () => void; onValidityChange?: (valid: boolean) => void; layout?: 'card' | 'flush'
  children: (props: { value: T; onChange: (value: T) => void; onValidityChange: (valid: boolean) => void; resetKey: string }) => ReactNode
}) {
  const { t } = useTranslation()
  const [viewMode, setViewMode] = useState<PresetConfigViewMode>(() => loadViewMode(sectionId))
  const [jsonDraft, setJsonDraft] = useState(() => formatPresetJSON(value)), [jsonError, setJsonError] = useState('')
  const [visualValid, setVisualValid] = useState(true), [folded, setFolded] = useState(false)
  const editorRef = useRef<Parameters<OnMount>[0] | null>(null), onSaveRef = useRef(onSave); onSaveRef.current = onSave
  const valid = !jsonError && visualValid, validRef = useRef(valid); validRef.current = valid
  const flush = layout === 'flush'

  useEffect(() => onValidityChange?.(valid), [onValidityChange, valid])
  useEffect(() => { setJsonDraft(formatPresetJSON(value)); setJsonError(''); setVisualValid(true); setFolded(false) }, [resetKey])
  useEffect(() => { if (viewMode === 'visual' || !jsonError) setJsonDraft(formatPresetJSON(value)) }, [jsonError, value, viewMode])

  const handleMount: OnMount = (editor, monaco) => {
    editorRef.current = editor
    editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, () => { if (validRef.current) onSaveRef.current() })
  }
  const updateJSON = (nextValue: string) => {
    setJsonDraft(nextValue)
    try {
      const parsed = JSON.parse(nextValue)
      if (Array.isArray(value) ? !Array.isArray(parsed) : !isRecord(parsed)) throw new Error(t(Array.isArray(value) ? 'settingPanel.presetConfig.jsonArrayRequired' : 'settingPanel.storyDirector.jsonObjectRequired'))
      setJsonError(''); onChange(parsed as T)
    } catch (err) { setJsonError(err instanceof Error ? err.message : t('settingPanel.storyDirector.invalidJSON')) }
  }
  const modeBtn = (mode: PresetConfigViewMode, icon: ReactNode, label: string) => (
    <Button type="button" variant="ghost" size="sm" onClick={() => { if (mode === 'visual' && jsonError) return; setViewMode(mode); saveViewMode(sectionId, mode) }} aria-pressed={viewMode === mode} className={cn('h-7 rounded-[9px] border-0 px-3 text-[11px] transition-colors', viewMode === mode ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]')}>{icon}{label}</Button>
  )

  return (
    <section className={cn(flush ? 'flex h-full min-h-0 flex-1 flex-col overflow-hidden bg-[var(--nova-bg)]' : 'w-full self-start overflow-hidden rounded-[14px] border border-[var(--nova-border)] bg-[var(--nova-surface)]')}>
      <div className={cn(flush ? 'flex h-full min-h-0 flex-1 flex-col overflow-hidden bg-[var(--nova-surface)]' : 'overflow-hidden bg-transparent')}>
        <div className={cn('flex flex-wrap items-start justify-between gap-x-3 gap-y-2 border-b border-[var(--nova-border)]', flush ? 'shrink-0 px-3 py-2' : 'px-3 py-2.5')}>
          <div className="min-w-0 flex-1 basis-48">
            <div className="flex min-w-0 flex-wrap items-center gap-2"><div className="truncate text-sm font-semibold text-[var(--nova-text)]">{title}</div><Badge variant="outline" className="h-5 rounded-full border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 text-[10px] font-normal text-[var(--nova-text-faint)]">{summary}</Badge></div>
            <div className="mt-0.5 line-clamp-2 max-w-[78ch] text-[11px] leading-4 text-[var(--nova-text-faint)]">{description}</div>
          </div>
          <div className="flex shrink-0 flex-wrap items-center justify-end gap-2">
            <div className="flex h-8 items-center gap-1 rounded-[11px] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-1">{modeBtn('visual', <Eye />, t('settingPanel.presetConfig.visualView'))}{modeBtn('json', <Braces />, t('settingPanel.presetConfig.jsonView'))}</div>
            {viewMode === 'json' && (
              <Button type="button" className="nova-nav-item h-8 gap-1.5 rounded-[10px] border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 text-[11px] text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" variant="outline" size="sm" onClick={() => { const next = !folded; void editorRef.current?.getAction(next ? 'editor.foldAll' : 'editor.unfoldAll')?.run(); editorRef.current?.focus(); setFolded(next) }}>
                {folded ? <ChevronDown /> : <ChevronRight />}{t(folded ? 'settingPanel.json.expandAll' : 'settingPanel.json.collapseAll')}
              </Button>
            )}
          </div>
        </div>
        {viewMode === 'visual' ? (
          <div className={cn('preset-config-visual-container', flush ? 'min-h-0 flex-1 p-0' : 'p-3')} data-testid="preset-config-visual-editor">{children({ value, onChange, onValidityChange: setVisualValid, resetKey })}</div>
        ) : (
          <div className={cn('nova-field overflow-hidden rounded-[12px] p-0', flush ? 'm-3 min-h-44 flex-1' : 'm-3 h-[320px] min-h-44 resize-y')} data-testid="story-director-json-editor">
            <DenovaMonacoEditor
              height="100%" language="json" value={jsonDraft} onChange={(nextValue) => updateJSON(nextValue ?? '')} onMount={handleMount}
              options={{ ariaLabel: title, automaticLayout: true, fixedOverflowWidgets: true, folding: true, foldingStrategy: 'indentation', formatOnPaste: true, formatOnType: true, glyphMargin: false, lineDecorationsWidth: 10, lineNumbers: 'on', lineNumbersMinChars: 3, minimap: { enabled: false }, padding: { top: 12, bottom: 12 }, renderLineHighlight: 'line', roundedSelection: true, scrollBeyondLastLine: false, scrollbar: { horizontalScrollbarSize: 10, verticalScrollbarSize: 10 }, tabSize: 2, wordWrap: 'on' }}
            />
          </div>
        )}
        {jsonError && <div className="mx-3 mb-3 rounded-[var(--nova-radius)] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-2 py-1 text-[11px] text-[var(--nova-danger)]">{jsonError}</div>}
        {jsonError && viewMode === 'json' && <div className="mx-3 mb-3 text-[11px] text-[var(--nova-danger)]">{t('settingPanel.presetConfig.fixJSONBeforeVisual')}</div>}
      </div>
    </section>
  )
}
