package session

import (
	"sync"
	"time"

	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/conversationconfig"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	defaultSessionID           = "default"
	defaultSessionTitle        = "新会话"
	maxTokenUsageDisplayEvents = 10

	entryKindMessage        = "message"
	entryKindContextMessage = "context_message"
	entryKindContextBatch   = "context_batch"
	entryKindDisplay        = "display"
	entryKindExternal       = "external"
	entryKindClear          = "clear"

	historyTypeMessage        = "message"
	historyTypeContextMessage = "context_message"
	historyTypeContextBatch   = "context_batch"
	historyTypeDisplay        = "display"
	historyTypeClear          = "clear"

	InterruptionPending  = "pending"
	InterruptionResolved = "resolved"
	AskPending           = "pending"
	AskAnswered          = "answered"
	AskCancelled         = "cancelled"
	AskKindQuestion      = "question"
	AskKindToolApproval  = "tool_approval"
	// Tool approval option IDs are stable transport values used by the current
	// web UI. Public Agent PermissionChoice remains the lifecycle vocabulary.
	ToolApprovalAllowOnceOptionID      = "allow-once"
	ToolApprovalAllowWorkspaceOptionID = "allow-workspace"
	ToolApprovalDenyOptionID           = "deny"

	// Display phases classify root assistant prose without changing the
	// canonical transcript that is assembled for the model.
	DisplayPhaseCandidate = "candidate"
	DisplayPhaseProgress  = "progress"
	DisplayPhaseFinal     = "final"
	DisplayPhasePartial   = "partial"
)

// HistoryEntry represents one UI-visible timeline entry projected from storage.
type HistoryEntry struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
	// Canonical marks a completed root assistant reply persisted as a canonical
	// conversation message (eligible for conversation branching). Internal only;
	// HTTP UI projection translates this into metadata.canonical_message_id.
	Canonical bool `json:"-"`
	// DisplaySegmentID distinguishes display transcript identity from a
	// canonical message ID when both are projected as ordinary history rows.
	DisplaySegmentID string                      `json:"display_segment_id,omitempty"`
	DisplayPhase     string                      `json:"display_phase,omitempty"`
	Phase            string                      `json:"phase,omitempty"`
	RuntimeManaged   bool                        `json:"runtime_managed,omitempty"`
	Role             string                      `json:"role,omitempty"`
	Content          string                      `json:"content,omitempty"`
	ReasoningContent string                      `json:"reasoning_content,omitempty"`
	Attachments      []agentschema.Attachment    `json:"attachments,omitempty"`
	Name             string                      `json:"name,omitempty"`
	Args             string                      `json:"args,omitempty"`
	Status           string                      `json:"status,omitempty"`
	Result           string                      `json:"result,omitempty"`
	ToolPresentation *agenttool.ToolPresentation `json:"tool_presentation,omitempty"`
	Illustration     *ChapterIllustration        `json:"illustration,omitempty"`
	Ask              *AskInteraction             `json:"ask,omitempty"`
	Message          *agentschema.Message        `json:"-"`
	CreatedAt        time.Time                   `json:"created_at,omitempty"`

	RunID                    string                       `json:"run_id,omitempty"`
	AgentKind                string                       `json:"agent_kind,omitempty"`
	AgentName                string                       `json:"agent_name,omitempty"`
	RootAgentName            string                       `json:"root_agent_name,omitempty"`
	RunPath                  []string                     `json:"run_path,omitempty"`
	SubAgent                 bool                         `json:"subagent,omitempty"`
	SubAgentSessionID        string                       `json:"subagent_session_id,omitempty"`
	SubAgentType             string                       `json:"subagent_type,omitempty"`
	PromptTokens             int                          `json:"prompt_tokens,omitempty"`
	CachedPromptTokens       int                          `json:"cached_prompt_tokens,omitempty"`
	CacheWritePromptTokens   int                          `json:"cache_write_prompt_tokens,omitempty"`
	UncachedPromptTokens     int                          `json:"uncached_prompt_tokens,omitempty"`
	CacheHitRate             float64                      `json:"cache_hit_rate,omitempty"`
	CompletionTokens         int                          `json:"completion_tokens,omitempty"`
	ReasoningTokens          int                          `json:"reasoning_tokens,omitempty"`
	TotalTokens              int                          `json:"total_tokens,omitempty"`
	ModelCalls               int                          `json:"model_calls,omitempty"`
	GeneratedBytes           int                          `json:"generated_bytes,omitempty"`
	UsageCalls               []TokenUsageCall             `json:"usage_calls,omitempty"`
	RunStartedAt             string                       `json:"run_started_at,omitempty"`
	RunFinishedAt            string                       `json:"run_finished_at,omitempty"`
	DurationMS               int64                        `json:"duration_ms,omitempty"`
	RunStatus                string                       `json:"run_status,omitempty"`
	TokensBefore             int                          `json:"tokens_before,omitempty"`
	TokensAfter              int                          `json:"tokens_after,omitempty"`
	ProjectedTokensBefore    int                          `json:"projected_tokens_before,omitempty"`
	ProjectedTokensAfter     int                          `json:"projected_tokens_after,omitempty"`
	ReservedCompletionTokens int                          `json:"reserved_completion_tokens,omitempty"`
	ReservedToolResultTokens int                          `json:"reserved_tool_result_tokens,omitempty"`
	ContextWindowTokens      int                          `json:"context_window_tokens,omitempty"`
	Threshold                float64                      `json:"threshold,omitempty"`
	TargetRatio              float64                      `json:"target_ratio,omitempty"`
	CompactionRevision       int                          `json:"revision,omitempty"`
	SourceMessageCount       int                          `json:"source_message_count,omitempty"`
	MessageCountBefore       int                          `json:"message_count_before,omitempty"`
	MessageCountAfter        int                          `json:"message_count_after,omitempty"`
	CompactionReason         string                       `json:"reason,omitempty"`
	UserReferences           []agentcontext.UserReference `json:"user_references,omitempty"`
	AgentCommandID           string                       `json:"agent_command_id,omitempty"`
	AgentOperationID         string                       `json:"agent_operation_id,omitempty"`
	AgentCycle               int                          `json:"agent_cycle,omitempty"`
	ContextRevision          uint64                       `json:"context_revision,omitempty"`
}

type MessageMetadata struct {
	// MessageID and the coordinator identity form the stable canonical key for
	// one Agent cycle. They are model-invisible but survive reload.
	MessageID        string `json:"message_id,omitempty"`
	AgentCommandID   string `json:"agent_command_id,omitempty"`
	AgentOperationID string `json:"agent_operation_id,omitempty"`
	AgentCycle       int    `json:"agent_cycle,omitempty"`
	// ResolveInterruptionID is committed in the same SQLite transaction as
	// the canonical assistant output.
	ResolveInterruptionID string                       `json:"resolve_interruption_id,omitempty"`
	ContextRevision       uint64                       `json:"context_revision,omitempty"`
	RunID                 string                       `json:"run_id,omitempty"`
	AgentKind             string                       `json:"agent_kind,omitempty"`
	AgentName             string                       `json:"agent_name,omitempty"`
	RootAgentName         string                       `json:"root_agent_name,omitempty"`
	RunPath               []string                     `json:"run_path,omitempty"`
	SubAgent              bool                         `json:"subagent,omitempty"`
	SubAgentSessionID     string                       `json:"subagent_session_id,omitempty"`
	SubAgentType          string                       `json:"subagent_type,omitempty"`
	UserReferences        []agentcontext.UserReference `json:"user_references,omitempty"`
	// DisplayContent overrides only the creator-facing transcript projection.
	// The canonical Message content remains the model/recovery source of truth.
	DisplayContent string `json:"display_content,omitempty"`
	// DisplayPhase classifies canonical root assistant replies ("final") without
	// writing a duplicate display record.
	DisplayPhase string `json:"display_phase,omitempty"`
	// ContextOnly keeps host-owned continuation instructions in model history
	// without projecting them as user-authored chat messages.
	ContextOnly bool `json:"context_only,omitempty"`
	// ProviderContinuation is process-local model-visible state copied onto the
	// canonical assistant Message.
	ProviderContinuation map[string]any `json:"-"`
}

type messageEntryPayload struct {
	Type      string              `json:"type"`
	CreatedAt time.Time           `json:"created_at,omitempty"`
	Message   agentschema.Message `json:"message"`
	MessageMetadata
}

type contextBatchPayload struct {
	Type            string                `json:"type"`
	Identity        DomainCommitIdentity  `json:"identity"`
	Sequence        int                   `json:"sequence"`
	Messages        []agentschema.Message `json:"messages"`
	ContextRevision uint64                `json:"context_revision"`
	CreatedAt       time.Time             `json:"created_at,omitempty"`
}

type clearEntryPayload struct {
	Type            string    `json:"type"`
	CreatedAt       time.Time `json:"created_at"`
	ContextRevision uint64    `json:"context_revision,omitempty"`
}

// DisplayEvent represents UI-only non-context events such as thinking and tool cards.
type DisplayEvent struct {
	Phase            string                      `json:"phase,omitempty"`
	RuntimeManaged   bool                        `json:"runtime_managed,omitempty"`
	AgentCycle       int                         `json:"agent_cycle,omitempty"`
	ID               string                      `json:"id,omitempty"`
	Role             string                      `json:"role"`
	DisplayPhase     string                      `json:"display_phase,omitempty"`
	Content          string                      `json:"content,omitempty"`
	Name             string                      `json:"name,omitempty"`
	Args             string                      `json:"args,omitempty"`
	Status           string                      `json:"status,omitempty"`
	Result           string                      `json:"result,omitempty"`
	ToolPresentation *agenttool.ToolPresentation `json:"tool_presentation,omitempty"`
	Illustration     *ChapterIllustration        `json:"illustration,omitempty"`
	Ask              *AskInteraction             `json:"ask,omitempty"`
	CreatedAt        time.Time                   `json:"created_at,omitempty"`

	RunID                    string           `json:"run_id,omitempty"`
	AgentKind                string           `json:"agent_kind,omitempty"`
	AgentName                string           `json:"agent_name,omitempty"`
	RootAgentName            string           `json:"root_agent_name,omitempty"`
	RunPath                  []string         `json:"run_path,omitempty"`
	SubAgent                 bool             `json:"subagent,omitempty"`
	SubAgentSessionID        string           `json:"subagent_session_id,omitempty"`
	SubAgentType             string           `json:"subagent_type,omitempty"`
	PromptTokens             int              `json:"prompt_tokens,omitempty"`
	CachedPromptTokens       int              `json:"cached_prompt_tokens,omitempty"`
	CacheWritePromptTokens   int              `json:"cache_write_prompt_tokens,omitempty"`
	UncachedPromptTokens     int              `json:"uncached_prompt_tokens,omitempty"`
	CacheHitRate             float64          `json:"cache_hit_rate,omitempty"`
	CompletionTokens         int              `json:"completion_tokens,omitempty"`
	ReasoningTokens          int              `json:"reasoning_tokens,omitempty"`
	TotalTokens              int              `json:"total_tokens,omitempty"`
	ModelCalls               int              `json:"model_calls,omitempty"`
	GeneratedBytes           int              `json:"generated_bytes,omitempty"`
	UsageCalls               []TokenUsageCall `json:"usage_calls,omitempty"`
	RunStartedAt             string           `json:"run_started_at,omitempty"`
	RunFinishedAt            string           `json:"run_finished_at,omitempty"`
	DurationMS               int64            `json:"duration_ms,omitempty"`
	RunStatus                string           `json:"run_status,omitempty"`
	TokensBefore             int              `json:"tokens_before,omitempty"`
	TokensAfter              int              `json:"tokens_after,omitempty"`
	ProjectedTokensBefore    int              `json:"projected_tokens_before,omitempty"`
	ProjectedTokensAfter     int              `json:"projected_tokens_after,omitempty"`
	ReservedCompletionTokens int              `json:"reserved_completion_tokens,omitempty"`
	ReservedToolResultTokens int              `json:"reserved_tool_result_tokens,omitempty"`
	ContextWindowTokens      int              `json:"context_window_tokens,omitempty"`
	Threshold                float64          `json:"threshold,omitempty"`
	TargetRatio              float64          `json:"target_ratio,omitempty"`
	CompactionRevision       int              `json:"revision,omitempty"`
	SourceMessageCount       int              `json:"source_message_count,omitempty"`
	MessageCountBefore       int              `json:"message_count_before,omitempty"`
	MessageCountAfter        int              `json:"message_count_after,omitempty"`
	CompactionReason         string           `json:"reason,omitempty"`
}

type ChapterIllustration struct {
	Schema        string `json:"schema"`
	ChapterPath   string `json:"chapter_path"`
	ImagePath     string `json:"image_path"`
	MetaPath      string `json:"meta_path"`
	Markdown      string `json:"markdown"`
	AltText       string `json:"alt_text"`
	ProfileID     string `json:"profile_id"`
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Size          string `json:"size,omitempty"`
	Quality       string `json:"quality,omitempty"`
	OutputFormat  string `json:"output_format,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
	MIMEType      string `json:"mime_type,omitempty"`
	SizeBytes     int    `json:"size_bytes,omitempty"`
}

type TokenUsageCall struct {
	Index                  int      `json:"index,omitempty"`
	CreatedAt              string   `json:"created_at,omitempty"`
	FinishReason           string   `json:"finish_reason,omitempty"`
	RequestedTools         []string `json:"requested_tools,omitempty"`
	AfterTools             []string `json:"after_tools,omitempty"`
	PromptTokens           int      `json:"prompt_tokens,omitempty"`
	CachedPromptTokens     int      `json:"cached_prompt_tokens,omitempty"`
	CacheWritePromptTokens int      `json:"cache_write_prompt_tokens,omitempty"`
	UncachedPromptTokens   int      `json:"uncached_prompt_tokens,omitempty"`
	CacheHitRate           float64  `json:"cache_hit_rate,omitempty"`
	CompletionTokens       int      `json:"completion_tokens,omitempty"`
	ReasoningTokens        int      `json:"reasoning_tokens,omitempty"`
	TotalTokens            int      `json:"total_tokens,omitempty"`
}

// Interruption represents an abnormal turn interruption awaiting explicit user recovery.
type Interruption struct {
	ID               string     `json:"id"`
	Status           string     `json:"status"`
	UserMessage      string     `json:"user_message"`
	AssistantContent string     `json:"assistant_content,omitempty"`
	Reason           string     `json:"reason,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
}

type AskOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type AskQuestion struct {
	ID                  string      `json:"id"`
	Question            string      `json:"question"`
	Options             []AskOption `json:"options,omitempty"`
	MultiSelect         bool        `json:"multi_select,omitempty"`
	RecommendedOptionID string      `json:"recommended_option_id,omitempty"`
}

type AskAnswer struct {
	QuestionID        string   `json:"question_id"`
	SelectedOptionIDs []string `json:"selected_option_ids,omitempty"`
	CustomInput       string   `json:"custom_input,omitempty"`
}

type AskSelectedOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type AskAnswerResult struct {
	QuestionID      string              `json:"question_id"`
	Question        string              `json:"question"`
	SelectedOptions []AskSelectedOption `json:"selected_options,omitempty"`
	CustomInput     string              `json:"custom_input,omitempty"`
}

type ToolApprovalPresentation struct {
	Mode               string `json:"mode"`
	ToolName           string `json:"tool_name"`
	Command            string `json:"command,omitempty"`
	Details            string `json:"details,omitempty"`
	Cwd                string `json:"cwd,omitempty"`
	Risk               string `json:"risk"`
	RuleID             string `json:"rule_id"`
	ArgsHash           string `json:"args_hash"`
	CanRemember        bool   `json:"can_remember,omitempty"`
	RuleMatcherVersion int    `json:"rule_matcher_version,omitempty"`
	RuleMatchKey       string `json:"rule_match_key,omitempty"`
	RuleDisplayPattern string `json:"rule_display_pattern,omitempty"`
}

type AskInteraction struct {
	Schema           string                                   `json:"schema"`
	ID               string                                   `json:"id"`
	Kind             string                                   `json:"kind,omitempty"`
	ToolCallID       string                                   `json:"tool_call_id"`
	ProviderCallID   string                                   `json:"provider_call_id,omitempty"`
	TaskID           string                                   `json:"task_id,omitempty"`
	AgentKind        string                                   `json:"agent_kind"`
	AgentCommandID   string                                   `json:"agent_command_id,omitempty"`
	AgentOperationID string                                   `json:"agent_operation_id,omitempty"`
	AgentCycle       int                                      `json:"agent_cycle,omitempty"`
	Status           string                                   `json:"status"`
	Questions        []AskQuestion                            `json:"questions,omitempty"`
	AllowOther       bool                                     `json:"allow_other,omitempty"`
	Approval         *ToolApprovalPresentation                `json:"approval,omitempty"`
	Verification     *agentinteraction.ToolEffectVerification `json:"verification,omitempty"`
	Answers          []AskAnswerResult                        `json:"answers,omitempty"`
	CancelReason     string                                   `json:"cancel_reason,omitempty"`
	CreatedAt        time.Time                                `json:"created_at"`
	ResolvedAt       *time.Time                               `json:"resolved_at,omitempty"`
}

// Session is a lightweight handle bound to one conversation row in sessions.db.
type Session struct {
	ID        string
	CreatedAt time.Time
	UpdatedAt time.Time

	dir     string
	store   *Store
	ownedDB *sessionDB

	mu     sync.Mutex
	closed bool
}

// SessionMeta is a summary row for conversation listings.
type SessionMeta struct {
	ID              string                     `json:"id"`
	Title           string                     `json:"title"`
	ParentSessionID string                     `json:"parent_session_id,omitempty"`
	BranchEntryID   string                     `json:"branch_entry_id,omitempty"`
	CreatedAt       time.Time                  `json:"created_at"`
	UpdatedAt       time.Time                  `json:"updated_at"`
	Active          bool                       `json:"active"`
	MessageCount    int                        `json:"message_count"`
	RuntimeConfig   *conversationconfig.Config `json:"-"`
}

type sessionHeaderRow struct {
	ID                    string
	Incarnation           string
	Title                 string
	ParentSessionID       string
	BranchEntryID         string
	RuntimeConfig         *conversationconfig.Config
	RuntimeConfigRevision uint64
	ContextRevision       uint64
	ClearAfterSeq         int64
	PendingInterrupt      *Interruption
	CreatedAt             time.Time
	UpdatedAt             time.Time
}
