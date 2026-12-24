const EDITABLE_FORM_TAGS = new Set(['INPUT', 'TEXTAREA', 'SELECT'])

interface KeyboardShortcutEvent { key: string; metaKey: boolean; ctrlKey: boolean; altKey: boolean }
interface ComposingKeyboardEvent { isComposing?: boolean; keyCode?: number; nativeEvent?: { isComposing?: boolean; keyCode?: number } }

export function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  if (EDITABLE_FORM_TAGS.has(target.tagName) || target.closest('[contenteditable="true"]')) return true
  for (let node: HTMLElement | null = target; node; node = node.parentElement) {
    if (node.isContentEditable || node.contentEditable === 'true') return true
  }
  return false
}

export const isNativeTextEditingShortcut = (e: KeyboardShortcutEvent): boolean =>
  !e.altKey && (e.metaKey || e.ctrlKey) && 'acxvzy'.includes(e.key.toLowerCase()) && e.key.length === 1

export const isSaveShortcut = (e: KeyboardShortcutEvent): boolean =>
  !e.altKey && (e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's'

export const isComposingKeyboardEvent = (e: ComposingKeyboardEvent): boolean =>
  Boolean(e.isComposing || e.nativeEvent?.isComposing || e.keyCode === 229 || e.nativeEvent?.keyCode === 229)
