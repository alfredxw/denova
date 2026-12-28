package projectfiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"denova/internal/assetstore"
	"denova/internal/book"
	"denova/internal/book/lore"
	projectdomain "denova/internal/project"
	workspacefs "denova/internal/workspace/fs"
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

func TestServiceResolvesTreeBranchesPaginationAndLimits(t *testing.T) {
	ctx := context.Background()

	t.Run("batched_chains_ignored_and_hidden", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		mustWrite(t, ws, "src/components/editor/main.ts", "export const value = 1\n")
		mustWrite(t, ws, "node_modules/pkg/index.js", "module.exports = 1\n")
		mustWrite(t, ws, ".env.example", "TOKEN=\n")

		res := must(svc.ResolveTree(ctx, id, TreeResolveRequest{
			Targets:                      []TreeResolveTarget{{ID: "root", Path: ""}, {ID: "source", Path: "src"}},
			FollowSingleChildDirectories: true,
		}))(t)
		if len(res.Results) != 2 || !res.Results[0].OK || !res.Results[1].OK {
			t.Fatalf("resolve failed: %#v", res)
		}
		root, src := res.Results[0].Directories, res.Results[1].Directories
		if len(root) != 4 || len(root[0].Entries) != 1 || root[0].Entries[0].Path != "src" || root[3].Entries[0].Path != "src/components/editor/main.ts" {
			t.Fatalf("unexpected root: %#v", root)
		}
		if len(src) != 3 || src[0].Path != "src" || src[1].Path != "src/components" || src[2].Path != "src/components/editor" || src[2].Entries[0].Path != "src/components/editor/main.ts" {
			t.Fatalf("unexpected chain: %#v", src)
		}
		all := must(svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, IncludeIgnored: true}))(t)
		if len(all.Results[0].Directories[0].Entries) != 2 || all.Results[0].Directories[0].Entries[0].Path != "node_modules" || !all.Results[0].Directories[0].Entries[0].Ignored {
			t.Fatalf("ignored dir missing: %#v", all)
		}
		if hidden := must(svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ".git"}}}))(t); hidden.Results[0].Code != "invalid_path" {
			t.Fatalf("hidden target: %#v", hidden)
		}
	})

	t.Run("recursive_within_and_beyond_limit", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		mustWrite(t, ws, "a/nested/one.md", "one")
		mustWrite(t, ws, "a/two.md", "two")
		mustWrite(t, ws, "b/three.md", "three")
		res := must(svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, Recursive: true}))(t)
		if len(res.Results) != 1 || !res.Results[0].OK {
			t.Fatalf("recursive failed: %#v", res)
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
		dirs := must(limited.ResolveTree(ctx, lid, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, Recursive: true}))(t).Results[0].Directories
		if len(dirs) != 2 || dirs[0].Path != "" || dirs[1].Path != "a" || dirs[1].ChildrenState != DirectoryChildrenPartial || len(dirs[1].Entries) != 1 || dirs[1].Continuation == "" {
			t.Fatalf("unexpected limited dirs: %#v", dirs)
		}
		if branch := must(limited.ResolveTree(ctx, lid, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "b"}}, Recursive: true}))(t); !branch.Results[0].OK || len(branch.Results[0].Directories) != 1 || branch.Results[0].Directories[0].Entries[0].Path != "b/three.md" {
			t.Fatalf("unresolved branch failed: %#v", branch)
		}
	})

	t.Run("pagination_stale_cursor_and_natural_order", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
			mustWrite(t, ws, name, name)
		}
		first := must(svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, EntryBudget: 2}))(t).Results[0].Directories[0]
		if first.ChildrenState != DirectoryChildrenPartial || len(first.Entries) != 2 || first.Continuation == "" {
			t.Fatalf("first page: %#v", first)
		}
		if p2 := must(svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "", Cursor: first.Continuation}}, EntryBudget: 2}))(t); p2.Results[0].Directories[0].ChildrenState != DirectoryChildrenComplete || p2.Results[0].Directories[0].Entries[0].Path != "c.txt" {
			t.Fatalf("second page: %#v", p2)
		}
		mustWrite(t, ws, "d.txt", "d")
		if stale := must(svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "", Cursor: first.Continuation}}}))(t); stale.Results[0].OK || stale.Results[0].Code != "cursor_stale" {
			t.Fatalf("stale cursor: %#v", stale)
		}

		wsvc, wid, wws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		for _, name := range []string{"第十一章-潮声.md", "第一章-开局.md", "序章.md", "第十章-交锋.md"} {
			mustWrite(t, wws, name, name)
		}
		d1 := must(wsvc.ResolveTree(ctx, wid, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: ""}}, EntryBudget: 2}))(t).Results[0].Directories[0]
		if got := []string{d1.Entries[0].Name, d1.Entries[1].Name}; !slices.Equal(got, []string{"序章.md", "第一章-开局.md"}) {
			t.Fatalf("writing page 1 = %v", got)
		}
		d2 := must(wsvc.ResolveTree(ctx, wid, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "", Cursor: d1.Continuation}}, EntryBudget: 2}))(t).Results[0].Directories[0]
		if got := []string{d2.Entries[0].Name, d2.Entries[1].Name}; !slices.Equal(got, []string{"第十章-交锋.md", "第十一章-潮声.md"}) {
			t.Fatalf("writing page 2 = %v", got)
		}
	})

	t.Run("partial_errors_budget_and_chain_bound", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		mustWrite(t, ws, "a/file.txt", "a")
		mustWrite(t, ws, "b/file.txt", "b")
		if r := must(svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{ID: "bad", Path: "../outside"}, {ID: "root", Path: ""}}}))(t); r.Results[0].Code != "invalid_path" || !r.Results[1].OK {
			t.Fatalf("partial target error: %#v", r)
		}
		if r := must(svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "a"}, {Path: "b"}}, EntryBudget: 1}))(t); !r.Results[0].OK || r.Results[1].Code != "budget_exhausted" {
			t.Fatalf("budget error: %#v", r)
		}
		cpath := ""
		for i := range maximumResolvedDirChain + 8 {
			cpath = filepath.Join(cpath, fmt.Sprintf("dir-%03d", i))
		}
		mustWrite(t, ws, filepath.Join(cpath, "leaf.txt"), "leaf")
		dirs := must(svc.ResolveTree(ctx, id, TreeResolveRequest{Targets: []TreeResolveTarget{{Path: "dir-000"}}, FollowSingleChildDirectories: true}))(t).Results[0].Directories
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

	if resolved, canon := must(svc.ResolveHostPath(id, "src/main.ts"))(t), must(filepath.EvalSymlinks(ws))(t); resolved != filepath.Join(canon, "src", "main.ts") {
		t.Fatalf("host path = %q", resolved)
	}
	if _, err := svc.ResolveHostPath(id, "../outside.md"); err == nil {
		t.Fatal("parent traversal should fail")
	}

	doc := must(svc.ReadFile(ctx, id, "src/main.ts"))(t)
	if doc.Content != "before\n" || doc.Kind != DocumentText || !doc.Editable {
		t.Fatalf("read text: %#v", doc)
	}
	if saved := must(svc.SaveFile(ctx, id, SaveRequest{Path: "src/main.ts", Content: "after\n", BaseRevision: doc.Revision}))(t); !saved.Changed || saved.Revision == doc.Revision {
		t.Fatalf("save: %#v", saved)
	}
	var fsErr *workspacefs.Error
	if _, err := svc.SaveFile(ctx, id, SaveRequest{Path: "src/main.ts", Content: "stale\n", BaseRevision: doc.Revision}); !errors.As(err, &fsErr) || fsErr.Code != workspacefs.ErrorCodeRevisionConflict {
		t.Fatalf("expected revision conflict, got %v", err)
	}

	if img := must(svc.ReadFile(ctx, id, "cover.png"))(t); img.Kind != DocumentImage || img.Editable {
		t.Fatalf("raster read: %#v", img)
	}
	if _, ct, err := svc.ReadAsset(ctx, id, "cover.png"); err != nil || ct != "image/png" {
		t.Fatalf("raster asset: %q err=%v", ct, err)
	}
	if svg := must(svc.ReadFile(ctx, id, "diagram.svg"))(t); svg.Kind != DocumentText || !svg.Editable {
		t.Fatalf("svg read: %#v", svg)
	}
	for _, bad := range []string{"diagram.svg", "images/../cover.png"} {
		if _, _, err := svc.ReadAsset(ctx, id, bad); err == nil {
			t.Fatalf("ReadAsset(%q) should fail", bad)
		}
	}

	mustWrite(t, ws, "existing.txt", "existing")
	ops := must(svc.ApplyOperations(ctx, id, []Operation{
		{ID: "create", Kind: OperationCreate, Path: "created.txt", Type: "file", Content: "created"},
		{ID: "dup", Kind: OperationCreate, Path: "existing.txt", Type: "file"},
		{ID: "rename", Kind: OperationRename, Path: "created.txt", NewName: "renamed.txt"},
	}))(t)
	if len(ops) != 3 || !ops[0].OK || ops[1].Code != "target_exists" || !ops[2].OK {
		t.Fatalf("ops: %#v", ops)
	}
	if data := must(os.ReadFile(filepath.Join(ws, "renamed.txt")))(t); string(data) != "created" {
		t.Fatalf("renamed content=%q", data)
	}
}

func TestServiceSymlinkBoundaries(t *testing.T) {
	ctx := context.Background()
	svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
	external := filepath.Join(t.TempDir(), "external")
	mustOK(t, os.MkdirAll(external, 0o755))
	target := filepath.Join(external, "keep.txt")
	mustOK(t, os.WriteFile(target, []byte("keep"), 0o644))
	if err := os.Symlink(external, filepath.Join(ws, "linked")); err != nil {
		t.Skipf("create symlink: %v", err)
	}

	if escape := must(svc.ApplyOperations(ctx, id, []Operation{{Kind: OperationCreate, Path: "linked/outside.txt", Type: "file", Content: "escaped"}}))(t); len(escape) != 1 || escape[0].Code != "symlink_path" {
		t.Fatalf("escape result: %#v", escape)
	}
	if _, err := os.Stat(filepath.Join(external, "outside.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("escaped outside root: %v", err)
	}

	manage := must(svc.ApplyOperations(ctx, id, []Operation{
		{Kind: OperationRename, Path: "linked", NewName: "renamed"},
		{Kind: OperationMove, Path: "renamed", To: "folder/moved"},
		{Kind: OperationDelete, Path: "folder/moved"},
	}))(t)
	if len(manage) != 3 || !manage[0].OK || !manage[1].OK || !manage[2].OK {
		t.Fatalf("symlink ops: %#v", manage)
	}
	if data := must(os.ReadFile(target))(t); string(data) != "keep" {
		t.Fatalf("symlink target changed: %q", data)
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
			mustOK(t, book.NewState(ws).InitWorkspace())
		}
		reg := projectdomain.NewRegistry(filepath.Join(root, "denova"))
		rec := must(reg.Add(wsA, projectdomain.TypeBook, "Book"))(t)
		layout := must(reg.EnsureStore(rec))(t)
		svc := NewService(reg)
		t.Cleanup(svc.Close)

		mustWrite(t, wsA, "chapters/ch01.md", "before\n")
		doc := must(svc.ReadFile(ctx, rec.ID, "chapters/ch01.md"))(t)
		_ = must(svc.SaveFile(ctx, rec.ID, SaveRequest{Path: "chapters/ch01.md", Content: "after\n", BaseRevision: doc.Revision}))(t)
		svc.versions.mu.Lock()
		cached := svc.versions.entries[rec.ID]
		svc.versions.mu.Unlock()
		if cached.service == nil || filepath.Clean(cached.workspace) != filepath.Clean(rec.WorkspacePath) {
			t.Fatalf("scheduler not cached: %#v", cached)
		}

		first := must(svc.CreateVersion(ctx, rec.ID, "before relink", book.VersionSourceManual))(t)
		if first.Version == nil {
			t.Fatalf("create version: %#v", first)
		}
		svc.CloseProject(rec.ID)
		_ = must(reg.Relink(rec.ID, wsB))(t)
		mustWrite(t, wsB, "chapters/ch01.md", "after relink\n")
		if hist := must(svc.VersionHistory(rec.ID, 10))(t); len(hist) != 1 || hist[0].ID != first.Version.ID {
			t.Fatalf("history after relink: %#v", hist)
		}
		if second := must(svc.CreateVersion(ctx, rec.ID, "after relink", book.VersionSourceManual))(t); second.Version == nil {
			t.Fatalf("second version: %#v", second)
		}
		if hist := must(svc.VersionHistory(rec.ID, 10))(t); len(hist) != 2 {
			t.Fatalf("history after second: %#v", hist)
		}
		_ = must(os.Stat(layout.VersionRepositoryDir()))(t)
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
		mustOK(t, os.MkdirAll(filepath.Join(profiles, "main"), 0o755))
		reg := projectdomain.NewRegistry(dataDir)
		rec := must(reg.EnsureAgents(profiles))(t)
		layout := must(reg.EnsureStore(rec))(t)
		svc := NewService(reg)
		t.Cleanup(svc.Close)
		mustWrite(t, profiles, "main/general.toml", "enabled = true\n")
		created := must(svc.CreateVersion(ctx, rec.ID, "Initial profiles", book.VersionSourceManual))(t)
		if created.Version == nil {
			t.Fatalf("agents version: %#v", created)
		}
		if hist := must(svc.VersionHistory(rec.ID, 10))(t); len(hist) != 1 || hist[0].ID != created.Version.ID {
			t.Fatalf("agents history: %#v", hist)
		}
		_ = must(os.Stat(layout.VersionRepositoryDir()))(t)
		if _, err := os.Stat(filepath.Join(profiles, ".git")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected .git in profiles")
		}

		gsvc, gid, gws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		mustWrite(t, gws, "denova.game.json", "original source")
		mustWrite(t, gws, ".git/config", "user repository")
		gv := must(gsvc.CreateVersion(ctx, gid, "Initial source", book.VersionSourceManual))(t)
		if gv.Version == nil {
			t.Fatalf("general version: %#v", gv)
		}
		mustWrite(t, gws, "denova.game.json", "changed source")
		_ = must(gsvc.RestoreVersion(ctx, gid, gv.Version.ID, []string{"denova.game.json"}))(t)
		for rel, want := range map[string]string{"denova.game.json": "original source", ".git/config": "user repository"} {
			if data := must(os.ReadFile(filepath.Join(gws, filepath.FromSlash(rel))))(t); string(data) != want {
				t.Fatalf("restored %s = %q", rel, data)
			}
		}
	})
}

func TestServiceSearchAndReplaceIsolateBookManagedStructuredStores(t *testing.T) {
	ctx := context.Background()

	t.Run("book_project_protects_managed_json_stores", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeBook)
		mustOK(t, book.NewState(ws).InitWorkspace())

		loreStore := lore.NewStore(ws)
		_ = must(loreStore.Create(lore.ItemInput{ID: "hero", Name: "Lin Chuan", Type: "character", Content: `Carries "items" in pocket.`}))(t)
		loreRawBefore := string(must(os.ReadFile(filepath.Join(ws, filepath.FromSlash(lore.ItemsRelativePath))))(t))

		managed := map[string]string{
			"setting/lore/backups/categories-migration-1.json":  `{"version":2,"items":[{"id":"hero","name":"items"}]}`,
			"setting/interactive-openings.json":                 `{"version":1,"items":[{"title":"items"}]}`,
			"interactive/story/index.json":                      `{"version":2,"current_story_id":"s1","stories":[{"id":"s1","title":"items"}]}`,
			"interactive/story-schema/story-1-actor-state.json": `{"version":1,"items":[{"id":"hp"}]}`,
			"assets/lore/meta.json":                             `{"version":1,"files":{"hero.png":{"prompt":"items"}}}`,
			"assets/game/story-1/meta.json":                     `{"version":1,"files":{"scene.png":{"prompt":"items"}}}`,
			"book.json":                                         `{"title":"items"}`,
		}
		for rel, content := range managed {
			mustWrite(t, ws, rel, content)
		}
		mustWrite(t, ws, "chapters/ch01.md", `He said "items" loudly.`)
		mustWrite(t, ws, "setting/outline.md", `Outline mentions "items".`)
		mustWrite(t, ws, "notes/custom.json", `{"note":"items"}`)

		// Search in Book projects excludes managed JSON stores.
		for _, q := range []string{`"`, "items"} {
			results := must(svc.Search(ctx, id, q, 100, book.SearchOptions{}))(t)
			if len(results) == 0 {
				t.Fatalf("expected search hits for %q", q)
			}
			for _, hit := range results {
				if book.IsManagedStructuredPath(hit.Path) {
					t.Fatalf("search(%q) unexpectedly matched managed path %q", q, hit.Path)
				}
			}
		}

		// Replace straight quotes with curly quotes and replace key-like word "items".
		quoteRes := must(svc.Replace(ctx, id, ReplaceRequest{Query: `"`, Replacement: "“"}))(t)
		if quoteRes.TotalReplacements == 0 {
			t.Fatal("expected quote replacements in editable files")
		}
		for _, f := range quoteRes.Files {
			if book.IsManagedStructuredPath(f.Path) {
				t.Fatalf("quote replace modified managed path %q", f.Path)
			}
		}
		wordRes := must(svc.Replace(ctx, id, ReplaceRequest{Query: "items", Replacement: "artifacts"}))(t)
		if wordRes.TotalReplacements == 0 {
			t.Fatal("expected word replacements in editable files")
		}

		// User-editable files were updated as expected.
		ch01 := string(must(os.ReadFile(filepath.Join(ws, "chapters/ch01.md")))(t))
		if ch01 != "He said “artifacts“ loudly." {
			t.Fatalf("chapters/ch01.md = %q", ch01)
		}
		outline := string(must(os.ReadFile(filepath.Join(ws, "setting/outline.md")))(t))
		if !strings.Contains(outline, "“artifacts“") {
			t.Fatalf("setting/outline.md = %q", outline)
		}

		// Managed Lore store and every managed JSON file remain untouched and valid.
		loreRawAfter := string(must(os.ReadFile(filepath.Join(ws, filepath.FromSlash(lore.ItemsRelativePath))))(t))
		if loreRawAfter != loreRawBefore {
			t.Fatalf("lore store modified by raw replace:\nbefore=%s\nafter=%s", loreRawBefore, loreRawAfter)
		}
		_ = must(lore.DecodeCollection([]byte(loreRawAfter)))(t)
		for rel, want := range managed {
			got := string(must(os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel))))(t))
			if got != want {
				t.Fatalf("managed file %s was corrupted by replace: got=%q want=%q", rel, got, want)
			}
			var decoded any
			mustOK(t, json.Unmarshal([]byte(got), &decoded))
			if assetstore.IsMetadata(rel) {
				_ = must(assetstore.DecodeMetadata([]byte(got)))(t)
			}
		}
	})

	t.Run("general_project_still_searches_and_replaces_user_json", func(t *testing.T) {
		svc, id, ws := newProjectFilesTest(t, projectdomain.TypeGeneral)
		mustWrite(t, ws, "package.json", `{"name":"old-pkg"}`)
		mustWrite(t, ws, "book.json", `{"title":"old-pkg"}`)
		mustWrite(t, ws, "interactive/config.json", `{"entry":"old-pkg"}`)

		hits := must(svc.Search(ctx, id, "old-pkg", 100, book.SearchOptions{}))(t)
		if len(hits) != 3 {
			t.Fatalf("general project hits = %+v", hits)
		}
		res := must(svc.Replace(ctx, id, ReplaceRequest{Query: "old-pkg", Replacement: "new-pkg"}))(t)
		if len(res.Files) != 3 || res.TotalReplacements != 3 {
			t.Fatalf("general project replace = %+v", res)
		}
		for _, rel := range []string{"package.json", "book.json", "interactive/config.json"} {
			if got := string(must(os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel))))(t)); !strings.Contains(got, "new-pkg") {
				t.Fatalf("general project %s not replaced: %q", rel, got)
			}
		}
	})
}

type stubVersionSettingsProvider struct {
	settings map[string]book.VersionAutoSettings
	calls    []string
}

func (p *stubVersionSettingsProvider) ProjectVersionAutoSettings(projectID, _, _ string) book.VersionAutoSettings {
	p.calls = append(p.calls, projectID)
	if s, ok := p.settings[projectID]; ok {
		return s
	}
	return book.DefaultVersionAutoSettings()
}

func TestConfigureAutoVersionOnlyTouchesOpenProjects(t *testing.T) {
	root := t.TempDir()
	ws1, ws2 := filepath.Join(root, "book-1"), filepath.Join(root, "book-2")
	mustOK(t, os.MkdirAll(ws1, 0o755))
	mustOK(t, os.MkdirAll(ws2, 0o755))
	reg := projectdomain.NewRegistry(filepath.Join(root, "denova"))
	rec1 := must(reg.Add(ws1, projectdomain.TypeBook, "Book 1"))(t)
	rec2 := must(reg.Add(ws2, projectdomain.TypeBook, "Book 2"))(t)
	_ = must(reg.EnsureStore(rec1))(t)
	_ = must(reg.EnsureStore(rec2))(t)

	provider := &stubVersionSettingsProvider{settings: map[string]book.VersionAutoSettings{
		rec1.ID: {TimedEnabled: true, TimedIntervalMinutes: 10},
		rec2.ID: {TimedEnabled: true, TimedIntervalMinutes: 10},
	}}
	svc := NewServiceWithVersioning(reg, provider)
	t.Cleanup(svc.Close)

	// Open only Book 1; Book 2 stays unvisited.
	res1 := must(svc.ProjectVersions(rec1.ID))(t)
	provider.calls = nil
	provider.settings[rec1.ID] = book.VersionAutoSettings{TimedEnabled: false, TimedIntervalMinutes: 30}

	svc.ConfigureAutoVersion(rec2.ID)
	if len(provider.calls) != 0 {
		t.Fatalf("ConfigureAutoVersion lazily opened unvisited project: calls=%v", provider.calls)
	}
	svc.ConfigureAllAutoVersions()
	if !slices.Equal(provider.calls, []string{rec1.ID}) {
		t.Fatalf("ConfigureAllAutoVersions calls = %v, want [%s]", provider.calls, rec1.ID)
	}
	if _, ok := svc.versions.lookup(rec2.ID); ok {
		t.Fatal("Book 2 should remain unopened after ConfigureAllAutoVersions")
	}
	if got := must(svc.ProjectVersions(rec1.ID))(t).VersionService; got != res1.VersionService {
		t.Fatalf("Book 1 VersionService replaced unexpectedly: got=%p want=%p", got, res1.VersionService)
	}
}

func newProjectFilesTest(t *testing.T, kind projectdomain.Type, opts ...ServiceOption) (*Service, string, string) {
	t.Helper()
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	mustOK(t, os.MkdirAll(ws, 0o755))
	reg := projectdomain.NewRegistry(filepath.Join(root, "denova"))
	rec := must(reg.Add(ws, kind, "Project"))(t)
	_ = must(reg.EnsureStore(rec))(t)
	svc := NewService(reg, opts...)
	t.Cleanup(svc.Close)
	return svc, rec.ID, ws
}

func mustWrite(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	mustOK(t, os.MkdirAll(filepath.Dir(p), 0o755))
	mustOK(t, os.WriteFile(p, []byte(content), 0o644))
}
