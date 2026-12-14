package external

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"denova/config"
	agentrun "denova/internal/agents/run"

	agenttool "github.com/alfredxw/denova/agent/tool"
)

func TestRuntimeBindingLeaseRebuildAndStash(t *testing.T) {
	cacheRoot := t.TempDir()
	sel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1"}}
	var calls int
	var seenResume []string
	rt := &Runtime{
		Selection: sel, CacheRoot: cacheRoot,
		Acquire: func(context.Context) (Adapter, func(), error) {
			return adapterFunc(func(_ context.Context, in Input, _ Host) (Result, error) {
				calls++
				seenResume = append(seenResume, in.SessionID)
				if in.SessionID == "stale-sid" {
					return Result{}, ErrSessionUnavailable
				}
				if in.Text == "fail-turn" {
					return Result{}, errors.New("boom")
				}
				return Result{SessionID: "sid-1", Text: "ok", Settled: true}, nil
			}), func() {}, nil
		},
	}
	// First run saves binding on Accept.
	res, err := rt.Run(t.Context(), SessionRequest{Key: "k1", Boundary: "b1", Input: Input{Text: "first"}}, maintenanceHost{})
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Session.Accept(t.Context(), "b2"); err != nil {
		t.Fatal(err)
	}
	_ = res.Session.Close()

	// Failed attempt stashes and restores the previous binding on Close.
	resFail, err := rt.Run(t.Context(), SessionRequest{Key: "k1", Boundary: "b2", Input: Input{Text: "fail-turn"}}, maintenanceHost{})
	if err == nil {
		t.Fatal("expected failure")
	}
	_ = resFail.Session.Close()

	// Next attempt sees restored sid-1!
	res2, err := rt.Run(t.Context(), SessionRequest{Key: "k1", Boundary: "b2", Input: Input{Text: "second"}}, maintenanceHost{})
	if err != nil || seenResume[len(seenResume)-1] != "sid-1" {
		t.Fatalf("expected restored sid-1, seen=%v err=%v", seenResume, err)
	}
	_ = res2.Session.Close()

	// ErrSessionUnavailable triggers automatic cold rebuild with history.
	rebuilt := false
	rtRebuild := &Runtime{
		Selection: sel, CacheRoot: cacheRoot,
		Acquire: func(context.Context) (Adapter, func(), error) {
			return adapterFunc(func(_ context.Context, in Input, _ Host) (Result, error) {
				if in.SessionID != "" {
					return Result{}, ErrSessionUnavailable
				}
				rebuilt = len(in.History) == 1
				return Result{SessionID: "sid-new", Text: "rebuilt", Settled: true}, nil
			}), func() {}, nil
		},
	}
	res3, err := rtRebuild.Run(t.Context(), SessionRequest{
		Key: "k1", Boundary: "b2",
		Input: Input{Text: "third", History: []Message{{Role: "user", Text: "past", Cursor: 1}}},
	}, maintenanceHost{})
	if err != nil || !rebuilt || res3.SessionID != "sid-new" {
		t.Fatalf("rebuild failed: rebuilt=%v res=%+v err=%v", rebuilt, res3, err)
	}
	_ = res3.Session.Close()
}

func TestPermissionsNativeObserverAndFailureKeys(t *testing.T) {
	// Codex ReadOnly blocks mutating tools, WorkspaceWrite allows workspace writes, non-Codex passes.
	roSel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1", Sandbox: config.CodexReadOnly}}
	ws := t.TempDir()
	writeDesc := agenttool.ToolDescriptor{Capability: "workspace", MutationScope: agenttool.ToolMutationWorkspace}
	if reason := HostPermissionError(roSel, "p1", ws, ToolCall{Name: "write", Arguments: json.RawMessage(`{"path":"a.md"}`)}, writeDesc, nil); reason == "" {
		t.Fatal("CodexReadOnly must block workspace mutation")
	}
	todoDesc := agenttool.ToolDescriptor{Capability: "todo", MutationScope: agenttool.ToolMutationSession}
	if reason := HostPermissionError(roSel, "p1", ws, ToolCall{Name: "todo", Arguments: json.RawMessage(`{}`)}, todoDesc, nil); reason != "" {
		t.Fatalf("session todo should stay allowed under ReadOnly: %s", reason)
	}

	// NativeObserver strips host paths & image payloads, closes dangling calls.
	var emitted []agentrun.Event
	host := &stubHost{
		onEmit: func(e agentrun.Event) error { emitted = append(emitted, e); return nil },
		onCall: func(_ context.Context, call ToolCall) (ToolResult, error) {
			if strings.HasPrefix(call.ID, "native-approval-") {
				return ToolResult{Success: true, Text: `{"schema":"ask.result.v1","id":"ask-1","status":"answered","answers":[{"question_id":"approval","selected_options":[{"id":"allow","label":"Allow"}]}]}`}, nil
			}
			return ToolResult{Success: true, Text: `{"schema":"ask.result.v1","id":"ask-1","status":"answered","answers":[{"question_id":"question_0","custom_input":"blue"}]}`}, nil
		},
	}
	in := Input{Workspace: "/secret/ws", StoreRoot: "/secret/store", Mode: OperationTurn, Tools: []Tool{{Name: "ask"}}}
	obs := NativeObserver{Input: in, Host: host}
	if err := obs.Start("n1", "shell", json.RawMessage(`{"cmd":"cat /secret/ws/a.md"}`)); err != nil {
		t.Fatal(err)
	}
	if err := obs.Close(); err != nil || len(emitted) != 2 {
		t.Fatalf("NativeObserver close emitted=%d err=%v", len(emitted), err)
	}
	if strings.Contains(string(emitted[0].Data.(NativeTool).Arguments), "/secret/ws") {
		t.Fatal("PortableText failed to scrub workspace path")
	}
	if cleaned := NativeResultText(json.RawMessage(`{"type":"image","data":"AAAA"}`)); strings.Contains(cleaned, "AAAA") {
		t.Fatalf("NativeResultText leaked image bytes: %s", cleaned)
	}

	// AskNative, ApproveNative, ElicitNative (url + scalar form + secret rejection).
	if ans, err := AskNative(t.Context(), host, in, "q1", []NativeQuestion{{ID: "color", Prompt: "Color?"}}); err != nil || len(ans["color"]) != 1 || ans["color"][0] != "blue" {
		t.Fatalf("AskNative = %+v, %v", ans, err)
	}
	if ok, err := ApproveNative(t.Context(), host, in, "a1", "allow net"); err != nil || !ok {
		t.Fatalf("ApproveNative = %v, %v", ok, err)
	}
	if raw, err := ElicitNative(t.Context(), host, in, "e1", NativeElicitation{Mode: "url", Message: "Open", URL: "https://example.com"}); err != nil || !strings.Contains(string(raw), "accept") {
		t.Fatalf("ElicitNative url = %s, %v", raw, err)
	}
	if raw, err := ElicitNative(t.Context(), host, in, "e2", NativeElicitation{Mode: "form", Schema: json.RawMessage(`{"type":"object","properties":{"pw":{"type":"string","format":"password"}}}`)}); err != nil || !strings.Contains(string(raw), "decline") {
		t.Fatalf("ElicitNative secret = %s, %v; want decline", raw, err)
	}

	// FailureKey mappings.
	if FailureKey(MarkContentPolicy(errors.New("x"))) != "agentRuntime.contentPolicyRejected" ||
		FailureKey(MarkMediaUnsupported(errors.New("x"))) != "agentRuntime.historyMediaUnsupported" ||
		FailureKey(ErrTurnNotConverged) != "agentRuntime.turnIncomplete" {
		t.Fatal("FailureKey mapping mismatch")
	}
}

type stubHost struct {
	onEmit func(agentrun.Event) error
	onCall func(context.Context, ToolCall) (ToolResult, error)
}

func (h *stubHost) Emit(e agentrun.Event) error { return h.onEmit(e) }
func (h *stubHost) CallTool(ctx context.Context, c ToolCall) (ToolResult, error) {
	return h.onCall(ctx, c)
}
