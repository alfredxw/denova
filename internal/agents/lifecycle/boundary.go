package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const minimumDenovaContextHardLimit = sdkcontext.DefaultLifecycleHardLimit

// ConversationCommitter keeps product persistence outside the reusable Agent package.
type ConversationCommitter interface {
	MaterializeInput(context.Context, agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error)
	ApplyPreparedContext(context.Context, agentchat.AgentContextPreparation) error
	CommitOutput(context.Context, agentchat.AgentContextPreparation, agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error)
}

type ConversationContextCommitter interface {
	CommitContext(context.Context, agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error)
}

type ConversationCommitterProvider interface {
	NewAgentConversationCommitter(agentrun.Options) (ConversationCommitter, error)
}

type ConversationBoundaryConfig struct {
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

type ConversationBoundary struct {
	config          ConversationBoundaryConfig
	mu              sync.Mutex
	prepared        *agentchat.AgentContextPreparation
	run             agentschema.RunView
	contextRevision string
}

type conversationBoundaryContext struct{ boundary *ConversationBoundary }
type conversationBoundaryCanonical struct{ boundary *ConversationBoundary }
type conversationBoundaryCanonicalContext struct{ conversationBoundaryCanonical }

func NewConversationBoundary(cfg ConversationBoundaryConfig) (*ConversationBoundary, error) {
	if cfg.Conversation == nil {
		return nil, errors.New("Denova Conversation Boundary requires a conversation")
	}
	if cfg.Committer == nil {
		return nil, errors.New("Denova Conversation Boundary requires a product committer")
	}
	if cfg.ContextIdentity.Kind == "" || cfg.ContextIdentity.Version == 0 {
		return nil, errors.New("Denova Conversation Boundary requires a stable Context identity")
	}
	if cfg.CanonicalIdentity.Kind == "" || cfg.CanonicalIdentity.Version == 0 {
		return nil, errors.New("Denova Conversation Boundary requires a stable Canonical identity")
	}
	cfg.Request = agentchat.CaptureChatRequestCallerInput(cfg.Request)
	return &ConversationBoundary{config: cfg}, nil
}

func (b *ConversationBoundary) ContextSource() sdkcontext.ContextSource {
	return conversationBoundaryContext{boundary: b}
}

func (b *ConversationBoundary) CanonicalAdapter() agentcanonical.CanonicalAdapter {
	base := conversationBoundaryCanonical{boundary: b}
	if _, ok := b.config.Committer.(ConversationContextCommitter); ok {
		return conversationBoundaryCanonicalContext{conversationBoundaryCanonical: base}
	}
	return base
}

func (s conversationBoundaryContext) Identity() agentschema.CapabilityIdentity {
	return s.boundary.config.ContextIdentity
}
func (s conversationBoundaryContext) Materialize(ctx context.Context, req sdkcontext.ContextRequest) ([]agentschema.ContextFragment, error) {
	if err := bindAgentCompaction(s.boundary.config.Conversation, req.Compaction); err != nil {
		return nil, err
	}
	rev := "none"
	if req.Compaction != nil {
		rev = fmt.Sprintf("%s:%d", req.Compaction.ID, req.Compaction.Revision)
	}
	prepared, err := s.boundary.prepare(ctx, req.Run, rev)
	if err != nil {
		return nil, err
	}
	return projectConversationContext(prepared, req, agentcontext.ModelContextBudgetFor(s.boundary.config.Conversation))
}

func (a conversationBoundaryCanonical) Identity() agentschema.CapabilityIdentity {
	return a.boundary.config.CanonicalIdentity
}
func (a conversationBoundaryCanonical) MaterializeInput(ctx context.Context, req agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
	if req.Identity.Stage != agentcanonical.CommitInput {
		return agentcanonical.CommitReceipt{}, errors.New("Denova Conversation Boundary received a non-input materialization")
	}
	if err := bindConversationCycle(a.boundary.config.Conversation, a.boundary.config.Options.AgentKind, runViewFromCommit(req.Identity)); err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	return a.boundary.config.Committer.MaterializeInput(ctx, req)
}
func (a conversationBoundaryCanonical) CommitOutput(ctx context.Context, req agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	return a.boundary.commitOutput(ctx, req)
}
func (a conversationBoundaryCanonical) PendingOutput(ctx context.Context, id agentcanonical.CommitIdentity) (*agentschema.Message, error) {
	if err := bindConversationCycle(a.boundary.config.Conversation, a.boundary.config.Options.AgentKind, runViewFromCommit(id)); err != nil {
		return nil, err
	}
	if src, ok := a.boundary.config.Conversation.(agentcanonical.CanonicalPreparedOutput); ok {
		return src.PendingOutput(ctx, id)
	}
	return nil, nil
}
func (a conversationBoundaryCanonicalContext) CommitContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error) {
	if req.Identity.Stage != agentcanonical.CommitContext {
		return agentcanonical.CommitReceipt{}, errors.New("Denova Conversation Boundary received a non-context commit")
	}
	if err := agentcanonical.ValidateContextCommit(req); err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	if err := bindConversationCycle(a.boundary.config.Conversation, a.boundary.config.Options.AgentKind, runViewFromCommit(req.Identity)); err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	committer, ok := a.boundary.config.Committer.(ConversationContextCommitter)
	if !ok {
		return agentcanonical.CommitReceipt{}, agentschema.ErrCapabilityUnsupported
	}
	return committer.CommitContext(ctx, req)
}

func runViewFromCommit(id agentcanonical.CommitIdentity) agentschema.RunView {
	return agentschema.RunView{ID: id.RunID, CommandID: id.CommandID, Cycle: id.Cycle}
}

func (b *ConversationBoundary) commitOutput(ctx context.Context, req agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	if req.Identity.Stage != agentcanonical.CommitOutput {
		return agentcanonical.OutputCommitReceipt{}, errors.New("Denova Conversation Boundary received a non-output commit")
	}
	prepared, err := b.prepareOutput(runViewFromCommit(req.Identity))
	if err != nil {
		return agentcanonical.OutputCommitReceipt{}, err
	}
	var transcript *agentcanonical.OutputProjection
	if b.config.ProjectOutput != nil {
		msg, projected := b.config.ProjectOutput(req)
		if msg == nil {
			return agentcanonical.OutputCommitReceipt{}, errors.New("Denova Conversation Boundary output projector returned no canonical message")
		}
		req.Message, transcript = *msg, projected
	}
	if b.config.BeforeCommitOutput != nil {
		if err := b.config.BeforeCommitOutput(ctx); err != nil {
			return agentcanonical.OutputCommitReceipt{}, err
		}
	}
	receipt, err := b.config.Committer.CommitOutput(ctx, prepared, req)
	if err != nil {
		return agentcanonical.OutputCommitReceipt{}, err
	}
	if receipt.Transcript == nil {
		receipt.Transcript = transcript
	}
	return receipt, nil
}

func (b *ConversationBoundary) prepareOutput(run agentschema.RunView) (agentchat.AgentContextPreparation, error) {
	if err := bindConversationCycle(b.config.Conversation, b.config.Options.AgentKind, run); err != nil {
		return agentchat.AgentContextPreparation{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.prepared != nil {
		if b.run.ID != run.ID || b.run.CommandID != run.CommandID || b.run.Cycle != run.Cycle {
			return agentchat.AgentContextPreparation{}, errors.New("Denova Conversation Boundary was reused across Agent cycles")
		}
		return *b.prepared, nil
	}
	interruption, err := agentchat.ResolveRequestedInterruption(b.config.Request, b.config.Conversation.PendingInterruption())
	if err != nil {
		return agentchat.AgentContextPreparation{}, err
	}
	return agentchat.AgentContextPreparation{OriginalMessage: b.config.Request.Message, ResumeInterruption: interruption}, nil
}

func (b *ConversationBoundary) prepare(ctx context.Context, run agentschema.RunView, rev string) (agentchat.AgentContextPreparation, error) {
	if b == nil || b.config.Conversation == nil {
		return agentchat.AgentContextPreparation{}, errors.New("Denova Conversation Boundary is unavailable")
	}
	if err := bindConversationCycle(b.config.Conversation, b.config.Options.AgentKind, run); err != nil {
		return agentchat.AgentContextPreparation{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.prepared != nil {
		if b.run.ID != run.ID || b.run.CommandID != run.CommandID || b.run.Cycle != run.Cycle {
			return agentchat.AgentContextPreparation{}, errors.New("Denova Conversation Boundary was reused across Agent cycles")
		}
		if rev == "" || b.contextRevision == rev {
			return *b.prepared, nil
		}
	}
	prepared, err := agentchat.PrepareAgentContext(ctx, b.config.Conversation, b.config.Request, b.config.BookService, b.config.Options.Workspace, run.StartedAt)
	if err != nil {
		return agentchat.AgentContextPreparation{}, err
	}
	if !agentexecution.IsInspection(ctx) {
		if err := b.config.Committer.ApplyPreparedContext(ctx, prepared); err != nil {
			return agentchat.AgentContextPreparation{}, fmt.Errorf("apply prepared Denova context: %w", err)
		}
	}
	b.prepared, b.run, b.contextRevision = &prepared, run, rev
	if b.config.OnPrepared != nil && !agentexecution.IsInspection(ctx) {
		b.config.OnPrepared(prepared)
	}
	return prepared, nil
}

// ConversationContextConfig adapts Denova's product context projection to the public Agent transcript boundary.
type ConversationContextConfig struct {
	Conversation agentchat.Conversation
	BookService  *book.Service
	Request      agentchat.ChatRequest
	Options      agentrun.Options
	Identity     agentschema.CapabilityIdentity
	OnPrepared   func(agentchat.AgentContextPreparation)
}

type conversationContextSource struct{ config ConversationContextConfig }

func NewConversationContextSource(cfg ConversationContextConfig) (sdkcontext.ContextSource, error) {
	if cfg.Conversation == nil {
		return nil, errors.New("Denova Conversation ContextSource requires a conversation")
	}
	if strings.TrimSpace(cfg.Identity.Kind) == "" || cfg.Identity.Version == 0 {
		return nil, errors.New("Denova Conversation ContextSource requires a stable identity")
	}
	cfg.Request = agentchat.CaptureChatRequestCallerInput(cfg.Request)
	return &conversationContextSource{config: cfg}, nil
}

func (s *conversationContextSource) Identity() agentschema.CapabilityIdentity {
	if s == nil {
		return agentschema.CapabilityIdentity{}
	}
	return s.config.Identity
}

func (s *conversationContextSource) Materialize(ctx context.Context, req sdkcontext.ContextRequest) ([]agentschema.ContextFragment, error) {
	if s == nil || s.config.Conversation == nil {
		return nil, errors.New("Denova Conversation ContextSource is unavailable")
	}
	if err := bindConversationCycle(s.config.Conversation, s.config.Options.AgentKind, req.Run); err != nil {
		return nil, err
	}
	if err := bindAgentCompaction(s.config.Conversation, req.Compaction); err != nil {
		return nil, err
	}
	prepared, err := agentchat.PrepareAgentContext(ctx, s.config.Conversation, s.config.Request, s.config.BookService, s.config.Options.Workspace, req.Run.StartedAt)
	if err != nil {
		return nil, err
	}
	frags, err := projectConversationContext(prepared, req, agentcontext.ModelContextBudgetFor(s.config.Conversation))
	if err != nil {
		return nil, err
	}
	if s.config.OnPrepared != nil {
		s.config.OnPrepared(prepared)
	}
	return frags, nil
}

func bindConversationCycle(conv agentchat.Conversation, agentKind string, run agentschema.RunView) error {
	id := agentrun.CycleIdentity{CommandID: agentrun.CommandID(run.CommandID), OperationID: agentrun.OperationID(run.ID), Cycle: run.Cycle}
	if !agentrun.ValidCycleIdentity(id) {
		return errors.New("Denova Conversation ContextSource requires an exact Agent cycle identity")
	}
	if binder, ok := conv.(agentrun.CycleIdentityBinder); ok {
		binder.BindAgentCycleIdentity(id)
	}
	if binder, ok := conv.(agentrun.AgentKindBinder); ok {
		binder.BindAgentKind(agentKind)
	}
	return nil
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
	hardLimit := max(minimumDenovaContextHardLimit, budget.MaxTotalBytes+len(req.Input.Text)+minimumDenovaContextHardLimit, len(modelUser.Content))
	frags, err := sdkcontext.ExportLifecycleFragments(prepared.ModelContext.Context)
	if err != nil {
		return nil, fmt.Errorf("export Denova model context to Agent lifecycle: %w", err)
	}
	res := req.Run.CommandID
	if res == "" {
		res = req.Run.ID
	}
	if res == "" {
		res = "turn"
	}
	return append(frags, agentschema.ContextFragment{
		Source: "denova.turn.context", Purpose: "preserve the exact localized Denova turn assembly",
		Resource: res, Revision: req.Run.ID, Stability: agentschema.ContextTurn,
		Placement: agentschema.ContextFinalUserMessage, Rendering: agentschema.ContextRenderVerbatim,
		Content: modelUser.Content, HardLimit: hardLimit,
	}), nil
}

// Project instructions context source (root AGENTS.md & CREATOR.md).
var projectInstructionDefs = [...]struct{ resource, heading, source, purpose string }{
	{book.AgentInstructionsFileName, "# Project instructions", "workspace AGENTS.md", "apply stable workspace-level project and workflow instructions"},
	{book.CreatorFileName, book.CreatorInstructionsHeading, "workspace CREATOR.md", "apply stable workspace-level creative instructions"},
}

func NewProjectInstructionsContextSource(cfg *config.Config, agentKind string, state *book.State) (sdkcontext.ContextSource, error) {
	if state == nil {
		return nil, nil
	}
	if agentKind = strings.TrimSpace(agentKind); agentKind == "" {
		return nil, fmt.Errorf("project instruction context requires an Agent kind")
	}
	projectID := ""
	if cfg != nil {
		projectID = strings.TrimSpace(cfg.ProjectID)
	}
	limit := config.ResolveAgentContext(cfg, agentKind).MaxFragmentBytes
	encoded, err := json.Marshal(struct {
		AgentKind, ProjectID string
		Resources            []string
		Limit                int
	}{agentKind, projectID, []string{book.AgentInstructionsFileName, book.CreatorFileName}, limit})
	if err != nil {
		return nil, fmt.Errorf("encode project instruction context identity: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return projectInstructionsContextSource{
		files:    book.NewService(strings.TrimSpace(state.Workspace())),
		limit:    limit,
		identity: agentschema.CapabilityIdentity{Kind: "denova.project_instructions.context", Version: 3, ConfigHash: hex.EncodeToString(digest[:])},
	}, nil
}

func StandingProjectInstructions(f agentschema.ContextFragment) bool {
	return f.Stability == agentschema.ContextStablePrefix && f.Placement == agentschema.ContextLeadingMessage &&
		(f.Resource == book.AgentInstructionsFileName || f.Resource == book.CreatorFileName)
}

type projectInstructionsContextSource struct {
	files    *book.Service
	limit    int
	identity agentschema.CapabilityIdentity
}

func (s projectInstructionsContextSource) Identity() agentschema.CapabilityIdentity { return s.identity }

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
		digest := sha256.Sum256([]byte(body))
		frags = append(frags, agentschema.ContextFragment{
			Source: def.source, Purpose: def.purpose, Resource: def.resource, Revision: hex.EncodeToString(digest[:]),
			Stability: agentschema.ContextStablePrefix, Placement: agentschema.ContextLeadingMessage,
			Rendering: agentschema.ContextRenderVerbatim, Role: agentschema.User, Content: content, HardLimit: s.limit,
		})
	}
	return frags, nil
}

// SessionConversationCommitter wires a SessionConversation to the public canonical boundary.
type SessionOutputCommit struct {
	Message    *agentschema.Message
	Metadata   session.MessageMetadata
	Transcript *agentcanonical.OutputProjection
}

type SessionOutputProjector func(context.Context, agentchat.AgentContextPreparation, agentcanonical.OutputCommitRequest, session.MessageMetadata) (SessionOutputCommit, error)

type SessionCommitterConfig struct {
	Conversation      *agentconversation.SessionConversation
	Session           *session.Session
	Options           agentrun.Options
	Request           agentchat.ChatRequest
	ProjectOutput     SessionOutputProjector
	InputEffect       agentrun.InputCommitEffect
	OnOutputCommitted func(messageID, runID string, cycle int)
}

type sessionConversationCommitter struct {
	config         SessionCommitterConfig
	mu             sync.Mutex
	inputCallbacks map[string]struct{}
}

func NewSessionConversationCommitter(cfg SessionCommitterConfig) (ConversationCommitter, error) {
	if cfg.Conversation == nil || cfg.Session == nil {
		return nil, errors.New("Denova Session committer requires conversation and session")
	}
	cfg.Options = cfg.Options.Normalize(cfg.Options.Workspace)
	return &sessionConversationCommitter{config: cfg, inputCallbacks: make(map[string]struct{})}, nil
}

func (c *sessionConversationCommitter) MaterializeInput(ctx context.Context, req agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
	receipt, err := c.config.Conversation.MaterializeAgentCanonicalInput(ctx, req.Input.Text, req.Input.Attachments, agentchat.UserMessageReferences(c.config.Request), req.Checkpoint)
	if err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	if c.config.InputEffect != nil {
		c.mu.Lock()
		_, called := c.inputCallbacks[req.Hash]
		c.mu.Unlock()
		if !called {
			effectReq := agentrun.InputCommitEffectRequest{CommandID: req.Identity.CommandID, OperationID: req.Identity.RunID, Cycle: req.Identity.Cycle, Hash: req.Hash}
			if err := c.config.InputEffect.Apply(ctx, effectReq); err != nil {
				return agentcanonical.CommitReceipt{}, fmt.Errorf("run Denova input-commit callback: %w", err)
			}
			c.mu.Lock()
			c.inputCallbacks[req.Hash] = struct{}{}
			c.mu.Unlock()
		}
	}
	return agentcanonical.CommitReceipt{Revision: strconv.FormatUint(receipt.ContextRevision, 10)}, nil
}

func (c *sessionConversationCommitter) ApplyPreparedContext(_ context.Context, prepared agentchat.AgentContextPreparation) error {
	return c.config.Conversation.ApplyAgentPreparedContext(prepared.ModelContext)
}

func (c *sessionConversationCommitter) CommitContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error) {
	receipt, err := c.config.Conversation.CommitAgentCanonicalContext(ctx, req)
	if err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	return agentcanonical.CommitReceipt{Revision: strconv.FormatUint(receipt.ContextRevision, 10)}, nil
}

func (c *sessionConversationCommitter) CommitOutput(ctx context.Context, prepared agentchat.AgentContextPreparation, req agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	opts := c.config.Options
	meta := session.MessageMetadata{RunID: req.Identity.RunID, AgentKind: opts.AgentKind, AgentName: opts.RootAgentName, RootAgentName: opts.RootAgentName}
	if opts.RootAgentName != "" {
		meta.RunPath = []string{opts.RootAgentName}
	}
	if prepared.ResumeInterruption != nil {
		meta.ResolveInterruptionID = prepared.ResumeInterruption.ID
	}
	proj := SessionOutputCommit{Message: req.Message.Clone(), Metadata: meta}
	if c.config.ProjectOutput != nil {
		var err error
		if proj, err = c.config.ProjectOutput(ctx, prepared, req, meta); err != nil {
			return agentcanonical.OutputCommitReceipt{}, err
		}
	}
	if proj.Message == nil {
		return agentcanonical.OutputCommitReceipt{}, errors.New("Denova Session output projector returned no canonical message")
	}
	if proj.Metadata.DisplayPhase == "" && proj.Message.Role == agentschema.Assistant && !proj.Metadata.SubAgent && proj.Message.Content != "" {
		proj.Metadata.DisplayPhase = session.DisplayPhaseFinal
	}
	receipt, err := c.config.Conversation.CommitAgentCanonicalOutput(ctx, proj.Message, proj.Metadata, req.Checkpoint)
	if err != nil {
		return agentcanonical.OutputCommitReceipt{}, err
	}
	if c.config.OnOutputCommitted != nil && receipt.MessageID != "" && proj.Message.Role == agentschema.Assistant &&
		!proj.Metadata.SubAgent && !proj.Metadata.ContextOnly && len(proj.Message.ToolCalls) == 0 &&
		(proj.Message.Content != "" || proj.Message.ReasoningContent != "") {
		c.config.OnOutputCommitted(receipt.MessageID, req.Identity.RunID, req.Identity.Cycle)
	}
	return agentcanonical.OutputCommitReceipt{Revision: strconv.FormatUint(receipt.ContextRevision, 10), Transcript: proj.Transcript}, nil
}

var (
	_ sdkcontext.ContextSource               = conversationBoundaryContext{}
	_ agentcanonical.CanonicalAdapter        = conversationBoundaryCanonical{}
	_ agentcanonical.CanonicalContextAdapter = conversationBoundaryCanonicalContext{}
	_ ConversationCommitter                  = (*sessionConversationCommitter)(nil)
)
