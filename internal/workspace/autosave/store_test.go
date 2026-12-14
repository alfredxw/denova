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
		Resource: "settings", Scope: "workspace:/books/novel", ID: "workspace-settings",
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
	da, _ := json.Marshal(va)
	db, _ := json.Marshal(vb)
	return string(da) == string(db)
}

func TestStoreAppendAtomicPrivateAndAppendOnly(t *testing.T) {
	dataDir, input := t.TempDir(), testInput()
	input.ID = "../../chapters/escape.md"
	store := NewStore(dataDir)
	res, err := store.Append(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	conflictDir := filepath.Join(dataDir, directoryName)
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
	var p Record
	if err := json.Unmarshal(firstData, &p); err != nil || p.ID != res.Record.ID || p.Resource != input.Resource || p.Scope != input.Scope ||
		p.ResourceID != input.ID || !sameJSON(p.Base.Value, input.Base.Value) || !sameJSON(p.External.Value, input.External.Value) ||
		len(p.ConflictPaths) != 1 || strings.Join(p.ConflictPaths[0], ".") != "agents.ide.profile" {
		t.Fatalf("persisted mismatch: %#v err=%v", p, err)
	}
	if second, err := store.Append(context.Background(), testInput()); err != nil || second.Record.ID == res.Record.ID || second.Path == res.Path {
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
	for _, mutate := range []func(*Input){
		func(i *Input) { i.Resource = "" }, func(i *Input) { i.Scope = "" }, func(i *Input) { i.ID = "" },
		func(i *Input) { i.Strategy = "" }, func(i *Input) { i.Base.Value = json.RawMessage(`{"broken"`) },
		func(i *Input) { i.Local.Value = nil }, func(i *Input) { i.ConflictPaths = nil },
	} {
		dir, in := t.TempDir(), testInput()
		mutate(&in)
		if _, err := NewStore(dir).Append(context.Background(), in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("err=%v want ErrInvalidInput", err)
		}
		if _, err := os.Stat(filepath.Join(dir, directoryName)); !os.IsNotExist(err) {
			t.Fatalf("invalid input created dir: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cDir := t.TempDir()
	if _, err := NewStore(cDir).Append(ctx, testInput()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(cDir, directoryName)); !os.IsNotExist(err) {
		t.Fatal("canceled append created storage")
	}
	if runtime.GOOS != "windows" {
		dir, outside := t.TempDir(), t.TempDir()
		if err := os.Symlink(outside, filepath.Join(dir, directoryName)); err != nil {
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
