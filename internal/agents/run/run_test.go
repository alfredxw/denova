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

func TestAgentSessionBindingsAndSelectors(t *testing.T) {
	// 1. Round-trip every binding kind with distinct keys and no workspace leak.
	cases := []RuntimeBinding{
		{AgentKind: AgentKindIDE, ProjectID: "project", Workspace: "/book", SessionID: "writing"},
		{AgentKind: AgentKindIDE, Mode: ModeAgentChat, ProjectID: "project", Workspace: "/mutable", SessionID: "ide-chat"},
		{AgentKind: AgentKindGeneral, Mode: ModeAgentChat, ProjectID: "project", Workspace: "/mutable", SessionID: "general-chat"},
		{AgentKind: AgentKindInteractiveStory, ProjectID: "project", Workspace: "/book", StoryID: "story", BranchID: "branch"},
		{AgentKind: AgentKindImage, ProjectID: "project", Workspace: "/book", SessionID: "image"},
	}
	seen := map[string]bool{}
	for _, orig := range cases {
		key, err := orig.AgentSessionKey()
		if err != nil || key.Namespace == "" || key.ID == "" {
			t.Fatalf("key(%#v) = %#v err=%v", orig, key, err)
		}
		canon := key.Namespace + "\x00" + key.ID
		if seen[canon] {
			t.Fatalf("binding collision: %s", canon)
		}
		seen[canon] = true
		restored, err := RuntimeBindingFromAgentSessionKey(key)
		orig.Workspace = ""
		if err != nil || !reflect.DeepEqual(restored, orig) {
			t.Fatalf("round-trip got=%#v want=%#v err=%v", restored, orig, err)
		}
	}

	// 2. Selectors respect ownership lanes & project relink stability & manual/automation sharing.
	mustKey := func(b RuntimeBinding) agentsession.Key { k, _ := b.AgentSessionKey(); return k }
	writing := mustKey(RuntimeBinding{AgentKind: AgentKindIDE, ProjectID: "p", SessionID: "w"})
	projIDE := mustKey(RuntimeBinding{AgentKind: AgentKindIDE, Mode: ModeAgentChat, ProjectID: "p", SessionID: "ide"})
	projGen := mustKey(RuntimeBinding{AgentKind: AgentKindGeneral, Mode: ModeAgentChat, ProjectID: "p", SessionID: "gen"})
	game := mustKey(RuntimeBinding{AgentKind: AgentKindInteractiveStory, ProjectID: "p", StoryID: "s", BranchID: "main"})
	fork := mustKey(RuntimeBinding{AgentKind: AgentKindInteractiveStory, ProjectID: "p", StoryID: "s", BranchID: "fork"})

	fg, err := ForegroundProjectBindingSelectors("p")
	if err != nil {
		t.Fatal(err)
	}
	matchesAny := func(sels []agentsession.Selector, k agentsession.Key) bool {
		for _, s := range sels {
			if s.Matches(k) {
				return true
			}
		}
		return false
	}
	if !matchesAny(fg, writing) || !matchesAny(fg, game) || matchesAny(fg, projIDE) {
		t.Fatalf("foreground selector mismatch: %#v", fg)
	}
	projSel, _ := ProjectBindingSelector("p")
	storySel, _ := StoryBindingSelector("p", "s", "main")
	if !projSel.Matches(projIDE) || !projSel.Matches(projGen) || !projSel.Matches(writing) || !storySel.Matches(game) || storySel.Matches(fork) {
		t.Fatal("project/story selector boundary failed")
	}
	if _, err := SessionBindingSelector(AgentKindIDE, "", "s"); err == nil {
		t.Fatal("empty project owner accepted")
	}

	k1, _ := AgentSessionKeyForOptions(Options{AgentKind: AgentKindIDE, Mode: ModeAgentChat, ProjectID: "p1", Workspace: "/old", SessionID: "s1", TaskID: "manual"})
	k2, _ := AgentSessionKeyForOptions(Options{AgentKind: AgentKindIDE, Mode: ModeAgentChat, ProjectID: "p1", Workspace: "/new", SessionID: "s1", TaskID: "auto", AutomationTaskID: "a1"})
	kOther, _ := AgentSessionKeyForOptions(Options{AgentKind: AgentKindIDE, ProjectID: "p2", Workspace: "/same", SessionID: "s1"})
	kWriting, _ := AgentSessionKeyForOptions(Options{AgentKind: AgentKindIDE, ProjectID: "p1", Workspace: "/same", SessionID: "s1"})
	if !reflect.DeepEqual(k1, k2) || k2.Attributes[bindingLabelWorkspace] != "" || reflect.DeepEqual(kWriting, kOther) {
		t.Fatalf("identity stability/isolation failed: k1=%#v k2=%#v", k1, k2)
	}
}

func TestLedgerSanitizationTraceReaderAndSpans(t *testing.T) {
	// 1. Tool result filtering & post-run lore verifier & error diagnostics replay immutability.
	body := strings.Repeat("章节正文", 4096)
	f1 := toolresult.FilterText("write", producttools.WorkspaceWriteDescriptor(agenttool.ToolSourceWrite, config.AgentToolWorkspaceWrite, agenttool.ToolRecoveryReconcilable), `{"path":"chapters/ch00001.md"}`, body, 0)
	if f1.Result.Metadata.ModelTruncated || f1.Result.ModelContent != body || f1.Result.Metadata.Target != "chapters/ch00001.md" || f1.Manifest.Capability != config.AgentToolWorkspaceWrite {
		t.Fatalf("below-limit filter failed: %#v", f1)
	}
	f2 := toolresult.Filter("read", `{"path":"references/large.txt"}`, strings.Repeat("x", toolresult.DefaultMaxBytes+1024))
	f3 := toolresult.FilterWithLimit("write", `{"path":"chapters/ch00001.md"}`, body, 8<<10)
	if !f2.Result.Metadata.ModelTruncated || !strings.Contains(f2.Result.ModelContent, "[tool result truncated]") || !f3.Result.Metadata.ModelTruncated || len(f3.Result.ModelContent) > 9<<10 {
		t.Fatal("over-limit tool filter failed")
	}
	wsLore := t.TempDir()
	item, err := lore.NewStore(wsLore).Create(lore.ItemInput{ID: "hero", Type: "character", Name: "林川", Importance: "major", LoadMode: lore.LoadModeResident, Content: "主角"})
	if err != nil {
		t.Fatal(err)
	}
	if v := agenttool.VerifyPostRunMutations(book.NewService(wsLore), []agenttool.Mutation{{ToolName: "write_lore_items", Source: agenttool.ToolSourceLore, MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange, LoreItemIDs: []string{item.ID}}}); v.Status != "ok" {
		t.Fatalf("expected ok verification: %#v", v)
	}
	if v := agenttool.VerifyPostRunMutations(book.NewService(wsLore), []agenttool.Mutation{{ToolName: "write_lore_items", Source: agenttool.ToolSourceLore, MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange, LoreItemIDs: []string{"missing"}}}); v.Status != "warning" {
		t.Fatalf("expected warning verification: %#v", v)
	}
	srcErr := map[string]any{"message": "Run failed", "details": map[string]any{"detail": "disk full"}}
	e1 := (Event{Type: "error", Data: srcErr}).WithErrorDiagnostics("req-1", "task-1")
	e2 := e1.WithErrorDiagnostics("req-2", "task-2")
	if !reflect.DeepEqual(e1, e2) || srcErr["request_id"] != nil || e2.Data.(map[string]any)["request_id"] != "req-1" {
		t.Fatalf("error diagnostics replay failed: e1=%#v e2=%#v", e1, e2)
	}
	if p := (LoopPolicy{}).Normalize(); !p.RunLedger.Enabled || p.RunLedger.Directory != DefaultLoopPolicy().RunLedger.Directory {
		t.Fatalf("default loop policy failed: %#v", p)
	}

	// 2. Ledger summary, content-free telemetry, permissions, no runtime root leaks, transient immutability.
	const secret = "SYNTHETIC_SECRET_DO_NOT_PERSIST"
	container := t.TempDir()
	ws, stateRoot := filepath.Join(container, "projects", "portable"), filepath.Join(container, "stores", "portable")
	_ = os.MkdirAll(ws, 0o700)
	ledger, err := NewLedgerWithOptions(ws, LedgerPolicy{Enabled: true, Directory: ".denova/runs", PreviewChars: 8}, Options{
		AgentKind: AgentKindInteractiveStory, ProjectID: "proj-p", StateRoot: stateRoot, TaskID: "task-1",
		SessionID: "sess-1", StoryID: "story-1", BranchID: "main", TurnID: "turn-1", MaintenanceTask: "maint", Workspace: ws, Mode: "interactive",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = ledger.Record("run_context", map[string]any{"story_id": "story-1", "branch_id": "main", "turn_id": "turn-committed", "maintenance_task": "maint"})
	transient := map[string]any{"phase": "model_step", "status": "completed", "summary": secret, "tokens_before": 100, "tokens_after": 40, "cache_identity_status": "exact_primary_snapshot"}
	for _, ev := range []Event{
		{Type: "chunk", Data: map[string]string{"content": "ignored"}},
		{Type: "tool_call", Data: map[string]any{"id": "c1", "name": "read", "args": secret, "target": secret}},
		{Type: "tool_result", Data: map[string]any{"id": "c1", "name": "read", "content": secret, "status": "success"}},
		{Type: "context_compaction", Data: map[string]any{"phase": "model_step", "status": "delta", "delta": secret}},
		{Type: "context_compaction", Data: transient},
		{Type: "context_cleanup", Data: map[string]any{"phase": "model_step", "status": "failed", "error": secret, "cache_viable_candidate_tokens": 17}},
		{Type: "context_normalizer", Data: map[string]any{"status": "repaired", "context_normalizer_repair_count": 1}},
	} {
		_ = ledger.RecordEvent(ev)
	}
	if transient["summary"] != secret {
		t.Fatal("sanitizer mutated transient event")
	}
	_ = ledger.RecordToolDecision(agenttool.Decision{ToolName: "write", ExecutionID: "c1", Source: agenttool.ToolSourceWrite, Action: "allowed", Target: secret})
	_ = ledger.RecordToolExecution(agenttool.ExecutionRecord{ToolName: "submit_interactive_turn", ExecutionID: "c1", Status: "success", DomainStatus: "rejected", DomainDiagnosticCount: 2, Result: secret, Target: secret, Truncated: true})
	_ = ledger.RecordToolDecision(agenttool.Decision{ToolName: "write", ExecutionID: "c2", Action: "blocked", Reason: "参数不是完整 JSON 对象"})
	_ = ledger.RecordToolExecution(agenttool.ExecutionRecord{ToolName: "write", ExecutionID: "c2", Status: "blocked", Error: "参数不是完整 JSON 对象"})
	_ = ledger.RecordMutations([]agenttool.Mutation{{ToolName: "write", Source: agenttool.ToolSourceWrite, Target: secret}})
	_ = ledger.RecordVerification(agenttool.Verification{Status: "ok", Mutations: 1, Warnings: []string{secret}})
	_ = ledger.RecordFinish("success", secret, 32)
	_ = ledger.Close()

	rawBytes, _ := os.ReadFile(ledger.Path())
	encoded := string(rawBytes)
	for _, forbidden := range []string{secret, ws, stateRoot, `"summary"`, `"delta"`, `"preview"`, `"base_revision"`, `"target"`, `"args"`} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("ledger leaked forbidden token %q", forbidden)
		}
	}
	if !strings.Contains(encoded, `"result_bytes"`) || !strings.Contains(encoded, `"cache_viable_candidate_tokens":17`) || !strings.Contains(encoded, `"project_id":"proj-p"`) {
		t.Fatalf("ledger missing expected metadata: %s", encoded)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(ledger.Path()); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("bad file mode: %v %v", info, err)
		}
	}
	loc := TraceLocation{Workspace: ws, StateRoot: stateRoot}
	sums, err := ListRunTraces(loc, 10)
	if err != nil || len(sums) != 1 || sums[0].TurnID != "turn-committed" || sums[0].ToolCalls != 2 || sums[0].ToolBlocked != 1 || sums[0].ToolDomainRejected != 1 || sums[0].ToolDomainDiagnostics != 2 || sums[0].InvalidToolArgs != 1 || sums[0].Mutations != 1 || sums[0].VerificationStatus != "ok" {
		t.Fatalf("summary mismatch: %#v err=%v", sums, err)
	}

	// 3. Structured trace spans hierarchy + cache token aggregation.
	wsSpan := t.TempDir()
	sl, _ := NewLedgerWithOptions(wsSpan, DefaultLoopPolicy().RunLedger, Options{AgentKind: AgentKindIDE, Workspace: wsSpan})
	root := StartRootTraceSpan(sl, map[string]any{"agent_kind": AgentKindIDE})
	ctx := ContextWithObserver(ContextWithRunTrace(context.Background(), sl.ID(), sl, root.SpanID()), NewObserver(sl, root.SpanID()))
	llm, _ := StartTraceSpan(ctx, "llm_call", map[string]any{"call_id": "c1", "prompt": secret})
	ObserverFromContext(ctx).RecordLLMSpan(llm.SpanID())
	llm.Finish("success", map[string]any{"provider_request_id": "pr-1", "ttft_ms": 420, "prompt_tokens": 1000, "cached_prompt_tokens": 400, "total_tokens": 1200})
	llm2, _ := StartTraceSpan(ctx, "llm_call", map[string]any{"call_id": "c2"})
	llm2.Finish("success", map[string]any{"prompt_tokens": 500, "cached_prompt_tokens": 500, "total_tokens": 650})
	ObserverFromContext(ctx).RecordToolDecision(agenttool.Decision{ToolName: "script", ExecutionID: "t1", Action: "allowed"})
	ObserverFromContext(ctx).RecordToolDecision(agenttool.Decision{ToolName: "read", ExecutionID: "t2", ParentCallID: "t1", Action: "allowed"})
	ObserverFromContext(ctx).RecordToolExecution(agenttool.ExecutionRecord{ToolName: "read", ExecutionID: "t2", ParentCallID: "t1", Status: "success"})
	ObserverFromContext(ctx).RecordToolExecution(agenttool.ExecutionRecord{ToolName: "script", ExecutionID: "t1", Status: "success"})
	root.Finish("success", nil)
	_ = sl.Close()
	tr, err := ReadRunTrace(TraceLocation{Workspace: wsSpan}, sl.ID())
	if err != nil || tr.Summary.LLMCalls != 2 || tr.Summary.PromptTokens != 1500 || tr.Summary.CachedPromptTokens != 900 || tr.Summary.UncachedPromptTokens != 600 || tr.Summary.CacheHitRate != 0.6 {
		t.Fatalf("span trace summary mismatch: %#v err=%v", tr.Summary, err)
	}
	var rootID, llmID, llmParent, parentToolID, parentToolParent, childToolParent string
	for _, rec := range readLedgerLines(t, sl.Path()) {
		d, _ := rec["data"].(map[string]any)
		switch rec["type"] {
		case "agent_run":
			rootID, _ = d["span_id"].(string)
		case "llm_call":
			if d["attrs"].(map[string]any)["call_id"] == "c1" {
				llmID, _ = d["span_id"].(string)
				llmParent, _ = d["parent_span_id"].(string)
				if d["attrs"].(map[string]any)["prompt"] != nil {
					t.Fatalf("prompt leaked in llm span: %#v", d)
				}
			}
		case "tool_call":
			attrs := d["attrs"].(map[string]any)
			if attrs["execution_id"] == "t1" {
				parentToolID, _ = d["span_id"].(string)
				parentToolParent, _ = d["parent_span_id"].(string)
			} else if attrs["execution_id"] == "t2" {
				childToolParent, _ = d["parent_span_id"].(string)
			}
		}
	}
	if rootID == "" || llmParent != rootID || parentToolParent != llmID || childToolParent != parentToolID {
		t.Fatalf("span hierarchy mismatch: root=%q llmParent=%q llm=%q toolParent=%q tool=%q childParent=%q", rootID, llmParent, llmID, parentToolParent, parentToolID, childToolParent)
	}
}

func TestTraceTruncationChildrenModelInputLogAndStatistics(t *testing.T) {
	// 1. Truncated trace preserves head+tail and resolves children outside catalog/detail caps.
	ws := t.TempDir()
	child, _ := NewLedgerForRun(ws, DefaultLoopPolicy().RunLedger, Options{RootAgentName: "writer", SessionID: "child-s"}, "child")
	_ = child.RecordFinish("success", "", 0)
	_ = child.Close()
	older := time.Unix(1, 0)
	_ = os.Chtimes(child.Path(), older, older)

	parent, _ := NewLedgerForRun(ws, DefaultLoopPolicy().RunLedger, Options{}, "parent")
	for i := 0; i < 620; i++ {
		if i == 310 {
			_ = parent.Record("child_run", map[string]any{"id": "child", "session_id": "child-s", "agent_name": "writer"})
			_ = parent.RecordTraceContent(TraceContentRecord{Type: "tool_output", Payload: map[string]any{
				"tool_name": "task", "execution_id": "start-call",
				"result": `{"results":[{"task":{"ref":{"run":"child","session":"child-s","agent":"writer"}}},{"task":{"ref":{"run":"old","session":"s2","agent":"reader"}}}]}`,
			}})
		}
		_ = parent.Record("event", map[string]any{"event_type": "e", "index": i})
	}
	_ = parent.RecordFinish("success", "", 0)
	_ = parent.Close()
	loc := TraceLocation{Workspace: ws}
	cat, err := ListRunTraces(loc, 1)
	if err != nil || len(cat) != 1 || cat[0].ID != "parent" {
		t.Fatalf("catalog=%#v err=%v", cat, err)
	}
	tr, err := ReadRunTrace(loc, "parent")
	if err != nil || !tr.Truncated || len(tr.Records) != defaultRunTraceRecordCap ||
		tr.Records[defaultRunTraceRecordCap/2].Type != "trace_truncated_gap" ||
		tr.Records[len(tr.Records)-1].Type != "run_finished" ||
		len(tr.Children) != 2 || tr.Children[0].Status != "success" || tr.Children[1].Status != "unavailable" ||
		tr.Summary.ChildRuns[0].ParentCallID != "start-call" {
		t.Fatalf("truncated parent trace mismatch: truncated=%t recs=%d children=%#v", tr.Truncated, len(tr.Records), tr.Children)
	}

	// 2. Full model input log toggle & retention.
	prevPath, prevEn := modelInputLogPath, modelInputLogEnabled.Load()
	modelInputLogPath = filepath.Join(t.TempDir(), "llm-inputs.jsonl")
	t.Cleanup(func() { modelInputLogPath = prevPath; SetModelInputLoggingEnabled(prevEn) })
	SetModelInputLoggingEnabled(false)
	if id := logFullModelInput(modelInputLogOptions{AgentKind: AgentKindIDE, Messages: []*agentschema.Message{agentschema.UserMessage("x")}}); id != "" {
		t.Fatalf("disabled logger returned %q", id)
	}
	SetModelInputLoggingEnabled(true)
	for i := range modelInputLogMaxLines + 4 {
		if logFullModelInput(modelInputLogOptions{AgentKind: AgentKindIDE, Config: providers.ModelConfig{Model: "m"}, Messages: []*agentschema.Message{agentschema.UserMessage(fmt.Sprintf("msg-%d", i))}}) == "" {
			t.Fatalf("skipped %d", i)
		}
	}
	raw, _ := os.ReadFile(modelInputLogPath)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var last modelInputLogRecord
	_ = json.Unmarshal([]byte(lines[len(lines)-1]), &last)
	if len(lines) != modelInputLogMaxLines || last.Messages[0].Content != fmt.Sprintf("msg-%d", modelInputLogMaxLines+3) {
		t.Fatalf("retention failed: len=%d last=%#v", len(lines), last)
	}

	// 3. Statistics capture without diagnostic tracing and without duplicates.
	statRoot := t.TempDir()
	ctx, finish := WithStandaloneTrace(context.Background(), &config.Config{ProjectStoreDir: statRoot}, "general", "stat-test", "generate", nil)
	defer finish(nil)
	span, id, _ := BeginLLMCallTrace(ctx, "general", "test", "generate", providers.ModelConfig{Model: "m"}, nil, nil, false)
	msg := &agentschema.Message{ResponseMeta: &agentschema.ResponseMeta{Usage: &agentschema.TokenUsage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}}}
	FinishLLMCallTrace(span, id, "general", "test", "generate", "m", 1, msg, nil, nil)
	FinishLLMCallTrace(span, id, "general", "test", "generate", "m", 1, msg, nil, nil)
	var calls []statistics.Call
	_ = statistics.ReadCalls(statRoot, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), func(c statistics.Call) { calls = append(calls, c) })
	if len(calls) != 1 || calls[0].ID != id || calls[0].Usage.Total != 120 {
		t.Fatalf("statistics calls=%+v", calls)
	}
}

func readLedgerLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			var rec map[string]any
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatal(err)
			}
			out = append(out, rec)
		}
	}
	return out
}
