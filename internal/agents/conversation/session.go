package conversation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	"denova/internal/agents/toolresult"
	"denova/internal/i18n"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

var ErrMissingAgentCycleIdentity = errors.New("session canonical write requires durable agent cycle identity")

type SessionConversation struct {
	session             *session.Session
	cfg                 *config.Config
	agentKind           string
	stableContextTitle  string
	stableContext       string
	dynamicContextTitle string
	dynamicContext      string
	lastContextSummary  string
	inputVisibility     agentrun.InputVisibility
	inputDisplayContent string

	cycleMu            sync.Mutex
	cycleIdentity      agentrun.CycleIdentity
	cycleCursor        session.ContextCursor
	pendingCommits     map[agentrun.DomainCommitStage]*session.DomainCommitIntent
	lastCommitReceipts map[agentrun.DomainCommitStage]*session.DomainCommitReceipt
	inputCommit        func() error
}

type SessionConversationOption func(*SessionConversation)

func WithSessionContextConfig(cfg *config.Config, agentKind string) SessionConversationOption {
	return func(c *SessionConversation) { c.cfg, c.agentKind = cfg, agentKind }
}
func WithSessionRuntimeContext(title, content string) SessionConversationOption {
	return func(c *SessionConversation) { c.dynamicContextTitle, c.dynamicContext = title, content }
}
func WithSessionStableRuntimeContext(title, content string) SessionConversationOption {
	return func(c *SessionConversation) { c.stableContextTitle, c.stableContext = title, content }
}

func NewSessionConversation(sess *session.Session, options ...SessionConversationOption) *SessionConversation {
	c := &SessionConversation{session: sess}
	for _, opt := range options {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
func NewSessionConversationForAgent(sess *session.Session, cfg *config.Config, agentKind string) *SessionConversation {
	return NewSessionConversation(sess, WithSessionContextConfig(cfg, agentKind))
}
func NewSessionConversationForAgentWithRuntimeContext(sess *session.Session, cfg *config.Config, agentKind, title, content string) *SessionConversation {
	return NewSessionConversation(sess, WithSessionContextConfig(cfg, agentKind), WithSessionRuntimeContext(title, content))
}
func NewSessionConversationForAgentWithRuntimeContexts(sess *session.Session, cfg *config.Config, agentKind, stableTitle, stableContent, dynamicTitle, dynamicContent string) *SessionConversation {
	return NewSessionConversation(sess, WithSessionContextConfig(cfg, agentKind), WithSessionStableRuntimeContext(stableTitle, stableContent), WithSessionRuntimeContext(dynamicTitle, dynamicContent))
}

func (c *SessionConversation) WithInputVisibility(v agentrun.InputVisibility) *SessionConversation {
	if c != nil {
		c.inputVisibility = v
	}
	return c
}
func (c *SessionConversation) WithInputDisplayContent(content string) *SessionConversation {
	if c != nil {
		c.inputDisplayContent = content
	}
	return c
}
func (c *SessionConversation) BindAgentKind(agentKind string) {
	if c == nil {
		return
	}
	c.cycleMu.Lock()
	c.agentKind = strings.TrimSpace(agentKind)
	c.cycleMu.Unlock()
}
func (c *SessionConversation) CanonicalSession() *session.Session {
	if c == nil {
		return nil
	}
	return c.session
}
func (c *SessionConversation) ResolveExplicitSkills(ctx context.Context, message string) ([]novaskills.Invocation, error) {
	if c == nil {
		return nil, nil
	}
	c.cycleMu.Lock()
	cfg, kind := c.cfg, c.agentKind
	c.cycleMu.Unlock()
	return novaskills.ResolveConfiguredInvocations(ctx, cfg, kind, message)
}
func (c *SessionConversation) ContextSourceSummary() string {
	if c == nil {
		return ""
	}
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	return c.lastContextSummary
}

func (c *SessionConversation) AppendAssistant(content string) error {
	return c.AppendAssistantWithMetadata(content, "", session.MessageMetadata{})
}

func (c *SessionConversation) AppendAssistantWithMetadata(content, _ string, metadata session.MessageMetadata) error {
	if c == nil || c.session == nil {
		return fmt.Errorf("会话不存在")
	}
	id := c.agentCycleIdentitySnapshot()
	if !agentrun.ValidCycleIdentity(id) {
		return ErrMissingAgentCycleIdentity
	}
	msg := agentschema.AssistantMessage(content, nil)
	msg.Extra = providers.ContinuationExtra(metadata.ProviderContinuation)
	intent, err := session.NewDomainCommitIntent(session.DomainCommitIdentity{
		CommandID: string(id.CommandID), OperationID: string(id.OperationID), Cycle: id.Cycle,
	}, msg, metadata)
	if err != nil {
		return err
	}
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	c.ensureCycleCommitMapsLocked()
	intent = intent.WithExpectedContextCursor(c.cycleCursor)
	if pending := c.pendingCommits[agentrun.DomainCommitOutput]; pending != nil && pending.Hash != intent.Hash {
		return fmt.Errorf("agent cycle staged multiple assistant payloads")
	}
	c.pendingCommits[agentrun.DomainCommitOutput] = &intent
	return nil
}

func (c *SessionConversation) CommitAgentCanonicalOutput(ctx context.Context, message *agentschema.Message, metadata session.MessageMetadata, checkpoint agentcanonical.CanonicalCheckpoint) (session.DomainCommitReceipt, error) {
	if c == nil || c.session == nil {
		return session.DomainCommitReceipt{}, fmt.Errorf("会话不存在")
	}
	if message == nil || message.Role != agentschema.Assistant || len(message.ToolCalls) != 0 {
		return session.DomainCommitReceipt{}, fmt.Errorf("canonical session output requires a final assistant message")
	}
	id := c.agentCycleIdentitySnapshot()
	if !agentrun.ValidCycleIdentity(id) {
		return session.DomainCommitReceipt{}, ErrMissingAgentCycleIdentity
	}
	intent, err := session.NewDomainCommitIntent(session.DomainCommitIdentity{
		CommandID: string(id.CommandID), OperationID: string(id.OperationID), Cycle: id.Cycle,
	}, message, metadata)
	if err != nil {
		return session.DomainCommitReceipt{}, err
	}
	c.cycleMu.Lock()
	intent = intent.WithExpectedContextCursor(c.cycleCursor)
	intent.Checkpoint = checkpoint
	c.cycleMu.Unlock()
	receipt, err := c.session.CommitDomainMessageContext(ctx, intent)
	if err != nil {
		return session.DomainCommitReceipt{}, err
	}
	c.cycleMu.Lock()
	c.cycleCursor = c.session.ContextCursor()
	c.ensureCycleCommitMapsLocked()
	c.lastCommitReceipts[agentrun.DomainCommitOutput] = &receipt
	c.cycleMu.Unlock()
	return receipt, nil
}

func (c *SessionConversation) BindAgentCycleIdentity(identity agentrun.CycleIdentity) {
	if c == nil {
		return
	}
	cursor := c.session.ContextCursor()
	c.cycleMu.Lock()
	c.cycleIdentity, c.cycleCursor, c.inputCommit = identity, cursor, nil
	c.pendingCommits = make(map[agentrun.DomainCommitStage]*session.DomainCommitIntent)
	c.lastCommitReceipts = make(map[agentrun.DomainCommitStage]*session.DomainCommitReceipt)
	c.cycleMu.Unlock()
}

func (c *SessionConversation) BindAgentCycleInputCommit(commit func() error) {
	if c == nil {
		return
	}
	c.cycleMu.Lock()
	c.inputCommit = commit
	c.cycleMu.Unlock()
}

func (c *SessionConversation) agentCycleIdentitySnapshot() agentrun.CycleIdentity {
	if c == nil {
		return agentrun.CycleIdentity{}
	}
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	return c.cycleIdentity
}

func (c *SessionConversation) PendingAgentCycleCommit(stage agentrun.DomainCommitStage) (agentrun.DomainCommitIntent, bool, error) {
	if c == nil {
		return agentrun.DomainCommitIntent{}, false, nil
	}
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	pending := c.pendingCommits[stage]
	if pending == nil {
		return agentrun.DomainCommitIntent{}, false, nil
	}
	return agentrun.DomainCommitIntent{Identity: c.cycleIdentity, Stage: stage, Hash: pending.Hash}, true, nil
}

func (c *SessionConversation) CommitAgentCycle(ctx context.Context, outcome agentrun.Outcome) error {
	return c.CommitAgentCycleStage(ctx, agentrun.DomainCommitOutput, outcome)
}

func (c *SessionConversation) CommitAgentCycleStage(_ context.Context, stage agentrun.DomainCommitStage, outcome agentrun.Outcome) error {
	if c == nil || c.session == nil {
		return nil
	}
	c.cycleMu.Lock()
	c.ensureCycleCommitMapsLocked()
	if (stage == agentrun.DomainCommitOutput && !agentrun.OutcomeMayCommitDomain(outcome)) || c.pendingCommits[stage] == nil {
		delete(c.pendingCommits, stage)
		delete(c.lastCommitReceipts, stage)
		c.cycleMu.Unlock()
		return nil
	}
	intent := *c.pendingCommits[stage]
	c.cycleMu.Unlock()
	receipt, err := c.session.CommitDomainMessage(intent)
	if err != nil {
		return err
	}
	cursor := c.session.ContextCursor()
	c.cycleMu.Lock()
	delete(c.pendingCommits, stage)
	c.lastCommitReceipts[stage] = &receipt
	c.cycleCursor = cursor
	c.cycleMu.Unlock()
	return nil
}

func (c *SessionConversation) LastAgentCycleCommitReceipt(stage agentrun.DomainCommitStage) (agentrun.DomainCommitReceipt, bool) {
	if c == nil {
		return agentrun.DomainCommitReceipt{}, false
	}
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	receipt := c.lastCommitReceipts[stage]
	if receipt == nil {
		return agentrun.DomainCommitReceipt{}, false
	}
	return agentrun.DomainCommitReceipt{
		Identity: c.cycleIdentity, Stage: stage, Hash: receipt.Hash, Revision: strconv.FormatUint(receipt.ContextRevision, 10),
	}, true
}

func (c *SessionConversation) ensureCycleCommitMapsLocked() {
	if c.pendingCommits == nil {
		c.pendingCommits = make(map[agentrun.DomainCommitStage]*session.DomainCommitIntent)
	}
	if c.lastCommitReceipts == nil {
		c.lastCommitReceipts = make(map[agentrun.DomainCommitStage]*session.DomainCommitReceipt)
	}
}

func (c *SessionConversation) AppendContextMessage(msg *agentschema.Message) error {
	if msg == nil || (msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0) {
		return nil
	}
	return c.AppendContextMessages(msg)
}

func (c *SessionConversation) AppendContextMessages(messages ...*agentschema.Message) error {
	if c == nil || c.session == nil {
		return fmt.Errorf("会话不存在")
	}
	if len(messages) == 0 {
		return nil
	}
	id := c.agentCycleIdentitySnapshot()
	if !agentrun.ValidCycleIdentity(id) {
		return ErrMissingAgentCycleIdentity
	}
	c.cycleMu.Lock()
	cursor := c.cycleCursor
	c.cycleMu.Unlock()
	if err := c.session.AppendContextMessagesAt(cursor, messages...); err != nil {
		return err
	}
	next := c.session.ContextCursor()
	c.cycleMu.Lock()
	c.cycleCursor = next
	c.cycleMu.Unlock()
	return nil
}

func (c *SessionConversation) ToolResultContextPolicy() toolresult.ContextPolicy {
	if c == nil {
		return toolresult.ContextPolicy{}
	}
	kind := strings.TrimSpace(c.agentKind)
	if kind == "" {
		kind = config.AgentKindIDE
	}
	return toolresult.ResolveContextPolicy(c.cfg, kind)
}

func (c *SessionConversation) ToolArtifactStore() agenttool.ToolArtifactBackend {
	if c == nil || c.session == nil {
		return nil
	}
	return c.session.ToolArtifactStore()
}
func (c *SessionConversation) AppendDisplayEvent(event session.DisplayEvent) error {
	if c == nil || c.session == nil {
		return fmt.Errorf("会话不存在")
	}
	return c.session.AppendDisplayEvent(event)
}
func (c *SessionConversation) RecordDisplayAsk(event session.DisplayEvent) error {
	if c == nil || c.session == nil {
		return fmt.Errorf("session does not exist")
	}
	return c.session.RecordDisplayAsk(event)
}
func (c *SessionConversation) MarkInterrupted(userMessage, assistantContent, reason string) error {
	if c == nil || c.session == nil {
		return fmt.Errorf("会话不存在")
	}
	return c.session.MarkInterrupted(userMessage, assistantContent, reason)
}
func (c *SessionConversation) PendingInterruption() *session.Interruption {
	if c == nil || c.session == nil {
		return nil
	}
	return c.session.PendingInterruption()
}
func (c *SessionConversation) ResolveInterruption(id string) error {
	if c == nil || c.session == nil {
		return fmt.Errorf("会话不存在")
	}
	return c.session.ResolveInterruption(id)
}

// Model context assembly and canonical transcript access.
type sessionModelContextCommitState struct {
	cursor            session.ContextCursor
	input             session.DomainCommitIntent
	durable           bool
	canonicalMessages []*agentschema.Message
	effectiveMessages []*agentschema.Message
}

func (c *SessionConversation) ModelContextBudget() agentcontext.Budget {
	if c == nil {
		return agentcontext.DefaultBudget()
	}
	return agentcontext.ContextBudgetForAgent(c.cfg, c.agentKind)
}

func (c *SessionConversation) AssembleModelContext(ctx context.Context, _ string, input agentcontext.ModelContextInput) (agentcontext.ModelContextResult, error) {
	if c == nil || c.session == nil {
		return agentcontext.ModelContextResult{}, fmt.Errorf("会话不存在")
	}
	if err := ctx.Err(); err != nil {
		return agentcontext.ModelContextResult{}, err
	}
	if err := c.session.RefreshCanonical(ctx); err != nil {
		return agentcontext.ModelContextResult{}, err
	}
	intent, err := c.acceptedInputDomainCommitIntent(input.UserMessage, input.Attachments, input.UserReferences)
	durable := err == nil
	if err != nil && !errors.Is(err, ErrMissingAgentCycleIdentity) {
		return agentcontext.ModelContextResult{}, err
	}
	var (
		snapshot     session.ContextSnapshot
		inputIndex   int
		materialized bool
	)
	if durable {
		snapshot, inputIndex, materialized, err = c.session.SnapshotContextForDomainCommit(intent.Identity, agentschema.User, intent.Hash)
		if err != nil {
			return agentcontext.ModelContextResult{}, err
		}
	} else {
		snapshot, err = c.session.SnapshotContext()
		if err != nil {
			return agentcontext.ModelContextResult{}, fmt.Errorf("snapshot session model context: %w", err)
		}
	}
	frags := append(append([]agentcontext.Fragment(nil), input.Fragments...), c.runtimeContextFragments()...)
	var canonicalMessages []*agentschema.Message
	if materialized {
		snapshot.EffectiveMessages = append([]*agentschema.Message(nil), snapshot.EffectiveMessages...)
		accepted := snapshot.EffectiveMessages[inputIndex].Clone()
		accepted.Content = input.UserMessage
		snapshot.EffectiveMessages[inputIndex] = accepted
		canonicalMessages = toolresult.ApplyContextPolicy(snapshot.EffectiveMessages, c.ToolResultContextPolicy())
	} else {
		history := toolresult.ApplyContextPolicy(append([]*agentschema.Message(nil), snapshot.EffectiveMessages...), c.ToolResultContextPolicy())
		canonicalMessages = append(history, agentschema.UserMessageWithAttachments(input.UserMessage, input.Attachments))
	}
	assembled, err := agentcontext.NewAssembler(input.Budget).Assemble(ctx, agentcontext.AssembleRequest{Messages: canonicalMessages, Fragments: frags})
	if err != nil {
		return agentcontext.ModelContextResult{}, err
	}
	for _, f := range assembled.Fragments {
		if f.Source == "workspace.runtime.stable" && f.Truncated {
			locale := ""
			if c.cfg != nil {
				locale = c.cfg.Language
			}
			slog.ErrorContext(ctx, "[lore] stable workspace context exceeds injection budget", "bytes", len(c.stableContext), "limit", f.Limit)
			return agentcontext.ModelContextResult{}, fmt.Errorf("%s", i18n.New(locale).T("lore.index.contextTooLarge", "limit", f.Limit))
		}
	}
	return agentcontext.ModelContextResult{
		Messages: assembled.Messages, Context: assembled,
		CommitState: sessionModelContextCommitState{
			cursor: snapshot.Cursor, input: intent, durable: durable,
			canonicalMessages: agentcontext.CloneMessages(canonicalMessages),
			effectiveMessages: agentcontext.CloneMessages(assembled.Messages),
		},
	}, nil
}

func (c *SessionConversation) CommitModelInput(ctx context.Context, _ string, assembled agentcontext.ModelContextResult) error {
	if c == nil || c.session == nil {
		return fmt.Errorf("会话不存在")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state, ok := assembled.CommitState.(sessionModelContextCommitState)
	if !ok {
		return fmt.Errorf("session model context is missing commit state")
	}
	if !state.durable {
		return ErrMissingAgentCycleIdentity
	}
	intent := state.input.WithExpectedContextCursor(state.cursor)
	c.cycleMu.Lock()
	c.ensureCycleCommitMapsLocked()
	c.pendingCommits[agentrun.DomainCommitInput] = &intent
	c.cycleCursor = state.cursor
	commitInput := c.inputCommit
	c.cycleMu.Unlock()
	var err error
	if commitInput != nil {
		err = commitInput()
	} else {
		err = c.CommitAgentCycleStage(context.Background(), agentrun.DomainCommitInput, agentrun.Outcome{Status: agentrun.OutcomeCompleted})
	}
	if err != nil {
		return err
	}
	c.rememberContextAssembly(assembled.Context)
	return nil
}

func (c *SessionConversation) MaterializeAgentCanonicalInput(ctx context.Context, message string, attachments []agentschema.Attachment, references []agentcontext.UserReference, checkpoint agentcanonical.CanonicalCheckpoint) (session.DomainCommitReceipt, error) {
	if c == nil || c.session == nil {
		return session.DomainCommitReceipt{}, fmt.Errorf("会话不存在")
	}
	if err := ctx.Err(); err != nil {
		return session.DomainCommitReceipt{}, err
	}
	intent, err := c.acceptedInputDomainCommitIntent(message, attachments, references)
	if err != nil {
		return session.DomainCommitReceipt{}, err
	}
	intent.Checkpoint = checkpoint
	receipt, err := c.session.CommitDomainMessageContext(ctx, intent)
	if err != nil {
		return session.DomainCommitReceipt{}, err
	}
	c.cycleMu.Lock()
	c.cycleCursor = c.session.ContextCursor()
	c.cycleMu.Unlock()
	return receipt, nil
}

func (c *SessionConversation) ApplyAgentPreparedContext(assembled agentcontext.ModelContextResult) error {
	if c == nil || c.session == nil {
		return fmt.Errorf("会话不存在")
	}
	state, ok := assembled.CommitState.(sessionModelContextCommitState)
	if !ok {
		return fmt.Errorf("session model context is missing commit state")
	}
	if !state.durable {
		return ErrMissingAgentCycleIdentity
	}
	c.cycleMu.Lock()
	c.cycleCursor = state.cursor
	c.cycleMu.Unlock()
	c.rememberContextAssembly(assembled.Context)
	return nil
}

func (c *SessionConversation) CommitAgentCanonicalContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (session.ContextBatchReceipt, error) {
	if c == nil || c.session == nil {
		return session.ContextBatchReceipt{}, fmt.Errorf("session conversation is unavailable")
	}
	id := c.agentCycleIdentitySnapshot()
	if !agentrun.ValidCycleIdentity(id) || req.Identity.CommandID != string(id.CommandID) || req.Identity.RunID != string(id.OperationID) || req.Identity.Cycle != id.Cycle {
		return session.ContextBatchReceipt{}, ErrMissingAgentCycleIdentity
	}
	msgs := make([]*agentschema.Message, len(req.Messages))
	for i := range req.Messages {
		msgs[i] = req.Messages[i].Clone()
	}
	c.cycleMu.Lock()
	cursor := c.cycleCursor
	c.cycleMu.Unlock()
	receipt, err := c.session.CommitContextBatch(ctx, cursor, session.DomainCommitIdentity{
		CommandID: req.Identity.CommandID, OperationID: req.Identity.RunID, Cycle: req.Identity.Cycle,
	}, req.Sequence, msgs, req.Checkpoint)
	if err != nil {
		return session.ContextBatchReceipt{}, err
	}
	c.cycleMu.Lock()
	c.cycleCursor = receipt.Cursor
	c.cycleMu.Unlock()
	return receipt, nil
}

func (c *SessionConversation) acceptedInputDomainCommitIntent(message string, attachments []agentschema.Attachment, refs []agentcontext.UserReference) (session.DomainCommitIntent, error) {
	id := c.agentCycleIdentitySnapshot()
	if !agentrun.ValidCycleIdentity(id) {
		return session.DomainCommitIntent{}, ErrMissingAgentCycleIdentity
	}
	userRefs := append([]agentcontext.UserReference(nil), refs...)
	return session.NewDomainCommitIntent(session.DomainCommitIdentity{
		CommandID: string(id.CommandID), OperationID: string(id.OperationID), Cycle: id.Cycle,
	}, agentschema.UserMessageWithAttachments(message, attachments), session.MessageMetadata{
		AgentKind: c.agentKind, UserReferences: userRefs, DisplayContent: c.inputDisplayContent,
		ContextOnly: c.inputVisibility == agentrun.InputModelOnly,
	})
}

func (c *SessionConversation) runtimeContextFragments() []agentcontext.Fragment {
	if c == nil {
		return nil
	}
	frags := make([]agentcontext.Fragment, 0, 2)
	if strings.TrimSpace(c.stableContext) != "" {
		title := strings.TrimSpace(c.stableContextTitle)
		if title == "" {
			title = "Stable Context"
		}
		frags = append(frags, agentcontext.Fragment{
			ID: "workspace_runtime_stable", Source: "workspace.runtime.stable", Title: title,
			Purpose: "provide cache-stable workspace sources for the current agent session",
			Content: c.stableContext, Placement: agentcontext.PlacementLeadingMessage, Included: true,
			Stability: agentschema.ContextStablePrefix,
			Note:      "source=workspace source projection; lifecycle=replaceable stable prefix; file bodies=on demand",
		})
	}
	if strings.TrimSpace(c.dynamicContext) != "" {
		title := strings.TrimSpace(c.dynamicContextTitle)
		if title == "" {
			title = "Current Turn Dynamic Context"
		}
		frags = append(frags, agentcontext.Fragment{
			ID: "workspace_runtime_dynamic", Source: "workspace.runtime.dynamic", Title: title,
			Purpose: "provide turn-scoped workspace sources for the current request",
			Content: c.dynamicContext, Placement: agentcontext.PlacementFinalUserPrefix, Included: true,
			Note: "source=workspace source projection; placement=final user prefix; file bodies=on demand",
		})
	}
	return frags
}

func (c *SessionConversation) rememberContextAssembly(result agentcontext.Result) {
	if c == nil {
		return
	}
	sources := make([]agentcontext.Source, len(result.Fragments))
	for i, f := range result.Fragments {
		sources[i] = agentcontext.Source{
			Source: f.Source, Title: f.Title, Purpose: f.Purpose, Content: f.Content,
			Placement: f.Placement, Limit: f.Limit, Included: f.Included, Truncated: f.Truncated, Note: f.Note,
		}
	}
	c.cycleMu.Lock()
	c.lastContextSummary = agentcontext.SourceSummary(sources, agentcontext.DefaultAuditPreviewChars)
	c.cycleMu.Unlock()
}

func (c *SessionConversation) CanonicalHistoryHead(ctx context.Context) (agentcanonical.CanonicalHistoryHead, error) {
	return c.session.CanonicalHistoryHead(ctx)
}

func (c *SessionConversation) CanonicalMessages(ctx context.Context) ([]*agentschema.Message, error) {
	if c == nil || c.session == nil {
		return nil, fmt.Errorf("session canonical transcript is unavailable")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return c.session.ReadCanonicalMessages(ctx)
}

func (c *SessionConversation) VisitCanonicalMessages(ctx context.Context, visit func(*agentschema.Message) error) error {
	return c.session.VisitCanonicalMessages(ctx, visit)
}

func (c *SessionConversation) ReadCanonicalWindow(ctx context.Context, count int, archive *agenthistory.HistoryArchive) ([]*agentschema.Message, error) {
	return c.session.ReadCanonicalWindow(ctx, count, archive)
}
