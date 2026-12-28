package agentchat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	agentrun "denova/internal/agents/run"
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

func must[T any](v T, err error) func(testing.TB) T {
	return func(tb testing.TB) T {
		tb.Helper()
		if err != nil {
			tb.Fatal(err)
		}
		return v
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func awaitErr(t testing.TB, ch <-chan error, label string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal(label)
		return nil
	}
}

type testHost struct {
	prepare func(context.Context) error
	engines *agentruntime.Engines
}

func (testHost) BeginUsageRun(config.Config, string) analytics.Run          { return analytics.Run{} }
func (h testHost) AgentEngines() *agentruntime.Engines                      { return h.engines }
func (testHost) BaseRuntime() (config.Config, *agentexecution.Runtime)      { return config.Config{}, nil }
func (testHost) ProjectVersionService(string) (*book.VersionService, error) { return nil, nil }
func (testHost) CurrentWorkspace() string                                   { return "" }
func (testHost) OnVerifiedMutations(context.Context, string, config.Config, []agenttool.Mutation, agenttool.Verification) {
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
	mustOK(t, os.MkdirAll(ws, 0o755))
	reg := projectdomain.NewRegistry(filepath.Join(root, "denova"))
	rec := must(reg.Add(ws, projectdomain.TypeGeneral, ""))(t)
	layout := must(reg.EnsureStore(rec))(t)
	return root, reg, rec, layout, must(session.NewStore(layout.SessionsDir()))(t)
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
	src := must(store.CreateWithRuntimeConfig("主角设定讨论", conversationconfig.Config{
		AgentKind: config.AgentKindGeneral, CustomAgentID: "story-coach",
		ProfileID: "default", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalWrite,
	}))(t)
	mustOK(t, src.AppendWithMetadata(agentschema.UserMessage("先聊主角背景"), session.MessageMetadata{MessageID: "u-1"}))
	mustOK(t, src.AppendWithMetadata(agentschema.AssistantMessage("主角背景设定完成", nil), session.MessageMetadata{MessageID: "a-1"}))
	mustOK(t, store.Close())

	svc := NewService(testHost{}, reg)
	t.Cleanup(func() { svc.Close(ctx) })

	first := must(svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: src.ID, MessageID: "a-1", Locale: "zh-CN"}))(t)
	if first.Title != "主角设定讨论（分支）" || first.CustomAgentID != "story-coach" || first.MessageCount != 2 {
		t.Fatalf("first branch = %+v", first)
	}
	second := must(svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: first.ID, MessageID: "a-1", Locale: "zh-CN"}))(t)
	if second.Title != "主角设定讨论（分支 2）" {
		t.Fatalf("second branch = %+v", second)
	}
	third := must(svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: second.ID, MessageID: "a-1", Locale: "en-US"}))(t)
	if third.Title != "主角设定讨论 (Branch)" {
		t.Fatalf("third branch = %+v", third)
	}
	custom := must(svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: src.ID, MessageID: "a-1", Title: "轻喜剧试写", Locale: "zh-CN"}))(t)
	if custom.Title != "轻喜剧试写" {
		t.Fatalf("custom branch = %+v", custom)
	}
	assertProjectSessionIDs(t, svc.Projects(rec.ID), src.ID, first.ID, second.ID, third.ID, custom.ID)
	if _, err := svc.BranchSession(ctx, BranchSessionRequest{ProjectID: rec.ID, SessionID: src.ID, MessageID: "missing-reply", Locale: "zh-CN"}); !errors.Is(err, session.ErrBranchTargetNotFound) {
		t.Fatalf("missing target err = %v", err)
	}
}

func TestProjectsAndHistoryShareEveryProjectSession(t *testing.T) {
	root, reg, rec, _, store := newTestProjectStore(t)
	ordinary := must(store.Create("Ordinary conversation"))(t)
	configured := must(store.CreateWithRuntimeConfig("Configured conversation", conversationconfig.Config{
		AgentKind: config.AgentKindGeneral, ProfileID: "default", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalWrite,
	}))(t)
	_ = must(store.GetOrCreate("platform-owned-npc"))(t)
	mustOK(t, store.Close())

	svc := NewService(testHost{}, reg)
	t.Cleanup(func() { svc.Close(context.Background()) })
	if _, err := svc.ResolveBinding(Binding{ProjectID: rec.ID, SessionID: "platform-owned-npc"}); err == nil {
		t.Fatal("adopted reserved session")
	}
	assertProjectSessionIDs(t, svc.Projects(""), ordinary.ID, configured.ID)
	history := must(svc.History(context.Background(), HistoryQuery{Limit: 10}))(t)
	if history.Total != 2 || len(history.Items) != 2 {
		t.Fatalf("history = %#v", history)
	}
	ids := map[string]bool{}
	for _, item := range history.Items {
		ids[item.Session.ID] = true
	}
	if !ids[ordinary.ID] || !ids[configured.ID] {
		t.Fatalf("history IDs = %#v", ids)
	}
	unrelatedPath := filepath.Join(root, "unrelated")
	mustOK(t, os.MkdirAll(unrelatedPath, 0o755))
	unrelated := must(reg.Add(unrelatedPath, projectdomain.TypeGeneral, "Unrelated"))(t)
	assertProjectSessionIDs(t, svc.Projects(rec.ID), ordinary.ID, configured.ID)
	if _, opened := svc.stores[unrelated.ID]; opened {
		t.Fatal("opened unrelated session store")
	}
}

func TestAddCodeProjectWithUserDataDirectory(t *testing.T) {
	for _, retry := range []bool{false, true} {
		name := map[bool]string{false: "new", true: "retry"}[retry]
		t.Run(name, func(t *testing.T) {
			workspace, dataRoot := t.TempDir(), t.TempDir()
			for rel, content := range map[string]string{
				"projects.json": `{"version":5,"projects":[]}`, "config.toml": "global", "automations/tasks.json": "auto",
			} {
				p := filepath.Join(workspace, ".denova", filepath.FromSlash(rel))
				mustOK(t, os.MkdirAll(filepath.Dir(p), 0o700))
				mustOK(t, os.WriteFile(p, []byte(content), 0o600))
			}
			_ = must(git.PlainInit(workspace, false))(t)
			gitConfigPath := filepath.Join(workspace, ".git", "config")
			gitConfig := []byte("[core]\nrepositoryformatversion = 0\nbare = false\n[extensions]\nworktreeConfig = true\n")
			mustOK(t, os.WriteFile(gitConfigPath, gitConfig, 0o600))
			var previous projectdomain.Record
			var registryBefore []byte
			if retry {
				reg := projectdomain.NewRegistry(dataRoot)
				previous = must(reg.Add(workspace, projectdomain.TypeBook, "My code"))(t)
				layout := must(reg.Layout(previous))(t)
				mustOK(t, os.MkdirAll(layout.ArtifactsDir(), 0o700))
				mustOK(t, os.WriteFile(filepath.Join(layout.ArtifactsDir(), "keep.txt"), []byte("existing"), 0o600))
				registryBefore = must(os.ReadFile(filepath.Join(dataRoot, "projects.json")))(t)
			}
			reg := projectdomain.NewRegistry(dataRoot)
			svc := NewService(testHost{}, reg)
			t.Cleanup(func() { svc.Close(context.Background()) })
			rec := must(svc.AddProject(workspace))(t)
			if rec.Type != projectdomain.TypeGeneral {
				t.Fatalf("AddProject = %+v", rec)
			}
			layout := must(reg.Layout(rec))(t)
			for _, p := range []string{layout.ConfigPath(), layout.AutomationsDir(), layout.VersionRepositoryDir()} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Fatalf("unexpected store path %s: %v", p, err)
				}
			}
			if got := must(os.ReadFile(gitConfigPath))(t); !bytes.Equal(got, gitConfig) {
				t.Fatalf("git config changed: %q", got)
			}
			if retry {
				if got := must(os.ReadFile(filepath.Join(layout.ArtifactsDir(), "keep.txt")))(t); string(got) != "existing" {
					t.Fatalf("store artifact changed: %q", got)
				}
				if rec.ID != previous.ID || rec.StoreDirName != previous.StoreDirName || rec.Name != previous.Name {
					t.Fatalf("retry changed identity: %+v -> %+v", previous, rec)
				}
				backups := must(filepath.Glob(filepath.Join(dataRoot, "backups", "project-classification-v1", "projects-*.json")))(t)
				if len(backups) != 1 || !bytes.Equal(must(os.ReadFile(backups[0]))(t), registryBefore) {
					t.Fatalf("backup mismatch: %v", backups)
				}
			}
			if again := must(svc.AddProject(workspace))(t); again.ID != rec.ID || again.Type != rec.Type {
				t.Fatalf("repeated add = %+v", again)
			}
		})
	}
}

func TestActiveViewProjectsPendingInterruptionForIdleAgentChat(t *testing.T) {
	_, reg, rec, layout, store := newTestProjectStore(t)
	t.Cleanup(func() { _ = store.Close() })
	sess := must(store.GetOrCreate("session-1"))(t)
	mustOK(t, sess.MarkInterrupted("Draft a scene", "Partial scene", "user_requested"))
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
			conv := must(store.GetOrCreate("compacting"))(t)
			svc := NewService(host, reg)
			svc.projects[rec.ID] = &projectRuntime{
				projectID: rec.ID, projectType: rec.Type, agentKind: "general",
				stateRoot: layout.StoreRoot, workspace: rec.WorkspacePath, store: store,
				cfg: config.Config{NovaDir: root, OpenAIModel: "fixture-model"},
			}
			binding := Binding{ProjectID: rec.ID, SessionID: conv.ID}
			if exit == "external_locked" {
				_ = must(conv.EnsureRuntimeConfig(conversationconfig.Config{
					AgentKind: config.AgentKindGeneral, ProfileID: "default",
					Runtime: &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-external"}},
				}))(t)
				opts := runtimeOptions(must(svc.ResolveBinding(binding))(t), "")
				control := must(engines.ExternalControl(opts, must(agentruntime.SessionState(opts, conv))(t)))(t)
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
			if err := awaitErr(t, observed, "maintenance observation timed out"); !errors.Is(err, agentruntime.ErrOperationActive) {
				t.Fatalf("maintenance control = %v", err)
			}
			switch exit {
			case "cancel":
				cancel()
			case "shutdown":
				closed := make(chan error, 1)
				go func() { svc.Close(ctx); closed <- nil }()
				_ = awaitErr(t, closed, "shutdown waited for compaction barrier")
			default:
				close(release)
			}
			if err := awaitErr(t, compacted, "compaction did not settle"); err == nil || (exit == "error" && !errors.Is(err, failure)) ||
				(exit == "panic" && !strings.Contains(err.Error(), "panicked")) ||
				((exit == "cancel" || exit == "shutdown") && !errors.Is(err, context.Canceled)) {
				t.Fatalf("compaction err = %v", err)
			}
			wantStatus := apptask.Failed
			if exit == "cancel" || exit == "shutdown" {
				wantStatus = apptask.Aborted
			}
			if svc.SessionBusy(binding) || !active.task.Finished() || active.task.Status() != wantStatus {
				t.Fatalf("post-compaction busy=%v finished=%v status=%q", svc.SessionBusy(binding), active.task.Finished(), active.task.Status())
			}
			if exit != "shutdown" {
				_ = must(svc.PatchConversationConfig(t.Context(), binding, conversationconfig.Patch{}, 1))(t)
			}
		})
	}
}

func TestServiceCloseDoesNotBlockOnAdmissionAndClosesStoresAfterDeadline(t *testing.T) {
	svc := NewService(nil, nil)
	storeDir := t.TempDir()
	store, err := session.NewStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	defer close(release)
	wedged := apptask.New(func(context.Context, *apptask.Task, func(agentrun.Event)) {
		<-release
	})
	svc.mu.Lock()
	svc.active["proj/sess"] = &run{task: wedged}
	svc.mu.Unlock()
	svc.storeMu.Lock()
	svc.stores["proj"] = cachedProjectSessionStore{dir: storeDir, store: store}
	svc.storeMu.Unlock()

	// Hold s.admission to simulate a stalled external CLI probe during shutdown.
	svc.admission.Lock()
	defer svc.admission.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	started := time.Now()
	svc.Close(ctx)
	if time.Since(started) > time.Second {
		t.Fatalf("Service.Close blocked past deadline: %v", time.Since(started))
	}
	svc.storeMu.Lock()
	remaining := len(svc.stores)
	svc.storeMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected cached stores to be cleared on close, remaining=%d", remaining)
	}
}

func TestReleaseActiveRunClosesEvictedProjectStore(t *testing.T) {
	svc := NewService(nil, nil)
	t.Cleanup(func() { svc.Close(context.Background()) })

	var evictedStore *session.Store
	var firstActive *run
	for i := 0; i <= maxCachedProjectRuntimes; i++ {
		pid := fmt.Sprintf("proj-%02d", i)
		dir := t.TempDir()
		store, err := session.NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			evictedStore = store
		}
		svc.mu.Lock()
		svc.projects[pid] = &projectRuntime{store: store, used: uint64(i + 1)}
		if i == 0 {
			firstActive = &run{binding: Binding{ProjectID: pid, SessionID: "s1"}}
			svc.active[bindingKey(firstActive.binding)] = firstActive
		}
		svc.mu.Unlock()
		svc.storeMu.Lock()
		svc.stores[pid] = cachedProjectSessionStore{dir: dir, store: store, used: uint64(i + 1), pinned: true}
		svc.storeMu.Unlock()
	}

	svc.releaseActiveRun(firstActive)

	svc.mu.Lock()
	_, stillCached := svc.projects["proj-00"]
	svc.mu.Unlock()
	if stillCached {
		t.Fatal("expected oldest idle project runtime to be evicted")
	}
	if _, err := evictedStore.List(""); !errors.Is(err, session.ErrSessionClosed) {
		t.Fatalf("expected evicted project store to be closed, got err=%v", err)
	}
}
