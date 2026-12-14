import { describe, expect, it } from 'vitest'
import type { ProjectFileExplorerNode } from './model'
import { buildProjectFileDuplicatePlan, buildProjectFilePastePlan, nextProjectFileDuplicatePath } from './operations'

const node = (path: string, type: 'file' | 'dir', children?: ProjectFileExplorerNode[]): ProjectFileExplorerNode => ({
  id: path, path, name: path.slice(path.lastIndexOf('/') + 1), type, ignored: false, symlink: false, loaded: type === 'dir', loading: false, children,
})

describe('project file tree operations', () => {
  it('uses VS Code-style copy names for same-folder collisions', () => {
    expect(buildProjectFilePastePlan([node('notes.md', 'file'), node('notes copy.md', 'file')], { mode: 'copy', paths: ['notes.md'] }, '')).toEqual([
      { source: 'notes.md', destination: 'notes copy 2.md' },
    ])
  })

  it('does not move a directory into itself or one of its descendants', () => {
    expect(buildProjectFilePastePlan([node('src', 'dir', [node('src/nested', 'dir', [])])], { mode: 'cut', paths: ['src'] }, 'src/nested')).toEqual([])
  })

  it('duplicates each selected item beside its source with collision-free names', () => {
    const nodes = [node('docs', 'dir', [node('docs/guide.md', 'file'), node('docs/guide copy.md', 'file')]), node('src', 'dir', [])]
    expect(buildProjectFileDuplicatePlan(nodes, ['docs/guide.md', 'src'])).toEqual([
      { source: 'src', destination: 'src copy' },
      { source: 'docs/guide.md', destination: 'docs/guide copy 2.md' },
    ])
  })

  it('chooses a collision-free duplicate path from a flat workspace file list', () => {
    expect(nextProjectFileDuplicatePath(['chapters/chapter.md', 'chapters/chapter copy.md'], 'chapters/chapter.md')).toBe('chapters/chapter copy 2.md')
  })
})
