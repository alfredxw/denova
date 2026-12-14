package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/toolartifact"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	defaultSessionID                   = "default"
	defaultSessionTitle                = "新会话"
	maxTokenUsageDisplayEvents         = 10
	sessionToolArtifactDirectorySuffix = ".artifacts"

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
	Type                     string                       `json:"type"`
	ID                       string                       `json:"id,omitempty"`
	Canonical                bool                         `json:"-"`
	DisplaySegmentID         string                       `json:"display_segment_id,omitempty"`
	DisplayPhase             string                       `json:"display_phase,omitempty"`
	Phase                    string                       `json:"phase,omitempty"`
	RuntimeManaged           bool                         `json:"runtime_managed,omitempty"`
	Role                     string                       `json:"role,omitempty"`
	Content                  string                       `json:"content,omitempty"`
	ReasoningContent         string                       `json:"reasoning_content,omitempty"`
	Attachments              []agentschema.Attachment     `json:"attachments,omitempty"`
	Name                     string                       `json:"name,omitempty"`
	Args                     string                       `json:"args,omitempty"`
	Status                   string                       `json:"status,omitempty"`
	Result                   string                       `json:"result,omitempty"`
	ToolPresentation         *agenttool.ToolPresentation  `json:"tool_presentation,omitempty"`
	Illustration             *ChapterIllustration         `json:"illustration,omitempty"`
	Ask                      *AskInteraction              `json:"ask,omitempty"`
	Message                  *agentschema.Message         `json:"-"`
	CreatedAt                time.Time                    `json:"created_at,omitempty"`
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
	MessageID             string                       `json:"message_id,omitempty"`
	AgentCommandID        string                       `json:"agent_command_id,omitempty"`
	AgentOperationID      string                       `json:"agent_operation_id,omitempty"`
	AgentCycle            int                          `json:"agent_cycle,omitempty"`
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
	DisplayContent        string                       `json:"display_content,omitempty"`
	DisplayPhase          string                       `json:"display_phase,omitempty"`
	ContextOnly           bool                         `json:"context_only,omitempty"`
	ProviderContinuation  map[string]any               `json:"-"`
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

type capabilityPayload struct {
	Capability string          `json:"capability"`
	State      json.RawMessage `json:"state,omitempty"`
}

// DisplayEvent represents UI-only non-context events such as thinking and tool cards.
type DisplayEvent struct {
	Phase                    string                      `json:"phase,omitempty"`
	RuntimeManaged           bool                        `json:"runtime_managed,omitempty"`
	AgentCycle               int                         `json:"agent_cycle,omitempty"`
	ID                       string                      `json:"id,omitempty"`
	Role                     string                      `json:"role"`
	DisplayPhase             string                      `json:"display_phase,omitempty"`
	Content                  string                      `json:"content,omitempty"`
	Name                     string                      `json:"name,omitempty"`
	Args                     string                      `json:"args,omitempty"`
	Status                   string                      `json:"status,omitempty"`
	Result                   string                      `json:"result,omitempty"`
	ToolPresentation         *agenttool.ToolPresentation `json:"tool_presentation,omitempty"`
	Illustration             *ChapterIllustration        `json:"illustration,omitempty"`
	Ask                      *AskInteraction             `json:"ask,omitempty"`
	CreatedAt                time.Time                   `json:"created_at,omitempty"`
	RunID                    string                      `json:"run_id,omitempty"`
	AgentKind                string                      `json:"agent_kind,omitempty"`
	AgentName                string                      `json:"agent_name,omitempty"`
	RootAgentName            string                      `json:"root_agent_name,omitempty"`
	RunPath                  []string                    `json:"run_path,omitempty"`
	SubAgent                 bool                        `json:"subagent,omitempty"`
	SubAgentSessionID        string                      `json:"subagent_session_id,omitempty"`
	SubAgentType             string                      `json:"subagent_type,omitempty"`
	PromptTokens             int                         `json:"prompt_tokens,omitempty"`
	CachedPromptTokens       int                         `json:"cached_prompt_tokens,omitempty"`
	CacheWritePromptTokens   int                         `json:"cache_write_prompt_tokens,omitempty"`
	UncachedPromptTokens     int                         `json:"uncached_prompt_tokens,omitempty"`
	CacheHitRate             float64                     `json:"cache_hit_rate,omitempty"`
	CompletionTokens         int                         `json:"completion_tokens,omitempty"`
	ReasoningTokens          int                         `json:"reasoning_tokens,omitempty"`
	TotalTokens              int                         `json:"total_tokens,omitempty"`
	ModelCalls               int                         `json:"model_calls,omitempty"`
	GeneratedBytes           int                         `json:"generated_bytes,omitempty"`
	UsageCalls               []TokenUsageCall            `json:"usage_calls,omitempty"`
	RunStartedAt             string                      `json:"run_started_at,omitempty"`
	RunFinishedAt            string                      `json:"run_finished_at,omitempty"`
	DurationMS               int64                       `json:"duration_ms,omitempty"`
	RunStatus                string                      `json:"run_status,omitempty"`
	TokensBefore             int                         `json:"tokens_before,omitempty"`
	TokensAfter              int                         `json:"tokens_after,omitempty"`
	ProjectedTokensBefore    int                         `json:"projected_tokens_before,omitempty"`
	ProjectedTokensAfter     int                         `json:"projected_tokens_after,omitempty"`
	ReservedCompletionTokens int                         `json:"reserved_completion_tokens,omitempty"`
	ReservedToolResultTokens int                         `json:"reserved_tool_result_tokens,omitempty"`
	ContextWindowTokens      int                         `json:"context_window_tokens,omitempty"`
	Threshold                float64                     `json:"threshold,omitempty"`
	TargetRatio              float64                     `json:"target_ratio,omitempty"`
	CompactionRevision       int                         `json:"revision,omitempty"`
	SourceMessageCount       int                         `json:"source_message_count,omitempty"`
	MessageCountBefore       int                         `json:"message_count_before,omitempty"`
	MessageCountAfter        int                         `json:"message_count_after,omitempty"`
	CompactionReason         string                      `json:"reason,omitempty"`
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
	ID, Incarnation, Title, ParentSessionID, BranchEntryID string
	RuntimeConfig                                          *conversationconfig.Config
	RuntimeConfigRevision, ContextRevision                 uint64
	ClearAfterSeq                                          int64
	PendingInterrupt                                       *Interruption
	CreatedAt, UpdatedAt                                   time.Time
}

// ProjectInteractionRequest is a display-only projection shared by live Native
// interactions and external journal replay. Ownership is filled by the caller.
func ProjectInteractionRequest(request agentinteraction.InteractionRequest, createdAt time.Time) *AskInteraction {
	if strings.TrimSpace(request.ID) == "" {
		return nil
	}
	projected := &AskInteraction{
		Schema: "ask.pending.v1", ID: request.ID, Kind: AskKindQuestion, ToolCallID: request.ID,
		Status: AskPending, AllowOther: request.AllowOther, CreatedAt: createdAt, Verification: request.Verification,
	}
	if request.Kind == agentinteraction.InteractionPermission && request.Permission != nil {
		p := request.Permission
		projected.Kind = AskKindToolApproval
		if strings.TrimSpace(p.CallID) != "" {
			projected.ToolCallID = p.CallID
		}
		projected.Approval = &ToolApprovalPresentation{
			Mode: p.Mode, ToolName: p.Tool, Command: p.Command, Details: p.Details, Cwd: p.Cwd,
			Risk: p.Risk, RuleID: p.RuleID, ArgsHash: p.ArgsHash, CanRemember: p.CanRemember,
			RuleMatcherVersion: p.RuleMatcherVersion, RuleMatchKey: p.RuleMatchKey, RuleDisplayPattern: p.RuleDisplayPattern,
		}
	}
	projected.Questions = make([]AskQuestion, len(request.Questions))
	for i, q := range request.Questions {
		item := AskQuestion{ID: q.ID, Question: strings.TrimSpace(q.Prompt), MultiSelect: q.Multiple, Options: make([]AskOption, len(q.Options))}
		for j, opt := range q.Options {
			item.Options[j] = AskOption{ID: opt.Value, Label: strings.TrimSpace(opt.Label), Description: strings.TrimSpace(opt.Description)}
			if opt.Recommended && item.RecommendedOptionID == "" {
				item.RecommendedOptionID = opt.Value
			}
		}
		projected.Questions[i] = item
	}
	return projected
}

// ToolArtifactStore returns the filesystem adapter bound to this canonical session.
func (s *Session) ToolArtifactStore() agenttool.ToolArtifactBackend {
	basePath := s.artifactBasePath()
	if basePath == "" {
		return nil
	}
	store, err := toolartifact.NewBoundedStore(filepath.Dir(basePath), sessionToolArtifactDirectory(basePath))
	if err != nil {
		return failedToolArtifactStore{err: err}
	}
	return store
}

type failedToolArtifactStore struct{ err error }

func (s failedToolArtifactStore) BeginToolArtifact(context.Context, agenttool.ToolArtifactRequest) (agenttool.ToolArtifactWriter, error) {
	return nil, fmt.Errorf("initialize session tool artifact store: %w", s.err)
}

func (s failedToolArtifactStore) VerifyToolArtifact(context.Context, agentschema.ToolArtifactRef, agenttool.ToolArtifactRequest) error {
	return fmt.Errorf("initialize session tool artifact store: %w", s.err)
}

func sessionToolArtifactDirectory(journalPath string) string {
	return filepath.Clean(journalPath) + sessionToolArtifactDirectorySuffix
}

// AgentSessionID resolves the fixed journal session for a built-in background Agent.
func AgentSessionID(agentKind string) (string, bool) {
	def, ok := config.LookupAgentKind(agentKind)
	return def.SessionID, ok && def.SessionID != ""
}

// AgentInstanceSession isolates a custom background Agent's journal while
// preserving the built-in session identity when no instance is selected.
func AgentInstanceSession(store *Store, agentKind, instanceID string) (*Session, error) {
	if store == nil {
		return nil, fmt.Errorf("session store is nil")
	}
	baseID, ok := AgentSessionID(agentKind)
	if !ok {
		return nil, fmt.Errorf("Agent session is not configured: %s", agentKind)
	}
	if instanceID = config.NormalizeCustomAgentID(instanceID); instanceID != "" {
		return store.GetOrCreate(strings.TrimSuffix(baseID, "-") + "-" + instanceID)
	}
	return store.GetOrCreate(baseID)
}

// AgentSession returns the fixed background Agent journal session.
func AgentSession(store *Store, agentKind string) (*Session, error) {
	return AgentInstanceSession(store, agentKind, "")
}

// PersistAgentCall appends a full input/output pair to a background Agent journal.
func PersistAgentCall(store *Store, agentKind, instruction, response string) error {
	sess, err := AgentSession(store, agentKind)
	if err != nil {
		return err
	}
	if instruction == "" {
		instruction = "(empty input)"
	}
	if err := sess.Append(agentschema.UserMessage(instruction)); err != nil {
		return fmt.Errorf("write Agent input: %w", err)
	}
	if response == "" {
		response = "(empty output)"
	}
	if err := sess.Append(agentschema.AssistantMessage(response, nil)); err != nil {
		return fmt.Errorf("write Agent output: %w", err)
	}
	return nil
}

func validateSessionID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("session ID is required")
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return fmt.Errorf("session ID contains invalid character: %s", id)
		}
	}
	return nil
}

func newSessionID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "s-" + time.Now().UTC().Format("20060102150405") + "-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("s-%d", time.Now().UTC().UnixNano())
}

func newSessionJournalIncarnationID() string {
	return "journal-" + strings.TrimPrefix(newSessionID(), "s-")
}
func newInterruptionID() string  { return strings.TrimPrefix(newSessionID(), "s-") }
func newDisplayRecordID() string { return "display-" + strings.TrimPrefix(newSessionID(), "s-") }
