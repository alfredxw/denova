package interactiveapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	agentinteractive "denova/internal/agents/interactive"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/agents/toolresult"
	"denova/internal/book/lore"
	"denova/internal/interactive"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	StoryRuntimeContextMaxBytes            = interactive.StoryContextMaxBytes
	interactiveResidentLoreMessageMaxBytes = lore.IndexContextMaxBytes
	interactiveNarrativeAnchorEventID      = "narrative-anchor"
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
	resolvedAt, pendingAt := map[int][]*agentschema.Message{}, map[int][]*agentschema.Message{}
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
	pendingTexts := make([]string, 0, len(snapshot.PendingPlayerInputs))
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
		proj.Messages = append(append(proj.Messages, resolvedAt[b]...), pendingAt[b]...)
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
		maxIdx--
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

func formatDisplayTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func cloneDisplayToolPresentation(p *agenttool.ToolPresentation) *agenttool.ToolPresentation {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func (c *Conversation) AppendDisplayEvent(event session.DisplayEvent) error {
	if c == nil {
		return nil
	}
	role := strings.TrimSpace(event.Role)
	if role == "" {
		return fmt.Errorf("display event role is required")
	}
	if role == "token_usage" {
		return c.appendTokenUsageEvent(event)
	}
	if role != "context_compaction" && role != "todo_updated" && role != "thinking" && role != "tool_call" && role != "tool_result" && !(role == "assistant" && event.SubAgent) {
		return nil
	}
	name, content, status := strings.TrimSpace(event.Name), strings.TrimSpace(event.Content), strings.TrimSpace(event.Status)
	if role == "tool_call" {
		if name == "" {
			if name = content; name == "" {
				name = "unknown_tool"
			}
		}
		content = name
		if status == "" {
			status = "running"
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	next := interactive.DisplayEvent{
		Phase: event.Phase, RuntimeManaged: event.RuntimeManaged, ID: strings.TrimSpace(event.ID), Role: role,
		Content: content, Name: name, Args: event.Args, Status: status, Result: event.Result,
		ToolPresentation: cloneDisplayToolPresentation(event.ToolPresentation), CreatedAt: formatDisplayTime(event.CreatedAt),
		AgentKind: event.AgentKind, RunID: event.RunID, AgentCycle: event.AgentCycle,
		AgentName: event.AgentName, RootAgentName: event.RootAgentName, RunPath: append([]string(nil), event.RunPath...),
		SubAgent: event.SubAgent, SubAgentSessionID: event.SubAgentSessionID, SubAgentType: event.SubAgentType,
	}
	replacesRunning := status == "running" && findInteractiveDisplayEventIndex(c.displayEvents, next.ID, next.Role) >= 0
	c.displayEvents = appendOrReplaceDisplayEvent(c.displayEvents, next)
	if replacesRunning {
		return nil
	}
	turnID, branchID := "", c.branchID
	if c.lastTurn != nil {
		turnID, branchID = c.lastTurn.ID, c.lastTurn.BranchID
		c.lastTurn.DisplayEvents = appendOrReplaceDisplayEvent(c.lastTurn.DisplayEvents, next)
	} else if role == "context_compaction" && c.user == "" && c.baseParentID != nil {
		turnID = *c.baseParentID
	}
	storyID, store := c.storyID, c.store
	if turnID == "" || store == nil {
		terminalRuntimeObs := event.RuntimeManaged && (role == "context_compaction" || (role == "tool_call" && status != "running"))
		if store != nil && (role == "todo_updated" || terminalRuntimeObs) && c.agentCycleIdentity.CommandID != "" {
			c.mu.Unlock()
			err := c.persistDraftDisplay(next)
			c.mu.Lock()
			return err
		}
		return nil
	}
	c.mu.Unlock()
	err := store.AppendTurnDisplayEvent(storyID, branchID, turnID, next)
	c.mu.Lock()
	return err
}

func (c *Conversation) appendTokenUsageEvent(ev session.DisplayEvent) error {
	c.mu.Lock()
	store, storyID, branchID := c.store, c.storyID, c.branchID
	c.mu.Unlock()
	if store == nil {
		return nil
	}
	return store.AppendTokenUsageEvent(storyID, interactive.TokenUsageEvent{
		ID: strings.TrimSpace(ev.ID), BranchID: branchID, CreatedAt: formatDisplayTime(ev.CreatedAt), RunID: strings.TrimSpace(ev.RunID),
		AgentKind: strings.TrimSpace(ev.AgentKind), PromptTokens: ev.PromptTokens, CachedPromptTokens: ev.CachedPromptTokens,
		CacheWritePromptTokens: ev.CacheWritePromptTokens, UncachedPromptTokens: ev.UncachedPromptTokens, CacheHitRate: ev.CacheHitRate,
		CompletionTokens: ev.CompletionTokens, ReasoningTokens: ev.ReasoningTokens, TotalTokens: ev.TotalTokens,
		ModelCalls: ev.ModelCalls, GeneratedBytes: ev.GeneratedBytes, UsageCalls: append([]interactive.TokenUsageCall(nil), ev.UsageCalls...),
	})
}

func (c *Conversation) UpdateDisplayToolResult(id, name, status, result string, presentation *agenttool.ToolPresentation) error {
	if c == nil {
		return nil
	}
	id, name, status = strings.TrimSpace(id), strings.TrimSpace(name), strings.TrimSpace(status)
	if status == "" {
		status = "success"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	idx := findInteractiveDisplayToolEventIndex(c.displayEvents, id, name)
	if idx < 0 {
		return nil
	}
	c.displayEvents[idx].Status, c.displayEvents[idx].Result = status, result
	if norm := cloneDisplayToolPresentation(presentation); norm != nil {
		c.displayEvents[idx].ToolPresentation = norm
	}
	if c.lastTurn == nil || c.store == nil {
		return nil
	}
	ev := c.displayEvents[idx]
	turnID, branchID, storyID, store := c.lastTurn.ID, c.lastTurn.BranchID, c.storyID, c.store
	c.lastTurn.DisplayEvents = appendOrReplaceDisplayEvent(c.lastTurn.DisplayEvents, ev)
	c.mu.Unlock()
	err := store.AppendTurnDisplayEvent(storyID, branchID, turnID, ev)
	c.mu.Lock()
	return err
}

func findInteractiveDisplayToolEventIndex(events []interactive.DisplayEvent, id, name string) int {
	if id != "" {
		return findInteractiveDisplayEventIndex(events, id, "tool_call")
	}
	match := -1
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Role != "tool_call" {
			continue
		}
		if name == "" {
			return i
		}
		if events[i].Name == name {
			if match >= 0 {
				return -1
			}
			match = i
		}
	}
	return match
}

func findInteractiveDisplayEventIndex(events []interactive.DisplayEvent, id, role string) int {
	if id == "" || role == "" {
		return -1
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].ID == id && events[i].Role == role {
			return i
		}
	}
	return -1
}

func appendOrReplaceDisplayEvent(events []interactive.DisplayEvent, next interactive.DisplayEvent) []interactive.DisplayEvent {
	if id := strings.TrimSpace(next.ID); id != "" {
		key := strings.TrimSpace(next.Role) + ":" + id
		if i := slices.IndexFunc(events, func(e interactive.DisplayEvent) bool {
			return strings.TrimSpace(e.Role)+":"+strings.TrimSpace(e.ID) == key
		}); i >= 0 {
			events[i] = next
			return events
		}
	}
	return append(events, next)
}

func withInteractiveNarrativeAnchor(events []interactive.DisplayEvent) []interactive.DisplayEvent {
	if len(events) == 0 || slices.ContainsFunc(events, func(e interactive.DisplayEvent) bool { return e.Role == interactive.DisplayEventRoleNarrative }) {
		return events
	}
	if i := slices.IndexFunc(events, func(e interactive.DisplayEvent) bool {
		return e.Role == "tool_call" && agentinteractive.IsInteractiveTurnSubmissionTool(e.Name)
	}); i >= 0 {
		return slices.Insert(slices.Clone(events), i, interactive.DisplayEvent{ID: interactiveNarrativeAnchorEventID, Role: interactive.DisplayEventRoleNarrative})
	}
	return events
}

func (c *Conversation) MarkInterrupted(userMessage, assistantContent, reason string) error {
	if c == nil || c.store == nil {
		return fmt.Errorf("interactive conversation is unavailable")
	}
	c.mu.Lock()
	playerInputID := c.acceptedPlayerInputID
	c.mu.Unlock()
	interruption, err := c.store.MarkTurnInterrupted(c.storyID, c.branchID, playerInputID, userMessage, assistantContent, reason)
	if err != nil {
		return err
	}
	slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-agent] persisted paused turn story_id=%s branch_id=%s interruption_id=%s player_input_id=%s partial_bytes=%d", c.storyID, c.branchID, interruption.ID, playerInputID, len(assistantContent)))
	return nil
}

func (c *Conversation) PendingInterruption() *session.Interruption {
	if c == nil || c.store == nil {
		return nil
	}
	in, err := c.store.PendingTurnInterruption(c.storyID, c.branchID)
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-agent] load paused turn failed story_id=%s branch_id=%s err=%v", c.storyID, c.branchID, err))
		return nil
	}
	if in == nil {
		return nil
	}
	createdAt, _ := time.Parse(time.RFC3339Nano, in.Ts)
	return &session.Interruption{ID: in.ID, Status: session.InterruptionPending, UserMessage: in.UserMessage, AssistantContent: in.AssistantContent, Reason: in.Reason, CreatedAt: createdAt}
}

func (c *Conversation) ResolveInterruption(id string) error {
	if c == nil || c.store == nil {
		return fmt.Errorf("interactive conversation is unavailable")
	}
	pending, err := c.store.PendingTurnInterruption(c.storyID, c.branchID)
	if err != nil {
		return err
	}
	if pending != nil && pending.ID != strings.TrimSpace(id) {
		return fmt.Errorf("pending turn interruption changed: have=%s want=%s", pending.ID, strings.TrimSpace(id))
	}
	return nil
}

func SnapshotTurnCount(snapshot interactive.Snapshot) int {
	return max(snapshot.TurnCount, len(snapshot.Turns))
}

func (c *Conversation) modelHistoryForCycle(storyCtx interactive.StoryContext) (interactive.StoryModelHistory, *agentcompaction.CompactionState, error) {
	if c == nil || c.store == nil {
		return interactive.StoryModelHistory{}, nil, fmt.Errorf("interactive story does not exist")
	}
	branchID, turnCount, compaction := storyCtx.Snapshot.BranchID, SnapshotTurnCount(storyCtx.Snapshot), c.boundAgentCompaction()
	compID := ""
	if compaction != nil {
		compID = compaction.ID
	}
	cacheKey := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x000\x00%d\x00%s", c.storyID, branchID, storyCtx.Meta.Branches[branchID].Head, storyCtx.Snapshot.ContextRevision, turnCount, compID)
	c.mu.Lock()
	if c.modelHistory != nil && c.modelHistoryKey == cacheKey {
		cached := *c.modelHistory
		c.mu.Unlock()
		return cached, compaction, nil
	}
	c.mu.Unlock()
	history, err := c.store.ReadModelHistory(c.storyID, interactive.StoryModelHistoryQuery{BranchID: branchID, StartTurn: 0, EndTurn: turnCount})
	if err != nil {
		return interactive.StoryModelHistory{}, nil, err
	}
	c.mu.Lock()
	cached := history
	c.modelHistoryKey, c.modelHistory = cacheKey, &cached
	c.mu.Unlock()
	slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-agent] loaded model history story_id=%s branch_id=%s start_turn=%d end_turn=%d total_turns=%d model_turns=%d checkpoint_id=%s", c.storyID, branchID, history.StartTurn, history.EndTurn, history.TotalTurns, len(history.Turns), compID))
	return history, compaction, nil
}

func interactiveMessageListSummary(messages []*agents.Message) string {
	if len(messages) == 0 {
		return "count=0"
	}
	const edge = 4
	fmtMsg := func(i int) string {
		m := messages[i]
		if m == nil {
			return fmt.Sprintf("%d:<nil>", i)
		}
		src := "interactive context"
		if i > 0 && i < len(messages)-1 {
			src = "historical turn"
		} else if i == len(messages)-1 {
			src = "current turn instruction"
		}
		return fmt.Sprintf("%d:source=%s role=%s(%s)", i, src, m.Role, PartSummary(m.Content))
	}
	parts := make([]string, 0, min(len(messages), edge*2+1))
	for i := 0; i < len(messages); i++ {
		if len(messages) > edge*2 && i == edge {
			parts = append(parts, fmt.Sprintf("... omitted=%d ...", len(messages)-edge*2))
			i = len(messages) - edge - 1
			continue
		}
		parts = append(parts, fmtMsg(i))
	}
	return fmt.Sprintf("count=%d parts=[%s]", len(messages), strings.Join(parts, "; "))
}

func PartSummary(s string) string {
	s = strings.TrimSpace(s)
	lines, sha := 0, "-"
	if s != "" {
		lines = strings.Count(s, "\n") + 1
		sum := sha256.Sum256([]byte(s))
		sha = hex.EncodeToString(sum[:])[:12]
	}
	preview := strings.ReplaceAll(strings.ReplaceAll(s, "\n", "\\n"), "\r", "\\r")
	if len(preview) > 80 {
		limit := 80
		for limit > 0 && !utf8.RuneStart(preview[limit]) {
			limit--
		}
		preview = preview[:limit] + "..."
	}
	return fmt.Sprintf("present=%t,bytes=%d,chars=%d,lines=%d,sha=%s,preview=%s", s != "", len(s), utf8.RuneCountInString(s), lines, sha, strconv.Quote(preview))
}
