package interactiveapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"denova/internal/agents"
	agentinteractive "denova/internal/agents/interactive"
	"denova/internal/agents/session"
	"denova/internal/book/lore"
	"denova/internal/interactive"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	StoryRuntimeContextMaxBytes            = interactive.StoryContextMaxBytes
	interactiveResidentLoreMessageMaxBytes = lore.IndexContextMaxBytes
	interactiveNarrativeAnchorEventID      = "narrative-anchor"
)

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
			name = content
		}
		if name == "" {
			name = "unknown_tool"
		}
		content = name
		if status == "" {
			status = "running"
		}
	}
	createdAt := ""
	if !event.CreatedAt.IsZero() {
		createdAt = event.CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	next := interactive.DisplayEvent{
		Phase: event.Phase, RuntimeManaged: event.RuntimeManaged, ID: strings.TrimSpace(event.ID), Role: role,
		Content: content, Name: name, Args: event.Args, Status: status, Result: event.Result,
		ToolPresentation: cloneDisplayToolPresentation(event.ToolPresentation), CreatedAt: createdAt,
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

func cloneDisplayToolPresentation(p *agenttool.ToolPresentation) *agenttool.ToolPresentation {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func (c *Conversation) appendTokenUsageEvent(ev session.DisplayEvent) error {
	createdAt := ""
	if !ev.CreatedAt.IsZero() {
		createdAt = ev.CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	c.mu.Lock()
	store, storyID, branchID := c.store, c.storyID, c.branchID
	c.mu.Unlock()
	if store == nil {
		return nil
	}
	return store.AppendTokenUsageEvent(storyID, interactive.TokenUsageEvent{
		ID: strings.TrimSpace(ev.ID), BranchID: branchID, CreatedAt: createdAt, RunID: strings.TrimSpace(ev.RunID),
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
	if name != "" {
		match := -1
		for i := len(events) - 1; i >= 0; i-- {
			if events[i].Role == "tool_call" && events[i].Name == name {
				if match >= 0 {
					return -1
				}
				match = i
			}
		}
		return match
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Role == "tool_call" {
			return i
		}
	}
	return -1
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
		for i := range events {
			if strings.TrimSpace(events[i].Role)+":"+strings.TrimSpace(events[i].ID) == key {
				events[i] = next
				return events
			}
		}
	}
	return append(events, next)
}

func withInteractiveNarrativeAnchor(events []interactive.DisplayEvent) []interactive.DisplayEvent {
	if len(events) == 0 {
		return events
	}
	for _, ev := range events {
		if ev.Role == interactive.DisplayEventRoleNarrative {
			return events
		}
	}
	for i, ev := range events {
		if ev.Role == "tool_call" && agentinteractive.IsInteractiveTurnSubmissionTool(ev.Name) {
			res := make([]interactive.DisplayEvent, 0, len(events)+1)
			res = append(res, events[:i]...)
			res = append(res, interactive.DisplayEvent{ID: interactiveNarrativeAnchorEventID, Role: interactive.DisplayEventRoleNarrative})
			return append(res, events[i:]...)
		}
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
	compID, branchHead := "", storyCtx.Meta.Branches[branchID].Head
	if compaction != nil {
		compID = compaction.ID
	}
	cacheKey := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x000\x00%d\x00%s", c.storyID, branchID, branchHead, storyCtx.Snapshot.ContextRevision, turnCount, compID)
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
	if len(messages) <= edge*2 {
		for i := range messages {
			parts = append(parts, fmtMsg(i))
		}
	} else {
		for i := 0; i < edge; i++ {
			parts = append(parts, fmtMsg(i))
		}
		parts = append(parts, fmt.Sprintf("... omitted=%d ...", len(messages)-edge*2))
		for i := len(messages) - edge; i < len(messages); i++ {
			parts = append(parts, fmtMsg(i))
		}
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
