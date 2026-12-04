import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { OutlineFileActions } from './OutlineFileActions'

describe('OutlineFileActions', () => {
  it('shows the same platform shortcuts as project files and handles delete from the row', () => {
    render(
      <OutlineFileActions
        path="chapters/ch00001-opening.md"
        fileOperations={{
          projectId: 'project-1',
          workspace: '/workspace/book',
          getExistingPaths: () => [],
        }}
        onDeleteItem={vi.fn(async () => {})}
      >
        <button type="button">Opening</button>
      </OutlineFileActions>,
    )

    const row = screen.getByRole('button', { name: 'Opening' })
    fireEvent.contextMenu(row, { clientX: 20, clientY: 20 })

    expect(screen.getByText('Ctrl+Alt+C')).toBeInTheDocument()
    expect(screen.getByText('Ctrl+Alt+Shift+C')).toBeInTheDocument()
    expect(screen.getByText('Delete')).toBeInTheDocument()

    fireEvent.keyDown(row, { key: 'Delete' })
    expect(screen.getByRole('alertdialog')).toBeInTheDocument()
  })

  it('exposes insert before/after actions and defaults delete renumbering to checked', async () => {
    const onInsertBefore = vi.fn()
    const onInsertAfter = vi.fn()
    const onDeleteWithRenumber = vi.fn(async () => {})
    render(
      <OutlineFileActions
        path="chapters/ch00002-second.md"
        onInsertBefore={onInsertBefore}
        onInsertAfter={onInsertAfter}
        onDeleteWithRenumber={onDeleteWithRenumber}
      >
        <button type="button">Second</button>
      </OutlineFileActions>,
    )

    const row = screen.getByRole('button', { name: 'Second' })
    fireEvent.contextMenu(row, { clientX: 20, clientY: 20 })
    fireEvent.click(screen.getByRole('menuitem', { name: /在上方插入章节|Insert chapter before/i }))
    expect(onInsertBefore).toHaveBeenCalledWith('chapters/ch00002-second.md')

    fireEvent.contextMenu(row, { clientX: 20, clientY: 20 })
    fireEvent.click(screen.getByRole('menuitem', { name: /在下方插入章节|Insert chapter after/i }))
    expect(onInsertAfter).toHaveBeenCalledWith('chapters/ch00002-second.md')

    fireEvent.keyDown(row, { key: 'Delete' })
    const checkbox = screen.getByRole('checkbox')
    expect(checkbox).toBeChecked()
    fireEvent.click(checkbox)
    expect(checkbox).not.toBeChecked()
    fireEvent.click(screen.getByRole('button', { name: /删除|Delete/i }))
    await waitFor(() => {
      expect(onDeleteWithRenumber).toHaveBeenCalledWith('chapters/ch00002-second.md', false)
    })
  })
})
