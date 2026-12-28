package versions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"denova/internal/assetstore"
	"denova/internal/book/lore"
	"denova/internal/localfs"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func TestAutoVersionSchedulingDebounceAndInterval(t *testing.T) {
	settings := DefaultAutoSettings()
	if !settings.TimedEnabled || settings.TimedIntervalMinutes != 10 {
		t.Fatalf("unexpected defaults: %+v", settings)
	}
	dir := t.TempDir()
	svc := newVersionTestService(t, dir)
	svc.autoVersionIdleDelay = time.Hour
	t.Cleanup(svc.Close)

	writeFile(t, dir, "chapters/ch0001.md", "v1")
	svc.ScheduleAutoVersion(settings)
	svc.autoMu.Lock()
	staleGen := svc.autoGeneration
	svc.autoMu.Unlock()
	writeFile(t, dir, "chapters/ch0001.md", "v2")
	svc.ScheduleAutoVersion(settings)
	svc.autoMu.Lock()
	curGen := svc.autoGeneration
	svc.stopAutoTimerLocked()
	svc.autoMu.Unlock()

	svc.runScheduledAutoVersion(staleGen)
	if h := must(svc.History(10))(t); len(h) != 0 {
		t.Fatalf("stale generation created version: %#v", h)
	}
	svc.runScheduledAutoVersion(curGen)
	if h := must(svc.History(10))(t); len(h) != 1 || h[0].Source != VersionSourceTimer {
		t.Fatalf("expected 1 timer version: %#v", h)
	}
	settings.TimedIntervalMinutes = 20
	writeFile(t, dir, "chapters/ch0001.md", "v3")
	if res := must(svc.MaybeCreateTimed(settings))(t); !res.Skipped || res.RetryAfter < 19*time.Minute {
		t.Fatalf("minimum interval ignored: %#v", res)
	}

	dir2 := t.TempDir()
	svc2 := newVersionTestService(t, dir2)
	svc2.autoVersionIdleDelay = 30 * time.Millisecond
	t.Cleanup(svc2.Close)
	writeFile(t, dir2, "chapters/ch0001.md", "disabled")
	svc2.ScheduleAutoVersion(DefaultAutoSettings())
	off := DefaultAutoSettings()
	off.TimedEnabled = false
	svc2.ConfigureAutoVersion(off)
	time.Sleep(60 * time.Millisecond)
	if h := must(svc2.History(10))(t); len(h) != 0 {
		t.Fatalf("disabled auto created history: %#v", h)
	}
}

func TestVersionCreateDiffRestoreBackupAndExcludedJournals(t *testing.T) {
	dir, settings := t.TempDir(), DefaultAutoSettings()
	svc := newVersionTestService(t, dir)
	writeFile(t, dir, "chapters/ch0001.md", "first")
	writeFile(t, dir, "setting/progress.md", "p1")
	excluded := []string{
		".nova/runs/run-1.jsonl", ".denova/changes/ledger.jsonl", ".nova/changes/legacy.jsonl",
		".denova/reviews/ledger.jsonl", ".nova/reviews/legacy.jsonl",
		".nova/interactive/stories/story-1.json", ".nova/interactive/memory/book.json",
	}
	for _, p := range excluded {
		writeFile(t, dir, p, "keep-"+p)
	}
	first := must(svc.Create("init", VersionSourceManual, settings))(t)
	if first.Version == nil || len(first.Version.ID) != 40 {
		t.Fatalf("create first: %#v", first)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
		t.Fatal("must not create .git inside workspace")
	}
	files := must(svc.commitFiles(first.Version.ID))(t)
	for _, p := range excluded {
		if _, ok := files[p]; ok {
			t.Fatalf("excluded path committed: %s", p)
		}
	}
	writeFile(t, dir, ".nova/runs/run-2.jsonl", "run2")
	writeFile(t, dir, ".nova/interactive/stories/story-2.json", "s2")
	if st := must(svc.Status(context.Background(), settings))(t); !st.Clean {
		t.Fatalf("excluded writes dirtied status: %#v", st)
	}
	if _, err := svc.Create("clean", VersionSourceManual, settings); !errors.Is(err, ErrVersionClean) {
		t.Fatalf("expected ErrVersionClean, got %v", err)
	}

	writeFile(t, dir, ".gitignore", ".nova\n")
	writeFile(t, dir, ".nova/lore/items.json", "[]")
	writeFile(t, dir, "chapters/ch0001.md", "second")
	writeFile(t, dir, "chapters/ch0002.md", "added")
	_ = os.Remove(filepath.Join(dir, "setting", "progress.md"))
	st := must(svc.Status(context.Background(), settings))(t)
	assertChange(t, st.Changes, "chapters/ch0001.md", "modified")
	assertChange(t, st.Changes, "chapters/ch0002.md", "added")
	assertChange(t, st.Changes, "setting/progress.md", "deleted")
	assertChange(t, st.Changes, ".nova/lore/items.json", "added")

	wsDiff := must(svc.Diff(first.Version.ID, VersionDiffOptions{Path: "chapters/ch0001.md", Comparison: VersionDiffComparisonWorkspace}))(t)
	if !wsDiff.Text || wsDiff.Original != "first" || wsDiff.Modified != "second" {
		t.Fatalf("ws diff: %#v", wsDiff)
	}
	second := must(svc.Create("second", VersionSourceManual, settings))(t)
	pDiff := must(svc.Diff(second.Version.ID, VersionDiffOptions{Comparison: VersionDiffComparisonParent}))(t)
	if pDiff.BaseVersion == nil || pDiff.BaseVersion.ID != first.Version.ID {
		t.Fatalf("parent diff: %#v", pDiff)
	}
	assertVersionFileDiff(t, pDiff.Files, "chapters/ch0001.md", "first", "second", false, false)
	assertVersionFileDiff(t, pDiff.Files, "chapters/ch0002.md", "", "added", true, false)
	assertVersionFileDiff(t, pDiff.Files, "setting/progress.md", "p1", "", false, true)

	writeFile(t, dir, "chapters/ch0001.md", "dirty")
	must(svc.Restore(first.Version.ID, settings))(t)
	if readFile(t, dir, "chapters/ch0001.md") != "first" || readFile(t, dir, "setting/progress.md") != "p1" {
		t.Fatal("restore did not revert files")
	}
	for _, p := range []string{"chapters/ch0002.md", ".nova/lore/items.json"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); !os.IsNotExist(err) {
			t.Fatalf("extra file survived restore: %s", p)
		}
	}
	for _, p := range excluded {
		if readFile(t, dir, p) != "keep-"+p {
			t.Fatalf("excluded file lost across restore: %s", p)
		}
	}
	if clean := must(svc.Status(context.Background(), settings))(t); !clean.Clean || clean.Latest == nil || clean.Latest.ID != first.Version.ID {
		t.Fatalf("not clean at restored head: %#v", clean)
	}
	writeFile(t, dir, "chapters/ch0001.md", "third")
	third := must(svc.Create("third", VersionSourceManual, settings))(t)
	if hist := must(svc.History(10))(t); len(hist) != 4 || hist[0].ID != third.Version.ID || !slices.ContainsFunc(hist, func(e VersionEntry) bool { return e.Source == VersionSourceRollbackBackup }) {
		t.Fatalf("history chain: %#v", hist)
	}
}

func TestSelectiveRestoreSafetySymlinkRollbackAndExcludedHistoricalDiff(t *testing.T) {
	dir, settings := t.TempDir(), DefaultAutoSettings()
	svc := newVersionTestService(t, dir)
	const lorePath = "setting/lore/items.json"
	writeFile(t, dir, ".gitignore", ".nova\n")
	writeFile(t, dir, "a.md", "a1")
	writeFile(t, dir, "zdir/b.md", "b1")
	writeFile(t, dir, lorePath, `{"version":2,"items":[{"id":"hero","name":"old","enabled":true}]}`)
	writeFile(t, dir, ".nova/lore/items.json", `["old"]`)
	writeFile(t, dir, "linked/secret.md", "versioned")
	v1 := must(svc.Create("v1", VersionSourceManual, settings))(t)
	writeFile(t, dir, "a.md", "a2")
	writeFile(t, dir, "extra.md", "extra")
	writeFile(t, dir, lorePath, `{"version":2,"items":[{"id":"hero","name":"new","enabled":true}]}`)
	writeFile(t, dir, ".nova/lore/items.json", `["new"]`)
	v2 := must(svc.Create("v2", VersionSourceManual, settings))(t)

	if _, err := svc.RestorePlan(v1.Version.ID, []string{".denova/interactive/stories/s.json"}, settings); err == nil {
		t.Fatal("accepted excluded restore path")
	}
	res := must(svc.RestoreWithPaths(v1.Version.ID, []string{"a.md", "extra.md", lorePath, ".nova/lore/items.json"}, settings))(t)
	if res.Scope != VersionRestoreScopePaths || res.BackupVersion != nil || readFile(t, dir, "a.md") != "a1" || readFile(t, dir, ".nova/lore/items.json") != `["old"]` || !bytes.Contains([]byte(readFile(t, dir, lorePath)), []byte("old")) {
		t.Fatalf("selective restore mismatch: %#v", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "extra.md")); !os.IsNotExist(err) {
		t.Fatal("extra.md not deleted")
	}
	if st := must(svc.Status(context.Background(), settings))(t); st.Latest == nil || st.Latest.ID != v2.Version.ID {
		t.Fatalf("selective restore moved head: %#v", st)
	}

	writeFile(t, dir, "a.md", "current-a")
	_ = os.RemoveAll(filepath.Join(dir, "zdir"))
	writeFile(t, dir, "zdir", "file-not-dir")
	if _, err := svc.RestoreWithPaths(v1.Version.ID, []string{"a.md", "zdir/b.md"}, settings); err == nil || readFile(t, dir, "a.md") != "current-a" {
		t.Fatal("failed selective restore did not roll back")
	}
	if runtime.GOOS != "windows" {
		_ = os.RemoveAll(filepath.Join(dir, "linked"))
		outside := t.TempDir()
		outFile := filepath.Join(outside, "secret.md")
		_ = os.WriteFile(outFile, []byte("outside"), 0o644)
		_ = os.Symlink(outside, filepath.Join(dir, "linked"))
		if _, err := svc.RestoreWithPaths(v1.Version.ID, []string{"linked/secret.md"}, settings); err == nil {
			t.Fatal("allowed symlink escape")
		}
		if data, _ := os.ReadFile(outFile); string(data) != "outside" {
			t.Fatal("outside file modified")
		}
	}

	d2 := t.TempDir()
	s2 := newVersionTestService(t, d2)
	writeFile(t, d2, "chapter.md", "first")
	c1 := must(s2.Create("first", VersionSourceManual, settings))(t)
	repo := must(s2.openRepo(true))(t)
	wt := must(repo.Worktree())(t)
	for _, p := range []string{"session.jsonl.domain.lock", ".denova/runs/trace.json", "chapter.md", "Cargo.lock"} {
		writeFile(t, d2, p, "second")
		_, _ = wt.Add(p)
	}
	h := must(wt.Commit("hist", &git.CommitOptions{Author: &object.Signature{Name: "T", Email: "t@e", When: time.Now()}}))(t)
	if diff := must(s2.Diff(h.String(), VersionDiffOptions{Comparison: VersionDiffComparisonParent}))(t); diff.BaseVersion.ID != c1.Version.ID || len(diff.Changes) != 2 {
		t.Fatalf("filtered parent diff: %#v", diff)
	}
	if _, err := s2.Diff(h.String(), VersionDiffOptions{Path: ".denova/runs/trace.json", Comparison: VersionDiffComparisonParent}); err == nil {
		t.Fatal("allowed explicit diff of excluded path")
	}
}

func TestLoreMediaRetentionAndRemoteCoverRestore(t *testing.T) {
	ws := t.TempDir()
	svc, store := newVersionTestService(t, ws), lore.NewStore(ws)
	defer svc.Close()
	old := &lore.Image{ImagePath: "assets/lore/old--asset_old.png", MetaPath: "assets/lore/meta.json"}
	_, _ = store.Create(lore.ItemInput{ID: "hero", Name: "Hero", Image: old})
	writeFile(t, ws, old.ImagePath, "old-img")
	writeFile(t, ws, old.MetaPath, `{"version":1,"files":{"old--asset_old.png":{"prompt":"old"}}}`)
	v1 := must(svc.Create("v1", VersionSourceManual, DefaultAutoSettings()))(t)
	asset := lore.Asset{ID: "asset_new", Path: "assets/lore/new--asset_new.wav", MIMEType: "audio/wav", Source: lore.AssetSource{Kind: "upload"}}
	writeFile(t, ws, asset.Path, "new-audio")
	_, _ = store.AttachAsset("hero", asset, lore.MaterialEntry{Description: "ambient"})
	writeFile(t, ws, old.MetaPath, `{"version":1,"files":{"old--asset_old.png":{"prompt":"old"},"new--asset_new.wav":{"request":"new"}}}`)
	writeFile(t, ws, "assets/game/story-one/new.png", "game")
	writeFile(t, ws, assetstore.CoverPath, "cover")
	writeFile(t, ws, "chapters/new.md", "ch")
	must(svc.Create("v2", VersionSourceManual, DefaultAutoSettings()))(t)

	if plan := must(svc.RestorePlan(v1.Version.ID, nil, DefaultAutoSettings()))(t); !slices.Contains(plan.RetainedMedia, asset.Path) {
		t.Fatalf("retained media missing from plan: %+v", plan)
	}
	must(svc.Restore(v1.Version.ID, DefaultAutoSettings()))(t)
	if readFile(t, ws, asset.Path) != "new-audio" || readFile(t, ws, "assets/game/story-one/new.png") != "game" {
		t.Fatal("retained media lost")
	}
	if _, err := os.Stat(filepath.Join(ws, assetstore.CoverPath)); !os.IsNotExist(err) {
		t.Fatal("mutable cover should not be retained")
	}
	if dec := must(assetstore.DecodeMetadata([]byte(readFile(t, ws, old.MetaPath))))(t); len(dec.Files) != 2 {
		t.Fatalf("metadata merge lost entries: %+v", dec)
	}
	_ = os.Remove(filepath.Join(ws, old.ImagePath))
	if selPlan := must(svc.RestorePlan(v1.Version.ID, []string{lore.ItemsRelativePath}, DefaultAutoSettings()))(t); !slices.Contains(selPlan.Paths, old.ImagePath) {
		t.Fatalf("missing lore dependency in plan: %+v", selPlan)
	}
	if must(svc.RestoreWithPaths(v1.Version.ID, []string{lore.ItemsRelativePath}, DefaultAutoSettings()))(t); readFile(t, ws, old.ImagePath) != "old-img" {
		t.Fatal("lore dependency restore failed")
	}

	ws2 := t.TempDir()
	svc2, store2 := newVersionTestService(t, ws2), lore.NewStore(ws2)
	_, _ = store2.Create(lore.ItemInput{ID: "hero", Name: "Hero"})
	it := must(store2.RemoteMaterial(context.Background(), "hero", lore.MaterialMutation{Op: "remote", URL: "https://unreachable.invalid/old.png"}))(t)
	id := it.ResolvedMaterials[0].ID
	_, _ = store2.MutateMaterial("hero", lore.MaterialMutation{Op: "cover", AssetID: id})
	f1 := must(svc2.Create("remote", VersionSourceManual, DefaultAutoSettings()))(t)
	_, _ = store2.RemoteMaterial(context.Background(), "hero", lore.MaterialMutation{Op: "remote", AssetID: id, URL: "https://unreachable.invalid/new.png"})
	if p := must(svc2.RestorePlan(f1.Version.ID, []string{lore.ItemsRelativePath}, DefaultAutoSettings()))(t); len(p.Paths) != 1 {
		t.Fatalf("remote plan: %+v", p)
	}
	must(svc2.RestoreWithPaths(f1.Version.ID, []string{lore.ItemsRelativePath}, DefaultAutoSettings()))(t)
	if restored := must(store2.ReadAny("hero"))(t); restored.Image.ImageURL != "https://unreachable.invalid/old.png" {
		t.Fatalf("remote restore: %+v", restored)
	}
}

func TestStatusLeasesStreamingHashCancellationAndExclusions(t *testing.T) {
	ws := t.TempDir()
	svc := newVersionTestService(t, ws)
	story := "interactive/story/story-main.jsonl"
	visible := []string{"Cargo.lock", story, "notes.jsonl.agent-not-a-lease.lock"}
	for _, p := range visible {
		writeFile(t, ws, p, "content")
	}
	for _, p := range []string{story + ".agent-c9c1a17cf6c77daa95e0933265745903.lock", story + ".domain.lock", story + ".mutation.lock"} {
		writeFile(t, ws, p, "lease")
		rel := must(localfs.AcquireLease(t.Context(), filepath.Join(ws, filepath.FromSlash(p))))(t)
		t.Cleanup(func() { _ = rel() })
	}
	st := must(svc.Status(context.Background(), DefaultAutoSettings()))(t)
	var got []string
	for _, ch := range st.Changes {
		got = append(got, ch.Path)
	}
	if !reflect.DeepEqual(got, visible) {
		t.Fatalf("visible=%v want %v", got, visible)
	}
	must(svc.Create("init", VersionSourceManual, DefaultAutoSettings()))(t)

	p := filepath.Join(ws, "Cargo.lock")
	info, _ := os.Stat(p)
	writeFile(t, ws, "Cargo.lock", "CHANGED")
	_ = os.Chtimes(p, info.ModTime(), info.ModTime())
	if runtime.GOOS != "windows" {
		unreadable := filepath.Join(ws, "new.bin")
		_ = os.WriteFile(unreadable, []byte("x"), 0o000)
		t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })
	}
	assertChange(t, must(svc.Status(context.Background(), DefaultAutoSettings()))(t).Changes, "Cargo.lock", "modified")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Status(ctx, DefaultAutoSettings()); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled: %v", err)
	}
	data := bytes.Repeat([]byte("snap\x00中"), 100)
	if h := must(hashVersionContent(context.Background(), bytes.NewReader(data), int64(len(data)), make([]byte, 32)))(t); h != plumbing.ComputeHash(plumbing.BlobObject, data) {
		t.Fatalf("hash=%s", h)
	}

	ws2 := t.TempDir()
	writeFile(t, ws2, "draft.md", "src")
	_, _ = NewService(ws2, filepath.Join(ws2, ".git")).Create("src", VersionSourceManual, DefaultAutoSettings())
	if st := must(newVersionTestService(t, ws2).Status(context.Background(), DefaultAutoSettings()))(t); st.HasVersions {
		t.Fatalf("imported source git: %#v", st)
	}

	ws3 := t.TempDir()
	writeFile(t, ws3, ".gitignore", "*.tmp\nignored-dir/\n")
	for _, p := range []string{"keep.md", "skip.tmp", "ignored-dir/a.txt", "node_modules/pkg/index.js"} {
		writeFile(t, ws3, p, "x\n")
	}
	_ = os.WriteFile(filepath.Join(ws3, "huge.bin"), bytes.Repeat([]byte("a"), MaxVersionFileBytes+1), 0o644)
	seen := map[string]bool{}
	for _, ch := range must(newVersionTestService(t, ws3).Status(context.Background(), VersionAutoSettings{}))(t).Changes {
		seen[ch.Path] = true
	}
	if !seen["keep.md"] || !seen[".gitignore"] {
		t.Fatalf("missing expected files: %#v", seen)
	}
	for _, ex := range []string{"skip.tmp", "ignored-dir/a.txt", "node_modules/pkg/index.js", "huge.bin"} {
		if seen[ex] {
			t.Fatalf("expected %q excluded", ex)
		}
	}
}

func TestTurnCheckpointsAndHistoryRetention(t *testing.T) {
	ctx, ws := context.Background(), t.TempDir()
	writeFile(t, ws, "chapters/ch01.md", "line 1\nline 2\n")
	svc := newVersionTestService(t, ws)
	created := must(svc.Create("initial", VersionSourceManual, VersionAutoSettings{}))(t)

	noop := must(svc.BeginTurnCheckpoint(ctx, "run-noop", "sess-1"))(t)
	if noop.BaseCommit != created.Version.ID {
		t.Fatalf("clean baseline = %q, want %q", noop.BaseCommit, created.Version.ID)
	}
	if entry := must(svc.FinishTurnCheckpoint(ctx, noop, nil))(t); entry != nil {
		t.Fatalf("expected nil entry for no-op turn, got %#v", entry)
	}

	handle := must(svc.BeginTurnCheckpoint(ctx, "run-edit", "sess-1"))(t)
	writeFile(t, ws, "chapters/ch01.md", "line 1\nline 2 revised\nline 3\n")
	writeFile(t, ws, "chapters/ch02.md", "new chapter\n")
	entry := must(svc.FinishTurnCheckpoint(ctx, handle, []string{"chapters/ch01.md"}))(t)
	if entry == nil || entry.Source != VersionSourceTurn || entry.RunID != "run-edit" || len(entry.Files) != 2 || len(entry.AgentTouchedPaths) != 1 || entry.AgentTouchedPaths[0] != "chapters/ch01.md" {
		t.Fatalf("unexpected turn entry = %#v", entry)
	}
	rangeDiff := must(svc.Diff(entry.ID, VersionDiffOptions{Comparison: VersionDiffComparisonRange, BaseID: entry.BaseID, Paths: []string{"chapters/ch01.md"}}))(t)
	if len(rangeDiff.Files) != 1 || rangeDiff.Files[0].Additions != 2 || rangeDiff.Files[0].Deletions != 1 {
		t.Fatalf("unexpected range diff = %#v", rangeDiff)
	}
	if d := must(svc.DismissSnapshot("run-edit"))(t); !d.Dismissed {
		t.Fatalf("dismiss = %#v", d)
	}
	writeFile(t, ws, "chapters/ch01.md", "dirty before undo\n")
	undo := must(svc.UndoTurn("run-edit", nil, VersionAutoSettings{}))(t)
	if undo.BackupVersion == nil || undo.BackupVersion.Source != VersionSourceRollbackBackup || readFile(t, ws, "chapters/ch01.md") != "line 1\nline 2\n" {
		t.Fatalf("unexpected UndoTurn: %#v", undo)
	}
	if _, err := os.Stat(filepath.Join(ws, "chapters", "ch02.md")); !os.IsNotExist(err) {
		t.Fatalf("added file not removed: %v", err)
	}

	// History retention preserves manual snapshot IDs without rewriting commits,
	// protects recent objects inside the grace window, and prunes expired loose objects.
	ws2, repoDir := t.TempDir(), filepath.Join(t.TempDir(), "repository")
	svc2 := NewService(ws2, repoDir)
	writeFile(t, ws2, "story.md", "manual-0\n")
	manual := must(svc2.Create("keep manual", VersionSourceManual, VersionAutoSettings{Retention: 2}))(t)
	writeFile(t, ws2, "story.md", "auto-1\n")
	a1 := must(svc2.Create("auto-1", VersionSourceTimer, VersionAutoSettings{Retention: 2}))(t)
	writeFile(t, ws2, "story.md", "auto-2\n")
	must(svc2.Create("auto-2", VersionSourceTimer, VersionAutoSettings{Retention: 2}))(t)

	// Dirty workspace restore of the oldest auto snapshot at the retention cap must succeed
	// without deleting the restore target or returning a dead backup ID.
	writeFile(t, ws2, "story.md", "dirty-before-restore\n")
	restored := must(svc2.Restore(a1.Version.ID, VersionAutoSettings{Retention: 2}))(t)
	if readFile(t, ws2, "story.md") != "auto-1\n" {
		t.Fatalf("restore oldest auto failed: %q", readFile(t, ws2, "story.md"))
	}
	if restored.BackupVersion == nil || must(svc2.ReadFileAtVersion(restored.BackupVersion.ID, "story.md"))(t) == nil {
		t.Fatalf("backup version missing or unreadable: %#v", restored.BackupVersion)
	}

	// Default grace window keeps freshly expired loose objects intact until aged out.
	svc2.gcBatchThreshold, svc2.gcCooldown = 1, 0
	for i := 3; i <= 6; i++ {
		writeFile(t, ws2, "story.md", fmt.Sprintf("auto-content-unique-%d\n", i))
		must(svc2.Create(fmt.Sprintf("auto-%d", i), VersionSourceTimer, VersionAutoSettings{Retention: 2}))(t)
	}
	hist2 := must(svc2.History(50))(t)
	manualCount, autoCount := 0, 0
	foundManual := false
	for _, e := range hist2 {
		if e.Source == VersionSourceManual {
			manualCount++
			if e.ID == manual.Version.ID {
				foundManual = true
			}
		} else {
			autoCount++
		}
	}
	if manualCount != 1 || !foundManual || autoCount != 2 {
		t.Fatalf("manual=%d foundOriginalID=%v auto=%d hist=%#v", manualCount, foundManual, autoCount, hist2)
	}
	// Parent diff across pruned auto snapshots falls back cleanly to the nearest surviving snapshot.
	if pDiff := must(svc2.Diff(hist2[1].ID, VersionDiffOptions{Comparison: VersionDiffComparisonParent}))(t); pDiff.BaseVersion == nil || pDiff.BaseVersion.ID != manual.Version.ID {
		t.Fatalf("expected parent diff against surviving manual snapshot %s, got %#v", manual.Version.ID, pDiff.BaseVersion)
	}
	countLoose := func() int {
		n := 0
		for _, d := range must(os.ReadDir(filepath.Join(repoDir, "objects")))(t) {
			if d.IsDir() && len(d.Name()) == 2 {
				n += len(must(os.ReadDir(filepath.Join(repoDir, "objects", d.Name())))(t))
			}
		}
		return n
	}
	if freshLoose := countLoose(); freshLoose <= 12 {
		t.Fatalf("expected grace window to keep fresh unreachable loose objects, got %d", freshLoose)
	}
	// Once past grace window, unreachable loose objects are reclaimed.
	svc2.looseObjectGrace = 0
	writeFile(t, ws2, "story.md", "auto-content-unique-7\n")
	must(svc2.Create("auto-7", VersionSourceTimer, VersionAutoSettings{Retention: 2}))(t)
	if loose := countLoose(); loose > 12 {
		t.Fatalf("loose objects not pruned after grace window: %d", loose)
	}

	// Active dirty turn checkpoint must survive aggressive concurrent retention GC
	// even when RunID is reassigned before FinishTurnCheckpoint.
	writeFile(t, ws2, "story.md", "dirty-turn-base\n")
	inFlight := must(svc2.BeginTurnCheckpoint(ctx, "task-pin-1", "sess-1"))(t)
	inFlight.RunID = "op-reassigned-1"
	for i := 8; i <= 10; i++ {
		writeFile(t, ws2, "story.md", fmt.Sprintf("concurrent-auto-%d\n", i))
		must(svc2.Create(fmt.Sprintf("concurrent-%d", i), VersionSourceTimer, VersionAutoSettings{Retention: 2}))(t)
	}
	writeFile(t, ws2, "story.md", "after-turn-edit\n")
	finished := must(svc2.FinishTurnCheckpoint(ctx, inFlight, []string{"story.md"}))(t)
	if finished == nil || finished.RunID != "op-reassigned-1" || finished.BaseID != inFlight.BaseCommit {
		t.Fatalf("in-flight checkpoint lost during concurrent GC: %#v", finished)
	}
	repo2 := must(svc2.openRepo(false))(t)
	if _, err := repo2.Reference(plumbing.ReferenceName(inFlightRefPrefix+"task-pin-1"), true); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Fatalf("in-flight pin ref not released after finish: %v", err)
	}

	// CancelTurnCheckpoint releases the in-flight pin immediately.
	writeFile(t, ws2, "story.md", "dirty-cancel-base\n")
	canceled := must(svc2.BeginTurnCheckpoint(ctx, "task-cancel-1", "sess-1"))(t)
	if err := svc2.CancelTurnCheckpoint(canceled); err != nil {
		t.Fatalf("cancel turn checkpoint: %v", err)
	}
	if _, err := repo2.Reference(plumbing.ReferenceName(inFlightRefPrefix+"task-cancel-1"), true); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Fatalf("in-flight pin ref not released after cancel: %v", err)
	}
}

func TestLegacyLinearHistoryUpgradePreservesCommitsAndIDs(t *testing.T) {
	ws, repoDir := t.TempDir(), filepath.Join(t.TempDir(), "repository")
	svc := NewService(ws, repoDir)
	svc.looseObjectGrace, svc.gcBatchThreshold, svc.gcCooldown = 0, 1, 0

	// Build a v0.9.0-style linear history chain with only refs/denova/history and refs/denova/current.
	repo := must(svc.openRepo(true))(t)
	writeLegacy := func(content, msg, source string, parent []plumbing.Hash, when time.Time) plumbing.Hash {
		writeFile(t, ws, "chapter.md", content)
		snap := must(svc.scanWorkspace(context.Background(), repo.Storer))(t)
		formatted := must(formatCommitMessage(msg, source, versionCommitMetadata{
			Schema: versionCommitMetadataSchema, FileCount: len(snap.files), TotalBytes: snap.totalBytes, ChangedPaths: []string{"chapter.md"},
		}))(t)
		return must(writeSnapshotCommit(repo, snap, parent, formatted, when))(t)
	}
	t0 := time.Now().Add(-3 * time.Hour).UTC()
	l1 := writeLegacy("legacy-auto-1", "legacy auto", VersionSourceTimer, nil, t0)
	l2 := writeLegacy("legacy-manual-2", "legacy manual", VersionSourceManual, []plumbing.Hash{l1}, t0.Add(time.Minute))
	l3 := writeLegacy("legacy-auto-3", "legacy auto 3", VersionSourceTimer, []plumbing.Hash{l2}, t0.Add(2*time.Minute))
	for _, ref := range []plumbing.ReferenceName{versionHistoryReference, versionCurrentReference} {
		if err := repo.Storer.SetReference(plumbing.NewHashReference(ref, l3)); err != nil {
			t.Fatal(err)
		}
	}

	// Create new snapshots exceeding retention; legacy chain and SHA-1s must remain intact.
	for i := 1; i <= 4; i++ {
		writeFile(t, ws, "chapter.md", fmt.Sprintf("new-auto-%d", i))
		must(svc.Create(fmt.Sprintf("new-auto-%d", i), VersionSourceTimer, VersionAutoSettings{Retention: 2}))(t)
	}
	hist := must(svc.History(20))(t)
	ids := make([]string, 0, len(hist))
	for _, e := range hist {
		ids = append(ids, e.ID)
	}
	for _, want := range []string{l3.String(), l2.String(), l1.String()} {
		if !slices.Contains(ids, want) {
			t.Fatalf("legacy commit %s vanished after upgrade: %v", want, ids)
		}
	}
	if len(hist) != 5 { // 2 retained new auto + 3 preserved legacy commits
		t.Fatalf("unexpected history length %d: %#v", len(hist), hist)
	}
	if diff := must(svc.Diff(l2.String(), VersionDiffOptions{Comparison: VersionDiffComparisonParent}))(t); diff.BaseVersion == nil || diff.BaseVersion.ID != l1.String() {
		t.Fatalf("legacy parent diff broken: %#v", diff.BaseVersion)
	}
	must(svc.Restore(l2.String(), VersionAutoSettings{Retention: 2}))(t)
	if readFile(t, ws, "chapter.md") != "legacy-manual-2" {
		t.Fatalf("restore legacy manual commit failed: %q", readFile(t, ws, "chapter.md"))
	}
}

func TestWorkspaceRestorePreservesUnmanagedOversizedIgnoredAndSymlinks(t *testing.T) {
	ws := t.TempDir()
	// Place the version repository nested inside the workspace to also verify nestedExcludedRel preservation.
	nestedRepo := filepath.Join(ws, ".denova-store", "versions", "repository")
	svc := NewService(ws, nestedRepo)
	defer svc.Close()
	settings := DefaultAutoSettings()

	writeFile(t, ws, ".gitignore", ".env\nignored-dir/\n.vscode/\n")
	writeFile(t, ws, "chapters/ch01.md", "v1-chapter")
	writeFile(t, ws, "setting/progress.md", "v1-progress")
	v1 := must(svc.Create("v1", VersionSourceManual, settings))(t)

	// Add unmanaged files that are explicitly excluded from version snapshots and pre-restore backups:
	// 1) valid 16-64 MiB lore media, 2) >16 MiB interactive story JSONL, 3) .gitignore files/dirs,
	// 4) defaultIgnoredDirs, 5) protected excluded dirs, 6) symlinks, 7) nested version repository.
	oversizedMedia := filepath.Join(ws, "assets/lore/ambient-20mb.wav")
	if err := os.MkdirAll(filepath.Dir(oversizedMedia), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oversizedMedia, bytes.Repeat([]byte("M"), MaxVersionFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	oversizedStory := filepath.Join(ws, "interactive/story/story-long.jsonl")
	if err := os.MkdirAll(filepath.Dir(oversizedStory), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oversizedStory, bytes.Repeat([]byte("S"), MaxVersionFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	unmanaged := map[string]string{
		".env":                           "API_KEY=secret",
		"ignored-dir/notes.txt":          "private-note",
		".vscode/settings.json":          `{"editor.tabSize":2}`,
		"node_modules/pkg/index.js":      "module.exports = 1",
		".venv/bin/activate":             "# venv",
		".denova/changes/ledger.jsonl":   `{"id":"c1"}`,
		".denova/reviews/ledger.jsonl":   `{"id":"r1"}`,
		".denova/interactive/state.json": `{"ok":true}`,
		".denova/runs/run-1.jsonl":       `{"run":1}`,
	}
	for rel, content := range unmanaged {
		writeFile(t, ws, rel, content)
	}
	var symlinkPath, symlinkTarget string
	if runtime.GOOS != "windows" {
		outside := t.TempDir()
		symlinkTarget = filepath.Join(outside, "linked.txt")
		if err := os.WriteFile(symlinkTarget, []byte("external-target"), 0o644); err != nil {
			t.Fatal(err)
		}
		symlinkPath = filepath.Join(ws, "ref-link.txt")
		if err := os.Symlink(symlinkTarget, symlinkPath); err != nil {
			t.Fatal(err)
		}
	}

	// Mutate managed files and create a new managed subdirectory to verify managed cleanup works too.
	writeFile(t, ws, "chapters/ch01.md", "v2-chapter")
	writeFile(t, ws, "drafts/temp/extra.md", "remove-me")
	must(svc.Create("v2", VersionSourceManual, settings))(t)
	writeFile(t, ws, "chapters/ch01.md", "dirty-before-restore")

	plan := must(svc.RestorePlan(v1.Version.ID, nil, settings))(t)
	for _, ch := range plan.Changes {
		if ch.Path == ".env" || ch.Path == "assets/lore/ambient-20mb.wav" || ch.Path == "interactive/story/story-long.jsonl" || ch.Path == "node_modules/pkg/index.js" {
			t.Fatalf("unmanaged file leaked into restore plan: %+v", ch)
		}
	}

	res := must(svc.Restore(v1.Version.ID, settings))(t)
	if res.BackupVersion == nil {
		t.Fatal("expected pre-restore backup for dirty workspace")
	}
	if readFile(t, ws, "chapters/ch01.md") != "v1-chapter" || readFile(t, ws, "setting/progress.md") != "v1-progress" {
		t.Fatal("managed files were not restored")
	}
	if _, err := os.Stat(filepath.Join(ws, "drafts/temp/extra.md")); !os.IsNotExist(err) {
		t.Fatal("managed extra file was not removed")
	}
	if _, err := os.Stat(filepath.Join(ws, "drafts")); !os.IsNotExist(err) {
		t.Fatal("empty managed parent directory should have been pruned")
	}
	if info, err := os.Stat(oversizedMedia); err != nil || info.Size() != MaxVersionFileBytes+1 {
		t.Fatalf("oversized lore media lost or altered: info=%v err=%v", info, err)
	}
	if info, err := os.Stat(oversizedStory); err != nil || info.Size() != MaxVersionFileBytes+1 {
		t.Fatalf("oversized interactive story lost or altered: info=%v err=%v", info, err)
	}
	for rel, want := range unmanaged {
		if got := readFile(t, ws, rel); got != want {
			t.Fatalf("unmanaged file %s lost or corrupted: got %q want %q", rel, got, want)
		}
	}
	if symlinkPath != "" {
		if info, err := os.Lstat(symlinkPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("workspace symlink lost across restore: info=%v err=%v", info, err)
		}
		if data, err := os.ReadFile(symlinkTarget); err != nil || string(data) != "external-target" {
			t.Fatalf("symlink target altered: %q err=%v", string(data), err)
		}
	}
	if _, err := os.Stat(nestedRepo); err != nil {
		t.Fatalf("nested version repository damaged: %v", err)
	}
	if st := must(svc.Status(context.Background(), settings))(t); !st.Clean || st.Latest == nil || st.Latest.ID != v1.Version.ID {
		t.Fatalf("workspace should be clean at v1 after restore: %+v", st)
	}
}

func TestWorkspaceRestoreAtomicRollbackAndFileDirReplacement(t *testing.T) {
	settings := DefaultAutoSettings()

	t.Run("managed file and directory type replacement succeeds both ways", func(t *testing.T) {
		ws := t.TempDir()
		svc := newVersionTestService(t, ws)
		defer svc.Close()

		writeFile(t, ws, "slot/item.md", "dir-v1")
		writeFile(t, ws, "other.md", "other-v1")
		vDir := must(svc.Create("v-dir", VersionSourceManual, settings))(t)

		_ = os.RemoveAll(filepath.Join(ws, "slot"))
		writeFile(t, ws, "slot", "file-v2")
		writeFile(t, ws, "other.md", "other-v2")
		vFile := must(svc.Create("v-file", VersionSourceManual, settings))(t)

		must(svc.Restore(vDir.Version.ID, settings))(t)
		if readFile(t, ws, "slot/item.md") != "dir-v1" || readFile(t, ws, "other.md") != "other-v1" {
			t.Fatal("file -> dir restore failed")
		}
		must(svc.Restore(vFile.Version.ID, settings))(t)
		if readFile(t, ws, "slot") != "file-v2" || readFile(t, ws, "other.md") != "other-v2" {
			t.Fatal("dir -> file restore failed")
		}
	})

	t.Run("mid-restore obstacle rolls back prior deletions and writes while preserving ignored files", func(t *testing.T) {
		ws := t.TempDir()
		svc := newVersionTestService(t, ws)
		defer svc.Close()

		writeFile(t, ws, ".gitignore", "*.secret\n")
		writeFile(t, ws, "a.md", "a-v1")
		writeFile(t, ws, "slot", "slot-file-v1")
		v1 := must(svc.Create("v1", VersionSourceManual, settings))(t)

		// Replace regular file `slot` with a directory holding both a managed file and an ignored file.
		_ = os.Remove(filepath.Join(ws, "slot"))
		writeFile(t, ws, "a.md", "a-v2")
		writeFile(t, ws, "slot/managed.md", "managed-v2")
		writeFile(t, ws, "slot/keep.secret", "do-not-delete")
		v2 := must(svc.Create("v2", VersionSourceManual, settings))(t)

		// Restoring v1 deletes slot/managed.md, leaves slot/ non-empty because of keep.secret,
		// then fails replacing directory slot with regular file slot — rolling back both a.md and slot/managed.md.
		if _, err := svc.Restore(v1.Version.ID, settings); err == nil {
			t.Fatal("expected restore failure when unmanaged file occupies target directory")
		}
		if readFile(t, ws, "a.md") != "a-v2" {
			t.Fatalf("a.md was not rolled back: %q", readFile(t, ws, "a.md"))
		}
		if readFile(t, ws, "slot/managed.md") != "managed-v2" {
			t.Fatalf("slot/managed.md was not rolled back: %q", readFile(t, ws, "slot/managed.md"))
		}
		if readFile(t, ws, "slot/keep.secret") != "do-not-delete" {
			t.Fatalf("ignored file inside obstacle dir lost: %q", readFile(t, ws, "slot/keep.secret"))
		}
		if st := must(svc.Status(context.Background(), settings))(t); st.Latest == nil || st.Latest.ID != v2.Version.ID {
			t.Fatalf("current ref moved despite failed restore: %+v", st)
		}
	})
}

func TestWorkspaceRestoreOverwritesNowOversizedTrackedFileWithWarning(t *testing.T) {
	ws := t.TempDir()
	svc := newVersionTestService(t, ws)
	defer svc.Close()
	settings := DefaultAutoSettings()

	writeFile(t, ws, "data.bin", "small-v1")
	v1 := must(svc.Create("v1", VersionSourceManual, settings))(t)

	// Grow the previously tracked path beyond MaxVersionFileBytes so scanWorkspace skips it.
	if err := os.WriteFile(filepath.Join(ws, "data.bin"), bytes.Repeat([]byte("X"), MaxVersionFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := must(svc.RestorePlan(v1.Version.ID, nil, settings))(t)
	if len(plan.Changes) != 1 || plan.Changes[0].Path != "data.bin" || plan.Changes[0].Status != "modified" || plan.Changes[0].MissingInWorkspace {
		t.Fatalf("unexpected restore plan for oversized tracked path: %+v", plan.Changes)
	}
	if len(plan.Warnings) == 0 {
		t.Fatalf("expected overwrite warning for unmanaged/oversized path: %+v", plan)
	}
	must(svc.Restore(v1.Version.ID, settings))(t)
	if readFile(t, ws, "data.bin") != "small-v1" {
		t.Fatalf("expected data.bin restored to v1, got %d bytes", len(readFile(t, ws, "data.bin")))
	}
}

func TestRestoreRecoversFromCorruptedAssetMetadata(t *testing.T) {
	ws := t.TempDir()
	svc, settings := newVersionTestService(t, ws), DefaultAutoSettings()
	defer svc.Close()

	validMeta := `{"version":1,"files":{"hero.png":{"prompt":"v1"}}}`
	writeFile(t, ws, "chapters/ch01.md", "v1 text")
	writeFile(t, ws, "assets/lore/hero.png", "png-bytes")
	writeFile(t, ws, "assets/lore/meta.json", validMeta)
	v1 := must(svc.Create("v1", VersionSourceManual, settings))(t)

	// Simulate corrupted on-disk meta.json (e.g. raw replace turned straight quotes into curly quotes).
	writeFile(t, ws, "chapters/ch01.md", "bad text")
	writeFile(t, ws, "assets/lore/meta.json", `{“version“:1,“files“:{“hero.png“:{“prompt“:“v1“}}}`)

	res := must(svc.Restore(v1.Version.ID, settings))(t)
	if res.BackupVersion == nil {
		t.Fatal("expected rollback backup before restoring dirty workspace")
	}
	if got := readFile(t, ws, "chapters/ch01.md"); got != "v1 text" {
		t.Fatalf("chapters/ch01.md = %q, want v1 text", got)
	}
	restoredMeta := readFile(t, ws, "assets/lore/meta.json")
	dec := must(assetstore.DecodeMetadata([]byte(restoredMeta)))(t)
	if len(dec.Files) != 1 || string(dec.Files["hero.png"]) == "" {
		t.Fatalf("unexpected restored metadata: %+v", dec)
	}

	// Corrupt target snapshot metadata itself must still fail visibly rather than silently writing invalid data.
	wsBadTarget := t.TempDir()
	svcBad := newVersionTestService(t, wsBadTarget)
	defer svcBad.Close()
	writeFile(t, wsBadTarget, "assets/lore/meta.json", "{not-json")
	badVer := must(svcBad.Create("corrupt-target", VersionSourceManual, settings))(t)
	writeFile(t, wsBadTarget, "assets/lore/meta.json", validMeta)
	if _, err := svcBad.Restore(badVer.Version.ID, settings); err == nil {
		t.Fatal("expected restore to fail when target snapshot metadata is invalid")
	}
	if got := readFile(t, wsBadTarget, "assets/lore/meta.json"); got != validMeta {
		t.Fatalf("failed restore modified disk metadata: %q", got)
	}
}

func newVersionTestService(t *testing.T, ws string) *Service {
	t.Helper()
	return NewService(ws, filepath.Join(t.TempDir(), "repository"))
}

func TestClosedServiceRejectsWritesAndAtomicJSONIsConcurrentSafe(t *testing.T) {
	ws := t.TempDir()
	writeFile(t, ws, "chapters/ch1.md", "v1")
	svc := NewService(ws, filepath.Join(t.TempDir(), "repo"))
	settings := DefaultAutoSettings()
	first := must(svc.Create("v1", VersionSourceManual, settings))(t)
	writeFile(t, ws, "chapters/ch1.md", "v2")
	cp := must(svc.BeginTurnCheckpoint(context.Background(), "run-close", "s1"))(t)
	svc.Close()
	svc.Close() // idempotent

	if _, err := svc.Create("after-close", VersionSourceManual, settings); !errors.Is(err, ErrVersionClosed) {
		t.Fatalf("Create after Close = %v, want ErrVersionClosed", err)
	}
	if _, err := svc.MaybeCreateTimed(settings); !errors.Is(err, ErrVersionClosed) {
		t.Fatalf("MaybeCreateTimed after Close = %v, want ErrVersionClosed", err)
	}
	if _, err := svc.BeginTurnCheckpoint(context.Background(), "run-2", "s1"); !errors.Is(err, ErrVersionClosed) {
		t.Fatalf("BeginTurnCheckpoint after Close = %v, want ErrVersionClosed", err)
	}
	if err := svc.CancelTurnCheckpoint(cp); !errors.Is(err, ErrVersionClosed) {
		t.Fatalf("CancelTurnCheckpoint after Close = %v, want ErrVersionClosed", err)
	}
	if _, err := svc.FinishTurnCheckpoint(context.Background(), cp, []string{"chapters/ch1.md"}); !errors.Is(err, ErrVersionClosed) {
		t.Fatalf("FinishTurnCheckpoint after Close = %v, want ErrVersionClosed", err)
	}
	if _, err := svc.DismissSnapshot(first.Version.ID); !errors.Is(err, ErrVersionClosed) {
		t.Fatalf("DismissSnapshot after Close = %v, want ErrVersionClosed", err)
	}
	if _, err := svc.RestoreWithPaths(first.Version.ID, nil, settings); !errors.Is(err, ErrVersionClosed) {
		t.Fatalf("RestoreWithPaths after Close = %v, want ErrVersionClosed", err)
	}
	if _, err := svc.UndoTurn(first.Version.ID, nil, settings); !errors.Is(err, ErrVersionClosed) {
		t.Fatalf("UndoTurn after Close = %v, want ErrVersionClosed", err)
	}

	dst := filepath.Join(t.TempDir(), "state.json")
	var wg sync.WaitGroup
	errs := make(chan error, 8*16)
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 16 {
				if err := writeAtomicJSON(dst, map[string]int{"worker": worker, "iter": i}); err != nil {
					errs <- err
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent writeAtomicJSON failed: %v", err)
	}
	var decoded map[string]int
	if err := json.Unmarshal(must(os.ReadFile(dst))(t), &decoded); err != nil {
		t.Fatalf("corrupt JSON after concurrent writeAtomicJSON: %v", err)
	}
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root, rel string) string {
	t.Helper()
	return string(must(os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))))(t))
}

func assertChange(t *testing.T, changes []VersionChange, p, status string) {
	t.Helper()
	if !slices.ContainsFunc(changes, func(c VersionChange) bool { return c.Path == p && c.Status == status }) {
		t.Fatalf("missing change %s %s in %#v", p, status, changes)
	}
}

func assertVersionFileDiff(t *testing.T, files []VersionFileDiff, p, orig, mod string, missOrig, missMod bool) {
	t.Helper()
	for _, f := range files {
		if f.Path == p {
			if !f.Text || f.Original != orig || f.Modified != mod || f.MissingInOriginal != missOrig || f.MissingInModified != missMod {
				t.Fatalf("diff mismatch for %s: %#v", p, f)
			}
			return
		}
	}
	t.Fatalf("missing diff for %s", p)
}
