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

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func TestAssemblerValidationAndBudgets(t *testing.T) {
	b := DefaultBudget()
	check(t, b.MaxFragmentBytes > 128<<10 && b.MaxTotalBytes > 128<<10 && b.MaxFragments > 0 && b.MaxMetadataFieldBytes > 0, "unexpected default budget: %#v", b)
	const tail = "UNBOUNDED_PLACEMENT_TAIL"
	u := []*agentschema.Message{agentschema.UserMessage("继续写")}
	for _, tc := range []struct {
		name   string
		budget Budget
		frags  []Fragment
		want   string
		check  func(error) bool
	}{
		{"unknown placement", Budget{}, []Fragment{{Source: "workspace.invalid", Purpose: "test", Content: "payload", Placement: Placement("future_placement"), Included: true}}, "placement", nil},
		{"bounded placement diagnostic", Budget{MaxMetadataFieldBytes: 7}, []Fragment{{Content: "payload", Placement: Placement(strings.Repeat("界", 100) + tail)}}, "", func(err error) bool {
			return utf8.ValidString(err.Error()) && !strings.Contains(err.Error(), tail) && len(err.Error()) <= 128
		}},
		{"total budget cannot fit one rune", Budget{MaxFragmentBytes: 8, MaxTotalBytes: 1}, []Fragment{{Source: "workspace.unicode", Purpose: "utf8", Content: "界", Placement: PlacementFinalUserPrefix, Included: true}}, "context injected bytes", nil},
		{"fragment count limit", Budget{MaxFragments: 2, MaxFragmentBytes: 64, MaxTotalBytes: 256}, []Fragment{{Content: "1", Placement: PlacementAuditOnly}, {Content: "2", Placement: PlacementAuditOnly}, {Content: "3", Placement: PlacementAuditOnly}}, "fragment count 3 exceeds limit 2", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewAssembler(tc.budget).Assemble(stdcontext.Background(), AssembleRequest{Messages: u, Fragments: tc.frags})
			check(t, err != nil && (tc.want == "" || strings.Contains(err.Error(), tc.want)) && (tc.check == nil || tc.check(err)), "unexpected err: %v", err)
		})
	}
}

func TestAssemblerPlacementsMetadataAndTruncation(t *testing.T) {
	const userMsg = "继续写"
	assemble := func(b Budget, msgs []*agentschema.Message, frags []Fragment, preview int) Result {
		t.Helper()
		res, err := NewAssembler(b).Assemble(stdcontext.Background(), AssembleRequest{Messages: msgs, Fragments: frags, PreviewChars: preview})
		check(t, err == nil, "assemble failed: %v", err)
		return res
	}
	userMsgs := func() []*agentschema.Message { return []*agentschema.Message{agentschema.UserMessage(userMsg)} }

	const wantFinal = "# 动态状态\n\n" + finalUserSourceNote + "\n\n界\n\n---\n\n" + finalUserRequestWrapper + userMsg
	res := assemble(Budget{MaxFragmentBytes: 64, MaxTotalBytes: len(wantFinal) - len(userMsg)}, userMsgs(),
		[]Fragment{{Source: "workspace.progress", Title: "动态状态", Purpose: "定位续写位置", Content: "界", Placement: PlacementFinalUserPrefix, Included: true}}, 0)
	check(t, res.Messages[0].Content == wantFinal && res.InjectedBytes == len(wantFinal)-len(userMsg) && !res.Fragments[0].Truncated, "final user prefix mismatch: %#v", res)

	const wantLeading = "# 稳定标题\n\n" + leadingSourceNote + "\n\n界"
	res = assemble(Budget{MaxFragmentBytes: 64, MaxTotalBytes: len(wantLeading)}, userMsgs(),
		[]Fragment{{Source: "workspace.stable", Title: "稳定标题", Purpose: "背景", Content: "界", Placement: PlacementLeadingMessage, Included: true}}, 0)
	check(t, len(res.Messages) == 2 && res.Messages[0].Content == wantLeading && res.Messages[1].Content == userMsg && res.InjectedBytes == len(wantLeading) && !res.Fragments[0].Truncated, "leading mismatch: %#v", res)

	res = assemble(Budget{MaxFragments: 4, MaxMetadataFieldBytes: 7, MaxFragmentBytes: 12, MaxTotalBytes: 1024}, userMsgs(),
		[]Fragment{{ID: "标识标识", Source: "来源来源", Title: "标题标题", Purpose: "用途用途", Content: strings.Repeat("正文", 20), Placement: PlacementFinalUserPrefix, Included: true, Note: "备注备注"}}, 1000)
	f := res.Fragments[0]
	for name, v := range map[string]string{"id": f.ID, "source": f.Source, "title": f.Title, "purpose": f.Purpose, "note": f.Note, "preview": res.Ledger[0].Preview} {
		check(t, len(v) <= 7 && utf8.ValidString(v), "%s = %q (%d bytes), want valid UTF-8 <=7", name, v, len(v))
	}
	check(t, f.ID == "标识" && strings.HasPrefix(res.Messages[0].Content, "# 标题\n\n") && !strings.Contains(res.Messages[0].Content, "标题标题"), "metadata bounding failed: %#v", f)

	for _, tc := range []struct {
		msgs []*agentschema.Message
		frag Fragment
	}{
		{userMsgs(), Fragment{Source: "display.thinking", Purpose: "audit", Content: "raw", Placement: PlacementAuditOnly, Included: true}},
		{userMsgs(), Fragment{Source: "workspace.opt", Purpose: "opt", Content: "out", Placement: PlacementFinalUserPrefix, Included: false}},
		{[]*agentschema.Message{agentschema.AssistantMessage("已有回复", nil)}, Fragment{Source: "workspace.progress", Purpose: "turn", Content: "progress", Placement: PlacementFinalUserPrefix, Included: true}},
	} {
		r := assemble(Budget{}, tc.msgs, []Fragment{tc.frag}, 0)
		check(t, r.InjectedBytes == 0 && r.Messages[0].Content == tc.msgs[0].Content && r.Fragments[0].Hash != "", "non-injected case failed: %#v", r)
	}

	const wantMulti = "# 作品大纲\n\n" + finalUserSourceNote + "\n\nabcde\n\n> " + truncationNotice + "\n\n---\n\n# 作品进度\n\n" + finalUserSourceNote + "\n\nwxyzw\n\n> " + truncationNotice + "\n\n---\n\n" + finalUserRequestWrapper + userMsg
	res = assemble(Budget{MaxFragmentBytes: 5, MaxTotalBytes: 4096}, userMsgs(), []Fragment{
		{Source: "workspace.outline", Title: "作品大纲", Purpose: "大纲", Content: "abcdef", Placement: PlacementFinalUserPrefix, Included: true},
		{Source: "workspace.progress", Title: "作品进度", Purpose: "进度", Content: strings.Repeat("wxyz", 50), Placement: PlacementFinalUserPrefix, Included: true},
	}, 0)
	check(t, len(res.Fragments) == 2 && res.Fragments[0].Content == "abcde" && res.Fragments[0].Truncated &&
		res.Fragments[1].Content == "wxyzw" && res.Fragments[1].Truncated &&
		res.Messages[0].Content == wantMulti && res.InjectedBytes == len(wantMulti)-len(userMsg) && len(res.Ledger) == 2, "multi-fragment truncation failed: %#v", res)
}

func TestNormalizeModelContextMessages(t *testing.T) {
	mkCall := func(id, name, args string) agentschema.ToolCall {
		return agentschema.ToolCall{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: name, Arguments: args}}
	}
	uMsg := agentschema.UserMessage
	aMsg := func(content string, calls ...agentschema.ToolCall) *agentschema.Message {
		return agentschema.AssistantMessage(content, calls)
	}
	tMsg := func(id, text string) *agentschema.Message {
		return agentschema.ToolMessage(agentschema.TextToolResult(text), id)
	}
	isUnknown := func(s string) bool { return strings.TrimSpace(s) == agenttool.UnknownToolEffectResult }
	norm := func(msgs ...*agentschema.Message) []*agentschema.Message {
		t.Helper()
		got, err := NormalizeModelContextMessages(msgs)
		check(t, err == nil, "NormalizeModelContextMessages: %v", err)
		return got
	}

	call := mkCall("text_tool_call_stable", "read", `{"path":"chapter.md"}`)
	richRes := agentschema.ToolMessage(agentschema.ToolResult{
		ModelContent: "complete rich chapter", DisplayContent: "complete rich chapter", Status: agentschema.ToolResultSuccess, ResultRetention: agentschema.ToolResultProtected,
		ContextHints: &agentschema.ToolResultContextHints{Recovery: agentschema.ToolResultRecoveryHint{Kind: agentschema.ToolResultRecoveryRead, Reference: map[string]any{"path": "chapter.md"}}, ContextValue: agentschema.ToolResultContextDiscardable},
	}, call.ID, agentschema.WithToolName("read"))
	richIn := []*agentschema.Message{agentschema.SystemMessage("system"), aMsg("I will inspect it.", call), richRes, uMsg("continue")}
	got := norm(richIn...)
	check(t, reflect.DeepEqual(got, richIn) && got[2] != richIn[2] && got[2].ToolResult != richIn[2].ToolResult, "rich exchange failed: %#v", got)
	got[2].ToolResult.ContextHints.Recovery.Reference["path"] = "mutated"
	check(t, richIn[2].ToolResult.ContextHints.Recovery.Reference["path"] == "chapter.md", "normalizer aliased rich result metadata")

	missingCall := mkCall("text_tool_call_stable", "write", `{"path":"chapter.md"}`)
	first := norm(aMsg("", missingCall), uMsg("continue"))
	check(t, reflect.DeepEqual(first, norm(first...)) && len(first) == 3 &&
		first[1].ToolCallID == missingCall.ID && first[1].ToolResult != nil &&
		first[1].ToolResult.SyntheticReason == agentschema.ToolSyntheticEffectUnknown && isUnknown(first[1].Content) && first[1].ToolResult.ResultRetention == "", "missing-result repair failed: %#v", first)

	valid, missing, invalid := mkCall("valid", "read", `{}`), mkCall("missing", "write", `{}`), mkCall("invalid", "read", `{"path":`)
	dupA, dupB, dupRes := mkCall("duplicate-call", "read", `{}`), mkCall("duplicate-call", "write", `{}`), mkCall("duplicate-result", "read", `{}`)
	validRes := agentschema.ToolMessage(agentschema.TextToolResult("rich valid result"), valid.ID, agentschema.WithToolName("read"))
	validRes.ToolResult.ResultRetention = agentschema.ToolResultProtected
	ambiguous := norm(aMsg("narration", valid, missing, invalid, dupA, dupB, dupRes),
		validRes, tMsg(invalid.ID, "invalid"), tMsg(dupA.ID, "dup call"), tMsg(dupRes.ID, "dup1"), tMsg(dupRes.ID, "dup2"), tMsg("orphan", "orphan"), uMsg("continue"))
	check(t, len(ambiguous) == 4 && len(ambiguous[0].ToolCalls) == 2 && ambiguous[0].ToolCalls[0].ID == valid.ID &&
		ambiguous[1].ToolCallID == missing.ID && isUnknown(ambiguous[1].Content) &&
		ambiguous[2].ToolCallID == valid.ID && ambiguous[2].ToolResult.ResultRetention == agentschema.ToolResultProtected, "ambiguous normalization failed: %#v", ambiguous)

	malCall := mkCall("invalid-json", "read", `[`)
	malRes := agentschema.ToolMessage(agenttool.SyntheticToolResult(agentschema.ToolResultError, agentschema.ToolSyntheticInvalidArguments, `{"error":{"code":"invalid_arguments"}}`), malCall.ID, agentschema.WithToolName("read"))
	got = norm(aMsg("", malCall), malRes)
	check(t, len(got) == 2 && got[0].ToolCalls[0].Function.Arguments == `{}` && got[1].ToolResult.SyntheticReason == agentschema.ToolSyntheticInvalidArguments, "malformed args failed: %#v", got)

	lateCall := mkCall("late-result", "write", `{}`)
	got = norm(aMsg("", lateCall), uMsg("new turn"), tMsg(lateCall.ID, "late"))
	check(t, len(got) == 3 && isUnknown(got[1].Content) && got[2].Content == "new turn", "late orphan failed: %#v", got)

	c1, c2 := mkCall("local-id", "read", `{"path":"1.md"}`), mkCall("local-id", "read", `{"path":"2.md"}`)
	reusedIn := []*agentschema.Message{aMsg("", c1), tMsg(c1.ID, "one"), uMsg("next"), aMsg("", c2)}
	got = norm(reusedIn...)
	check(t, len(got) == 5 && reflect.DeepEqual(got[:4], reusedIn) && isUnknown(got[4].Content), "local id reuse failed: %#v", got)

	_, err := NormalizeModelContextMessages([]*agentschema.Message{{Role: agentschema.RoleType("unsupported"), Content: "x"}})
	check(t, errors.Is(err, ErrInvalidModelContextProtocol), "expected ErrInvalidModelContextProtocol, got %v", err)
}
