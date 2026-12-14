package chat

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	agentattachment "denova/internal/agents/attachment"
	agentconversation "denova/internal/agents/conversation"
	agentplan "denova/internal/agents/plan"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"

	"github.com/alfredxw/denova/agent"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func newChatTestSession(t *testing.T, id string) (string, *session.Session) {
	t.Helper()
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sess, err := store.GetOrCreate(id)
	if err != nil {
		t.Fatal(err)
	}
	return dir, sess
}

type compactionStubConv struct {
	Conversation
	state *agentcompaction.CompactionState
}

func (c *compactionStubConv) BindAgentCompaction(s *agentcompaction.CompactionState) error {
	c.state = s
	return nil
}

func TestPublicEventProjectorAbortAndInterruptions(t *testing.T) {
	// User-requested abort records resumable interruption and cancels pending tool; unexpected abort does not.
	for _, tc := range []struct {
		name       string
		reason     string
		wantPend   bool
		wantStatus string
	}{
		{"user_abort", agentrun.AbortReasonUserRequested, true, "cancelled"},
		{"shutdown_abort", "runtime_shutdown", false, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, sess := newChatTestSession(t, tc.name)
			p := NewPublicEventProjector(agentconversation.NewSessionConversation(sess), ChatRequest{Message: "Write opening"}, agentrun.Options{}, func(agentrun.Event) {})
			p.Project(agentevent.Event{RunID: "run", Payload: agentevent.AssistantDelta{Delta: "The door opened"}})
			p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ToolInputStarted{CallID: "call-1", Name: "read"}})
			p.Finalize(agentschema.ResultAborted, tc.reason)

			pend := sess.PendingInterruption()
			if (pend != nil) != tc.wantPend {
				t.Fatalf("pending=%#v want=%t", pend, tc.wantPend)
			}
			if tc.wantPend && (pend.UserMessage != "Write opening" || pend.AssistantContent != "The door opened") {
				t.Fatalf("interruption=%#v", pend)
			}
			found := false
			for _, e := range sess.History() {
				if e.Role == "tool_call" && e.ID == "call-1" {
					found = true
					if e.Status != tc.wantStatus {
						t.Fatalf("tool status=%q want=%q", e.Status, tc.wantStatus)
					}
				}
			}
			if !found {
				t.Fatal("missing tool call in display history")
			}
		})
	}
}

func TestPublicEventProjectorToolsUsageSubAgentsAndCapabilities(t *testing.T) {
	// 1. Usage aggregation + workspace_change + tool_result ordering.
	var events []agentrun.Event
	opts := agentrun.Options{AgentKind: "ide", ProjectID: "project", TaskID: "task", RootAgentName: "root"}
	p := NewPublicEventProjector(nil, ChatRequest{}, opts, func(ev agentrun.Event) { events = append(events, ev) })
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.AssistantDelta{Delta: "draft"}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ModelCompleted{
		Usage: agentschema.TokenUsage{PromptTokens: 100, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 75}, CompletionTokens: 20, TotalTokens: 120},
		FinishReason: "tool_calls", RequestedTools: []string{"write"},
	}})
	receipt := json.RawMessage(`{"schema":"workspace_change.tool_result.v1","status":"applied","change_group_id":"group","review_thread_id":"review-run","change_set_id":"change","path":"chapters/one.md","base_revision":"sha256:before","revision":"sha256:after","review_status":"pending","apply_state":"applied"}`)
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ToolFinished{
		CallID: "call", Name: "write", Result: "written",
		Projection: &agentschema.ToolResult{DisplayContent: "written", ModelContent: "written", Details: receipt, Status: agentschema.ToolResultSuccess, Metadata: agentschema.ToolResultMetadata{OriginalModelBytes: 20, ReturnedModelBytes: 7, Target: "chapters/one.md"}, ResultRetention: agentschema.ToolResultProtected},
	}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ModelCompleted{
		Usage: agentschema.TokenUsage{PromptTokens: 80, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 40}, CompletionTokens: 10, TotalTokens: 90},
		FinishReason: "stop",
	}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.RunSettled{Status: agentschema.ResultCompleted}})
	p.Finalize(agentschema.ResultCompleted, "")
	idx := map[string]int{}
	for i, e := range events {
		idx[e.Type] = i
	}
	if idx["workspace_change"] == 0 || idx["workspace_change"] > idx["tool_result"] || idx["token_usage"] > idx["done"] ||
		events[idx["workspace_change"]].DataString("path") != "chapters/one.md" ||
		eventDataInt(events[idx["token_usage"]].Data, "prompt_tokens") != 180 ||
		eventDataInt(events[idx["token_usage"]].Data, "cached_prompt_tokens") != 115 {
		t.Fatalf("usage/workspace ordering failed: %#v", events)
	}

	// 2. Streaming tool input without duplicating execution start + descriptor projection.
	events = nil
	p = NewPublicEventProjector(nil, ChatRequest{}, opts, func(ev agentrun.Event) { events = append(events, ev) })
	desc := &agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead, MutationScope: agenttool.ToolMutationNone,
		PostCheck: agenttool.ToolPostCheckNone, Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 4096,
		Presentation: agenttool.UniformToolPresentation(agenttool.ToolPresentationSearch),
	}
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ToolInputStarted{CallID: "c1", ProviderCallID: "p1", ParentCallID: "parent1", Name: "read", Index: 2, Descriptor: desc}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ToolInputDelta{CallID: "c1", ProviderCallID: "p1", Name: "read", Delta: `{"path":"`}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ToolInputDelta{CallID: "c1", ProviderCallID: "p1", Name: "read", Delta: `draft.md"}`}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ToolStarted{CallID: "c1", ProviderCallID: "p1", Name: "read", Index: 2, Arguments: json.RawMessage(`{"path":"draft.md"}`), Descriptor: desc}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ToolFinished{CallID: "c1", ProviderCallID: "p1", Name: "read", Index: 2, Result: "draft", Descriptor: desc}})
	wantTypes := []string{"tool_call", "tool_args_delta", "tool_target", "tool_args_delta", "tool_started", "tool_result"}
	if len(events) != len(wantTypes) || events[2].DataString("target") != "draft.md" || events[5].DataString("parent_call_id") != "parent1" || eventDataToolPresentation(events[0].Data).Call != agenttool.ToolPresentationSearch {
		t.Fatalf("tool stream projection failed: %#v", events)
	}

	// 3. Nested subagent metadata and missing-delta final repair.
	events = nil
	p = NewPublicEventProjector(nil, ChatRequest{}, opts, func(ev agentrun.Event) { events = append(events, ev) })
	src := agentevent.EventSource{Name: "reviewer", Path: []string{"root", "reviewer"}, InvocationID: "inv-2", InvocationType: "reviewer"}
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.NestedEvent{ParentCallID: "task-call", SessionID: "child", Source: src, Child: agentevent.Event{RunID: "c", Payload: agentevent.AssistantDelta{Delta: "Review "}}}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.NestedEvent{ParentCallID: "task-call", SessionID: "child", Source: src, Child: agentevent.Event{RunID: "c", Payload: agentevent.AssistantFinal{Content: "Review complete"}}}})
	if len(events) != 2 || events[0].DataString("content")+events[1].DataString("content") != "Review complete" || events[0].DataString("subagent_session_id") != "inv-2" || events[0].DataString("parent_call_id") != "task-call" {
		t.Fatalf("subagent projection failed: %#v", events)
	}

	// 4. Compaction binding/edges, normalizer telemetry, Ask/Permission/Goal/Todo projections.
	conv := &compactionStubConv{}
	events = nil
	p = NewPublicEventProjector(conv, ChatRequest{}, opts, func(ev agentrun.Event) { events = append(events, ev) })
	st := agentcompaction.CompactionState{ID: "cp-1", Revision: 3, Summary: "bounded", TokensAfter: 420, SourceMessageCount: 4}
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.CompactionStarted{ID: "cp-1"}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.CompactionCommitted{State: st, Metrics: agentcompaction.CompactionMetrics{CacheExpectedPrefixTokens: 800, CacheReadTokens: 600}}})
	if conv.state == nil || conv.state.ID != "cp-1" || eventDataFloat(events[1].Data, "cache_hit_ratio") != 0.75 {
		t.Fatalf("compaction bind/metrics failed: %#v %#v", conv.state, events)
	}
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.CompactionRemoved{ID: "cp-1", Revision: 4}})
	if conv.state != nil {
		t.Fatal("compaction not cleared on removal")
	}
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.ContextNormalized{RepairCount: 1, MessagesBefore: 4, MessagesAfter: 5}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.GoalUpdated{Present: true, State: agentgoal.GoalState{ID: "g1", Objective: "Ship", Status: agentgoal.GoalActive, Revision: 2}}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.GoalEvaluationFailed{GoalID: "g1", GoalRevision: 2, Code: "agent_runtime.goal_evaluation_failed", Detail: "bad json"}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.TodoUpdated{State: agentevent.TodoState{Revision: 3, Items: []agentevent.TodoItem{{ID: "t1", Text: "Verify", Status: agentevent.TodoInProgress}}}}})
	askReq := agentinteraction.InteractionRequest{ID: "ask-1", Kind: agentinteraction.InteractionAsk, AllowOther: true, Questions: []agentinteraction.InteractionQuestion{{ID: "dir", Prompt: "选择", Options: []agentinteraction.InteractionOption{{Value: "go", Label: "继续", Recommended: true}}}}}
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.InteractionRequested{Request: askReq}})
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.InteractionResolved{ID: "ask-1", Resolution: agentinteraction.InteractionResolution{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "dir", Values: []string{"go"}}}}}})
	permReq := agentinteraction.InteractionRequest{ID: "perm-1", Kind: agentinteraction.InteractionPermission, Permission: &agentinteraction.PermissionPresentation{Tool: "bash", CallID: "c1", Mode: "write", Command: "go test ./...", Risk: "medium", CanRemember: true, RuleMatcherVersion: 3}}
	p.Project(agentevent.Event{RunID: "run", Payload: agentevent.InteractionRequested{Request: permReq}})
	if len(events) != 10 || events[3].Type != "context_normalizer" || events[4].Type != "goal_updated" || events[5].Type != "goal_evaluation_failed" ||
		events[6].Type != "todo_updated" || events[7].Type != "ask_pending" || events[8].DataString("status") != "answered" || events[9].DataString("kind") != "tool_approval" {
		t.Fatalf("capability events mismatch: %#v", events)
	}
}

func TestPublicEventProjectorTimingErrorCodesInteractiveAndPlan(t *testing.T) {
	// 1. Run timing, start->start_turn delivery, attachments descriptor, and model error codes.
	for _, tc := range []struct {
		status agent.ResultStatus
		term   string
	}{
		{agentschema.ResultCompleted, "done"}, {agentschema.ResultFailed, "error"}, {agentschema.ResultAborted, "aborted"}, {agentschema.ResultIncomplete, "error"},
	} {
		var evs []agentrun.Event
		p := NewPublicEventProjector(nil, ChatRequest{
			CommandID: "c1", Message: "go", PlanMode: true,
			AttachedFiles: []agentschema.Attachment{{ID: "att-1", Name: "r.png", MediaType: "image/png", Size: 5, Path: "p", RuntimePath: "/abs"}},
		}, agentrun.Options{AgentKind: "ide", RootAgentName: "root"}, func(e agentrun.Event) { evs = append(evs, e) })
		start := time.Now().UTC().Add(-1500 * time.Millisecond)
		p.ProjectRunStarted("run-t", 1, "c1", "start", start)
		p.ProjectRunStarted("run-t", 2, "c1", "queued", start.Add(time.Second))
		p.Finalize(tc.status, "reason")
		if len(evs) != 4 || evs[0].DataString("delivery") != "start_turn" || evs[2].Type != "execution_summary" || eventDataInt64(evs[2].Data, "duration_ms") < 1400 || evs[3].Type != tc.term {
			t.Fatalf("timing mismatch for %s: %#v", tc.status, evs)
		}
		raw, _ := json.Marshal(evs[0].Data)
		var acc struct{ Attachments []agentattachment.Descriptor }
		if json.Unmarshal(raw, &acc) != nil || len(acc.Attachments) != 1 || acc.Attachments[0] != (agentattachment.Descriptor{ID: "att-1", Name: "r.png", MediaType: "image/png", Size: 5}) {
			t.Fatalf("attachment descriptor mismatch: %s", raw)
		}
	}
	for _, reason := range []string{agentschema.ModelImageInputRejectedReason, agentschema.ModelRequestTooLargeReason, agentschema.ModelOutputTruncatedReason, agentschema.ModelContextWindowExceededReason} {
		var evs []agentrun.Event
		p := NewPublicEventProjector(nil, ChatRequest{}, agentrun.Options{}, func(e agentrun.Event) { evs = append(evs, e) })
		st := agentschema.ResultFailed
		if agentmodel.IsModelIncompleteTerminalReason(reason) {
			st = agentschema.ResultIncomplete
		}
		p.Finalize(st, reason)
		if len(evs) != 1 || evs[0].DataString("code") != reason {
			t.Fatalf("error code mismatch for %s: %#v", reason, evs)
		}
	}
	// SummarizeRun is idempotent without closing terminal state.
	var sumEvs []agentrun.Event
	sp := NewPublicEventProjector(nil, ChatRequest{}, agentrun.Options{}, func(e agentrun.Event) { sumEvs = append(sumEvs, e) })
	sp.ProjectRunStarted("r1", 1, "c1", "start", time.Now().UTC().Add(-time.Second))
	sp.SummarizeRun(agentschema.ResultCompleted)
	sp.SummarizeRun(agentschema.ResultCompleted)
	if len(sumEvs) != 2 || sumEvs[1].Type != "execution_summary" {
		t.Fatalf("SummarizeRun events=%#v", sumEvs)
	}

	// 2. Interactive preamble reclassification + narrative after tool-only turn + ProjectCanonicalOutput.
	var iEvs []agentrun.Event
	ip := NewPublicEventProjector(nil, ChatRequest{}, agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, RootAgentName: "game"}, func(e agentrun.Event) { iEvs = append(iEvs, e) })
	root := agentevent.EventSource{Name: "game", Path: []string{"game"}}
	ip.Project(agentevent.Event{RunID: "run", Payload: agentevent.AssistantDelta{Source: root, Delta: "Inspecting."}})
	ip.Project(agentevent.Event{RunID: "run", Payload: agentevent.ToolInputStarted{Source: root, CallID: "r1", Name: "read"}})
	ip.Project(agentevent.Event{RunID: "run", Payload: agentevent.AssistantDelta{Source: root, Delta: "More."}})
	ip.Project(agentevent.Event{RunID: "run", Payload: agentevent.ModelCompleted{Source: root, RequestedTools: []string{"read"}}})
	ip.Project(agentevent.Event{RunID: "run", Payload: agentevent.AssistantDelta{Source: root, Delta: "The door opened."}})
	ip.Project(agentevent.Event{RunID: "run", Payload: agentevent.ToolInputStarted{Source: root, CallID: "s1", Name: "submit_interactive_turn"}})
	ip.Project(agentevent.Event{RunID: "run", Payload: agentevent.ModelCompleted{Source: root, RequestedTools: []string{"submit_interactive_turn"}}})
	if c, th := ip.Output(); c != "The door opened." || th != "Inspecting.More." {
		t.Fatalf("interactive output=%q / %q", c, th)
	}
	msgs := []*agentschema.Message{
		agentschema.UserMessage("推开门"),
		{Role: agentschema.Assistant, ReasoningContent: "先查设定。", Content: "读资料。", ToolCalls: []agentschema.ToolCall{{ID: "c1", Function: agentschema.FunctionCall{Name: "read_lore"}}}},
		agentschema.ToolMessage(agentschema.TextToolResult("lore"), "c1"),
		{Role: agentschema.Assistant, Content: "门后传来脚步声。", ToolCalls: []agentschema.ToolCall{{ID: "c2", Function: agentschema.FunctionCall{Name: "submit_interactive_turn"}}}},
		agentschema.ToolMessage(agentschema.TextToolResult("ok"), "c2"),
	}
	outMsg, tr := ProjectCanonicalOutput(ChatRequest{}, agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, RootAgentName: "game"}, agentcanonical.OutputCommitRequest{Message: *agentschema.AssistantMessage("", nil), CompletedByTool: true, ContextMessages: msgs, ActiveUserIndex: 0})
	if outMsg == nil || outMsg.Content != "门后传来脚步声。" || outMsg.ReasoningContent != "先查设定。读资料。" || tr == nil {
		t.Fatalf("canonical interactive output=%#v tr=%#v", outMsg, tr)
	}
	rawPlan := agentschema.AssistantMessage("<proposed_plan># P\n1. Step</proposed_plan>", nil)
	rawPlan.Extra = map[string]any{agentschema.ExtraKeyProviderContinuation: map[string]any{"v": 1}}
	planMsg, planTr := ProjectCanonicalOutput(ChatRequest{PlanMode: true}, agentrun.Options{AgentKind: agentrun.AgentKindIDE, RootAgentName: "w"}, agentcanonical.OutputCommitRequest{Message: *rawPlan})
	if planMsg == nil || planTr == nil || planMsg.Content != "" || planMsg.Extra[agentschema.ExtraKeyProviderContinuation] != nil {
		t.Fatalf("plan projection=%#v tr=%#v", planMsg, planTr)
	}

	// 3. Plan protocol parser & retired plan_questions.
	var pEvs []agentrun.Event
	parser := agentplan.NewParser(agentplan.Metadata{RunID: "rp-1", AgentKind: agentrun.AgentKindIDE, AgentName: "DenovaAgent"}, planEventEmitter(func(ev agentrun.Event) { pEvs = append(pEvs, ev) }))
	vis := parser.Push(`旧<plan_questions>{}</plan_questions>后<proposed_`) + parser.Push("plan># 计划</proposed_plan>") + parser.Flush()
	if vis != `旧<plan_questions>{}</plan_questions>后` || len(pEvs) != 2 || eventDataString(pEvs[1].Data, "content") != "# 计划" || eventDataString(pEvs[1].Data, "run_id") != "rp-1" {
		t.Fatalf("plan parser=%q evs=%#v", vis, pEvs)
	}
	pEvs = nil
	parser2 := agentplan.NewParser(agentplan.Metadata{}, planEventEmitter(func(ev agentrun.Event) { pEvs = append(pEvs, ev) }))
	if got := parser2.Push("a<proposed_plan># 未完成") + parser2.Flush(); got != "a<proposed_plan># 未完成" || len(pEvs) != 2 || eventDataString(pEvs[1].Data, "status") != "error" {
		t.Fatalf("unclosed plan=%q evs=%#v", got, pEvs)
	}
	if agentplan.IsToolName("plan_questions") || agentplan.IsToolName("plan_question") {
		t.Fatal("legacy plan_questions must stay retired")
	}
	longPlan := strings.Repeat("核对步骤。", 2000) + "尾部"
	rawArgs, _ := json.Marshal(map[string]string{"content": longPlan})
	pEvs = nil
	if handled, ok := agentplan.EmitToolCall("proposed_plan", string(rawArgs), agentplan.Metadata{}, planEventEmitter(func(ev agentrun.Event) { pEvs = append(pEvs, ev) })); !handled || !ok || eventDataString(pEvs[0].Data, "content") != longPlan {
		t.Fatalf("long plan tool failed: handled=%t ok=%t", handled, ok)
	}
}

func TestDisplayRecorderCyclesRetryAndInterleavedSubAgents(t *testing.T) {
	// 1. Multi-cycle display identity & reload + explicit skill cycle scoping.
	dir, sess := newChatTestSession(t, "cycles")
	type seg struct {
		Content string
		Cycle   int
	}
	live := map[string]seg{}
	for cycle := 1; cycle <= 2; cycle++ {
		p := NewPublicEventProjector(agentconversation.NewSessionConversation(sess), ChatRequest{}, agentrun.Options{}, func(ev agentrun.Event) {
			if ev.Type != "thinking" && ev.Type != "chunk" {
				return
			}
			id := ev.DataString(displaySegmentIDEventKey)
			if id == "" || live[id].Content != "" || eventDataInt(ev.Data, "agent_cycle") != cycle {
				t.Fatalf("cycle %d bad id %q ev=%#v", cycle, id, ev)
			}
			live[id] = seg{ev.DataString("content"), cycle}
		})
		p.ProjectRunStarted("same-run", cycle, "same-cmd", "follow_up", time.Now())
		root, child := agentevent.EventSource{Name: "root"}, agentevent.EventSource{Name: "child", InvocationID: "child-s", Path: []string{"root", "child"}}
		p.Project(agentevent.Event{RunID: "same-run", Payload: agentevent.ThinkingDelta{Source: root, Delta: fmt.Sprintf("rt%d", cycle)}})
		p.Project(agentevent.Event{RunID: "same-run", Payload: agentevent.AssistantDelta{Source: root, Delta: fmt.Sprintf("rp%d", cycle)}})
		p.Project(agentevent.Event{RunID: "same-run", Payload: agentevent.ModelCompleted{Source: root, RequestedTools: []string{"read"}}})
		p.Project(agentevent.Event{RunID: "same-run", Payload: agentevent.ThinkingDelta{Source: child, Delta: fmt.Sprintf("ct%d", cycle)}})
		p.Project(agentevent.Event{RunID: "same-run", Payload: agentevent.AssistantDelta{Source: child, Delta: fmt.Sprintf("ca%d", cycle)}})
		p.Project(agentevent.Event{RunID: "same-run", Payload: agentevent.ModelCompleted{Source: child}})
		p.Project(agentevent.Event{RunID: "same-run", Payload: agentevent.ThinkingDelta{Source: root, Delta: fmt.Sprintf("rft%d", cycle)}})
		p.Project(agentevent.Event{RunID: "same-run", Payload: agentevent.AssistantDelta{Source: root, Delta: fmt.Sprintf("rfa%d", cycle)}})
		p.Project(agentevent.Event{RunID: "same-run", Payload: agentevent.ModelCompleted{Source: root}})
		p.Finalize(agentschema.ResultCompleted, "")
	}
	reStore, _ := session.NewStore(dir)
	defer reStore.Close()
	reloaded, _ := reStore.Get(sess.ID)
	want := map[string]seg{}
	for id, s := range live {
		if !strings.HasPrefix(s.Content, "rf") {
			want[id] = s
		}
	}
	persisted := map[string]seg{}
	for _, e := range reloaded.History() {
		if e.Role == "thinking" || e.Role == "assistant" {
			persisted[e.ID] = seg{e.Content, e.AgentCycle}
		}
	}
	if len(live) != 12 || !reflect.DeepEqual(persisted, want) {
		t.Fatalf("persisted=%#v want=%#v", persisted, want)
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
	if len(skillIDs) != 2 || skillIDs[0] == skillIDs[1] {
		t.Fatalf("skill IDs=%#v", skillIDs)
	}

	// 2. ModelRetry retracts only unaccepted response without persisting retracted previews.
	rDir, rSess := newChatTestSession(t, "retry")
	var retryEv agentrun.Event
	rp := NewPublicEventProjector(agentconversation.NewSessionConversation(rSess), ChatRequest{}, agentrun.Options{}, func(ev agentrun.Event) {
		if ev.Type == "model_retry" {
			retryEv = ev
		}
	})
	emit := func(pl agentevent.EventPayload) { rp.Project(agentevent.Event{RunID: "run", Payload: pl}) }
	emit(agentevent.AssistantDelta{Delta: "Accepted. ", ResponseOrdinal: 1})
	emit(agentevent.ModelCompleted{})
	emit(agentevent.ToolStarted{CallID: "ok-tool", Name: "read"})
	emit(agentevent.ToolFinished{CallID: "ok-tool", Name: "read", Result: "ok"})
	emit(agentevent.ThinkingDelta{Delta: "Broken T", ResponseOrdinal: 2})
	emit(agentevent.AssistantDelta{Delta: "Broken A", ResponseOrdinal: 2})
	emit(agentevent.ToolInputStarted{CallID: "bad-tool", Name: "write"})
	emit(agentevent.ModelRetry{Attempt: 1, MaxAttempts: 3, Delay: time.Second, ResponseOrdinal: 2, OutputState: agentmodel.ModelOutputPartial, Reason: "net"})
	emit(agentevent.AssistantDelta{Delta: "Recovered.", ResponseOrdinal: 3})
	emit(agentevent.ModelCompleted{})
	rp.Finalize(agentschema.ResultCompleted, "")
	if c, th := rp.Output(); c != "Accepted. Recovered." || th != "" || len(retryEv.Data.(map[string]any)["discard_ids"].([]string)) != 3 {
		t.Fatalf("retry output=%q/%q ev=%#v", c, th, retryEv)
	}
	_ = rSess.Close()
	rStore2, _ := session.NewStore(rDir)
	defer rStore2.Close()
	rLoaded, _ := rStore2.Get(rSess.ID)
	hasTool, hasProg := false, false
	for _, e := range rLoaded.History() {
		if e.ID == "bad-tool" || e.Content == "Broken T" || e.Content == "Broken A" {
			t.Fatalf("retracted preview leaked: %#v", e)
		}
		if e.ID == "ok-tool" && e.Status == "success" {
			hasTool = true
		}
		if e.Role == "assistant" && e.Content == "Accepted. " && e.DisplayPhase == session.DisplayPhaseProgress {
			hasProg = true
		}
	}
	if !hasTool || !hasProg {
		t.Fatalf("retry restore missing accepted entries: tool=%t prog=%t", hasTool, hasProg)
	}

	// 3. Interleaved subagent display segments stay stable.
	_, iSess := newChatTestSession(t, "interleaved")
	rec := newDisplayEventRecorder(agentconversation.NewSessionConversation(iSess), displayEventRecorderOptions{})
	mkData := func(sid, content string) map[string]any {
		return agentEventMetadata{RunID: "r1", AgentKind: "ide", AgentName: "gp", RootAgentName: "root", RunPath: []string{"root", "gp"}, SubAgent: true, SubAgentSessionID: sid, SubAgentType: "task"}.appendTo(map[string]any{"content": content})
	}
	for _, ev := range []agentrun.Event{
		{Type: "thinking", Data: mkData("a", "AT1 ")}, {Type: "thinking", Data: mkData("b", "BT1 ")},
		{Type: "thinking", Data: mkData("a", "AT2")}, {Type: "thinking", Data: mkData("b", "BT2")},
		{Type: "chunk", Data: mkData("a", "AA1 ")}, {Type: "chunk", Data: mkData("b", "BA1 ")},
		{Type: "chunk", Data: mkData("a", "AA2")}, {Type: "chunk", Data: mkData("b", "BA2")},
		{Type: "subagent_settled", Data: mkData("a", "")}, {Type: "subagent_settled", Data: mkData("b", "")},
		{Type: "done", Data: map[string]any{}},
	} {
		rec.Record(ev)
	}
	gotSub := map[string]map[string]string{}
	for _, e := range iSess.History() {
		if e.SubAgent {
			if gotSub[e.SubAgentSessionID] == nil {
				gotSub[e.SubAgentSessionID] = map[string]string{}
			}
			gotSub[e.SubAgentSessionID][e.Role] = e.Content
		}
	}
	wantSub := map[string]map[string]string{"a": {"thinking": "AT1 AT2", "assistant": "AA1 AA2"}, "b": {"thinking": "BT1 BT2", "assistant": "BA1 BA2"}}
	if !reflect.DeepEqual(gotSub, wantSub) {
		t.Fatalf("interleaved subagents=%#v want=%#v", gotSub, wantSub)
	}
}
