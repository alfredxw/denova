// Package agentrun defines the stable execution contract shared by Agent
// composition, durable coordination, conversations, and application services.
package agentrun

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"denova/internal/agents/prompts"
	agenttool "denova/internal/agents/tool"
	"denova/internal/observability"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

const (
	AgentKindGeneral          = "general"
	AgentKindIDE              = "ide"
	AgentKindInteractiveStory = "interactive_story"
	AgentKindImage            = "image"

	WriteModeReadOnly        = "read_only"
	AbortReasonUserRequested = "user_requested"

	nsWriting     = "denova.writing.writing"
	nsAgentChat   = "denova.project.agent_chat"
	nsGame        = "denova.game.game"
	nsImage       = "denova.writing.image"
	ModeAgentChat = "agent_chat"
)

type (
	CommandID          string
	OperationID        string
	Cursor             uint64
	HostEffectID       string
	RunPhase           string
	OperationStatus    string
	DeliveryKind       string
	DomainCommitStage  string
	OutcomeStatus      string
	InputVisibility    string
	SessionJournalKind uint8
)

const (
	RunPhaseIdle      RunPhase = "idle"
	RunPhaseRunning   RunPhase = "running"
	RunPhaseSuspended RunPhase = "suspended"

	OperationSucceeded OperationStatus = "succeeded"
	OperationFailed    OperationStatus = "failed"
	OperationAborted   OperationStatus = "aborted"

	DeliverySteer    DeliveryKind = "steer"
	DeliveryFollowUp DeliveryKind = "follow_up"
	DeliveryNextTurn DeliveryKind = "next_turn"

	DomainCommitInput  DomainCommitStage = "input"
	DomainCommitOutput DomainCommitStage = "output"

	OutcomeCompleted OutcomeStatus = "completed"
	OutcomePreempted OutcomeStatus = "preempted"
	OutcomeAborted   OutcomeStatus = "aborted"
	OutcomeFailed    OutcomeStatus = "failed"
	OutcomeSuspended OutcomeStatus = "suspended"

	InputVisible   InputVisibility = "visible"
	InputModelOnly InputVisibility = "model_only"

	SessionJournalAny SessionJournalKind = iota
	SessionJournalProduct
	SessionJournalStory
)

var (
	ErrInvalidCommand       = agentschema.ErrInvalidInput
	ErrInvalidBinding       = errors.New("invalid Denova Agent binding")
	ErrStaleOperation       = agentschema.ErrRunSettled
	ErrQueueConflict        = errors.New("Denova Agent queue conflict")
	ErrBusy                 = agentschema.ErrSessionBusy
	ErrDomainCommitRejected = agentschema.ErrCanonicalCommitRejected

	rootAgentNames = map[string]string{
		AgentKindGeneral: "DenovaGeneralAgent", AgentKindIDE: "DenovaAgent",
		AgentKindInteractiveStory: "DenovaInteractiveStoryAgent", AgentKindImage: "DenovaImageAgent",
	}
	resultOutcomeStatuses = map[agentschema.ResultStatus]OutcomeStatus{
		agentschema.ResultCompleted: OutcomeCompleted,
		agentschema.ResultAborted:   OutcomeAborted,
		agentschema.ResultSuspended: OutcomeSuspended,
	}
	kindNamespaces = map[string]string{
		"": "", AgentKindGeneral: nsAgentChat, AgentKindIDE: nsWriting,
		AgentKindInteractiveStory: nsGame, AgentKindImage: nsImage,
	}
	fixedNSBindings = map[string][2]string{
		nsWriting: {AgentKindIDE, ""}, "denova.writing.agent_chat": {AgentKindIDE, ModeAgentChat},
		nsGame: {AgentKindInteractiveStory, ""}, nsImage: {AgentKindImage, ""},
	}
)

type (
	RuntimeBinding struct {
		AgentKind, ProjectID, Mode, Workspace, SessionID, StoryID, BranchID string
	}
	SessionStorageScope struct {
		ProjectID, SessionID, StoryID string
		Journal                       SessionJournalKind
	}
	RestoreData struct {
		Type    string
		Version uint16
		Data    json.RawMessage
	}
	InputCommitEffectRequest struct {
		CommandID, OperationID, Hash string
		Cycle                        int
	}
	InputCommitEffect interface {
		Apply(context.Context, InputCommitEffectRequest) error
	}
	InputCommitEffectFuncs struct {
		ApplyFunc func(context.Context, InputCommitEffectRequest) error
	}
	Options struct {
		AgentKind, ProjectID, StateRoot, RootAgentName      string
		TaskID, AutomationTaskID, SessionID, ReviewThreadID string
		StoryID, BranchID, TurnID, MaintenanceTask          string
		Workspace, Mode, WriteMode, WriteScope              string
		IdleTimeout                                         time.Duration
		ToolResultMaxBytes                                  int
		SystemPromptLog                                     prompts.SystemPromptComposition
		OnMutationsVerified                                 func(context.Context, []agenttool.Mutation, agenttool.Verification)
		InputCommitEffect                                   InputCommitEffect
		RestoreData                                         *RestoreData
	}
	CommandReceipt struct {
		CommandID   CommandID
		OperationID OperationID
		Cursor      Cursor
	}
	ContextCompactionRef struct {
		CompactionID string
		Force        bool
	}
	QueuedCommand struct {
		CommandID                        CommandID
		OperationID                      OperationID
		Delivery                         DeliveryKind
		Message                          string
		MessageTruncated, SteerRequested bool
	}
	OpenToolCall struct {
		CallID, Name string
		OperationID  OperationID
		Cycle        int
	}
	ActiveOutput struct {
		OperationID                                            OperationID
		Cycle                                                  int
		Content, Thinking                                      string
		ContentTruncated, ThinkingTruncated, RehydrateRequired bool
	}
	OperationSummary struct {
		OperationID     OperationID
		CommandID       CommandID
		ReceiptCursor   Cursor
		Status          OperationStatus
		Reason          string
		ReasonTruncated bool
	}
	RuntimeStatus struct {
		Binding                     RuntimeBinding
		Cursor, ActiveReceiptCursor Cursor
		Phase                       RunPhase
		ActiveCommandID             CommandID
		ActiveOperation             OperationID
		ActiveCycle                 int
		ActiveOutput                ActiveOutput
		Queue                       []QueuedCommand
		OpenToolCalls               []OpenToolCall
		LastOperation               *OperationSummary
		RecentOperations            []OperationSummary
		Compaction                  *AgentCompactionState
		PendingInteractions         []agentinteraction.InteractionRequest
	}
	AgentCompactionState struct {
		ID, Summary                                   string
		Revision                                      uint64
		TokensBefore, TokensAfter, SourceMessageCount int
		ContextData                                   *RestoreData
	}
	CycleIdentity struct {
		CommandID   CommandID
		OperationID OperationID
		Cycle       int
	}
	CycleIdentityBinder interface{ BindAgentCycleIdentity(CycleIdentity) }
	AgentKindBinder     interface{ BindAgentKind(string) }
	DomainCommitIntent  struct {
		Identity CycleIdentity
		Stage    DomainCommitStage
		Hash     string
	}
	DomainCommitReceipt struct {
		Identity       CycleIdentity
		Stage          DomainCommitStage
		Hash, Revision string
	}
	Outcome struct {
		Status                    OutcomeStatus
		Error                     error
		Reason, Content, Thinking string
		MaintenanceOnly           bool
	}
	TraceMetadata struct {
		StoryID         string `json:"story_id,omitempty"`
		BranchID        string `json:"branch_id,omitempty"`
		TurnID          string `json:"turn_id,omitempty"`
		MaintenanceTask string `json:"maintenance_task,omitempty"`
	}
	LedgerPolicy struct {
		Enabled   bool
		Directory string
	}
	Event struct {
		Type string
		Data any
	}
)

func (r InputCommitEffectRequest) ID() (string, error) {
	cmd, op, hash := strings.TrimSpace(r.CommandID), strings.TrimSpace(r.OperationID), strings.TrimSpace(r.Hash)
	if cmd == "" || op == "" || r.Cycle <= 0 || hash == "" {
		return "", errors.New("input commit effect requires command, operation, cycle, and hash")
	}
	d := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%s", cmd, op, r.Cycle, hash)))
	return fmt.Sprintf("agent-input-%x", d[:16]), nil
}
func (f InputCommitEffectFuncs) Apply(ctx context.Context, req InputCommitEffectRequest) error {
	if f.ApplyFunc == nil {
		return nil
	}
	return f.ApplyFunc(ctx, req)
}
func (o Options) Normalize(defaultWorkspace string) Options {
	for _, p := range []*string{
		&o.AgentKind, &o.RootAgentName, &o.ProjectID, &o.StateRoot, &o.TaskID, &o.AutomationTaskID,
		&o.SessionID, &o.ReviewThreadID, &o.StoryID, &o.BranchID, &o.TurnID, &o.MaintenanceTask,
		&o.Workspace, &o.Mode, &o.WriteMode, &o.WriteScope,
	} {
		*p = strings.TrimSpace(*p)
	}
	o.AgentKind = cmp.Or(o.AgentKind, "unknown")
	o.RootAgentName = cmp.Or(o.RootAgentName, RootAgentName(o.AgentKind))
	o.Workspace = cmp.Or(o.Workspace, strings.TrimSpace(defaultWorkspace))
	o.WriteMode, o.WriteScope = strings.ToLower(o.WriteMode), strings.ToLower(o.WriteScope)
	o.IdleTimeout, o.ToolResultMaxBytes = max(0, o.IdleTimeout), max(0, o.ToolResultMaxBytes)
	if o.RestoreData != nil {
		cp := *o.RestoreData
		cp.Type, cp.Data = strings.TrimSpace(cp.Type), append(json.RawMessage(nil), cp.Data...)
		o.RestoreData = &cp
	}
	return o
}
func RootAgentName(kind string) string  { return rootAgentNames[strings.TrimSpace(kind)] }
func ValidateCommandID(id string) error { return agentexecution.ValidateIdempotencyKey(id) }
func ValidateRecoveryIdentity(commandID, operationID string) error {
	return cmp.Or(ValidateCommandID(commandID), agentexecution.ValidateIdempotencyKey(operationID))
}
func ValidCycleIdentity(id CycleIdentity) bool {
	return strings.TrimSpace(string(id.CommandID)) != "" && strings.TrimSpace(string(id.OperationID)) != "" && id.Cycle > 0
}
func OutcomeMayCommitDomain(o Outcome) bool {
	return o.Status == OutcomeCompleted || o.Status == OutcomePreempted
}
func OutcomeStatusFor(status agentschema.ResultStatus) OutcomeStatus {
	return cmp.Or(resultOutcomeStatuses[status], OutcomeFailed)
}
func NewOutcome(status OutcomeStatus, err error, reason, content, thinking string) Outcome {
	return Outcome{Status: status, Error: err, Reason: reason, Content: content, Thinking: thinking}
}
func NewAbortedEvent(reason string) Event {
	return Event{Type: "aborted", Data: map[string]string{"reason": reason}}
}
func TerminalEvent(status OutcomeStatus, reason, code string) Event {
	switch status {
	case OutcomeCompleted:
		return Event{Type: "done", Data: map[string]string{}}
	case OutcomeAborted:
		return NewAbortedEvent(reason)
	case OutcomeSuspended:
		return Event{Type: "suspended", Data: map[string]string{"reason": reason}}
	default:
		data := map[string]string{"message": reason}
		if code != "" {
			data["code"] = code
		}
		return Event{Type: "error", Data: data}
	}
}
func (e Event) WithErrorDiagnostics(requestID, taskID string) Event {
	if e.Type != "error" {
		return e
	}
	var payload map[string]any
	if raw, err := json.Marshal(e.Data); err != nil || json.Unmarshal(raw, &payload) != nil || payload == nil {
		payload = map[string]any{}
	}
	for _, kv := range [][2]string{{"request_id", requestID}, {"task_id", taskID}, {"code", cmp.Or(stringField(payload, "error_key"), "agent_runtime.failed")}} {
		if payload[kv[0]] == nil && kv[1] != "" {
			payload[kv[0]] = kv[1]
		}
	}
	observability.EnrichError(payload, "agent.run")
	e.Data = payload
	return e
}
func (e Event) DataString(key string) string {
	switch d := e.Data.(type) {
	case map[string]string:
		return d[key]
	case map[string]any:
		if v, ok := d[key]; ok {
			return fmt.Sprint(v)
		}
	}
	return ""
}
func NewID(prefix string) string {
	prefix = cmp.Or(strings.Trim(strings.TrimSpace(prefix), "-"), "id")
	var entropy [6]byte
	if _, err := rand.Read(entropy[:]); err == nil {
		return prefix + "-" + time.Now().UTC().Format("20060102T150405.000000000") + "-" + hex.EncodeToString(entropy[:])
	}
	return fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixNano())
}
func StorageScopeFromSessionSelector(sel agentsession.Selector) (SessionStorageScope, bool) {
	pid := strings.TrimSpace(sel.Attributes["project_id"])
	if pid == "" {
		return SessionStorageScope{}, false
	}
	scope := SessionStorageScope{ProjectID: pid, SessionID: strings.TrimSpace(sel.Attributes["session_id"]), StoryID: strings.TrimSpace(sel.Attributes["story_id"])}
	switch {
	case scope.SessionID != "" && scope.StoryID == "", sel.Namespace == nsWriting || sel.Namespace == nsImage || sel.Namespace == nsAgentChat:
		scope.Journal = SessionJournalProduct
	case scope.StoryID != "" && scope.SessionID == "", sel.Namespace == nsGame:
		scope.Journal = SessionJournalStory
	}
	return scope, true
}
func (b RuntimeBinding) identity() (ns, profile, id string, attrs map[string]string, err error) {
	pid, sid, story, branch := strings.TrimSpace(b.ProjectID), strings.TrimSpace(b.SessionID), strings.TrimSpace(b.StoryID), strings.TrimSpace(b.BranchID)
	kind, mode := strings.TrimSpace(b.AgentKind), strings.TrimSpace(b.Mode)
	attrs = nonEmptyAttrs("project_id", pid, "session_id", sid, "story_id", story, "branch_id", branch)
	switch kind {
	case AgentKindInteractiveStory:
		if pid == "" || story == "" || branch == "" {
			return "", "", "", nil, ErrInvalidBinding
		}
		return nsGame, "game", pid + ":" + story + ":" + branch, attrs, nil
	case AgentKindIDE, AgentKindGeneral, AgentKindImage:
		if pid == "" || sid == "" || story != "" || branch != "" || (kind == AgentKindGeneral && mode != ModeAgentChat) {
			return "", "", "", nil, ErrInvalidBinding
		}
		if kind == AgentKindImage {
			return nsImage, "image", pid + ":" + sid, attrs, nil
		}
		if mode == ModeAgentChat {
			attrs["agent_kind"] = kind
			return nsAgentChat, ModeAgentChat, pid + ":" + sid, attrs, nil
		}
		return nsWriting, "writing", pid + ":" + sid, attrs, nil
	default:
		return "", "", "", nil, fmt.Errorf("%w: unsupported agent profile %q", ErrInvalidBinding, b.AgentKind)
	}
}
func (b RuntimeBinding) ProfileID() (string, error) { _, p, _, _, err := b.identity(); return p, err }
func (b RuntimeBinding) AgentSessionKey() (agentsession.Key, error) {
	ns, _, id, attrs, err := b.identity()
	if err != nil {
		return agentsession.Key{}, err
	}
	key, err := agentsession.NormalizeKey(agentsession.Key{Namespace: ns, ID: id, Attributes: attrs})
	if err != nil {
		return agentsession.Key{}, fmt.Errorf("%w: %v", ErrInvalidBinding, err)
	}
	return key, nil
}
func RuntimeBindingFromAgentSessionKey(key agentsession.Key) (b RuntimeBinding, err error) {
	norm, err := agentsession.NormalizeKey(key)
	if err != nil {
		return b, fmt.Errorf("%w: %v", ErrInvalidBinding, err)
	}
	a := norm.Attributes
	b = RuntimeBinding{ProjectID: a["project_id"], Workspace: a["workspace"], SessionID: a["session_id"], StoryID: a["story_id"], BranchID: a["branch_id"]}
	if fixed, ok := fixedNSBindings[norm.Namespace]; ok {
		b.AgentKind, b.Mode = fixed[0], fixed[1]
	} else if norm.Namespace == nsAgentChat {
		if b.AgentKind, b.Mode = a["agent_kind"], ModeAgentChat; b.AgentKind != AgentKindIDE && b.AgentKind != AgentKindGeneral {
			return RuntimeBinding{}, fmt.Errorf("%w: unsupported project Agent kind %q", ErrInvalidBinding, b.AgentKind)
		}
	} else {
		return RuntimeBinding{}, fmt.Errorf("%w: unsupported Denova Session namespace %q", ErrInvalidBinding, norm.Namespace)
	}
	encoded, err := b.AgentSessionKey()
	if err != nil {
		return RuntimeBinding{}, err
	}
	want, wantErr := agentsession.CanonicalKey(norm)
	if got, gotErr := agentsession.CanonicalKey(encoded); wantErr != nil || gotErr != nil || want != got {
		return RuntimeBinding{}, fmt.Errorf("%w: Agent Session ID or attributes do not match Denova identity", ErrInvalidBinding)
	}
	return b, nil
}
func RuntimeBindingForOptions(opts Options) (RuntimeBinding, error) {
	b, _, err := bindingAndKey(opts)
	return b, err
}
func AgentSessionKeyForOptions(opts Options) (agentsession.Key, error) {
	_, k, err := bindingAndKey(opts)
	return k, err
}
func bindingAndKey(opts Options) (RuntimeBinding, agentsession.Key, error) {
	opts = opts.Normalize(opts.Workspace)
	b := RuntimeBinding{AgentKind: opts.AgentKind, ProjectID: opts.ProjectID}
	switch opts.AgentKind {
	case AgentKindIDE, AgentKindGeneral:
		b.SessionID = opts.SessionID
		if opts.Mode == ModeAgentChat || opts.AgentKind == AgentKindGeneral {
			b.Mode = opts.Mode
		}
	case AgentKindInteractiveStory:
		b.StoryID, b.BranchID = opts.StoryID, opts.BranchID
	case AgentKindImage:
		b.SessionID = cmp.Or(opts.SessionID, "image-agent")
	}
	k, err := b.AgentSessionKey()
	if err != nil {
		return RuntimeBinding{}, agentsession.Key{}, err
	}
	return b, k, nil
}
func BindingSelector(agentKind, projectID string) (agentsession.Selector, error) {
	return selectorForKind(agentKind, "", nonEmptyAttrs("project_id", strings.TrimSpace(projectID)))
}
func SessionBindingSelector(agentKind, projectID, sessionID string) (agentsession.Selector, error) {
	pid, sid := strings.TrimSpace(projectID), strings.TrimSpace(sessionID)
	if pid == "" || sid == "" {
		return agentsession.Selector{}, ErrInvalidBinding
	}
	return selectorForKind(agentKind, pid+":"+sid, map[string]string{"project_id": pid, "session_id": sid})
}
func StoryBindingSelector(projectID, storyID, branchID string) (agentsession.Selector, error) {
	pid, story := strings.TrimSpace(projectID), strings.TrimSpace(storyID)
	if pid == "" || story == "" {
		return agentsession.Selector{}, ErrInvalidBinding
	}
	return makeSelector(nsGame, "", nonEmptyAttrs("project_id", pid, "story_id", story, "branch_id", strings.TrimSpace(branchID)))
}
func ForegroundProjectBindingSelectors(projectID string) ([]agentsession.Selector, error) {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return nil, ErrInvalidBinding
	}
	out := make([]agentsession.Selector, 0, 3)
	for _, ns := range []string{nsWriting, nsImage, nsGame} {
		sel, err := makeSelector(ns, "", map[string]string{"project_id": pid})
		if err != nil {
			return nil, err
		}
		out = append(out, sel)
	}
	return out, nil
}
func ProjectSessionBindingSelector(projectID, sessionID string) (agentsession.Selector, error) {
	return SessionBindingSelector(AgentKindGeneral, projectID, sessionID)
}
func ProjectBindingSelector(projectID string) (agentsession.Selector, error) {
	if pid := strings.TrimSpace(projectID); pid != "" {
		return BindingSelector("", pid)
	}
	return agentsession.Selector{}, ErrInvalidBinding
}
func selectorForKind(agentKind, id string, attrs map[string]string) (agentsession.Selector, error) {
	ns, ok := kindNamespaces[strings.TrimSpace(agentKind)]
	if !ok {
		return agentsession.Selector{}, fmt.Errorf("%w: unsupported agent profile %q", ErrInvalidBinding, agentKind)
	}
	return makeSelector(ns, id, attrs)
}
func nonEmptyAttrs(kv ...string) (attrs map[string]string) {
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			if attrs == nil {
				attrs = make(map[string]string, len(kv)/2)
			}
			attrs[kv[i]] = kv[i+1]
		}
	}
	return attrs
}
func makeSelector(ns, id string, attrs map[string]string) (agentsession.Selector, error) {
	sel := agentsession.Selector{Namespace: ns, ID: id, Attributes: attrs}
	if err := sel.Validate(); err != nil {
		return agentsession.Selector{}, fmt.Errorf("%w: %v", ErrInvalidBinding, err)
	}
	return sel, nil
}
func SessionKeyForAgentSession(key agentsession.Key) (string, error) {
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return "", fmt.Errorf("derive provider cache key: %w", err)
	}
	return deriveSessionKey("agent-session", canonical), nil
}
func deriveSessionKey(parts ...string) string {
	payload := make([]byte, 0, 256)
	for _, part := range parts {
		payload = append(binary.BigEndian.AppendUint32(payload, uint32(len(part))), part...)
	}
	digest := sha256.Sum256(payload)
	return "denova-" + hex.EncodeToString(digest[:16])
}
