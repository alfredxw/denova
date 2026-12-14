package trajectory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
)

type toolEnvelope struct {
	Status string `json:"status"`
	Limits struct {
		Offset         int    `json:"offset"`
		Total          int    `json:"total"`
		NextOffset     int    `json:"next_offset"`
		NextByteOffset int    `json:"next_byte_offset"`
		Truncated      bool   `json:"truncated"`
		Unit           string `json:"unit"`
	} `json:"limits"`
}

func TestOutcomeStorePersistenceAndValidation(t *testing.T) {
	root := t.TempDir()
	store, err := NewOutcomeStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(Outcome{Signal: OutcomeNegative}); err == nil {
		t.Fatal("accepted unattributed outcome")
	}
	first, err := store.Append(Outcome{ProjectID: "project-1", RunID: "run-1", Signal: OutcomePositive})
	second, err2 := store.Append(Outcome{ProjectID: "project-1", SessionID: "session-1", Signal: OutcomeCorrection, Comment: "Keep format."})
	if err != nil || err2 != nil {
		t.Fatalf("append errors: %v / %v", err, err2)
	}
	items, err := store.List(1)
	if err != nil || len(items) != 1 || items[0].ID != second.ID || items[0].ID == first.ID {
		t.Fatalf("list=%#v err=%v", items, err)
	}
	if _, err := os.Stat(filepath.Join(root, "outcomes.jsonl")); err != nil {
		t.Fatalf("outcomes.jsonl missing: %v", err)
	}
}

func TestSessionResourcePaginationContinuationAndBoundaries(t *testing.T) {
	// 1. Beyond resident history pagination with tail append during iteration.
	const count = 420
	msgs := make([]*agentschema.Message, count)
	for i := range count {
		msgs[i] = agentschema.UserMessage(fmt.Sprintf("message-%03d", i))
	}
	catalog, source, target, resource := newSessionFixture(t, msgs...)
	def := newTrajectoryReadTool(t, catalog, 32<<10)
	input := readInput{Path: resource, Limit: 31}
	var got []string
	for w := 0; w <= count; w++ {
		env, content := runTrajectoryReadTool(t, def, input, 32<<10)
		if w == 0 {
			if env.Status != "partial" || !env.Limits.Truncated || env.Limits.Total != count+1 {
				t.Fatalf("initial window: %+v", env)
			}
			if err := target.Append(agentschema.UserMessage("appended-during-pagination")); err != nil {
				t.Fatal(err)
			}
		}
		for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
			var entry struct{ Type, Content string }
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("invalid jsonl %q: %v", line, err)
			}
			if entry.Type == "message" {
				got = append(got, entry.Content)
			}
		}
		if !env.Limits.Truncated {
			if env.Status != "success" || env.Limits.Total != count+2 {
				t.Fatalf("final window: %+v", env)
			}
			break
		}
		input.Offset, input.Limit = env.Limits.NextOffset, 19
	}
	want := make([]string, count+1)
	for i := range count {
		want[i] = fmt.Sprintf("message-%03d", i)
	}
	want[count] = "appended-during-pagination"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pagination mismatch: len got=%d want=%d", len(got), len(want))
	}

	// 2. Large UTF-8 continuation, reasoning exclusion, redaction, and immutability.
	src2 := Source{ProjectID: "project-1", Name: "Test", StateRoot: t.TempDir(), Workspace: t.TempDir()}
	dir2 := sessionDir(src2.StateRoot)
	_ = os.MkdirAll(dir2, 0o700)
	longText := strings.Repeat("长文本界", 1500) + filepath.Join(src2.Workspace, "chapter.md")
	writeJSONL(t, filepath.Join(dir2, "session-history.jsonl"), []any{
		map[string]any{"type": "message", "message": map[string]any{"role": "user", "content": "initial"}, "created_at": "2026-01-02T03:04:01Z"},
		map[string]any{"type": "display", "record_id": "d-1", "id": "d-1", "role": "thinking", "content": "private-reasoning-marker", "created_at": "2026-01-02T03:04:02Z"},
		map[string]any{"type": "display", "record_id": "d-2", "id": "d-2", "role": "assistant", "content": longText, "created_at": "2026-01-02T03:04:03Z"},
		map[string]any{"type": "clear", "created_at": "2026-01-02T03:04:05Z"},
		map[string]any{"type": "message", "message": map[string]any{"role": "user", "content": "after-clear"}, "created_at": "2026-01-02T03:04:06Z"},
	})
	store2, err := session.NewStore(dir2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	target2, err := store2.Get("session-history")
	if err != nil {
		t.Fatal(err)
	}
	cat2 := Catalog{Sources: func(context.Context) ([]Source, error) { return []Source{src2}, nil }}
	res2 := Scheme + "projects/" + src2.ProjectID + "/sessions/" + target2.ID
	var before, after bytes.Buffer
	_ = target2.ExportHistoryJSONL(context.Background(), &before)
	full, err := cat2.read(context.Background(), readInput{Path: res2, Limit: 100})
	if err != nil || full.Total != 6 || strings.Contains(full.Content, "private-reasoning-marker") || strings.Contains(full.Content, src2.Workspace) ||
		!strings.Contains(full.Content, "[private-root]") || !strings.Contains(full.Content, `"type":"clear"`) {
		t.Fatalf("redaction/history failed: err=%v total=%d", err, full.Total)
	}
	def2 := newTrajectoryReadTool(t, cat2, 1024)
	in2 := readInput{Path: res2, Limit: 100}
	var recon strings.Builder
	byteConts := 0
	for range 200 {
		env, chunk := runTrajectoryReadTool(t, def2, in2, 1024)
		recon.WriteString(chunk)
		if !env.Limits.Truncated {
			break
		}
		if env.Limits.NextByteOffset > 0 {
			byteConts++
		}
		in2.Offset, in2.ByteOffset = env.Limits.NextOffset, env.Limits.NextByteOffset
	}
	_ = target2.ExportHistoryJSONL(context.Background(), &after)
	if byteConts == 0 || recon.String() != full.Content || !bytes.Equal(before.Bytes(), after.Bytes()) {
		t.Fatalf("byte continuation failed: conts=%d", byteConts)
	}

	// 3. Exact slots within single turn + empty/invalid continuation boundaries.
	cat3, _, t3, res3 := newSessionFixture(t)
	env, content := runTrajectoryReadTool(t, newTrajectoryReadTool(t, cat3, 1024), readInput{Path: res3, Limit: 1}, 1024)
	if env.Status != "success" || env.Limits.Total != 1 || !strings.Contains(content, "denova.trajectory.session.v2") {
		t.Fatalf("empty session manifest failed: %+v %q", env, content)
	}
	_ = t3.Append(agentschema.UserMessage("界"))
	for i := range 40 {
		role := "assistant"
		if i%3 == 0 {
			role = "thinking"
		}
		_ = t3.AppendDisplayEvent(session.DisplayEvent{Role: role, Content: fmt.Sprintf("seg-%02d", i)})
	}
	row, err := cat3.read(context.Background(), readInput{Path: res3, Offset: 2, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	midRune := strings.Index(row.Content, "界") + 1
	for _, bad := range []readInput{
		{Path: res3, Offset: 2, ByteOffset: midRune},
		{Path: res3, Offset: 2, ByteOffset: len(row.Content)},
		{Path: res3, Offset: 500, ByteOffset: 1},
		{Path: res3, Offset: math.MaxInt},
	} {
		if _, err := cat3.read(context.Background(), bad); err == nil {
			t.Fatalf("accepted invalid continuation: %+v", bad)
		}
	}
	if end, err := cat3.read(context.Background(), readInput{Path: res3, Offset: 500}); err != nil || end.Content != "" || end.Truncated {
		t.Fatalf("past-end read failed: %+v err=%v", end, err)
	}
	// Verify disk persistence intact for source 1.
	reopen, err := session.NewStore(sessionDir(source.StateRoot))
	if err != nil {
		t.Fatal(err)
	}
	defer reopen.Close()
	if gotS, err := reopen.Get(target.ID); err != nil || gotS == nil {
		t.Fatalf("reopen failed: %v", err)
	}
}

func TestRunResourcePaginationReconstructionAndLargeLine(t *testing.T) {
	stateRoot, workspace := t.TempDir(), filepath.Join(t.TempDir(), "workspace")
	runID := "run-projection"
	ts := time.Date(2026, time.August, 26, 2, 1, 13, 0, time.UTC)
	tools := []any{map[string]any{"name": "read", "parameters": map[string]any{"type": "object"}}}
	m1 := []any{map[string]any{"role": "system", "content": "Inspect " + filepath.ToSlash(stateRoot) + "/runs safely."}, map[string]any{"role": "user", "content": "Diagnose."}}
	m2 := append(append([]any{}, m1...), map[string]any{"role": "assistant", "content": "Inspecting."}, map[string]any{"role": "tool", "content": "evidence"}, map[string]any{"role": "user", "content": "Also check retries."})
	m3 := []any{map[string]any{"role": "system", "content": "Compact."}, map[string]any{"role": "user", "content": "Continue."}}
	mkRec := func(dt time.Duration, typ string, data map[string]any) agentrun.RunTraceRecord {
		return agentrun.RunTraceRecord{Type: typ, RunID: runID, CreatedAt: ts.Add(dt), Data: data}
	}
	mkLLM := func(dt time.Duration, id string, msgs []any) agentrun.RunTraceRecord {
		return mkRec(dt, "llm_input", map[string]any{"call_id": id, "content": map[string]any{"source": "agent", "messages": msgs, "tools": tools}})
	}
	writeRunTrace(t, stateRoot, runID, []agentrun.RunTraceRecord{
		mkRec(0, "run_created", map[string]any{"task_id": "t1"}),
		mkLLM(time.Second, "call-1", m1),
		mkLLM(2*time.Second, "call-2", m2),
		mkLLM(3*time.Second, "call-3", m3),
		mkRec(4*time.Second, "run_finished", map[string]any{"status": "success"}),
	})
	src := Source{ProjectID: "project-1", Name: "Test", StateRoot: stateRoot, Workspace: workspace}
	cat := Catalog{Sources: func(context.Context) ([]Source, error) { return []Source{src}, nil }}
	resource := RunURI(src.ProjectID, runID)

	var lines []string
	for offset := 1; ; {
		r, err := cat.read(context.Background(), readInput{Path: resource, Offset: offset, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(strings.TrimSuffix(r.Content, "\n"), "\n") {
			if l != "" {
				lines = append(lines, l)
			}
		}
		if !r.Truncated {
			break
		}
		offset = r.NextOffset
	}
	if len(lines) != 6 {
		t.Fatalf("lines=%d want=6", len(lines))
	}
	joined := strings.Join(lines, "\n")
	if strings.Contains(strings.ToLower(joined), strings.ToLower(stateRoot)) || !strings.Contains(joined, "[private-root]") || strings.Contains(lines[3], "Inspect [private-root]") {
		t.Fatal("redaction or append dedup failed")
	}
	var modes []string
	var curMsgs, curTools []any
	for _, line := range lines[1:] {
		var rec agentrun.RunTraceRecord
		_ = json.Unmarshal([]byte(line), &rec)
		if rec.Type != "llm_input" {
			continue
		}
		p := rec.Data["content"].(map[string]any)
		mode := p["mode"].(string)
		modes = append(modes, mode)
		if mode == "append" {
			curMsgs = append(curMsgs, p["added_messages"].([]any)...)
		} else {
			curMsgs, curTools = p["messages"].([]any), p["tools"].([]any)
		}
		recon := map[string]any{"messages": curMsgs, "tools": curTools}
		for k, v := range p["metadata"].(map[string]any) {
			recon[k] = v
		}
		if h, _ := hashJSON(recon); h != p["input_sha256"] {
			t.Fatalf("hash mismatch: got=%s want=%v", h, p["input_sha256"])
		}
	}
	if strings.Join(modes, ",") != "snapshot,append,reset" || !strings.Contains(lines[4], "system_changed") {
		t.Fatalf("modes=%v reset=%s", modes, lines[4])
	}

	// Beyond UI record cap & large-line byte continuation.
	longRecs := make([]agentrun.RunTraceRecord, 505)
	for i := range longRecs {
		longRecs[i] = agentrun.RunTraceRecord{Type: "event", RunID: "run-long", CreatedAt: ts.Add(time.Duration(i) * time.Millisecond), Data: map[string]any{"index": i}}
	}
	writeRunTrace(t, stateRoot, "run-long", longRecs)
	if r, err := cat.read(context.Background(), readInput{Path: RunURI(src.ProjectID, "run-long"), Offset: 502, Limit: 5}); err != nil || r.Total != 506 || !strings.Contains(r.Content, `"index":504`) {
		t.Fatalf("long run window failed: %+v err=%v", r, err)
	}

	writeRunTrace(t, stateRoot, "run-big", []agentrun.RunTraceRecord{{Type: "run_created", RunID: "run-big", CreatedAt: ts, Data: map[string]any{"payload": strings.Repeat("界", 16<<10)}}})
	bigRes := RunURI(src.ProjectID, "run-big")
	env, _ := runTrajectoryReadTool(t, newTrajectoryReadTool(t, cat, 1024), readInput{Path: bigRes, Offset: 2, Limit: 1}, 1024)
	fullBig, _ := cat.read(context.Background(), readInput{Path: bigRes, Offset: 2, Limit: 1})
	contBig, err := cat.read(context.Background(), readInput{Path: bigRes, Offset: 2, ByteOffset: env.Limits.NextByteOffset, Limit: 1})
	if err != nil || env.Limits.NextByteOffset <= 0 || contBig.Content != fullBig.Content[env.Limits.NextByteOffset:] {
		t.Fatalf("large run continuation failed: env=%+v err=%v", env.Limits, err)
	}
}

func newSessionFixture(t *testing.T, initial ...*agentschema.Message) (Catalog, Source, *session.Session, string) {
	t.Helper()
	src := Source{ProjectID: "project-1", Name: "Test", StateRoot: t.TempDir(), Workspace: t.TempDir()}
	dir := sessionDir(src.StateRoot)
	if len(initial) > 0 {
		_ = os.MkdirAll(dir, 0o700)
		items := make([]any, len(initial))
		for i, m := range initial {
			items[i] = m
		}
		writeJSONL(t, filepath.Join(dir, "session-history.jsonl"), items)
	}
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	target, err := store.GetOrCreate("session-history")
	if err != nil {
		t.Fatal(err)
	}
	return Catalog{Sources: func(context.Context) ([]Source, error) { return []Source{src}, nil }}, src, target, Scheme + "projects/" + src.ProjectID + "/sessions/" + target.ID
}

func writeJSONL(t *testing.T, path string, records []any) {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, r := range records {
		if err := enc.Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRunTrace(t *testing.T, stateRoot, runID string, records []agentrun.RunTraceRecord) {
	t.Helper()
	dir := filepath.Join(stateRoot, "runs")
	_ = os.MkdirAll(dir, 0o755)
	items := make([]any, len(records))
	for i, r := range records {
		items[i] = r
	}
	writeJSONL(t, filepath.Join(dir, runID+".jsonl"), items)
}

func newTrajectoryReadTool(t *testing.T, cat Catalog, budget int) agenttool.ToolDefinition {
	t.Helper()
	adapter, err := NewReadAdapter(cat)
	if err != nil {
		t.Fatal(err)
	}
	def, err := agenttools.Read([]agenttools.ReadAdapter{adapter}, agenttools.WithMaxResultBytes(budget))
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func runTrajectoryReadTool(t *testing.T, def agenttool.ToolDefinition, input readInput, budget int) (toolEnvelope, string) {
	t.Helper()
	args, _ := json.Marshal(input)
	res, err := def.Tool.Run(context.Background(), string(args))
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(res.ModelContent) || len(res.ModelContent) > budget {
		t.Fatal("tool result exceeded UTF-8 byte budget")
	}
	var env toolEnvelope
	if err := json.Unmarshal(res.Details, &env); err != nil {
		t.Fatal(err)
	}
	_, numbered, _ := strings.Cut(res.ModelContent, "\n")
	var sb strings.Builder
	for _, line := range strings.SplitAfter(numbered, "\n") {
		if line == "" {
			continue
		}
		_, body, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("expected numbered line: %q", line)
		}
		sb.WriteString(body)
	}
	return env, sb.String()
}
