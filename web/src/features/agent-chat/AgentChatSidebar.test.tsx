import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AgentChatProject } from './api'
import { AgentChatActivitySidebar, AgentChatProjectDetailsCard, AgentChatSidebarToggle, type AgentChatActivitySidebarProps } from './AgentChatSidebar'

vi.mock('@/features/platform/PluginWorkspace', () => ({ PluginActionsMenuItem: () => null }))

const makeProject = (id: string, overrides: Partial<AgentChatProject> = {}): AgentChatProject => ({
  id, name: id, path: `/workspace/${id}`, type: 'book', status: 'available', current: false, total: 1, sessions: [], ...overrides,
})

const sidebarProps = (projects: AgentChatProject[] = [], activeProjectId = 'a'): AgentChatActivitySidebarProps => ({
  projects, activitiesByProject: new Map(), loading: false, error: '', activeProjectId, projectDirectoryBusy: false,
  onSelectProject: vi.fn(), onOpenActivity: vi.fn(), onOpenSession: vi.fn(), onRenameSession: vi.fn(),
  onDeleteSession: vi.fn(), onCreateSession: vi.fn(), onOpenHistory: vi.fn(), onAddProject: vi.fn(),
  onRenameProject: vi.fn(), onRelinkProject: vi.fn(), onArchiveProject: vi.fn(),
})

const projectToggle = (container: HTMLElement, id: string) =>
  container.querySelector(`[data-slot="agent-chat-project-toggle"][data-project-id="${id}"]`) as HTMLButtonElement

beforeEach(() => localStorage.clear())
afterEach(() => vi.useRealTimers())

describe('AgentChatActivitySidebar', () => {
  it.each([false, true])('expands only the active project immediately (asynchronous projects: %s)', (asyncProjects) => {
    const initial = sidebarProps(asyncProjects ? [] : [makeProject('a'), makeProject('b')])
    const { container, rerender } = render(<AgentChatActivitySidebar {...initial} />)
    if (asyncProjects) rerender(<AgentChatActivitySidebar {...initial} projects={[makeProject('a'), makeProject('b')]} />)
    expect(projectToggle(container, 'a')).toHaveAttribute('aria-expanded', 'true')
    expect(projectToggle(container, 'b')).toHaveAttribute('aria-expanded', 'false')
  })

  it('preserves row toggles across selection and refresh, while external selection expands the project', () => {
    const initial = sidebarProps([makeProject('a'), makeProject('b')])
    const { container, rerender } = render(<AgentChatActivitySidebar {...initial} />)
    fireEvent.click(projectToggle(container, 'b'))
    expect(initial.onSelectProject).toHaveBeenCalledWith(initial.projects[1])
    rerender(<AgentChatActivitySidebar {...initial} activeProjectId="b" />)
    expect(projectToggle(container, 'b')).toHaveAttribute('aria-expanded', 'true')
    fireEvent.click(projectToggle(container, 'b'))
    rerender(<AgentChatActivitySidebar {...initial} activeProjectId="b" projects={[makeProject('a'), makeProject('b'), makeProject('c')]} />)
    expect(projectToggle(container, 'b')).toHaveAttribute('aria-expanded', 'false')
    expect(projectToggle(container, 'c')).toHaveAttribute('aria-expanded', 'false')
    rerender(<AgentChatActivitySidebar {...initial} activeProjectId="a" />)
    rerender(<AgentChatActivitySidebar {...initial} activeProjectId="b" />)
    expect(projectToggle(container, 'b')).toHaveAttribute('aria-expanded', 'true')
  })
})

describe('AgentChatProjectDetailsCard', () => {
  const project = makeProject('project', { name: 'Project', type: 'general', total: 0 })

  it('does not open a delayed project card after pointer and focus have left', async () => {
    vi.useFakeTimers()
    render(<><AgentChatProjectDetailsCard project={project} active manualSorting={false}><button>Project</button></AgentChatProjectDetailsCard><button>Composer</button></>)
    const trigger = screen.getByRole('button', { name: 'Project' })
    fireEvent.pointerEnter(trigger, { pointerType: 'mouse' })
    act(() => trigger.focus())
    fireEvent.pointerLeave(trigger, { pointerType: 'mouse' })
    act(() => screen.getByRole('button', { name: 'Composer' }).focus())
    await act(async () => { await vi.advanceTimersByTimeAsync(1000) })
    expect(screen.queryByText(project.path)).not.toBeInTheDocument()
  })

  it('keeps project details accessible from keyboard focus', async () => {
    vi.useFakeTimers()
    render(<AgentChatProjectDetailsCard project={project} active manualSorting={false}><button>Project</button></AgentChatProjectDetailsCard>)
    act(() => screen.getByRole('button', { name: 'Project' }).focus())
    await act(async () => { await vi.advanceTimersByTimeAsync(1000) })
    expect(screen.getByText(project.path)).toBeVisible()
  })
})

describe('AgentChatSidebarToggle', () => {
  it('previews without pinning, allows entering the panel, and dismisses on leave or Escape', () => {
    vi.useFakeTimers()
    const onToggle = vi.fn()
    const { container } = render(<AgentChatSidebarToggle visible={false} onToggle={onToggle} tree={sidebarProps([], '')} />)
    const button = screen.getByRole('button', { name: '显示项目导航' })
    expect(screen.getAllByRole('button')).toHaveLength(1)
    fireEvent.mouseEnter(button); act(() => { vi.advanceTimersByTime(120) })
    const panel = container.querySelector('[data-agent-chat-sidebar-peek]')!
    expect(panel).toBeInTheDocument()
    expect(onToggle).not.toHaveBeenCalled()
    fireEvent.mouseLeave(button); act(() => { vi.advanceTimersByTime(80) })
    fireEvent.mouseEnter(panel); act(() => { vi.advanceTimersByTime(160) })
    expect(panel).toBeInTheDocument()
    fireEvent.keyDown(button, { key: 'Escape' })
    expect(panel).toHaveAttribute('inert')
    fireEvent.mouseEnter(button); act(() => { vi.advanceTimersByTime(120) })
    fireEvent.mouseLeave(button); act(() => { vi.advanceTimersByTime(160) })
    expect(container.querySelector('[data-agent-chat-sidebar-peek]:not([inert])')).toBeNull()
  })

  it('pins using the same button and cancels pending previews when clicked', () => {
    vi.useFakeTimers()
    const onToggle = vi.fn()
    const tree = sidebarProps([], '')
    const { container, rerender } = render(<AgentChatSidebarToggle visible={false} onToggle={onToggle} tree={tree} />)
    const button = screen.getByRole('button', { name: '显示项目导航' })
    fireEvent.mouseEnter(button); fireEvent.click(button)
    expect(onToggle).toHaveBeenCalledTimes(1)
    rerender(<AgentChatSidebarToggle visible onToggle={onToggle} tree={tree} />)
    act(() => { vi.advanceTimersByTime(200) })
    expect(screen.getByRole('button', { name: '隐藏项目导航' })).toBe(button)
    expect(container.querySelector('[data-agent-chat-sidebar-peek]:not([inert])')).toBeNull()
  })
})
