package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"denova/config"
	agentattachment "denova/internal/agents/attachment"
	agentcontext "denova/internal/agents/context"
	agentconversation "denova/internal/agents/conversation"
	agentplan "denova/internal/agents/plan"
	"denova/internal/agents/prompts"
	agentreview "denova/internal/agents/review"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	"denova/internal/agents/toolresult"
	"denova/internal/book"
	"denova/internal/book/lore"

	"github.com/alfredxw/denova/agent"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); check(t, err == nil, "%v", err); return v }
}
func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func evFloat(data any, key string) float64 {
	m, _ := data.(map[string]any)
	switch v := m[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	}
	return 0
}
func newChatTestSession(t *testing.T, id string) (string, *session.Session) {
	t.Helper()
	dir := t.TempDir()
	store := must(session.NewStore(dir))(t)
	t.Cleanup(func() { _ = store.Close() })
	return dir, must(store.GetOrCreate(id))(t)
}
func reopenHistory(t *testing.T, dir, id string) []session.HistoryEntry {
	t.Helper()
	st := must(session.NewStore(dir))(t)
	defer st.Close()
	return must(st.Get(id))(t).History()
}
func newCollectedProjector(conv Conversation, req ChatRequest, opts agentrun.Options) (*PublicEventProjector, *[]agentrun.Event) {
	var evs []agentrun.Event
	return NewPublicEventProjector(conv, req, opts, func(ev agentrun.Event) { evs = append(evs, ev) }), &evs
}

type compactionStubConv struct {
	Conversation
	state *agentcompaction.CompactionState
}

func (c *compactionStubConv) BindAgentCompaction(s *agentcompaction.CompactionState) error {
	c.state = s
	return nil
}
func projectPayloads(p *PublicEventProjector, runID string, payloads ...agentevent.EventPayload) {
	for _, pl := range payloads {
		p.Project(agentevent.Event{RunID: runID, Payload: pl})
	}
}

func TestPublicEventProjectorAbortAndInterruptions(t *testing.T) {
	for _, tc := range []struct {
		name, reason, wantStatus string
		wantPend                 bool
	}{{"user_abort", agentrun.AbortReasonUserRequested, "cancelled", true}, {"shutdown_abort", "runtime_shutdown", "error", false}} {
		t.Run(tc.name, func(t *testing.T) {
			_, sess := newChatTestSession(t, tc.name)
			p := NewPublicEventProjector(agentconversation.NewSessionConversation(sess), ChatRequest{Message: "Write opening"}, agentrun.Options{}, func(agentrun.Event) {})
			projectPayloads(p, "run", agentevent.AssistantDelta{Delta: "The door opened"}, agentevent.ToolInputStarted{CallID: "call-1", Name: "read"})
			p.Finalize(agentschema.ResultAborted, tc.reason)
			pend := sess.PendingInterruption()
			check(t, (pend != nil) == tc.wantPend && (!tc.wantPend || (pend.UserMessage == "Write opening" && pend.AssistantContent == "The door opened")), "pending=%#v want=%t", pend, tc.wantPend)
			found := false
			for _, e := range sess.History() {
				if e.Role == "tool_call" && e.ID == "call-1" {
					found = true
					check(t, e.Status == tc.wantStatus, "tool status=%q want=%q", e.Status, tc.wantStatus)
				}
			}
			check(t, found, "missing tool call in display history")
		})
	}
}

func TestPublicEventProjectorToolsUsageSubAgentsAndCapabilities(t *testing.T) {
	opts := agentrun.Options{AgentKind: "ide", ProjectID: "project", TaskID: "task", RootAgentName: "root"}
	collect := func(conv Conversation) (*PublicEventProjector, *[]agentrun.Event) {
		return newCollectedProjector(conv, ChatRequest{}, opts)
	}

	// 1. Usage aggregation + workspace_change + tool_result ordering.
	p, evs := collect(nil)
	receipt := json.RawMessage(`{"schema":"workspace_change.tool_result.v1","status":"applied","change_group_id":"group","review_thread_id":"review-run","change_set_id":"change","path":"chapters/one.md","base_revision":"sha256:before","revision":"sha256:after","review_status":"pending","apply_state":"applied"}`)
	projectPayloads(p, "run",
		agentevent.AssistantDelta{Delta: "draft"},
		agentevent.ModelCompleted{Usage: agentschema.TokenUsage{PromptTokens: 100, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 75}, CompletionTokens: 20, TotalTokens: 120}, FinishReason: "tool_calls", RequestedTools: []string{"write"}},
		agentevent.ToolFinished{CallID: "call", Name: "write", Result: "written", Projection: &agentschema.ToolResult{DisplayContent: "written", ModelContent: "written", Details: receipt, Status: agentschema.ToolResultSuccess, Metadata: agentschema.ToolResultMetadata{OriginalModelBytes: 20, ReturnedModelBytes: 7, Target: "chapters/one.md"}, ResultRetention: agentschema.ToolResultProtected}},
		agentevent.ModelCompleted{Usage: agentschema.TokenUsage{PromptTokens: 80, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 40}, CompletionTokens: 10, TotalTokens: 90}, FinishReason: "stop"},
		agentevent.RunSettled{Status: agentschema.ResultCompleted},
	)
	p.Finalize(agentschema.ResultCompleted, "")
	idx := map[string]int{}
	for i, e := range *evs {
		idx[e.Type] = i
	}
	check(t, idx["workspace_change"] > 0 && idx["workspace_change"] < idx["tool_result"] && idx["token_usage"] < idx["done"] && (*evs)[idx["workspace_change"]].DataString("path") == "chapters/one.md" &&
		int(evFloat((*evs)[idx["token_usage"]].Data, "prompt_tokens")) == 180 && int(evFloat((*evs)[idx["token_usage"]].Data, "cached_prompt_tokens")) == 115, "usage/workspace=%#v", *evs)

	// 2. Streaming tool input without duplicating execution start + descriptor projection.
	p, evs = collect(nil)
	desc := &agenttool.ToolDescriptor{Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead, MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone, Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 4096, Presentation: agenttool.UniformToolPresentation(agenttool.ToolPresentationSearch)}
	projectPayloads(p, "run",
		agentevent.ToolInputStarted{CallID: "c1", ProviderCallID: "p1", ParentCallID: "parent1", Name: "read", Index: 2, Descriptor: desc},
		agentevent.ToolInputDelta{CallID: "c1", ProviderCallID: "p1", Name: "read", Delta: `{"path":"`},
		agentevent.ToolInputDelta{CallID: "c1", ProviderCallID: "p1", Name: "read", Delta: `draft.md"}`},
		agentevent.ToolStarted{CallID: "c1", ProviderCallID: "p1", Name: "read", Index: 2, Arguments: json.RawMessage(`{"path":"draft.md"}`), Descriptor: desc},
		agentevent.ToolFinished{CallID: "c1", ProviderCallID: "p1", Name: "read", Index: 2, Result: "draft", Descriptor: desc},
	)
	check(t, len(*evs) == 6 && (*evs)[2].DataString("target") == "draft.md" && (*evs)[5].DataString("parent_call_id") == "parent1" && eventDataToolPresentation((*evs)[0].Data).Call == agenttool.ToolPresentationSearch, "tool stream=%#v", *evs)

	// 3. Nested subagent metadata and missing-delta final repair.
	p, evs = collect(nil)
	src := agentevent.EventSource{Name: "reviewer", Path: []string{"root", "reviewer"}, InvocationID: "inv-2", InvocationType: "reviewer"}
	projectPayloads(p, "run",
		agentevent.NestedEvent{ParentCallID: "task-call", SessionID: "child", Source: src, Child: agentevent.Event{RunID: "c", Payload: agentevent.AssistantDelta{Delta: "Review "}}},
		agentevent.NestedEvent{ParentCallID: "task-call", SessionID: "child", Source: src, Child: agentevent.Event{RunID: "c", Payload: agentevent.AssistantFinal{Content: "Review complete"}}},
	)
	check(t, len(*evs) == 2 && (*evs)[0].DataString("content")+(*evs)[1].DataString("content") == "Review complete" && (*evs)[0].DataString("subagent_session_id") == "inv-2" && (*evs)[0].DataString("parent_call_id") == "task-call", "subagent=%#v", *evs)
	conv := &compactionStubConv{}
	p, evs = collect(conv)
	st := agentcompaction.CompactionState{ID: "cp-1", Revision: 3, Summary: "bounded", TokensAfter: 420, SourceMessageCount: 4}
	projectPayloads(p, "run", agentevent.CompactionStarted{ID: "cp-1"}, agentevent.CompactionCommitted{State: st, Metrics: agentcompaction.CompactionMetrics{CacheExpectedPrefixTokens: 800, CacheReadTokens: 600}})
	check(t, conv.state != nil && conv.state.ID == "cp-1" && evFloat((*evs)[1].Data, "cache_hit_ratio") == 0.75, "compaction=%#v %#v", conv.state, *evs)
	projectPayloads(p, "run",
		agentevent.CompactionRemoved{ID: "cp-1", Revision: 4},
		agentevent.ContextNormalized{RepairCount: 1, MessagesBefore: 4, MessagesAfter: 5},
		agentevent.GoalUpdated{Present: true, State: agentgoal.GoalState{ID: "g1", Objective: "Ship", Status: agentgoal.GoalActive, Revision: 2}},
		agentevent.GoalEvaluationFailed{GoalID: "g1", GoalRevision: 2, Code: "agent_runtime.goal_evaluation_failed", Detail: "bad json"},
		agentevent.TodoUpdated{State: agentevent.TodoState{Revision: 3, Items: []agentevent.TodoItem{{ID: "t1", Text: "Verify", Status: agentevent.TodoInProgress}}}},
		agentevent.InteractionRequested{Request: agentinteraction.InteractionRequest{ID: "ask-1", Kind: agentinteraction.InteractionAsk, AllowOther: true, Questions: []agentinteraction.InteractionQuestion{{ID: "dir", Prompt: "选择", Options: []agentinteraction.InteractionOption{{Value: "go", Label: "继续", Recommended: true}}}}}},
		agentevent.InteractionResolved{ID: "ask-1", Resolution: agentinteraction.InteractionResolution{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "dir", Values: []string{"go"}}}}},
		agentevent.InteractionRequested{Request: agentinteraction.InteractionRequest{ID: "perm-1", Kind: agentinteraction.InteractionPermission, Permission: &agentinteraction.PermissionPresentation{Tool: "bash", CallID: "c1", Mode: "write", Command: "go test ./...", Risk: "medium", CanRemember: true, RuleMatcherVersion: 3}}},
	)
	check(t, conv.state == nil && len(*evs) == 10 && (*evs)[3].Type == "context_normalizer" && (*evs)[4].Type == "goal_updated" && (*evs)[5].Type == "goal_evaluation_failed" &&
		(*evs)[6].Type == "todo_updated" && (*evs)[7].Type == "ask_pending" && (*evs)[8].DataString("status") == "answered" && (*evs)[9].DataString("kind") == "tool_approval", "caps=%#v", *evs)
}
func TestPublicEventProjectorTimingErrorCodesInteractiveAndPlan(t *testing.T) {
	for _, tc := range []struct {
		status agent.ResultStatus
		term   string
	}{{agentschema.ResultCompleted, "done"}, {agentschema.ResultFailed, "error"}, {agentschema.ResultAborted, "aborted"}, {agentschema.ResultIncomplete, "error"}} {
		p, evs := newCollectedProjector(nil, ChatRequest{CommandID: "c1", Message: "go", PlanMode: true, AttachedFiles: []agentschema.Attachment{{ID: "att-1", Name: "r.png", MediaType: "image/png", Size: 5, Path: "p", RuntimePath: "/abs"}}}, agentrun.Options{AgentKind: "ide", RootAgentName: "root"})
		start := time.Now().UTC().Add(-1500 * time.Millisecond)
		p.ProjectRunStarted("run-t", 1, "c1", "start", start)
		p.ProjectRunStarted("run-t", 2, "c1", "queued", start.Add(time.Second))
		p.Finalize(tc.status, "reason")
		raw, _ := json.Marshal((*evs)[0].Data)
		var acc struct{ Attachments []agentattachment.Descriptor }
		check(t, len(*evs) == 4 && (*evs)[0].DataString("delivery") == "start_turn" && (*evs)[2].Type == "execution_summary" && int64(evFloat((*evs)[2].Data, "duration_ms")) >= 1400 && (*evs)[3].Type == tc.term &&
			json.Unmarshal(raw, &acc) == nil && len(acc.Attachments) == 1 && acc.Attachments[0] == (agentattachment.Descriptor{ID: "att-1", Name: "r.png", MediaType: "image/png", Size: 5}), "timing %s=%#v", tc.status, *evs)
	}
	for _, reason := range []string{agentschema.ModelImageInputRejectedReason, agentschema.ModelRequestTooLargeReason, agentschema.ModelOutputTruncatedReason, agentschema.ModelContextWindowExceededReason} {
		p, evs := newCollectedProjector(nil, ChatRequest{}, agentrun.Options{})
		st := agentschema.ResultFailed
		if agentmodel.IsModelIncompleteTerminalReason(reason) {
			st = agentschema.ResultIncomplete
		}
		p.Finalize(st, reason)
		check(t, len(*evs) == 1 && (*evs)[0].DataString("code") == reason, "code %s=%#v", reason, *evs)
	}
	sp, sumEvs := newCollectedProjector(nil, ChatRequest{}, agentrun.Options{})
	sp.ProjectRunStarted("r1", 1, "c1", "start", time.Now().UTC().Add(-time.Second))
	sp.SummarizeRun(agentschema.ResultCompleted)
	sp.SummarizeRun(agentschema.ResultCompleted)
	check(t, len(*sumEvs) == 2 && (*sumEvs)[1].Type == "execution_summary", "SummarizeRun=%#v", *sumEvs)
	ip, root := NewPublicEventProjector(nil, ChatRequest{}, agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, RootAgentName: "game"}, nil), agentevent.EventSource{Name: "game", Path: []string{"game"}}
	projectPayloads(ip, "run",
		agentevent.AssistantDelta{Source: root, Delta: "Inspecting."}, agentevent.ToolInputStarted{Source: root, CallID: "r1", Name: "read"},
		agentevent.AssistantDelta{Source: root, Delta: "More."}, agentevent.ModelCompleted{Source: root, RequestedTools: []string{"read"}},
		agentevent.AssistantDelta{Source: root, Delta: "The door opened."}, agentevent.ToolInputStarted{Source: root, CallID: "s1", Name: "submit_interactive_turn"},
		agentevent.ModelCompleted{Source: root, RequestedTools: []string{"submit_interactive_turn"}},
	)
	c, th := ip.Output()
	check(t, c == "The door opened." && th == "Inspecting.More.", "interactive=%q/%q", c, th)
	msgs := []*agentschema.Message{
		agentschema.UserMessage("推开门"),
		{Role: agentschema.Assistant, ReasoningContent: "先查设定。", Content: "读资料。", ToolCalls: []agentschema.ToolCall{{ID: "c1", Function: agentschema.FunctionCall{Name: "read_lore"}}}},
		agentschema.ToolMessage(agentschema.TextToolResult("lore"), "c1"),
		{Role: agentschema.Assistant, Content: "门后传来脚步声。", ToolCalls: []agentschema.ToolCall{{ID: "c2", Function: agentschema.FunctionCall{Name: "submit_interactive_turn"}}}},
		agentschema.ToolMessage(agentschema.TextToolResult("ok"), "c2"),
	}
	outMsg, tr := ProjectCanonicalOutput(ChatRequest{}, agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, RootAgentName: "game"}, agentcanonical.OutputCommitRequest{Message: *agentschema.AssistantMessage("", nil), CompletedByTool: true, ContextMessages: msgs, ActiveUserIndex: 0})
	rawPlan := agentschema.AssistantMessage("<proposed_plan># P\n1. Step</proposed_plan>", nil)
	rawPlan.Extra = map[string]any{agentschema.ExtraKeyProviderContinuation: map[string]any{"v": 1}}
	planMsg, planTr := ProjectCanonicalOutput(ChatRequest{PlanMode: true}, agentrun.Options{AgentKind: agentrun.AgentKindIDE, RootAgentName: "w"}, agentcanonical.OutputCommitRequest{Message: *rawPlan})
	check(t, outMsg != nil && outMsg.Content == "门后传来脚步声。" && outMsg.ReasoningContent == "先查设定。读资料。" && tr != nil && planMsg != nil && planTr != nil && planMsg.Content == "" && planMsg.Extra[agentschema.ExtraKeyProviderContinuation] == nil, "canonical/plan failed")
	var pEvs []agentrun.Event
	emitPlan := func(ev agentplan.Event) { pEvs = append(pEvs, agentrun.Event{Type: ev.Type, Data: ev.Data}) }
	parser := agentplan.NewParser(agentplan.Metadata{RunID: "rp-1", AgentKind: agentrun.AgentKindIDE, AgentName: "DenovaAgent"}, emitPlan)
	vis := parser.Push(`旧<plan_questions>{}</plan_questions>后<proposed_`) + parser.Push("plan># 计划</proposed_plan>") + parser.Flush()
	check(t, vis == `旧<plan_questions>{}</plan_questions>后` && len(pEvs) == 2 && pEvs[1].DataString("content") == "# 计划" && pEvs[1].DataString("run_id") == "rp-1", "plan=%q evs=%#v", vis, pEvs)
	pEvs = nil
	parser2 := agentplan.NewParser(agentplan.Metadata{}, emitPlan)
	got := parser2.Push("a<proposed_plan># 未完成") + parser2.Flush()
	check(t, got == "a<proposed_plan># 未完成" && len(pEvs) == 2 && pEvs[1].DataString("status") == "error" && !agentplan.IsToolName("plan_questions") && !agentplan.IsToolName("plan_question"), "unclosed=%q evs=%#v", got, pEvs)
	longPlan := strings.Repeat("核对步骤。", 2000) + "尾部"
	rawArgs, _ := json.Marshal(map[string]string{"content": longPlan})
	pEvs = nil
	handled, ok := agentplan.EmitToolCall("proposed_plan", string(rawArgs), agentplan.Metadata{}, emitPlan)
	check(t, handled && ok && pEvs[0].DataString("content") == longPlan, "long plan failed")
}
func TestDisplayRecorderCyclesRetryAndInterleavedSubAgents(t *testing.T) {
	dir, sess := newChatTestSession(t, "cycles")
	type seg struct {
		Content string
		Cycle   int
	}
	live, root, child := map[string]seg{}, agentevent.EventSource{Name: "root"}, agentevent.EventSource{Name: "child", InvocationID: "child-s", Path: []string{"root", "child"}}
	for cycle := 1; cycle <= 2; cycle++ {
		p := NewPublicEventProjector(agentconversation.NewSessionConversation(sess), ChatRequest{}, agentrun.Options{}, func(ev agentrun.Event) {
			if ev.Type == "thinking" || ev.Type == "chunk" {
				id := ev.DataString(displaySegmentIDEventKey)
				check(t, id != "" && live[id].Content == "" && int(evFloat(ev.Data, "agent_cycle")) == cycle, "cycle %d bad id %q", cycle, id)
				live[id] = seg{ev.DataString("content"), cycle}
			}
		})
		p.ProjectRunStarted("same-run", cycle, "same-cmd", "follow_up", time.Now())
		projectPayloads(p, "same-run",
			agentevent.ThinkingDelta{Source: root, Delta: fmt.Sprintf("rt%d", cycle)}, agentevent.AssistantDelta{Source: root, Delta: fmt.Sprintf("rp%d", cycle)}, agentevent.ModelCompleted{Source: root, RequestedTools: []string{"read"}},
			agentevent.ThinkingDelta{Source: child, Delta: fmt.Sprintf("ct%d", cycle)}, agentevent.AssistantDelta{Source: child, Delta: fmt.Sprintf("ca%d", cycle)}, agentevent.ModelCompleted{Source: child},
			agentevent.ThinkingDelta{Source: root, Delta: fmt.Sprintf("rft%d", cycle)}, agentevent.AssistantDelta{Source: root, Delta: fmt.Sprintf("rfa%d", cycle)}, agentevent.ModelCompleted{Source: root},
		)
		p.Finalize(agentschema.ResultCompleted, "")
	}
	want, persisted := map[string]seg{}, map[string]seg{}
	for id, s := range live {
		if !strings.HasPrefix(s.Content, "rf") {
			want[id] = s
		}
	}
	for _, e := range reopenHistory(t, dir, sess.ID) {
		if e.Role == "thinking" || e.Role == "assistant" {
			persisted[e.ID] = seg{e.Content, e.AgentCycle}
		}
	}
	var skillIDs []string
	for cycle := 1; cycle <= 2; cycle++ {
		p := NewPublicEventProjector(nil, ChatRequest{}, agentrun.Options{}, func(ev agentrun.Event) {
			if ev.Type == "tool_call" {
				skillIDs = append(skillIDs, ev.DataString("id"))
			}
		})
		prep := AgentContextPreparation{ExplicitSkills: []novaskills.Invocation{{Name: "review", Instructions: "Review."}}}
		p.ProjectPreparedContext(agentschema.RunView{ID: "r", Cycle: cycle}, prep)
		p.ProjectPreparedContext(agentschema.RunView{ID: "r", Cycle: cycle}, prep)
	}
	check(t, len(live) == 12 && reflect.DeepEqual(persisted, want) && len(skillIDs) == 2 && skillIDs[0] != skillIDs[1], "cycles/skills failed")
	rDir, rSess := newChatTestSession(t, "retry")
	var retryEv agentrun.Event
	rp := NewPublicEventProjector(agentconversation.NewSessionConversation(rSess), ChatRequest{}, agentrun.Options{}, func(ev agentrun.Event) {
		if ev.Type == "model_retry" {
			retryEv = ev
		}
	})
	projectPayloads(rp, "run",
		agentevent.AssistantDelta{Delta: "Accepted. ", ResponseOrdinal: 1}, agentevent.ModelCompleted{},
		agentevent.ToolStarted{CallID: "ok-tool", Name: "read"}, agentevent.ToolFinished{CallID: "ok-tool", Name: "read", Result: "ok"},
		agentevent.ThinkingDelta{Delta: "Broken T", ResponseOrdinal: 2}, agentevent.AssistantDelta{Delta: "Broken A", ResponseOrdinal: 2},
		agentevent.ToolInputStarted{CallID: "bad-tool", Name: "write"},
		agentevent.ModelRetry{Attempt: 1, MaxAttempts: 3, Delay: time.Second, ResponseOrdinal: 2, OutputState: agentmodel.ModelOutputPartial, Reason: "net"},
		agentevent.AssistantDelta{Delta: "Recovered.", ResponseOrdinal: 3}, agentevent.ModelCompleted{},
	)
	rp.Finalize(agentschema.ResultCompleted, "")
	c, th := rp.Output()
	check(t, c == "Accepted. Recovered." && th == "" && len(retryEv.Data.(map[string]any)["discard_ids"].([]string)) == 3, "retry=%q/%q ev=%#v", c, th, retryEv)
	_ = rSess.Close()
	hasTool, hasProg := false, false
	for _, e := range reopenHistory(t, rDir, rSess.ID) {
		check(t, e.ID != "bad-tool" && e.Content != "Broken T" && e.Content != "Broken A", "retracted preview leaked: %#v", e)
		hasTool = hasTool || (e.ID == "ok-tool" && e.Status == "success")
		hasProg = hasProg || (e.Role == "assistant" && e.Content == "Accepted. " && e.DisplayPhase == session.DisplayPhaseProgress)
	}
	check(t, hasTool && hasProg, "retry restore missing accepted entries")
	_, iSess := newChatTestSession(t, "interleaved")
	ip2 := NewPublicEventProjector(agentconversation.NewSessionConversation(iSess), ChatRequest{}, agentrun.Options{AgentKind: "ide", RootAgentName: "root"}, nil)
	nested := func(sid string, pl agentevent.EventPayload) agentevent.EventPayload {
		return agentevent.NestedEvent{Source: agentevent.EventSource{Name: "gp", Path: []string{"root", "gp"}, InvocationID: sid, InvocationType: "task"}, Child: agentevent.Event{RunID: "c-" + sid, Payload: pl}}
	}
	projectPayloads(ip2, "r1",
		nested("a", agentevent.ThinkingDelta{Delta: "AT1 "}), nested("b", agentevent.ThinkingDelta{Delta: "BT1 "}),
		nested("a", agentevent.ThinkingDelta{Delta: "AT2"}), nested("b", agentevent.ThinkingDelta{Delta: "BT2"}),
		nested("a", agentevent.AssistantDelta{Delta: "AA1 "}), nested("b", agentevent.AssistantDelta{Delta: "BA1 "}),
		nested("a", agentevent.AssistantDelta{Delta: "AA2"}), nested("b", agentevent.AssistantDelta{Delta: "BA2"}),
		nested("a", agentevent.RunSettled{}), nested("b", agentevent.RunSettled{}),
	)
	ip2.Finalize(agentschema.ResultCompleted, "")
	gotSub := map[string]map[string]string{}
	for _, e := range iSess.History() {
		if e.SubAgent {
			if gotSub[e.SubAgentSessionID] == nil {
				gotSub[e.SubAgentSessionID] = map[string]string{}
			}
			gotSub[e.SubAgentSessionID][e.Role] = e.Content
		}
	}
	check(t, reflect.DeepEqual(gotSub, map[string]map[string]string{"a": {"thinking": "AT1 AT2", "assistant": "AA1 AA2"}, "b": {"thinking": "BT1 BT2", "assistant": "BA1 BA2"}}), "interleaved=%#v", gotSub)
}

type stubTurnConv struct {
	budget      agentcontext.Budget
	invocations []novaskills.Invocation
	pending     *session.Interruption
}

func (c stubTurnConv) ResolveExplicitSkills(context.Context, string) ([]novaskills.Invocation, error) {
	return append([]novaskills.Invocation(nil), c.invocations...), nil
}
func (stubTurnConv) AssembleModelContext(ctx context.Context, _ string, in agentcontext.ModelContextInput) (agentcontext.ModelContextResult, error) {
	assembled, err := agentcontext.NewAssembler(in.Budget).Assemble(ctx, agentcontext.AssembleRequest{Messages: []*agentschema.Message{agentschema.UserMessage(in.UserMessage)}, Fragments: in.Fragments})
	return agentcontext.ModelContextResult{Messages: assembled.Messages, Context: assembled}, err
}
func (stubTurnConv) AppendAssistant(string) error                 { return nil }
func (stubTurnConv) MarkInterrupted(string, string, string) error { return nil }
func (c stubTurnConv) PendingInterruption() *session.Interruption { return c.pending }
func (stubTurnConv) ResolveInterruption(string) error             { return nil }
func (c stubTurnConv) ModelContextBudget() agentcontext.Budget    { return c.budget }

var fixedCaptureTime = time.Date(2026, 7, 24, 7, 30, 20, 0, time.UTC)

func lastUserText(t *testing.T, msgs []*agentschema.Message) string {
	t.Helper()
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i] != nil && msgs[i].Role == agentschema.User {
			return msgs[i].Content
		}
	}
	t.Fatal("no user message in assembled context")
	return ""
}

func TestTurnContextProjectionFragmentsReferencesAndLimits(t *testing.T) {
	ctx, ws := context.Background(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, "references"), 0o755)
	_ = os.MkdirAll(filepath.Join(ws, "chapters"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "references", "voice.md"), []byte("reference body"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "chapters", "ch01.md"), []byte("第一章正文"), 0o644)
	_, _ = lore.NewStore(ws).Create(lore.ItemInput{ID: "hero", Type: "character", Name: "Hero", Content: "lore body"})
	svc, defConv := book.NewService(ws), stubTurnConv{budget: agentcontext.DefaultBudget()}

	turn := must(PrepareAgentContext(ctx, defConv, ChatRequest{
		Message: "Revise the scene", PlanMode: true, WritingSkill: "novel-standard",
		References: []string{"references/voice.md", "chapters/ch01.md", "chapters/ch01.md", "chapters/missing.md"}, LoreReferences: []string{"hero"},
		Selections: []TextSelectionRef{{FileName: "chapter.md", StartLine: 2, EndLine: 4, Content: "selected body"}}, StyleScenes: []string{" 激烈打斗 ", "悬疑推理", "激烈打斗", ""},
		ImagePresetID: "realistic", ImagePreset: ImagePresetContext{ID: "realistic", Name: "写实", ToolRequestPrompt: "真实光影"}, ResolvedReviewFeedback: agentreview.Context{{ID: "c1", Body: "review body"}},
	}, svc, ws, fixedCaptureTime))(t)
	got := lastUserText(t, turn.ModelContext.Messages)
	for _, want := range []string{"[Plan Mode]", "<proposed_plan>", "[Context Boundary]", "reference body", "第一章正文", "Read failed:", "lore body", "selected body", "review body", "novel-standard", "激烈打斗, 悬疑推理", "# Current User Request (Highest Priority)"} {
		check(t, strings.Contains(got, want), "assembled input missing %q", want)
	}
	itemIDs, deletedIDs := parseWriteLoreItemsToolResult("write_lore_items", "item_ids: [\"a\",\"b\"]\ndeleted_ids: [\"c\"]")
	check(t, strings.HasSuffix(strings.TrimSpace(got), "Revise the scene") && strings.Count(got, "# @chapters/ch01.md") == 1 && !strings.Contains(got, "真实光影") && !strings.Contains(got, "<plan_questions>...") &&
		strings.Join(itemIDs, ",") == "a,b" && strings.Join(deletedIDs, ",") == "c" && shouldResumeInterruptedRequest("继续") && shouldResumeInterruptedRequest("继续刚才的任务") && !shouldResumeInterruptedRequest("写下一章"), "turn/lore/resume mismatch")

	pendConv := stubTurnConv{budget: agentcontext.DefaultBudget(), pending: &session.Interruption{ID: "int-7", Status: session.InterruptionPending, UserMessage: "Draft ending", AssistantContent: "Door opened", Reason: agentrun.AbortReasonUserRequested}}
	resumed := must(PrepareAgentContext(ctx, pendConv, ChatRequest{Message: "Continue.", ResumeInterruptionID: "int-7"}, nil, "", fixedCaptureTime))(t)
	_, err := PrepareAgentContext(ctx, pendConv, ChatRequest{Message: "Continue.", ResumeInterruptionID: "stale"}, nil, "", fixedCaptureTime)
	pReal, _ := PrepareAgentContext(ctx, defConv, ChatRequest{Message: "继续"}, nil, "/ws", time.Date(2026, 8, 13, 9, 45, 30, 0, time.FixedZone("UTC+08:00", 8*3600)))
	pStruct, _ := PrepareAgentContext(ctx, defConv, ChatRequest{Message: "compact"}, nil, "/ws", time.Time{})
	check(t, resumed.ResumeInterruption != nil && strings.Contains(lastUserText(t, resumed.ModelContext.Messages), "[Interrupted Run Recovery]") && errors.Is(err, ErrInterruptionNotPending) &&
		strings.Contains(lastUserText(t, pReal.ModelContext.Messages), "Captured at: 2026-08-13T09:45:30+08:00") && !strings.Contains(lastUserText(t, pStruct.ModelContext.Messages), "Captured at:") && ReferenceFileByteLimit > 128<<10, "resume/clock/limit failed")

	largeBody := strings.Repeat("x", 96<<10)
	_ = os.WriteFile(filepath.Join(ws, "references", "large.md"), []byte(largeBody), 0o644)
	tLarge, _ := PrepareAgentContext(ctx, defConv, ChatRequest{Message: "参考", References: []string{"references/large.md"}}, svc, ws, fixedCaptureTime)
	_ = os.WriteFile(filepath.Join(ws, "references", "over.md"), []byte(strings.Repeat("边界内容", 256)), 0o644)
	tight := agentcontext.DefaultBudget()
	tight.MaxFragmentBytes, tight.MaxTotalBytes = 257, 8<<10
	tOver, _ := PrepareAgentContext(ctx, stubTurnConv{budget: tight}, ChatRequest{Message: "参考", References: []string{"references/over.md"}}, svc, ws, fixedCaptureTime)
	m := lastUserText(t, tOver.ModelContext.Messages)
	smallBudget := agentcontext.DefaultBudget()
	smallBudget.MaxTotalBytes = 1024
	_, err = PrepareAgentContext(ctx, stubTurnConv{budget: smallBudget, invocations: []novaskills.Invocation{{Name: "alpha", Instructions: strings.Repeat("A ", 200)}}}, ChatRequest{Message: "/alpha"}, nil, "", time.Time{})
	skPrep := must(PrepareAgentContext(ctx, stubTurnConv{budget: agentcontext.DefaultBudget(), invocations: []novaskills.Invocation{{Name: "alpha", Instructions: "# Skill: alpha\nALPHA_BODY"}}}, ChatRequest{Message: "/alpha"}, nil, "", time.Time{}))(t)
	comp, _ := prompts.ComposeInstruction(&config.Config{}, nil, prompts.IDEStoryTeller{})
	analysis := must(BuildInspectedContextAnalysis(&config.Config{}, config.AgentKindIDE, "ide", comp, agent.Inspection{ModelRequest: agentmodel.ModelRequestInspection{Messages: append([]*agentschema.Message{agentschema.SystemMessage(comp.Instruction())}, skPrep.ModelContext.Messages...)}}))(t)
	check(t, strings.Contains(lastUserText(t, tLarge.ModelContext.Messages), largeBody) && !strings.Contains(lastUserText(t, tLarge.ModelContext.Messages), "Content truncated") &&
		strings.Contains(m, "Content truncated;") && strings.Count(m, "```") == 2 && !strings.ContainsRune(m, '\uFFFD') &&
		err != nil && strings.Contains(err.Error(), "source=turn.skill.explicit") && strings.Contains(analysis.ContextMessages[len(analysis.ContextMessages)-1].Content, "ALPHA_BODY"), "limits/skills failed")
}

func TestSessionConversationTurnAssemblyAndCommitInvariants(t *testing.T) {
	ctx := context.Background()
	_, sess := newChatTestSession(t, "turn-budget")
	maxFrag, maxTotal := 256, 4096
	cfg := &config.Config{AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{MaxFragmentBytes: &maxFrag, MaxTotalInjectedBytes: &maxTotal}}}
	conv := agentconversation.NewSessionConversationForAgentWithRuntimeContexts(sess, cfg, config.AgentKindIDE, "Stable", strings.Repeat("s-", 20), "Dynamic", strings.Repeat("d-", 80))
	conv.BindAgentCycleIdentity(agentrun.CycleIdentity{CommandID: "c1", OperationID: "o1", Cycle: 1})
	prep := must(PrepareAgentContext(ctx, conv, ChatRequest{Message: "修改这一章", References: []string{"chapters/ch01.md"}}, nil, "", fixedCaptureTime))(t)
	check(t, sess.MessageCountTotal() == 0 && prep.ModelContext.Context.InjectedBytes <= maxTotal && agentcontext.CommitModelInput(ctx, conv, prep.OriginalMessage, prep.ModelContext) == nil, "prep/commit failed")
	vis := sess.History()
	check(t, len(vis) == 1 && vis[0].Content == "修改这一章" && len(vis[0].UserReferences) == 1 && vis[0].UserReferences[0].Label == "chapters/ch01.md", "hist=%#v", vis)

	_, sLore := newChatTestSession(t, "lore-trunc")
	cLore := agentconversation.NewSessionConversationForAgentWithRuntimeContexts(sLore, &config.Config{Language: "en-US"}, config.AgentKindIDE, "Lore", strings.Repeat("canon ", 100), "", "")
	_, err := cLore.AssembleModelContext(ctx, "go", agentcontext.ModelContextInput{UserMessage: "go", Budget: agentcontext.Budget{MaxFragmentBytes: 128}})
	check(t, err != nil && strings.Contains(err.Error(), "will not be truncated"), "lore err=%v", err)

	_, sMat := newChatTestSession(t, "materialized")
	id := agentrun.CycleIdentity{CommandID: "mc", OperationID: "mo", Cycle: 1}
	att := agentschema.Attachment{ID: "att_0123456789abcdef0123456789abcdef", Name: "ref.png", MediaType: "image/png", Size: 8, Path: "/s/ref.png", SHA256: "d"}
	intent, _ := session.NewDomainCommitIntent(session.DomainCommitIdentity{CommandID: "mc", OperationID: "mo", Cycle: 1}, agentschema.UserMessageWithAttachments("继续写", []agentschema.Attachment{att}), session.MessageMetadata{AgentKind: config.AgentKindIDE})
	_, _ = sMat.CommitDomainMessage(intent)
	cMat := agentconversation.NewSessionConversationForAgent(sMat, &config.Config{}, config.AgentKindIDE)
	cMat.BindAgentCycleIdentity(id)
	assembled := must(cMat.AssembleModelContext(ctx, "继续写", agentcontext.ModelContextInput{UserMessage: "继续写", Attachments: []agentschema.Attachment{att}, Budget: cMat.ModelContextBudget(), Fragments: []agentcontext.Fragment{{ID: "sel", Source: "editor.selection", Title: "选区", Purpose: "edit", Content: "第一段", Placement: agentcontext.PlacementFinalUserPrefix, Included: true}}}))(t)
	check(t, len(assembled.Messages) == 1 && len(assembled.Messages[0].Attachments) == 1 && assembled.Messages[0].Content != "继续写" && agentcontext.CommitModelInput(ctx, cMat, "other", assembled) == nil && len(sMat.History()) == 1, "materialized failed")

	_, sCAS := newChatTestSession(t, "cas")
	cCAS := agentconversation.NewSessionConversationForAgent(sCAS, &config.Config{}, config.AgentKindIDE)
	cCAS.BindAgentCycleIdentity(id)
	stale, _ := cCAS.AssembleModelContext(ctx, "stale", agentcontext.ModelContextInput{UserMessage: "stale", Budget: cCAS.ModelContextBudget()})
	_ = sCAS.AppendContextMessage(agentschema.UserMessage("concurrent"))
	_, sNoID := newChatTestSession(t, "no-id")
	cNoID := agentconversation.NewSessionConversationForAgent(sNoID, &config.Config{}, config.AgentKindIDE)
	noIDRes, _ := cNoID.AssembleModelContext(ctx, "analysis", agentcontext.ModelContextInput{UserMessage: "analysis", Budget: cNoID.ModelContextBudget()})
	check(t, errors.Is(agentcontext.CommitModelInput(ctx, cCAS, "stale", stale), session.ErrContextRevisionConflict) && errors.Is(agentcontext.CommitModelInput(ctx, cNoID, "analysis", noIDRes), agentconversation.ErrMissingAgentCycleIdentity), "cas/noid failed")
}

func TestContextAnalysisCapacityContinuationAndMiddlewares(t *testing.T) {
	maxOutput, disableTool := 4000, false
	cfg := &config.Config{OpenAIContextWindowTokens: 10_000, AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{ToolResultContextEnabled: &disableTool}}}
	analysis := must(BuildInspectedContextAnalysis(cfg, config.AgentKindIDE, "ide", prompts.SystemPromptComposition{}, agent.Inspection{ModelRequest: agentmodel.ModelRequestInspection{Messages: []*agentschema.Message{agentschema.UserMessage("short request")}, Options: agentmodel.Options{MaxTokens: &maxOutput}}}))(t)
	check(t, analysis.ReservedCompletionTokens == 2500 && analysis.ReservedToolResultTokens == 0 && analysis.ProjectedTokenEstimate == analysis.TokenEstimate+2500, "capacity=%+v", analysis)

	mcfg := providers.ModelConfig{Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses, Model: "gpt-5.6", BaseURL: "https://api.openai.com/v1"}
	cont := must(providers.NewContinuation(mcfg, []json.RawMessage{json.RawMessage(`{"id":"r1","type":"reasoning","encrypted_content":"must-not-leak"}`)}))(t)
	msg := agentschema.AssistantMessage("Inspecting.", []agentschema.ToolCall{{ID: "c1", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}})
	msg.ReasoningContent, msg.Extra = "Need contents.", map[string]any{providers.ExtraKeyContinuation: cont}
	part := contextAnalysisPartFromMessage("m1", "test", "resp", msg)
	wantKinds := []string{"reasoning", "body", "tool_call", "provider_continuation"}
	check(t, len(part.Parts) == len(wantKinds), "parts=%#v", part.Parts)
	for i, k := range wantKinds {
		check(t, part.Parts[i].Kind == k, "part[%d]=%q want=%q", i, part.Parts[i].Kind, k)
	}
	cp := part.Parts[3]
	check(t, !strings.Contains(cp.Title+cp.Note+cp.Content, "must-not-leak") && strings.Contains(cp.Note, "provider=openai") && strings.Contains(cp.Note, "protocol=openai-responses"), "cont=%#v", cp)

	mws := NewModelContextMiddlewares(toolresult.ContextPolicy{Enabled: true})
	_, ok0 := mws[0].(*modelHistoryProjectionMiddleware)
	_, ok1 := mws[1].(*contextNormalizerMiddleware)
	maxMW := NewDefaultMaxTokensMiddleware(4096)
	_, defCall, _ := maxMW.BeforeModelCall(context.Background(), &agentmodel.ModelCall{}, &agentmiddleware.ModelContext{})
	_, ovCall, _ := maxMW.BeforeModelCall(context.Background(), &agentmodel.ModelCall{Options: []agentmodel.ModelOption{agentmodel.WithMaxTokens(512)}}, &agentmiddleware.ModelContext{})
	defTok, ovTok := agentmodel.GetCommonOptions(&agentmodel.Options{}, defCall.Options...).MaxTokens, agentmodel.GetCommonOptions(&agentmodel.Options{}, ovCall.Options...).MaxTokens
	check(t, len(mws) == 2 && ok0 && ok1 && defTok != nil && *defTok == 4096 && ovTok != nil && *ovTok == 512, "mws/maxTokens failed")

	oldCall, curCall := agentschema.ToolCall{ID: "hist", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}, agentschema.ToolCall{ID: "cur", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}
	histAns, curMsg := agentschema.AssistantMessage("old answer", nil), agentschema.AssistantMessage("", []agentschema.ToolCall{curCall})
	histAns.ReasoningContent, curMsg.ReasoningContent = "hist reasoning", "cur reasoning"
	_, projected, err := NewModelContextMiddlewares(toolresult.ContextPolicy{Enabled: false})[0].BeforeModelCall(context.Background(), &agentmodel.ModelCall{Messages: []*agentschema.Message{
		agentschema.UserMessage("old"), agentschema.AssistantMessage("", []agentschema.ToolCall{oldCall}),
		{Role: agentschema.ToolRole, ToolCallID: "hist", ToolName: "read", Content: "old res"}, histAns,
		agentschema.UserMessage("cur"), curMsg, {Role: agentschema.ToolRole, ToolCallID: "cur", ToolName: "read", Content: "cur res"},
	}}, &agentmiddleware.ModelContext{})
	mc := &agentmiddleware.ModelContext{}
	_, norm, err2 := mws[1].BeforeModelCall(context.Background(), &agentmodel.ModelCall{Messages: []*agentschema.Message{agentschema.SystemMessage("s"), agentschema.AssistantMessage("", []agentschema.ToolCall{oldCall})}}, mc)
	metrics, ok := mc.ContextNormalization()
	check(t, err == nil && len(projected.Messages) == 5 && projected.Messages[1].ReasoningContent == "hist reasoning" && projected.Messages[3].ReasoningContent == "cur reasoning" && projected.Messages[4].ToolCallID == "cur" &&
		err2 == nil && len(norm.Messages) == 3 && ok && metrics == (agentmiddleware.ContextNormalizationMetrics{RepairCount: 1, MessagesBefore: 2, MessagesAfter: 3}), "proj/norm failed")
}

func TestProjectorStreamingToolTargetLateFieldStaysLinear(t *testing.T) {
	var emitted []agentrun.Event
	p := NewPublicEventProjector(nil, ChatRequest{}, agentrun.Options{}, func(ev agentrun.Event) {
		emitted = append(emitted, ev)
	})
	meta := agentEventMetadata{}
	p.upsertToolInput(meta, "call-1", "prov-1", "", "write_file", 0, nil, `{"content":"`, true)
	chunk := strings.Repeat("a", 64)
	started := time.Now()
	for range 1000 {
		p.upsertToolInput(meta, "call-1", "prov-1", "", "write_file", 0, nil, chunk, true)
	}
	p.upsertToolInput(meta, "call-1", "prov-1", "", "write_file", 0, nil, `","path":"chapters/ch01.md"}`, true)
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("streaming tool target probing took %v (expected linear performance)", elapsed)
	}
	var targets []string
	for _, ev := range emitted {
		if ev.Type == "tool_target" {
			if m, _ := ev.Data.(map[string]any); m != nil {
				if target, _ := m["target"].(string); target != "" {
					targets = append(targets, target)
				}
			}
		}
	}
	check(t, len(targets) == 1 && targets[0] == "chapters/ch01.md", "targets=%v", targets)
}
