package context

import (
	stdcontext "context"
	"errors"
	"reflect"
	"strings"
	"testing"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

type stubContextSource struct {
	id        agentschema.CapabilityIdentity
	fragments []agentschema.ContextFragment
	err       error
}

func (s stubContextSource) Identity() agentschema.CapabilityIdentity { return s.id }
func (s stubContextSource) Materialize(stdcontext.Context, ContextRequest) ([]agentschema.ContextFragment, error) {
	return append([]agentschema.ContextFragment(nil), s.fragments...), s.err
}

func TestAssemblerPlacementBudgetsAndImmutability(t *testing.T) {
	request := agentschema.UserMessage("continue")
	state := agentschema.UserMessage("updated workspace state")
	state.Extra = map[string]any{"agent.context_state": "v1"}
	completion := agentschema.UserMessage("research complete")
	completion.TaskCompletion = &agentschema.TaskCompletionMessageMeta{CompletionID: "c1", Author: "researcher", Recipient: "writer"}
	feedback := agentschema.UserMessage("Continue the accepted response")
	feedback.Extra = map[string]any{agentschema.ExtraKeyAgentContinuation: true}
	assistant := agentschema.AssistantMessage("checking", []agentschema.ToolCall{{ID: "call-1", Type: "function", Function: agentschema.FunctionCall{Name: "inspect", Arguments: `{}`}}})
	tool := agentschema.ToolMessage(agentschema.TextToolResult("evidence"), "call-1", agentschema.WithToolName("inspect"))
	frags := []Fragment{
		{Source: "workspace.instructions", Purpose: "provide stable instructions", Content: "instructions", Placement: PlacementLeadingMessage, Included: true},
		{Source: "workspace.selection", Purpose: "preserve the current request", Content: "selected chapter", Placement: PlacementFinalUserPrefix, Included: true},
	}
	a := NewAssembler(Budget{})
	initial, err := a.Assemble(t.Context(), AssembleRequest{Messages: []*agentschema.Message{request}, Fragments: frags})
	if err != nil {
		t.Fatal(err)
	}
	for _, trailing := range [][]*agentschema.Message{{assistant, tool}, {state, assistant, tool}, {assistant, tool, state, completion}, {assistant, tool, feedback, state}} {
		resumed, err := a.Assemble(t.Context(), AssembleRequest{Messages: append([]*agentschema.Message{request}, trailing...), Fragments: frags})
		if err != nil {
			t.Fatal(err)
		}
		want := append(append([]*agentschema.Message(nil), initial.Messages...), trailing...)
		if !reflect.DeepEqual(resumed.Messages, want) || !reflect.DeepEqual(resumed.Fragments, initial.Fragments) || resumed.InjectedBytes != initial.InjectedBytes {
			t.Fatalf("turn context changed after trailing messages")
		}
		if request.Content != "continue" || tool.Content != "evidence" || state.Content != "updated workspace state" {
			t.Fatal("assembly mutated canonical messages")
		}
	}
	withoutInput, err := a.Assemble(t.Context(), AssembleRequest{Messages: []*agentschema.Message{state, assistant, tool, completion}, Fragments: frags})
	if err != nil || withoutInput.Fragments[1].Included || !reflect.DeepEqual(withoutInput.Messages[1:], []*agentschema.Message{state, assistant, tool, completion}) {
		t.Fatalf("turn context attached without user request: %v", err)
	}

	const want = "# State\n\nabc\n\n> " + DefaultTruncationNotice + "\n\n---\n\n# User request\n\ncontinue"
	res, err := NewAssembler(Budget{MaxFragmentBytes: 3, MaxTotalBytes: len(want) - len("continue")}).Assemble(t.Context(), AssembleRequest{
		Messages:  []*agentschema.Message{agentschema.UserMessage("continue")},
		Fragments: []Fragment{{Source: "workspace.state", Title: "State", Purpose: "resume", Content: "abcd", Placement: PlacementFinalUserPrefix, Included: true}},
	})
	if err != nil || res.Messages[0].Content != want || res.InjectedBytes != len(want)-len("continue") || res.Fragments[0].Content != "abc" || !res.Fragments[0].Truncated || res.Fragments[0].Hash == "" {
		t.Fatalf("truncation/render mismatch: %#v err=%v", res, err)
	}
	if _, err := NewAssembler(Budget{MaxFragmentBytes: 64, MaxTotalBytes: 16}).Assemble(t.Context(), AssembleRequest{
		Messages:  []*agentschema.Message{agentschema.UserMessage("continue")},
		Fragments: []Fragment{{Source: "s", Title: "T", Purpose: "p", Content: "complete bounded state", Placement: PlacementFinalUserPrefix, Included: true}},
	}); err == nil || !strings.Contains(err.Error(), "context injected bytes") {
		t.Fatalf("expected total budget overflow, got %v", err)
	}
	in := agentschema.UserMessage("write")
	in.Extra = map[string]any{"nested": []any{"original"}}
	audit, err := a.Assemble(t.Context(), AssembleRequest{
		Messages:  []*agentschema.Message{in},
		Fragments: []Fragment{{Source: "display.tool", Purpose: "audit", Content: "raw", Placement: PlacementAuditOnly, Included: true}},
	})
	if err != nil || audit.Messages[0].Content != "write" || audit.InjectedBytes != 0 || audit.Fragments[0].Hash == "" {
		t.Fatalf("audit fragment leaked: %#v err=%v", audit, err)
	}
	audit.Messages[0].Extra["nested"].([]any)[0] = "changed"
	if in.Extra["nested"].([]any)[0] != "original" {
		t.Fatal("mutable alias to input transcript")
	}
	if _, err := NewAssembler(Budget{MaxFragments: 1}).Assemble(t.Context(), AssembleRequest{Fragments: []Fragment{{Content: "1"}, {Content: "2"}}}); err == nil || !strings.Contains(err.Error(), "fragment count") {
		t.Fatalf("expected fragment count error, got %v", err)
	}
	if _, err := a.Assemble(t.Context(), AssembleRequest{Fragments: []Fragment{{Content: "x", Placement: Placement("future"), Included: true}}}); err == nil || !strings.Contains(err.Error(), "placement") {
		t.Fatalf("expected placement error, got %v", err)
	}
}

func TestCombineContextSourcesAndExportLifecycleFragments(t *testing.T) {
	first := stubContextSource{id: agentschema.CapabilityIdentity{Kind: "context.first", Version: 1}, fragments: []agentschema.ContextFragment{{Resource: "first"}}}
	second := stubContextSource{id: agentschema.CapabilityIdentity{Kind: "context.second", Version: 2, ConfigHash: "cfg"}, fragments: []agentschema.ContextFragment{{Resource: "second"}}}
	combined, err := CombineContextSources(nil, first, second)
	if err != nil || combined.Identity().Kind != "context.combined" || combined.Identity().ConfigHash == "" {
		t.Fatalf("combined=%#v err=%v", combined, err)
	}
	frags, err := combined.Materialize(t.Context(), ContextRequest{})
	if err != nil || !reflect.DeepEqual([]string{frags[0].Resource, frags[1].Resource}, []string{"first", "second"}) {
		t.Fatalf("order=%#v err=%v", frags, err)
	}
	if rev, err := CombineContextSources(second, first); err != nil || rev.Identity().ConfigHash == combined.Identity().ConfigHash {
		t.Fatalf("order not reflected in hash: %v", err)
	}
	if empty, err := CombineContextSources(nil); err != nil || empty != nil {
		t.Fatalf("empty=%#v err=%v", empty, err)
	}
	if single, err := CombineContextSources(first); err != nil || single.Identity() != first.Identity() {
		t.Fatalf("single=%#v err=%v", single, err)
	}
	if _, err := CombineContextSources(stubContextSource{}); err == nil || !strings.Contains(err.Error(), "capability identity is incomplete") {
		t.Fatalf("expected incomplete identity error, got %v", err)
	}
	failed, _ := CombineContextSources(first, stubContextSource{id: agentschema.CapabilityIdentity{Kind: "context.failed", Version: 1}, err: errors.New("boom")})
	if _, err := failed.Materialize(t.Context(), ContextRequest{}); err == nil || !strings.Contains(err.Error(), "context.failed") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected wrapped materialize error, got %v", err)
	}

	res, err := NewAssembler(Budget{}).Assemble(t.Context(), AssembleRequest{
		Messages: []*agentschema.Message{agentschema.UserMessage("continue")},
		Fragments: []Fragment{
			{ID: "rules", Source: "project.rules", Title: "Rules", Purpose: "stable", Content: "Do work.", Placement: PlacementLeadingMessage, Limit: 128 << 10, Included: true},
			{ID: "selection", Source: "editor.selection", Title: "Selection", Purpose: "focus", Content: "ch 3", Placement: PlacementFinalUserPrefix, Limit: 128 << 10, Included: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	exported, err := ExportLifecycleFragments(res)
	if err != nil || len(exported) != 2 || exported[0].Placement != agentschema.ContextLeadingMessage || exported[0].Content != res.Messages[0].Content || exported[1].Placement != agentschema.ContextAuditOnly || exported[1].Resource != "selection" || exported[0].HardLimit < DefaultLifecycleHardLimit {
		t.Fatalf("exported=%#v err=%v", exported, err)
	}
	stateRes, _ := NewAssembler(Budget{}).Assemble(t.Context(), AssembleRequest{
		Messages: []*agentschema.Message{agentschema.UserMessage("continue")},
		Fragments: []Fragment{{
			ID: "ws", StateID: "ws", Source: "ws.snap", Purpose: "state", Content: "v1",
			Placement: PlacementLeadingMessage, Stability: agentschema.ContextSessionState, Limit: 128 << 10, Included: true,
		}},
	})
	stateExp, err := ExportLifecycleFragments(stateRes)
	if err != nil || len(stateExp) != 1 || stateExp[0].Placement != agentschema.ContextStateMessage || stateExp[0].Role != "" {
		t.Fatalf("session state export=%#v err=%v", stateExp, err)
	}
}
