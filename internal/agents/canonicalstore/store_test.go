package canonicalstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"denova/internal/agents/conversationjournal"
	agentrun "denova/internal/agents/run"
	productsession "denova/internal/agents/session"
	"denova/internal/interactive"
	"denova/internal/project"

	"github.com/alfredxw/denova/agent"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newTestProject(t *testing.T, registry *project.Registry, name string) (project.Record, project.Layout) {
	t.Helper()
	ws := filepath.Join(t.TempDir(), name)
	mustOK(t, os.MkdirAll(ws, 0o755))
	rec, err := registry.Add(ws, project.TypeGeneral, name)
	mustOK(t, err)
	layout, err := registry.EnsureStore(rec)
	mustOK(t, err)
	mustOK(t, os.MkdirAll(layout.SessionsDir(), 0o755))
	return rec, layout
}

func createWritingSession(t *testing.T, sessionsDir, name, msg string) string {
	t.Helper()
	ps, err := productsession.NewStore(sessionsDir)
	mustOK(t, err)
	sess, err := ps.GetOrCreate(name)
	mustOK(t, err)
	if msg != "" {
		mustOK(t, sess.Append(agentschema.UserMessage(msg)))
	}
	mustOK(t, ps.Close())
	return sess.ID
}

func openProductTarget(t *testing.T, kind, title, sessionName string) (*Store, project.Layout, agentsession.Key, string) {
	t.Helper()
	dataDir := t.TempDir()
	registry := project.NewRegistry(dataDir)
	rec, layout := newTestProject(t, registry, title)
	binding := agentrun.RuntimeBinding{AgentKind: kind, ProjectID: rec.ID}
	var journalPath string
	if kind == agentrun.AgentKindIDE {
		binding.SessionID = createWritingSession(t, layout.SessionsDir(), sessionName, "")
		journalPath = filepath.Join(layout.SessionsDir(), binding.SessionID+".jsonl")
	} else {
		stories := interactive.NewStore(layout.ContentRoot)
		story, err := stories.CreateStory(interactive.CreateStoryRequest{Title: title, StoryTellerID: "classic"})
		mustOK(t, err)
		binding.StoryID, binding.BranchID = story.ID, "main"
		journalPath = filepath.Join(layout.ContentRoot, "interactive", "story", "story-"+story.ID+".jsonl")
		mustOK(t, stories.Close())
	}
	key, err := binding.AgentSessionKey()
	mustOK(t, err)
	store, err := New(dataDir, registry)
	mustOK(t, err)
	return store, layout, key, journalPath
}

func makeRecord(t *testing.T, kind string, value any) agentsession.Record {
	t.Helper()
	raw, err := json.Marshal(value)
	mustOK(t, err)
	return agentsession.Record{Kind: kind, Version: 1, Data: raw}
}

func makeChildKey(t *testing.T, parent agentsession.Key, id string) agentsession.Key {
	t.Helper()
	attrs, err := agent.ChildSessionAttributes(parent)
	mustOK(t, err)
	attrs["agent"] = "researcher"
	return agentsession.Key{Namespace: "task.researcher", ID: id, Attributes: attrs}
}

func TestStoreRootChildrenAndDiscoveryBoundaries(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	registry := project.NewRegistry(dataDir)
	rec, layout := newTestProject(t, registry, "target")
	_, otherLayout := newTestProject(t, registry, "other")

	sessID := createWritingSession(t, layout.SessionsDir(), "session-one", "canonical input")
	root, err := (agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindIDE, ProjectID: rec.ID, SessionID: sessID}).AgentSessionKey()
	mustOK(t, err)
	store, err := New(dataDir, registry)
	mustOK(t, err)

	log, err := store.Open(ctx, root)
	mustOK(t, err)
	if c, ok := log.(agentsession.CanonicalMessageLog); !ok || !c.CanonicalMessages() {
		t.Fatal("root Agent Session did not use canonical message lane")
	}
	if _, err := log.Append(ctx, 0, agentsession.Record{Kind: "session.transcript", Version: 1, Data: json.RawMessage(`{"engine_state":{}}`)}); err == nil {
		t.Fatal("embedded root accepted second transcript authority")
	}
	_, err = log.Append(ctx, 0,
		agentsession.Record{Kind: "session.capability_set", Version: 1, Data: json.RawMessage(`{"capability":"agent.todo","state":{"revision":1}}`)},
		agentsession.Record{Kind: "session.capability_delete", Version: 1, Data: json.RawMessage(`{"capability":"agent.todo"}`)},
	)
	mustOK(t, err)
	mustOK(t, log.Close())

	if _, err := os.Stat(filepath.Join(layout.SessionsDir(), "sessions.db")); err != nil {
		t.Fatalf("sessions.db missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "agent-transcripts")); !os.IsNotExist(err) {
		t.Fatalf("obsolete agent-transcripts exists: %v", err)
	}
	rebuilt, err := store.Open(ctx, root)
	mustOK(t, err)
	var recs []agentsession.Record
	_, err = rebuilt.Replay(ctx, func(r agentsession.Record) error { recs = append(recs, r); return nil })
	mustOK(t, err)
	mustOK(t, rebuilt.Close())
	if len(recs) != 2 || recs[0].Kind != "session.capability_set" || recs[1].Revision != 2 || recs[1].Kind != "session.capability_delete" {
		t.Fatalf("rebuilt Agent projection = %#v", recs)
	}

	child := makeChildKey(t, root, "child-one")
	childLog, err := store.Open(ctx, child)
	mustOK(t, err)
	if c, ok := childLog.(agentsession.CanonicalMessageLog); ok && c.CanonicalMessages() {
		t.Fatal("child unexpectedly delegated canonical messages")
	}
	_, err = childLog.Append(ctx, 0, agentsession.Record{Kind: "turn.started", Version: 1, Data: json.RawMessage(`{"run_id":"r","command_id":"c","at":"2026-09-02T00:00:00Z"}`)})
	mustOK(t, err)
	mustOK(t, childLog.Close())
	if keys, err := store.List(ctx, agentsession.Selector{All: true}); err != nil || len(keys) != 2 {
		t.Fatalf("keys=%#v err=%v", keys, err)
	}

	// Verify scoped discovery isolates broken files in sibling projects/domains.
	store, err = New(dataDir, registry)
	mustOK(t, err)
	brokenStory := filepath.Join(layout.ContentRoot, "interactive", "story", "story-broken.jsonl")
	mustOK(t, os.MkdirAll(filepath.Dir(brokenStory), 0o755))
	for _, p := range []string{brokenStory, filepath.Join(otherLayout.SessionsDir(), "broken.jsonl")} {
		mustOK(t, os.WriteFile(p, []byte("{not-json\n"), 0o644))
	}
	writingSel, err := agentrun.BindingSelector(agentrun.AgentKindIDE, rec.ID)
	mustOK(t, err)
	if keys, err := store.List(ctx, writingSel); err != nil || len(keys) != 1 || !reflect.DeepEqual(keys[0], root) {
		t.Fatalf("writing discovery: keys=%#v err=%v", keys, err)
	}
	mustOK(t, os.Remove(brokenStory))
	mustOK(t, os.WriteFile(filepath.Join(layout.SessionsDir(), "unrelated.jsonl"), []byte("{not-json\n"), 0o644))
	gameSel, err := agentrun.BindingSelector(agentrun.AgentKindInteractiveStory, rec.ID)
	mustOK(t, err)
	if keys, err := store.List(ctx, gameSel); err != nil || len(keys) != 0 {
		t.Fatalf("game discovery: keys=%#v err=%v", keys, err)
	}
	sessionSel, err := agentrun.SessionBindingSelector(agentrun.AgentKindIDE, rec.ID, sessID)
	mustOK(t, err)
	if keys, err := store.List(ctx, sessionSel); err != nil || len(keys) != 1 || !reflect.DeepEqual(keys[0], root) {
		t.Fatalf("targeted keys=%#v err=%v", keys, err)
	}
	parentAttrs, err := agent.ChildSessionAttributes(root)
	mustOK(t, err)
	if children, err := store.List(ctx, agentsession.Selector{Attributes: parentAttrs}); err != nil || len(children) != 1 || !reflect.DeepEqual(children[0], child) {
		t.Fatalf("children=%#v err=%v", children, err)
	}
}

func TestStoreEmbedsGameAgentRecordsWithoutChangingStoryProjection(t *testing.T) {
	ctx := t.Context()
	store, layout, key, _ := openProductTarget(t, agentrun.AgentKindInteractiveStory, "One journal", "")
	log, err := store.Open(ctx, key)
	mustOK(t, err)
	_, err = log.Append(ctx, 0, agentsession.Record{Kind: "session.message_checkpoint", Version: 1, Data: json.RawMessage(`{"hash":"messages","message_count":0}`)})
	mustOK(t, err)
	mustOK(t, log.Close())
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(key)
	mustOK(t, err)
	snapshot, err := interactive.NewStore(layout.ContentRoot).Snapshot(binding.StoryID, "main")
	mustOK(t, err)
	if snapshot.StoryID != binding.StoryID || snapshot.BranchID != "main" {
		t.Fatalf("Story projection changed: %#v", snapshot)
	}
}

func TestProductRecoveryDoesNotRetainSettledExecutionBodies(t *testing.T) {
	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindInteractiveStory} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			store, _, key, path := openProductTarget(t, kind, "History", "long")
			log, err := store.Open(ctx, key)
			mustOK(t, err)

			body := strings.Repeat("historical-body-", 512)
			const batches, runsPerBatch = 10, 10
			const completedRuns = batches * runsPerBatch
			var rev agentsession.Revision
			for b := range batches {
				var recs []agentsession.Record
				for n := range runsPerBatch {
					i := b*runsPerBatch + n
					runID, cmdID := fmt.Sprint("run-", i), fmt.Sprint("command-", i)
					recs = append(recs,
						makeRecord(t, "session.input", map[string]any{"receipt": agentevent.CommandReceipt{RunID: runID, CommandID: cmdID, Cursor: agentevent.Cursor(i + 1)}, "kind": "run", "hash": "retained-original-hash", "input": map[string]any{"text": body}}),
						makeRecord(t, "turn.started", map[string]any{"run_id": runID, "command_id": cmdID, "at": "2026-09-20T00:00:00Z"}),
						makeRecord(t, "session.input_update", map[string]any{"command_id": cmdID, "run_id": runID, "status": "consumed"}),
						makeRecord(t, "turn.tool", map[string]any{"run_id": runID, "call_id": runID + "-tool", "name": "read", "arguments": map[string]any{}, "started": true, "result": map[string]any{"status": "success", "model_content": body, "display_content": body}}),
						makeRecord(t, "turn.finished", map[string]any{"run_id": runID, "command_id": cmdID, "status": "completed", "output": body, "at": "2026-09-20T00:00:01Z"}),
					)
				}
				rev, err = log.Append(ctx, rev, recs...)
				mustOK(t, err)
			}
			queued := makeRecord(t, "session.input", map[string]any{"receipt": agentevent.CommandReceipt{CommandID: "pending", Cursor: completedRuns + 1}, "kind": "queue", "hash": "pending-hash", "input": map[string]any{"text": "Keep this unfinished input"}})
			_, err = log.Append(ctx, rev, queued)
			mustOK(t, err)
			mustOK(t, log.Close())

			isJSONL := kind == agentrun.AgentKindInteractiveStory
			var original []byte
			if isJSONL {
				original, err = os.ReadFile(path)
				mustOK(t, err)
			}
			source := agent.SourceFunc(func(context.Context, agent.PrepareRequest) (agent.Definition, error) {
				t.Error("history lookup started execution")
				return agent.Definition{}, errors.New("unexpected execution")
			})

			caches := []string{"valid"}
			if isJSONL {
				caches = []string{"valid", "missing", "corrupt"}
			}
			currentPath := conversationjournal.SidecarPath(path) + ".current"
			for _, cache := range caches {
				if isJSONL && cache == "missing" {
					mustOK(t, os.Remove(currentPath))
				} else if isJSONL && cache == "corrupt" {
					mustOK(t, os.WriteFile(currentPath, []byte(`{"invalid":true}`), 0o600))
				}
				reader, err := store.OpenReader(ctx, key)
				mustOK(t, err)
				recovery, err := reader.(agent.RecoveryLog).Recovery(ctx)
				mustOK(t, err)
				if len(recovery.Inputs) != 1 || len(recovery.Runs) != 32 || recovery.Cursor != completedRuns+1 {
					t.Fatalf("cache=%s recovery=%+v", cache, recovery)
				}
				if _, err := reader.Append(ctx, recovery.Revision, queued); err == nil {
					t.Fatal("status reader accepted mutation")
				}
				mustOK(t, reader.Close())
				if isJSONL {
					cur, err := os.ReadFile(currentPath)
					mustOK(t, err)
					if len(cur) > 100_000 || bytes.Contains(cur, []byte(body)) {
						t.Fatalf("current checkpoint retained bodies: bytes=%d", len(cur))
					}
				}
			}

			rebuilds := []bool{false}
			if isJSONL {
				rebuilds = []bool{false, true}
			}
			for _, rebuild := range rebuilds {
				if isJSONL && rebuild {
					mustOK(t, os.Remove(conversationjournal.SidecarPath(path)))
				}
				owner, err := agent.New(ctx, source, agent.WithSessionStore(store))
				mustOK(t, err)
				sess, err := owner.Session(ctx, key)
				mustOK(t, err)
				for _, id := range []string{"command-0", fmt.Sprint("command-", completedRuns-1)} {
					snap, found, err := sess.CommandSnapshot(ctx, id)
					if err != nil || !found || snap.Output != body || snap.Result == nil || snap.Result.Status != agentschema.ResultCompleted {
						t.Fatalf("old result %s: %+v %v %v", id, snap, found, err)
					}
				}
				if in, found, err := sess.RunInput(ctx, "run-0"); err != nil || !found || in.Text != body {
					t.Fatalf("old input: %v %v", found, err)
				}
				if _, found, err := sess.Queued(ctx, "pending"); err != nil || !found {
					t.Fatalf("pending input lost: %v %v", found, err)
				}
				mustOK(t, owner.Close(ctx))
				if isJSONL {
					idx, err := os.ReadFile(conversationjournal.SidecarPath(path))
					mustOK(t, err)
					if bytes.Contains(idx, []byte(body)) || len(idx) > len(original)/10 {
						t.Fatalf("index=%d journal=%d", len(idx), len(original))
					}
					if cur, err := os.ReadFile(path); err != nil || !bytes.Equal(cur, original) {
						t.Fatalf("historical lookup changed canonical journal: %v", err)
					}
				}
			}
		})
	}
}

func TestReleasedLifecycleReadOnlyOpenAndBackedUpUpgrade(t *testing.T) {
	fixture, err := os.ReadFile("testdata/v0.4.5-lifecycle.json")
	mustOK(t, err)
	var records []agentsession.Record
	mustOK(t, json.Unmarshal(fixture, &records))

	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindInteractiveStory} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			store, _, key, journalPath := openProductTarget(t, kind, "Released journal", "released-session")
			log, err := store.Open(ctx, key)
			mustOK(t, err)

			state := struct {
				ID            string          `json:"id"`
				Revision      uint64          `json:"revision"`
				Summary       string          `json:"summary"`
				ReplacementTo int             `json:"replacement_to"`
				Version       uint16          `json:"version,omitempty"`
				ContextData   *agent.HostData `json:"context_data,omitempty"`
			}{ID: "released-checkpoint", Revision: 1, Summary: "Released summary", ReplacementTo: 2}
			isJSONL := kind == agentrun.AgentKindInteractiveStory
			if isJSONL {
				state.ContextData = &agent.HostData{Type: "denova.interactive.compaction", Version: 1, Data: json.RawMessage(`{"source_turn_count":7}`)}
			}
			marshalCompaction := func() agentsession.Record {
				raw, err := json.Marshal(state)
				mustOK(t, err)
				return makeRecord(t, "session.capability_set", map[string]any{"capability": agentcompaction.CompactionCapability, "state": json.RawMessage(raw)})
			}
			_, err = log.Append(ctx, 0, append(append([]agentsession.Record(nil), records...), marshalCompaction())...)
			mustOK(t, err)
			mustOK(t, log.Close())

			var original []byte
			if isJSONL {
				original, err = os.ReadFile(journalPath)
				mustOK(t, err)
			}
			source := agent.SourceFunc(func(context.Context, agent.PrepareRequest) (agent.Definition, error) {
				t.Error("opening or queueing prepared execution")
				return agent.Definition{}, errors.New("unexpected execution")
			})
			owner, err := agent.New(ctx, source, agent.WithSessionStore(store))
			mustOK(t, err)
			defer owner.Close(context.Background())
			sess, err := owner.Session(ctx, key)
			mustOK(t, err)
			snap, err := sess.Snapshot(ctx)
			mustOK(t, err)
			if (snap.Compaction == nil) != isJSONL {
				t.Fatalf("compaction projection=%+v kind=%s", snap.Compaction, kind)
			}
			statuses := map[string]agent.ResultStatus{}
			for _, run := range snap.RecentRuns {
				statuses[run.ID] = run.Status
			}
			if snap.ActiveRunID != "" || statuses["released-completed"] != agentschema.ResultCompleted || statuses["released-incomplete"] != agentschema.ResultIncomplete {
				t.Fatalf("released state=%+v", snap)
			}
			if isJSONL {
				if cur, err := os.ReadFile(journalPath); err != nil || !bytes.Equal(cur, original) {
					t.Fatalf("read-only open changed journal: %v", err)
				}
			}
			queued, err := sess.Queue(ctx, agent.Input{Text: "New durable input", IdempotencyKey: "upgrade-once"})
			mustOK(t, err)
			_, err = sess.Queue(ctx, agent.Input{Text: "New durable input", IdempotencyKey: "upgrade-once"})
			mustOK(t, err)
			if isJSONL {
				if b, err := os.ReadFile(journalPath + ".pre-resilience-v1.bak"); err != nil || !bytes.Equal(b, original) {
					t.Fatalf("upgrade backup mismatch: %v", err)
				}
			}
			mustOK(t, owner.Close(ctx))

			upLog, err := store.Open(ctx, key)
			mustOK(t, err)
			var rev agentsession.Revision
			_, err = upLog.Replay(ctx, func(r agentsession.Record) error { rev = r.Revision; return nil })
			mustOK(t, err)
			var beforeCP []byte
			if isJSONL {
				beforeCP, err = os.ReadFile(journalPath)
				mustOK(t, err)
			}
			state.Version, state.ContextData = 2, nil
			state.Revision++
			cpRec := marshalCompaction()
			for range 2 {
				rev, err = upLog.Append(ctx, rev, cpRec)
				mustOK(t, err)
			}
			mustOK(t, upLog.Close())
			if isJSONL {
				if b, err := os.ReadFile(journalPath + ".pre-incremental-compaction-v2.bak"); err != nil || !bytes.Equal(b, beforeCP) {
					t.Fatalf("incremental checkpoint backup mismatch: %v", err)
				}
				if err := os.Remove(strings.TrimSuffix(journalPath, ".jsonl") + ".idx.json"); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			reopened, err := agent.New(ctx, source, agent.WithSessionStore(store))
			mustOK(t, err)
			defer reopened.Close(context.Background())
			sess, err = reopened.Session(ctx, key)
			mustOK(t, err)
			if rec, err := sess.Queue(ctx, agent.Input{Text: "New durable input", IdempotencyKey: "upgrade-once"}); err != nil || rec.Receipt() != queued.Receipt() {
				t.Fatalf("cold receipt=%+v err=%v", rec, err)
			}
		})
	}
}
