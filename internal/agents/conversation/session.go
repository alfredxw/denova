package conversation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

var (
	ErrMissingAgentCycleIdentity = errors.New("session canonical write requires durable agent cycle identity")
	errSessionUnavailable        = errors.New("session does not exist")
)

type SessionConversation struct {
	*session.Session
	cfg                                                               *config.Config
	agentKind, stableContextTitle, stableContext, dynamicContextTitle string
	dynamicContext, lastContextSummary, inputDisplayContent           string
	inputVisibility                                                   agentrun.InputVisibility

	cycleMu            sync.Mutex
	cycleIdentity      agentrun.CycleIdentity
	cycleCursor        session.ContextCursor
	pendingCommits     map[agentrun.DomainCommitStage]*session.DomainCommitIntent
	lastCommitReceipts map[agentrun.DomainCommitStage]*session.DomainCommitReceipt
}

func NewSessionConversation(sess *session.Session) *SessionConversation {
	return &SessionConversation{Session: sess}
}
func NewSessionConversationForAgent(sess *session.Session, cfg *config.Config, agentKind string) *SessionConversation {
	return &SessionConversation{Session: sess, cfg: cfg, agentKind: agentKind}
}
func NewSessionConversationForAgentWithRuntimeContexts(sess *session.Session, cfg *config.Config, agentKind, stableTitle, stableContent, dynamicTitle, dynamicContent string) *SessionConversation {
	return &SessionConversation{Session: sess, cfg: cfg, agentKind: agentKind, stableContextTitle: stableTitle, stableContext: stableContent, dynamicContextTitle: dynamicTitle, dynamicContext: dynamicContent}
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
func (c *SessionConversation) BindAgentKind(k string) {
	c.locked(func() { c.agentKind = strings.TrimSpace(k) })
}
func (c *SessionConversation) CanonicalSession() *session.Session {
	if c == nil {
		return nil
	}
	return c.Session
}
func (c *SessionConversation) ContextSourceSummary() (out string) {
	c.locked(func() { out = c.lastContextSummary })
	return out
}
func (c *SessionConversation) ResolveExplicitSkills(ctx context.Context, message string) ([]novaskills.Invocation, error) {
	if c == nil {
		return nil, nil
	}
	var cfg *config.Config
	var kind string
	c.locked(func() { cfg, kind = c.cfg, c.agentKind })
	return novaskills.ResolveConfiguredInvocations(ctx, cfg, kind, message)
}
func (c *SessionConversation) CanonicalMessages(ctx context.Context) ([]*agentschema.Message, error) {
	if err := c.checkReady(nil); err != nil {
		return nil, err
	}
	return c.ReadCanonicalMessages(ctx)
}
func (c *SessionConversation) ToolResultContextPolicy() toolresult.ContextPolicy {
	if c == nil {
		return toolresult.ContextPolicy{}
	}
	return toolresult.ResolveContextPolicy(c.cfg, cmp.Or(strings.TrimSpace(c.agentKind), config.AgentKindIDE))
}
func (c *SessionConversation) ModelContextBudget() agentcontext.Budget {
	if c == nil {
		return agentcontext.DefaultBudget()
	}
	return agentcontext.ContextBudgetForAgent(c.cfg, c.agentKind)
}

func (c *SessionConversation) checkReady(ctx context.Context) error {
	if c == nil || c.Session == nil {
		return errSessionUnavailable
	}
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}
func (c *SessionConversation) locked(fn func()) {
	if c != nil {
		c.cycleMu.Lock()
		defer c.cycleMu.Unlock()
		fn()
	}
}
func (c *SessionConversation) domainIdentity() (id session.DomainCommitIdentity, cur session.ContextCursor, err error) {
	var cid agentrun.CycleIdentity
	c.locked(func() { cid, cur = c.cycleIdentity, c.cycleCursor })
	if !agentrun.ValidCycleIdentity(cid) {
		return id, cur, ErrMissingAgentCycleIdentity
	}
	return session.DomainCommitIdentity{CommandID: string(cid.CommandID), OperationID: string(cid.OperationID), Cycle: cid.Cycle}, cur, nil
}
func (c *SessionConversation) newIntent(msg *agentschema.Message, meta session.MessageMetadata) (intent session.DomainCommitIntent, cur session.ContextCursor, err error) {
	id, cur, err := c.domainIdentity()
	if err == nil {
		intent, err = session.NewDomainCommitIntent(id, msg, meta)
	}
	return intent, cur, err
}
func (c *SessionConversation) recordReceipt(stage agentrun.DomainCommitStage, receipt *session.DomainCommitReceipt) {
	cur := c.ContextCursor()
	c.locked(func() {
		c.cycleCursor = cur
		if stage == "" {
			return
		}
		delete(c.pendingCommits, stage)
		if receipt != nil {
			if c.lastCommitReceipts == nil {
				c.lastCommitReceipts = map[agentrun.DomainCommitStage]*session.DomainCommitReceipt{}
			}
			c.lastCommitReceipts[stage] = receipt
		}
	})
}

func (c *SessionConversation) AppendAssistant(content string) error {
	return c.AppendAssistantWithMetadata(content, "", session.MessageMetadata{})
}
func (c *SessionConversation) AppendAssistantWithMetadata(content, _ string, metadata session.MessageMetadata) (err error) {
	if err = c.checkReady(nil); err != nil {
		return err
	}
	msg := agentschema.AssistantMessage(content, nil)
	msg.Extra = providers.ContinuationExtra(metadata.ProviderContinuation)
	intent, _, err := c.newIntent(msg, metadata)
	if err != nil {
		return err
	}
	c.locked(func() {
		if c.pendingCommits == nil {
			c.pendingCommits = map[agentrun.DomainCommitStage]*session.DomainCommitIntent{}
		}
		intent = intent.WithExpectedContextCursor(c.cycleCursor)
		if p := c.pendingCommits[agentrun.DomainCommitOutput]; p != nil && p.Hash != intent.Hash {
			err = errors.New("agent cycle staged multiple assistant payloads")
			return
		}
		c.pendingCommits[agentrun.DomainCommitOutput] = &intent
	})
	return err
}

func (c *SessionConversation) commitCanonical(ctx context.Context, intent session.DomainCommitIntent, checkpoint agentcanonical.CanonicalCheckpoint, stage agentrun.DomainCommitStage) (session.DomainCommitReceipt, error) {
	intent.Checkpoint = checkpoint
	receipt, err := c.CommitDomainMessageContext(ctx, intent)
	if err == nil {
		c.recordReceipt(stage, &receipt)
	}
	return receipt, err
}
func (c *SessionConversation) CommitAgentCanonicalOutput(ctx context.Context, message *agentschema.Message, metadata session.MessageMetadata, checkpoint agentcanonical.CanonicalCheckpoint) (r session.DomainCommitReceipt, err error) {
	if err = c.checkReady(nil); err != nil {
		return r, err
	}
	if message == nil || message.Role != agentschema.Assistant || len(message.ToolCalls) != 0 {
		return r, errors.New("canonical session output requires a final assistant message")
	}
	if intent, cur, err := c.newIntent(message, metadata); err != nil {
		return r, err
	} else {
		return c.commitCanonical(ctx, intent.WithExpectedContextCursor(cur), checkpoint, agentrun.DomainCommitOutput)
	}
}

func (c *SessionConversation) BindAgentCycleIdentity(identity agentrun.CycleIdentity) {
	if c != nil {
		cur := c.ContextCursor()
		c.locked(func() {
			c.cycleIdentity, c.cycleCursor, c.pendingCommits, c.lastCommitReceipts = identity, cur, nil, nil
		})
	}
}
func (c *SessionConversation) PendingAgentCycleCommit(stage agentrun.DomainCommitStage) (intent agentrun.DomainCommitIntent, ok bool, err error) {
	c.locked(func() {
		if p := c.pendingCommits[stage]; p != nil {
			intent, ok = agentrun.DomainCommitIntent{Identity: c.cycleIdentity, Stage: stage, Hash: p.Hash}, true
		}
	})
	return intent, ok, nil
}
func (c *SessionConversation) CommitAgentCycle(ctx context.Context, outcome agentrun.Outcome) error {
	return c.CommitAgentCycleStage(ctx, agentrun.DomainCommitOutput, outcome)
}
func (c *SessionConversation) CommitAgentCycleStage(_ context.Context, stage agentrun.DomainCommitStage, outcome agentrun.Outcome) error {
	if c.checkReady(nil) != nil {
		return nil
	}
	var intent session.DomainCommitIntent
	var commit bool
	c.locked(func() {
		if p := c.pendingCommits[stage]; p != nil && (stage != agentrun.DomainCommitOutput || agentrun.OutcomeMayCommitDomain(outcome)) {
			intent, commit = *p, true
			return
		}
		delete(c.pendingCommits, stage)
		delete(c.lastCommitReceipts, stage)
	})
	if !commit {
		return nil
	}
	_, err := c.commitCanonical(context.Background(), intent, nil, stage)
	return err
}
func (c *SessionConversation) LastAgentCycleCommitReceipt(stage agentrun.DomainCommitStage) (out agentrun.DomainCommitReceipt, ok bool) {
	c.locked(func() {
		if r := c.lastCommitReceipts[stage]; r != nil {
			out, ok = agentrun.DomainCommitReceipt{Identity: c.cycleIdentity, Stage: stage, Hash: r.Hash, Revision: strconv.FormatUint(r.ContextRevision, 10)}, true
		}
	})
	return out, ok
}

func (c *SessionConversation) AppendContextMessage(msg *agentschema.Message) error {
	if msg == nil || (msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0) {
		return nil
	}
	return c.AppendContextMessages(msg)
}
func (c *SessionConversation) AppendContextMessages(messages ...*agentschema.Message) error {
	if err := c.checkReady(nil); err != nil || len(messages) == 0 {
		return err
	}
	if _, cur, err := c.domainIdentity(); err != nil {
		return err
	} else if err = c.AppendContextMessagesAt(cur, messages...); err != nil {
		return err
	}
	c.recordReceipt("", nil)
	return nil
}

type sessionModelContextCommitState struct {
	cursor  session.ContextCursor
	input   session.DomainCommitIntent
	durable bool
}

func (c *SessionConversation) AssembleModelContext(ctx context.Context, _ string, input agentcontext.ModelContextInput) (res agentcontext.ModelContextResult, err error) {
	if err = c.checkReady(ctx); err != nil {
		return res, err
	}
	if err = c.RefreshCanonical(ctx); err != nil {
		return res, err
	}
	intent, err := c.acceptedInputIntent(input.UserMessage, input.Attachments, input.UserReferences)
	durable := err == nil
	if err != nil && !errors.Is(err, ErrMissingAgentCycleIdentity) {
		return res, err
	}
	var snap session.ContextSnapshot
	var idx int
	var materialized bool
	if durable {
		snap, idx, materialized, err = c.SnapshotContextForDomainCommit(intent.Identity, agentschema.User, intent.Hash)
	} else {
		snap, err = c.SnapshotContext()
	}
	if err != nil {
		return res, err
	}
	msgs := slices.Clone(snap.EffectiveMessages)
	if materialized {
		accepted := msgs[idx].Clone()
		accepted.Content = input.UserMessage
		msgs[idx] = accepted
	}
	msgs = toolresult.ApplyContextPolicy(msgs, c.ToolResultContextPolicy())
	if !materialized {
		msgs = append(msgs, agentschema.UserMessageWithAttachments(input.UserMessage, input.Attachments))
	}
	assembled, err := agentcontext.NewAssembler(input.Budget).Assemble(ctx, agentcontext.AssembleRequest{
		Messages: msgs, Fragments: append(slices.Clone(input.Fragments), c.runtimeContextFragments()...),
	})
	if err != nil {
		return res, err
	}
	for _, f := range assembled.Fragments {
		if f.Source == "workspace.runtime.stable" && f.Truncated {
			locale := ""
			if c.cfg != nil {
				locale = c.cfg.Language
			}
			slog.ErrorContext(ctx, "[lore] stable workspace context exceeds injection budget", "bytes", len(c.stableContext), "limit", f.Limit)
			return res, fmt.Errorf("%s", i18n.New(locale).T("lore.index.contextTooLarge", "limit", f.Limit))
		}
	}
	return agentcontext.ModelContextResult{Messages: assembled.Messages, Context: assembled, CommitState: sessionModelContextCommitState{snap.Cursor, intent, durable}}, nil
}

func (c *SessionConversation) extractCommitState(ctx context.Context, assembled agentcontext.ModelContextResult) (state sessionModelContextCommitState, err error) {
	if err = c.checkReady(ctx); err != nil {
		return state, err
	}
	state, ok := assembled.CommitState.(sessionModelContextCommitState)
	if !ok {
		return state, errors.New("session model context is missing commit state")
	}
	if !state.durable {
		return state, ErrMissingAgentCycleIdentity
	}
	return state, nil
}
func (c *SessionConversation) CommitModelInput(ctx context.Context, _ string, assembled agentcontext.ModelContextResult) error {
	state, err := c.extractCommitState(ctx, assembled)
	if err == nil {
		if _, err = c.commitCanonical(context.Background(), state.input.WithExpectedContextCursor(state.cursor), nil, agentrun.DomainCommitInput); err == nil {
			c.rememberContextAssembly(assembled.Context)
		}
	}
	return err
}
func (c *SessionConversation) MaterializeAgentCanonicalInput(ctx context.Context, message string, attachments []agentschema.Attachment, references []agentcontext.UserReference, checkpoint agentcanonical.CanonicalCheckpoint) (r session.DomainCommitReceipt, err error) {
	if err = c.checkReady(ctx); err != nil {
		return r, err
	}
	if intent, err := c.acceptedInputIntent(message, attachments, references); err != nil {
		return r, err
	} else {
		return c.commitCanonical(ctx, intent, checkpoint, "")
	}
}
func (c *SessionConversation) ApplyAgentPreparedContext(assembled agentcontext.ModelContextResult) error {
	state, err := c.extractCommitState(nil, assembled)
	if err == nil {
		c.locked(func() { c.cycleCursor = state.cursor })
		c.rememberContextAssembly(assembled.Context)
	}
	return err
}
func (c *SessionConversation) CommitAgentCanonicalContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (r session.ContextBatchReceipt, err error) {
	if err = c.checkReady(nil); err != nil {
		return r, err
	}
	id, cur, err := c.domainIdentity()
	if err != nil || req.Identity.CommandID != id.CommandID || req.Identity.RunID != id.OperationID || req.Identity.Cycle != id.Cycle {
		return r, ErrMissingAgentCycleIdentity
	}
	msgs := make([]*agentschema.Message, len(req.Messages))
	for i := range req.Messages {
		msgs[i] = req.Messages[i].Clone()
	}
	if r, err = c.CommitContextBatch(ctx, cur, id, req.Sequence, msgs, req.Checkpoint); err == nil {
		c.locked(func() { c.cycleCursor = r.Cursor })
	}
	return r, err
}

func (c *SessionConversation) acceptedInputIntent(message string, attachments []agentschema.Attachment, refs []agentcontext.UserReference) (session.DomainCommitIntent, error) {
	intent, _, err := c.newIntent(agentschema.UserMessageWithAttachments(message, attachments), session.MessageMetadata{
		AgentKind: c.agentKind, UserReferences: slices.Clone(refs),
		DisplayContent: c.inputDisplayContent, ContextOnly: c.inputVisibility == agentrun.InputModelOnly,
	})
	return intent, err
}
func (c *SessionConversation) runtimeContextFragments() (frags []agentcontext.Fragment) {
	add := func(id, source, defTitle, title, purpose, content, note string, placement agentcontext.Placement, stability agentschema.ContextStability) {
		if strings.TrimSpace(content) != "" {
			frags = append(frags, agentcontext.Fragment{ID: id, Source: source, Title: cmp.Or(strings.TrimSpace(title), defTitle), Purpose: purpose, Content: content, Placement: placement, Included: true, Stability: stability, Note: note})
		}
	}
	add("workspace_runtime_stable", "workspace.runtime.stable", "Stable Context", c.stableContextTitle, "provide cache-stable workspace sources for the current agent session", c.stableContext, "source=workspace source projection; lifecycle=replaceable stable prefix; file bodies=on demand", agentcontext.PlacementLeadingMessage, agentschema.ContextStablePrefix)
	add("workspace_runtime_dynamic", "workspace.runtime.dynamic", "Current Turn Dynamic Context", c.dynamicContextTitle, "provide turn-scoped workspace sources for the current request", c.dynamicContext, "source=workspace source projection; placement=final user prefix; file bodies=on demand", agentcontext.PlacementFinalUserPrefix, "")
	return frags
}
func (c *SessionConversation) rememberContextAssembly(result agentcontext.Result) {
	sources := make([]agentcontext.Source, len(result.Fragments))
	for i, f := range result.Fragments {
		sources[i] = agentcontext.Source{Source: f.Source, Title: f.Title, Purpose: f.Purpose, Content: f.Content, Placement: f.Placement, Limit: f.Limit, Included: f.Included, Truncated: f.Truncated, Note: f.Note}
	}
	c.locked(func() {
		c.lastContextSummary = agentcontext.SourceSummary(sources, agentcontext.DefaultAuditPreviewChars)
	})
}
