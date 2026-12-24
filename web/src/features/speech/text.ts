import { fromMarkdown } from 'mdast-util-from-markdown'

export interface SpeechContentSettings { mode: 'all' | 'quoted'; ignore_asterisks: boolean }
interface MarkdownNode { type: string; value?: string; children?: MarkdownNode[]; position?: { start: { offset?: number } } }

const QUOTE_PAIRS: Record<string, string> = { '“': '”', '"': '"', '「': '」', '『': '』' }
const SKIP_NODES = new Set(['code', 'inlineCode', 'image', 'imageReference', 'definition'])
const BLOCK_NODES = new Set(['paragraph', 'heading', 'listItem', 'blockquote'])

/** Read visible prose, never media, code, or Markdown syntax. */
export function speechText(markdown: string, settings: SpeechContentSettings): string {
  markdown = markdown.replace(/<(audio|video|script|style|pre|code)\b[^>]*>[\s\S]*?<\/\1\s*>/gi, '')
  if (settings.ignore_asterisks) markdown = markdown.replace(/(?<![\\*])\*(?!\*)[^*]+(?<!\\)\*(?!\*)/g, '')
  const plain = (node: MarkdownNode): string => {
    if (SKIP_NODES.has(node.type)) return ''
    if (node.type === 'break') return '\n'
    if (node.type === 'text') return node.value || ''
    if (node.type === 'html') { const doc = new DOMParser().parseFromString(node.value || '', 'text/html'); doc.querySelectorAll('audio,video,img,script,style,pre,code').forEach(el => el.remove()); return doc.body.textContent || '' }
    if (node.type === 'emphasis' && settings.ignore_asterisks && markdown[node.position?.start.offset ?? -1] === '*') return ''
    const text = (node.children || []).map(plain).join('')
    return text && BLOCK_NODES.has(node.type) ? `${text}\n` : text
  }
  const text = plain(fromMarkdown(markdown))
    .replace(/(?:https?:\/\/|file:\/\/|data:|www\.)[^\s<>「」『』“”"]+/gi, '')
    .replace(/(?:[A-Za-z]:[\\/]|(?:\.\.?[\\/]|\/))[\w./\\%-]+\.(?:png|jpe?g|gif|webp|svg|mp3|wav|ogg|mp4|webm)(?:\?\S*)?/gi, '')
  return (settings.mode === 'quoted' ? quotedText(text) : text).replace(/[ \t]+/g, ' ').replace(/\n{3,}/g, '\n\n').trim()
}

function quotedText(text: string): string {
  const stack: string[] = [], segments: string[] = []; let cur = ''
  for (const ch of text) {
    if (stack.length && ch === stack.at(-1)) { stack.pop(); if (!stack.length) { segments.push(cur); cur = '' } }
    else if (QUOTE_PAIRS[ch]) stack.push(QUOTE_PAIRS[ch])
    else if (stack.length) cur += ch
  }
  return segments.filter(s => s.trim()).join('\n\n')
}

/** Each non-whitespace character appears once; prefer sentence boundaries without splitting surrogate pairs. */
export function speechChunks(text: string, limit = 1000): string[] {
  const chars = Array.from(text), chunks: string[] = []
  for (let start = 0; start < chars.length;) {
    let end = Math.min(start + limit, chars.length)
    if (end < chars.length) for (let i = end - 1; i >= start + limit / 2; i--) if (/[\n。！？.!?;；]/u.test(chars[i])) { end = i + 1; break }
    const chunk = chars.slice(start, end).join('').trim(); if (chunk) chunks.push(chunk)
    start = end
  }
  return chunks
}
