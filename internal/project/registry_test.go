package project

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"denova/internal/book"
)

func mustMkdir(t testing.TB, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func mustAdd(t testing.TB, r *Registry, path string, kind Type, name string) Record {
	t.Helper()
	rec, err := r.Add(path, kind, name)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func readJSON(t *testing.T, path string, dst any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatal(err)
	}
}

func resolvedPath(t *testing.T, p string) string {
	t.Helper()
	res, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(res)
}

func TestRegistryManagedRelocationAndForeignExternalVerbatim(t *testing.T) {
	parent := t.TempDir()
	firstRoot, secondRoot := filepath.Join(parent, "first-root"), filepath.Join(parent, "second-root")
	workspace := filepath.Join(firstRoot, ContentDirectoryName, "Portable Book")
	mustMkdir(t, workspace)

	r1 := NewRegistry(firstRoot)
	created := mustAdd(t, r1, workspace, TypeGeneral, "Portable")
	if created.Location.Kind != LocationManaged || created.Location.Path != "projects/Portable Book" {
		t.Fatalf("managed location = %#v", created.Location)
	}
	l1, err := r1.EnsureStore(created)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(l1.StoreRoot, "marker.txt"), []byte("portable\n"), 0o600)
	if err := os.Rename(firstRoot, secondRoot); err != nil {
		t.Fatal(err)
	}
	r2 := NewRegistry(secondRoot)
	relocated, err := r2.Get(created.ID)
	wantWS := filepath.Join(secondRoot, ContentDirectoryName, "Portable Book")
	if err != nil || relocated.ID != created.ID || relocated.WorkspacePath != resolvedPath(t, wantWS) || relocated.Status != StatusAvailable {
		t.Fatalf("relocated = %#v err=%v", relocated, err)
	}
	l2, err := r2.Layout(relocated)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(l2.StoreRoot, "marker.txt")); err != nil || string(data) != "portable\n" {
		t.Fatalf("store data=%q err=%v", data, err)
	}
	var persisted registryData
	readJSON(t, filepath.Join(secondRoot, "projects.json"), &persisted)
	if len(persisted.Projects) != 1 || persisted.Projects[0].WorkspacePath != "" {
		t.Fatalf("persisted absolute path: %#v", persisted.Projects)
	}

	// Foreign external location preserved verbatim
	denovaDir := t.TempDir()
	foreign := `C:\Users\writer\Novel`
	if runtime.GOOS == "windows" {
		foreign = "/Users/writer/Novel"
	}
	if err := NewRegistry(denovaDir).saveLocked(registryData{
		Version:  registryVersion,
		Projects: []Record{{ID: "project-external", Type: TypeGeneral, Name: "External", StoreDirName: "External", Location: ProjectLocation{Kind: LocationExternal, Path: foreign}}},
	}); err != nil {
		t.Fatal(err)
	}
	rec, err := NewRegistry(denovaDir).Get("project-external")
	if err != nil || rec.Location.Path != foreign || rec.WorkspacePath != foreign || rec.Status != StatusMissing {
		t.Fatalf("foreign external = %#v err=%v", rec, err)
	}
	readJSON(t, filepath.Join(denovaDir, "projects.json"), &persisted)
	if persisted.Projects[0].Location.Path != foreign || persisted.Projects[0].WorkspacePath != "" {
		t.Fatalf("foreign external mutated: %#v", persisted.Projects[0])
	}
}

func TestRegistryIdentityRelinkArchiveAndConflicts(t *testing.T) {
	r := NewRegistry(t.TempDir())
	first, second := filepath.Join(t.TempDir(), "first"), filepath.Join(t.TempDir(), "second")
	mustMkdir(t, first, second)
	rec := mustAdd(t, r, first, TypeGeneral, "General work")
	origID, origStore := rec.ID, rec.StoreDirName
	if rec.Type != TypeGeneral || rec.Status != StatusAvailable {
		t.Fatalf("unexpected new project: %#v", rec)
	}
	if _, err := r.Rename(origID, "Renamed"); err != nil {
		t.Fatal(err)
	}
	rec, err := r.Relink(origID, second)
	if err != nil {
		t.Fatal(err)
	}
	canonSecond, _ := canonicalDirectory(second, true)
	if rec.ID != origID || rec.StoreDirName != origStore || rec.Name != "Renamed" || rec.WorkspacePath != canonSecond {
		t.Fatalf("identity changed across relink: %#v", rec)
	}
	if layout, err := r.Layout(rec); err != nil || filepath.Base(layout.StoreRoot) != origStore {
		t.Fatalf("store dir changed: %#v err=%v", layout, err)
	}

	// Original directory can be reused for a new Project after relink
	reused := mustAdd(t, r, first, TypeGeneral, "Second")
	if reused.ID == origID {
		t.Fatalf("reused directory inherited ID %s", origID)
	}
	// Missing & archived status
	_ = os.Remove(second)
	if got, err := r.Get(origID); err != nil || got.Status != StatusMissing {
		t.Fatalf("expected StatusMissing, got %#v err=%v", got, err)
	}
	if archived, err := r.Archive(origID); err != nil || archived.Status != StatusArchived {
		t.Fatalf("expected StatusArchived, got %#v err=%v", archived, err)
	}

	// Reject relink onto archived path & type conflicts
	r2 := NewRegistry(t.TempDir())
	p1, p2 := filepath.Join(t.TempDir(), "p1"), filepath.Join(t.TempDir(), "p2")
	mustMkdir(t, p1, p2)
	a, b := mustAdd(t, r2, p1, TypeBook, "Book"), mustAdd(t, r2, p2, TypeGeneral, "General")
	if _, err := r2.Add(p1, TypeGeneral, "Conflict"); err == nil {
		t.Fatal("accepted conflicting type add")
	}
	if _, err := r2.Archive(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.Relink(b.ID, p1); err == nil {
		t.Fatal("relink stole archived path")
	}
	if list, err := r2.List(true); err != nil || len(list) != 2 {
		t.Fatalf("expected 2 records, got %#v err=%v", list, err)
	}
}

func TestRegistryStoreDirsAgentsRootOrderAndBooks(t *testing.T) {
	// Store directory naming & collision validation
	for input, want := range map[string]string{
		" My Project ": "My-Project", "我的/小说": "我的-小说", "✨": "Project",
		"CON": "Project-CON", "COM¹": "Project-COM¹", "Cafe\u0301": "Café",
	} {
		if got := storeDirNameBase(input); got != want {
			t.Errorf("storeDirNameBase(%q)=%q want %q", input, got, want)
		}
	}
	if err := validateStoreDirNames([]Record{
		{ID: "project-one", Type: TypeGeneral, StoreDirName: "Book"},
		{ID: "project-two", Type: TypeGeneral, StoreDirName: "book"},
	}); err == nil {
		t.Fatal("accepted case-insensitive store dir collision")
	}

	r := NewRegistry(t.TempDir())
	addNamed := func(name string) Record { return mustAdd(t, r, t.TempDir(), TypeGeneral, name) }
	s1, s2 := addNamed("我的 小说"), addNamed("我的-小说")
	_, _ = r.Archive(s1.ID)
	s3, res, s4 := addNamed("我的小说"), addNamed("CON"), addNamed("我的 小说")
	if s1.StoreDirName != "我的-小说" || s2.StoreDirName != "我的-小说-2" || s3.StoreDirName != "我的小说" || res.StoreDirName != "Project-CON" || s4.StoreDirName != "我的-小说-3" {
		t.Fatalf("unexpected store dirs: %q %q %q %q %q", s1.StoreDirName, s2.StoreDirName, s3.StoreDirName, res.StoreDirName, s4.StoreDirName)
	}

	// EnsureAgents + Denova root isolation + manual order + books/reorderBooks/BookCreationParent
	denovaDir := t.TempDir()
	agentsRoot := filepath.Join(denovaDir, "agents")
	mustMkdir(t, agentsRoot)
	ra := NewRegistry(denovaDir)
	ag1, err := ra.EnsureAgents(agentsRoot)
	ag2, err2 := ra.EnsureAgents(agentsRoot)
	if err != nil || err2 != nil || ag1.ID != AgentsProjectID || ag2.ID != ag1.ID || ag2.Type != TypeAgents || ag2.Name != "Agents" {
		t.Fatalf("EnsureAgents failed: %#v %#v %v %v", ag1, ag2, err, err2)
	}
	if _, err := ra.Rename(ag1.ID, "X"); err == nil {
		t.Fatal("renamed Agents")
	}
	if _, err := ra.Archive(ag1.ID); err == nil {
		t.Fatal("archived Agents")
	}

	// Denova root not exposed unless added; EnsureBook deduplicates aliases
	rRoot := NewRegistry(t.TempDir())
	if list, _ := rRoot.List(false); len(list) != 0 {
		t.Fatalf("root exposed implicitly: %#v", list)
	}
	addedRoot := mustAdd(t, rRoot, rRoot.denovaDir, TypeGeneral, "Denova data")
	if addedRoot.Type != TypeGeneral {
		t.Fatalf("unexpected root add: %#v", addedRoot)
	}
	bookDir := filepath.Join(t.TempDir(), "workspace")
	mustMkdir(t, filepath.Join(bookDir, ".denova"))
	rBook := NewRegistry(t.TempDir())
	createdBook, err := rBook.EnsureBook(bookDir)
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := rBook.List(false); len(list) != 1 || list[0].ID != createdBook.ID {
		t.Fatalf("EnsureBook duplicated: %#v", list)
	}

	// Books filtering, Reorder, ReorderBooks, BookCreationParent
	rb := NewRegistry(t.TempDir())
	bA, gB, bC, bMiss := filepath.Join(t.TempDir(), "a-book"), filepath.Join(t.TempDir(), "b-gen"), filepath.Join(t.TempDir(), "c-book"), filepath.Join(t.TempDir(), "missing")
	mustMkdir(t, bA, gB, bC, bMiss)
	recA, recG, recC := mustAdd(t, rb, bA, TypeBook, "A"), mustAdd(t, rb, gB, TypeGeneral, "B"), mustAdd(t, rb, bC, TypeBook, "C")
	_ = mustAdd(t, rb, bMiss, TypeBook, "Missing")
	_ = os.Remove(bMiss)
	if books, err := rb.Books(); err != nil || len(books) != 2 {
		t.Fatalf("Books = %#v err=%v", books, err)
	}
	if err := rb.ReorderBooks([]string{bC, bA}); err != nil {
		t.Fatal(err)
	}
	if ord, _ := rb.List(false); ord[0].ID != recC.ID || ord[1].ID != recG.ID || ord[2].ID != recA.ID || rb.SortMode() != SortManual {
		t.Fatalf("ReorderBooks = %#v sort=%s", ord, rb.SortMode())
	}
	if err := rb.Reorder([]string{recG.ID, recA.ID, recC.ID}); err != nil {
		t.Fatal(err)
	}
	if ord, _ := rb.List(false); ord[0].ID != recG.ID || ord[1].ID != recA.ID || ord[2].ID != recC.ID {
		t.Fatalf("Reorder = %#v", ord)
	}
	dd := t.TempDir()
	if p, err := BookCreationParent(dd, dd); err != nil || p != filepath.Join(dd, ContentDirectoryName) {
		t.Fatalf("BookCreationParent(dataDir)=%q err=%v", p, err)
	}
	custom := filepath.Join(t.TempDir(), "custom")
	if p, err := BookCreationParent(custom, dd); err != nil || p != custom {
		t.Fatalf("BookCreationParent(custom)=%q err=%v", p, err)
	}
}

func TestClassificationAndRepairSafety(t *testing.T) {
	for _, tc := range []struct {
		name, stateDir, reg string
		book                bool
		want                Type
	}{
		{"plain general", "", "", false, TypeGeneral},
		{"chapters book", "", "", true, TypeBook},
		{"current user data", ".denova", "projects.json", false, TypeGeneral},
		{"released user data", ".nova", "books.json", false, TypeGeneral},
		{"current Book state", ".denova", "", false, TypeBook},
		{"released Book state", ".nova", "", false, TypeBook},
		{"Book with user data", ".denova", "projects.json", true, TypeBook},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			if tc.stateDir != "" {
				mustMkdir(t, filepath.Join(ws, tc.stateDir))
				if tc.reg != "" {
					_ = os.WriteFile(filepath.Join(ws, tc.stateDir, tc.reg), []byte("{}"), 0o600)
				}
			}
			if tc.book {
				mustMkdir(t, filepath.Join(ws, "chapters"))
			}
			if got, err := DetectType(ws); err != nil || got != tc.want {
				t.Fatalf("DetectType=%q err=%v want %q", got, err, tc.want)
			}
		})
	}

	// Repair requires backup
	ws, dataRoot := t.TempDir(), t.TempDir()
	r := NewRegistry(dataRoot)
	rec := mustAdd(t, r, ws, TypeBook, "Code")
	mustMkdir(t, filepath.Join(ws, ".denova"))
	_ = os.WriteFile(filepath.Join(ws, ".denova", "projects.json"), []byte("{}"), 0o600)
	regPath := filepath.Join(dataRoot, "projects.json")
	before, _ := os.ReadFile(regPath)
	_ = os.WriteFile(filepath.Join(dataRoot, "backups"), []byte("blocked"), 0o600)
	if _, err := NewRegistry(dataRoot).Get(rec.ID); err == nil {
		t.Fatal("classification repair proceeded without backup")
	}
	if after, _ := os.ReadFile(regPath); !bytes.Equal(after, before) {
		t.Fatal("failed repair mutated registry")
	}

	// Keeps completed Books and Book content
	for _, completed := range []bool{false, true} {
		ws2, dr2 := t.TempDir(), t.TempDir()
		r2 := NewRegistry(dr2)
		rec2 := mustAdd(t, r2, ws2, TypeBook, "Book")
		if completed {
			if _, err := r2.EnsureStore(rec2); err != nil {
				t.Fatal(err)
			}
		} else {
			mustMkdir(t, filepath.Join(ws2, "chapters"))
		}
		mustMkdir(t, filepath.Join(ws2, ".denova"))
		_ = os.WriteFile(filepath.Join(ws2, ".denova", "projects.json"), []byte("{}"), 0o600)
		if loaded, err := NewRegistry(dr2).Get(rec2.ID); err != nil || loaded.Type != TypeBook {
			t.Fatalf("existing Book changed type: %#v %v", loaded, err)
		}
	}
}

func TestCreateDirectoryCacheAndStoreMigration(t *testing.T) {
	// CreateDirectory portability & collision guard
	root := t.TempDir()
	r := NewRegistry(root)
	rec, err := r.CreateDirectory(CreateDirectoryRequest{Name: "Garden"})
	if err != nil || rec.Type != TypeGeneral || rec.Location.Kind != LocationManaged || rec.Location.Path != "projects/Garden" {
		t.Fatalf("CreateDirectory = %#v err=%v", rec, err)
	}
	noteFile := filepath.Join(rec.WorkspacePath, "notes.md")
	_ = os.WriteFile(noteFile, []byte("Keep this source"), 0o600)
	if _, err := r.CreateDirectory(CreateDirectoryRequest{Name: "Garden"}); err == nil {
		t.Fatal("reused existing dir")
	}
	if content, _ := os.ReadFile(noteFile); string(content) != "Keep this source" {
		t.Fatalf("source mutated: %q", content)
	}
	if _, err := r.CreateDirectory(CreateDirectoryRequest{Name: "../escape"}); err == nil {
		t.Fatal("accepted traversal")
	}
	moved := filepath.Join(t.TempDir(), "moved")
	_ = os.Rename(root, moved)
	if loaded, _, err := NewRegistry(moved).Resolve(rec.ID, true); err != nil || loaded.StoreDirName != rec.StoreDirName || loaded.Location != rec.Location {
		t.Fatalf("relocation failed: %#v %v", loaded, err)
	}

	// Malformed external project archive + unsupported receipt + concurrent EnsureStore
	rBad := NewRegistry(t.TempDir())
	_ = rBad.saveLocked(registryData{
		Version: registryVersion,
		Projects: []Record{{ID: "project-broken-path", Type: TypeBook, Name: "Book", StoreDirName: "Book",
			Location: ProjectLocation{Kind: LocationExternal, Path: `D:\mnt\d\Code\denova\D:\mnt\d\Code\denova\.denova\projects\Book`}}},
	})
	badRec, badLayout, err := rBad.Resolve("project-broken-path", false)
	if err != nil || badRec.Status != StatusMissing {
		t.Fatalf("bad external = %#v %v", badRec, err)
	}
	if _, err := os.Stat(badLayout.StoreRoot); !os.IsNotExist(err) {
		t.Fatal("malformed external opened store")
	}
	if arch, err := rBad.Archive("project-broken-path"); err != nil || arch.Status != StatusArchived {
		t.Fatalf("archive failed: %#v %v", arch, err)
	}

	rMig := NewRegistry(t.TempDir())
	mRec := mustAdd(t, rMig, t.TempDir(), TypeBook, "Book")
	mLayout, _ := rMig.Layout(mRec)
	mustMkdir(t, mLayout.StoreRoot)
	_ = os.WriteFile(filepath.Join(mLayout.StoreRoot, "migration.json"), []byte("{\"version\":1}\n"), 0o600)
	if _, err := rMig.EnsureStore(mRec); err == nil || !strings.Contains(err.Error(), "does not match supported version") {
		t.Fatalf("expected version error, got %v", err)
	}

	rConc := NewRegistry(t.TempDir())
	cRec := mustAdd(t, rConc, t.TempDir(), TypeBook, "Book")
	const callers = 16
	start, errs := make(chan struct{}), make([]error, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := range callers {
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = rConc.EnsureStore(cRec)
		}()
	}
	close(start)
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("caller %d failed: %v", i, e)
		}
	}

	// Read cache invalidation, receipt recheck, and slice ownership
	cRoot := t.TempDir()
	cWS := filepath.Join(cRoot, "projects", "Book")
	mustMkdir(t, cWS)
	rCache := NewRegistry(cRoot)
	recC := mustAdd(t, rCache, cWS, TypeBook, "Before")
	_, layoutC, err := rCache.Resolve(recC.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(rCache.path)
	raw, _ := os.ReadFile(rCache.path)
	_ = os.WriteFile(rCache.path, bytes.Replace(raw, []byte(`"Before"`), []byte(`"After!"`), 1), 0o600)
	_ = os.Chtimes(rCache.path, info.ModTime(), info.ModTime())
	if updated, err := rCache.Get(recC.ID); err != nil || updated.Name != "After!" {
		t.Fatalf("external edit missed: %#v %v", updated, err)
	}
	receipt := filepath.Join(layoutC.StoreRoot, "migration.json")
	_ = os.WriteFile(receipt, []byte("invalid receipt"), 0o600)
	if _, _, err := rCache.Resolve(recC.ID, true); err == nil {
		t.Fatal("accepted corrupted receipt")
	}
	_ = os.Remove(receipt)
	if _, _, err := rCache.Resolve(recC.ID, true); err != nil {
		t.Fatal(err)
	}
	rCache.mu.Lock()
	owned, _, _ := rCache.loadOrMigrateLocked()
	owned.Projects[0].Name, owned.Order[0] = "Unsaved", "unsaved-id"
	rCache.mu.Unlock()
	if cur, _ := rCache.Get(recC.ID); cur.Name != "After!" {
		t.Fatalf("unsaved mutation leaked: %#v", cur)
	}
	_ = os.Rename(cWS, cWS+"-moved")
	if miss, _ := rCache.Get(recC.ID); miss.Status != StatusMissing {
		t.Fatalf("expected missing, got %#v", miss)
	}
	if _, _, err := rCache.Resolve(recC.ID, true); err == nil {
		t.Fatal("resolved missing from cache")
	}
}

func BenchmarkRegistryResolve(b *testing.B) {
	for _, count := range []int{1, 50} {
		b.Run(fmt.Sprintf("projects_%d", count), func(b *testing.B) {
			root := b.TempDir()
			r := NewRegistry(root)
			var id string
			for i := range count {
				ws := filepath.Join(root, "projects", fmt.Sprintf("Book-%03d", i))
				mustMkdir(b, ws)
				rec := mustAdd(b, r, ws, TypeBook, "")
				id = rec.ID
				layout, _ := r.Layout(rec)
				_, _ = book.NewMetaStore(root).Write(ws, layout.StoreRoot, book.BookMeta{Title: rec.Name})
			}
			if _, _, err := r.Resolve(id, true); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, _, err := r.Resolve(id, true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
