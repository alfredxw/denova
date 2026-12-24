const LANGUAGE_BY_EXTENSION: Readonly<Record<string, string>> = {
  bash: 'shell', sh: 'shell', zsh: 'shell',
  c: 'c', h: 'c', cc: 'cpp', cpp: 'cpp', hpp: 'cpp', cs: 'csharp',
  css: 'css', less: 'less', sass: 'scss', scss: 'scss',
  go: 'go', gql: 'graphql', graphql: 'graphql', prisma: 'graphql',
  html: 'html', vue: 'html', xml: 'xml',
  java: 'java', kt: 'kotlin', kts: 'kotlin', swift: 'swift',
  js: 'javascript', jsx: 'javascript', mjs: 'javascript', ts: 'typescript', tsx: 'typescript',
  json: 'json', jsonc: 'json', yaml: 'yaml', yml: 'yaml', toml: 'ini',
  lua: 'lua', md: 'markdown', markdown: 'markdown', mdx: 'markdown',
  php: 'php', py: 'python', rb: 'ruby', rs: 'rust', sql: 'sql',
}

const LANGUAGE_BY_NAME: Readonly<Record<string, string>> = { dockerfile: 'dockerfile', makefile: 'plaintext' }

export function projectFileLanguage(path: string): string {
  const name = path.split('/').at(-1)?.toLowerCase() ?? ''
  if (LANGUAGE_BY_NAME[name]) return LANGUAGE_BY_NAME[name]
  return LANGUAGE_BY_EXTENSION[name.includes('.') ? name.split('.').at(-1) ?? '' : ''] ?? 'plaintext'
}

/** MDX stays in source mode because rendering executable MDX is not safe here. */
export function isPreviewableMarkdown(path: string): boolean {
  const name = path.split('/').at(-1)?.toLowerCase() ?? ''
  return name.endsWith('.md') || name.endsWith('.markdown')
}
