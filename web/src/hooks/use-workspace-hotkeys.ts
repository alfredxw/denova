import { useEffect } from 'react'
import { useHotkeys } from 'react-hotkeys-hook'
import { isComposingKeyboardEvent, isEditableTarget, isNativeTextEditingShortcut } from '@/lib/keyboard'

interface WorkspaceHotkeysOptions {
  onSave?: () => void | Promise<void>
  onOpenCommand?: () => void
  onOpenSearch?: () => void
  onGenerate?: () => void
  onOpenDiff?: () => void
  onToggleRightPanel?: () => void
  onToggleReferencePane?: () => void
}

const HOTKEY_OPTS = { enableOnFormTags: true, enableOnContentEditable: true }

/** Registers global workbench shortcuts and forwards events without owning business APIs. */
export function useWorkspaceHotkeys({ onSave, onOpenCommand, onOpenSearch, onGenerate, onOpenDiff, onToggleRightPanel, onToggleReferencePane }: WorkspaceHotkeysOptions) {
  const skip = (e: KeyboardEvent) => isEditableTarget(e.target) || isNativeTextEditingShortcut(e)

  // Capture Cmd/Ctrl+K and Cmd/Ctrl+\ globally so editable surfaces never swallow them.
  useEffect(() => {
    if (!onOpenCommand && !onToggleReferencePane) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (isComposingKeyboardEvent(e) || !(e.metaKey || e.ctrlKey) || e.altKey || e.shiftKey) return
      if (onOpenCommand && e.key.toLowerCase() === 'k') { e.preventDefault(); e.stopPropagation(); onOpenCommand() }
      else if (onToggleReferencePane && (e.code === 'Backslash' || e.key === '\\')) { e.preventDefault(); e.stopPropagation(); onToggleReferencePane() }
    }
    window.addEventListener('keydown', onKeyDown, { capture: true })
    return () => window.removeEventListener('keydown', onKeyDown, { capture: true })
  }, [onOpenCommand, onToggleReferencePane])

  useHotkeys('meta+s, ctrl+s', (e) => { e.preventDefault(); void onSave?.() }, HOTKEY_OPTS, [onSave])
  useHotkeys('meta+shift+f, ctrl+shift+f', (e) => {
    const inEditor = e.target instanceof HTMLElement && Boolean(e.target.closest('.editor-content'))
    if (isNativeTextEditingShortcut(e) || (isEditableTarget(e.target) && !inEditor)) return
    e.preventDefault(); onOpenSearch?.()
  }, HOTKEY_OPTS, [onOpenSearch])
  useHotkeys('meta+enter, ctrl+enter', (e) => { if (!skip(e)) { e.preventDefault(); onGenerate?.() } }, HOTKEY_OPTS, [onGenerate])
  useHotkeys('meta+shift+d, ctrl+shift+d', (e) => { if (!skip(e)) { e.preventDefault(); onOpenDiff?.() } }, HOTKEY_OPTS, [onOpenDiff])
  useHotkeys('meta+alt+b, ctrl+alt+b', (e) => { e.preventDefault(); onToggleRightPanel?.() }, HOTKEY_OPTS, [onToggleRightPanel])
}
