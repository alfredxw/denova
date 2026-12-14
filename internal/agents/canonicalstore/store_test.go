package canonicalstore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	agentrun "denova/internal/agents/run"
	productsession "denova/internal/agents/session"
	"denova/internal/interactive"
	"denova/internal/project"

	"github.com/alfredxw/denova/agent"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func TestStoreEmbedsRootRecordsAndKeepsChildrenInProjectState(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	registry := project.NewRegistry(dataDir)
	record, err := registry.Add(workspace, project.TypeGeneral, "Journal test")
	if err != nil {
		t.Fatal(err)
	}
	layout, err := registry.EnsureStore(record)
	if err != nil {
		t.Fatal(err)
	}
	productStore, err := productsession.NewStore(layout.SessionsDir())
	if err != nil {
		t.Fatal(err)
	}
	productSession, err := productStore.GetOrCreate("session-one")
	if err != nil {
		t.Fatal(err)
	}
	if err := productSession.Append(agentschema.UserMessage("canonical input")); err != nil {
		t.Fatal(err)
	}
	if err := productStore.Close(); err != nil {
		t.Fatal(err)
	}
	key, err := (agentrun.RuntimeBinding{
		AgentKind: agentrun.AgentKindIDE, ProjectID: record.ID, SessionID: productSession.ID,
	}).AgentSessionKey()
	if err != nil {
		t.Fatal(err)
	}
	store, err := New(dataDir, registry)
	if err != nil {
		t.Fatal(err)
	}
	log, err := store.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if canonical, ok := log.(agentsession.CanonicalMessageLog); !ok || !canonical.CanonicalMessages() {
		t.Fatal("root Agent Session did not use the product canonical message lane")
	}
	if _, err := log.Append(ctx, 0, agentsession.Record{
		Kind: "session.transcript", Version: 1, Data: json.RawMessage(`{"engine_state":{}}`),
	}); err == nil {
		t.Fatal("embedded root accepted a second transcript authority")
	}
	state := json.RawMessage(`{"capability":"agent.todo","state":{"revision":1}}`)
	if _, err := log.Append(ctx, 0, agentsession.Record{Kind: "session.capability_set", Version: 1, Data: state}); err != nil {
		t.Fatal(err)
	}
	deleted := json.RawMessage(`{"capability":"agent.todo"}`)
	if _, err := log.Append(ctx, 1, agentsession.Record{Kind: "session.capability_delete", Version: 1, Data: deleted}); err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(layout.SessionsDir(), "sessions.db")); err != nil {
		t.Fatalf("sessions.db missing: %v", err)
	}
	rebuilt, err := store.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var rebuiltRecords []agentsession.Record
	if _, err := rebuilt.Replay(ctx, func(record agentsession.Record) error {
		rebuiltRecords = append(rebuiltRecords, record)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := rebuilt.Close(); err != nil {
		t.Fatal(err)
	}
	if len(rebuiltRecords) != 2 || rebuiltRecords[0].Kind != "session.capability_set" || rebuiltRecords[1].Revision != 2 || rebuiltRecords[1].Kind != "session.capability_delete" {
		t.Fatalf("rebuilt Agent projection = %#v", rebuiltRecords)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "agent-transcripts")); !os.IsNotExist(err) {
		t.Fatalf("obsolete agent-transcripts directory exists: %v", err)
	}

	attributes, err := agent.ChildSessionAttributes(key)
	if err != nil {
		t.Fatal(err)
	}
	attributes["agent"] = "researcher"
	child := agentsession.Key{Namespace: "task.researcher", ID: "child-one", Attributes: attributes}
	childLog, err := store.Open(ctx, child)
	if err != nil {
		t.Fatal(err)
	}
	if canonical, ok := childLog.(agentsession.CanonicalMessageLog); ok && canonical.CanonicalMessages() {
		t.Fatal("self-contained child unexpectedly delegated canonical messages")
	}
	if _, err := childLog.Append(ctx, 0, agentsession.Record{
		Kind: "turn.started", Version: 1,
		Data: json.RawMessage(`{"run_id":"child-run","command_id":"child-command","at":"2026-09-02T00:00:00Z"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := childLog.Close(); err != nil {
		t.Fatal(err)
	}
	keys, err := store.List(ctx, agentsession.Selector{All: true})
	if err != nil || len(keys) != 2 {
		t.Fatalf("canonical Store keys=%#v err=%v", keys, err)
	}
}

func TestStoreScopesDiscoveryToTheSelectedSessionTree(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	registry := project.NewRegistry(dataDir)
	addProject := func(name string) (project.Record, project.Layout) {
		t.Helper()
		workspace := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(workspace, 0o755); err != nil {
			t.Fatal(err)
		}
		record, err := registry.Add(workspace, project.TypeGeneral, name)
		if err != nil {
			t.Fatal(err)
		}
		layout, err := registry.EnsureStore(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(layout.SessionsDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		return record, layout
	}
	targetProject, targetLayout := addProject("target")
	_, otherLayout := addProject("other")

	productStore, err := productsession.NewStore(targetLayout.SessionsDir())
	if err != nil {
		t.Fatal(err)
	}
	productSession, err := productStore.GetOrCreate("target-session")
	if err != nil {
		t.Fatal(err)
	}
	if err := productSession.Append(agentschema.UserMessage("target input")); err != nil {
		t.Fatal(err)
	}
	if err := productStore.Close(); err != nil {
		t.Fatal(err)
	}
	root, err := (agentrun.RuntimeBinding{
		AgentKind: agentrun.AgentKindIDE, ProjectID: targetProject.ID, SessionID: productSession.ID,
	}).AgentSessionKey()
	if err != nil {
		t.Fatal(err)
	}
	store, err := New(dataDir, registry)
	if err != nil {
		t.Fatal(err)
	}
	rootLog, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rootLog.Append(ctx, 0, agentsession.Record{
		Kind: "session.capability_set", Version: 1,
		Data: json.RawMessage(`{"capability":"agent.todo","state":{"revision":1}}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := rootLog.Close(); err != nil {
		t.Fatal(err)
	}
	childAttributes, err := agent.ChildSessionAttributes(root)
	if err != nil {
		t.Fatal(err)
	}
	childAttributes["agent"] = "researcher"
	child := agentsession.Key{Namespace: "task.researcher", ID: "child", Attributes: childAttributes}
	childLog, err := store.Open(ctx, child)
	if err != nil {
		t.Fatal(err)
	}
	if err := childLog.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = New(dataDir, registry)
	if err != nil {
		t.Fatal(err)
	}

	brokenStory := filepath.Join(targetLayout.ContentRoot, "interactive", "story", "story-broken.jsonl")
	if err := os.MkdirAll(filepath.Dir(brokenStory), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{brokenStory, filepath.Join(otherLayout.SessionsDir(), "broken.jsonl")} {
		if err := os.WriteFile(path, []byte("{not-json\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writingSelector, err := agentrun.BindingSelector(agentrun.AgentKindIDE, targetProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	if keys, err := store.List(ctx, writingSelector); err != nil || len(keys) != 1 || !reflect.DeepEqual(keys[0], root) {
		t.Fatalf("writing discovery crossed journal or Project boundaries: keys=%#v err=%v", keys, err)
	}
	if err := os.Remove(brokenStory); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetLayout.SessionsDir(), "unrelated.jsonl"), []byte("{not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gameSelector, err := agentrun.BindingSelector(agentrun.AgentKindInteractiveStory, targetProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	if keys, err := store.List(ctx, gameSelector); err != nil || len(keys) != 0 {
		t.Fatalf("game discovery crossed product journal boundaries: keys=%#v err=%v", keys, err)
	}
	selector, err := agentrun.SessionBindingSelector(agentrun.AgentKindIDE, targetProject.ID, productSession.ID)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := store.List(ctx, selector)
	if err != nil {
		t.Fatalf("targeted discovery failed on unrelated corruption: %v", err)
	}
	if len(keys) != 1 || !reflect.DeepEqual(keys[0], root) {
		t.Fatalf("targeted keys = %#v, want %#v", keys, root)
	}

	parentAttributes, err := agent.ChildSessionAttributes(root)
	if err != nil {
		t.Fatal(err)
	}
	children, err := store.List(ctx, agentsession.Selector{Attributes: parentAttributes})
	if err != nil {
		t.Fatalf("child discovery failed: %v", err)
	}
	if len(children) != 1 || !reflect.DeepEqual(children[0], child) {
		t.Fatalf("children = %#v, want %#v", children, child)
	}
}

func TestStoreEmbedsGameAgentRecordsWithoutChangingStoryProjection(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "game")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	registry := project.NewRegistry(dataDir)
	record, err := registry.Add(workspace, project.TypeGeneral, "Game journal")
	if err != nil {
		t.Fatal(err)
	}
	game := interactive.NewStore(workspace)
	story, err := game.CreateStory(interactive.CreateStoryRequest{Title: "One journal", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	key, err := (agentrun.RuntimeBinding{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: record.ID,
		StoryID: story.ID, BranchID: "main",
	}).AgentSessionKey()
	if err != nil {
		t.Fatal(err)
	}
	store, err := New(dataDir, registry)
	if err != nil {
		t.Fatal(err)
	}
	log, err := store.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append(ctx, 0, agentsession.Record{
		Kind: "session.message_checkpoint", Version: 1,
		Data: json.RawMessage(`{"hash":"messages","message_count":0}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	snapshot, err := interactive.NewStore(workspace).Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.StoryID != story.ID || snapshot.BranchID != "main" {
		t.Fatalf("Story projection changed after embedded Agent record: %#v", snapshot)
	}
}
