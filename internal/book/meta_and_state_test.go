package book

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/internal/book/lore"
)

func TestMetaStoreMigrationRelocationAndPrecedence(t *testing.T) {
	parent := t.TempDir()
	firstRoot, secondRoot := filepath.Join(parent, "first"), filepath.Join(parent, "second")
	contentRoot, stateRoot := filepath.Join(firstRoot, "projects", "portable-book"), filepath.Join(firstRoot, "stores", "Portable-Book")
	_ = os.MkdirAll(filepath.Join(firstRoot, "book_meta"), 0o700)
	_ = os.MkdirAll(contentRoot, 0o700)
	raw, _ := json.Marshal(StoredMeta{Path: `C:\old-root\Projects\Portable-Book`, BookMeta: BookMeta{Title: "Portable", Author: "Writer"}})
	_ = os.WriteFile(filepath.Join(firstRoot, "book_meta", "legacy.json"), raw, 0o600)
	if err := NewMetaStore(firstRoot).MigrateLegacy(contentRoot, stateRoot); err != nil {
		t.Fatal(err)
	}
	_ = os.Rename(firstRoot, secondRoot)
	relocated, err := NewMetaStore(secondRoot).Read(filepath.Join(secondRoot, "projects", "portable-book"), filepath.Join(secondRoot, "stores", "Portable-Book"))
	if err != nil || relocated.Title != "Portable" || relocated.Author != "Writer" {
		t.Fatalf("relocated=%#v err=%v", relocated, err)
	}
	var persisted map[string]any
	metaBytes, _ := os.ReadFile(filepath.Join(secondRoot, "stores", "Portable-Book", "meta.json"))
	_ = json.Unmarshal(metaBytes, &persisted)
	if _, hasPath := persisted["path"]; hasPath {
		t.Fatalf("persisted absolute path: %s", metaBytes)
	}

	// Write/read round-trip, CreatedAt preservation, user-data precedence over book.json, default title.
	root := t.TempDir()
	bookDir := filepath.Join(root, "book-name")
	_ = os.MkdirAll(bookDir, 0o755)
	store, sRoot := NewMetaStore(filepath.Join(root, "denova")), filepath.Join(root, "denova", "stores", "book")
	if def, err := store.Read(bookDir, filepath.Join(root, "missing-state")); err != nil || def.Title != "book-name" {
		t.Fatalf("default title: %#v err=%v", def, err)
	}
	_ = NewState(bookDir).WriteBookMeta(BookMeta{Title: "Legacy", Author: "LegacyA"})
	if leg, err := store.Read(bookDir, filepath.Join(root, "missing-state")); err != nil || leg.Title != "Legacy" {
		t.Fatalf("legacy read: %#v err=%v", leg, err)
	}
	first, err := store.Write(bookDir, sRoot, BookMeta{Title: "Current", Author: "CurrentA"})
	if err != nil || first.CreatedAt == "" {
		t.Fatalf("write: %#v err=%v", first, err)
	}
	second, err := store.Write(bookDir, sRoot, BookMeta{Title: "Updated"})
	if err != nil || second.CreatedAt != first.CreatedAt || second.UpdatedAt == "" {
		t.Fatalf("update timestamps: %#v", second)
	}
	if got, _ := store.Read(bookDir, sRoot); got.Title != "Updated" {
		t.Fatalf("precedence: %#v", got)
	}
}

func TestStateInitMigrationsAndBookMeta(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, LegacyBrainstormFileName), []byte("# 旧脑暴\n\n核心卖点"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, ".denova", "lore"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ".denova", "lore", "items.json"), []byte(`{"version":1,"items":[]}`), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, ".nova", "lore"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ".nova", "lore", "items.json"), []byte(`{"version":1,"items":[{"id":"hero","name":"林川"}]}`), 0o644)

	st := NewState(dir)
	if err := st.InitWorkspace(); err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{filepath.Join(st.SettingDir(), CharacterStatesFileName), st.SessionDir(), st.BackupDir(), filepath.Join(dir, LegacyBrainstormFileName)} {
		if _, err := os.Stat(absent); !os.IsNotExist(err) {
			t.Fatalf("unexpected path exists: %s", absent)
		}
	}
	if ideas, _ := os.ReadFile(st.IdeasPath()); !strings.Contains(string(ideas), "核心卖点") {
		t.Fatalf("brainstorm migration lost content: %q", ideas)
	}
	if loreData, _ := os.ReadFile(lore.ItemsPath(dir)); !strings.Contains(string(loreData), `"id": "hero"`) || !strings.Contains(string(loreData), `"version": 3`) {
		t.Fatalf("lore migration failed: %s", loreData)
	}

	// HasState & ReadWriteBookMeta.
	d2 := t.TempDir()
	s2 := NewState(d2)
	_ = os.MkdirAll(s2.SettingDir(), 0o755)
	_ = lore.NewStore(d2).Ensure()
	if s2.HasState() {
		t.Fatal("empty workspace should not have state")
	}
	_ = os.WriteFile(filepath.Join(s2.SettingDir(), CharacterStatesFileName), []byte("# 角色"), 0o644)
	if !s2.HasState() {
		t.Fatal("character-states.md should count as state")
	}
	if m := ReadBookMetaFromDir("/tmp/denova-nonexistent-book-dir"); m.Title != "denova-nonexistent-book-dir" {
		t.Fatalf("missing dir meta: %+v", m)
	}
	before := time.Now().Add(-time.Second)
	_ = s2.WriteBookMeta(BookMeta{Title: "T1", Author: "A1"})
	m1 := s2.ReadBookMeta()
	if m1.Title != "T1" || m1.CreatedAt == "" {
		t.Fatalf("meta1: %+v", m1)
	}
	if ts, err := time.Parse(time.RFC3339, m1.CreatedAt); err != nil || ts.Before(before) {
		t.Fatalf("created_at: %q err=%v", m1.CreatedAt, err)
	}
	_ = s2.WriteBookMeta(BookMeta{Title: "T2", CreatedAt: "2024-01-01T00:00:00Z"})
	if m2 := ReadBookMetaFromDir(d2); m2.Title != "T2" || m2.CreatedAt != "2024-01-01T00:00:00Z" {
		t.Fatalf("meta2: %+v", m2)
	}
}

func TestWorkspaceContextLazyIndexesStabilityBoundsAndRefresh(t *testing.T) {
	dir := t.TempDir()
	st := NewState(dir)
	_ = st.InitWorkspace()
	if ctx := st.WorkspaceContext(); ctx.Markdown() != "" {
		t.Fatalf("untouched workspace context not empty: %q", ctx.Markdown())
	}
	for p, body := range map[string]string{
		st.IdeasPath(): "IDEAS_LAZY", filepath.Join(st.SettingDir(), "outline.md"): "OUTLINE_LAZY",
		filepath.Join(st.SettingDir(), "progress.md"):               "PROGRESS_LAZY",
		filepath.Join(st.SettingDir(), CharacterStatesFileName):     "CHAR_LAZY",
		filepath.Join(st.ChapterGroupDir(), "group01-wasteland.md"): "GROUP_LAZY",
		filepath.Join(dir, "chapters", "ch00001-opening.md"):        "CHAP_LAZY",
	} {
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	ls := lore.NewStore(dir)
	_, _ = ls.Create(lore.ItemInput{ID: "res", Type: "character", Name: "Hero", LoadMode: lore.LoadModeResident, Content: "RES_INLINE"})
	_, _ = ls.Create(lore.ItemInput{ID: "man", Type: "location", Name: "Archive", LoadMode: lore.LoadModeManual, Content: "LORE_LAZY"})

	wc := st.WorkspaceContext()
	for _, want := range []string{`"ideas.md"`, `"setting/outline.md"`, "RES_INLINE", "Archive"} {
		if !strings.Contains(wc.Stable, want) {
			t.Fatalf("stable missing %q", want)
		}
	}
	for _, want := range []string{`"setting/progress.md"`, `"setting/character-states.md"`, `"chapters/ch00001-opening.md"`} {
		if !strings.Contains(wc.Dynamic, want) {
			t.Fatalf("dynamic missing %q", want)
		}
	}
	for _, lazy := range []string{"IDEAS_LAZY", "OUTLINE_LAZY", "PROGRESS_LAZY", "CHAR_LAZY", "GROUP_LAZY", "CHAP_LAZY", "LORE_LAZY"} {
		if strings.Contains(wc.Markdown(), lazy) {
			t.Fatalf("leaked lazy body %q", lazy)
		}
	}
	// Body-only changes must not alter index context.
	_ = os.WriteFile(filepath.Join(st.SettingDir(), "outline.md"), []byte("changed body"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "chapters", "ch00001-opening.md"), []byte("changed chapter"), 0o644)
	if after := st.WorkspaceContext(); after != wc {
		t.Fatal("body-only edit rotated workspace context")
	}
	// Nested chapter directory refresh even with preserved mtime, plus bounded counts.
	vol := filepath.Join(dir, "chapters", "v01")
	_ = os.MkdirAll(vol, 0o755)
	_ = os.WriteFile(filepath.Join(vol, "ch01.md"), []byte("1"), 0o600)
	_ = st.WorkspaceContext()
	info, _ := os.Stat(vol)
	_ = os.WriteFile(filepath.Join(vol, "ch02.md"), []byte("2"), 0o600)
	_ = os.Chtimes(vol, info.ModTime(), info.ModTime())
	if !strings.Contains(st.WorkspaceContext().Dynamic, "ch02.md") {
		t.Fatal("nested chapter add missed with preserved mtime")
	}
	for i := 1; i <= workspaceContextChapterGroupLimit+1; i++ {
		_ = os.WriteFile(filepath.Join(st.ChapterGroupDir(), fmt.Sprintf("group%02d.md", i)), []byte("p"), 0o644)
	}
	for i := 1; i <= workspaceContextChapterLimit+1; i++ {
		_ = os.WriteFile(filepath.Join(dir, "chapters", fmt.Sprintf("ch%05d.md", i)), []byte("p"), 0o644)
	}
	if dyn := st.WorkspaceContext().Dynamic; strings.Contains(dyn, "group01.md") || strings.Contains(dyn, "ch00001.md") || !strings.Contains(dyn, "ch00013.md") {
		t.Fatalf("bounds not enforced:\n%s", dyn)
	}
}
