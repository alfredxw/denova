import { useEffect, useState } from 'react'

const DEFAULT_MOBILE_QUERY = '(max-width: 1023px)'

export function useIsMobile(query = DEFAULT_MOBILE_QUERY) {
  const [matches, setMatches] = useState(() => (typeof window !== 'undefined' ? window.matchMedia(query).matches : false))
  useEffect(() => {
    if (typeof window === 'undefined') return
    const mq = window.matchMedia(query)
    const update = () => setMatches(mq.matches)
    update()
    mq.addEventListener('change', update)
    return () => mq.removeEventListener('change', update)
  }, [query])
  return matches
}
