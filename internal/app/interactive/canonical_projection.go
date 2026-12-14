package interactiveapp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	agentchat "denova/internal/agents/chat"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/agents/toolresult"
	"denova/internal/interactive"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

type CanonicalCommitterConfig struct {
	Conversation *Conversation
	Options      agentrun.Options
}

type canonicalConversationCommitter struct{ config CanonicalCommitterConfig }

var (
	_ agentlifecycle.ConversationCommitter        = (*canonicalConversationCommitter)(nil)
	_ agentlifecycle.ConversationContextCommitter = (*canonicalConversationCommitter)(nil)
)

func NewCanonicalCommitter(cfg CanonicalCommitterConfig) (agentlifecycle.ConversationCommitter, error) {
	if cfg.Conversation == nil {
		return nil, errors.New("Denova Game committer requires a conversation")
	}
	cfg.Options = cfg.Options.Normalize(cfg.Options.Workspace)
	return &canonicalConversationCommitter{config: cfg}, nil
}

func (c *Conversation) NewAgentConversationCommitter(opts agentrun.Options) (agentlifecycle.ConversationCommitter, error) {
	return NewCanonicalCommitter(CanonicalCommitterConfig{Conversation: c, Options: opts})
}

func (m *canonicalConversationCommitter) MaterializeInput(ctx context.Context, req agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
	receipt, err := m.config.Conversation.MaterializeAgentCanonicalInput(ctx, req.Input.Text, req.Input.Attachments, req.Checkpoint)
	return agentcanonical.CommitReceipt{Revision: receipt.Revision}, err
}

func (m *canonicalConversationCommitter) ApplyPreparedContext(ctx context.Context, prepared agentchat.AgentContextPreparation) error {
	return m.config.Conversation.CommitModelInput(ctx, prepared.OriginalMessage, prepared.ModelContext)
}

func (m *canonicalConversationCommitter) CommitContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error) {
	rev, err := m.config.Conversation.CommitAgentCanonicalContext(ctx, req)
	return agentcanonical.CommitReceipt{Revision: rev}, err
}

func (m *canonicalConversationCommitter) CommitOutput(ctx context.Context, prepared agentchat.AgentContextPreparation, req agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	opts := m.config.Options
	meta := session.MessageMetadata{RunID: req.Identity.RunID, AgentKind: opts.AgentKind, AgentName: opts.RootAgentName, RootAgentName: opts.RootAgentName}
	if opts.RootAgentName != "" {
		meta.RunPath = []string{opts.RootAgentName}
	}
	settlement := outputSettledAssistant
	if req.CompletedByTool {
		settlement = outputSettledToolBoundary
	}
	hasPrior := req.ActiveUserIndex >= 0 && len(req.ContextMessages) > req.ActiveUserIndex+2
	receipt, err := m.config.Conversation.commitAgentCanonicalOutput(ctx, req.Message.Clone(), meta, req.Checkpoint, settlement, hasPrior)
	if err != nil {
		return agentcanonical.OutputCommitReceipt{}, err
	}
	if prepared.ResumeInterruption != nil {
		if err := m.config.Conversation.ResolveInterruption(prepared.ResumeInterruption.ID); err != nil {
			return agentcanonical.OutputCommitReceipt{}, err
		}
	}
	canonical, err := settledTurnContextWindow(req.ContextMessages, req.ActiveUserIndex, receipt.Turn, settlement)
	if err != nil {
		return agentcanonical.OutputCommitReceipt{}, err
	}
	return agentcanonical.OutputCommitReceipt{
		Revision:   receipt.Revision,
		Transcript: &agentcanonical.OutputProjection{Content: receipt.Turn.Narrative, Thinking: receipt.Turn.Thinking, ContextMessages: canonical},
	}, nil
}

func (c *Conversation) ReadCanonicalWindow(ctx context.Context, count int, archive *agenthistory.HistoryArchive) ([]*agentschema.Message, error) {
	sc, err := c.storyContextForCycle()
	if err != nil {
		return nil, err
	}
	sc.Snapshot.TurnCount = SnapshotTurnCount(sc.Snapshot)
	return c.store.ReadCanonicalWindow(ctx, c.storyID, sc.Snapshot, count, archive)
}

func (c *Conversation) CanonicalHistoryHead(ctx context.Context) (agentcanonical.CanonicalHistoryHead, error) {
	head, err := c.store.CanonicalHistoryHead(ctx, c.storyID, c.branchID)
	if target := c.regenerateTargetSnapshot(); target != "" {
		head.Identity += "/regenerate/" + target
	}
	return head, err
}

func (c *Conversation) CanonicalMessages(ctx context.Context) ([]*agentschema.Message, error) {
	if c == nil || c.store == nil {
		return nil, fmt.Errorf("interactive canonical transcript is unavailable")
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	sc, err := c.storyContextForCycle()
	if err != nil {
		return nil, err
	}
	history, err := c.store.ReadModelHistory(c.storyID, interactive.StoryModelHistoryQuery{BranchID: sc.Snapshot.BranchID, StartTurn: 0, EndTurn: SnapshotTurnCount(sc.Snapshot)})
	if err != nil {
		return nil, err
	}
	proj, err := buildModelContextProjection(history, nil, sc.Snapshot, canonicalToolContextPolicy(c.ToolResultContextPolicy()), agentrun.CycleIdentity{}, func(in interactive.PlayerInputAcceptedEvent) *agentschema.Message {
		return agentschema.UserMessageWithAttachments(in.Text, in.Attachments)
	})
	return proj.Messages, err
}

func canonicalToolContextPolicy(policy toolresult.ContextPolicy) toolresult.ContextPolicy {
	policy.Enabled = true
	return policy
}

type ModelContextProjection struct {
	Messages             []*agentschema.Message
	PendingInputMessages []string
}

func BuildModelContextProjection(history interactive.StoryModelHistory, compaction *agentcompaction.CompactionState, snapshot interactive.Snapshot, policy toolresult.ContextPolicy, current agentrun.CycleIdentity) (ModelContextProjection, error) {
	return buildModelContextProjection(history, compaction, snapshot, policy, current, func(in interactive.PlayerInputAcceptedEvent) *agentschema.Message {
		return agentschema.UserMessageWithAttachments(interruptedPlayerInputModelMessage(in), in.Attachments)
	})
}

func buildModelContextProjection(history interactive.StoryModelHistory, compaction *agentcompaction.CompactionState, snapshot interactive.Snapshot, policy toolresult.ContextPolicy, current agentrun.CycleIdentity, inputMsg func(interactive.PlayerInputAcceptedEvent) *agentschema.Message) (ModelContextProjection, error) {
	if history.StartTurn != 0 || history.EndTurn < 0 || history.EndTurn > history.TotalTurns || len(history.Turns) != history.EndTurn {
		return ModelContextProjection{}, fmt.Errorf("invalid canonical Game history: start=%d end=%d total=%d turns=%d", history.StartTurn, history.EndTurn, history.TotalTurns, len(history.Turns))
	}
	resolvedAt := map[int][]*agentschema.Message{}
	for owner, turn := range history.Turns {
		for _, r := range turn.ResolvedPlayerInputContexts {
			b := r.Input.AcceptedTurnCount
			if b < 0 || b > history.TotalTurns {
				return ModelContextProjection{}, fmt.Errorf("invalid accepted-turn boundary for player input %s: boundary=%d total=%d", r.Input.ID, b, history.TotalTurns)
			}
			if b == owner+1 {
				b = owner
			} else if b > owner {
				return ModelContextProjection{}, fmt.Errorf("resolved player input %s was accepted after its owner Turn: accepted=%d owner=%d", r.Input.ID, b, owner)
			}
			resolvedAt[b] = append(resolvedAt[b], toolresult.ApplyContextPolicy(interactive.PlayerInputContextMessages(r.ModelContextBatches, inputMsg(r.Input)), policy)...)
		}
	}
	batches := make(map[string][]interactive.ModelContextBatchEvent, len(snapshot.PendingPlayerInputs))
	for _, b := range snapshot.PendingModelContextBatches {
		batches[b.PlayerInputID] = append(batches[b.PlayerInputID], b)
	}
	pendingAt, pendingTexts := map[int][]*agentschema.Message{}, make([]string, 0, len(snapshot.PendingPlayerInputs))
	for _, in := range snapshot.PendingPlayerInputs {
		if strings.TrimSpace(in.AgentCommandID) != "" && in.AgentCommandID == string(current.CommandID) && in.AgentOperationID == string(current.OperationID) && in.AgentCycle == current.Cycle {
			continue
		}
		if in.AcceptedTurnCount < 0 || in.AcceptedTurnCount > history.TotalTurns {
			return ModelContextProjection{}, fmt.Errorf("invalid accepted-turn boundary for player input %s: boundary=%d total=%d", in.ID, in.AcceptedTurnCount, history.TotalTurns)
		}
		um := inputMsg(in)
		pendingAt[in.AcceptedTurnCount] = append(pendingAt[in.AcceptedTurnCount], toolresult.ApplyContextPolicy(interactive.PlayerInputContextMessages(batches[in.ID], um), policy)...)
		pendingTexts = append(pendingTexts, um.Content)
	}
	proj := ModelContextProjection{PendingInputMessages: pendingTexts}
	for b := 0; b <= history.EndTurn; b++ {
		proj.Messages = append(proj.Messages, resolvedAt[b]...)
		proj.Messages = append(proj.Messages, pendingAt[b]...)
		if b < history.EndTurn {
			proj.Messages = append(proj.Messages, interactive.ModelTurnMessages(history.Turns[b], policy)...)
		}
	}
	if compaction != nil {
		var err error
		if proj.Messages, err = compaction.Project(proj.Messages, max(1, len(compaction.Summary))); err != nil {
			return ModelContextProjection{}, err
		}
	}
	return proj, nil
}

func settledTurnContextWindow(messages []*agentschema.Message, activeUserIndex int, turn interactive.TurnEvent, settlement outputSettlementMode) ([]*agentschema.Message, error) {
	maxIdx := len(messages)
	if settlement == outputSettledAssistant {
		maxIdx = len(messages) - 1
	}
	if activeUserIndex < 0 || activeUserIndex >= maxIdx || messages[activeUserIndex].Role != agentschema.User {
		return nil, fmt.Errorf("canonical output requires an exact active user boundary")
	}
	res := make([]*agentschema.Message, len(messages))
	for i, m := range messages {
		res[i] = m.Clone()
		if i > activeUserIndex && i < maxIdx {
			if stored, ok := interactiveContextMessageFromSchema(m); ok {
				res[i] = interactive.AgentMessagesFromModelContext([]interactive.ModelContextMessage{stored})[0]
			}
		}
	}
	if settlement == outputSettledAssistant {
		final := agentschema.AssistantMessage(turn.Narrative, nil)
		if n := len(turn.ModelContextMessages); n > 0 {
			if last := turn.ModelContextMessages[n-1]; last.Role == string(agentschema.Assistant) && len(last.ToolCalls) == 0 {
				final.Extra = providers.ContinuationExtra(last.ProviderContinuation)
			}
		}
		res[len(messages)-1] = final
		return res, nil
	}
	if !interactive.HasInteractiveNarrativeCandidate(turn.ModelContextMessages) {
		res = append(res, agentschema.AssistantMessage(turn.Narrative, nil))
	}
	return res, nil
}
