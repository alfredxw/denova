package projectfiles

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"denova/internal/book"
	projectdomain "denova/internal/project"
	workspacefs "denova/internal/workspace/fs"
)

func TestServiceResolvesTreeBranchesPaginationAndLimits(t *testing.T) {
	ctx := context.Background()

	t.Run("batched_chains_ignored_and_hidden", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		mustWrite(t, ws, "src/components/editor/main.ts", "export const value = 1\n")
		mustWrite(t, ws, "node_modules/pkg/index.js", "module.exports = 1\n")
		mustWrite(t, ws, ".env.example", "TOKEN=\n")

		res, err := svc.ResolveTree(ctx, id, TreeResolveRequest{
			Targets:                      []TreeResolveTarget{{ID: "root", Path: ""}, {ID: "source", Path: "src"}},
			FollowSingleChildDirectories: true,
		})
		if err != nil || len(res.Results) != 2 || !res.Results[0].OK || !res.Results[1].OK {
			t.Fatalf("resolve failed: %#v err=%v", res, err)
		}
		root, src := res.Results[0].Directories, res.Results[1].Directories
		if len(root) != 4 || len(root[0].Entries) != 1 || root[0].Entries[0].Path != "src" || root[3].Entries[0].Path != "src/components/editor/main.ts" {
			t.Fatalf("unexpected root: %#v", root)
		}
		if len(src) != 3 || src[0].Path != "src" || src[1].Path != "src/components" || src[2].Path != "src/components/editor" || src[2].Entries[0].Path != "src/components/editor/main.ts" {
			t.Fatalf("unexpected chain: %#v", src)
		}

		all, err := svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, IncludeIgnored: true})
		if err != nil || len(all.Results[0].Directories[0].Entries) != 2 || all.Results[0].Directories[0].Entries[0].Path != "node_modules" || !all.Results[0].Directories[0].Entries[0].Ignored {
			t.Fatalf("ignored dir missing: %#v err=%v", all, err)
		}
		if hidden, err := svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ".git"}}}); err != nil || hidden.Results[0].Code != "invalid_path" {
			t.Fatalf("hidden target: %#v err=%v", hidden, err)
		}
	})

	t.Run("recursive_within_and_beyond_limit", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		mustWrite(t, ws, "a/nested/one.md", "one")
		mustWrite(t, ws, "a/two.md", "two")
		mustWrite(t, ws, "b/three.md", "three")
		res, err := svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, Recursive: true})
		if err != nil || len(res.Results) != 1 || !res.Results[0].OK {
			t.Fatalf("recursive failed: %#v err=%v", res, err)
		}
		var paths []string
		for _, dir := range res.Results[0].Directories {
			paths = append(paths, dir.Path)
			if dir.ChildrenState != DirectoryChildrenComplete || dir.Continuation != "" {
				t.Fatalf("incomplete dir: %#v", dir)
			}
		}
		if !slices.Equal(paths, []string{"", "a", "b", "a/nested"}) {
			t.Fatalf("order = %v", paths)
		}

		limited, lid, lws := newProjectFilesTest(t, projectdomain.TypeGeneral, WithTreeEntryLimit(3))
		mustWrite(t, lws, "a/one.md", "one")
		mustWrite(t, lws, "a/two.md", "two")
		mustWrite(t, lws, "b/three.md", "three")
		lres, err := limited.ResolveTree(ctx, lid, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, Recursive: true})
		if err != nil {
			t.Fatal(err)
		}
		dirs := lres.Results[0].Directories
		if len(dirs) != 2 || dirs[0].Path != "" || dirs[1].Path != "a" || dirs[1].ChildrenState != DirectoryChildrenPartial || len(dirs[1].Entries) != 1 || dirs[1].Continuation == "" {
			t.Fatalf("unexpected limited dirs: %#v", dirs)
		}
		branch, err := limited.ResolveTree(ctx, lid, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "b"}}, Recursive: true})
		if err != nil || !branch.Results[0].OK || len(branch.Results[0].Directories) != 1 || branch.Results[0].Directories[0].Entries[0].Path != "b/three.md" {
			t.Fatalf("unresolved branch failed: %#v err=%v", branch, err)
		}
	})

	t.Run("pagination_stale_cursor_and_natural_order", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
			mustWrite(t, ws, name, name)
		}
		p1, err := svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, EntryBudget: 2})
		if err != nil {
			t.Fatal(err)
		}
		first := p1.Results[0].Directories[0]
		if first.ChildrenState != DirectoryChildrenPartial || len(first.Entries) != 2 || first.Continuation == "" {
			t.Fatalf("first page: %#v", first)
		}
		p2, err := svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "", Cursor: first.Continuation}}, EntryBudget: 2})
		if err != nil || p2.Results[0].Directories[0].ChildrenState != DirectoryChildrenComplete || p2.Results[0].Directories[0].Entries[0].Path != "c.txt" {
			t.Fatalf("second page: %#v err=%v", p2, err)
		}
		mustWrite(t, ws, "d.txt", "d")
		if stale, err := svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "", Cursor: first.Continuation}}}); err != nil || stale.Results[0].OK || stale.Results[0].Code != "cursor_stale" {
			t.Fatalf("stale cursor: %#v err=%v", stale, err)
		}

		wsvc, wid, wws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		for _, name := range []string{"第十一章-潮声.md", "第一章-开局.md", "序章.md", "第十章-交锋.md"} {
			mustWrite(t, wws, name, name)
		}
		wp1, err := wsvc.ResolveTree(ctx, wid, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, EntryBudget: 2})
		if err != nil {
			t.Fatal(err)
		}
		d1 := wp1.Results[0].Directories[0]
		if got := []string{d1.Entries[0].Name, d1.Entries[1].Name}; !slices.Equal(got, []string{"序章.md", "第一章-开局.md"}) {
			t.Fatalf("writing page 1 = %v", got)
		}
		wp2, err := wsvc.ResolveTree(ctx, wid, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "", Cursor: d1.Continuation}}, EntryBudget: 2})
		if err != nil {
			t.Fatal(err)
		}
		d2 := wp2.Results[0].Directories[0]
		if got := []string{d2.Entries[0].Name, d2.Entries[1].Name}; !slices.Equal(got, []string{"第十章-交锋.md", "第十一章-潮声.md"}) {
			t.Fatalf("writing page 2 = %v", got)
		}
	})

	t.Run("partial_errors_budget_and_chain_bound", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		mustWrite(t, ws, "a/file.txt", "a")
		mustWrite(t, ws, "b/file.txt", "b")
		if r, err := svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{ID: "bad", Path: "../outside"}, {ID: "root", Path: ""}}}); err != nil || r.Results[0].Code != "invalid_path" || !r.Results[1].OK {
			t.Fatalf("partial target error: %#v err=%v", r, err)
		}
		if r, err := svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "a"}, {Path: "b"}}, EntryBudget: 1}); err != nil || !r.Results[0].OK || r.Results[1].Code != "budget_exhausted" {
			t.Fatalf("budget error: %#v err=%v", r, err)
		}
		cpath := ""
		for i := range maximumResolvedDirChain + 8 {
			cpath = filepath.Join(cpath, fmt.Sprintf("dir-%03d", i))
		}
		mustWrite(t, ws, filepath.Join(cpath, "leaf.txt"), "leaf")
		r, err := svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "dir-000"}}, FollowSingleChildDirectories: true})
		if err != nil {
			t.Fatal(err)
		}
		dirs := r.Results[0].Directories
		if len(dirs) != maximumResolvedDirChain || len(dirs[len(dirs)-1].Entries) != 1 || dirs[len(dirs)-1].Entries[0].Type != EntryDirectory {
			t.Fatalf("chain bound: len=%d last=%#v", len(dirs), dirs[len(dirs)-1])
		}
	})
}

func TestServiceReadSaveAssetsHostPathAndOperations(t *testing.T) {
	ctx := context.Background()
	svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
	mustWrite(t, ws, "src/main.ts", "before\n")
	mustWrite(t, ws, "cover.png", "\x89PNG\r\n\x1a\n")
	mustWrite(t, ws, "diagram.svg", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`)

	resolved, err := svc.ResolveHostPath(id, "src/main.ts")
	if err != nil {
		t.Fatal(err)
	}
	canon, err := filepath.EvalSymlinks(ws)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(canon, "src", "main.ts"); resolved != want {
		t.Fatalf("host path = %q, want %q", resolved, want)
	}
	if _, err := svc.ResolveHostPath(id, "../outside.md"); err == nil {
		t.Fatal("parent traversal should fail")
	}

	doc, err := svc.ReadFile(ctx, id, "src/main.ts")
	if err != nil || doc.Content != "before\n" || doc.Kind != DocumentText || !doc.Editable {
		t.Fatalf("read text: %#v err=%v", doc, err)
	}
	saved, err := svc.SaveFile(ctx, id, SaveRequest{Path: "src/main.ts", Content: "after\n", BaseRevision: doc.Revision})
	if err != nil || !saved.Changed || saved.Revision == doc.Revision {
		t.Fatalf("save: %#v err=%v", saved, err)
	}
	var fsErr *workspacefs.Error
	if _, err := svc.SaveFile(ctx, id, SaveRequest{Path: "src/main.ts", Content: "stale\n", BaseRevision: doc.Revision}); !errors.As(err, &fsErr) || fsErr.Code != workspacefs.ErrorCodeRevisionConflict {
		t.Fatalf("expected revision conflict, got %v", err)
	}

	if img, err := svc.ReadFile(ctx, id, "cover.png"); err != nil || img.Kind != DocumentImage || img.Editable {
		t.Fatalf("raster read: %#v err=%v", img, err)
	}
	if _, ct, err := svc.ReadAsset(ctx, id, "cover.png"); err != nil || ct != "image/png" {
		t.Fatalf("raster asset: %q err=%v", ct, err)
	}
	if svg, err := svc.ReadFile(ctx, id, "diagram.svg"); err != nil || svg.Kind != DocumentText || !svg.Editable {
		t.Fatalf("svg read: %#v err=%v", svg, err)
	}
	if _, _, err := svc.ReadAsset(ctx, id, "diagram.svg"); err == nil {
		t.Fatal("svg asset should fail")
	}
	if _, _, err := svc.ReadAsset(ctx, id, "images/../cover.png"); err == nil {
		t.Fatal("parent segment should fail")
	}

	mustWrite(t, ws, "existing.txt", "existing")
	ops, err := svc.ApplyOperations(ctx, id, []Operation{
		{ID: "create", Kind: OperationCreate, Path: "created.txt", Type: "file", Content: "created"},
		{ID: "dup", Kind: OperationCreate, Path: "existing.txt", Type: "file"},
		{ID: "rename", Kind: OperationRename, Path: "created.txt", NewName: "renamed.txt"},
	})
	if err != nil || len(ops) != 3 || !ops[0].OK || ops[1].Code != "target_exists" || !ops[2].OK {
		t.Fatalf("ops: %#v err=%v", ops, err)
	}
	if data, err := os.ReadFile(filepath.Join(ws, "renamed.txt")); err != nil || string(data) != "created" {
		t.Fatalf("renamed content=%q err=%v", data, err)
	}
}

func TestServiceSymlinkBoundaries(t *testing.T) {
	ctx := context.Background()
	svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
	external := filepath.Join(t.TempDir(), "external")
	if err := os.MkdirAll(external, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(external, "keep.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(ws, "linked")); err != nil {
		t.Skipf("create symlink: %v", err)
	}

	escape, err := svc.ApplyOperations(ctx, id, []Operation{{Kind: OperationCreate, Path: "linked/outside.txt", Type: "file", Content: "escaped"}})
	if err != nil || len(escape) != 1 || escape[0].Code != "symlink_path" {
		t.Fatalf("escape result: %#v err=%v", escape, err)
	}
	if _, err := os.Stat(filepath.Join(external, "outside.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("escaped outside root: %v", err)
	}

	manage, err := svc.ApplyOperations(ctx, id, []Operation{
		{Kind: OperationRename, Path: "linked", NewName: "renamed"},
		{Kind: OperationMove, Path: "renamed", To: "folder/moved"},
		{Kind: OperationDelete, Path: "folder/moved"},
	})
	if err != nil || len(manage) != 3 || !manage[0].OK || !manage[1].OK || !manage[2].OK {
		t.Fatalf("symlink ops: %#v err=%v", manage, err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "keep" {
		t.Fatalf("symlink target changed: %q err=%v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(ws, "folder", "moved")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink leaf still exists: %v", err)
	}
}

func TestServiceVersioningAcrossBookRelinkAgentsAndGeneral(t *testing.T) {
	ctx := context.Background()

	t.Run("book_scheduler_and_relink", func(t *testing.T) {
		root := t.TempDir()
		wsA, wsB := filepath.Join(root, "book-a"), filepath.Join(root, "book-b")
		for _, ws := range []string{wsA, wsB} {
			if err := book.NewState(ws).InitWorkspace(); err != nil {
				t.Fatal(err)
			}
		}
		reg := projectdomain.NewRegistry(filepath.Join(root, "denova"))
		rec, err := reg.Add(wsA, projectdomain.TypeBook, "Book")
		if err != nil {
			t.Fatal(err)
		}
		layout, err := reg.EnsureStore(rec)
		if err != nil {
			t.Fatal(err)
		}
		svc := NewService(reg)
		t.Cleanup(svc.Close)

		mustWrite(t, wsA, "chapters/ch01.md", "before\n")
		doc, err := svc.ReadFile(ctx, rec.ID, "chapters/ch01.md")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SaveFile(ctx, rec.ID, SaveRequest{Path: "chapters/ch01.md", Content: "after\n", BaseRevision: doc.Revision}); err != nil {
			t.Fatal(err)
		}
		svc.versions.mu.Lock()
		cached := svc.versions.entries[rec.ID]
		svc.versions.mu.Unlock()
		if cached.service == nil || filepath.Clean(cached.workspace) != filepath.Clean(rec.WorkspacePath) {
			t.Fatalf("scheduler not cached: %#v", cached)
		}

		first, err := svc.CreateVersion(ctx, rec.ID, "before relink", book.VersionSourceManual)
		if err != nil || first.Version == nil {
			t.Fatalf("create version: %#v err=%v", first, err)
		}
		svc.CloseProject(rec.ID)
		if _, err := reg.Relink(rec.ID, wsB); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, wsB, "chapters/ch01.md", "after relink\n")
		if hist, err := svc.VersionHistory(rec.ID, 10); err != nil || len(hist) != 1 || hist[0].ID != first.Version.ID {
			t.Fatalf("history after relink: %#v err=%v", hist, err)
		}
		if second, err := svc.CreateVersion(ctx, rec.ID, "after relink", book.VersionSourceManual); err != nil || second.Version == nil {
			t.Fatalf("second version: %#v err=%v", second, err)
		}
		if hist, err := svc.VersionHistory(rec.ID, 10); err != nil || len(hist) != 2 {
			t.Fatalf("history after second: %#v err=%v", hist, err)
		}
		if _, err := os.Stat(layout.VersionRepositoryDir()); err != nil {
			t.Fatalf("version repo missing: %v", err)
		}
		for _, ws := range []string{wsA, wsB} {
			if _, err := os.Stat(filepath.Join(ws, ".git")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected .git in %s: %v", ws, err)
			}
		}
	})

	t.Run("agents_and_general_preserve_user_git", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "denova")
		profiles := filepath.Join(dataDir, "agents")
		if err := os.MkdirAll(filepath.Join(profiles, "main"), 0o755); err != nil {
			t.Fatal(err)
		}
		reg := projectdomain.NewRegistry(dataDir)
		rec, err := reg.EnsureAgents(profiles)
		if err != nil {
			t.Fatal(err)
		}
		layout, err := reg.EnsureStore(rec)
		if err != nil {
			t.Fatal(err)
		}
		svc := NewService(reg)
		t.Cleanup(svc.Close)
		mustWrite(t, profiles, "main/general.toml", "enabled = true\n")
		created, err := svc.CreateVersion(ctx, rec.ID, "Initial profiles", book.VersionSourceManual)
		if err != nil || created.Version == nil {
			t.Fatalf("agents version: %#v err=%v", created, err)
		}
		if hist, err := svc.VersionHistory(rec.ID, 10); err != nil || len(hist) != 1 || hist[0].ID != created.Version.ID {
			t.Fatalf("agents history: %#v err=%v", hist, err)
		}
		if _, err := os.Stat(layout.VersionRepositoryDir()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(profiles, ".git")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected .git in profiles")
		}

		gsvc, gid, gws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		mustWrite(t, gws, "denova.game.json", "original source")
		mustWrite(t, gws, ".git/config", "user repository")
		gv, err := gsvc.CreateVersion(ctx, gid, "Initial source", book.VersionSourceManual)
		if err != nil || gv.Version == nil {
			t.Fatalf("general version: %#v err=%v", gv, err)
		}
		mustWrite(t, gws, "denova.game.json", "changed source")
		if _, err := gsvc.RestoreVersion(ctx, gid, gv.Version.ID, []string{"denova.game.json"}); err != nil {
			t.Fatal(err)
		}
		for rel, want := range map[string]string{"denova.game.json": "original source", ".git/config": "user repository"} {
			if data, err := os.ReadFile(filepath.Join(gws, filepath.FromSlash(rel))); err != nil || string(data) != want {
				t.Fatalf("restored %s = %q err=%v", rel, data, err)
			}
		}
	})
}

func newProjectFilesTest(t *testing.T, kind projectdomain.Type, opts ...ServiceOption) (*Service, string, string) {
	t.Helper()
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	reg := projectdomain.NewRegistry(filepath.Join(root, "denova"))
	rec, err := reg.Add(ws, kind, "Project")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.EnsureStore(rec); err != nil {
		t.Fatal(err)
	}
	svc := NewService(reg, opts...)
	t.Cleanup(svc.Close)
	return svc, rec.ID, ws
}

func mustWrite(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
