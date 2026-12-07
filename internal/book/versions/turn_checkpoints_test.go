package versions

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestTurnCheckpointsLifecycleUndoAndDismiss(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "repository")
	writeFile(t, workspace, "chapters/ch01.md", "line 1\nline 2\n")

	svc := NewService(workspace, repoDir)
	created, err := svc.Create("initial", VersionSourceManual, VersionAutoSettings{})
	if err != nil || created.Version == nil {
		t.Fatalf("initial manual snapshot failed: %#v err=%v", created, err)
	}

	// Clean workspace reuses refs/denova/current as baseline; no-op turn emits nil.
	noopHandle, err := svc.BeginTurnCheckpoint(ctx, "run-noop", "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if noopHandle.BaseCommit != created.Version.ID {
		t.Fatalf("clean baseline = %q, want %q", noopHandle.BaseCommit, created.Version.ID)
	}
	noopEntry, err := svc.FinishTurnCheckpoint(ctx, noopHandle, nil)
	if err != nil || noopEntry != nil {
		t.Fatalf("expected nil entry for no-op turn, got %#v err=%v", noopEntry, err)
	}

	// Changed turn records precomputed additions/deletions, range diff, dismiss, and UndoTurn.
	handle, err := svc.BeginTurnCheckpoint(ctx, "run-edit", "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, workspace, "chapters/ch01.md", "line 1\nline 2 revised\nline 3\n")
	writeFile(t, workspace, "chapters/ch02.md", "new chapter\n")

	entry, err := svc.FinishTurnCheckpoint(ctx, handle, []string{"chapters/ch01.md"})
	if err != nil || entry == nil {
		t.Fatalf("finish turn checkpoint = %#v err=%v", entry, err)
	}
	if entry.Source != VersionSourceTurn || entry.RunID != "run-edit" || len(entry.Files) != 2 {
		t.Fatalf("unexpected turn entry = %#v", entry)
	}
	if len(entry.AgentTouchedPaths) != 1 || entry.AgentTouchedPaths[0] != "chapters/ch01.md" {
		t.Fatalf("agent_touched_paths = %#v", entry.AgentTouchedPaths)
	}

	// Range diff between base and turn checkpoint.
	rangeDiff, err := svc.Diff(entry.ID, VersionDiffOptions{
		Comparison: VersionDiffComparisonRange,
		BaseID:     entry.BaseID,
		Paths:      []string{"chapters/ch01.md"},
	})
	if err != nil || len(rangeDiff.Files) != 1 || rangeDiff.Files[0].Additions != 2 || rangeDiff.Files[0].Deletions != 1 {
		t.Fatalf("unexpected range diff = %#v err=%v", rangeDiff, err)
	}

	dismissed, err := svc.DismissSnapshot("run-edit")
	if err != nil || !dismissed.Dismissed {
		t.Fatalf("dismiss snapshot = %#v err=%v", dismissed, err)
	}

	// Subsequent user edit before UndoTurn triggers automatic rollback_backup.
	writeFile(t, workspace, "chapters/ch01.md", "dirty before undo\n")
	restoreRes, err := svc.UndoTurn("run-edit", nil, VersionAutoSettings{})
	if err != nil {
		t.Fatalf("UndoTurn failed: %v", err)
	}
	if restoreRes.BackupVersion == nil || restoreRes.BackupVersion.Source != VersionSourceRollbackBackup {
		t.Fatalf("expected rollback_backup on dirty UndoTurn, got %#v", restoreRes)
	}
	if got := readFile(t, workspace, "chapters/ch01.md"); got != "line 1\nline 2\n" {
		t.Fatalf("ch01 after UndoTurn = %q", got)
	}
	if _, err := os.Stat(filepath.Join(workspace, "chapters", "ch02.md")); !os.IsNotExist(err) {
		t.Fatalf("added file ch02.md was not removed by UndoTurn: %v", err)
	}
}

func TestSnapshotExcludesDefaultIgnoredDirsGitignoreAndOversizedFiles(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "repository")
	writeFile(t, workspace, ".gitignore", "*.tmp\nignored-dir/\n")
	writeFile(t, workspace, "keep.md", "keep\n")
	writeFile(t, workspace, "skip.tmp", "ignored\n")
	writeFile(t, workspace, "ignored-dir/a.txt", "ignored\n")
	writeFile(t, workspace, "node_modules/pkg/index.js", "ignored\n")
	if err := os.WriteFile(filepath.Join(workspace, "huge.bin"), bytes.Repeat([]byte("a"), MaxVersionFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(workspace, repoDir)
	status, err := svc.Status(ctx, VersionAutoSettings{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, change := range status.Changes {
		seen[change.Path] = true
	}
	if !seen["keep.md"] || !seen[".gitignore"] {
		t.Fatalf("expected keep.md and .gitignore in status, got %#v", status.Changes)
	}
	for _, excluded := range []string{"skip.tmp", "ignored-dir/a.txt", "node_modules/pkg/index.js", "huge.bin"} {
		if seen[excluded] {
			t.Fatalf("expected %q to be excluded from snapshot status, got %#v", excluded, status.Changes)
		}
	}
}

func TestHistoryRetentionPreservesManualSnapshotsAndPrunesLooseObjects(t *testing.T) {
	workspace := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "repository")
	svc := NewService(workspace, repoDir)

	writeFile(t, workspace, "story.md", "manual-0\n")
	manual, err := svc.Create("keep manual", VersionSourceManual, VersionAutoSettings{Retention: 2})
	if err != nil || manual.Version == nil {
		t.Fatalf("manual create failed: %v", err)
	}

	for i := 1; i <= 5; i++ {
		writeFile(t, workspace, "story.md", fmt.Sprintf("auto-content-unique-%d\n", i))
		if _, err := svc.Create(fmt.Sprintf("auto-%d", i), VersionSourceTimer, VersionAutoSettings{Retention: 2}); err != nil {
			t.Fatalf("auto-%d failed: %v", i, err)
		}
	}

	history, err := svc.History(50)
	if err != nil {
		t.Fatal(err)
	}
	manualCount, autoCount := 0, 0
	for _, entry := range history {
		if entry.Source == VersionSourceManual {
			manualCount++
		} else {
			autoCount++
		}
	}
	if manualCount != 1 {
		t.Fatalf("manual snapshot was pruned: %#v", history)
	}
	if autoCount != 2 {
		t.Fatalf("auto snapshots = %d, want 2 (history=%#v)", autoCount, history)
	}
	// Verify loose object count stays bounded after GC (3 commits + 3 trees + 3 blobs = 9 objects).
	looseCount := countLooseObjects(t, repoDir)
	if looseCount > 12 {
		t.Fatalf("expected unreachable loose objects to be pruned, got %d", looseCount)
	}
}

func countLooseObjects(t *testing.T, repoDir string) int {
	t.Helper()
	objectsDir := filepath.Join(repoDir, "objects")
	dirs, err := os.ReadDir(objectsDir)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, d := range dirs {
		if !d.IsDir() || len(d.Name()) != 2 {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(objectsDir, d.Name()))
		if err != nil {
			t.Fatal(err)
		}
		total += len(entries)
	}
	return total
}
