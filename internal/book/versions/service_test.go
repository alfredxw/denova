package versions

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"denova/internal/assetstore"
	"denova/internal/book/lore"
	"denova/internal/localfs"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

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
	if h, _ := svc.History(10); len(h) != 0 {
		t.Fatalf("stale generation created version: %#v", h)
	}
	svc.runScheduledAutoVersion(curGen)
	if h, _ := svc.History(10); len(h) != 1 || h[0].Source != VersionSourceTimer {
		t.Fatalf("expected 1 timer version: %#v", h)
	}
	settings.TimedIntervalMinutes = 20
	writeFile(t, dir, "chapters/ch0001.md", "v3")
	if res, err := svc.MaybeCreateTimed(settings); err != nil || !res.Skipped || res.RetryAfter < 19*time.Minute {
		t.Fatalf("minimum interval ignored: %#v err=%v", res, err)
	}

	// Disabling cancels pending scheduled snapshots.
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
	if h, _ := svc2.History(10); len(h) != 0 {
		t.Fatalf("disabled auto created history: %#v", h)
	}
}

func TestVersionCreateDiffRestoreBackupAndExcludedJournals(t *testing.T) {
	dir := t.TempDir()
	svc := newVersionTestService(t, dir)
	settings := DefaultAutoSettings()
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

	first, err := svc.Create("init", VersionSourceManual, settings)
	if err != nil || first.Version == nil || len(first.Version.ID) != 40 {
		t.Fatalf("create first: %#v err=%v", first, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
		t.Fatal("must not create .git inside workspace")
	}
	files, _ := svc.commitFiles(first.Version.ID)
	for _, p := range excluded {
		if _, ok := files[p]; ok {
			t.Fatalf("excluded path committed: %s", p)
		}
	}
	// Modifying only excluded files keeps workspace clean.
	writeFile(t, dir, ".nova/runs/run-2.jsonl", "run2")
	writeFile(t, dir, ".nova/interactive/stories/story-2.json", "s2")
	if st, err := svc.Status(context.Background(), settings); err != nil || !st.Clean {
		t.Fatalf("excluded writes dirtied status: %#v err=%v", st, err)
	}
	if _, err := svc.Create("clean", VersionSourceManual, settings); !errors.Is(err, ErrVersionClean) {
		t.Fatalf("expected ErrVersionClean, got %v", err)
	}

	// Modify, add, delete, diff (workspace + parent), then restore whole workspace.
	writeFile(t, dir, ".gitignore", ".nova\n")
	writeFile(t, dir, ".nova/lore/items.json", "[]")
	writeFile(t, dir, "chapters/ch0001.md", "second")
	writeFile(t, dir, "chapters/ch0002.md", "added")
	_ = os.Remove(filepath.Join(dir, "setting", "progress.md"))

	st, err := svc.Status(context.Background(), settings)
	if err != nil {
		t.Fatal(err)
	}
	assertChange(t, st.Changes, "chapters/ch0001.md", "modified")
	assertChange(t, st.Changes, "chapters/ch0002.md", "added")
	assertChange(t, st.Changes, "setting/progress.md", "deleted")
	assertChange(t, st.Changes, ".nova/lore/items.json", "added")

	wsDiff, err := svc.Diff(first.Version.ID, VersionDiffOptions{Path: "chapters/ch0001.md", Comparison: VersionDiffComparisonWorkspace})
	if err != nil || !wsDiff.Text || wsDiff.Original != "first" || wsDiff.Modified != "second" {
		t.Fatalf("ws diff: %#v err=%v", wsDiff, err)
	}
	second, err := svc.Create("second", VersionSourceManual, settings)
	if err != nil {
		t.Fatal(err)
	}
	pDiff, err := svc.Diff(second.Version.ID, VersionDiffOptions{Comparison: VersionDiffComparisonParent})
	if err != nil || pDiff.BaseVersion == nil || pDiff.BaseVersion.ID != first.Version.ID {
		t.Fatalf("parent diff: %#v err=%v", pDiff, err)
	}
	assertVersionFileDiff(t, pDiff.Files, "chapters/ch0001.md", "first", "second", false, false)
	assertVersionFileDiff(t, pDiff.Files, "chapters/ch0002.md", "", "added", true, false)
	assertVersionFileDiff(t, pDiff.Files, "setting/progress.md", "p1", "", false, true)

	// Dirty workspace before restoring first -> creates rollback backup, preserves excluded dirs, cleans workspace.
	writeFile(t, dir, "chapters/ch0001.md", "dirty")
	if _, err := svc.Restore(first.Version.ID, settings); err != nil {
		t.Fatal(err)
	}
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
	clean, _ := svc.Status(context.Background(), settings)
	if !clean.Clean || clean.Latest == nil || clean.Latest.ID != first.Version.ID {
		t.Fatalf("not clean at restored head: %#v", clean)
	}
	// Continued commit preserves history chain including rollback backup.
	writeFile(t, dir, "chapters/ch0001.md", "third")
	third, err := svc.Create("third", VersionSourceManual, settings)
	if err != nil {
		t.Fatal(err)
	}
	hist, _ := svc.History(10)
	if len(hist) != 4 || hist[0].ID != third.Version.ID || !slices.ContainsFunc(hist, func(e VersionEntry) bool { return e.Source == VersionSourceRollbackBackup }) {
		t.Fatalf("history chain: %#v", hist)
	}
}

func TestSelectiveRestoreSafetySymlinkRollbackAndExcludedHistoricalDiff(t *testing.T) {
	dir := t.TempDir()
	svc := newVersionTestService(t, dir)
	settings := DefaultAutoSettings()
	const lorePath = "setting/lore/items.json"
	writeFile(t, dir, ".gitignore", ".nova\n")
	writeFile(t, dir, "a.md", "a1")
	writeFile(t, dir, "zdir/b.md", "b1")
	writeFile(t, dir, lorePath, `{"version":2,"items":[{"id":"hero","name":"old","enabled":true}]}`)
	writeFile(t, dir, ".nova/lore/items.json", `["old"]`)
	writeFile(t, dir, "linked/secret.md", "versioned")
	v1, err := svc.Create("v1", VersionSourceManual, settings)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "a.md", "a2")
	writeFile(t, dir, "extra.md", "extra")
	writeFile(t, dir, lorePath, `{"version":2,"items":[{"id":"hero","name":"new","enabled":true}]}`)
	writeFile(t, dir, ".nova/lore/items.json", `["new"]`)
	v2, err := svc.Create("v2", VersionSourceManual, settings)
	if err != nil {
		t.Fatal(err)
	}

	// Selective restore keeps HEAD at v2, rejects excluded paths, restores ignored & public lore.
	if _, err := svc.RestorePlan(v1.Version.ID, []string{".denova/interactive/stories/s.json"}, settings); err == nil {
		t.Fatal("accepted excluded restore path")
	}
	res, err := svc.RestoreWithPaths(v1.Version.ID, []string{"a.md", "extra.md", lorePath, ".nova/lore/items.json"}, settings)
	if err != nil || res.Scope != VersionRestoreScopePaths || res.BackupVersion != nil {
		t.Fatalf("selective restore: %#v err=%v", res, err)
	}
	if readFile(t, dir, "a.md") != "a1" || readFile(t, dir, ".nova/lore/items.json") != `["old"]` || !bytes.Contains([]byte(readFile(t, dir, lorePath)), []byte("old")) {
		t.Fatal("selective restore content mismatch")
	}
	if _, err := os.Stat(filepath.Join(dir, "extra.md")); !os.IsNotExist(err) {
		t.Fatal("extra.md not deleted")
	}
	if st, _ := svc.Status(context.Background(), settings); st.Latest == nil || st.Latest.ID != v2.Version.ID {
		t.Fatalf("selective restore moved head: %#v", st)
	}

	// Atomic rollback when a later target parent is blocked by a regular file.
	writeFile(t, dir, "a.md", "current-a")
	_ = os.RemoveAll(filepath.Join(dir, "zdir"))
	writeFile(t, dir, "zdir", "file-not-dir")
	if _, err := svc.RestoreWithPaths(v1.Version.ID, []string{"a.md", "zdir/b.md"}, settings); err == nil {
		t.Fatal("expected failure on non-dir parent")
	}
	if readFile(t, dir, "a.md") != "current-a" {
		t.Fatal("failed selective restore did not roll back earlier file")
	}

	// Symlink escape rejection.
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

	// Historical commits containing now-excluded files filter them out of Diff.
	d2 := t.TempDir()
	s2 := newVersionTestService(t, d2)
	writeFile(t, d2, "chapter.md", "first")
	c1, _ := s2.Create("first", VersionSourceManual, settings)
	repo, _ := s2.openVersionRepo()
	wt, _ := repo.Worktree()
	for _, p := range []string{"session.jsonl.domain.lock", ".denova/runs/trace.json", "chapter.md", "Cargo.lock"} {
		writeFile(t, d2, p, "second")
		_, _ = wt.Add(p)
	}
	h, _ := wt.Commit("hist", &git.CommitOptions{Author: &object.Signature{Name: "T", Email: "t@e", When: time.Now()}})
	diff, err := s2.Diff(h.String(), VersionDiffOptions{Comparison: VersionDiffComparisonParent})
	if err != nil || diff.BaseVersion.ID != c1.Version.ID || len(diff.Changes) != 2 {
		t.Fatalf("filtered parent diff: %#v err=%v", diff, err)
	}
	if _, err := s2.Diff(h.String(), VersionDiffOptions{Path: ".denova/runs/trace.json", Comparison: VersionDiffComparisonParent}); err == nil {
		t.Fatal("allowed explicit diff of excluded path")
	}
}

func TestLoreMediaRetentionAndRemoteCoverRestore(t *testing.T) {
	ws := t.TempDir()
	svc := newVersionTestService(t, ws)
	defer svc.Close()
	store := lore.NewStore(ws)
	old := &lore.Image{ImagePath: "assets/lore/old--asset_old.png", MetaPath: "assets/lore/meta.json"}
	_, _ = store.Create(lore.ItemInput{ID: "hero", Name: "Hero", Image: old})
	writeFile(t, ws, old.ImagePath, "old-img")
	writeFile(t, ws, old.MetaPath, `{"version":1,"files":{"old--asset_old.png":{"prompt":"old"}}}`)
	v1, err := svc.Create("v1", VersionSourceManual, DefaultAutoSettings())
	if err != nil {
		t.Fatal(err)
	}
	asset := lore.Asset{ID: "asset_new", Path: "assets/lore/new--asset_new.wav", MIMEType: "audio/wav", Source: lore.AssetSource{Kind: "upload"}}
	writeFile(t, ws, asset.Path, "new-audio")
	_, _ = store.AttachAsset("hero", asset, lore.MaterialEntry{Description: "ambient"})
	writeFile(t, ws, old.MetaPath, `{"version":1,"files":{"old--asset_old.png":{"prompt":"old"},"new--asset_new.wav":{"request":"new"}}}`)
	writeFile(t, ws, "assets/game/story-one/new.png", "game")
	writeFile(t, ws, assetstore.CoverPath, "cover")
	writeFile(t, ws, "chapters/new.md", "ch")
	_, _ = svc.Create("v2", VersionSourceManual, DefaultAutoSettings())

	plan, err := svc.RestorePlan(v1.Version.ID, nil, DefaultAutoSettings())
	if err != nil || !slices.Contains(plan.RetainedMedia, asset.Path) {
		t.Fatalf("retained media missing from plan: %+v err=%v", plan, err)
	}
	if _, err := svc.Restore(v1.Version.ID, DefaultAutoSettings()); err != nil {
		t.Fatal(err)
	}
	if readFile(t, ws, asset.Path) != "new-audio" || readFile(t, ws, "assets/game/story-one/new.png") != "game" {
		t.Fatal("retained media lost")
	}
	if _, err := os.Stat(filepath.Join(ws, assetstore.CoverPath)); !os.IsNotExist(err) {
		t.Fatal("mutable cover should not be retained")
	}
	if dec, err := assetstore.DecodeMetadata([]byte(readFile(t, ws, old.MetaPath))); err != nil || len(dec.Files) != 2 {
		t.Fatalf("metadata merge lost entries: %+v err=%v", dec, err)
	}
	// Selective restore of lore pulls material file dependencies.
	_ = os.Remove(filepath.Join(ws, old.ImagePath))
	selPlan, err := svc.RestorePlan(v1.Version.ID, []string{lore.ItemsRelativePath}, DefaultAutoSettings())
	if err != nil || !slices.Contains(selPlan.Paths, old.ImagePath) {
		t.Fatalf("missing lore dependency in plan: %+v err=%v", selPlan, err)
	}
	if _, err := svc.RestoreWithPaths(v1.Version.ID, []string{lore.ItemsRelativePath}, DefaultAutoSettings()); err != nil || readFile(t, ws, old.ImagePath) != "old-img" {
		t.Fatalf("lore dependency restore failed: %v", err)
	}

	// Remote cover URL restores cleanly without file dependencies.
	ws2 := t.TempDir()
	svc2, store2 := newVersionTestService(t, ws2), lore.NewStore(ws2)
	_, _ = store2.Create(lore.ItemInput{ID: "hero", Name: "Hero"})
	it, _ := store2.RemoteMaterial(context.Background(), "hero", lore.MaterialMutation{Op: "remote", URL: "https://unreachable.invalid/old.png"})
	id := it.ResolvedMaterials[0].ID
	_, _ = store2.MutateMaterial("hero", lore.MaterialMutation{Op: "cover", AssetID: id})
	f1, _ := svc2.Create("remote", VersionSourceManual, DefaultAutoSettings())
	_, _ = store2.RemoteMaterial(context.Background(), "hero", lore.MaterialMutation{Op: "remote", AssetID: id, URL: "https://unreachable.invalid/new.png"})
	if p, err := svc2.RestorePlan(f1.Version.ID, []string{lore.ItemsRelativePath}, DefaultAutoSettings()); err != nil || len(p.Paths) != 1 {
		t.Fatalf("remote plan: %+v err=%v", p, err)
	}
	_, _ = svc2.RestoreWithPaths(f1.Version.ID, []string{lore.ItemsRelativePath}, DefaultAutoSettings())
	if restored, err := store2.ReadAny("hero"); err != nil || restored.Image.ImageURL != "https://unreachable.invalid/old.png" {
		t.Fatalf("remote restore: %+v err=%v", restored, err)
	}
}

func TestStatusLeasesStreamingHashCancellationAndRacyMtime(t *testing.T) {
	// Active journal leases ignored.
	ws := t.TempDir()
	svc := newVersionTestService(t, ws)
	story := "interactive/story/story-main.jsonl"
	visible := []string{"Cargo.lock", story, "notes.jsonl.agent-not-a-lease.lock"}
	for _, p := range visible {
		writeFile(t, ws, p, "content")
	}
	for _, p := range []string{story + ".agent-c9c1a17cf6c77daa95e0933265745903.lock", story + ".domain.lock", story + ".mutation.lock"} {
		writeFile(t, ws, p, "lease")
		rel, err := localfs.AcquireLease(t.Context(), filepath.Join(ws, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rel() })
	}
	st, err := svc.Status(context.Background(), DefaultAutoSettings())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ch := range st.Changes {
		got = append(got, ch.Path)
	}
	if !reflect.DeepEqual(got, visible) {
		t.Fatalf("visible=%v want %v", got, visible)
	}
	if _, err := svc.Create("init", VersionSourceManual, DefaultAutoSettings()); err != nil {
		t.Fatal(err)
	}

	// Same-size same-mtime edit detected (racy clean guard); unreadable added file does not fail status.
	p := filepath.Join(ws, "Cargo.lock")
	info, _ := os.Stat(p)
	writeFile(t, ws, "Cargo.lock", "CHANGED")
	_ = os.Chtimes(p, info.ModTime(), info.ModTime())
	if runtime.GOOS != "windows" {
		unreadable := filepath.Join(ws, "new.bin")
		_ = os.WriteFile(unreadable, []byte("x"), 0o000)
		t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })
	}
	st, err = svc.Status(context.Background(), DefaultAutoSettings())
	if err != nil {
		t.Fatal(err)
	}
	assertChange(t, st.Changes, "Cargo.lock", "modified")

	// Cancellation & streaming hash.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Status(ctx, DefaultAutoSettings()); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled: %v", err)
	}
	data := bytes.Repeat([]byte("snap\x00中"), 100)
	if h, err := hashVersionContent(context.Background(), bytes.NewReader(data), int64(len(data)), make([]byte, 32)); err != nil || h != plumbing.ComputeHash(plumbing.BlobObject, data) {
		t.Fatalf("hash=%s err=%v", h, err)
	}

	// Existing source .git is never imported as Denova history.
	ws2 := t.TempDir()
	writeFile(t, ws2, "draft.md", "src")
	_, _ = NewService(ws2, filepath.Join(ws2, ".git")).Create("src", VersionSourceManual, DefaultAutoSettings())
	svc2 := newVersionTestService(t, ws2)
	if st, err := svc2.Status(context.Background(), DefaultAutoSettings()); err != nil || st.HasVersions {
		t.Fatalf("imported source git: %#v err=%v", st, err)
	}
}

func newVersionTestService(t *testing.T, ws string) *Service {
	t.Helper()
	return NewService(ws, filepath.Join(t.TempDir(), "repository"))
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
	d, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(d)
}

func assertChange(t *testing.T, changes []VersionChange, p, status string) {
	t.Helper()
	for _, c := range changes {
		if c.Path == p && c.Status == status {
			return
		}
	}
	t.Fatalf("missing change %s %s in %#v", p, status, changes)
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
