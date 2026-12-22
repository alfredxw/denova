export const DEFAULT_DECISION_MODEL = 'decision-model'

export const DEFAULT_BAILIAN_BASE_URL = 'https://token-plan.cn-beijing.maas.aliyuncs.com'

const COMPATIBLE_SUFFIX = '/compatible-mode/v1'

/** Derives the full System One endpoint from a shared Bailian Base URL. */
export function bailianSystemOneURL(baseURL = DEFAULT_BAILIAN_BASE_URL): string {
  const trimmed = baseURL.trim().replace(/\/+$/, '')
  const origin = trimmed.endsWith(COMPATIBLE_SUFFIX) ? trimmed.slice(0, -COMPATIBLE_SUFFIX.length) : trimmed
  return `${origin}${COMPATIBLE_SUFFIX}/systemone`
}
