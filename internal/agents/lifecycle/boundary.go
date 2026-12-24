package lifecycle

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentcontext "denova/internal/agents/context"
	agentconversation "denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/book"

	sdkcontext "github.com/alfredxw/denova/agent/context"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const minimumDenovaContextHardLimit = sdkcontext.DefaultLifecycleHardLimit

type (
	// ConversationCommitter keeps product persistence outside the reusable Agent package.
	ConversationCommitter interface {
		MaterializeInput(context.Context, agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error)
		ApplyPreparedContext(context.Context, agentchat.AgentContextPreparation) error
		CommitOutput(context.Context, agentchat.AgentContextPreparation, agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error)
	}
	ConversationContextCommitter interface {
		CommitContext(context.Context, agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error)
	}
	ConversationCommitterProvider interface {
		NewAgentConversationCommitter(agentrun.Options) (ConversationCommitter, error)
	}
	ConversationBoundaryConfig struct {
		Conversation       agentchat.Conversation
		BookService        *book.Service
		Request            agentchat.ChatRequest
		Options            agentrun.Options
		ContextIdentity    agentschema.CapabilityIdentity
		CanonicalIdentity  agentschema.CapabilityIdentity
		Committer          ConversationCommitter
		OnPrepared         func(agentchat.AgentContextPreparation)
		BeforeCommitOutput func(context.Context) error
		ProjectOutput      func(agentcanonical.OutputCommitRequest) (*agentschema.Message, *agentcanonical.OutputProjection)
	}
	ConversationBoundary struct {
		cfg             ConversationBoundaryConfig
		mu              sync.Mutex
		prepared        *agentchat.AgentContextPreparation
		run             agentschema.RunView
		contextRevision string
	}
	conversationBoundaryContext          struct{ b *ConversationBoundary }
	conversationBoundaryCanonical        struct{ b *ConversationBoundary }
	conversationBoundaryCanonicalContext struct{ conversationBoundaryCanonical }
	projectInstructionsContextSource     struct {
		files    *book.Service
		limit    int
		identity agentschema.CapabilityIdentity
	}
	// SessionOutputCommit carries the projected canonical message and metadata for a session commit.
	SessionOutputCommit struct {
		Message    *agentschema.Message
		Metadata   session.MessageMetadata
		Transcript *agentcanonical.OutputProjection
	}
	SessionCommitterConfig struct {
		Conversation      *agentconversation.SessionConversation
		Session           *session.Session
		Options           agentrun.Options
		Request           agentchat.ChatRequest
		ProjectOutput     func(context.Context, agentchat.AgentContextPreparation, agentcanonical.OutputCommitRequest, session.MessageMetadata) (SessionOutputCommit, error)
		InputEffect       agentrun.InputCommitEffect
		OnOutputCommitted func(messageID, runID string, cycle int)
	}
	sessionConversationCommitter struct {
		cfg            SessionCommitterConfig
		mu             sync.Mutex
		inputCallbacks map[string]bool
	}
)

func commitRun(id agentcanonical.CommitIdentity) agentschema.RunView {
	return agentschema.RunView{ID: id.RunID, CommandID: id.CommandID, Cycle: id.Cycle}
}

func NewConversationBoundary(cfg ConversationBoundaryConfig) (*ConversationBoundary, error) {
	if cfg.Conversation == nil || cfg.Committer == nil ||
		cfg.ContextIdentity.Kind == "" || cfg.ContextIdentity.Version == 0 ||
		cfg.CanonicalIdentity.Kind == "" || cfg.CanonicalIdentity.Version == 0 {
		return nil, errors.New("Denova Conversation Boundary requires conversation, committer, and stable Context/Canonical identities")
	}
	cfg.Request = agentchat.CaptureChatRequestCallerInput(cfg.Request)
	return &ConversationBoundary{cfg: cfg}, nil
}

func (b *ConversationBoundary) ContextSource() sdkcontext.ContextSource {
	return conversationBoundaryContext{b}
}

func (b *ConversationBoundary) CanonicalAdapter() agentcanonical.CanonicalAdapter {
	base := conversationBoundaryCanonical{b}
	if _, ok := b.cfg.Committer.(ConversationContextCommitter); ok {
		return conversationBoundaryCanonicalContext{base}
	}
	return base
}

func (s conversationBoundaryContext) Identity() agentschema.CapabilityIdentity {
	return s.b.cfg.ContextIdentity
}

func (s conversationBoundaryContext) Materialize(ctx context.Context, req sdkcontext.ContextRequest) ([]agentschema.ContextFragment, error) {
	if binder, ok := s.b.cfg.Conversation.(interface {
		BindAgentCompaction(*agentcompaction.CompactionState) error
	}); ok && binder != nil {
		if err := binder.BindAgentCompaction(req.Compaction); err != nil {
			return nil, err
		}
	}
	rev := "none"
	if req.Compaction != nil {
		rev = fmt.Sprintf("%s:%d", req.Compaction.ID, req.Compaction.Revision)
	}
	prepared, err := s.b.prepare(ctx, req.Run, rev)
	if err != nil {
		return nil, err
	}
	return projectConversationContext(prepared, req, agentcontext.ModelContextBudgetFor(s.b.cfg.Conversation))
}

func (a conversationBoundaryCanonical) Identity() agentschema.CapabilityIdentity {
	return a.b.cfg.CanonicalIdentity
}

func (a conversationBoundaryCanonical) MaterializeInput(ctx context.Context, req agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
	if err := a.b.beginCommit(req.Identity, agentcanonical.CommitInput); err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	return a.b.cfg.Committer.MaterializeInput(ctx, req)
}

func (a conversationBoundaryCanonical) PendingOutput(ctx context.Context, id agentcanonical.CommitIdentity) (*agentschema.Message, error) {
	if err := a.b.bindCycle(commitRun(id)); err != nil {
		return nil, err
	}
	if src, ok := a.b.cfg.Conversation.(agentcanonical.CanonicalPreparedOutput); ok {
		return src.PendingOutput(ctx, id)
	}
	return nil, nil
}

func (a conversationBoundaryCanonicalContext) CommitContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error) {
	if err := errors.Join(a.b.beginCommit(req.Identity, agentcanonical.CommitContext), agentcanonical.ValidateContextCommit(req)); err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	if committer, ok := a.b.cfg.Committer.(ConversationContextCommitter); ok {
		return committer.CommitContext(ctx, req)
	}
	return agentcanonical.CommitReceipt{}, agentschema.ErrCapabilityUnsupported
}

func (a conversationBoundaryCanonical) CommitOutput(ctx context.Context, req agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	if err := a.b.beginCommit(req.Identity, agentcanonical.CommitOutput); err != nil {
		return agentcanonical.OutputCommitReceipt{}, err
	}
	prepared, err := a.b.prepareOutput(commitRun(req.Identity))
	if err != nil {
		return agentcanonical.OutputCommitReceipt{}, err
	}
	var transcript *agentcanonical.OutputProjection
	if a.b.cfg.ProjectOutput != nil {
		msg, projected := a.b.cfg.ProjectOutput(req)
		if msg == nil {
			return agentcanonical.OutputCommitReceipt{}, errors.New("Denova Conversation Boundary output projector returned no canonical message")
		}
		req.Message, transcript = *msg, projected
	}
	if a.b.cfg.BeforeCommitOutput != nil {
		if err := a.b.cfg.BeforeCommitOutput(ctx); err != nil {
			return agentcanonical.OutputCommitReceipt{}, err
		}
	}
	receipt, err := a.b.cfg.Committer.CommitOutput(ctx, prepared, req)
	if err == nil && receipt.Transcript == nil {
		receipt.Transcript = transcript
	}
	return receipt, err
}

func (b *ConversationBoundary) beginCommit(id agentcanonical.CommitIdentity, stage agentcanonical.CommitStage) error {
	if id.Stage != stage {
		return fmt.Errorf("Denova Conversation Boundary expected %s commit, got %s", stage, id.Stage)
	}
	return b.bindCycle(commitRun(id))
}

func (b *ConversationBoundary) bindCycle(run agentschema.RunView) error {
	id := agentrun.CycleIdentity{CommandID: agentrun.CommandID(run.CommandID), OperationID: agentrun.OperationID(run.ID), Cycle: run.Cycle}
	if !agentrun.ValidCycleIdentity(id) {
		return errors.New("Denova Conversation Boundary requires an exact Agent cycle identity")
	}
	if binder, ok := b.cfg.Conversation.(agentrun.CycleIdentityBinder); ok {
		binder.BindAgentCycleIdentity(id)
	}
	if binder, ok := b.cfg.Conversation.(agentrun.AgentKindBinder); ok {
		binder.BindAgentKind(b.cfg.Options.AgentKind)
	}
	return nil
}

func (b *ConversationBoundary) reuseError(run agentschema.RunView) error {
	if b.prepared != nil && (b.run.ID != run.ID || b.run.CommandID != run.CommandID || b.run.Cycle != run.Cycle) {
		return errors.New("Denova Conversation Boundary was reused across Agent cycles")
	}
	return nil
}

func (b *ConversationBoundary) prepareOutput(run agentschema.RunView) (agentchat.AgentContextPreparation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.reuseError(run); err != nil {
		return agentchat.AgentContextPreparation{}, err
	}
	if b.prepared != nil {
		return *b.prepared, nil
	}
	interruption, err := agentchat.ResolveRequestedInterruption(b.cfg.Request, b.cfg.Conversation.PendingInterruption())
	return agentchat.AgentContextPreparation{OriginalMessage: b.cfg.Request.Message, ResumeInterruption: interruption}, err
}

func (b *ConversationBoundary) prepare(ctx context.Context, run agentschema.RunView, rev string) (agentchat.AgentContextPreparation, error) {
	if b == nil || b.cfg.Conversation == nil {
		return agentchat.AgentContextPreparation{}, errors.New("Denova Conversation Boundary is unavailable")
	}
	if err := b.bindCycle(run); err != nil {
		return agentchat.AgentContextPreparation{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.reuseError(run); err != nil {
		return agentchat.AgentContextPreparation{}, err
	}
	if b.prepared != nil && (rev == "" || b.contextRevision == rev) {
		return *b.prepared, nil
	}
	prepared, err := agentchat.PrepareAgentContext(ctx, b.cfg.Conversation, b.cfg.Request, b.cfg.BookService, b.cfg.Options.Workspace, run.StartedAt)
	if err != nil {
		return agentchat.AgentContextPreparation{}, err
	}
	if !agentexecution.IsInspection(ctx) {
		if err := b.cfg.Committer.ApplyPreparedContext(ctx, prepared); err != nil {
			return agentchat.AgentContextPreparation{}, fmt.Errorf("apply prepared Denova context: %w", err)
		}
		if b.cfg.OnPrepared != nil {
			b.cfg.OnPrepared(prepared)
		}
	}
	b.prepared, b.run, b.contextRevision = &prepared, run, rev
	return prepared, nil
}

func projectConversationContext(prepared agentchat.AgentContextPreparation, req sdkcontext.ContextRequest, budget agentcontext.Budget) ([]agentschema.ContextFragment, error) {
	var modelUser *agentschema.Message
	for i := len(prepared.ModelContext.Messages) - 1; i >= 0; i-- {
		if m := prepared.ModelContext.Messages[i]; m != nil && m.Role == agentschema.User && !sdkcontext.IsContextStateMessage(m) && m.TaskCompletion == nil {
			modelUser = m.Clone()
			break
		}
	}
	if modelUser == nil {
		return nil, errors.New("Denova context assembly produced no final user message")
	}
	frags, err := sdkcontext.ExportLifecycleFragments(prepared.ModelContext.Context)
	if err != nil {
		return nil, fmt.Errorf("export Denova model context to Agent lifecycle: %w", err)
	}
	return append(frags, agentschema.ContextFragment{
		Source: "denova.turn.context", Purpose: "preserve the exact localized Denova turn assembly",
		Resource: cmp.Or(req.Run.CommandID, req.Run.ID, "turn"), Revision: req.Run.ID,
		Stability: agentschema.ContextTurn, Placement: agentschema.ContextFinalUserMessage,
		Rendering: agentschema.ContextRenderVerbatim, Content: modelUser.Content,
		HardLimit: max(minimumDenovaContextHardLimit, budget.MaxTotalBytes+len(req.Input.Text)+minimumDenovaContextHardLimit, len(modelUser.Content)),
	}), nil
}

var projectInstructionDefs = [...]struct{ resource, heading, source, purpose string }{
	{book.AgentInstructionsFileName, "# Project instructions", "workspace AGENTS.md", "apply stable workspace-level project and workflow instructions"},
	{book.CreatorFileName, book.CreatorInstructionsHeading, "workspace CREATOR.md", "apply stable workspace-level creative instructions"},
}

func NewProjectInstructionsContextSource(cfg *config.Config, agentKind string, state *book.State) (sdkcontext.ContextSource, error) {
	if state == nil {
		return nil, nil
	}
	if agentKind = strings.TrimSpace(agentKind); agentKind == "" {
		return nil, errors.New("project instruction context requires an Agent kind")
	}
	projectID := ""
	if cfg != nil {
		projectID = strings.TrimSpace(cfg.ProjectID)
	}
	limit := config.ResolveAgentContext(cfg, agentKind).MaxFragmentBytes
	encoded, _ := json.Marshal([]any{agentKind, projectID, book.AgentInstructionsFileName, book.CreatorFileName, limit})
	return projectInstructionsContextSource{
		files:    book.NewService(strings.TrimSpace(state.Workspace())),
		limit:    limit,
		identity: agentschema.CapabilityIdentity{Kind: "denova.project_instructions.context", Version: 3, ConfigHash: fmt.Sprintf("%x", sha256.Sum256(encoded))},
	}, nil
}

func StandingProjectInstructions(f agentschema.ContextFragment) bool {
	return f.Stability == agentschema.ContextStablePrefix && f.Placement == agentschema.ContextLeadingMessage &&
		(f.Resource == book.AgentInstructionsFileName || f.Resource == book.CreatorFileName)
}

func (s projectInstructionsContextSource) Identity() agentschema.CapabilityIdentity {
	return s.identity
}

func (s projectInstructionsContextSource) Materialize(context.Context, sdkcontext.ContextRequest) ([]agentschema.ContextFragment, error) {
	frags := make([]agentschema.ContextFragment, 0, len(projectInstructionDefs))
	for _, def := range projectInstructionDefs {
		raw, err := s.files.ReadFile(def.resource)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read project instruction %s: %w", def.resource, err)
		}
		body := strings.TrimSpace(raw)
		if body == "" {
			continue
		}
		content := book.ProjectInstructionsContent(def.heading, body)
		if len(content) > s.limit {
			return nil, fmt.Errorf("%s exceeds the %d-byte project instruction limit", def.resource, s.limit)
		}
		frags = append(frags, agentschema.ContextFragment{
			Source: def.source, Purpose: def.purpose, Resource: def.resource,
			Revision: fmt.Sprintf("%x", sha256.Sum256([]byte(body))), Stability: agentschema.ContextStablePrefix,
			Placement: agentschema.ContextLeadingMessage, Rendering: agentschema.ContextRenderVerbatim,
			Role: agentschema.User, Content: content, HardLimit: s.limit,
		})
	}
	return frags, nil
}

func NewSessionConversationCommitter(cfg SessionCommitterConfig) (ConversationCommitter, error) {
	if cfg.Conversation == nil || cfg.Session == nil {
		return nil, errors.New("Denova Session committer requires conversation and session")
	}
	cfg.Options = cfg.Options.Normalize(cfg.Options.Workspace)
	return &sessionConversationCommitter{cfg: cfg, inputCallbacks: map[string]bool{}}, nil
}

func (c *sessionConversationCommitter) MaterializeInput(ctx context.Context, req agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
	receipt, err := c.cfg.Conversation.MaterializeAgentCanonicalInput(ctx, req.Input.Text, req.Input.Attachments, agentchat.UserMessageReferences(c.cfg.Request), req.Checkpoint)
	if err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	if c.cfg.InputEffect != nil {
		c.mu.Lock()
		called := c.inputCallbacks[req.Hash]
		c.mu.Unlock()
		if !called {
			if err := c.cfg.InputEffect.Apply(ctx, agentrun.InputCommitEffectRequest{
				CommandID: req.Identity.CommandID, OperationID: req.Identity.RunID, Cycle: req.Identity.Cycle, Hash: req.Hash,
			}); err != nil {
				return agentcanonical.CommitReceipt{}, fmt.Errorf("run Denova input-commit callback: %w", err)
			}
			c.mu.Lock()
			c.inputCallbacks[req.Hash] = true
			c.mu.Unlock()
		}
	}
	return agentcanonical.CommitReceipt{Revision: strconv.FormatUint(receipt.ContextRevision, 10)}, nil
}

func (c *sessionConversationCommitter) ApplyPreparedContext(_ context.Context, prepared agentchat.AgentContextPreparation) error {
	return c.cfg.Conversation.ApplyAgentPreparedContext(prepared.ModelContext)
}

func (c *sessionConversationCommitter) CommitContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error) {
	receipt, err := c.cfg.Conversation.CommitAgentCanonicalContext(ctx, req)
	return agentcanonical.CommitReceipt{Revision: strconv.FormatUint(receipt.ContextRevision, 10)}, err
}

func (c *sessionConversationCommitter) CommitOutput(ctx context.Context, prepared agentchat.AgentContextPreparation, req agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	opts := c.cfg.Options
	meta := session.MessageMetadata{RunID: req.Identity.RunID, AgentKind: opts.AgentKind, AgentName: opts.RootAgentName, RootAgentName: opts.RootAgentName}
	if opts.RootAgentName != "" {
		meta.RunPath = []string{opts.RootAgentName}
	}
	if prepared.ResumeInterruption != nil {
		meta.ResolveInterruptionID = prepared.ResumeInterruption.ID
	}
	proj := SessionOutputCommit{Message: req.Message.Clone(), Metadata: meta}
	if c.cfg.ProjectOutput != nil {
		var err error
		if proj, err = c.cfg.ProjectOutput(ctx, prepared, req, meta); err != nil {
			return agentcanonical.OutputCommitReceipt{}, err
		}
	}
	if proj.Message == nil {
		return agentcanonical.OutputCommitReceipt{}, errors.New("Denova Session output projector returned no canonical message")
	}
	if proj.Metadata.DisplayPhase == "" && proj.Message.Role == agentschema.Assistant && !proj.Metadata.SubAgent && proj.Message.Content != "" {
		proj.Metadata.DisplayPhase = session.DisplayPhaseFinal
	}
	receipt, err := c.cfg.Conversation.CommitAgentCanonicalOutput(ctx, proj.Message, proj.Metadata, req.Checkpoint)
	if err != nil {
		return agentcanonical.OutputCommitReceipt{}, err
	}
	if c.cfg.OnOutputCommitted != nil && receipt.MessageID != "" && proj.Message.Role == agentschema.Assistant &&
		!proj.Metadata.SubAgent && !proj.Metadata.ContextOnly && len(proj.Message.ToolCalls) == 0 &&
		(proj.Message.Content != "" || proj.Message.ReasoningContent != "") {
		c.cfg.OnOutputCommitted(receipt.MessageID, req.Identity.RunID, req.Identity.Cycle)
	}
	return agentcanonical.OutputCommitReceipt{Revision: strconv.FormatUint(receipt.ContextRevision, 10), Transcript: proj.Transcript}, nil
}
