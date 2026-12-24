import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Archive, BadgeHelp, ClipboardList, Command as CommandIcon, GitCommitHorizontal, Plus, Sparkles, Target, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Command, CommandEmpty, CommandGroup, CommandItem, CommandList } from '@/components/ui/command'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import type { AgentQuickPromptSettings } from '@/features/settings/types'
import { searchInputCommands } from './input-command-search'

export const INPUT_SUGGESTION_GROUP_CLASS_NAME = 'p-0 [&_[cmdk-group-heading]]:px-2 [&_[cmdk-group-heading]]:pb-0.5 [&_[cmdk-group-heading]]:pt-1 [&_[cmdk-group-heading]]:text-[11px] [&_[cmdk-group-heading]]:font-medium [&_[cmdk-group-heading]]:text-[var(--nova-text-faint)]'
export const inputSuggestionItemClassName = (active: boolean) =>
  `group min-h-10 cursor-pointer gap-1.5 whitespace-nowrap rounded-lg border px-2 py-1 text-[var(--nova-text-muted)] sm:min-h-9 [&>svg:last-child]:hidden ${
    active ? 'border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)]' : 'border-transparent hover:border-[var(--nova-border-soft)] hover:bg-[var(--nova-hover)]'
  }`

/** Shared compact shell for inline composer suggestions such as commands and references. */
export function InputSuggestionMenu({ open, value, onValueChange, icon: Icon, title, description, shortcut, emptyText, children }: {
  open: boolean; value?: string; onValueChange?: (value: string) => void; icon: LucideIcon
  title: string; description: string; shortcut: string; emptyText: string; children: ReactNode
}) {
  return (
    <Popover open={open}>
      <PopoverTrigger asChild><span className="absolute bottom-full left-3 h-0 w-0" /></PopoverTrigger>
      <PopoverContent align="start" side="top" className="nova-command-menu mb-1.5 w-[min(30rem,calc(100vw-1.5rem))] overflow-hidden rounded-xl border border-[var(--nova-border)] p-0 text-[var(--nova-text)]" onOpenAutoFocus={(e) => e.preventDefault()}>
        <Command shouldFilter={false} value={value} onValueChange={onValueChange} className="bg-transparent">
          <div className="flex h-9 min-w-0 items-center gap-2 border-b border-[var(--nova-border-soft)] px-2.5">
            <span className="flex size-6 shrink-0 items-center justify-center rounded-md bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]"><Icon className="size-3.5" /></span>
            <span className="shrink-0 text-xs font-medium text-[var(--nova-text)]">{title}</span>
            <span className="min-w-0 flex-1 truncate text-[11px] text-[var(--nova-text-faint)]">{description}</span>
            <kbd className="shrink-0 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--nova-text-faint)]">{shortcut}</kbd>
          </div>
          <CommandList className="max-h-[min(20rem,45vh)] p-1">
            <CommandEmpty className="py-5 text-center text-xs text-[var(--nova-text-faint)]">{emptyText}</CommandEmpty>
            {children}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}

const COMMANDS = [
  { cmd: '/goal', descKey: 'chat.command.goal.desc', hintKey: 'chat.command.goal.hint', icon: Target },
  { cmd: '/plan', descKey: 'chat.command.plan.desc', hintKey: 'chat.command.plan.hint', icon: ClipboardList },
  { cmd: '/new', descKey: 'chat.command.new.desc', hintKey: 'chat.command.new.hint', icon: Plus },
  { cmd: '/snapshot', descKey: 'chat.command.snapshot.desc', hintKey: 'chat.command.snapshot.hint', icon: GitCommitHorizontal },
  { cmd: '/compact', descKey: 'chat.command.compact.desc', hintKey: 'chat.command.compact.hint', icon: Archive },
  { cmd: '/status', descKey: 'chat.command.status.desc', hintKey: 'chat.command.status.hint', icon: Sparkles },
  { cmd: '/help', descKey: 'chat.command.help.desc', hintKey: 'chat.command.help.hint', icon: BadgeHelp },
] as const

export interface SkillCommand { name: string; description: string }
export type CommandScope = 'all' | 'skills' | 'none'
export type BuiltinCommand = typeof COMMANDS[number]['cmd']
export type InputCommandOption = { cmd: string; description: string; hint?: string; icon: LucideIcon } & ({ source: 'builtin' | 'skill' } | { source: 'quick-prompt'; id: string; prompt: string })
export interface IndexedInputCommandOption { command: InputCommandOption; index: number }

/** Stable IDs allow duplicate display names and names matching system commands or Skills. */
export const inputCommandValue = (command: InputCommandOption) => (command.source === 'quick-prompt' ? `quick-prompt:${command.id}` : command.cmd)

/** Builds one ordered, indexed suggestion list; prompt names never become executable commands. */
export function useInputCommands({ scope, builtinCommands, skills, quickPrompts, goalEnabled, draftKey }: {
  scope: CommandScope; builtinCommands?: BuiltinCommand[]; skills: SkillCommand[]; quickPrompts: AgentQuickPromptSettings[]; goalEnabled: boolean; draftKey?: string
}) {
  const { t } = useTranslation()
  const [showCommands, setShowCommands] = useState(false)
  const [commandQuery, setCommandQuery] = useState<string | null>(null)
  const [activeCommandIndex, setActiveCommandIndex] = useState(0)
  useEffect(() => { setShowCommands(false); setCommandQuery(null); setActiveCommandIndex(0) }, [draftKey])

  const menu = useMemo(() => {
    const allowed = builtinCommands ? new Set<string>(builtinCommands) : null
    const builtins: InputCommandOption[] = scope === 'all'
      ? COMMANDS.filter(({ cmd }) => (cmd !== '/goal' || goalEnabled) && (!allowed || allowed.has(cmd)))
          .map(({ cmd, descKey, hintKey, icon }) => ({ cmd, description: t(descKey), hint: t(hintKey), icon, source: 'builtin' }))
      : []
    const seen = new Set(builtins.map((c) => c.cmd))
    const skillOptions: InputCommandOption[] = skills
      .map((s) => ({ cmd: `/${s.name}`, description: s.description || s.name, icon: Sparkles, source: 'skill' as const }))
      .filter(({ cmd }) => !seen.has(cmd) && (seen.add(cmd), true))
    const prompts: InputCommandOption[] = scope === 'all'
      ? quickPrompts.filter((p) => p.enabled).map((p) => ({ cmd: p.name, id: p.id, prompt: p.prompt, description: '', hint: t('chat.quick.behavior.fill'), icon: Sparkles, source: 'quick-prompt' }))
      : []
    const filteredCommands = scope === 'none' ? [] : [builtins, prompts, skillOptions].flatMap((g) => searchInputCommands(g, commandQuery, (c) => c.cmd))
    const indexed = filteredCommands.map((command, index) => ({ command, index }))
    return {
      filteredCommands,
      filteredBuiltinCommands: indexed.filter(({ command }) => command.source === 'builtin'),
      filteredQuickPromptCommands: indexed.filter(({ command }) => command.source === 'quick-prompt'),
      filteredSkillCommands: indexed.filter(({ command }) => command.source === 'skill'),
    }
  }, [builtinCommands, goalEnabled, commandQuery, quickPrompts, scope, skills, t])

  useEffect(() => { if (activeCommandIndex >= menu.filteredCommands.length) setActiveCommandIndex(0) }, [activeCommandIndex, menu.filteredCommands.length])
  return { ...menu, showCommands, setShowCommands, setCommandQuery, activeCommandIndex, setActiveCommandIndex }
}

/** Compact command palette shared by every Agent composer that supports slash commands. */
export function InputCommandMenu({ open, skillsOnly, builtinCommands, skillCommands, quickPromptCommands = [], activeIndex, onActiveIndexChange, onSelect }: {
  open: boolean; skillsOnly: boolean; builtinCommands: IndexedInputCommandOption[]; skillCommands: IndexedInputCommandOption[]
  quickPromptCommands?: IndexedInputCommandOption[]; activeIndex: number; onActiveIndexChange: (index: number) => void; onSelect: (command: InputCommandOption) => void
}) {
  const { t } = useTranslation()
  const itemRefs = useRef<Array<HTMLDivElement | null>>([])
  const commands = [...builtinCommands, ...quickPromptCommands, ...skillCommands]
  const activeCommand = commands.find(({ index }) => index === activeIndex)?.command ?? commands[0]?.command
  useEffect(() => { if (open) itemRefs.current[activeIndex]?.scrollIntoView({ block: 'nearest' }) }, [activeIndex, commands.length, open])

  const renderItem = ({ command, index }: IndexedInputCommandOption) => {
    const { cmd, description, hint, icon: Icon, source } = command
    const active = index === activeIndex
    const aria = [cmd, description, hint].filter(Boolean).join(' · ')
    return (
      <CommandItem
        key={inputCommandValue(command)} ref={(el) => { itemRefs.current[index] = el }} value={inputCommandValue(command)}
        data-command-source={source} onMouseEnter={() => onActiveIndexChange(index)} onSelect={() => onSelect(command)}
        aria-label={aria} title={aria} className={inputSuggestionItemClassName(active)}
      >
        <span className={`flex size-6 shrink-0 items-center justify-center rounded-md ${active ? 'bg-[var(--nova-surface-2)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)]'}`}><Icon className="size-3.5" /></span>
        <span className={`${source === 'quick-prompt' ? 'min-w-0 flex-1' : 'max-w-[42%] shrink-0 font-mono'} truncate text-xs font-medium text-[var(--nova-text)]`}>{cmd}</span>
        {description && <span className="min-w-0 flex-1 truncate text-xs text-[var(--nova-text-muted)]">{description}</span>}
        {hint && <span className="ml-1 shrink-0 text-[11px] text-[var(--nova-text-faint)]">{hint}</span>}
      </CommandItem>
    )
  }

  return (
    <InputSuggestionMenu
      open={open && commands.length > 0} value={activeCommand ? inputCommandValue(activeCommand) : undefined}
      onValueChange={(value) => { const next = commands.find(({ command }) => inputCommandValue(command) === value); if (next) onActiveIndexChange(next.index) }}
      icon={CommandIcon} title={skillsOnly ? t('chat.commands.skillsGroup') : t('chat.commands.title')}
      description={skillsOnly ? t('chat.commands.skillsDescription') : quickPromptCommands.length ? t('chat.commands.descriptionWithPrompts') : t('chat.commands.description')}
      shortcut="/" emptyText={t('chat.commands.empty')}
    >
      {builtinCommands.length > 0 && <CommandGroup heading={t('chat.commands.group')} className={INPUT_SUGGESTION_GROUP_CLASS_NAME}>{builtinCommands.map(renderItem)}</CommandGroup>}
      {quickPromptCommands.length > 0 && <CommandGroup heading={t('chat.commands.quickPromptsGroup')} className={INPUT_SUGGESTION_GROUP_CLASS_NAME}>{quickPromptCommands.map(renderItem)}</CommandGroup>}
      {skillCommands.length > 0 && <CommandGroup heading={skillsOnly ? undefined : t('chat.commands.skillsGroup')} className={`${INPUT_SUGGESTION_GROUP_CLASS_NAME} ${builtinCommands.length > 0 ? '[&_[cmdk-group-heading]]:pt-1.5' : ''}`}>{skillCommands.map(renderItem)}</CommandGroup>}
    </InputSuggestionMenu>
  )
}
