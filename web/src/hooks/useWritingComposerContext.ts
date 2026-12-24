import { useCallback, useEffect, useState } from 'react'
import type { TextSelection } from '@/lib/api'

/** Workbench-level composer context shared between Writing surfaces and the active Writing Agent. */
export function useWritingComposerContext(workspace: string) {
  const [references, setReferences] = useState<string[]>([])
  const [loreReferences, setLoreReferences] = useState<string[]>([])
  const [styleScenes, setStyleScenes] = useState<string[]>([])
  const [textSelections, setTextSelections] = useState<TextSelection[]>([])

  useEffect(() => { setReferences([]); setLoreReferences([]); setStyleScenes([]); setTextSelections([]) }, [workspace])

  return {
    references, loreReferences, styleScenes, textSelections,
    addReference: useCallback((p: string) => setReferences((prev) => Array.from(new Set([...prev, p]))), []),
    removeReference: useCallback((p: string) => setReferences((prev) => prev.filter((x) => x !== p)), []),
    addLoreReference: useCallback((id: string) => setLoreReferences((prev) => Array.from(new Set([...prev, id]))), []),
    removeLoreReference: useCallback((id: string) => setLoreReferences((prev) => prev.filter((x) => x !== id)), []),
    addStyleScene: useCallback((s: string) => { const t = s.trim(); if (t) setStyleScenes((prev) => Array.from(new Set([...prev, t]))) }, []),
    removeStyleScene: useCallback((s: string) => setStyleScenes((prev) => prev.filter((x) => x !== s)), []),
    addTextSelection: useCallback((sel: TextSelection) => setTextSelections((prev) => [...prev, sel]), []),
    removeTextSelection: useCallback((idx: number) => setTextSelections((prev) => prev.filter((_, i) => i !== idx)), []),
  }
}
