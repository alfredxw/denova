package agentrun

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"denova/config"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolresult"
	producttools "denova/internal/agents/tools"
	"denova/internal/book"
	"denova/internal/book/lore"
	"denova/internal/statistics"

	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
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

func TestAgentSessionBindingsAndSelectors(t *testing.T) {
	seen := map[string]bool{}
	for _, orig := range []RuntimeBinding{
		{AgentKind: AgentKindIDE, ProjectID: "project", Workspace: "/book", SessionID: "writing"},
		{AgentKind: AgentKindIDE, Mode: ModeAgentChat, ProjectID: "project", Workspace: "/mutable", SessionID: "ide-chat"},
		{AgentKind: AgentKindGeneral, Mode: ModeAgentChat, ProjectID: "project", Workspace: "/mutable", SessionID: "general-chat"},
		{AgentKind: AgentKindInteractiveStory, ProjectID: "project", Workspace: "/book", StoryID: "story", BranchID: "branch"},
		{AgentKind: AgentKindImage, ProjectID: "project", Workspace: "/book", SessionID: "image"},
	} {
		key := must(orig.AgentSessionKey())(t)
		canon := key.Namespace + "\x00" + key.ID
		check(t, key.Namespace != "" && key.ID != "" && !seen[canon], "bad/duplicate key=%#v", key)
		seen[canon], orig.Workspace = true, ""
		check(t, reflect.DeepEqual(must(RuntimeBindingFromAgentSessionKey(key))(t), orig), "round-trip mismatch for %#v", orig)
	}
	mustKey := func(b RuntimeBinding) agentsession.Key { return must(b.AgentSessionKey())(t) }
	writing := mustKey(RuntimeBinding{AgentKind: AgentKindIDE, ProjectID: "p", SessionID: "w"})
	projIDE := mustKey(RuntimeBinding{AgentKind: AgentKindIDE, Mode: ModeAgentChat, ProjectID: "p", SessionID: "ide"})
	projGen := mustKey(RuntimeBinding{AgentKind: AgentKindGeneral, Mode: ModeAgentChat, ProjectID: "p", SessionID: "gen"})
	game := mustKey(RuntimeBinding{AgentKind: AgentKindInteractiveStory, ProjectID: "p", StoryID: "s", BranchID: "main"})
	fork := mustKey(RuntimeBinding{AgentKind: AgentKindInteractiveStory, ProjectID: "p", StoryID: "s", BranchID: "fork"})
	fg := must(ForegroundProjectBindingSelectors("p"))(t)
	hasMatch := func(k agentsession.Key) bool {
		return slices.ContainsFunc(fg, func(s agentsession.Selector) bool { return s.Matches(k) })
	}
	projSel, _ := ProjectBindingSelector("p")
	storySel, _ := StoryBindingSelector("p", "s", "main")
	_, err := SessionBindingSelector(AgentKindIDE, "", "s")
	k1, _ := AgentSessionKeyForOptions(Options{AgentKind: AgentKindIDE, Mode: ModeAgentChat, ProjectID: "p1", Workspace: "/old", SessionID: "s1", TaskID: "manual"})
	k2, _ := AgentSessionKeyForOptions(Options{AgentKind: AgentKindIDE, Mode: ModeAgentChat, ProjectID: "p1", Workspace: "/new", SessionID: "s1", TaskID: "auto", AutomationTaskID: "a1"})
	kOther, _ := AgentSessionKeyForOptions(Options{AgentKind: AgentKindIDE, ProjectID: "p2", Workspace: "/same", SessionID: "s1"})
	kWriting, _ := AgentSessionKeyForOptions(Options{AgentKind: AgentKindIDE, ProjectID: "p1", Workspace: "/same", SessionID: "s1"})
	check(t, hasMatch(writing) && hasMatch(game) && !hasMatch(projIDE) && projSel.Matches(projIDE) && projSel.Matches(projGen) && projSel.Matches(writing) &&
		storySel.Matches(game) && !storySel.Matches(fork) && err != nil && reflect.DeepEqual(k1, k2) && k2.Attributes["workspace"] == "" && !reflect.DeepEqual(kWriting, kOther), "selectors/identity failed")
}

func TestLedgerSanitizationTraceReaderAndSpans(t *testing.T) {
	body := strings.Repeat("章节正文", 4096)
	f1 := toolresult.FilterText("write", producttools.WorkspaceWriteDescriptor(agenttool.ToolSourceWrite, config.AgentToolWorkspaceWrite, agenttool.ToolRecoveryReconcilable), `{"path":"chapters/ch00001.md"}`, body, 0)
	f2 := toolresult.Filter("read", `{"path":"references/large.txt"}`, strings.Repeat("x", toolresult.DefaultMaxBytes+1024))
	f3 := toolresult.FilterWithLimit("write", `{"path":"chapters/ch00001.md"}`, body, 8<<10)
	wsLore := t.TempDir()
	item := must(lore.NewStore(wsLore).Create(lore.ItemInput{ID: "hero", Type: "character", Name: "林川", Importance: "major", LoadMode: lore.LoadModeResident, Content: "主角"}))(t)
	loreMut := func(id string) []agenttool.Mutation {
		return []agenttool.Mutation{{ToolName: "write_lore_items", Source: agenttool.ToolSourceLore, MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange, LoreItemIDs: []string{id}}}
	}
	srcErr := map[string]any{"message": "Run failed", "details": map[string]any{"detail": "disk full"}}
	e1 := (Event{Type: "error", Data: srcErr}).WithErrorDiagnostics("req-1", "task-1")
	e2 := e1.WithErrorDiagnostics("req-2", "task-2")
	check(t, !f1.Result.Metadata.ModelTruncated && f1.Result.ModelContent == body && f1.Result.Metadata.Target == "chapters/ch00001.md" && f1.Manifest.Capability == config.AgentToolWorkspaceWrite &&
		f2.Result.Metadata.ModelTruncated && strings.Contains(f2.Result.ModelContent, "[tool result truncated]") && f3.Result.Metadata.ModelTruncated && len(f3.Result.ModelContent) <= 9<<10 &&
		agenttool.VerifyPostRunMutations(book.NewService(wsLore), loreMut(item.ID)).Status == "ok" && agenttool.VerifyPostRunMutations(book.NewService(wsLore), loreMut("missing")).Status == "warning" &&
		reflect.DeepEqual(e1, e2) && srcErr["request_id"] == nil && e2.Data.(map[string]any)["request_id"] == "req-1", "filter/verify failed")

	const secret = "SYNTHETIC_SECRET_DO_NOT_PERSIST"
	container := t.TempDir()
	ws, stateRoot := filepath.Join(container, "projects", "portable"), filepath.Join(container, "stores", "portable")
	_ = os.MkdirAll(ws, 0o700)
	ledger := must(NewLedgerForRun(ws, LedgerPolicy{Enabled: true}, Options{
		AgentKind: AgentKindInteractiveStory, ProjectID: "proj-p", StateRoot: stateRoot, TaskID: "task-1",
		SessionID: "sess-1", StoryID: "story-1", BranchID: "main", TurnID: "turn-1", MaintenanceTask: "maint", Workspace: ws, Mode: "interactive",
	}, ""))(t)
	_ = ledger.Record("run_context", map[string]any{"story_id": "story-1", "branch_id": "main", "turn_id": "turn-committed", "maintenance_task": "maint", "secret": secret})
	_ = ledger.RecordToolDecision(agenttool.Decision{ToolName: "write", ExecutionID: "c1", Source: agenttool.ToolSourceWrite, Action: "allowed", Target: secret})
	_ = ledger.RecordToolExecution(agenttool.ExecutionRecord{ToolName: "submit_interactive_turn", ExecutionID: "c1", Status: "success", DomainStatus: "rejected", DomainDiagnosticCount: 2, Result: secret, Target: secret, Truncated: true})
	_ = ledger.RecordToolDecision(agenttool.Decision{ToolName: "write", ExecutionID: "c2", Action: "blocked", Reason: "参数不是完整 JSON 对象"})
	_ = ledger.RecordToolExecution(agenttool.ExecutionRecord{ToolName: "write", ExecutionID: "c2", Status: "blocked", Error: "参数不是完整 JSON 对象"})
	_ = ledger.RecordFinish("success", secret, 32)
	_ = ledger.Close()
	rawBytes, _ := os.ReadFile(ledger.Path())
	encoded := string(rawBytes)
	for _, forbidden := range []string{secret, ws, stateRoot, `"summary"`, `"delta"`, `"preview"`, `"base_revision"`, `"target"`, `"args"`} {
		check(t, !strings.Contains(encoded, forbidden), "leaked %q", forbidden)
	}
	check(t, strings.Contains(encoded, `"project_id":"proj-p"`), "missing project_id")
	if runtime.GOOS != "windows" {
		check(t, must(os.Stat(ledger.Path()))(t).Mode().Perm() == 0o600, "bad file mode")
	}
	sums := must(ListRunTraces(TraceLocation{Workspace: ws, StateRoot: stateRoot}, 10))(t)
	check(t, len(sums) == 1 && sums[0].TurnID == "turn-committed" && sums[0].ToolCalls == 2 && sums[0].ToolBlocked == 1 && sums[0].ToolDomainRejected == 1 && sums[0].ToolDomainDiagnostics == 2 && sums[0].InvalidToolArgs == 1, "sums=%#v", sums)

	wsSpan := t.TempDir()
	sl, _ := NewLedgerForRun(wsSpan, LedgerPolicy{Enabled: true}, Options{AgentKind: AgentKindIDE, Workspace: wsSpan}, "")
	root := StartRootTraceSpan(sl, map[string]any{"agent_kind": AgentKindIDE})
	ctx := ContextWithObserver(ContextWithRunTrace(context.Background(), sl.ID(), sl, root.SpanID()), NewObserver(sl, root.SpanID()))
	obs := ObserverFromContext(ctx)
	llm, _ := StartTraceSpan(ctx, "llm_call", map[string]any{"call_id": "c1", "prompt": secret})
	obs.recordLLMSpan(llm.SpanID())
	llm.Finish("success", map[string]any{"provider_request_id": "pr-1", "ttft_ms": 420, "prompt_tokens": 1000, "cached_prompt_tokens": 400, "total_tokens": 1200})
	llm2, _ := StartTraceSpan(ctx, "llm_call", map[string]any{"call_id": "c2"})
	llm2.Finish("success", map[string]any{"prompt_tokens": 500, "cached_prompt_tokens": 500, "total_tokens": 650})
	obs.RecordToolDecision(agenttool.Decision{ToolName: "script", ExecutionID: "t1", Action: "allowed"})
	obs.RecordToolDecision(agenttool.Decision{ToolName: "read", ExecutionID: "t2", ParentCallID: "t1", Action: "allowed"})
	obs.RecordToolExecution(agenttool.ExecutionRecord{ToolName: "read", ExecutionID: "t2", ParentCallID: "t1", Status: "success"})
	obs.RecordToolExecution(agenttool.ExecutionRecord{ToolName: "script", ExecutionID: "t1", Status: "success"})
	root.Finish("success", nil)
	_ = sl.Close()
	tr := must(ReadRunTrace(TraceLocation{Workspace: wsSpan}, sl.ID()))(t)
	check(t, tr.Summary.LLMCalls == 2 && tr.Summary.PromptTokens == 1500 && tr.Summary.CachedPromptTokens == 900 && tr.Summary.UncachedPromptTokens == 600 && tr.Summary.CacheHitRate == 0.6, "span trace=%#v", tr.Summary)
	var rootID, llmID, llmParent, parentToolID, parentToolParent, childToolParent string
	for _, rec := range readLedgerLines(t, sl.Path()) {
		d, _ := rec["data"].(map[string]any)
		switch rec["type"] {
		case "agent_run":
			rootID = stringField(d, "span_id")
		case "llm_call":
			if a := d["attrs"].(map[string]any); a["call_id"] == "c1" {
				llmID, llmParent = stringField(d, "span_id"), stringField(d, "parent_span_id")
				check(t, a["prompt"] == nil, "prompt leaked: %#v", d)
			}
		case "tool_call":
			if a := d["attrs"].(map[string]any); a["execution_id"] == "t1" {
				parentToolID, parentToolParent = stringField(d, "span_id"), stringField(d, "parent_span_id")
			} else if a["execution_id"] == "t2" {
				childToolParent = stringField(d, "parent_span_id")
			}
		}
	}
	check(t, rootID != "" && llmParent == rootID && parentToolParent == llmID && childToolParent == parentToolID, "hierarchy=%q/%q/%q/%q/%q/%q", rootID, llmParent, llmID, parentToolParent, parentToolID, childToolParent)
}

func TestTraceTruncationChildrenModelInputLogAndStatistics(t *testing.T) {
	ws := t.TempDir()
	child, _ := NewLedgerForRun(ws, LedgerPolicy{Enabled: true}, Options{RootAgentName: "writer", SessionID: "child-s"}, "child")
	_ = child.RecordFinish("success", "", 0)
	_ = child.Close()
	_ = os.Chtimes(child.Path(), time.Unix(1, 0), time.Unix(1, 0))
	parent, _ := NewLedgerForRun(ws, LedgerPolicy{Enabled: true}, Options{}, "parent")
	for i := range 620 {
		if i == 310 {
			_ = parent.Record("child_run", map[string]any{"id": "child", "session_id": "child-s", "agent_name": "writer"})
			_ = parent.recordTraceContent("tool_output", "", "", "", map[string]any{
				"tool_name": "task", "execution_id": "start-call",
				"result": `{"results":[{"task":{"ref":{"run":"child","session":"child-s","agent":"writer"}}},{"task":{"ref":{"run":"old","session":"s2","agent":"reader"}}}]}`,
			})
		}
		_ = parent.Record("event", map[string]any{"event_type": "e", "index": i})
	}
	_ = parent.RecordFinish("success", "", 0)
	_ = parent.Close()
	loc := TraceLocation{Workspace: ws}
	cat, tr := must(ListRunTraces(loc, 1))(t), must(ReadRunTrace(loc, "parent"))(t)
	check(t, len(cat) == 1 && cat[0].ID == "parent" && tr.Truncated && len(tr.Records) == defaultRunTraceRecordCap && tr.Records[defaultRunTraceRecordCap/2].Type == "trace_truncated_gap" &&
		tr.Records[len(tr.Records)-1].Type == "run_finished" && len(tr.Children) == 2 && tr.Children[0].Status == "success" && tr.Children[1].Status == "unavailable" && tr.Summary.ChildRuns[0].ParentCallID == "start-call", "parent trace=%#v", tr.Children)

	prevPath, prevEn := modelInputLogPath, modelInputLogEnabled.Load()
	modelInputLogPath = filepath.Join(t.TempDir(), "llm-inputs.jsonl")
	t.Cleanup(func() { modelInputLogPath = prevPath; SetModelInputLoggingEnabled(prevEn) })
	SetModelInputLoggingEnabled(false)
	check(t, logFullModelInput("", "", "", AgentKindIDE, "", "", nil, nil, []*agentschema.Message{agentschema.UserMessage("x")}, nil) == "", "disabled logger wrote")
	SetModelInputLoggingEnabled(true)
	for i := range modelInputLogMaxLines + 4 {
		check(t, logFullModelInput("", "", "", AgentKindIDE, "", "", modelInputLogConfig(providers.ModelConfig{Model: "m"}), nil, []*agentschema.Message{agentschema.UserMessage(fmt.Sprintf("msg-%d", i))}, nil) != "", "skipped %d", i)
	}
	raw, _ := os.ReadFile(modelInputLogPath)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var last struct{ Messages []*agentschema.Message }
	_ = json.Unmarshal([]byte(lines[len(lines)-1]), &last)
	check(t, len(lines) == modelInputLogMaxLines && last.Messages[0].Content == fmt.Sprintf("msg-%d", modelInputLogMaxLines+3), "retention len=%d last=%#v", len(lines), last)

	statRoot := t.TempDir()
	ctx, finish := WithStandaloneTrace(context.Background(), &config.Config{ProjectStoreDir: statRoot}, "general", "stat-test", "generate", nil)
	defer finish(nil)
	span, id, _ := BeginLLMCallTrace(ctx, "general", "test", "generate", providers.ModelConfig{Model: "m"}, nil, nil, false)
	msg := &agentschema.Message{ResponseMeta: &agentschema.ResponseMeta{Usage: &agentschema.TokenUsage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}}}
	FinishLLMCallTrace(span, id, "general", "test", "generate", "m", 1, msg, nil, nil)
	FinishLLMCallTrace(span, id, "general", "test", "generate", "m", 1, msg, nil, nil)
	var calls []statistics.Call
	_ = statistics.ReadCalls(statRoot, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), func(c statistics.Call) { calls = append(calls, c) })
	check(t, len(calls) == 1 && calls[0].ID == id && calls[0].Usage.Total == 120, "calls=%+v", calls)
}

func readLedgerLines(t *testing.T, path string) (out []map[string]any) {
	t.Helper()
	f := must(os.Open(path))(t)
	defer f.Close()
	for sc := bufio.NewScanner(f); sc.Scan(); {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			var rec map[string]any
			check(t, json.Unmarshal([]byte(line), &rec) == nil, "decode line failed")
			out = append(out, rec)
		}
	}
	return out
}
