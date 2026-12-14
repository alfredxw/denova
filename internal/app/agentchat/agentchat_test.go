package agentchat

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	agents "denova/internal/agents"
	agentcompaction "denova/internal/agents/context/compaction"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	"denova/internal/analytics"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	projectdomain "denova/internal/project"

	agentschema "github.com/alfredxw/denova/agent/schema"
	git "github.com/go-git/go-git/v5"
)

type testHost struct {
	prepare func(context.Context) error
	engines *agentruntime.Engines
}

func (testHost) BeginUsageRun(config.Config, string) analytics.Run          { return analytics.Run{} }
func (h testHost) AgentEngines() *agentruntime.Engines                      { return h.engines }
func (testHost) BaseRuntime() (config.Config, *agentexecution.Runtime)      { return config.Config{}, nil }
func (testHost) ProjectVersionService(string) (*book.VersionService, error) { return nil, nil }
func (testHost) CurrentWorkspace() string                                   { return "" }
func (testHost) OnVerifiedMutations(context.Context, string, *book.VersionService, config.Config, []agenttool.Mutation, agenttool.Verification) {
}
func (testHost) PageInstructions(context.Context, string, string, string) (string, error) {
	return "Create content in the current page.", nil
}
func (h testHost) ProjectAgentHostCapabilities(ctx context.Context, _ projectdomain.Type, _ *config.Config, _ string) (agents.AgentHostCapabilities, error) {
	if h.prepare != nil {
		return agents.AgentHostCapabilities{}, h.prepare(ctx)
	}
	return agents.AgentHostCapabilities{}, nil
}

func newTestProjectStore(t *testing.T) (string, *projectdomain.Registry, projectdomain.Record, projectdomain.Layout, *session.Store) {
	t.Helper()
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	reg := projectdomain.NewRegistry(filepath.Join(root, "denova"))
	rec, err := reg.Add(ws, projectdomain.TypeGeneral, "")
	if err != nil {
		t.Fatal(err)
	}
	layout, err := reg.EnsureStore(rec)
	if err != nil {
		t.Fatal(err)
	}
	store, err := session.NewStore(layout.SessionsDir())
	if err != nil {
		t.Fatal(err)
	}
	return root, reg, rec, layout, store
}

func assertProjectSessionIDs(t *testing.T, projects []Project, wantIDs ...string) {
	t.Helper()
	if len(projects) != 1 || projects[0].Total != len(wantIDs) || len(projects[0].Sessions) != len(wantIDs) {
		t.Fatalf("projects = %#v", projects)
	}
	got := map[string]bool{}
	for _, s := range projects[0].Sessions {
		got[s.ID] = true
	}
	for _, id := range wantIDs {
		if !got[id] {
			t.Fatalf("session IDs = %#v, missing %q", got, id)
		}
	}
}

func TestServiceBranchSessionTitleDeduplicationAndProjectVisibility(t *testing.T) {
	ctx := context.Background()
	_, reg, rec, _, store := newTestProjectStore(t)
	seed := conversationconfig.Config{
		AgentKind: config.AgentKindGeneral, CustomAgentID: "story-coach",
		ProfileID: "default", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalWrite,
	}
	src, err := store.CreateWithRuntimeConfig("主角设定讨论", seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := src.AppendWithMetadata(agentschema.UserMessage("先聊主角背景"), session.MessageMetadata{MessageID: "u-1"}); err != nil {
		t.Fatal(err)
	}
	if err := src.AppendWithMetadata(agentschema.AssistantMessage("主角背景设定完成", nil), session.MessageMetadata{MessageID: "a-1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	svc := NewService(testHost{}, reg)
	t.Cleanup(func() { svc.Close(ctx) })

	first, err := svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: src.ID, MessageID: "a-1", Locale: "zh-CN"})
	if err != nil || first.Title != "主角设定讨论（分支）" || first.CustomAgentID != "story-coach" || first.MessageCount != 2 {
		t.Fatalf("first branch = %+v err=%v", first, err)
	}
	second, err := svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: first.ID, MessageID: "a-1", Locale: "zh-CN"})
	if err != nil || second.Title != "主角设定讨论（分支 2）" {
		t.Fatalf("second branch = %+v err=%v", second, err)
	}
	third, err := svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: second.ID, MessageID: "a-1", Locale: "en-US"})
	if err != nil || third.Title != "主角设定讨论 (Branch)" {
		t.Fatalf("third branch = %+v err=%v", third, err)
	}
	custom, err := svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: src.ID, MessageID: "a-1", Title: "轻喜剧试写", Locale: "zh-CN"})
	if err != nil || custom.Title != "轻喜剧试写" {
		t.Fatalf("custom branch = %+v err=%v", custom, err)
	}
	assertProjectSessionIDs(t, svc.Projects(rec.ID), src.ID, first.ID, second.ID, third.ID, custom.ID)
	if _, err := svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: src.ID, MessageID: "missing-reply", Locale: "zh-CN"}); !errors.Is(err, session.ErrBranchTargetNotFound) {
		t.Fatalf("missing target err = %v", err)
	}
}

func TestProjectsAndHistoryShareEveryProjectSession(t *testing.T) {
	root, reg, rec, _, store := newTestProjectStore(t)
	ordinary, err := store.Create("Ordinary conversation")
	if err != nil {
		t.Fatal(err)
	}
	configured, err := store.CreateWithRuntimeConfig("Configured conversation", conversationconfig.Config{
		AgentKind: config.AgentKindGeneral, ProfileID: "default", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalWrite,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetOrCreate("platform-owned-npc"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	svc := NewService(testHost{}, reg)
	t.Cleanup(func() { svc.Close(context.Background()) })
	if _, err := svc.ResolveBinding(Binding{ProjectID: rec.ID, SessionID: "platform-owned-npc"}); err == nil {
		t.Fatal("adopted reserved session")
	}
	assertProjectSessionIDs(t, svc.Projects(""), ordinary.ID, configured.ID)
	history, err := svc.History(context.Background(), HistoryQuery{Limit: 10})
	if err != nil || history.Total != 2 || len(history.Items) != 2 {
		t.Fatalf("history = %#v err=%v", history, err)
	}
	ids := map[string]bool{}
	for _, item := range history.Items {
		ids[item.Session.ID] = true
	}
	if !ids[ordinary.ID] || !ids[configured.ID] {
		t.Fatalf("history IDs = %#v", ids)
	}
	unrelatedPath := filepath.Join(root, "unrelated")
	if err := os.MkdirAll(unrelatedPath, 0o755); err != nil {
		t.Fatal(err)
	}
	unrelated, err := reg.Add(unrelatedPath, projectdomain.TypeGeneral, "Unrelated")
	if err != nil {
		t.Fatal(err)
	}
	assertProjectSessionIDs(t, svc.Projects(rec.ID), ordinary.ID, configured.ID)
	if _, opened := svc.stores[unrelated.ID]; opened {
		t.Fatal("opened unrelated session store")
	}
}

func TestAddCodeProjectWithUserDataDirectory(t *testing.T) {
	for _, retry := range []bool{false, true} {
		name := "new"
		if retry {
			name = "retry"
		}
		t.Run(name, func(t *testing.T) {
			workspace, dataRoot := t.TempDir(), t.TempDir()
			for rel, content := range map[string]string{
				"projects.json": `{"version":5,"projects":[]}`, "config.toml": "global", "automations/tasks.json": "auto",
			} {
				p := filepath.Join(workspace, ".denova", filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := git.PlainInit(workspace, false); err != nil {
				t.Fatal(err)
			}
			gitConfigPath := filepath.Join(workspace, ".git", "config")
			gitConfig := []byte("[core]\nrepositoryformatversion = 0\nbare = false\n[extensions]\nworktreeConfig = true\n")
			if err := os.WriteFile(gitConfigPath, gitConfig, 0o600); err != nil {
				t.Fatal(err)
			}
			var previous projectdomain.Record
			var registryBefore []byte
			if retry {
				reg := projectdomain.NewRegistry(dataRoot)
				var err error
				if previous, err = reg.Add(workspace, projectdomain.TypeBook, "My code"); err != nil {
					t.Fatal(err)
				}
				layout, err := reg.Layout(previous)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(layout.ArtifactsDir(), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(layout.ArtifactsDir(), "keep.txt"), []byte("existing"), 0o600); err != nil {
					t.Fatal(err)
				}
				if registryBefore, err = os.ReadFile(filepath.Join(dataRoot, "projects.json")); err != nil {
					t.Fatal(err)
				}
			}
			reg := projectdomain.NewRegistry(dataRoot)
			svc := NewService(testHost{}, reg)
			t.Cleanup(func() { svc.Close(context.Background()) })
			rec, err := svc.AddProject(workspace)
			if err != nil || rec.Type != projectdomain.TypeGeneral {
				t.Fatalf("AddProject = %+v err=%v", rec, err)
			}
			layout, err := reg.Layout(rec)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{layout.ConfigPath(), layout.AutomationsDir(), layout.VersionRepositoryDir()} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Fatalf("unexpected store path %s: %v", p, err)
				}
			}
			if got, err := os.ReadFile(gitConfigPath); err != nil || !bytes.Equal(got, gitConfig) {
				t.Fatalf("git config changed: %q err=%v", got, err)
			}
			if retry {
				if got, err := os.ReadFile(filepath.Join(layout.ArtifactsDir(), "keep.txt")); err != nil || string(got) != "existing" {
					t.Fatalf("store artifact changed: %q err=%v", got, err)
				}
				if rec.ID != previous.ID || rec.StoreDirName != previous.StoreDirName || rec.Name != previous.Name {
					t.Fatalf("retry changed identity: %+v -> %+v", previous, rec)
				}
				backups, err := filepath.Glob(filepath.Join(dataRoot, "backups", "project-classification-v1", "projects-*.json"))
				if err != nil || len(backups) != 1 {
					t.Fatalf("backups = %v err=%v", backups, err)
				}
				if got, err := os.ReadFile(backups[0]); err != nil || !bytes.Equal(got, registryBefore) {
					t.Fatalf("backup mismatch")
				}
			}
			if again, err := svc.AddProject(workspace); err != nil || again.ID != rec.ID || again.Type != rec.Type {
				t.Fatalf("repeated add = %+v err=%v", again, err)
			}
		})
	}
}

func TestActiveViewProjectsPendingInterruptionForIdleAgentChat(t *testing.T) {
	_, reg, rec, layout, store := newTestProjectStore(t)
	t.Cleanup(func() { _ = store.Close() })
	sess, err := store.GetOrCreate("session-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.MarkInterrupted("Draft a scene", "Partial scene", "user_requested"); err != nil {
		t.Fatal(err)
	}
	pending := sess.PendingInterruption()
	if pending == nil {
		t.Fatal("expected pending interruption")
	}
	svc := NewService(testHost{}, reg)
	svc.projects[rec.ID] = &projectRuntime{
		projectID: rec.ID, projectType: projectdomain.TypeGeneral, agentKind: "general",
		stateRoot: layout.StoreRoot, workspace: rec.WorkspacePath, store: store,
	}
	if view := svc.ActiveView(context.Background(), Binding{ProjectID: rec.ID, SessionID: sess.ID}); view.PendingInterruptionID != pending.ID {
		t.Fatalf("pending interruption id = %q, want %q", view.PendingInterruptionID, pending.ID)
	}
}

func TestCompactionLifecycleReleasesConversation(t *testing.T) {
	for _, exit := range []string{"error", "panic", "cancel", "shutdown", "external_locked"} {
		t.Run(exit, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			failure := errors.New("compaction preparation failed")
			engines := agentruntime.NewEngines()
			t.Cleanup(func() { _ = engines.Close() })
			host := testHost{
				engines: engines,
				prepare: func(ctx context.Context) error {
					close(started)
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-release:
						if exit == "panic" {
							panic("compaction preparation panicked")
						}
						return failure
					}
				},
			}
			root, reg, rec, layout, store := newTestProjectStore(t)
			t.Cleanup(func() { _ = store.Close() })
			conv, err := store.GetOrCreate("compacting")
			if err != nil {
				t.Fatal(err)
			}
			svc := NewService(host, reg)
			svc.projects[rec.ID] = &projectRuntime{
				projectID: rec.ID, projectType: rec.Type, agentKind: "general",
				stateRoot: layout.StoreRoot, workspace: rec.WorkspacePath, store: store,
				cfg: config.Config{NovaDir: root, OpenAIModel: "fixture-model"},
			}
			binding := Binding{ProjectID: rec.ID, SessionID: conv.ID}
			if exit == "external_locked" {
				seed := conversationconfig.Config{
					AgentKind: config.AgentKindGeneral, ProfileID: "default",
					Runtime: &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-external"}},
				}
				if _, err := conv.EnsureRuntimeConfig(seed); err != nil {
					t.Fatal(err)
				}
				resolved, err := svc.ResolveBinding(binding)
				if err != nil {
					t.Fatal(err)
				}
				state, err := agentruntime.SessionState(runtimeOptions(resolved, ""), conv)
				if err != nil {
					t.Fatal(err)
				}
				control, err := engines.ExternalControl(runtimeOptions(resolved, ""), state)
				if err != nil {
					t.Fatal(err)
				}
				basePrepare := host.prepare
				host.prepare = func(ctx context.Context) error {
					_, err := control.Maintain(ctx, "external-maintenance", func() (agentcompaction.Result, error) {
						return agentcompaction.Result{}, basePrepare(ctx)
					})
					return err
				}
				svc.host = host
			}
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			compacted := make(chan error, 1)
			go func() {
				defer func() {
					if v := recover(); v != nil {
						t.Errorf("compaction panic escaped: %v", v)
						compacted <- failure
					}
				}()
				_, err := svc.CompactContext(ctx, binding, "compact-lifecycle")
				compacted <- err
			}()
			select {
			case <-started:
			case err := <-compacted:
				t.Fatalf("compaction exited before prepare: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("compaction prepare timeout")
			}
			active := svc.activeRun(binding)
			if active == nil || active.kind != compactionRun || active.task.Finished() || svc.DisplayTask(binding, active.task.ID()) != nil {
				t.Fatal("unexpected compaction reservation state")
			}
			observed := make(chan error, 1)
			go func() {
				defer func() {
					if recover() != nil {
						observed <- errors.New("maintenance observation panicked")
					}
				}()
				view := svc.ActiveView(ctx, binding)
				if view.Task != nil || view.RuntimeProjectionOK || !svc.SessionBusy(binding) {
					observed <- errors.New("maintenance view invalid")
					return
				}
				_, err := svc.SubmitCommand(ctx, binding, agentruntime.Command{Kind: agentexecution.CommandSuspend, CommandID: "conflicting-suspend", OperationID: "old-operation"})
				observed <- err
			}()
			select {
			case err := <-observed:
				if !errors.Is(err, agentruntime.ErrOperationActive) {
					t.Fatalf("maintenance control = %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("maintenance observation timed out")
			}
			switch exit {
			case "cancel":
				cancel()
			case "shutdown":
				closed := make(chan struct{})
				go func() { svc.Close(ctx); close(closed) }()
				select {
				case <-closed:
				case <-time.After(5 * time.Second):
					t.Fatal("shutdown waited for compaction barrier")
				}
			default:
				close(release)
			}
			select {
			case err := <-compacted:
				if err == nil || (exit == "error" && !errors.Is(err, failure)) ||
					(exit == "panic" && !strings.Contains(err.Error(), "panicked")) ||
					((exit == "cancel" || exit == "shutdown") && !errors.Is(err, context.Canceled)) {
					t.Fatalf("compaction err = %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("compaction did not settle")
			}
			wantStatus := apptask.Failed
			if exit == "cancel" || exit == "shutdown" {
				wantStatus = apptask.Aborted
			}
			if svc.SessionBusy(binding) || !active.task.Finished() || active.task.Status() != wantStatus {
				t.Fatalf("post-compaction busy=%v finished=%v status=%q", svc.SessionBusy(binding), active.task.Finished(), active.task.Status())
			}
			if exit != "shutdown" {
				if _, err := svc.PatchConversationConfig(t.Context(), binding, conversationconfig.Patch{}, 1); err != nil {
					t.Fatalf("still fenced after compaction: %v", err)
				}
			}
		})
	}
}
