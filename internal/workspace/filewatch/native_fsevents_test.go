//go:build darwin

package filewatch

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fsnotify/fsevents"
	"github.com/fsnotify/fsnotify"
)

func TestFSEventsOperationVerifiesPresenceOnRemovedFlag(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "ch01.md")
	if err := os.WriteFile(existing, []byte("alive"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "gone.md")

	if op := fsnotifyOperation(fsevents.Event{Path: existing, Flags: fsevents.ItemRemoved | fsevents.ItemCreated}); op&fsnotify.Remove != 0 || op&fsnotify.Create == 0 {
		t.Fatalf("existing coalesced remove+create op = %v, want Create without Remove", op)
	}
	if op := fsnotifyOperation(fsevents.Event{Path: existing, Flags: fsevents.ItemRemoved}); op&fsnotify.Remove != 0 || op&fsnotify.Create == 0 {
		t.Fatalf("existing remove-only op = %v, want Create without Remove", op)
	}
	if op := fsnotifyOperation(fsevents.Event{Path: missing, Flags: fsevents.ItemRemoved}); op&fsnotify.Remove == 0 {
		t.Fatalf("missing remove op = %v, want Remove", op)
	}
}
