import { useCallback, useEffect, useState } from 'react'
import type { TextSelection } from '@/lib/api'

/**
 * Lightweight workbench-level composer context shared between the Writing
 * editor / Lore panel / outline and the active Writing Agent conversation.
 */
export function useWritingComposerContext(workspace: string) {
  const [references, setReferences] = useState<string[]>([])
  const [loreReferences, setLoreReferences] = useState<string[]>([])
  const [styleScenes, setStyleScenes] = useState<string[]>([])
  const [textSelections, setTextSelections] = useState<TextSelection[]>([])

  useEffect(() => {
    setReferences([])
    setLoreReferences([])
    setStyleScenes([])
    setTextSelections([])
  }, [workspace])

  const addReference = useCallback((path: string) => {
    setReferences((prev) => Array.from(new Set([...prev, path])))
  }, [])

  const removeReference = useCallback((path: string) => {
    setReferences((prev) => prev.filter((item) => item !== path))
  }, [])

  const addLoreReference = useCallback((id: string) => {
    setLoreReferences((prev) => Array.from(new Set([...prev, id])))
  }, [])

  const removeLoreReference = useCallback((id: string) => {
    setLoreReferences((prev) => prev.filter((item) => item !== id))
  }, [])

  const addStyleScene = useCallback((scene: string) => {
    const trimmed = scene.trim()
    if (!trimmed) return
    setStyleScenes((prev) => Array.from(new Set([...prev, trimmed])))
  }, [])

  const removeStyleScene = useCallback((scene: string) => {
    setStyleScenes((prev) => prev.filter((item) => item !== scene))
  }, [])

  const addTextSelection = useCallback((selection: TextSelection) => {
    setTextSelections((prev) => [...prev, selection])
  }, [])

  const removeTextSelection = useCallback((index: number) => {
    setTextSelections((prev) => prev.filter((_, idx) => idx !== index))
  }, [])

  return {
    references,
    loreReferences,
    styleScenes,
    textSelections,
    addReference,
    removeReference,
    addLoreReference,
    removeLoreReference,
    addStyleScene,
    removeStyleScene,
    addTextSelection,
    removeTextSelection,
  }
}
