import { useEffect, useMemo, useRef } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { getLoreCategories } from '@/lib/api-client/lore'
import { subscribeLoreInvalidation } from './events'
import { DEFAULT_LORE_CATEGORIES, knowledgeSections } from './knowledge-sections'

export const loreCategoriesKey = (projectId: string) => ['lore-categories', projectId] as const

/** Category definitions belong to the project and are shared by every Lore view. */
export function useLoreCategories(projectId: string, refreshSignal = 0) {
  const client = useQueryClient()
  const query = useQuery({
    queryKey: loreCategoriesKey(projectId),
    queryFn: () => getLoreCategories(projectId),
    enabled: Boolean(projectId),
    staleTime: 30_000,
  })
  const invalidate = () => { void client.invalidateQueries({ queryKey: loreCategoriesKey(projectId) }, { cancelRefetch: false }) }
  useEffect(() => subscribeLoreInvalidation(projectId, invalidate, { workspace: true }), [client, projectId])
  const refreshRef = useRef(refreshSignal)
  useEffect(() => {
    if (refreshRef.current === refreshSignal) return
    refreshRef.current = refreshSignal
    invalidate()
  }, [client, projectId, refreshSignal])
  const categories = query.data || DEFAULT_LORE_CATEGORIES
  const sections = useMemo(() => knowledgeSections(categories), [categories])
  return { ...query, categories, sections }
}
