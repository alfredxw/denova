package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/skills"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	projectdomain "denova/internal/project"
)

func TestBookChaptersInsertDeleteRenumberAndBackupRestore(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	application, err := New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	created, err := application.CreateBook(ctx, root, "Numbering Book", "", "", book.StructureChapters)
	if err != nil {
		t.Fatal(err)
	}
	files := book.NewService(created.Workspace)
	for path, body := range map[string]string{
		"chapters/ch00001-第1章-启程.md": "# 第1章 启程\n\n甲。\n",
		"chapters/ch00002-第2章-相遇.md": "# 第2章 相遇\n\n乙。\n",
	} {
		if err := files.Create(path, "file", body); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.SetChapterConfirmed("chapters/ch00002-第2章-相遇.md", true); err != nil {
		t.Fatal(err)
	}

	inserted, err := application.InsertBookChapter(ctx, created.ProjectID, book.ManuscriptInsertOptions{
		Kind: book.ManuscriptItemChapter, Title: "插章", AnchorPath: "chapters/ch00002-第2章-相遇.md", Position: book.InsertBefore,
		Labels: book.OrdinalLabels{
			Chapter: func(order int) string { return fmt.Sprintf("第%d章", order) },
			Section: func(order int) string { return fmt.Sprintf("第%d节", order) },
		},
	}, "Before inserting chapter")
	if err != nil || inserted.BackupID == "" || inserted.CreatedPath != "chapters/ch00002-第2章-插章.md" || len(inserted.Renames) != 1 {
		t.Fatalf("inserted=%+v err=%v", inserted, err)
	}
	if _, summary, err := application.ProjectBook().Summary(ctx, created.ProjectID); err != nil || len(summary.Chapters) != 3 || summary.Chapters[2].Path != "chapters/ch00003-第3章-相遇.md" || !summary.Chapters[2].Confirmed {
		t.Fatalf("summary=%+v err=%v", summary.Chapters, err)
	}
	if _, err := application.DeleteBookChapter(ctx, created.ProjectID, "chapters/ch00002-第2章-插章.md", false, "Before delete"); err != nil {
		t.Fatal(err)
	}
	preview, _, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, "", "Before renumber")
	if err != nil || len(preview.Renames) != 1 || preview.Renames[0].To != "chapters/ch00002-第2章-相遇.md" {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	if err := files.WriteFile("chapters/ch00003-第3章-相遇.md", "# 第3章 相遇\n\n乙改。\n"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, preview.Revision, "Before renumber"); !errors.Is(err, book.ErrRenumberConflict) {
		t.Fatalf("expected ErrRenumberConflict, got %v", err)
	}
	fresh, _, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, "", "Before renumber")
	if err != nil {
		t.Fatal(err)
	}
	if _, backupID, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, fresh.Revision, "Before renumber"); err != nil || backupID == "" {
		t.Fatalf("apply err=%v backupID=%q", err, backupID)
	}
	if body, err := files.ReadFile("chapters/ch00002-第2章-相遇.md"); err != nil || body != "# 第2章 相遇\n\n乙改。\n" {
		t.Fatalf("body=%q err=%v", body, err)
	}
	if _, err := application.RestoreProjectVersion(ctx, created.ProjectID, inserted.BackupID, nil); err != nil {
		t.Fatal(err)
	}
	if restored, err := files.ReadFile("chapters/ch00002-第2章-相遇.md"); err != nil || restored != "# 第2章 相遇\n\n乙。\n" {
		t.Fatalf("restored=%q err=%v", restored, err)
	}
}

func TestBookStructureRejectsStalePreviewAndRestoresWholeBook(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	application, err := New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	created, err := application.CreateBook(ctx, root, "Structure Book", "", "", book.StructureVolumes)
	if err != nil {
		t.Fatal(err)
	}
	files := book.NewService(created.Workspace)
	path := "chapters/v00001-Volume/ch00001-Chapter.md"
	if err := files.Create(path, "file", "Original prose"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(created.Workspace, "chapters/v00002-Empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := files.SetChapterConfirmed(path, true); err != nil {
		t.Fatal(err)
	}
	titles := book.StructureTitles{Volume: "Volume 1", Section: "Section 1"}
	preview, err := application.BookStructure(ctx, created.ProjectID, book.StructureSections, "", titles, "Before chapter structure change")
	if err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(path, "Edited prose"); err != nil {
		t.Fatal(err)
	}
	if _, err := application.BookStructure(ctx, created.ProjectID, book.StructureSections, preview.Revision, titles, "Before chapter structure change"); !errors.Is(err, book.ErrStructureConflict) {
		t.Fatalf("stale preview error=%v", err)
	}
	if preview, err = application.BookStructure(ctx, created.ProjectID, book.StructureSections, "", titles, "Before chapter structure change"); err != nil {
		t.Fatal(err)
	}
	if _, err := application.BookStructure(ctx, created.ProjectID, book.StructureSections, preview.Revision, titles, "Before chapter structure change"); err != nil {
		t.Fatal(err)
	}
	history, err := application.ProjectFiles().VersionHistory(created.ProjectID, 10)
	if err != nil {
		t.Fatal(err)
	}
	backup := ""
	for _, v := range history {
		if v.Message == "Before chapter structure change" {
			backup = v.ID
			break
		}
	}
	if backup == "" {
		t.Fatal("missing explicit structure backup")
	}
	if _, err := application.RestoreProjectVersion(ctx, created.ProjectID, backup, nil); err != nil {
		t.Fatal(err)
	}
	if summary, err := files.Summary(); err != nil || summary.Structure != book.StructureVolumes || len(summary.Chapters) != 1 || summary.Chapters[0].Path != path || !summary.Chapters[0].Confirmed || len(summary.Manuscript) != 2 || len(summary.Manuscript[1].Children) != 0 {
		t.Fatalf("restored summary=%+v err=%v", summary, err)
	}
	if content, err := files.ReadFile(path); err != nil || content != "Edited prose" {
		t.Fatalf("restored content=%q err=%v", content, err)
	}
}

func TestPortableApprovalRulesUseProjectIDForManagedProjects(t *testing.T) {
	t.Parallel()
	dataRoot, externalRoot := t.TempDir(), t.TempDir()
	managedRoot := filepath.Join(dataRoot, "projects", "Portable Book")
	if err := os.MkdirAll(managedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	registry := projectdomain.NewRegistry(dataRoot)
	managed, err := registry.Add(managedRoot, projectdomain.TypeBook, "Portable Book")
	if err != nil {
		t.Fatal(err)
	}
	external, err := registry.Add(externalRoot, projectdomain.TypeBook, "External Book")
	if err != nil {
		t.Fatal(err)
	}
	records, err := registry.List(true)
	if err != nil {
		t.Fatal(err)
	}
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
	record, err := registry.Add(workspace, projectdomain.TypeGeneral, "Archive test")
	if err != nil {
		t.Fatal(err)
	}
	layout, err := registry.EnsureStore(record)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(workspace, "draft.md"), filepath.Join(layout.StoreRoot, "preserved.jsonl")}
	for _, p := range paths {
		if err := os.WriteFile(p, []byte("preserved"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	application := &App{cfg: &config.Config{NovaDir: root}, projectRegistry: registry}
	t.Cleanup(application.Close)
	operation, err := application.AcquireProjectOperation(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Release()
	done := make(chan error, 1)
	runAppErrorTestGoroutine(done, "archive Project", func() error {
		_, err := application.ArchiveProject(context.Background(), record.ID)
		return err
	})
	select {
	case <-operation.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("archive did not cancel Project read")
	}
	if _, err := application.ProjectVersionStatus(operation.Context(), record.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("version read after archive began = %v", err)
	}
	operation.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("archive did not finish after canceled read exited")
	}
	if record, err = registry.Get(record.ID); err != nil || record.ArchivedAt == nil {
		t.Fatalf("Project not archived: %#v %v", record, err)
	}
	for _, p := range paths {
		if data, err := os.ReadFile(p); err != nil || string(data) != "preserved" {
			t.Fatalf("archive changed user data: %q %v", data, err)
		}
	}
}

func TestInactiveProjectsUntouchedByStartupAndSkillScan(t *testing.T) {
	t.Run("skill_scan", func(t *testing.T) {
		data, workspace := t.TempDir(), t.TempDir()
		registry := projectdomain.NewRegistry(data)
		record, err := registry.Add(workspace, projectdomain.TypeGeneral, "Inactive project")
		if err != nil {
			t.Fatal(err)
		}
		layout, err := registry.Layout(record)
		if err != nil {
			t.Fatal(err)
		}
		legacy := filepath.Join(workspace, ".nova", "skills", "legacy", skills.SkillFileName)
		content := skills.DefaultContent("legacy", "Local Skill")
		if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacy, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		application := &App{cfg: &config.Config{DenovaDir: data}, projectRegistry: registry}
		application.ResourceExchange().UpdateDue(context.Background(), time.Now(), application.ApplyResourcePlan)
		for _, p := range []string{filepath.Join(workspace, "skills"), layout.StoreRoot} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("background scan created %s: %v", p, err)
			}
		}
		if got, err := os.ReadFile(legacy); err != nil || string(got) != content {
			t.Fatalf("background scan changed legacy content: %v", err)
		}
	})

	t.Run("startup_lazy_project", func(t *testing.T) {
		root := t.TempDir()
		workspace := filepath.Join(root, "projects", "Unused")
		if err := os.MkdirAll(filepath.Join(workspace, "history"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workspace, "history", "CON.txt"), []byte("retained"), 0o600); err != nil {
			t.Fatal(err)
		}
		registry := projectdomain.NewRegistry(root)
		record, err := registry.Add(workspace, projectdomain.TypeBook, "Unused")
		if err != nil {
			t.Fatal(err)
		}
		layout, err := registry.Layout(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(layout.StoreRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		receipt := filepath.Join(layout.StoreRoot, "migration.json")
		if err := os.WriteFile(receipt, []byte("unreadable migration receipt"), 0o600); err != nil {
			t.Fatal(err)
		}
		application, err := New(context.Background(), &config.Config{DenovaDir: root, OpenAIModel: "test-model"})
		if err != nil {
			t.Fatalf("unused Project blocked startup: %v", err)
		}
		application.Close()
		if raw, err := os.ReadFile(receipt); err != nil || string(raw) != "unreadable migration receipt" {
			t.Fatalf("startup modified unused Project Store: %q %v", raw, err)
		}
		if _, _, err := registry.Resolve(record.ID, true); err == nil {
			t.Fatal("using the Project did not validate its migration receipt")
		}
	})
}

func TestUpdateRestartWaitsForWorkAndFencesAdmission(t *testing.T) {
	ctx := context.Background()
	a := &App{cfg: &config.Config{NovaDir: t.TempDir()}, workspace: t.TempDir()}
	a.ensureServices()
	background, err := a.acquireRootOperation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer background.Release()
	image, err := a.acquireWorkspaceOperation(ctx, a.workspace, true)
	if err != nil {
		t.Fatal(err)
	}
	fence := func() (bool, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.fenceIdleUpdateLocked(ctx)
	}
	if ready, err := fence(); err != nil || ready {
		t.Fatalf("restarted during image operation: %v %v", ready, err)
	}
	image.Release()
	task, err := apptask.NewDeferred(func(task *apptask.Task) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.registerWorkspaceTaskLocked(task, a.workspace, true)
	})
	if err != nil {
		t.Fatal(err)
	}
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
	if _, err := apptask.NewDeferred(func(task *apptask.Task) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.registerWorkspaceTaskLocked(task, a.workspace, true)
	}); err == nil {
		t.Fatal("Task slipped past restart fence")
	}
	if _, err := a.applyUpdateNow(ctx, "missing"); err == nil {
		t.Fatal("applied without a transaction")
	}
	op, err := a.acquireWorkspaceOperation(ctx, a.workspace, true)
	if err != nil {
		t.Fatalf("failed update stranded admission: %v", err)
	}
	op.Release()
}
