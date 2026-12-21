import { requestJSON, sendJSON } from './client'
import type {
  LoreAsset, LoreCategory, LoreClassificationApplyRequest, LoreClassificationPreview,
  LoreClassificationPreviewRequest, LoreIndexGuide, LoreIndexPreview, LoreIndexSnapshot,
  LoreItem, LoreItemImageGenerateRequest, LoreItemSpeechGenerateRequest, LoreMaterialMutation, LoreTypeApplyResult,
} from './types'
import { projectFileAssetURL } from './project-files'
import { projectAPIPath } from './project-scope'

const lorePath = (projectId: string, suffix: string) => projectAPIPath(projectId, `book/lore/${suffix.replace(/^\/+/, '')}`)

export type LoreCategoryMutation =
  | { op: 'create'; name: string }
  | { op: 'rename'; id: string; name: string }
  | { op: 'delete'; id: string; destination_id: string }
  | { op: 'move'; id: string; index: number }

export const getLoreIndex = (projectId: string) => requestJSON<LoreIndexSnapshot>(lorePath(projectId, 'index'))
export const updateLoreIndex = (projectId: string, guide: LoreIndexGuide, baseRevision: string) =>
  sendJSON<LoreIndexSnapshot>(lorePath(projectId, 'index'), 'PUT', { guide, base_revision: baseRevision })
export const previewLoreIndex = (projectId: string, guide: LoreIndexGuide) =>
  sendJSON<LoreIndexPreview>(lorePath(projectId, 'index/preview'), 'POST', guide)
export const getLoreCategories = (projectId: string) => requestJSON<LoreCategory[]>(lorePath(projectId, 'categories'))
export const mutateLoreCategory = (projectId: string, input: LoreCategoryMutation) =>
  sendJSON<LoreCategory[]>(lorePath(projectId, 'categories'), 'POST', input)
export const previewLoreClassification = (projectId: string, input: LoreClassificationPreviewRequest = {}) =>
  sendJSON<LoreClassificationPreview>(lorePath(projectId, 'classification/preview'), 'POST', input, { timeoutMs: 0 })
export const applyLoreClassification = (projectId: string, input: LoreClassificationApplyRequest) =>
  sendJSON<LoreTypeApplyResult>(lorePath(projectId, 'classification/apply'), 'POST', input, { timeoutMs: 0 })
export const generateLoreItemImage = (projectId: string, id: string, input: LoreItemImageGenerateRequest = {}) =>
  sendJSON<LoreItem>(lorePath(projectId, `items/${encodeURIComponent(id)}/image/generate`), 'POST', input, { timeoutMs: 0 })
export const generateLoreItemSpeech = (projectId: string, id: string, input: LoreItemSpeechGenerateRequest) =>
  sendJSON<LoreItem>(lorePath(projectId, `items/${encodeURIComponent(id)}/speech/generate`), 'POST', input, { timeoutMs: 0 })
export const getLoreAssets = (projectId: string) => requestJSON<LoreAsset[]>(lorePath(projectId, 'assets'))
export const mutateLoreMaterial = (projectId: string, id: string, mutation: LoreMaterialMutation) =>
  sendJSON<LoreItem>(lorePath(projectId, `items/${encodeURIComponent(id)}/materials`), 'POST', mutation)

export function uploadLoreItemMaterial(projectId: string, id: string, file: File): Promise<LoreItem> {
  const form = new FormData()
  form.append('file', file, file.name)
  return requestJSON(lorePath(projectId, `items/${encodeURIComponent(id)}/materials/upload`), { method: 'POST', body: form, timeoutMs: 60_000 })
}

/** Remote media bypasses the project file endpoint; URLs never become file paths. */
export const loreMaterialURL = (projectId: string, asset: Pick<LoreAsset, 'path' | 'url'>) =>
  asset.url || (asset.path ? projectFileAssetURL(projectId, asset.path) : '')
export const loreImageURL = (projectId: string, item?: LoreItem) =>
  item?.image?.image_url || (item?.image?.image_path ? projectFileAssetURL(projectId, item.image.image_path) : '')
