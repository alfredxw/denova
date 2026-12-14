package automation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreCRUDPreservesWatermarksAndOmitsWorkspaceOnDisk(t *testing.T) {
	root := t.TempDir()
	workspace, stateRoot := filepath.Join(root, "books", "my-novel"), filepath.Join(root, "stores", "proj-1")
	store := NewProjectStore(root, "proj-1", workspace, stateRoot)

	created, err := store.Create(TaskDefinition{
		Scope: ScopeWorkspace, Target: ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled: true, Name: "Batch review", Template: TemplateReview, Prompt: "Check continuity",
		SessionStrategy: SessionStrategyPerTask,
		Triggers:        []TriggerDefinition{{ID: "batch_1", Type: TriggerTypeChapterBatch, Enabled: true, ChapterBatchSize: 5}},
	})
	if err != nil || created.CatalogID != "proj-1:"+created.ID {
		t.Fatalf("Create failed: task=%+v err=%v", created, err)
	}
	if err := store.UpdateWatermark(created.CatalogID, "batch_1", TriggerWatermark{
		LastCheckedAt: time.Now().UTC(), LastChapterBatch: 2, LastBatchPaths: []string{"chapters/ch00006.md"},
	}); err != nil {
		t.Fatalf("UpdateWatermark failed: %v", err)
	}
	updated, err := store.Update(created.CatalogID, Task{Enabled: true, Name: "Batch review v2", Prompt: "Check continuity carefully"})
	if err != nil || updated.TriggerWatermarks["batch_1"].LastChapterBatch != 2 {
		t.Fatalf("Update failed or overwrote watermark: %+v err=%v", updated.TriggerWatermarks, err)
	}
	raw, err := os.ReadFile(filepath.Join(stateRoot, "automations", "tasks.json"))
	if err != nil || strings.Contains(string(raw), workspace) {
		t.Fatalf("tasks.json read failed or leaked host path %q: err=%v", workspace, err)
	}
	if err := store.AppendRun(created.CatalogID, RunRecord{
		ID: "run-1", TaskID: created.ID, Trigger: TriggerManual, Status: RunStatusFailed, Error: "model missing", StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("AppendRun failed: %v", err)
	}
	if err := store.Delete(created.CatalogID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if remaining, err := store.List(); err != nil || len(remaining) != 0 {
		t.Fatalf("expected empty task list after delete, got %+v err=%v", remaining, err)
	}
}

func TestMigrateV090BackupsConvergesPendingRunsAndCleansObsoleteFiles(t *testing.T) {
	root := t.TempDir()
	workspace, stateRoot := filepath.Join(root, "books", "legacy-book"), filepath.Join(root, "stores", "proj-legacy")
	autoDir := filepath.Join(stateRoot, "automations")
	for _, sub := range []string{"", "runs", "run-obligations", ".run-leases", ".trigger-leases"} {
		if err := os.MkdirAll(filepath.Join(autoDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"tasks.json": `{"tasks":[
			{"id":"auto-active","scope":"workspace","target":{"kind":"workspace","project_id":"proj-legacy","workspace":"/old/host/path"},"enabled":true,"name":"Active task","template":"custom_prompt","prompt":"Check chapters","session_strategy":"per_run","schedule":{"kind":"daily","hour":9,"minute":0},"triggers":[{"id":"t1","type":"schedule","enabled":true,"schedule":{"kind":"daily","hour":9,"minute":0}}],"trigger_state":{"t1":{"last_checked_at":"2026-12-01T09:00:00Z","last_matched_at":"2026-12-01T09:00:00Z","evaluation":{"id":"stuck","status":"claimed"}}}},
			{"id":"auto-archived","scope":"workspace","target":{"kind":"workspace","project_id":"proj-legacy"},"enabled":false,"name":"Deleted tombstone","template":"custom_prompt","prompt":"Gone","archived_at":"2026-12-02T00:00:00Z"}
		]}`,
		"run-obligations/stuck.json": `{"version":1,"revision":2,"task_catalog_id":"proj-legacy:auto-active","run":{"id":"run-stuck","task_id":"auto-active","delivery_status":"pending","trigger":"schedule","started_at":"2026-12-03T09:00:00Z"}}`,
		"runs/ok.json":               `{"version":1,"revision":3,"task_catalog_id":"proj-legacy:auto-active","run":{"id":"run-ok","task_id":"auto-active","delivery_status":"accepted","root_runtime_command_id":"cmd-1","session_id":"automation-run-ok","turn_id":"cmd-1","trigger":"manual","started_at":"2026-12-02T09:00:00Z"}}`,
		"inbox.json":                 `{"items":[{"id":"inb-1","task_id":"auto-active","trigger_id":"t1","status":"confirmed","action_policy":"confirm","title":"Notice","summary":"Done","created_at":"2026-12-03T09:00:00Z"}]}`,
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(autoDir, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	store := NewProjectStore(root, "proj-legacy", workspace, stateRoot)
	tasks, err := store.List()
	if err != nil || len(tasks) != 1 || tasks[0].ID != "auto-active" || len(tasks[0].RecentRuns) != 2 {
		t.Fatalf("unexpected migrated tasks: %+v err=%v", tasks, err)
	}
	if tasks[0].RecentRuns[0].ID != "run-stuck" || tasks[0].RecentRuns[0].Status != RunStatusFailed ||
		tasks[0].RecentRuns[1].ID != "run-ok" || tasks[0].RecentRuns[1].Status != RunStatusAccepted {
		t.Fatalf("unexpected migrated runs: %+v", tasks[0].RecentRuns)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "automations.v0.9.0.bak", "tasks.json")); err != nil {
		t.Fatalf("expected v0.9.0 backup: %v", err)
	}
	for _, gone := range []string{"runs", "run-obligations", ".run-leases", ".trigger-leases"} {
		if _, err := os.Stat(filepath.Join(autoDir, gone)); !os.IsNotExist(err) {
			t.Fatalf("expected obsolete directory %s removed", gone)
		}
	}
	if err := store.Delete(tasks[0].CatalogID); err != nil {
		t.Fatalf("Delete after migration failed: %v", err)
	}
}

func TestBuildRunUserMessage(t *testing.T) {
	msg := BuildRunUserMessage(
		Task{Name: "Daily Review", Target: ExecutionTarget{Kind: TargetKindWorkspace}, Prompt: "Review the newly added chapter."},
		RunRecord{Trigger: TriggerChapterBatch, TriggerEvidence: []TriggerEvidence{{Source: "chapter_batch", Title: "Chapter 3", Ref: "chapters/ch03.md", Snippet: "Opening scene"}}},
	)
	for _, want := range []string{"Task name: Daily Review", "Trigger source: " + TriggerChapterBatch, "[chapter_batch] Chapter 3 — chapters/ch03.md", "Review the newly added chapter.", "Use available tools to read the workspace files, lore, and state required by the task"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message missing %q:\n%s", want, msg)
		}
	}
	fallback := BuildRunUserMessage(Task{Name: "Scheduled Task", Target: ExecutionTarget{Kind: TargetKindWorkspace}}, RunRecord{Trigger: TriggerSchedule})
	if !strings.Contains(fallback, GenericTaskPrompt) {
		t.Fatalf("empty prompt should fall back to GenericTaskPrompt:\n%s", fallback)
	}
}
