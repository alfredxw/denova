import { CheckCircle2, Circle, CircleDot, ListTodo } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { TodoChatMessage, ToolCallChatMessage } from '@/lib/api'
import { parsePartialJson } from '@/lib/partial-json'
import { ToolInspectorButton } from './ToolInspector'
import { stripToolResultMetadata } from './message-tool'

interface TodoItem {
  id?: string
  step: string
  status: string
}

type RawTodo = { id?: string; text?: string; status?: string; delete?: boolean }

/** Tolerates partial streamed arguments, then trusts the structured final result. */
export function TodoListBlock({ message }: { message: ToolCallChatMessage | TodoChatMessage }) {
  const { t } = useTranslation()
  const tool = message.role === 'tool_call' ? message : null
  const status = tool ? tool.status || 'running' : 'success'
  const resultPlan = status === 'success' ? parseTodoPlanResult(tool ? stripToolResultMetadata(tool.result || '') : message.content || '') : null
  const todos = resultPlan ?? parseTodoPlanFromArgs(tool?.args || '')
  const completed = todos.filter((item) => item.status === 'completed').length
  const headline = todos.find((item) => item.status === 'in_progress')?.step || t(status === 'success' ? 'chat.todo.updated' : 'chat.todo.updating')

  return (
    <div className="flex justify-start">
      <div className="w-full overflow-hidden rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs shadow-[var(--nova-shadow)]">
        <div className="flex min-h-10 min-w-0 items-center gap-2 px-3 py-2 transition-colors hover:bg-[var(--nova-hover)]">
          <span className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]">
            <ListTodo className="h-3.5 w-3.5" />
          </span>
          <span className="shrink-0 font-medium text-[var(--nova-text)]">{t('chat.todo.list')}</span>
          {todos.length > 0 && (
            <span className="shrink-0 rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--nova-text-faint)]">
              {completed}/{todos.length}
            </span>
          )}
          <span className="min-w-0 flex-1 truncate text-[var(--nova-text-faint)]">{headline}</span>
          {tool && <ToolInspectorButton />}
        </div>
        {todos.length > 0 ? (
          <ul className="grid gap-1 border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2.5">
            {todos.map((todo, i) => {
              const done = todo.status === 'completed'
              const active = todo.status === 'in_progress'
              return (
                <li key={i} className={`flex items-start gap-2 rounded-md px-2 py-1.5 leading-5 ${active ? 'border border-[var(--nova-border)] bg-[var(--nova-hover)]' : ''}`}>
                  {done ? <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[var(--nova-accent-green)]" />
                    : active ? <CircleDot className="mt-0.5 h-3.5 w-3.5 shrink-0 animate-pulse text-[var(--nova-text)]" />
                      : <Circle className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
                  <span className={done ? 'text-[var(--nova-text-faint)] line-through' : active ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}>{todo.step}</span>
                </li>
              )
            })}
          </ul>
        ) : (
          <div className="border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2.5 text-[var(--nova-text-faint)]">
            {t(status === 'running' ? 'chat.todo.parsing' : 'chat.todo.empty')}
          </div>
        )}
      </div>
    </div>
  )
}

function toTodoItems(raw?: RawTodo[]): TodoItem[] {
  return (raw || [])
    .filter((m): m is RawTodo & { text: string } => Boolean(m && typeof m === 'object' && !m.delete && typeof m.text === 'string' && m.text.trim() !== ''))
    .map((m) => ({ id: m.id, step: m.text, status: m.status || 'pending' }))
}

function parseTodoPlanResult(result: string): TodoItem[] | null {
  if (!result) return null
  try {
    const data = JSON.parse(result) as { schema?: string; items?: RawTodo[] }
    if (data.schema === 'agent.todo.v1' && Array.isArray(data.items)) return toTodoItems(data.items)
  } catch { /* ignore non-JSON */ }
  return null
}

function parseTodoPlanFromArgs(args: string): TodoItem[] {
  const trimmed = args.trim()
  if (!trimmed) return []
  const parsed = parsePartialJson(trimmed) as { items?: RawTodo[]; mutations?: RawTodo[] } | undefined
  if (parsed && typeof parsed === 'object') {
    if (Array.isArray(parsed.items)) return toTodoItems(parsed.items)
    if (Array.isArray(parsed.mutations)) return toTodoItems(parsed.mutations)
  }
  return []
}
