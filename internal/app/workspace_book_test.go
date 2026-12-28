package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/attachment"
	"denova/internal/agents/skills"
	agenttool "denova/internal/agents/tool"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	"denova/internal/automation"
	"denova/internal/book"
	"denova/internal/interactive"
	projectdomain "denova/internal/project"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestBookChaptersInsertDeleteRenumberAndBackupRestore(t *testing.T) {
	ctx, root := t.Context(), t.TempDir()
	application := must(New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: root}))(t)
	defer application.Close()

	created := must(application.CreateBook(ctx, root, "Numbering Book", "", "", book.StructureChapters))(t)
	files := book.NewService(created.Workspace)
	for path, body := range map[string]string{
		"chapters/ch00001-第1章-启程.md": "# 第1章 启程\n\n甲。\n",
		"chapters/ch00002-第2章-相遇.md": "# 第2章 相遇\n\n乙。\n",
	} {
		mustOK(t, files.Create(path, "file", body))
	}
	mustOK(t, files.SetChapterConfirmed("chapters/ch00002-第2章-相遇.md", true))

	inserted := must(application.InsertBookChapter(ctx, created.ProjectID, book.ManuscriptInsertOptions{
		Kind: book.ManuscriptItemChapter, Title: "插章", AnchorPath: "chapters/ch00002-第2章-相遇.md", Position: book.InsertBefore,
		Labels: book.OrdinalLabels{
			Chapter: func(order int) string { return fmt.Sprintf("第%d章", order) },
			Section: func(order int) string { return fmt.Sprintf("第%d节", order) },
		},
	}, "Before inserting chapter"))(t)
	if inserted.BackupID == "" || inserted.CreatedPath != "chapters/ch00002-第2章-插章.md" || len(inserted.Renames) != 1 {
		t.Fatalf("inserted=%+v", inserted)
	}
	if _, summary, err := application.ProjectBook().Summary(ctx, created.ProjectID); err != nil || len(summary.Chapters) != 3 || summary.Chapters[2].Path != "chapters/ch00003-第3章-相遇.md" || !summary.Chapters[2].Confirmed {
		t.Fatalf("summary=%+v err=%v", summary.Chapters, err)
	}
	_ = must(application.DeleteBookChapter(ctx, created.ProjectID, "chapters/ch00002-第2章-插章.md", false, "Before delete"))(t)
	preview, _, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, "", "Before renumber")
	if err != nil || len(preview.Renames) != 1 || preview.Renames[0].To != "chapters/ch00002-第2章-相遇.md" {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	mustOK(t, files.WriteFile("chapters/ch00003-第3章-相遇.md", "# 第3章 相遇\n\n乙改。\n"))
	if _, _, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, preview.Revision, "Before renumber"); !errors.Is(err, book.ErrRenumberConflict) {
		t.Fatalf("expected ErrRenumberConflict, got %v", err)
	}
	fresh, _, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, "", "Before renumber")
	mustOK(t, err)
	if _, backupID, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, fresh.Revision, "Before renumber"); err != nil || backupID == "" {
		t.Fatalf("apply err=%v backupID=%q", err, backupID)
	}
	if body := must(files.ReadFile("chapters/ch00002-第2章-相遇.md"))(t); body != "# 第2章 相遇\n\n乙改。\n" {
		t.Fatalf("body=%q", body)
	}
	_ = must(application.RestoreProjectVersion(ctx, created.ProjectID, inserted.BackupID, nil))(t)
	if restored := must(files.ReadFile("chapters/ch00002-第2章-相遇.md"))(t); restored != "# 第2章 相遇\n\n乙。\n" {
		t.Fatalf("restored=%q", restored)
	}
}

func TestBookStructureRejectsStalePreviewAndRestoresWholeBook(t *testing.T) {
	ctx, root := t.Context(), t.TempDir()
	application := must(New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: root}))(t)
	defer application.Close()
	created := must(application.CreateBook(ctx, root, "Structure Book", "", "", book.StructureVolumes))(t)
	files, path := book.NewService(created.Workspace), "chapters/v00001-Volume/ch00001-Chapter.md"
	mustOK(t, files.Create(path, "file", "Original prose"))
	mustOK(t, os.MkdirAll(filepath.Join(created.Workspace, "chapters/v00002-Empty"), 0o755))
	mustOK(t, files.SetChapterConfirmed(path, true))

	titles := book.StructureTitles{Volume: "Volume 1", Section: "Section 1"}
	preview := must(application.BookStructure(ctx, created.ProjectID, book.StructureSections, "", titles, "Before chapter structure change"))(t)
	mustOK(t, files.WriteFile(path, "Edited prose"))
	if _, err := application.BookStructure(ctx, created.ProjectID, book.StructureSections, preview.Revision, titles, "Before chapter structure change"); !errors.Is(err, book.ErrStructureConflict) {
		t.Fatalf("stale preview error=%v", err)
	}
	preview = must(application.BookStructure(ctx, created.ProjectID, book.StructureSections, "", titles, "Before chapter structure change"))(t)
	_ = must(application.BookStructure(ctx, created.ProjectID, book.StructureSections, preview.Revision, titles, "Before chapter structure change"))(t)
	history := must(application.ProjectFiles().VersionHistory(created.ProjectID, 10))(t)
	idx := slices.IndexFunc(history, func(v book.VersionEntry) bool { return v.Message == "Before chapter structure change" })
	if idx < 0 {
		t.Fatal("missing explicit structure backup")
	}
	_ = must(application.RestoreProjectVersion(ctx, created.ProjectID, history[idx].ID, nil))(t)
	if summary, err := files.Summary(); err != nil || summary.Structure != book.StructureVolumes || len(summary.Chapters) != 1 || summary.Chapters[0].Path != path || !summary.Chapters[0].Confirmed || len(summary.Manuscript) != 2 || len(summary.Manuscript[1].Children) != 0 {
		t.Fatalf("restored summary=%+v err=%v", summary, err)
	}
	if content := must(files.ReadFile(path))(t); content != "Edited prose" {
		t.Fatalf("restored content=%q", content)
	}
}

func TestRestoreProjectVersionInvalidatesInteractiveStoreAndBlocksActiveTurn(t *testing.T) {
	ctx, root := t.Context(), t.TempDir()
	application := must(New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: root}))(t)
	defer application.Close()

	created := must(application.CreateBook(ctx, root, "Game Restore Book", "", "", book.StructureChapters))(t)
	story := must(application.interactive.CreateStory(interactive.CreateStoryRequest{Title: "Main Story"}))(t)
	must(application.interactive.AppendTurn(story.ID, interactive.AppendTurnRequest{BranchID: "main", User: "act-1", Narrative: "reply-1"}))(t)
	v1 := must(application.ProjectFiles().CreateVersion(ctx, created.ProjectID, "after-turn-1", book.VersionSourceManual))(t)

	must(application.interactive.AppendTurn(story.ID, interactive.AppendTurnRequest{BranchID: "main", User: "act-2", Narrative: "reply-2"}))(t)
	if before := must(application.interactive.Snapshot(story.ID, "main"))(t); before.TurnCount != 2 {
		t.Fatalf("expected 2 turns cached in memory before restore, got %d", before.TurnCount)
	}

	// Simulate an active interactive turn: full restore and interactive/ path restore must be blocked.
	blockDone := make(chan struct{})
	blockTask := apptask.New(func(taskCtx context.Context, _ *apptask.Task, _ func(AgentEvent)) {
		select {
		case <-taskCtx.Done():
		case <-blockDone:
		}
	})
	application.mu.Lock()
	application.activeInteractiveRun = &interactiveTaskRun{
		task: blockTask,
		info: InteractiveTaskInfo{Workspace: created.Workspace, StoryID: story.ID, BranchID: "main"},
	}
	application.mu.Unlock()
	t.Cleanup(func() {
		close(blockDone)
		blockTask.Abort()
		<-blockTask.Done()
	})

	if _, err := application.RestoreProjectVersion(ctx, created.ProjectID, v1.Version.ID, nil); !errors.Is(err, ErrAgentOperationActive) {
		t.Fatalf("expected ErrAgentOperationActive for full restore during active game turn, got %v", err)
	}
	if _, err := application.RestoreProjectVersion(ctx, created.ProjectID, v1.Version.ID, []string{"interactive/story/story-" + story.ID + ".jsonl"}); !errors.Is(err, ErrAgentOperationActive) {
		t.Fatalf("expected ErrAgentOperationActive for interactive path restore during active game turn, got %v", err)
	}

	// Stop the active turn and run full restore: interactive.Store in-memory cache must immediately reflect v1.
	blockTask.Abort()
	<-blockTask.Done()
	application.mu.Lock()
	application.activeInteractiveRun = nil
	application.mu.Unlock()

	must(application.RestoreProjectVersion(ctx, created.ProjectID, v1.Version.ID, nil))(t)
	after := must(application.interactive.Snapshot(story.ID, "main"))(t)
	if after.TurnCount != 1 || len(after.Turns) != 1 || after.Turns[0].Narrative != "reply-1" {
		t.Fatalf("interactive store returned stale pre-restore projection: turn_count=%d turns=%+v", after.TurnCount, after.Turns)
	}
}

func TestPortableApprovalRulesUseProjectIDForManagedProjects(t *testing.T) {
	t.Parallel()
	dataRoot, externalRoot := t.TempDir(), t.TempDir()
	managedRoot := filepath.Join(dataRoot, "projects", "Portable Book")
	mustOK(t, os.MkdirAll(managedRoot, 0o755))
	registry := projectdomain.NewRegistry(dataRoot)
	managed := must(registry.Add(managedRoot, projectdomain.TypeBook, "Portable Book"))(t)
	external := must(registry.Add(externalRoot, projectdomain.TypeBook, "External Book"))(t)
	records := must(registry.List(true))(t)
	makeRule := func(id, projectID, workspace string) config.AgentApprovalRule {
		return config.AgentApprovalRule{
			ID: "approval-" + id, Scope: config.AgentApprovalRuleWorkspace, ProjectID: projectID, Workspace: workspace,
			ToolName: "bash", Matcher: config.AgentApprovalMatcherShell, MatcherVersion: config.AgentApprovalRuleMatcherVersion,
			MatchKey: `["go","test"]`, DisplayPattern: "go test ...", ApprovedArgsHash: strings.Repeat("a", 64),
			ApprovedInput: "go test ./...", CreatedAt: time.Unix(100, 0).UTC(),
		}
	}
	rules, changed := portableApprovalRules(records, []config.AgentApprovalRule{
		makeRule("managed", managed.ID, managedRoot),
		makeRule("legacy", "", `Z:\moved\.denova\`+strings.ReplaceAll(managed.Location.Path, "/", `\`)),
		makeRule("external", external.ID, externalRoot),
	})
	if !changed || len(rules) != 3 || rules[0].ProjectID != managed.ID || rules[0].Workspace != "" || rules[1].ProjectID != managed.ID || rules[1].Workspace != "" || rules[2].ProjectID != external.ID || rules[2].Workspace != externalRoot {
		t.Fatalf("portable rules changed=%v rules=%#v", changed, rules)
	}
}

func TestArchiveProjectCancelsReadsAndPreservesContentAndStore(t *testing.T) {
	root, workspace := t.TempDir(), t.TempDir()
	registry := projectdomain.NewRegistry(root)
	record := must(registry.Add(workspace, projectdomain.TypeGeneral, "Archive test"))(t)
	layout := must(registry.EnsureStore(record))(t)
	paths := []string{filepath.Join(workspace, "draft.md"), filepath.Join(layout.StoreRoot, "preserved.jsonl")}
	for _, p := range paths {
		mustWriteFile(t, p, []byte("preserved"))
	}
	application := &App{cfg: &config.Config{NovaDir: root}, projectRegistry: registry}
	t.Cleanup(application.Close)
	operation := must(application.AcquireProjectOperation(t.Context(), record.ID))(t)
	defer operation.Release()
	done := make(chan error, 1)
	runAppErrorTestGoroutine(done, "archive Project", func() error {
		_, err := application.ArchiveProject(t.Context(), record.ID)
		return err
	})
	awaitDone(t, operation.Context().Done(), time.Second, "archive did not cancel Project read")
	if _, err := application.ProjectVersionStatus(operation.Context(), record.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("version read after archive began = %v", err)
	}
	operation.Release()
	mustOK(t, awaitErr(t, done, time.Second, "archive did not finish after canceled read exited"))
	if record, err := registry.Get(record.ID); err != nil || record.ArchivedAt == nil {
		t.Fatalf("Project not archived: %#v %v", record, err)
	}
	for _, p := range paths {
		if data := must(os.ReadFile(p))(t); string(data) != "preserved" {
			t.Fatalf("archive changed user data: %q", data)
		}
	}
}

func TestInactiveProjectsUntouchedByStartupAndSkillScan(t *testing.T) {
	t.Run("skill_scan", func(t *testing.T) {
		data, workspace := t.TempDir(), t.TempDir()
		registry := projectdomain.NewRegistry(data)
		record := must(registry.Add(workspace, projectdomain.TypeGeneral, "Inactive project"))(t)
		layout := must(registry.Layout(record))(t)
		legacy := filepath.Join(workspace, ".nova", "skills", "legacy", skills.SkillFileName)
		content := skills.DefaultContent("legacy", "Local Skill")
		mustWriteFile(t, legacy, []byte(content))
		application := &App{cfg: &config.Config{DenovaDir: data}, projectRegistry: registry}
		application.ResourceExchange().UpdateDue(t.Context(), time.Now(), application.ApplyResourcePlan)
		for _, p := range []string{filepath.Join(workspace, "skills"), layout.StoreRoot} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("background scan created %s: %v", p, err)
			}
		}
		if got := must(os.ReadFile(legacy))(t); string(got) != content {
			t.Fatalf("background scan changed legacy content: %q", got)
		}
	})

	t.Run("startup_lazy_project", func(t *testing.T) {
		root := t.TempDir()
		workspace := filepath.Join(root, "projects", "Unused")
		mustWriteFile(t, filepath.Join(workspace, "history", "CON.txt"), []byte("retained"))
		registry := projectdomain.NewRegistry(root)
		record := must(registry.Add(workspace, projectdomain.TypeBook, "Unused"))(t)
		layout := must(registry.Layout(record))(t)
		receipt := filepath.Join(layout.StoreRoot, "migration.json")
		mustWriteFile(t, receipt, []byte("unreadable migration receipt"))
		application := must(New(t.Context(), &config.Config{DenovaDir: root, OpenAIModel: "test-model"}))(t)
		application.Close()
		if raw := must(os.ReadFile(receipt))(t); string(raw) != "unreadable migration receipt" {
			t.Fatalf("startup modified unused Project Store: %q", raw)
		}
		if _, _, err := registry.Resolve(record.ID, true); err == nil {
			t.Fatal("using the Project did not validate its migration receipt")
		}
	})
}

func TestUpdateRestartWaitsForWorkAndFencesAdmission(t *testing.T) {
	ctx := t.Context()
	a := &App{cfg: &config.Config{NovaDir: t.TempDir()}, workspace: t.TempDir()}
	a.ensureServices()
	background := must(a.acquireRootOperation(ctx))(t)
	defer background.Release()
	image := must(a.acquireWorkspaceOperation(ctx, a.workspace, true))(t)
	fence := func() (bool, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.fenceIdleUpdateLocked(ctx)
	}
	if ready, err := fence(); err != nil || ready {
		t.Fatalf("restarted during image operation: %v %v", ready, err)
	}
	image.Release()
	register := func(task *apptask.Task) error { return registerWorkspaceTaskForTest(a, task) }
	task := must(apptask.NewDeferred(register))(t)
	if ready, err := fence(); err != nil || ready {
		t.Fatalf("restarted during registered Task: %v %v", ready, err)
	}
	task.Finish()
	a.unregisterWorkspaceTask(task)
	if ready, err := fence(); err != nil || !ready {
		t.Fatalf("idle work did not fence: %v %v", ready, err)
	}
	if op, err := a.acquireWorkspaceOperation(ctx, a.workspace, true); err == nil {
		op.Release()
		t.Fatal("image operation slipped past restart fence")
	}
	if _, err := apptask.NewDeferred(register); err == nil {
		t.Fatal("Task slipped past restart fence")
	}
	if _, err := a.applyUpdateNow(ctx, "missing"); err == nil {
		t.Fatal("applied without a transaction")
	}
	must(a.acquireWorkspaceOperation(ctx, a.workspace, true))(t).Release()
}

func TestManagedDataDirectoryRunsAfterCopyingToAnotherRoot(t *testing.T) {
	ctx, parent := t.Context(), t.TempDir()
	firstRoot, secondRoot := filepath.Join(parent, "denova-first"), filepath.Join(parent, "denova-second")
	firstApp := must(New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: firstRoot, ResumeLastWorkspace: false}))(t)
	t.Cleanup(firstApp.Close)
	created := must(firstApp.CreateBook(ctx, firstRoot, "Portable Book", "Writer", "Move test", ""))(t)
	projectID := created.ProjectID
	firstLayout := must(firstApp.projectRegistry.Layout(must(firstApp.projectRegistry.Get(projectID))(t)))(t)
	sess := must(must(firstApp.AgentChat().ProjectRuntime(ctx, projectID))(t).SessionStore.GetOrCreate("portable-session"))(t)
	attachments := must(attachment.Materialize(
		firstLayout.StoreRoot, attachment.SessionScope(sess.ID), "portable-command",
		[]attachment.Upload{{
			Name: "note.txt", MediaType: "text/plain",
			DataURL: "data:text/plain;base64," + base64.StdEncoding.EncodeToString([]byte("portable attachment")),
		}},
	))(t)
	mustOK(t, sess.Append(agentschema.UserMessageWithAttachments("Keep this conversation", attachments)))
	createdTask := must(automation.NewProjectStore(firstRoot, projectID, firstLayout.ContentRoot, firstLayout.StoreRoot).Create(automation.TaskDefinition{
		Scope: automation.ScopeWorkspace, Name: "Portable task", Template: automation.TemplateCustomPrompt,
	}))(t)
	firstApp.Close()

	// A byte-for-byte copy models a fully stopped process moving the tree.
	mustOK(t, os.CopyFS(secondRoot, os.DirFS(firstRoot)))
	secondApp := must(New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: secondRoot, ResumeLastWorkspace: true}))(t)
	t.Cleanup(secondApp.Close)
	wantWorkspace := filepath.Join(secondRoot, "projects", "Portable Book")
	canonicalWorkspace := must(filepath.EvalSymlinks(wantWorkspace))(t)
	if secondApp.ProjectID() != projectID || secondApp.Workspace() != canonicalWorkspace {
		t.Fatalf("moved app identity/workspace = %q / %q, want %q / %q", secondApp.ProjectID(), secondApp.Workspace(), projectID, canonicalWorkspace)
	}
	secondLayout := must(secondApp.projectRegistry.Layout(must(secondApp.projectRegistry.Get(projectID))(t)))(t)
	if meta, err := secondApp.bookMetaStore.Read(secondLayout.ContentRoot, secondLayout.StoreRoot); err != nil || meta.Title != "Portable Book" || meta.Author != "Writer" {
		t.Fatalf("moved Book metadata=%#v err=%v", meta, err)
	}
	history := must(must(secondApp.AgentChat().ProjectRuntime(ctx, projectID))(t).SessionStore.Get("portable-session"))(t).History()
	if len(history) != 1 || history[0].Content != "Keep this conversation" || len(history[0].Attachments) != 1 {
		t.Fatalf("moved Session history=%#v", history)
	}
	if content := must(os.ReadFile(filepath.Join(secondLayout.StoreRoot, filepath.FromSlash(history[0].Attachments[0].Path))))(t); string(content) != "portable attachment" {
		t.Fatalf("moved attachment=%q", content)
	}
	if tasks, err := automation.NewProjectStore(secondRoot, projectID, secondLayout.ContentRoot, secondLayout.StoreRoot).ListInScope(automation.ScopeWorkspace); err != nil || len(tasks) != 1 || tasks[0].ID != createdTask.ID || tasks[0].Target.Workspace != canonicalWorkspace {
		t.Fatalf("moved automation tasks=%#v err=%v", tasks, err)
	}
	storyStore := interactive.NewStore(secondLayout.ContentRoot)
	t.Cleanup(func() { _ = storyStore.Close() })
	if storyIndex, err := storyStore.Index(); err != nil || len(storyIndex.Stories) != 1 {
		t.Fatalf("moved Game state=%#v err=%v", storyIndex, err)
	}
	needles := [][]byte{[]byte(firstRoot), []byte(filepath.ToSlash(firstRoot)), []byte(strings.ReplaceAll(firstRoot, `\`, `\\`))}
	mustOK(t, filepath.WalkDir(secondRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(needles, func(n []byte) bool { return len(n) > 0 && bytes.Contains(content, n) }) {
			rel, _ := filepath.Rel(secondRoot, path)
			return fmt.Errorf("moved Denova file %s retained obsolete runtime root", rel)
		}
		return nil
	}))
}

func TestSwitchWorkspaceKeepsSingleCanonicalVersionServiceAndSyncsSettings(t *testing.T) {
	ctx, root := t.Context(), t.TempDir()
	t.Setenv("DENOVA_DIR", root)
	t.Setenv("NOVA_DIR", root)
	application := must(New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: root}))(t)
	closed := false
	t.Cleanup(func() {
		if !closed {
			application.Close()
		}
	})

	bookA := must(application.CreateBook(ctx, root, "Book A", "", "", book.StructureChapters))(t)
	bookB := must(application.CreateBook(ctx, root, "Book B", "", "", book.StructureChapters))(t)
	filesA, filesB := book.NewService(bookA.Workspace), book.NewService(bookB.Workspace)
	mustOK(t, filesA.Create("chapters/ch00001-a.md", "file", "A initial"))
	mustOK(t, filesB.Create("chapters/ch00001-b.md", "file", "B initial"))

	// Switch foreground to Book A and exercise AgentChat + ProjectFiles on Book A,
	// plus background access on Book B before switching foreground to Book B.
	must(application.SwitchWorkspace(ctx, bookA.Workspace))(t)
	_ = must(application.AgentChat().ProjectRuntime(ctx, bookA.ProjectID))(t)
	resA1 := must(application.ProjectFiles().ProjectVersions(bookA.ProjectID))(t)
	resB1 := must(application.ProjectFiles().ProjectVersions(bookB.ProjectID))(t)
	vsA, vsB := resA1.VersionService, resB1.VersionService
	if vsA == nil || vsB == nil || vsA == vsB {
		t.Fatalf("unexpected initial version services: vsA=%p vsB=%p", vsA, vsB)
	}

	// Simulate an in-flight Writing AI / AgentChat turn checkpoint on Book A
	// while the user switches foreground to Book B.
	cpHandle := must(vsA.BeginTurnCheckpoint(ctx, "run-in-flight-a", "session-a"))(t)
	must(application.SwitchWorkspace(ctx, bookB.Workspace))(t)

	// Switching away from Book A must neither close vsA nor delete its in-flight pin,
	// and switching to Book B must reuse the already-open vsB instead of creating a duplicate.
	if gotA := must(application.ProjectFiles().ProjectVersions(bookA.ProjectID))(t).VersionService; gotA != vsA {
		t.Fatalf("Book A version service changed after switching away: got=%p want=%p", gotA, vsA)
	}
	if gotB := must(application.ProjectFiles().ProjectVersions(bookB.ProjectID))(t).VersionService; gotB != vsB {
		t.Fatalf("Book B created duplicate version service on SwitchWorkspace: got=%p want=%p", gotB, vsB)
	}
	layoutA := must(application.projectRegistry.Layout(must(application.projectRegistry.Get(bookA.ProjectID))(t)))(t)
	pinRefPath := filepath.Join(layoutA.VersionRepositoryDir(), "refs", "denova", "in-flight", "run-in-flight-a")
	if _, err := os.Stat(pinRefPath); err != nil {
		t.Fatalf("expected Book A in-flight turn pin to survive SwitchWorkspace: %v", err)
	}

	// Finish the background turn checkpoint on Book A, then switch back to Book A.
	mustOK(t, filesA.WriteFile("chapters/ch00001-a.md", "A edited while B in foreground"))
	turnEntry := must(vsA.FinishTurnCheckpoint(ctx, cpHandle, []string{"chapters/ch00001-a.md"}))(t)
	if turnEntry == nil || turnEntry.RunID != "run-in-flight-a" {
		t.Fatalf("unexpected finished turn entry: %#v", turnEntry)
	}
	must(application.SwitchWorkspace(ctx, bookA.Workspace))(t)
	if gotA := must(application.ProjectFiles().ProjectVersions(bookA.ProjectID))(t).VersionService; gotA != vsA {
		t.Fatalf("Book A version service changed after switching back: got=%p want=%p", gotA, vsA)
	}

	// Verified AI mutation callback and concurrent version operations on Book A must
	// keep sharing the live single instance without Use-After-Close or .tmp collisions.
	application.verifiedWorkspaceMutationCallback(bookA.ProjectID)(ctx, []agenttool.Mutation{{Target: "chapters/ch00001-a.md"}}, agenttool.Verification{})
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for i := range 4 {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			if _, err := application.ProjectFiles().VersionStatus(ctx, bookA.ProjectID); err != nil {
				errCh <- fmt.Errorf("status %d: %w", n, err)
			}
		}(i)
		go func(n int) {
			defer wg.Done()
			handle, err := vsA.BeginTurnCheckpoint(ctx, fmt.Sprintf("run-concurrent-%d", n), "session-a")
			if err != nil {
				errCh <- fmt.Errorf("begin checkpoint %d: %w", n, err)
				return
			}
			if err := vsA.CancelTurnCheckpoint(handle); err != nil {
				errCh <- fmt.Errorf("cancel checkpoint %d: %w", n, err)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Patch user-layer settings and verify both foreground Book A and background Book B reflect updates.
	userPatch := must(json.Marshal(map[string]any{"version_timed_enabled": false, "version_timed_interval_minutes": 25}))(t)
	snap := must(application.SettingsService().Snapshot(appsettings.Global()))(t)
	_, err := application.SettingsService().Patch(appsettings.Global(), config.SettingsLayerUser, userPatch, snap.Revisions.User)
	mustOK(t, err)
	if res := must(application.ProjectFiles().ProjectVersions(bookA.ProjectID))(t); res.Settings.TimedEnabled || res.Settings.TimedIntervalMinutes != 25 {
		t.Fatalf("Book A settings after user patch = %+v", res.Settings)
	}
	if res := must(application.ProjectFiles().ProjectVersions(bookB.ProjectID))(t); res.Settings.TimedEnabled || res.Settings.TimedIntervalMinutes != 25 {
		t.Fatalf("Book B settings after user patch = %+v", res.Settings)
	}

	// Re-enable user-layer auto-version and patch a workspace-layer setting on background Book B
	// without disturbing Book A's foreground configuration or creating a second VersionService.
	snap2 := must(application.SettingsService().Snapshot(appsettings.Global()))(t)
	reenablePatch := must(json.Marshal(map[string]any{"version_timed_enabled": true, "version_timed_interval_minutes": 15}))(t)
	_, err = application.SettingsService().Patch(appsettings.Global(), config.SettingsLayerUser, reenablePatch, snap2.Revisions.User)
	mustOK(t, err)
	if res := must(application.ProjectFiles().ProjectVersions(bookB.ProjectID))(t); !res.Settings.TimedEnabled || res.Settings.TimedIntervalMinutes != 15 || res.VersionService != vsB {
		t.Fatalf("Book B after user re-enable = %+v vs=%p want=%p", res.Settings, res.VersionService, vsB)
	}
	wsSnap := must(application.SettingsService().Snapshot(appsettings.Project(bookB.ProjectID)))(t)
	_, err = application.SettingsService().Patch(appsettings.Project(bookB.ProjectID), config.SettingsLayerWorkspace, []byte(`{"agent_tool_parallelism":3}`), wsSnap.Revisions.Workspace)
	mustOK(t, err)
	if res := must(application.ProjectFiles().ProjectVersions(bookB.ProjectID))(t); res.VersionService != vsB {
		t.Fatalf("Book B version service changed after workspace patch: got=%p want=%p", res.VersionService, vsB)
	}

	// Closing App must close every open VersionService in the single registry.
	application.Close()
	closed = true
	if _, err := vsA.Create("after-app-close", book.VersionSourceManual, book.DefaultVersionAutoSettings()); !errors.Is(err, book.ErrVersionClosed) {
		t.Fatalf("vsA after App.Close() = %v, want ErrVersionClosed", err)
	}
	if _, err := vsB.Create("after-app-close", book.VersionSourceManual, book.DefaultVersionAutoSettings()); !errors.Is(err, book.ErrVersionClosed) {
		t.Fatalf("vsB after App.Close() = %v, want ErrVersionClosed", err)
	}
}

func TestImportNovelToNewBookParsesOnceAndRollsBackOnFailure(t *testing.T) {
	ctx, root := t.Context(), t.TempDir()
	t.Setenv("DENOVA_DIR", root)
	t.Setenv("NOVA_DIR", root)
	application := must(New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: root}))(t)
	t.Cleanup(application.Close)

	existing := must(application.CreateBook(ctx, root, "Existing Book", "", "", book.StructureChapters))(t)
	inferCalls := 0
	parsed := must(book.ParseNovelImport("custom.txt", []byte("== Part A ==\nFirst chapter.\n\n== Part B ==\nSecond chapter."), book.NovelImportOptions{
		InferSplitRegex: func(string) (string, error) {
			inferCalls++
			return `^==\s*(.+?)\s*==$`, nil
		},
	}))(t)
	imported := must(application.ImportNovelToNewBook(ctx, root, parsed, "", "Author", "Desc"))(t)
	if inferCalls != 1 || imported.ChapterCount != 2 || len(imported.ChapterPaths) != 2 {
		t.Fatalf("import failed: inferCalls=%d res=%+v", inferCalls, imported)
	}
	if _, err := os.Stat(filepath.Join(imported.Workspace, filepath.FromSlash(imported.ChapterPaths[0]))); err != nil {
		t.Fatalf("imported chapter missing: %v", err)
	}

	// Switch back to existing book, then trigger a write failure after CreateBook succeeds:
	// an invalid structure on ParsedNovel passes CreateBook (which defaults empty structure)
	// and fails inside ImportParsedNovelToWorkspace, verifying complete rollback.
	must(application.SwitchWorkspace(ctx, existing.Workspace))(t)
	broken := book.ParsedNovel{Preview: book.NovelImportPreview{Title: "Broken Import"}}
	if _, err := application.ImportNovelToNewBook(ctx, root, broken, "", "", ""); err == nil {
		t.Fatal("expected error for broken parsed novel import")
	}
	orphanDir := filepath.Join(root, projectdomain.ContentDirectoryName, "Broken Import")
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Fatalf("failed novel import left orphan directory %s (err=%v)", orphanDir, err)
	}
	if application.Workspace() != existing.Workspace {
		t.Fatalf("workspace after rollback = %q, want %q", application.Workspace(), existing.Workspace)
	}
	books, err := application.projectRegistry.Books()
	mustOK(t, err)
	for _, b := range books {
		if b.Name == "Broken Import" {
			t.Fatalf("failed novel import left orphan registry record: %+v", b)
		}
	}
}
