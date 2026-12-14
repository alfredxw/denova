import type { SpeechContentSettings } from '@/features/speech/text'
import type { ChatAttachment, TokenUsageCall } from '@/lib/api-client/types'

export type InteractiveSubmode = 'story' | 'timeline'
export type StoryPlanningMode = 'enabled' | 'disabled'
export type StoryTitleSource = 'pending' | 'generated' | 'user'
export type StoryStateSchemaMode = 'adapt_template' | 'fixed_template' | 'generate'
export type StoryProtagonistMode = 'default' | 'custom' | 'lore'

export interface StorySpeechSettings extends SpeechContentSettings { auto_read: boolean }
export interface StoryStateSchemaPolicy { mode: StoryStateSchemaMode }
export interface StoryImageSettings { mode: 'manual' | 'interval'; interval_turns: number; preset_id?: string }
export interface StoryOpeningConfig { mode: 'ai' | 'preset' | 'custom'; preset_id?: string; preset_text?: string; custom_text?: string }
export interface StoryProtagonist { mode: StoryProtagonistMode; name?: string; profile?: string; source_lore_item_id?: string; source_lore_updated_at?: string }
export interface StoryCheckSettings {
  difficulty_shift: number
  roll_modifier: number
  rule_state_consumption_mode?: 'hybrid_auto' | 'suggestions_only'
  rule_visibility_mode?: 'audit_only' | 'public_roll'
}

export interface StoryDirectorModuleRefs {
  narrative_style_id?: string
  narrative_style_disabled?: boolean
  event_package_ids?: string[]
  event_packages_disabled?: boolean
  rule_system_id?: string
  rule_system_disabled?: boolean
  actor_state_id?: string
  actor_state_disabled?: boolean
  image_preset_id?: string
  image_preset_disabled?: boolean
}

export interface StorySummary {
  id: string
  title: string
  title_source?: StoryTitleSource
  origin: string
  protagonist: StoryProtagonist
  story_teller_id: string
  narrative_style_overrides?: StoryNarrativeStyleOverrides
  planning_template_id: string
  planning_mode?: StoryPlanningMode
  module_refs?: StoryDirectorModuleRefs
  reply_target_chars: number
  choice_count: number
  speech_settings?: StorySpeechSettings
  presentation_settings?: StoryPresentationSettings
  image_settings?: StoryImageSettings
  check_settings?: Partial<StoryCheckSettings>
  opening: StoryOpeningConfig
  state_schema_policy?: StoryStateSchemaPolicy
  created_at: string
  updated_at: string
  branches: number
  events: number
  turn_count: number
}

export type InteractiveStoryUpdateInput = Partial<Pick<
  StorySummary,
  | 'title' | 'origin' | 'protagonist' | 'story_teller_id' | 'narrative_style_overrides'
  | 'planning_template_id' | 'planning_mode' | 'module_refs' | 'reply_target_chars'
  | 'choice_count' | 'speech_settings' | 'presentation_settings' | 'image_settings'
  | 'opening' | 'state_schema_policy'
>> & { check_settings?: StoryCheckSettings }

export interface StoryIndex { current_story_id: string; stories: StorySummary[] }

export interface PresetResourceBase {
  version: number
  id: string
  name: string
  description: string
  path?: string
  custom: boolean
  builtin_overridden?: boolean
  invalid?: boolean
  error?: string
  created_at?: string
  updated_at?: string
  revision?: string
}

export interface Teller extends PresetResourceBase {
  style_refs?: string[] | null
  style_rules?: StyleRule[] | null
  context_policy: { creator: string; lore: string; runtime_state: string }
  slots: TellerPromptSlot[]
}
export interface ImagePreset extends PresetResourceBase { prompt?: string; slots?: ImagePresetSlot[] }
export interface GamePlanningSection { id: string; title: string; description: string }
export interface GamePlanningTemplate extends PresetResourceBase { sections: GamePlanningSection[] }
export interface EventPackageModule extends PresetResourceBase { events?: TellerEventCard[] }
export interface RuleSystemModule extends PresetResourceBase { actor_state_id?: string; trpg_system: StoryDirectorTRPGSystem }
export interface ActorStateModule extends PresetResourceBase { actor_state: StoryDirectorActorStateSystem }
export interface StoryDirectorTRPGSystem { rule_templates?: RuleCheck[] }
export interface StoryDirectorActorStateSystem {
  templates?: ActorStateTemplate[]
  initial_actors?: ActorStateInitialActor[]
  trait_pools?: ActorTraitPool[]
}

export interface ActorStateTemplate {
  id: string
  name: string
  description?: string
  fields?: ActorStateField[]
  trait_rules?: ActorTraitRule[]
  display_groups?: string[]
}
export interface ActorTraitRule { pool_id: string; draw_count: number }
export interface ActorTraitPool { id: string; name: string; description?: string; traits?: ActorTraitDefinition[] }
export interface ActorTraitDefinition { id: string; name: string; summary?: string; weight?: number }
export interface ActorTraitInstance {
  pool_id: string; pool_name?: string; trait_id: string; name: string; summary?: string
  source_kind?: string; source_id?: string; source_turn_id?: string
}
export interface ActorTraitSelection { pool_id: string; trait_ids?: string[] }
export interface InitialActorTraitRoll { actor_id: string; selections?: ActorTraitSelection[]; seed?: number }

export interface ActorStateField {
  id?: string
  path?: string
  name: string
  type: 'number' | 'string' | 'bool' | 'enum' | 'object' | 'list' | string
  default?: unknown
  min?: number
  max?: number
  max_field?: string
  options?: string[]
  description?: string
  update_instruction?: string
  order?: number
  group?: string
  display?: 'stat' | 'inline' | 'block' | 'list'
}
export interface ActorStateInitialActor { id: string; name: string; template_id: string; role?: string; description?: string; state?: Record<string, unknown> }
export interface ImagePresetSlot { id: string; name: string; target: 'agent_system' | 'tool_request'; enabled: boolean; content: string }
export interface StyleRule { scene: string; style_refs?: string[]; style_contents?: string[] }
export interface StyleReference { name: string; description: string; path: string; display_path: string; size?: number; updated_at?: string; missing?: boolean; error?: string }
export interface StyleReferenceFileDocument { reference: StyleReference; content: string; revision: string }
export interface TellerEventCard { id?: string; type_name?: string; description_markdown?: string; enabled: boolean; category?: string; tags?: string[]; intensity?: string }
export interface TellerPromptSlot { id: string; name: string; target: 'system' | 'turn_context'; enabled: boolean; content: string }

export interface TurnEvent {
  id: string
  parent_id: string | null
  branch_id: string
  ts: string
  user: string
  attachments?: ChatAttachment[]
  user_context_only?: boolean
  narrative: string
  thinking?: string
  execution_cursor?: string
  run_id?: string
  agent_kind?: string
  display_events?: TurnDisplayEvent[]
  state_delta?: { schema_version?: number; ops?: StateOp[]; actor_ops?: ActorStateOp[] }
  hot_state?: { choices: string[] }
  rule_resolution?: unknown
  turn_result?: TurnResult
  terminal_outcome?: TerminalOutcome
  state_status?: 'pending' | 'ready' | 'failed'
  state_error?: string
  versions?: Array<{ turn_id: string; ts: string; current?: boolean }>
  version_idx?: number
}

export interface UpdateTurnNarrativeResult { turn: TurnEvent }
export interface UpdateBranchPlanResult { branch_plan: BranchPlan; context_revision: number }
export interface PresentationMaterial { item_id: string; asset_id: string; path: string; name: string; focus?: { x: number; y: number } }
export interface StoryPresentationSettings {
  background: boolean; default_background?: PresentationMaterial; characters: boolean; ambient?: boolean; default_ambient?: PresentationMaterial
}
export type TurnPresentationPatch = { background?: PresentationMaterial | null; ambient?: PresentationMaterial | null }
export interface TurnPresentation { background?: PresentationMaterial; characters?: PresentationMaterial[]; ambient?: PresentationMaterial }
export interface TurnResult {
  presentation?: TurnPresentation
  state_updates: Array<{ op: 'replace' | 'delta' | 'create' | string; path: string; value: unknown }>
  choices: string[]
}

export interface TurnDisplayEvent {
  phase?: string
  runtime_managed?: boolean
  agent_cycle?: number
  id?: string
  role: 'assistant' | 'thinking' | 'tool_call' | 'tool_result' | 'narrative' | 'context_compaction' | 'todo_updated'
  content?: string
  name?: string
  args?: string
  status?: 'running' | 'success' | 'error' | 'discarded'
  result?: string
  tool_presentation?: import('@/lib/api').ToolPresentation
  created_at?: string
  run_id?: string
  agent_kind?: string
  agent_name?: string
  root_agent_name?: string
  run_path?: string[]
  subagent?: boolean
  subagent_session_id?: string
  subagent_type?: string
  parent_call_id?: string
}

export interface TokenUsageEvent {
  id?: string; type?: 'token_usage'; story_id?: string; branch_id?: string; created_at?: string; run_id?: string; agent_kind?: string
  prompt_tokens?: number; cached_prompt_tokens?: number; cache_write_prompt_tokens?: number; uncached_prompt_tokens?: number
  cache_hit_rate?: number; completion_tokens?: number; reasoning_tokens?: number; total_tokens?: number
  model_calls?: number; generated_bytes?: number; usage_calls?: TokenUsageCall[]
}

export interface ActorStateOp { op: string; actor_id: string; field_id: string; value?: unknown; reason?: string; source_turn_id?: string; source_kind?: string; source_id?: string }
export interface StateOp { op: string; path: string; value?: unknown; reason?: string; source_turn_id?: string; source_kind?: string; source_id?: string }
export interface BranchPlan { markdown: string; updated_turn_id?: string; updated_at?: string; revision?: string }

export interface RuleCheck {
  id?: string; label?: string; dice?: '1d20' | string; modifier?: number
  failure_policy?: 'fail_forward' | 'success_at_cost' | 'blocked' | 'hard_failure' | string
  difficulty_guidance?: string; state_effect_guidance?: string; trigger?: string
  must_check_examples?: string[]; skip_check_examples?: string[]; success_hint?: string; failure_hint?: string
  state_bindings?: RuleStateBinding[]
}
export interface RuleStateBinding {
  id?: string; label?: string; trigger?: string; actor_template_id?: string; target_template_id?: string
  modifiers?: RuleStateBindingModifier[]; narrative_state_refs?: RuleNarrativeStateRef[]; outcome_state_changes?: RuleOutcomeStateChangeBinding[]
}
export interface RuleStateBindingModifier {
  source?: 'actor' | 'target' | string; field_id?: string; value_path?: string[]; effect?: 'advantage' | 'resistance' | string
  scale?: number; offset?: number; min?: number; max?: number; rounding?: 'none' | 'floor' | 'ceil' | 'nearest' | string; required?: boolean
}
export interface RuleNarrativeStateRef {
  source?: 'actor' | 'target' | 'scene' | string; field_id?: string
  usage?: 'check_decision' | 'difficulty' | 'outcome_design' | 'prose' | string; guidance?: string
}
export interface RuleOutcomeStateChangeBinding { outcome?: 'critical_success' | 'success' | 'failure' | 'critical_failure' | string; state_changes?: RuleComputedStateChange[] }
export interface RuleComputedStateChange { source?: 'actor' | 'target' | string; field_id?: string; change_formula?: RuleStateChangeFormula; reason?: string }
export interface RuleStateChangeFormula { base?: number; terms?: RuleStateFormulaTerm[]; min?: number; max?: number; rounding?: 'none' | 'floor' | 'ceil' | 'nearest' | string }
export interface RuleStateFormulaTerm { source?: 'actor' | 'target' | string; field_id?: string; value_path?: string[]; scale?: number; offset?: number }

export interface TerminalOutcome {
  terminal: boolean; type?: string; reason?: string; final_narrative_summary?: string
  caused_by_turn_id?: string; rule_resolution_id?: string; restart_suggestions?: string[]
}

export interface Snapshot {
  pending_display_events?: TurnDisplayEvent[]
  story_id: string
  branch_id: string
  context_revision?: number
  turns: TurnEvent[]
  pending_player_inputs?: unknown[]
  pending_model_context_batches?: unknown[]
  current_turn?: TurnEvent
  token_usage_events?: TokenUsageEvent[]
  context_compaction?: ContextCompactionProjection | null
  branch_plan?: BranchPlan
  state: Record<string, unknown>
  actor_state_schema?: ActorStateSchemaSnapshot
  state_schema_initialization?: unknown
  graph?: StoryGraph
  turn_count?: number
  turn_start?: number
  history_before_cursor?: string
  has_earlier_turns?: boolean
}

export type InteractiveSnapshotResponse = Snapshot & { graph: StoryGraph; turn_count: number; turn_start: number; has_earlier_turns: boolean }
export interface StoryHistoryPage { story_id: string; branch_id: string; turns: TurnEvent[]; before_cursor?: string; has_more: boolean }
export interface ActorStateSchemaSnapshot {
  version: number; revision: number; system: StoryDirectorActorStateSystem; trpg_system?: StoryDirectorTRPGSystem
  adaptation?: unknown; legacy_field_paths?: Record<string, Record<string, string>>; legacy_actor_templates?: Record<string, string>
}
export interface ContextCompactionProjection {
  id: string; branch_id: string; revision: number; summary: string
  tokens_before: number; tokens_after: number; source_message_count: number
}
export interface BranchSummary { id: string; head: string; from?: string; from_event?: string; title?: string; created_at: string; current: boolean }
export interface PlotNode { id: string; parent_id?: string; branch_id: string; title: string; summary: string; ts: string; current: boolean; head: boolean; terminal?: boolean; terminal_type?: string }
export interface StoryGraph { nodes: PlotNode[]; branches: BranchSummary[] }

export interface InteractiveTurnPersistedEvent {
  replayed?: boolean; story_id: string; branch_id: string; turn_count: number; turn: TurnEvent
  branch_plan?: BranchPlan; state: Record<string, unknown>; graph: StoryGraph; branches: BranchSummary[]
  context_compaction: ContextCompactionProjection | null
}

/** Story-owned rule edits bound to the selected shared style. Empty slots restore defaults. */
export interface StoryNarrativeStyleOverrides { style_id: string; slots: Record<string, { enabled?: boolean; content?: string }> }
