package history

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func testStateFrag(rev, content string) agentschema.ContextFragment {
	return agentschema.ContextFragment{
		Source: "test.workspace", Purpose: "provide current workspace state", Resource: "workspace",
		Revision: rev, StateID: "workspace", Stability: agentschema.ContextSessionState, Placement: agentschema.ContextStateMessage,
		Rendering: agentschema.ContextRenderVerbatim, Content: content, HardLimit: 64 << 10,
	}
}

func protectedToolMsg(callID, path string, status agentschema.ToolResultStatus) *agentschema.Message {
	return &agentschema.Message{
		Role: agentschema.ToolRole, Content: "FULL RAW TOOL BODY MUST NOT ENTER SUMMARY", ToolCallID: callID, ToolName: "write",
		ToolResult: &agentschema.ToolResultSummary{
			Status: status, ResultRetention: agentschema.ToolResultProtected,
			ProtectedReceipt: &agentschema.ToolResultProtectedReceipt{SanitizedArguments: fmt.Sprintf(`{"path":%q}`, path), Outcome: `{"changed":true}`},
			Artifacts: []agentschema.ToolArtifactRef{{
				ID: "private-artifact-id", Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput,
				ReadablePath: path, ContentType: "text/plain", SHA256: strings.Repeat("a", 64),
				EstimatedBytes: 1024, EstimatedTokens: 256, Complete: true,
			}},
		},
	}
}

func TestCompactionGroupsCalibrationAndProjectionAuthority(t *testing.T) {
	if got := (CompactionMetrics{ObservedPromptTokens: 500, ObservedEstimateTokens: 1000}).CalibratedTokens(800); got != 800 {
		t.Fatalf("downward calibration=%d, want 800", got)
	}
	old := []*agentschema.Message{agentschema.UserMessage("old task"), agentschema.AssistantMessage(strings.Repeat("old evidence ", 1000), nil)}
	latest := []*agentschema.Message{
		agentschema.UserMessage("current task"),
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "a", Function: agentschema.FunctionCall{Name: "read"}}, {ID: "b", Function: agentschema.FunctionCall{Name: "read"}}}),
		{Role: agentschema.ToolRole, ToolCallID: "a", Content: "a result"}, {Role: agentschema.ToolRole, ToolCallID: "b", Content: "b result"},
	}
	for _, suffix := range [][]*agentschema.Message{nil, {agentschema.UserMessage("steer")}, {agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "pending", Function: agentschema.FunctionCall{Name: "read"}}})}} {
		msgs := append(append(agentschema.CloneMessages(old), agentschema.CloneMessages(latest)...), agentschema.CloneMessages(suffix)...)
		groups, ends, _ := (*HistoryArchive)(nil).CompactionGroups(msgs, msgs, CompactionRecord{}, false)
		if !reflect.DeepEqual(ends, []int{2}) || len(groups) != 1 || !reflect.DeepEqual(groups[0].Messages, old) {
			t.Fatalf("groups=%#v ends=%v", groups, ends)
		}
		groups[0].Messages[0].Content = "changed"
		if msgs[0].Content != "old task" {
			t.Fatal("mutated source")
		}
	}
	if groups, _, _ := (*HistoryArchive)(nil).CompactionGroups(append(agentschema.CloneMessages(old), latest[:3]...), append(agentschema.CloneMessages(old), latest[:3]...), CompactionRecord{}, false); len(groups) != 0 {
		t.Fatal("incomplete batch displaced newest complete step")
	}
	msgs := []*agentschema.Message{agentschema.UserMessage("old"), agentschema.AssistantMessage("a1", nil), agentschema.UserMessage("new"), agentschema.AssistantMessage("a2", nil), agentschema.UserMessage("latest"), agentschema.AssistantMessage("a3", nil)}
	if groups, ends, _ := (*HistoryArchive)(nil).CompactionGroups(msgs, msgs, CompactionRecord{ReplacementTo: 2}, true); !reflect.DeepEqual(ends, []int{4}) || len(groups) != 1 || !reflect.DeepEqual(groups[0].Messages, msgs[2:4]) {
		t.Fatalf("delta groups=%#v ends=%v", groups, ends)
	}
	state := CompactionStatePointer(CompactionRecord{ID: "cp", Revision: 1, Summary: "truth", ReplacementTo: 2}, true)
	state.Summary = "caller edit"
	raw := []*agentschema.Message{agentschema.UserMessage("old"), agentschema.AssistantMessage("a1", nil), agentschema.UserMessage("latest")}
	if proj, err := state.Project(raw, 1024); err != nil || len(proj) != 2 || !strings.Contains(proj[0].Content, "truth") || strings.Contains(proj[0].Content, "caller edit") {
		t.Fatalf("projection=%#v err=%v", proj, err)
	}
	if _, err := (CompactionState{ID: "forged", Revision: 1, Summary: "forged"}).Project(raw, 1024); err == nil {
		t.Fatal("caller invented projection authority")
	}
}

func TestArchivedContextAndStateRehydration(t *testing.T) {
	frag := testStateFrag("v1", "accepted state")
	raw, state, err := (*HistoryArchive)(nil).AdvanceContextState(nil, []agentschema.ContextFragment{frag}, ContextStateSnapshot{}, CompactionRecord{}, false)
	if err != nil || len(raw) != 1 || !IsContextStateMessage(raw[0]) {
		t.Fatalf("init state=%#v err=%v", raw, err)
	}
	for i := range 6 {
		raw = append(raw, agentschema.UserMessage(fmt.Sprint("instruction ", i)), agentschema.AssistantMessage(fmt.Sprint("evidence ", i), nil))
	}
	active := 3
	compact := CompactionRecord{Version: 2, ID: "first", Revision: 1, Summary: "summary", ReplacementTo: 7, RetainedUserFrom: &active}
	window, archive := ArchiveHistory(raw, nil, compact, state)
	check := func() {
		t.Helper()
		if archive.Count(window) != len(raw) || ValidateContextStateSnapshotInArchive(state, window, archive) != nil {
			t.Fatal("archive count or state validation failed")
		}
		exp, _ := EffectiveCompactionMessages(raw, compact, true, 1024)
		act, err := archive.EffectiveCompactionMessages(window, compact, true, 1024)
		if err != nil || !reflect.DeepEqual(act, exp) {
			t.Fatalf("compaction window mismatch: %v", err)
		}
		fg, fe, fb := (*HistoryArchive)(nil).CompactionGroups(raw, raw, compact, true)
		g, e, b := archive.CompactionGroups(window, window, compact, true)
		if !reflect.DeepEqual(g, fg) || !reflect.DeepEqual(e, fe) || b != fb {
			t.Fatal("compaction group coordinates changed")
		}
		for i := range raw {
			if archive.CompactionMessageIndex(window, compact, true, i) != (*HistoryArchive)(nil).CompactionMessageIndex(raw, compact, true, i) {
				t.Fatalf("raw coordinate %d changed", i)
			}
		}
	}
	check()
	compact.ReplacementTo = 11
	window, archive = ArchiveHistory(window, archive, compact, state)
	check()
	expDelta, nextState, _ := (*HistoryArchive)(nil).AdvanceContextState(raw, []agentschema.ContextFragment{frag}, state, compact, true)
	actDelta, winState, err := archive.AdvanceContextState(window, []agentschema.ContextFragment{frag}, state, compact, true)
	if err != nil || !reflect.DeepEqual(actDelta, expDelta) || !reflect.DeepEqual(winState, nextState) {
		t.Fatalf("state reinjection mismatch: %v", err)
	}
	// Delta-only updates and removal restoration.
	same, stable, _ := (*HistoryArchive)(nil).AdvanceContextState(append(raw, expDelta...), []agentschema.ContextFragment{frag}, nextState, compact, true)
	if len(same) != 0 || stable.Generation != nextState.Generation {
		t.Fatal("unchanged state emitted delta")
	}
	frag.Revision, frag.Content = "v2", "workspace v2"
	upd, snap, _ := (*HistoryArchive)(nil).AdvanceContextState(raw, []agentschema.ContextFragment{frag}, state, CompactionRecord{}, false)
	if len(upd) != 1 || !strings.Contains(upd[0].Content, "workspace v2") {
		t.Fatalf("update=%#v", upd)
	}
	raw2 := append(agentschema.CloneMessages(raw), upd...)
	rem, snap, _ := (*HistoryArchive)(nil).AdvanceContextState(raw2, nil, snap, CompactionRecord{}, false)
	if len(rem) != 1 || !strings.Contains(rem[0].Content, "Operation: remove") || !snap.Sections[frag.StateID].Removed {
		t.Fatalf("remove=%#v", rem)
	}
	raw2 = append(raw2, rem...)
	restoredRem, snap, _ := (*HistoryArchive)(nil).AdvanceContextState(raw2, nil, snap, CompactionRecord{ReplacementTo: len(raw2)}, true)
	if len(restoredRem) != 1 || !strings.Contains(restoredRem[0].Content, "Operation: remove") || !snap.Sections[frag.StateID].Removed {
		t.Fatalf("restored removal=%#v", restoredRem)
	}
}

func TestProtectedReceiptMergingAndBounds(t *testing.T) {
	m1 := protectedToolMsg("call-one", ".agent/artifacts/call-one.txt", agentschema.ToolResultSuccess)
	summary := MergeProtectedReceiptContext("narrative summary", "", []*agentschema.Message{m1}, 64<<10)
	for _, want := range []string{"narrative summary", protectedReceiptTitle, "call-one", ".agent/artifacts/call-one.txt", `\"changed\":true`} {
		if !strings.Contains(summary, want) {
			t.Fatalf("missing %q in %s", want, summary)
		}
	}
	for _, forbid := range []string{"FULL RAW TOOL BODY", "private-artifact-id", strings.Repeat("a", 64), "sha256"} {
		if strings.Contains(summary, forbid) {
			t.Fatalf("leaked %q in %s", forbid, summary)
		}
	}
	m2 := protectedToolMsg("call-two", ".agent/artifacts/two.txt", agentschema.ToolResultError)
	merged := MergeProtectedReceiptContext("second summary", summary, []*agentschema.Message{m1, m2}, 64<<10)
	if strings.Count(merged, `"call_id":"call-one"`) != 1 || strings.Count(merged, `"call_id":"call-two"`) != 1 {
		t.Fatalf("dedup failed: %s", merged)
	}
	_, block := splitProtectedReceipts(merged)
	if lines := strings.Split(block, "\n"); len(lines) < 2 || !strings.Contains(lines[0], `"call_id":"call-two"`) {
		t.Fatalf("unresolved not prioritized: %s", block)
	}
	many := make([]*agentschema.Message, protectedReceiptLimit+12)
	for i := range many {
		st := agentschema.ToolResultSuccess
		if i == 0 {
			st = agentschema.ToolResultError
		}
		many[i] = protectedToolMsg(fmt.Sprintf("call-%02d", i), fmt.Sprintf(".agent/artifacts/%02d.txt", i), st)
	}
	bounded := mergeProtectedReceipts(protectedReceiptBytes, many)
	if lines := strings.Split(bounded, "\n"); len(lines) > protectedReceiptLimit+1 || len(bounded) > protectedReceiptBytes || !strings.Contains(lines[0], `"call_id":"call-00"`) || !strings.Contains(bounded, `"omitted_receipts"`) {
		t.Fatalf("bounded selection failed: %s", bounded)
	}
	body := strings.Repeat("Preserve corrected budget 72519 and source file proof.md. ", 12)
	if res := MergeProtectedReceiptContext(body, "", []*agentschema.Message{protectedToolMsg("latest", ".agent/artifacts/r.txt", agentschema.ToolResultSuccess)}, len(body)+300); !strings.HasPrefix(res, strings.TrimSpace(body)) || strings.Contains(res, "...[truncated]") || !strings.Contains(res, "session journal") || len(res) > len(body)+300 {
		t.Fatalf("overflow damaged checkpoint: %s", res)
	}
}
