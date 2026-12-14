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
	workspace := filepath.Join(root, "books", "my-novel")
	stateRoot := filepath.Join(root, "stores", "proj-1")
	store := NewProjectStore(root, "proj-1", workspace, stateRoot)

	created, err := store.Create(TaskDefinition{
		Scope:           ScopeWorkspace,
		Target:          ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled:         true,
		Name:            "Batch review",
		Template:        TemplateReview,
		Prompt:          "Check continuity",
		SessionStrategy: SessionStrategyPerTask,
		Triggers: []TriggerDefinition{{
			ID:               "batch_1",
			Type:             TriggerTypeChapterBatch,
			Enabled:          true,
			ChapterBatchSize: 5,
		}},
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if created.CatalogID != "proj-1:"+created.ID {
		t.Fatalf("unexpected catalog id: %q", created.CatalogID)
	}

	wm := TriggerWatermark{
		LastCheckedAt:    time.Now().UTC(),
		LastChapterBatch: 2,
		LastBatchPaths:   []string{"chapters/ch00006.md"},
	}
	if err := store.UpdateWatermark(created.CatalogID, "batch_1", wm); err != nil {
		t.Fatalf("UpdateWatermark failed: %v", err)
	}

	updated, err := store.Update(created.CatalogID, Task{
		Enabled: true,
		Name:    "Batch review v2",
		Prompt:  "Check continuity carefully",
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if updated.TriggerWatermarks["batch_1"].LastChapterBatch != 2 {
		t.Fatalf("Update overwrote trigger watermark: %+v", updated.TriggerWatermarks)
	}

	// Verify portability: host workspace path must not appear in persisted JSON.
	raw, err := os.ReadFile(filepath.Join(stateRoot, "automations", "tasks.json"))
	if err != nil {
		t.Fatalf("read tasks.json: %v", err)
	}
	if strings.Contains(string(raw), workspace) {
		t.Fatalf("tasks.json leaked host workspace path %q:\n%s", workspace, raw)
	}

	// Delete succeeds immediately even when runs exist.
	if err := store.AppendRun(created.CatalogID, RunRecord{
		ID:        "run-1",
		TaskID:    created.ID,
		Trigger:   TriggerManual,
		Status:    RunStatusFailed,
		Error:     "model missing",
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("AppendRun failed: %v", err)
	}
	if err := store.Delete(created.CatalogID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	remaining, err := store.List()
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected empty task list after delete, got %+v err=%v", remaining, err)
	}
}

func TestMigrateV090BackupsConvergesPendingRunsAndCleansObsoleteFiles(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "books", "legacy-book")
	stateRoot := filepath.Join(root, "stores", "proj-legacy")
	autoDir := filepath.Join(stateRoot, "automations")
	for _, dir := range []string{
		autoDir,
		filepath.Join(autoDir, "runs"),
		filepath.Join(autoDir, "run-obligations"),
		filepath.Join(autoDir, ".run-leases"),
		filepath.Join(autoDir, ".trigger-leases"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	v090Tasks := `{
  "tasks": [
    {
      "id": "auto-active",
      "scope": "workspace",
      "target": {"kind": "workspace", "project_id": "proj-legacy", "workspace": "/old/host/path"},
      "enabled": true,
      "name": "Active task",
      "template": "custom_prompt",
      "prompt": "Check chapters",
      "session_strategy": "per_run",
      "schedule": {"kind": "daily", "hour": 9, "minute": 0},
      "triggers": [{"id": "t1", "type": "schedule", "enabled": true, "schedule": {"kind": "daily", "hour": 9, "minute": 0}}],
      "trigger_state": {
        "t1": {
          "last_checked_at": "2026-12-01T09:00:00Z",
          "last_matched_at": "2026-12-01T09:00:00Z",
          "evaluation": {"id": "stuck", "status": "claimed"}
        }
      }
    },
    {
      "id": "auto-archived",
      "scope": "workspace",
      "target": {"kind": "workspace", "project_id": "proj-legacy"},
      "enabled": false,
      "name": "Deleted tombstone",
      "template": "custom_prompt",
      "prompt": "Gone",
      "archived_at": "2026-12-02T00:00:00Z"
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(autoDir, "tasks.json"), []byte(v090Tasks), 0o644); err != nil {
		t.Fatal(err)
	}
	stuckPending := `{
  "version": 1,
  "revision": 2,
  "task_catalog_id": "proj-legacy:auto-active",
  "run": {
    "id": "run-stuck",
    "task_id": "auto-active",
    "delivery_status": "pending",
    "trigger": "schedule",
    "started_at": "2026-12-03T09:00:00Z"
  }
}`
	if err := os.WriteFile(filepath.Join(autoDir, "run-obligations", "stuck.json"), []byte(stuckPending), 0o644); err != nil {
		t.Fatal(err)
	}
	acceptedRun := `{
  "version": 1,
  "revision": 3,
  "task_catalog_id": "proj-legacy:auto-active",
  "run": {
    "id": "run-ok",
    "task_id": "auto-active",
    "delivery_status": "accepted",
    "root_runtime_command_id": "cmd-1",
    "session_id": "automation-run-ok",
    "turn_id": "cmd-1",
    "trigger": "manual",
    "started_at": "2026-12-02T09:00:00Z"
  }
}`
	if err := os.WriteFile(filepath.Join(autoDir, "runs", "ok.json"), []byte(acceptedRun), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyInbox := `{"items":[{"id":"inb-1","task_id":"auto-active","trigger_id":"t1","status":"confirmed","action_policy":"confirm","title":"Notice","summary":"Done","created_at":"2026-12-03T09:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(autoDir, "inbox.json"), []byte(legacyInbox), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewProjectStore(root, "proj-legacy", workspace, stateRoot)
	tasks, err := store.List()
	if err != nil {
		t.Fatalf("List with migration failed: %v", err)
	}
	if len(tasks) != 1 || tasks[0].ID != "auto-active" {
		t.Fatalf("expected only active task after dropping tombstone, got %+v", tasks)
	}
	if len(tasks[0].RecentRuns) != 2 {
		t.Fatalf("expected 2 migrated runs, got %+v", tasks[0].RecentRuns)
	}
	// Newest run is run-stuck, converged to failed.
	if tasks[0].RecentRuns[0].ID != "run-stuck" || tasks[0].RecentRuns[0].Status != RunStatusFailed {
		t.Fatalf("expected stuck pending run to converge to failed, got %+v", tasks[0].RecentRuns[0])
	}
	if tasks[0].RecentRuns[1].ID != "run-ok" || tasks[0].RecentRuns[1].Status != RunStatusAccepted {
		t.Fatalf("expected accepted run preserved, got %+v", tasks[0].RecentRuns[1])
	}
	// Backup created and obsolete directories removed.
	if _, err := os.Stat(filepath.Join(stateRoot, "automations.v0.9.0.bak", "tasks.json")); err != nil {
		t.Fatalf("expected v0.9.0 backup: %v", err)
	}
	for _, gone := range []string{"runs", "run-obligations", ".run-leases", ".trigger-leases"} {
		if _, err := os.Stat(filepath.Join(autoDir, gone)); !os.IsNotExist(err) {
			t.Fatalf("expected obsolete directory %s removed", gone)
		}
	}
	// Migrated task can be deleted immediately.
	if err := store.Delete(tasks[0].CatalogID); err != nil {
		t.Fatalf("Delete after migration failed: %v", err)
	}
}
