package comments

import "testing"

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
