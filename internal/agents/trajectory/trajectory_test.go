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

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); noErr(t, err); return v }
}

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
	store := must(NewOutcomeStore(root))(t)
	if _, err := store.Append(Outcome{Signal: OutcomeNegative}); err == nil {
		t.Fatal("accepted unattributed outcome")
	}
	first := must(store.Append(Outcome{ProjectID: "project-1", RunID: "run-1", Signal: OutcomePositive}))(t)
	second := must(store.Append(Outcome{ProjectID: "project-1", SessionID: "session-1", Signal: OutcomeCorrection, Comment: "Keep format."}))(t)
	if items := must(store.List(1))(t); len(items) != 1 || items[0].ID != second.ID || items[0].ID == first.ID {
		t.Fatalf("list=%#v", items)
	}
	must(os.Stat(filepath.Join(root, "outcomes.jsonl")))(t)
}

func TestSessionResourcePaginationContinuationAndBoundaries(t *testing.T) {
	ctx := context.Background()
	const count = 420
	msgs := make([]any, count)
	for i := range count {
		msgs[i] = agentschema.UserMessage(fmt.Sprintf("message-%03d", i))
	}
	catalog, source, target, resource := newSessionFixture(t, t.TempDir(), msgs...)
	def := newTrajectoryReadTool(t, catalog, 32<<10)
	input, got := readInput{Path: resource, Limit: 31}, []string{}
	for w := 0; w <= count; w++ {
		env, content := runTrajectoryReadTool(t, def, input, 32<<10)
		if w == 0 {
			if env.Status != "partial" || !env.Limits.Truncated || env.Limits.Total != count+1 {
				t.Fatalf("initial window: %+v", env)
			}
			noErr(t, target.Append(agentschema.UserMessage("appended-during-pagination")))
		}
		for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
			var entry struct{ Type, Content string }
			noErr(t, json.Unmarshal([]byte(line), &entry))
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

	ws2 := t.TempDir()
	longText := strings.Repeat("长文本界", 1500) + filepath.Join(ws2, "chapter.md")
	cat2, src2, target2, res2 := newSessionFixture(t, ws2,
		map[string]any{"type": "message", "message": map[string]any{"role": "user", "content": "initial"}, "created_at": "2026-01-02T03:04:01Z"},
		map[string]any{"type": "display", "record_id": "d-1", "id": "d-1", "role": "thinking", "content": "private-reasoning-marker", "created_at": "2026-01-02T03:04:02Z"},
		map[string]any{"type": "display", "record_id": "d-2", "id": "d-2", "role": "assistant", "content": longText, "created_at": "2026-01-02T03:04:03Z"},
		map[string]any{"type": "clear", "created_at": "2026-01-02T03:04:05Z"},
		map[string]any{"type": "message", "message": map[string]any{"role": "user", "content": "after-clear"}, "created_at": "2026-01-02T03:04:06Z"},
	)
	var before, after bytes.Buffer
	_ = target2.ExportHistoryJSONL(ctx, &before)
	full := must(cat2.read(ctx, readInput{Path: res2, Limit: 100}))(t)
	if full.Total != 6 || strings.Contains(full.Content, "private-reasoning-marker") || strings.Contains(full.Content, src2.Workspace) ||
		!strings.Contains(full.Content, "[private-root]") || !strings.Contains(full.Content, `"type":"clear"`) {
		t.Fatalf("redaction/history failed: total=%d", full.Total)
	}
	def2, in2, byteConts := newTrajectoryReadTool(t, cat2, 1024), readInput{Path: res2, Limit: 100}, 0
	var recon strings.Builder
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
	_ = target2.ExportHistoryJSONL(ctx, &after)
	if byteConts == 0 || recon.String() != full.Content || !bytes.Equal(before.Bytes(), after.Bytes()) {
		t.Fatalf("byte continuation failed: conts=%d", byteConts)
	}

	cat3, _, t3, res3 := newSessionFixture(t, t.TempDir())
	if env, content := runTrajectoryReadTool(t, newTrajectoryReadTool(t, cat3, 1024), readInput{Path: res3, Limit: 1}, 1024); env.Status != "success" || env.Limits.Total != 1 || !strings.Contains(content, "denova.trajectory.session.v2") {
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
	row := must(cat3.read(ctx, readInput{Path: res3, Offset: 2, Limit: 1}))(t)
	for _, bad := range []readInput{
		{Path: res3, Offset: 2, ByteOffset: strings.Index(row.Content, "界") + 1},
		{Path: res3, Offset: 2, ByteOffset: len(row.Content)},
		{Path: res3, Offset: 500, ByteOffset: 1},
		{Path: res3, Offset: math.MaxInt},
	} {
		if _, err := cat3.read(ctx, bad); err == nil {
			t.Fatalf("accepted invalid continuation: %+v", bad)
		}
	}
	if end := must(cat3.read(ctx, readInput{Path: res3, Offset: 500}))(t); end.Content != "" || end.Truncated {
		t.Fatalf("past-end read failed: %+v", end)
	}
	reopen := must(session.NewStore(sessionDir(source.StateRoot)))(t)
	defer reopen.Close()
	if gotS := must(reopen.Get(target.ID))(t); gotS == nil {
		t.Fatal("reopen returned nil")
	}
}

func TestRunResourcePaginationReconstructionAndLargeLine(t *testing.T) {
	ctx, stateRoot, workspace, runID := context.Background(), t.TempDir(), filepath.Join(t.TempDir(), "workspace"), "run-projection"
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
		mkLLM(time.Second, "call-1", m1), mkLLM(2*time.Second, "call-2", m2), mkLLM(3*time.Second, "call-3", m3),
		mkRec(4*time.Second, "run_finished", map[string]any{"status": "success"}),
	})
	src := Source{ProjectID: "project-1", Name: "Test", StateRoot: stateRoot, Workspace: workspace}
	cat, resource := Catalog{Sources: func(context.Context) ([]Source, error) { return []Source{src}, nil }}, RunURI(src.ProjectID, runID)

	var lines []string
	for offset := 1; ; {
		r := must(cat.read(ctx, readInput{Path: resource, Offset: offset, Limit: 2}))(t)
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
	if joined := strings.Join(lines, "\n"); strings.Contains(strings.ToLower(joined), strings.ToLower(stateRoot)) || !strings.Contains(joined, "[private-root]") || strings.Contains(lines[3], "Inspect [private-root]") {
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

	longRecs := make([]agentrun.RunTraceRecord, 505)
	for i := range longRecs {
		longRecs[i] = agentrun.RunTraceRecord{Type: "event", RunID: "run-long", CreatedAt: ts.Add(time.Duration(i) * time.Millisecond), Data: map[string]any{"index": i}}
	}
	writeRunTrace(t, stateRoot, "run-long", longRecs)
	if r := must(cat.read(ctx, readInput{Path: RunURI(src.ProjectID, "run-long"), Offset: 502, Limit: 5}))(t); r.Total != 506 || !strings.Contains(r.Content, `"index":504`) {
		t.Fatalf("long run window failed: %+v", r)
	}
	writeRunTrace(t, stateRoot, "run-big", []agentrun.RunTraceRecord{{Type: "run_created", RunID: "run-big", CreatedAt: ts, Data: map[string]any{"payload": strings.Repeat("界", 16<<10)}}})
	bigRes := RunURI(src.ProjectID, "run-big")
	env, _ := runTrajectoryReadTool(t, newTrajectoryReadTool(t, cat, 1024), readInput{Path: bigRes, Offset: 2, Limit: 1}, 1024)
	fullBig := must(cat.read(ctx, readInput{Path: bigRes, Offset: 2, Limit: 1}))(t)
	if contBig := must(cat.read(ctx, readInput{Path: bigRes, Offset: 2, ByteOffset: env.Limits.NextByteOffset, Limit: 1}))(t); env.Limits.NextByteOffset <= 0 || contBig.Content != fullBig.Content[env.Limits.NextByteOffset:] {
		t.Fatalf("large run continuation failed: env=%+v", env.Limits)
	}
}

func newSessionFixture(t *testing.T, workspace string, initial ...any) (Catalog, Source, *session.Session, string) {
	t.Helper()
	src := Source{ProjectID: "project-1", Name: "Test", StateRoot: t.TempDir(), Workspace: workspace}
	dir := sessionDir(src.StateRoot)
	if len(initial) > 0 {
		_ = os.MkdirAll(dir, 0o700)
		writeJSONL(t, filepath.Join(dir, "session-history.jsonl"), initial)
	}
	store := must(session.NewStore(dir))(t)
	t.Cleanup(func() { _ = store.Close() })
	target := must(store.GetOrCreate("session-history"))(t)
	return Catalog{Sources: func(context.Context) ([]Source, error) { return []Source{src}, nil }}, src, target, Scheme + "projects/" + src.ProjectID + "/sessions/" + target.ID
}

func writeJSONL[T any](t *testing.T, path string, records []T) {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, r := range records {
		noErr(t, enc.Encode(r))
	}
	noErr(t, os.WriteFile(path, buf.Bytes(), 0o600))
}

func writeRunTrace(t *testing.T, stateRoot, runID string, records []agentrun.RunTraceRecord) {
	t.Helper()
	dir := filepath.Join(stateRoot, "runs")
	_ = os.MkdirAll(dir, 0o755)
	writeJSONL(t, filepath.Join(dir, runID+".jsonl"), records)
}

func newTrajectoryReadTool(t *testing.T, cat Catalog, budget int) agenttool.ToolDefinition {
	t.Helper()
	return must(agenttools.Read([]agenttools.ReadAdapter{must(NewReadAdapter(cat))(t)}, agenttools.WithMaxResultBytes(budget)))(t)
}

func runTrajectoryReadTool(t *testing.T, def agenttool.ToolDefinition, input readInput, budget int) (toolEnvelope, string) {
	t.Helper()
	args, _ := json.Marshal(input)
	res := must(def.Tool.Run(context.Background(), string(args)))(t)
	if !utf8.ValidString(res.ModelContent) || len(res.ModelContent) > budget {
		t.Fatal("tool result exceeded UTF-8 byte budget")
	}
	var env toolEnvelope
	noErr(t, json.Unmarshal(res.Details, &env))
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
