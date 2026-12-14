package context

import (
	stdcontext "context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func TestAssemblerValidationAndBudgets(t *testing.T) {
	if b := DefaultBudget(); b.MaxFragmentBytes <= 128<<10 || b.MaxTotalBytes <= 128<<10 || b.MaxFragments <= 0 || b.MaxMetadataFieldBytes <= 0 {
		t.Fatalf("unexpected default budget: %#v", b)
	}

	const tail = "UNBOUNDED_PLACEMENT_TAIL"
	for _, tc := range []struct {
		name   string
		budget Budget
		req    AssembleRequest
		want   string
		check  func(error) bool
	}{
		{
			name: "unknown placement",
			req:  AssembleRequest{Messages: []*agentschema.Message{agentschema.UserMessage("继续写")}, Fragments: []Fragment{{Source: "workspace.invalid", Purpose: "test", Content: "payload", Placement: Placement("future_placement"), Included: true}}},
			want: "placement",
		},
		{
			name:   "bounded placement diagnostic",
			budget: Budget{MaxMetadataFieldBytes: 7},
			req:    AssembleRequest{Messages: []*agentschema.Message{agentschema.UserMessage("继续写")}, Fragments: []Fragment{{Content: "payload", Placement: Placement(strings.Repeat("界", 100) + tail)}}},
			check:  func(err error) bool { return utf8.ValidString(err.Error()) && !strings.Contains(err.Error(), tail) && len(err.Error()) <= 128 },
		},
		{
			name:   "total budget cannot fit one rune",
			budget: Budget{MaxFragmentBytes: 8, MaxTotalBytes: 1},
			req:    AssembleRequest{Messages: []*agentschema.Message{agentschema.UserMessage("继续写")}, Fragments: []Fragment{{Source: "workspace.unicode", Purpose: "utf8", Content: "界", Placement: PlacementFinalUserPrefix, Included: true}}},
			want:   "context injected bytes",
		},
		{
			name:   "fragment count limit",
			budget: Budget{MaxFragments: 2, MaxFragmentBytes: 64, MaxTotalBytes: 256},
			req:    AssembleRequest{Messages: []*agentschema.Message{agentschema.UserMessage("继续写")}, Fragments: []Fragment{{Content: "1", Placement: PlacementAuditOnly}, {Content: "2", Placement: PlacementAuditOnly}, {Content: "3", Placement: PlacementAuditOnly}}},
			want:   "fragment count 3 exceeds limit 2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewAssembler(tc.budget).Assemble(stdcontext.Background(), tc.req)
			if err == nil || (tc.want != "" && !strings.Contains(err.Error(), tc.want)) || (tc.check != nil && !tc.check(err)) {
				t.Fatalf("unexpected err: %v", err)
			}
		})
	}
}

func TestAssemblerPlacementsMetadataAndTruncation(t *testing.T) {
	const userMsg = "继续写"
	const wantFinal = "# 动态状态\n\nState snapshots may be stale; tool reads are authoritative.\n\n界\n\n---\n\n" + finalUserRequestWrapper + userMsg
	res, err := NewAssembler(Budget{MaxFragmentBytes: 64, MaxTotalBytes: len(wantFinal) - len(userMsg)}).Assemble(stdcontext.Background(), AssembleRequest{
		Messages:  []*agentschema.Message{agentschema.UserMessage(userMsg)},
		Fragments: []Fragment{{Source: "workspace.progress", Title: "动态状态", Purpose: "定位续写位置", Content: "界", Placement: PlacementFinalUserPrefix, Included: true}},
	})
	if err != nil || res.Messages[0].Content != wantFinal || res.InjectedBytes != len(wantFinal)-len(userMsg) || res.Fragments[0].Truncated {
		t.Fatalf("final user prefix mismatch: %#v err=%v", res, err)
	}

	const wantLeading = "# 稳定标题\n\nThe following content is a bounded, low-churn snapshot from the current workspace, placed near the beginning of model input for stable prefix caching. Use tools with the source path when more complete or current content is required.\n\n界"
	res, err = NewAssembler(Budget{MaxFragmentBytes: 64, MaxTotalBytes: len(wantLeading)}).Assemble(stdcontext.Background(), AssembleRequest{
		Messages:  []*agentschema.Message{agentschema.UserMessage(userMsg)},
		Fragments: []Fragment{{Source: "workspace.stable", Title: "稳定标题", Purpose: "背景", Content: "界", Placement: PlacementLeadingMessage, Included: true}},
	})
	if err != nil || len(res.Messages) != 2 || res.Messages[0].Content != wantLeading || res.Messages[1].Content != userMsg || res.InjectedBytes != len(wantLeading) || res.Fragments[0].Truncated {
		t.Fatalf("leading message mismatch: %#v err=%v", res, err)
	}

	res, err = NewAssembler(Budget{MaxFragments: 4, MaxMetadataFieldBytes: 7, MaxFragmentBytes: 12, MaxTotalBytes: 1024}).Assemble(stdcontext.Background(), AssembleRequest{
		Messages:     []*agentschema.Message{agentschema.UserMessage(userMsg)},
		Fragments:    []Fragment{{ID: "标识标识", Source: "来源来源", Title: "标题标题", Purpose: "用途用途", Content: strings.Repeat("正文", 20), Placement: PlacementFinalUserPrefix, Included: true, Note: "备注备注"}},
		PreviewChars: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	f := res.Fragments[0]
	for name, v := range map[string]string{"id": f.ID, "source": f.Source, "title": f.Title, "purpose": f.Purpose, "note": f.Note, "preview": res.Ledger[0].Preview} {
		if len(v) > 7 || !utf8.ValidString(v) {
			t.Fatalf("%s = %q (%d bytes), want valid UTF-8 <=7", name, v, len(v))
		}
	}
	if f.ID != "标识" || !strings.HasPrefix(res.Messages[0].Content, "# 标题\n\n") || strings.Contains(res.Messages[0].Content, "标题标题") {
		t.Fatalf("metadata bounding failed: %#v msg=%q", f, res.Messages[0].Content)
	}

	// Audit-only, explicitly excluded, and non-user final message must not inject into model text.
	for _, tc := range []struct {
		msgs []*agentschema.Message
		frag Fragment
	}{
		{[]*agentschema.Message{agentschema.UserMessage(userMsg)}, Fragment{Source: "display.thinking", Purpose: "audit", Content: "raw", Placement: PlacementAuditOnly, Included: true}},
		{[]*agentschema.Message{agentschema.UserMessage(userMsg)}, Fragment{Source: "workspace.opt", Purpose: "opt", Content: "out", Placement: PlacementFinalUserPrefix, Included: false}},
		{[]*agentschema.Message{agentschema.AssistantMessage("已有回复", nil)}, Fragment{Source: "workspace.progress", Purpose: "turn", Content: "progress", Placement: PlacementFinalUserPrefix, Included: true}},
	} {
		r, err := NewAssembler(Budget{}).Assemble(stdcontext.Background(), AssembleRequest{Messages: tc.msgs, Fragments: []Fragment{tc.frag}})
		if err != nil || r.InjectedBytes != 0 || r.Messages[0].Content != tc.msgs[0].Content || r.Fragments[0].Hash == "" {
			t.Fatalf("non-injected case failed: %#v err=%v", r, err)
		}
	}

	const wantMulti = "# 作品大纲\n\nState snapshots may be stale; tool reads are authoritative.\n\nabcde\n\n> " + truncationNotice + "\n\n---\n\n# 作品进度\n\nState snapshots may be stale; tool reads are authoritative.\n\nwxyzw\n\n> " + truncationNotice + "\n\n---\n\n" + finalUserRequestWrapper + userMsg
	res, err = NewAssembler(Budget{MaxFragmentBytes: 5, MaxTotalBytes: 4096}).Assemble(stdcontext.Background(), AssembleRequest{
		Messages: []*agentschema.Message{agentschema.UserMessage(userMsg)},
		Fragments: []Fragment{
			{Source: "workspace.outline", Title: "作品大纲", Purpose: "大纲", Content: "abcdef", Placement: PlacementFinalUserPrefix, Included: true},
			{Source: "workspace.progress", Title: "作品进度", Purpose: "进度", Content: strings.Repeat("wxyz", 50), Placement: PlacementFinalUserPrefix, Included: true},
		},
	})
	if err != nil || len(res.Fragments) != 2 || res.Fragments[0].Content != "abcde" || !res.Fragments[0].Truncated ||
		res.Fragments[1].Content != "wxyzw" || !res.Fragments[1].Truncated ||
		res.Messages[0].Content != wantMulti || res.InjectedBytes != len(wantMulti)-len(userMsg) || len(res.Ledger) != 2 {
		t.Fatalf("multi-fragment truncation failed: %#v err=%v", res, err)
	}
}

func TestNormalizeModelContextMessages(t *testing.T) {
	mkCall := func(id, name, args string) agentschema.ToolCall {
		return agentschema.ToolCall{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: name, Arguments: args}}
	}

	// 1. Preserves valid rich exchange without aliasing caller state.
	call := mkCall("text_tool_call_stable", "read", `{"path":"chapter.md"}`)
	richRes := agentschema.ToolMessage(agentschema.ToolResult{
		ModelContent: "complete rich chapter", DisplayContent: "complete rich chapter", Status: agentschema.ToolResultSuccess,
		ResultRetention: agentschema.ToolResultProtected,
		ContextHints:    &agentschema.ToolResultContextHints{Recovery: agentschema.ToolResultRecoveryHint{Kind: agentschema.ToolResultRecoveryRead, Reference: map[string]any{"path": "chapter.md"}}, ContextValue: agentschema.ToolResultContextDiscardable},
	}, call.ID, agentschema.WithToolName("read"))
	richIn := []*agentschema.Message{agentschema.SystemMessage("system"), agentschema.AssistantMessage("I will inspect it.", []agentschema.ToolCall{call}), richRes, agentschema.UserMessage("continue")}
	got, err := NormalizeModelContextMessages(richIn)
	if err != nil || !reflect.DeepEqual(got, richIn) || got[2] == richIn[2] || got[2].ToolResult == richIn[2].ToolResult {
		t.Fatalf("rich exchange failed: %#v err=%v", got, err)
	}
	got[2].ToolResult.ContextHints.Recovery.Reference["path"] = "mutated"
	if richIn[2].ToolResult.ContextHints.Recovery.Reference["path"] != "chapter.md" {
		t.Fatal("normalizer aliased rich result metadata")
	}

	// 2. Repairs unique missing result deterministically and idempotently.
	missingCall := mkCall("text_tool_call_stable", "write", `{"path":"chapter.md"}`)
	first, err := NormalizeModelContextMessages([]*agentschema.Message{agentschema.AssistantMessage("", []agentschema.ToolCall{missingCall}), agentschema.UserMessage("continue")})
	second, err2 := NormalizeModelContextMessages(first)
	if err != nil || err2 != nil || !reflect.DeepEqual(first, second) || len(first) != 3 ||
		first[1].ToolCallID != missingCall.ID || first[1].ToolResult == nil ||
		first[1].ToolResult.SyntheticReason != agentschema.ToolSyntheticEffectUnknown || !IsUnknownToolEffectResult(first[1].Content) || first[1].ToolResult.ResultRetention != "" {
		t.Fatalf("missing-result repair failed: %#v err=%v/%v", first, err, err2)
	}

	// 3. Drops ambiguous halves atomically while preserving valid and repairable siblings.
	valid, missing, invalid := mkCall("valid", "read", `{}`), mkCall("missing", "write", `{}`), mkCall("invalid", "read", `{"path":`)
	dupA, dupB, dupRes := mkCall("duplicate-call", "read", `{}`), mkCall("duplicate-call", "write", `{}`), mkCall("duplicate-result", "read", `{}`)
	validRes := agentschema.ToolMessage(agentschema.TextToolResult("rich valid result"), valid.ID, agentschema.WithToolName("read"))
	validRes.ToolResult.ResultRetention = agentschema.ToolResultProtected
	ambiguous, err := NormalizeModelContextMessages([]*agentschema.Message{
		agentschema.AssistantMessage("narration", []agentschema.ToolCall{valid, missing, invalid, dupA, dupB, dupRes}),
		validRes,
		agentschema.ToolMessage(agentschema.TextToolResult("invalid"), invalid.ID),
		agentschema.ToolMessage(agentschema.TextToolResult("dup call"), dupA.ID),
		agentschema.ToolMessage(agentschema.TextToolResult("dup1"), dupRes.ID),
		agentschema.ToolMessage(agentschema.TextToolResult("dup2"), dupRes.ID),
		agentschema.ToolMessage(agentschema.TextToolResult("orphan"), "orphan"),
		agentschema.UserMessage("continue"),
	})
	if err != nil || len(ambiguous) != 4 || len(ambiguous[0].ToolCalls) != 2 || ambiguous[0].ToolCalls[0].ID != valid.ID ||
		ambiguous[1].ToolCallID != missing.ID || !IsUnknownToolEffectResult(ambiguous[1].Content) ||
		ambiguous[2].ToolCallID != valid.ID || ambiguous[2].ToolResult.ResultRetention != agentschema.ToolResultProtected {
		t.Fatalf("ambiguous normalization failed: %#v err=%v", ambiguous, err)
	}

	// 4. Preserves recoverable malformed arguments, drops late orphans, scopes local call IDs per batch, rejects unknown roles.
	malCall := mkCall("invalid-json", "read", `[`)
	malRes := agentschema.ToolMessage(agenttool.SyntheticToolResult(agentschema.ToolResultError, agentschema.ToolSyntheticInvalidArguments, `{"error":{"code":"invalid_arguments"}}`), malCall.ID, agentschema.WithToolName("read"))
	got, err = NormalizeModelContextMessages([]*agentschema.Message{agentschema.AssistantMessage("", []agentschema.ToolCall{malCall}), malRes})
	if err != nil || len(got) != 2 || got[0].ToolCalls[0].Function.Arguments != `{}` || got[1].ToolResult.SyntheticReason != agentschema.ToolSyntheticInvalidArguments {
		t.Fatalf("malformed arguments failed: %#v err=%v", got, err)
	}

	lateCall := mkCall("late-result", "write", `{}`)
	got, err = NormalizeModelContextMessages([]*agentschema.Message{agentschema.AssistantMessage("", []agentschema.ToolCall{lateCall}), agentschema.UserMessage("new turn"), agentschema.ToolMessage(agentschema.TextToolResult("late"), lateCall.ID)})
	if err != nil || len(got) != 3 || !IsUnknownToolEffectResult(got[1].Content) || got[2].Content != "new turn" {
		t.Fatalf("late orphan failed: %#v err=%v", got, err)
	}

	c1, c2 := mkCall("local-id", "read", `{"path":"1.md"}`), mkCall("local-id", "read", `{"path":"2.md"}`)
	reusedIn := []*agentschema.Message{agentschema.AssistantMessage("", []agentschema.ToolCall{c1}), agentschema.ToolMessage(agentschema.TextToolResult("one"), c1.ID), agentschema.UserMessage("next"), agentschema.AssistantMessage("", []agentschema.ToolCall{c2})}
	got, err = NormalizeModelContextMessages(reusedIn)
	if err != nil || len(got) != 5 || !reflect.DeepEqual(got[:4], reusedIn) || !IsUnknownToolEffectResult(got[4].Content) {
		t.Fatalf("local id reuse failed: %#v err=%v", got, err)
	}

	if _, err := NormalizeModelContextMessages([]*agentschema.Message{{Role: agentschema.RoleType("unsupported"), Content: "x"}}); !errors.Is(err, ErrInvalidModelContextProtocol) {
		t.Fatalf("expected ErrInvalidModelContextProtocol, got %v", err)
	}
}
