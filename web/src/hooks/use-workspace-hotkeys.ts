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

/** Registers global workbench shortcuts and forwards events without owning business APIs. */
export function useWorkspaceHotkeys({
  onSave,
  onOpenCommand,
  onOpenSearch,
  onGenerate,
  onOpenDiff,
  onToggleRightPanel,
  onToggleReferencePane,
}: WorkspaceHotkeysOptions) {
  const shouldSkipWorkspaceAction = (event: KeyboardEvent) => {
    return isEditableTarget(event.target) || isNativeTextEditingShortcut(event)
  }

  // Capture Cmd/Ctrl+K globally so editable surfaces (TipTap, Monaco, textarea)
  // never swallow it as a dead key or chord prefix while IME composition remains intact.
  useEffect(() => {
    if (!onOpenCommand) return
    const handleKeyDown = (event: KeyboardEvent) => {
      if (isComposingKeyboardEvent(event)) return
      if (!(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey) return
      if (event.key.toLowerCase() !== 'k') return
      event.preventDefault()
      event.stopPropagation()
      onOpenCommand()
    }
    window.addEventListener('keydown', handleKeyDown, { capture: true })
    return () => window.removeEventListener('keydown', handleKeyDown, { capture: true })
  }, [onOpenCommand])

  // Capture Cmd/Ctrl+\ globally so editable surfaces (TipTap, Monaco, textarea)
  // never swallow the split-reference toggle while IME composition remains intact.
  useEffect(() => {
    if (!onToggleReferencePane) return
    const handleKeyDown = (event: KeyboardEvent) => {
      if (isComposingKeyboardEvent(event)) return
      if (!(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey) return
      if (event.code !== 'Backslash' && event.key !== '\\') return
      event.preventDefault()
      event.stopPropagation()
      onToggleReferencePane()
    }
    window.addEventListener('keydown', handleKeyDown, { capture: true })
    return () => window.removeEventListener('keydown', handleKeyDown, { capture: true })
  }, [onToggleReferencePane])

  useHotkeys('meta+s, ctrl+s', (event) => {
    event.preventDefault()
    void onSave?.()
  }, { enableOnFormTags: true, enableOnContentEditable: true }, [onSave])

  useHotkeys('meta+shift+f, ctrl+shift+f', (event) => {
    const inEditor = event.target instanceof HTMLElement && Boolean(event.target.closest('.editor-content'))
    if (isNativeTextEditingShortcut(event) || (isEditableTarget(event.target) && !inEditor)) return
    event.preventDefault()
    onOpenSearch?.()
  }, { enableOnFormTags: true, enableOnContentEditable: true }, [onOpenSearch])

  useHotkeys('meta+enter, ctrl+enter', (event) => {
    if (shouldSkipWorkspaceAction(event)) return
    event.preventDefault()
    onGenerate?.()
  }, { enableOnFormTags: true, enableOnContentEditable: true }, [onGenerate])

  useHotkeys('meta+shift+d, ctrl+shift+d', (event) => {
    if (shouldSkipWorkspaceAction(event)) return
    event.preventDefault()
    onOpenDiff?.()
  }, { enableOnFormTags: true, enableOnContentEditable: true }, [onOpenDiff])

  useHotkeys('meta+alt+b, ctrl+alt+b', (event) => {
    event.preventDefault()
    onToggleRightPanel?.()
  }, { enableOnFormTags: true, enableOnContentEditable: true }, [onToggleRightPanel])
}
