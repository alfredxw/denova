package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"denova/config"
	"denova/internal/agents"
	agentattachment "denova/internal/agents/attachment"
	"denova/internal/agents/canonicalstore"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/agents/sessionjournal"
	agentchatapp "denova/internal/app/agentchat"
	"denova/internal/project"

	"github.com/alfredxw/denova/agent"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func setupAgentChatProjectStore(t *testing.T) (*App, *agentchatapp.Service, project.Record, project.Layout, *session.Store) {
	t.Helper()
	application := newTestApp(t)
	service := application.AgentChat()
	proj := must(service.AddProject(t.TempDir()))(t)
	layout := must(application.projectRegistry.Layout(proj))(t)
	store := must(session.NewStore(layout.SessionsDir()))(t)
	t.Cleanup(func() { _ = store.Close() })
	return application, service, proj, layout, store
}

func exportHistoryBytes(t *testing.T, sess *session.Session) []byte {
	t.Helper()
	var buf bytes.Buffer
	mustOK(t, sess.ExportHistoryJSONL(t.Context(), &buf))
	return buf.Bytes()
}

func TestAgentChatConcurrentDeletesPreserveTheRemainingConversation(t *testing.T) {
	_, service, proj, _, store := setupAgentChatProjectStore(t)
	before := make(map[string][]byte)
	for _, title := range []string{"First", "Second"} {
		conv := must(service.CreateSession(proj.ID, title, nil))(t)
		_ = must(service.MutateConversationGoal(t.Context(), agentchatapp.Binding{ProjectID: proj.ID, SessionID: conv.ID}, "set", "Preserve "+title, 0))(t)
		before[conv.ID] = exportHistoryBytes(t, must(store.Get(conv.ID))(t))
	}
	type deletion struct {
		id  string
		err error
	}
	start, results := make(chan struct{}), make(chan deletion, len(before))
	for id := range before {
		go func(id string) {
			res := deletion{id: id}
			defer func() {
				if value := recover(); value != nil {
					res.err = fmt.Errorf("concurrent conversation deletion panicked: %v", value)
				}
				results <- res
			}()
			<-start
			res.err = service.DeleteSession(proj.ID, id)
		}(id)
	}
	close(start)
	deleted := 0
	for range before {
		res := <-results
		if res.err == nil {
			deleted++
			continue
		}
		if !errors.Is(res.err, session.ErrOnlySession) {
			t.Fatal(res.err)
		}
		if !bytes.Equal(before[res.id], exportHistoryBytes(t, must(store.Get(res.id))(t))) {
			t.Fatal("concurrent deletion changed the remaining conversation")
		}
	}
	if deleted != 1 {
		t.Fatalf("deleted %d conversations, want exactly one", deleted)
	}
}

func TestAgentChatDeleteSessionPreservesRejectedJournalAndCleansAcceptedTree(t *testing.T) {
	for _, test := range []struct {
		name   string
		warm   bool
		accept bool
	}{
		{name: "reject cold"},
		{name: "reject warm", warm: true},
		{name: "delete cold", accept: true},
		{name: "delete warm", warm: true, accept: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			application, service, proj, layout, store := setupAgentChatProjectStore(t)
			target := must(service.CreateSession(proj.ID, "Delete target", nil))(t)
			binding := agentchatapp.Binding{ProjectID: proj.ID, SessionID: target.ID}
			key := must((agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindGeneral, Mode: "agent_chat", ProjectID: proj.ID, SessionID: target.ID}).AgentSessionKey())(t)
			conversation := must(store.Get(target.ID))(t)
			mustOK(t, conversation.Append(agents.UserMessage("Keep this conversation intact if deletion is refused.")))
			goal := json.RawMessage(`{"id":"goal-one","objective":"Finish the draft","status":"active","revision":1}`)
			mustOK(t, conversation.UpdateCapabilities(ctx, key, "", func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
				return map[string]json.RawMessage{"agent.goal": goal}, nil
			}))
			if test.warm {
				if state, present, err := service.ConversationGoal(ctx, binding); err != nil || !present || state.Objective != "Finish the draft" {
					t.Fatalf("warm Goal = %#v, present=%v, err=%v", state, present, err)
				}
			}
			canonical := must(canonicalstore.New(application.cfg.NovaDir, application.projectRegistry))(t)
			parent := key
			for _, id := range []string{"child", "grandchild"} {
				attrs := must(agent.ChildSessionAttributes(parent))(t)
				attrs["agent"] = "researcher"
				child := agentsession.Key{Namespace: "task.researcher", ID: id, Attributes: attrs}
				log := must(canonical.Open(ctx, child))(t)
				_ = must(log.Append(ctx, 0, agentsession.Record{Kind: "session.capability_set", Version: 1, Data: json.RawMessage(`{"capability":"agent.todo","state":{"revision":1}}`)}))(t)
				mustOK(t, log.Close())
				parent = child
			}
			copies := must(agentattachment.Materialize(filepath.Dir(layout.SessionsDir()), agentattachment.SessionScope(target.ID), "attachment-command", []agentattachment.Upload{
				{Name: "draft.txt", DataURL: "data:text/plain;base64,ZHJhZnQ="},
			}))(t)
			artifactPath := filepath.Join(layout.SessionsDir(), target.ID+".jsonl.artifacts")
			mustWriteFile(t, filepath.Join(artifactPath, "tool-output.txt"), []byte("tool output"))
			beforeBytes := exportHistoryBytes(t, conversation)
			if childList, err := session.ListStoreAgentKeys(ctx, layout.SessionsDir(), "", true); err != nil || len(childList) != 2 {
				t.Fatalf("child agent keys = %v, err=%v", childList, err)
			}
			var keep agentchatapp.Session
			if test.accept {
				keep = must(service.CreateSession(proj.ID, "Keep", nil))(t)
			}
			err := service.DeleteSession(proj.ID, target.ID)
			if test.accept {
				mustOK(t, err)
				if store.Exists(target.ID) {
					t.Fatal("deleted conversation still exists in store")
				}
				if rem, err := session.ListStoreAgentKeys(ctx, layout.SessionsDir(), "", true); err != nil || len(rem) != 0 {
					t.Fatalf("deleted conversation left child streams: %v err=%v", rem, err)
				}
				for _, path := range []string{artifactPath, copies[0].RuntimePath} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("deleted conversation left %s: %v", path, err)
					}
				}
				if !store.Exists(keep.ID) {
					t.Fatal("deleting one conversation removed its sibling")
				}
				return
			}
			if !errors.Is(err, session.ErrOnlySession) {
				t.Fatalf("deletion rejection = %v, want ErrOnlySession", err)
			}
			if !bytes.Equal(beforeBytes, exportHistoryBytes(t, conversation)) {
				t.Fatal("rejected deletion changed the canonical session")
			}
			if afterChildren, err := session.ListStoreAgentKeys(ctx, layout.SessionsDir(), "", true); err != nil || len(afterChildren) != 2 {
				t.Fatalf("rejected deletion changed child streams: %v err=%v", afterChildren, err)
			}
			mustOK(t, store.Close())
			reopenedStore := must(session.NewStore(layout.SessionsDir()))(t)
			defer reopenedStore.Close()
			reopened := must(reopenedStore.Get(target.ID))(t)
			if recovered, present, err := reopened.LoadCapability(ctx, key, "agent.goal"); err != nil || !present || !bytes.Equal(goal, recovered) || len(reopened.History()) != 1 {
				t.Fatalf("cold recovery after rejected deletion = %s, present=%v, err=%v", recovered, present, err)
			}
			for _, path := range []string{artifactPath, copies[0].RuntimePath} {
				_ = must(os.Stat(path))(t)
			}
		})
	}
}

func TestAgentChatSessionsIsolateHistoryPerSession(t *testing.T) {
	_, service, proj, _, store := setupAgentChatProjectStore(t)
	first := must(service.CreateSession(proj.ID, "会话 A", nil))(t)
	second := must(service.CreateSession(proj.ID, "会话 B", nil))(t)
	if second.ID == first.ID {
		t.Fatal("new session ID must not reuse the first session ID")
	}
	mustOK(t, must(store.Get(first.ID))(t).Append(agents.UserMessage("会话 A 消息")))
	mustOK(t, must(store.Get(second.ID))(t).Append(agents.UserMessage("会话 B 消息")))

	if pageB := must(service.MessagesPage(t.Context(), agentchatapp.Binding{ProjectID: proj.ID, SessionID: second.ID}, -1, 100))(t); len(pageB.Entries) != 1 || pageB.Entries[0].Content != "会话 B 消息" {
		t.Fatalf("session B history mismatch: %#v", pageB.Entries)
	}
	if pageA := must(service.MessagesPage(t.Context(), agentchatapp.Binding{ProjectID: proj.ID, SessionID: first.ID}, -1, 100))(t); len(pageA.Entries) != 1 || pageA.Entries[0].Content != "会话 A 消息" {
		t.Fatalf("session A history mismatch: %#v", pageA.Entries)
	}
}

func TestAgentChatUserSessionsPreserveAndHideLegacyConfigManagerSessions(t *testing.T) {
	_, service, proj, _, store := setupAgentChatProjectStore(t)
	first := must(service.CreateSession(proj.ID, "创作会话", nil))(t)
	legacyFixed := must(store.GetOrCreate("config-manager-agent"))(t)
	mustOK(t, legacyFixed.Append(agents.UserMessage("配置输入")))
	mustOK(t, legacyFixed.Append(agents.AssistantMessage("配置输出", nil)))
	scopedID := "config-manager-agent-automation-resource-daily-review-0123456789ab"
	mustOK(t, must(store.GetOrCreate(scopedID))(t).Append(agents.UserMessage("自动化配置会话")))

	if projects := service.Projects(proj.ID); len(projects) != 1 || len(projects[0].Sessions) != 1 || projects[0].Sessions[0].ID != first.ID {
		t.Fatalf("user session list must hide fixed agent sessions: %#v", projects)
	}
	readPage := func(sid string) error {
		_, err := service.MessagesPage(t.Context(), agentchatapp.Binding{ProjectID: proj.ID, SessionID: sid}, -1, 100)
		return err
	}
	for name, err := range map[string]error{
		"read fixed": readPage("config-manager-agent"), "rename fixed": service.RenameSession(proj.ID, "config-manager-agent", "误改名"),
		"delete fixed": service.DeleteSession(proj.ID, "config-manager-agent"), "read scoped": readPage(scopedID),
	} {
		if err == nil {
			t.Fatalf("user session API must reject %s", name)
		}
	}
	if history := legacyFixed.History(); len(history) != 2 || history[0].Content != "配置输入" || history[1].Content != "配置输出" {
		t.Fatalf("legacy config-manager session data must be preserved on disk: %#v", history)
	}
}

func TestActiveUserSessionOrCreateIgnoresFixedAgentActiveSession(t *testing.T) {
	store := must(session.NewStore(t.TempDir()))(t)
	t.Cleanup(func() { _ = store.Close() })
	first := must(store.GetOrCreate("default"))(t)
	mustOK(t, must(store.GetOrCreate("config-manager-agent"))(t).Append(agents.UserMessage("配置输入")))
	mustOK(t, store.SetActiveID("config-manager-agent"))
	if active := must(activeUserSessionOrCreate(store, &config.Config{}))(t); active.ID != first.ID {
		t.Fatalf("fixed agent session became active: got=%s want=%s", active.ID, first.ID)
	}
	if activeID := must(store.ActiveID())(t); activeID != first.ID {
		t.Fatalf("active_id not reset to user session: got=%s want=%s", activeID, first.ID)
	}
}
