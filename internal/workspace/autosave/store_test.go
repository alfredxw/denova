package autosave

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testInput() Input {
	return Input{
		Resource:      "settings",
		Scope:         "workspace:/books/novel",
		ID:            "workspace-settings",
		Base:          Snapshot{Revision: "sha256:base", Value: json.RawMessage(`{"agents":{"ide":{"profile":"baseline"}}}`)},
		Local:         Snapshot{Revision: "sha256:local", Value: json.RawMessage(`{"agents":{"ide":{"profile":"local"}}}`)},
		External:      Snapshot{Revision: "sha256:external", Value: json.RawMessage(`{"agents":{"ide":{"profile":"agent"}}}`)},
		Merged:        Snapshot{Revision: "sha256:merged", Value: json.RawMessage(`{"agents":{"ide":{"profile":"local"}}}`)},
		Strategy:      "merge_non_overlap_prefer_local",
		ConflictPaths: [][]string{{"agents", "ide", "profile"}},
	}
}

func sameJSON(a, b json.RawMessage) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	da, ea := json.Marshal(va)
	db, eb := json.Marshal(vb)
	return ea == nil && eb == nil && string(da) == string(db)
}

func TestStoreAppendAtomicPrivateAndAppendOnly(t *testing.T) {
	dataDir := t.TempDir()
	store := NewStore(dataDir)
	input := testInput()
	input.ID = "../../chapters/escape.md"

	res, err := store.Append(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	conflictDir := filepath.Join(dataDir, DirectoryName)
	if res.Record.ID == "" || strings.ContainsAny(res.Record.ID, `/\`) || filepath.Dir(res.Path) != conflictDir || filepath.Base(res.Path) != res.Record.ID+".json" {
		t.Fatalf("unexpected record path: %#v", res)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(conflictDir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("dir mode = %v err=%v", info, err)
		}
		if info, err := os.Stat(res.Path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("file mode = %v err=%v", info, err)
		}
	}
	firstData, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted Record
	if err := json.Unmarshal(firstData, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.ID != res.Record.ID || persisted.Resource != input.Resource || persisted.Scope != input.Scope || persisted.ResourceID != input.ID ||
		!sameJSON(persisted.Base.Value, input.Base.Value) || !sameJSON(persisted.External.Value, input.External.Value) ||
		len(persisted.ConflictPaths) != 1 || strings.Join(persisted.ConflictPaths[0], ".") != "agents.ide.profile" {
		t.Fatalf("persisted mismatch: %#v", persisted)
	}

	// Second append creates a distinct file without modifying the first
	second, err := store.Append(context.Background(), testInput())
	if err != nil || second.Record.ID == res.Record.ID || second.Path == res.Path {
		t.Fatalf("second append = %#v err=%v", second, err)
	}
	if after, _ := os.ReadFile(res.Path); string(after) != string(firstData) {
		t.Fatal("second append modified first record")
	}
	if entries, _ := os.ReadDir(conflictDir); len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
}

func TestStoreAppendValidationSymlinkAndCancel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Input)
	}{
		{"resource", func(i *Input) { i.Resource = "" }},
		{"scope", func(i *Input) { i.Scope = "" }},
		{"id", func(i *Input) { i.ID = "" }},
		{"strategy", func(i *Input) { i.Strategy = "" }},
		{"base JSON", func(i *Input) { i.Base.Value = json.RawMessage(`{"broken"`) }},
		{"local JSON", func(i *Input) { i.Local.Value = nil }},
		{"conflict paths", func(i *Input) { i.ConflictPaths = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			in := testInput()
			tc.mutate(&in)
			if _, err := NewStore(dir).Append(context.Background(), in); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("err=%v want ErrInvalidInput", err)
			}
			if _, err := os.Stat(filepath.Join(dir, DirectoryName)); !os.IsNotExist(err) {
				t.Fatalf("invalid input created dir: %v", err)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cDir := t.TempDir()
	if _, err := NewStore(cDir).Append(ctx, testInput()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(cDir, DirectoryName)); !os.IsNotExist(err) {
		t.Fatal("canceled append created storage")
	}

	if runtime.GOOS != "windows" {
		dir, outside := t.TempDir(), t.TempDir()
		if err := os.Symlink(outside, filepath.Join(dir, DirectoryName)); err != nil {
			t.Fatal(err)
		}
		if _, err := NewStore(dir).Append(context.Background(), testInput()); err == nil {
			t.Fatal("followed conflict directory symlink")
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Fatalf("wrote outside data dir: %#v", entries)
		}
	}
}
