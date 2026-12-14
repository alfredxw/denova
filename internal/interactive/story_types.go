package interactive

import (
	"encoding/json"

	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/session"
	interactivestate "denova/internal/interactive/state"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	TokenUsageEventType       = "token_usage"
	DisplayEventRoleNarrative = "narrative"
)

type CreateStoryRequest struct {
	Preview                   bool                              `json:"-"`
	Title                     string                            `json:"title"`
	CustomAgentID             *string                           `json:"custom_agent_id,omitempty"`
	ProfileID                 string                            `json:"profile_id,omitempty"`
	ThinkingLevel             string                            `json:"thinking_level,omitempty"`
	Origin                    string                            `json:"origin"`
	Protagonist               StoryProtagonist                  `json:"protagonist,omitempty"`
	StoryTellerID             string                            `json:"story_teller_id"`
	PlanningTemplateID        string                            `json:"planning_template_id,omitempty"`
	PlanningMode              string                            `json:"planning_mode,omitempty"`
	ModuleRefs                *StoryDirectorModuleRefs          `json:"module_refs,omitempty"`
	ReplyTargetChars          int                               `json:"reply_target_chars"`
	ChoiceCount               int                               `json:"choice_count"`
	Opening                   StoryOpeningConfig                `json:"opening,omitempty"`
	ImageSettings             StoryImageSettings                `json:"image_settings,omitempty"`
	CheckSettings             StoryCheckSettings                `json:"check_settings,omitempty"`
	SpeechSettings            StorySpeechSettings               `json:"speech_settings,omitempty"`
	PresentationSettings      *StoryPresentationSettings        `json:"presentation_settings,omitempty"`
	InitialTraitRolls         []InitialActorTraitRoll           `json:"initial_trait_rolls,omitempty"`
	StateSchemaPolicy         *StoryStateSchemaPolicy           `json:"state_schema_policy,omitempty"`
	ActorState                *StoryDirectorActorStateSystem    `json:"-"`
	TRPGSystem                *StoryDirectorTRPGSystem          `json:"-"`
	ActorStateAdaptation      *ActorStateSchemaAdaptationRecord `json:"-"`
	InitialStateOps           []interactivestate.Op             `json:"-"`
	StateSchemaInitialization *StateSchemaInitializationStatus  `json:"-"`
	RuntimeConfig             *conversationconfig.Config        `json:"-"`
}

type AppendTurnRequest struct {
	BranchID             string                `json:"branch_id"`
	User                 string                `json:"user"`
	Narrative            string                `json:"narrative"`
	Thinking             string                `json:"thinking,omitempty"`
	DisplayEvents        []DisplayEvent        `json:"display_events,omitempty"`
	ModelContextMessages []ModelContextMessage `json:"model_context_messages,omitempty"`
}

type AppendTurnWithStateRequest struct {
	Checkpoint           agentcanonical.CanonicalCheckpoint `json:"-"`
	BranchID             string                             `json:"branch_id"`
	ExpectedParentID     *string                            `json:"expected_parent_id,omitempty"`
	ReplaceTurnID        string                             `json:"replace_turn_id,omitempty"`
	User                 string                             `json:"user"`
	Narrative            string                             `json:"narrative"`
	Thinking             string                             `json:"thinking,omitempty"`
	RunID                string                             `json:"run_id,omitempty"`
	AgentKind            string                             `json:"agent_kind,omitempty"`
	AgentCommandID       string                             `json:"agent_command_id,omitempty"`
	AgentOperationID     string                             `json:"agent_operation_id,omitempty"`
	AgentCycle           int                                `json:"agent_cycle,omitempty"`
	FinalAssistant       *ModelContextMessage               `json:"-"`
	DisplayEvents        []DisplayEvent                     `json:"display_events,omitempty"`
	ModelContextMessages []ModelContextMessage              `json:"model_context_messages,omitempty"`
	Ops                  []interactivestate.Op              `json:"ops,omitempty"`
	ActorOps             []ActorStateOp                     `json:"actor_ops,omitempty"`
	RuleResolution       *RuleResolution                    `json:"rule_resolution,omitempty"`
	TurnResult           *TurnResult                        `json:"turn_result,omitempty"`
	TerminalOutcome      *TerminalOutcome                   `json:"terminal_outcome,omitempty"`
	StateSchemaProposal  *ActorStateSchemaProposal          `json:"-"`
}

type RuleResolutionRerollRequest struct {
	BranchID string `json:"branch_id,omitempty"`
	TurnID   string `json:"turn_id,omitempty"`
}

type RewindTurnRequest struct {
	BranchID string `json:"branch_id"`
	TurnID   string `json:"turn_id"`
}

type SwitchTurnVersionRequest struct {
	BranchID      string `json:"branch_id"`
	TurnID        string `json:"turn_id"`
	VersionTurnID string `json:"version_turn_id"`
}

type UpdateTurnNarrativeRequest struct {
	BranchID          string  `json:"branch_id"`
	TurnID            string  `json:"-"`
	Narrative         string  `json:"narrative"`
	ExpectedNarrative *string `json:"expected_narrative,omitempty"`
}

type UpdateTurnNarrativeResult struct {
	Turn TurnEvent `json:"turn"`
}

type InteractiveImageGenerateRequest struct {
	CommandID string `json:"command_id"`
	BranchID  string `json:"branch_id,omitempty"`
	TurnID    string `json:"turn_id"`
	Source    string `json:"source,omitempty"`
	Force     bool   `json:"force,omitempty"`
}

type AppendStateDeltaRequest struct {
	ParentID string                `json:"parent_id"`
	BranchID string                `json:"branch_id"`
	Ops      []interactivestate.Op `json:"ops"`
	ActorOps []ActorStateOp        `json:"actor_ops,omitempty"`
}

type UpdateStoryRequest struct {
	Title                     string                           `json:"title"`
	Origin                    *string                          `json:"origin,omitempty"`
	Protagonist               *StoryProtagonist                `json:"protagonist,omitempty"`
	StoryTellerID             string                           `json:"story_teller_id"`
	NarrativeStyleOverrides   *StoryNarrativeStyleOverrides    `json:"narrative_style_overrides,omitempty"`
	PlanningTemplateID        string                           `json:"planning_template_id,omitempty"`
	PlanningMode              *string                          `json:"planning_mode,omitempty"`
	ModuleRefs                *StoryDirectorModuleRefs         `json:"module_refs,omitempty"`
	ReplyTargetChars          *int                             `json:"reply_target_chars,omitempty"`
	ChoiceCount               *int                             `json:"choice_count,omitempty"`
	Opening                   *StoryOpeningConfig              `json:"opening,omitempty"`
	ImageSettings             *StoryImageSettings              `json:"image_settings,omitempty"`
	CheckSettings             *StoryCheckSettings              `json:"check_settings,omitempty"`
	SpeechSettings            *StorySpeechSettings             `json:"speech_settings,omitempty"`
	PresentationSettings      *StoryPresentationSettings       `json:"presentation_settings,omitempty"`
	StateSchemaPolicy         *StoryStateSchemaPolicy          `json:"state_schema_policy,omitempty"`
	ActorState                *StoryDirectorActorStateSystem   `json:"-"`
	TRPGSystem                *StoryDirectorTRPGSystem         `json:"-"`
	StateSchemaInitialization *StateSchemaInitializationStatus `json:"-"`
}

type CreateBranchRequest struct {
	ParentEventID string                     `json:"parent_event_id"`
	Title         string                     `json:"title"`
	CustomAgentID *string                    `json:"custom_agent_id,omitempty"`
	RuntimeConfig *conversationconfig.Config `json:"-"`
}

type Index struct {
	Version        int            `json:"version"`
	CurrentStoryID string         `json:"current_story_id"`
	Stories        []StorySummary `json:"stories"`
}

type StorySummary struct {
	Preview                 bool                          `json:"preview,omitempty"`
	ID                      string                        `json:"id"`
	Title                   string                        `json:"title"`
	TitleSource             string                        `json:"title_source"`
	Origin                  string                        `json:"origin"`
	Protagonist             StoryProtagonist              `json:"protagonist"`
	StoryTellerID           string                        `json:"story_teller_id"`
	NarrativeStyleOverrides *StoryNarrativeStyleOverrides `json:"narrative_style_overrides,omitempty"`
	PlanningTemplateID      string                        `json:"planning_template_id"`
	LegacyStoryDirectorID   string                        `json:"story_director_id,omitempty"`
	PlanningMode            string                        `json:"planning_mode"`
	ModuleRefs              *StoryDirectorModuleRefs      `json:"module_refs,omitempty"`
	ReplyTargetChars        int                           `json:"reply_target_chars"`
	ChoiceCount             int                           `json:"choice_count"`
	Opening                 StoryOpeningConfig            `json:"opening"`
	ImageSettings           StoryImageSettings            `json:"image_settings"`
	CheckSettings           StoryCheckSettings            `json:"check_settings"`
	SpeechSettings          StorySpeechSettings           `json:"speech_settings,omitempty"`
	PresentationSettings    *StoryPresentationSettings    `json:"presentation_settings,omitempty"`
	StateSchemaPolicy       *StoryStateSchemaPolicy       `json:"state_schema_policy,omitempty"`
	CreatedAt               string                        `json:"created_at"`
	UpdatedAt               string                        `json:"updated_at"`
	Branches                int                           `json:"branches"`
	Events                  int                           `json:"events"`
	TurnCount               int                           `json:"turn_count"`
}

type StoryOpeningConfig struct {
	Mode       string `json:"mode"`
	PresetID   string `json:"preset_id,omitempty"`
	PresetText string `json:"preset_text,omitempty"`
	CustomText string `json:"custom_text,omitempty"`
}

type StoryProtagonist struct {
	Mode                string `json:"mode"`
	Name                string `json:"name,omitempty"`
	Profile             string `json:"profile,omitempty"`
	SourceLoreItemID    string `json:"source_lore_item_id,omitempty"`
	SourceLoreUpdatedAt string `json:"source_lore_updated_at,omitempty"`
}

type StoryImageSettings struct {
	Mode          string `json:"mode"`
	IntervalTurns int    `json:"interval_turns,omitempty"`
	PresetID      string `json:"preset_id,omitempty"`
}

type BranchMeta struct {
	Head                  string                     `json:"head"`
	CreatedAt             string                     `json:"created_at"`
	From                  string                     `json:"from,omitempty"`
	FromEvent             string                     `json:"from_event,omitempty"`
	Title                 string                     `json:"title,omitempty"`
	RuntimeConfig         *conversationconfig.Config `json:"runtime_config,omitempty"`
	RuntimeConfigRevision uint64                     `json:"runtime_config_revision,omitempty"`
}

type BranchSummary struct {
	ID        string `json:"id"`
	Head      string `json:"head"`
	From      string `json:"from,omitempty"`
	FromEvent string `json:"from_event,omitempty"`
	Title     string `json:"title,omitempty"`
	CreatedAt string `json:"created_at"`
	Current   bool   `json:"current"`
}

type StoryMeta struct {
	Preview                   bool                             `json:"preview,omitempty"`
	V                         int                              `json:"v"`
	Type                      string                           `json:"type"`
	StoryID                   string                           `json:"story_id"`
	Title                     string                           `json:"title"`
	TitleSource               string                           `json:"title_source"`
	Origin                    string                           `json:"origin"`
	Protagonist               StoryProtagonist                 `json:"protagonist"`
	StoryTellerID             string                           `json:"story_teller_id"`
	NarrativeStyleOverrides   *StoryNarrativeStyleOverrides    `json:"narrative_style_overrides,omitempty"`
	PlanningTemplateID        string                           `json:"planning_template_id,omitempty"`
	StoryDirectorID           string                           `json:"story_director_id,omitempty"`
	PlanningMode              string                           `json:"planning_mode"`
	ModuleRefs                *StoryDirectorModuleRefs         `json:"module_refs,omitempty"`
	ReplyTargetChars          int                              `json:"reply_target_chars"`
	ChoiceCount               int                              `json:"choice_count"`
	Opening                   StoryOpeningConfig               `json:"opening"`
	ImageSettings             StoryImageSettings               `json:"image_settings"`
	CheckSettings             StoryCheckSettings               `json:"check_settings,omitempty"`
	SpeechSettings            StorySpeechSettings              `json:"speech_settings,omitempty"`
	PresentationSettings      *StoryPresentationSettings       `json:"presentation_settings,omitempty"`
	StateSchemaPolicy         *StoryStateSchemaPolicy          `json:"state_schema_policy,omitempty"`
	InitialTraitRolls         []InitialActorTraitRoll          `json:"initial_trait_rolls,omitempty"`
	ActorStateSchema          *ActorStateSchemaSnapshot        `json:"actor_state_schema,omitempty"`
	StateSchemaInitialization *StateSchemaInitializationStatus `json:"state_schema_initialization,omitempty"`
	CurrentBranch             string                           `json:"current_branch"`
	Branches                  map[string]BranchMeta            `json:"branches"`
	CreatedAt                 string                           `json:"created_at"`
	UpdatedAt                 string                           `json:"updated_at"`
}

type TurnEvent struct {
	V                           int                          `json:"v"`
	Type                        string                       `json:"type"`
	ID                          string                       `json:"id"`
	ParentID                    any                          `json:"parent_id"`
	BranchID                    string                       `json:"branch_id"`
	Ts                          string                       `json:"ts"`
	User                        string                       `json:"user"`
	Attachments                 []agentschema.Attachment     `json:"attachments,omitempty"`
	UserContextOnly             bool                         `json:"user_context_only,omitempty"`
	Narrative                   string                       `json:"narrative"`
	NarrativeRevision           string                       `json:"narrative_revision,omitempty"`
	Thinking                    string                       `json:"thinking,omitempty"`
	ExecutionCursor             string                       `json:"execution_cursor,omitempty"`
	RunID                       string                       `json:"run_id,omitempty"`
	AgentKind                   string                       `json:"agent_kind,omitempty"`
	AgentCommandID              string                       `json:"agent_command_id,omitempty"`
	AgentOperationID            string                       `json:"agent_operation_id,omitempty"`
	AgentCycle                  int                          `json:"agent_cycle,omitempty"`
	AgentCommitHash             string                       `json:"agent_commit_hash,omitempty"`
	PlayerInputID               string                       `json:"player_input_id,omitempty"`
	PlayerInputHash             string                       `json:"player_input_hash,omitempty"`
	ConsumedPlayerInputIDs      []string                     `json:"consumed_player_input_ids,omitempty"`
	ResolvedPlayerInputContexts []ResolvedPlayerInputContext `json:"resolved_player_input_contexts,omitempty"`
	DisplayEvents               []DisplayEvent               `json:"display_events,omitempty"`
	ModelContextMessages        []ModelContextMessage        `json:"model_context_messages,omitempty"`
	StateDelta                  *StateDelta                  `json:"state_delta,omitempty"`
	HotState                    *HotState                    `json:"hot_state,omitempty"`
	RuleResolution              *RuleResolution              `json:"rule_resolution,omitempty"`
	TurnResult                  *TurnResult                  `json:"turn_result,omitempty"`
	TerminalOutcome             *TerminalOutcome             `json:"terminal_outcome,omitempty"`
	StateStatus                 string                       `json:"state_status,omitempty"`
	StateError                  string                       `json:"state_error,omitempty"`
	Alts                        []TurnAlt                    `json:"alts,omitempty"`
	AltIdx                      int                          `json:"alt_idx,omitempty"`
	Versions                    []TurnVersion                `json:"versions,omitempty"`
	VersionIdx                  int                          `json:"version_idx,omitempty"`
	Flags                       map[string]bool              `json:"flags,omitempty"`
}

// DisplayEvent represents UI-only turn trace items (thinking, tool calls, narrative anchor).
type DisplayEvent struct {
	Phase             string                      `json:"phase,omitempty"`
	RuntimeManaged    bool                        `json:"runtime_managed,omitempty"`
	AgentCycle        int                         `json:"agent_cycle,omitempty"`
	ID                string                      `json:"id,omitempty"`
	Role              string                      `json:"role"`
	Content           string                      `json:"content,omitempty"`
	Name              string                      `json:"name,omitempty"`
	Args              string                      `json:"args,omitempty"`
	Status            string                      `json:"status,omitempty"`
	Result            string                      `json:"result,omitempty"`
	ToolPresentation  *agenttool.ToolPresentation `json:"tool_presentation,omitempty"`
	CreatedAt         string                      `json:"created_at,omitempty"`
	AgentKind         string                      `json:"agent_kind,omitempty"`
	AgentName         string                      `json:"agent_name,omitempty"`
	RootAgentName     string                      `json:"root_agent_name,omitempty"`
	RunPath           []string                    `json:"run_path,omitempty"`
	SubAgent          bool                        `json:"subagent,omitempty"`
	RunID             string                      `json:"run_id,omitempty"`
	SubAgentSessionID string                      `json:"subagent_session_id,omitempty"`
	SubAgentType      string                      `json:"subagent_type,omitempty"`
}

// ModelContextMessage stores model-visible turn evidence hidden from the chat UI.
type ModelContextMessage struct {
	Role                     string                                 `json:"role"`
	Content                  string                                 `json:"content,omitempty"`
	Attachments              []agentschema.Attachment               `json:"attachments,omitempty"`
	MultiContent             []json.RawMessage                      `json:"multi_content,omitempty"`
	UserInputMultiContent    []json.RawMessage                      `json:"user_input_multi_content,omitempty"`
	AssistantGenMultiContent []json.RawMessage                      `json:"assistant_output_multi_content,omitempty"`
	Name                     string                                 `json:"name,omitempty"`
	ToolCalls                []ModelContextToolCall                 `json:"tool_calls,omitempty"`
	ToolCallID               string                                 `json:"tool_call_id,omitempty"`
	ToolName                 string                                 `json:"tool_name,omitempty"`
	ToolResult               *agentschema.ToolResultSummary         `json:"tool_result,omitempty"`
	ResponseMeta             *agentschema.ResponseMeta              `json:"response_meta,omitempty"`
	AgentMeta                *agentschema.AgentMessageMeta          `json:"agent_meta,omitempty"`
	TaskCompletion           *agentschema.TaskCompletionMessageMeta `json:"task_completion,omitempty"`
	ReasoningContent         string                                 `json:"reasoning_content,omitempty"`
	Extra                    map[string]any                         `json:"extra,omitempty"`
	ProviderContinuation     map[string]any                         `json:"-"`
}

type (
	ModelContextToolCall     = agentschema.ToolCall
	ModelContextFunctionCall = agentschema.FunctionCall
	TokenUsageCall           = session.TokenUsageCall
)

type TokenUsageEvent struct {
	V                      int              `json:"v"`
	Type                   string           `json:"type"`
	ID                     string           `json:"id"`
	StoryID                string           `json:"story_id,omitempty"`
	BranchID               string           `json:"branch_id"`
	CreatedAt              string           `json:"created_at"`
	RunID                  string           `json:"run_id,omitempty"`
	AgentKind              string           `json:"agent_kind,omitempty"`
	PromptTokens           int              `json:"prompt_tokens,omitempty"`
	CachedPromptTokens     int              `json:"cached_prompt_tokens,omitempty"`
	CacheWritePromptTokens int              `json:"cache_write_prompt_tokens,omitempty"`
	UncachedPromptTokens   int              `json:"uncached_prompt_tokens,omitempty"`
	CacheHitRate           float64          `json:"cache_hit_rate,omitempty"`
	CompletionTokens       int              `json:"completion_tokens,omitempty"`
	ReasoningTokens        int              `json:"reasoning_tokens,omitempty"`
	TotalTokens            int              `json:"total_tokens,omitempty"`
	ModelCalls             int              `json:"model_calls,omitempty"`
	GeneratedBytes         int              `json:"generated_bytes,omitempty"`
	UsageCalls             []TokenUsageCall `json:"usage_calls,omitempty"`
}

type TurnAlt struct {
	Narrative string `json:"narrative"`
	Ts        string `json:"ts"`
}

type TurnVersion struct {
	TurnID  string `json:"turn_id"`
	Ts      string `json:"ts"`
	Current bool   `json:"current"`
}

type StateDelta struct {
	SchemaVersion int                   `json:"schema_version,omitempty"`
	Ops           []interactivestate.Op `json:"ops"`
	ActorOps      []ActorStateOp        `json:"actor_ops,omitempty"`
}

type HotState struct {
	Choices []string `json:"choices"`
}

type HotChoicesEvent struct {
	V        int      `json:"v"`
	Type     string   `json:"type"`
	ID       string   `json:"id"`
	ParentID string   `json:"parent_id"`
	BranchID string   `json:"branch_id"`
	Ts       string   `json:"ts"`
	Choices  []string `json:"choices"`
}

type StateDeltaEvent struct {
	V             int                   `json:"v"`
	Type          string                `json:"type"`
	ID            string                `json:"id"`
	ParentID      string                `json:"parent_id"`
	BranchID      string                `json:"branch_id"`
	Ts            string                `json:"ts"`
	SchemaVersion int                   `json:"schema_version,omitempty"`
	Ops           []interactivestate.Op `json:"ops"`
	ActorOps      []ActorStateOp        `json:"actor_ops,omitempty"`
}

type ContextCompactionProjection struct {
	ID       string `json:"id"`
	BranchID string `json:"branch_id"`
	agentcontext.CompactionCheckpoint
}

type TurnVersionProjection struct {
	SourceID    string `json:"source_id"`
	ProjectedID string `json:"projected_id"`
	EventType   string `json:"event_type"`
}

type TurnVersionSelectionEvent struct {
	V               int                     `json:"v"`
	Type            string                  `json:"type"`
	ID              string                  `json:"id"`
	ParentID        string                  `json:"parent_id,omitempty"`
	BranchID        string                  `json:"branch_id"`
	Ts              string                  `json:"ts"`
	ReplacedTurnID  string                  `json:"replaced_turn_id"`
	SelectedTurnID  string                  `json:"selected_turn_id"`
	PreviousHeadID  string                  `json:"previous_head_id,omitempty"`
	ProjectedHeadID string                  `json:"projected_head_id,omitempty"`
	ProjectedEvents []TurnVersionProjection `json:"projected_events,omitempty"`
	CurrentState    map[string]any          `json:"current_state,omitempty"`
	CurrentTurnID   string                  `json:"current_turn_id,omitempty"`
	CurrentDepth    int                     `json:"current_depth,omitempty"`
	CurrentPlan     *BranchPlan             `json:"current_plan,omitempty"`
	ParentState     map[string]any          `json:"parent_state,omitempty"`
	ParentPlan      *BranchPlan             `json:"parent_plan,omitempty"`
}

type BranchEvent struct {
	V               int            `json:"v"`
	Type            string         `json:"type"`
	ID              string         `json:"id"`
	ParentID        string         `json:"parent_id"`
	BranchID        string         `json:"branch_id"`
	From            string         `json:"from"`
	Ts              string         `json:"ts"`
	Title           string         `json:"title"`
	StateCheckpoint map[string]any `json:"state_checkpoint,omitempty"`
	LatestTurnID    string         `json:"latest_turn_id,omitempty"`
	Depth           int            `json:"depth,omitempty"`
	PlanCheckpoint  *BranchPlan    `json:"plan_checkpoint,omitempty"`
}

type TurnNarrativeRevisedEvent struct {
	V         int    `json:"v"`
	Type      string `json:"type"`
	ID        string `json:"id"`
	ParentID  string `json:"parent_id"`
	BranchID  string `json:"branch_id"`
	Ts        string `json:"ts"`
	TurnID    string `json:"turn_id"`
	Narrative string `json:"narrative"`
}

type TurnDisplayAppendedEvent struct {
	V        int          `json:"v"`
	Type     string       `json:"type"`
	ID       string       `json:"id"`
	ParentID string       `json:"parent_id"`
	BranchID string       `json:"branch_id"`
	Ts       string       `json:"ts"`
	TurnID   string       `json:"turn_id"`
	Display  DisplayEvent `json:"display"`
}

type TurnStateRevisedEvent struct {
	V                    int              `json:"v"`
	Type                 string           `json:"type"`
	ID                   string           `json:"id"`
	ParentID             string           `json:"parent_id"`
	BranchID             string           `json:"branch_id"`
	Ts                   string           `json:"ts"`
	TurnID               string           `json:"turn_id"`
	StateDelta           *StateDelta      `json:"state_delta,omitempty"`
	ClearStateDelta      bool             `json:"clear_state_delta,omitempty"`
	StateStatus          string           `json:"state_status"`
	StateError           string           `json:"state_error,omitempty"`
	RuleResolution       *RuleResolution  `json:"rule_resolution,omitempty"`
	ClearRuleResolution  bool             `json:"clear_rule_resolution,omitempty"`
	TerminalOutcome      *TerminalOutcome `json:"terminal_outcome,omitempty"`
	ClearTerminalOutcome bool             `json:"clear_terminal_outcome,omitempty"`
	Reason               string           `json:"reason,omitempty"`
}

type StoryConfigUpdatedEvent struct {
	V        int      `json:"v"`
	Type     string   `json:"type"`
	ID       string   `json:"id"`
	ParentID string   `json:"parent_id,omitempty"`
	BranchID string   `json:"branch_id"`
	Ts       string   `json:"ts"`
	Fields   []string `json:"fields,omitempty"`
}

type BranchSwitchedEvent struct {
	V          int    `json:"v"`
	Type       string `json:"type"`
	ID         string `json:"id"`
	ParentID   string `json:"parent_id,omitempty"`
	BranchID   string `json:"branch_id"`
	Ts         string `json:"ts"`
	FromBranch string `json:"from_branch,omitempty"`
	ToBranch   string `json:"to_branch"`
}

type BranchArchivedEvent struct {
	V                     int    `json:"v"`
	Type                  string `json:"type"`
	ID                    string `json:"id"`
	ParentID              string `json:"parent_id,omitempty"`
	BranchID              string `json:"branch_id"`
	Ts                    string `json:"ts"`
	PreviousCurrentBranch string `json:"previous_current_branch,omitempty"`
	NextCurrentBranch     string `json:"next_current_branch,omitempty"`
}

type BranchHeadMovedEvent struct {
	V                int            `json:"v"`
	Type             string         `json:"type"`
	ID               string         `json:"id"`
	ParentID         string         `json:"parent_id,omitempty"`
	BranchID         string         `json:"branch_id"`
	Ts               string         `json:"ts"`
	PreviousHead     string         `json:"previous_head"`
	NextHead         string         `json:"next_head,omitempty"`
	NextLatestTurnID string         `json:"next_latest_turn_id,omitempty"`
	NextDepth        int            `json:"next_depth,omitempty"`
	StateCheckpoint  map[string]any `json:"state_checkpoint"`
	PlanCheckpoint   *BranchPlan    `json:"plan_checkpoint,omitempty"`
	Reason           string         `json:"reason"`
}

type Snapshot struct {
	StoryID                    string                           `json:"story_id"`
	BranchID                   string                           `json:"branch_id"`
	ContextRevision            uint64                           `json:"context_revision,omitempty"`
	Turns                      []TurnEvent                      `json:"turns"`
	PendingPlayerInputs        []PlayerInputAcceptedEvent       `json:"pending_player_inputs,omitempty"`
	PendingDisplayEvents       []DisplayEvent                   `json:"pending_display_events,omitempty"`
	PendingModelContextBatches []ModelContextBatchEvent         `json:"pending_model_context_batches,omitempty"`
	CurrentTurn                *TurnEvent                       `json:"current_turn,omitempty"`
	TokenUsageEvents           []TokenUsageEvent                `json:"token_usage_events,omitempty"`
	ContextCompaction          *ContextCompactionProjection     `json:"context_compaction,omitempty"`
	BranchPlan                 *BranchPlan                      `json:"branch_plan,omitempty"`
	State                      map[string]any                   `json:"state"`
	ActorStateSchema           *ActorStateSchemaSnapshot        `json:"actor_state_schema,omitempty"`
	StateSchemaInitialization  *StateSchemaInitializationStatus `json:"state_schema_initialization,omitempty"`
	Graph                      StoryGraph                       `json:"graph"`
	TurnCount                  int                              `json:"turn_count"`
	TurnStart                  int                              `json:"turn_start"`
	HistoryBeforeCursor        string                           `json:"history_before_cursor,omitempty"`
	HasEarlierTurns            bool                             `json:"has_earlier_turns"`
}

type StoryHistoryPage struct {
	StoryID      string      `json:"story_id"`
	BranchID     string      `json:"branch_id"`
	Turns        []TurnEvent `json:"turns"`
	BeforeCursor string      `json:"before_cursor,omitempty"`
	HasMore      bool        `json:"has_more"`
}

type StoryGraph struct {
	Nodes    []PlotNode      `json:"nodes"`
	Branches []BranchSummary `json:"branches"`
}

type PlotNode struct {
	ID           string `json:"id"`
	ParentID     string `json:"parent_id,omitempty"`
	BranchID     string `json:"branch_id"`
	Title        string `json:"title"`
	Summary      string `json:"summary"`
	Ts           string `json:"ts"`
	Current      bool   `json:"current"`
	Head         bool   `json:"head"`
	Terminal     bool   `json:"terminal,omitempty"`
	TerminalType string `json:"terminal_type,omitempty"`
}

type StoryContext struct {
	Meta     StoryMeta `json:"meta"`
	Snapshot Snapshot  `json:"snapshot"`
}
