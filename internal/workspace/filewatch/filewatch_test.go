package filewatch

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

type testNativeWatcher struct{ *fsnotify.Watcher }

func (w *testNativeWatcher) Events() <-chan fsnotify.Event { return w.Watcher.Events }
func (w *testNativeWatcher) Errors() <-chan error          { return w.Watcher.Errors }

func newTestWatcher(t *testing.T, root string) (*workspaceWatcher, *fsnotify.Watcher) {
	t.Helper()
	nw, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nw.Close() })
	return &workspaceWatcher{root: root, native: &testNativeWatcher{Watcher: nw}, known: make(map[string]bool)}, nw
}

func mustSubscribe(t *testing.T, svc *Service, projectID, dir string) (<-chan Event, func()) {
	t.Helper()
	ev, unsub, err := svc.Subscribe(projectID, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unsub)
	return ev, unsub
}

func TestCoalescerAndPathFilters(t *testing.T) {
	for _, tc := range []struct {
		name     string
		in, want []Change
	}{
		{"create+writes", []Change{{Path: "chapters/new.md", Type: ChangeAdded}, {Path: "chapters/new.md", Type: ChangeUpdated}, {Path: "chapters/new.md", Type: ChangeUpdated}}, []Change{{Path: "chapters/new.md", Type: ChangeAdded}}},
		{"transient", []Change{{Path: "chapters/t.md", Type: ChangeAdded}, {Path: "chapters/t.md", Type: ChangeDeleted}}, nil},
		{"atomic replace", []Change{{Path: "chapters/ch01.md", Type: ChangeDeleted}, {Path: "chapters/ch01.md", Type: ChangeAdded}}, []Change{{Path: "chapters/ch01.md", Type: ChangeUpdated}}},
		{"delete wins", []Change{{Path: "chapters/ch01.md", Type: ChangeUpdated}, {Path: "chapters/ch01.md", Type: ChangeDeleted}}, []Change{{Path: "chapters/ch01.md", Type: ChangeDeleted}}},
		{"parent delete", []Change{{Path: "chapters/vol/ch01.md", Type: ChangeDeleted}, {Path: "chapters/vol", Type: ChangeDeleted}, {Path: "ideas.md", Type: ChangeUpdated}}, []Change{{Path: "chapters/vol", Type: ChangeDeleted}, {Path: "ideas.md", Type: ChangeUpdated}}},
	} {
		c := newChangeCoalescer()
		for _, ch := range tc.in {
			c.add(ch)
		}
		if got := c.take(); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: got %#v, want %#v", tc.name, got, tc.want)
		}
	}
	for _, p := range []string{".git/config", "chapters/.draft.md", "setting/.cache/item", "node_modules/pkg/index.js", "app/dist/bundle.js", "vendor/module.go"} {
		if !isIgnoredPath(p) {
			t.Fatalf("isIgnoredPath(%q)=false", p)
		}
	}
	if isIgnoredPath("chapters/draft.md") || isIgnoredPath("chapters/building-a-world.md") {
		t.Fatal("visible path misclassified")
	}
}

func TestWorkspaceWatcherNormalizationAndFiltering(t *testing.T) {
	failOnResync := func(err error) { t.Fatal(err) }
	root, external := t.TempDir(), t.TempDir()
	link := filepath.Join(root, "linked")
	if os.Symlink(external, link) == nil {
		w, nw := newTestWatcher(t, root)
		if ch := w.normalizeEvent(fsnotify.Event{Name: link, Op: fsnotify.Create}, failOnResync); len(ch) != 1 || ch[0] != (Change{Path: "linked", Type: ChangeAdded}) {
			t.Fatalf("symlink changes = %#v", ch)
		}
		for _, watched := range nw.WatchList() {
			if filepath.Clean(watched) == filepath.Clean(link) {
				t.Fatalf("symlink escaped watch boundary: %q", watched)
			}
		}
	}

	root2 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root2, "chapters", "volume"), 0o755)
	w2, nw2 := newTestWatcher(t, root2)
	if _, err := w2.watchDirectoryTree(root2, false); err != nil {
		t.Fatal(err)
	}
	w2.normalizeEvent(fsnotify.Event{Name: filepath.Join(root2, "chapters"), Op: fsnotify.Rename}, failOnResync)
	prefix := filepath.Clean(filepath.Join(root2, "chapters"))
	for _, watched := range nw2.WatchList() {
		if c := filepath.Clean(watched); c == prefix || strings.HasPrefix(c, prefix+string(filepath.Separator)) {
			t.Fatalf("moved watch remained: %q", watched)
		}
	}

	root3 := t.TempDir()
	for _, rel := range []string{"chapters/ch01.md", "node_modules/pkg/index.js", "dist/app.js", ".git/config"} {
		p := filepath.Join(root3, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(rel), 0o600)
	}
	w3, _ := newTestWatcher(t, root3)
	if _, err := w3.watchDirectoryTree(root3, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := w3.known["chapters/ch01.md"]; !ok {
		t.Fatal("visible chapter not indexed")
	}
	for _, ignored := range []string{"node_modules", "node_modules/pkg/index.js", "dist/app.js", ".git/config"} {
		if _, ok := w3.known[ignored]; ok {
			t.Fatalf("ignored path indexed: %q", ignored)
		}
	}
	if ch := w3.normalizeEvent(fsnotify.Event{Name: filepath.Join(root3, "chapters", "ch01.md"), Op: fsnotify.Create | fsnotify.Remove}, failOnResync); len(ch) != 1 || ch[0] != (Change{Path: "chapters/ch01.md", Type: ChangeUpdated}) {
		t.Fatalf("coalesced replace = %#v", ch)
	}
}

func TestServiceRecursiveAtomicLaggingAndRelink(t *testing.T) {
	root := t.TempDir()
	chapters := filepath.Join(root, "chapters")
	_ = os.MkdirAll(chapters, 0o755)
	chapter := filepath.Join(chapters, "ch01.md")
	_ = os.WriteFile(chapter, []byte("before"), 0o644)

	svc := NewService()
	t.Cleanup(svc.Close)
	events, _ := mustSubscribe(t, svc, "project-one", root)
	if initial := <-events; !initial.Resync || initial.ProjectID != "project-one" || initial.Workspace != root {
		t.Fatalf("initial event = %#v", initial)
	}
	deadline := time.After(2 * time.Second)
	waitFor := func(p string, ct ChangeType) Event {
		t.Helper()
		for {
			select {
			case ev := <-events:
				for _, ch := range ev.Changes {
					if ch.Path == p && ch.Type == ct {
						return ev
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s %s", ct, p)
			}
		}
	}
	_ = os.WriteFile(chapter, []byte("after"), 0o644)
	if updated := waitFor("chapters/ch01.md", ChangeUpdated); updated.Source != eventSource || len(updated.Paths) == 0 {
		t.Fatalf("missing metadata: %#v", updated)
	}
	vol := filepath.Join(chapters, "volume-1")
	_ = os.MkdirAll(vol, 0o755)
	_ = os.WriteFile(filepath.Join(vol, "ch02.md"), []byte("nested"), 0o644)
	waitFor("chapters/volume-1/ch02.md", ChangeAdded)
	tmp := filepath.Join(chapters, ".ch01.denova-test.tmp")
	_ = os.WriteFile(tmp, []byte("atomic"), 0o644)
	_ = os.Rename(tmp, chapter)
	waitFor("chapters/ch01.md", ChangeUpdated)

	// Lagging subscriber gets single resync.
	svc2 := NewService()
	t.Cleanup(svc2.Close)
	ev2, _ := mustSubscribe(t, svc2, "project-demo", t.TempDir())
	<-ev2
	svc2.mu.Lock()
	for range 9 {
		broadcastProjectEvent(svc2.projects["project-demo"], Event{ProjectID: "project-demo", Workspace: "/books/demo", Source: eventSource, Changes: []Change{{Path: "chapters/ch01.md", Type: ChangeUpdated}}})
	}
	svc2.mu.Unlock()
	if resync := <-ev2; !resync.Resync || len(resync.Changes) != 0 || len(ev2) != 0 {
		t.Fatalf("lagging subscriber got %#v remaining=%d", resync, len(ev2))
	}

	// Relink rejects previous generation.
	svc3 := NewService()
	t.Cleanup(svc3.Close)
	first, second := t.TempDir(), t.TempDir()
	e1, u1 := mustSubscribe(t, svc3, "project-one", first)
	<-e1
	svc3.mu.Lock()
	prevGen := svc3.projects["project-one"].generation
	svc3.mu.Unlock()
	svc3.CloseProject("project-one")
	u1()
	e2, _ := mustSubscribe(t, svc3, "project-one", second)
	if relink := <-e2; !relink.Resync || relink.Workspace != second {
		t.Fatalf("relink event = %#v", relink)
	}
	svc3.mu.Lock()
	curGen := svc3.projects["project-one"].generation
	svc3.mu.Unlock()
	svc3.publish("project-one", prevGen, Event{ProjectID: "project-one", Workspace: first, Source: eventSource, Changes: []Change{{Path: "old.md", Type: ChangeUpdated}}})
	svc3.publish("project-one", curGen, Event{ProjectID: "project-one", Workspace: second, Source: eventSource, Changes: []Change{{Path: "new.md", Type: ChangeUpdated}}})
	if got := <-e2; got.Workspace != second || len(got.Changes) != 1 || got.Changes[0].Path != "new.md" {
		t.Fatalf("stale generation leaked: %#v", got)
	}
}
