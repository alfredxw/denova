package comments

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommentsCRUDConsumeIdempotencyAndReload(t *testing.T) {
	stateRoot := t.TempDir()
	store, err := ForStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ForgetStore(stateRoot) })

	content := "First line\nSecond target line\n"
	rev := "sha256:0123456789abcdef"
	created, err := store.Add(AddRequest{
		Target: Target{Kind: TargetKindFile, Path: "chapters/ch01.md"},
		Body:   "Tighten wording",
		Anchor: Anchor{
			Kind: AnchorKindTextRange, Encoding: AnchorEncodingUTF8, ContentSHA256: rev,
			Start: len("First line\nSecond "), End: len("First line\nSecond target"),
			Quote: "target", Prefix: "Second ", Suffix: " line\n",
		},
	}, &Snapshot{Content: content, Revision: rev})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(created.ID, "Tighten phrasing"); err != nil {
		t.Fatal(err)
	}
	extra, err := store.Add(AddRequest{
		Target: Target{Kind: TargetKindFile, Path: "chapters/ch01.md"},
		Body:   "Drop me",
	}, &Snapshot{Content: content, Revision: rev})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Delete(extra.ID); err != nil {
		t.Fatal(err)
	}
	if pending := store.List(Filter{}); len(pending) != 1 || pending[0].Body != "Tighten phrasing" {
		t.Fatalf("pending = %#v", pending)
	}

	if err := store.Consume([]string{created.ID}, "effect-1"); err != nil {
		t.Fatalf("first consume: %v", err)
	}
	if err := store.Consume([]string{created.ID}, "effect-1"); err != nil {
		t.Fatalf("idempotent consume: %v", err)
	}
	if err := store.Consume([]string{created.ID}, "effect-2"); err == nil {
		t.Fatal("expected conflict on mismatched effectID")
	}

	ForgetStore(stateRoot)
	reloaded, err := ForStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if pending := reloaded.List(Filter{}); len(pending) != 0 {
		t.Fatalf("reloaded pending = %#v", pending)
	}
	if all := reloaded.List(Filter{IncludeConsumed: true}); len(all) != 1 || all[0].ConsumedEffectID != "effect-1" {
		t.Fatalf("reloaded consumed = %#v", all)
	}
}

func TestMigrateLegacyV080LedgersBacksUpAndMigratesPendingOnly(t *testing.T) {
	stateRoot := t.TempDir()
	reviewsDir := filepath.Join(stateRoot, "reviews")
	changesDir := filepath.Join(stateRoot, "changes")
	if err := os.MkdirAll(reviewsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(changesDir, "blobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(changesDir, "blobs", "sample.blob"), []byte("blob-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	reviewsJSONL := strings.Join([]string{
		`{"type":"comment_added","comments":[{"id":"doc-keep","thread_id":"t1","target":{"kind":"workspace_file","id":"chapters/ch01.md"},"body":"Keep file note","anchor":{"kind":"text-range","encoding":"utf8-bytes-v1","revision":"sha256:abc","start":0,"end":5,"quote":"Alpha"},"created_at":"2026-01-01T00:00:01Z","updated_at":"2026-01-01T00:00:01Z"}]}`,
		`{"type":"comment_added","comments":[{"id":"lore-keep","thread_id":"t1","target":{"kind":"lore_item","id":"hero","field":"content"},"body":"Keep lore note","anchor":{"kind":"text-range","encoding":"utf8-bytes-v1","revision":"2026-01-01T00:00:00Z","start":0,"end":4,"quote":"Hero"},"created_at":"2026-01-01T00:00:02Z","updated_at":"2026-01-01T00:00:02Z"}]}`,
		`{"type":"comment_added","comments":[{"id":"doc-del","thread_id":"t1","target":{"kind":"workspace_file","id":"chapters/ch01.md"},"body":"Deleted note","created_at":"2026-01-01T00:00:03Z","updated_at":"2026-01-01T00:00:03Z"}]}`,
		`{"type":"comment_deleted","comments":[{"id":"doc-del","thread_id":"t1","target":{"kind":"workspace_file","id":"chapters/ch01.md"},"body":"Deleted note","deleted":true,"created_at":"2026-01-01T00:00:03Z","updated_at":"2026-01-01T00:00:04Z"}]}`,
		`{"type":"comment_consumed","comments":[{"id":"doc-consumed","thread_id":"t1","target":{"kind":"workspace_file","id":"chapters/ch01.md"},"body":"Consumed note","agent_input_effect_id":"eff-old","created_at":"2026-01-01T00:00:05Z","updated_at":"2026-01-01T00:00:05Z"}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(reviewsDir, "ledger.jsonl"), []byte(reviewsJSONL), 0o600); err != nil {
		t.Fatal(err)
	}

	changesJSONL := strings.Join([]string{
		`{"type":"change_applied","change_set":{"id":"cs-1","path":"chapters/ch02.md","session_id":"sess-1"}}`,
		`{"type":"comment_added","comment":{"id":"diff-keep","group_id":"g1","change_set_id":"cs-1","body":"Keep diff note","anchor":{"side":"after","encoding":"utf8-bytes-v1","revision":"sha256:def","start":0,"end":4,"quote":"Beta"},"created_at":"2026-01-01T00:00:06Z","updated_at":"2026-01-01T00:00:06Z"}}`,
		`{"type":"comment_added","comment":{"id":"diff-del","group_id":"g1","change_set_id":"cs-1","body":"Removed diff","deleted":true,"created_at":"2026-01-01T00:00:07Z","updated_at":"2026-01-01T00:00:07Z"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(changesDir, "ledger.jsonl"), []byte(changesJSONL), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := ForStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ForgetStore(stateRoot) })

	items := store.List(Filter{})
	if len(items) != 3 {
		t.Fatalf("migrated comments count = %d (%#v), want 3", len(items), items)
	}
	byID := map[string]Comment{}
	for _, item := range items {
		byID[item.ID] = item
	}
	if doc := byID["doc-keep"]; doc.Target.Kind != TargetKindFile || doc.Target.Path != "chapters/ch01.md" || doc.Anchor.ContentSHA256 != "sha256:abc" {
		t.Fatalf("unexpected migrated doc comment: %#v", doc)
	}
	// Legacy lore timestamp revision must be cleared so ProjectAnchor relocates by quote.
	if loreC := byID["lore-keep"]; loreC.Target.Kind != TargetKindLore || loreC.Target.LoreID != "hero" || loreC.Anchor.ContentSHA256 != "" || loreC.Anchor.Quote != "Hero" {
		t.Fatalf("unexpected migrated lore comment: %#v", loreC)
	}
	// Legacy diff comments degrade cleanly to file comments with quote preserved.
	if diffC := byID["diff-keep"]; diffC.Target.Kind != TargetKindFile || diffC.Target.Path != "chapters/ch02.md" || diffC.Anchor.Quote != "Beta" {
		t.Fatalf("unexpected migrated diff comment: %#v", diffC)
	}

	if _, err := os.Stat(filepath.Join(reviewsDir, "ledger.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("legacy reviews/ledger.jsonl should be removed after backup: %v", err)
	}
	if _, err := os.Stat(changesDir); !os.IsNotExist(err) {
		t.Fatalf("legacy changes/ dir should be moved into backup: %v", err)
	}
	backupEntries, err := os.ReadDir(filepath.Join(stateRoot, "backups"))
	if err != nil || len(backupEntries) != 1 || !strings.HasPrefix(backupEntries[0].Name(), "pre-snapshot-unify-") {
		t.Fatalf("unexpected backups dir: %#v err=%v", backupEntries, err)
	}
	backupRoot := filepath.Join(stateRoot, "backups", backupEntries[0].Name())
	if _, err := os.Stat(filepath.Join(backupRoot, "reviews", "ledger.jsonl")); err != nil {
		t.Fatalf("missing backed up reviews/ledger.jsonl: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupRoot, "changes", "blobs", "sample.blob")); err != nil {
		t.Fatalf("missing backed up changes blob: %v", err)
	}
}
