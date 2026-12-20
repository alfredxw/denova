package book

import "testing"

func TestSetChaptersConfirmedBatch(t *testing.T) {
	workspace := t.TempDir()
	svc := NewService(workspace)
	if err := InitializeChapterStructure(workspace, StructureChapters); err != nil {
		t.Fatal(err)
	}
	paths := []string{
		"chapters/ch00001-第1章-启程.md",
		"chapters/ch00002-第2章-相遇.md",
	}
	for _, path := range paths {
		if err := svc.Create(path, "file", "# "+path+"\n\n正文。\n"); err != nil {
			t.Fatal(err)
		}
	}

	normalized, err := svc.SetChaptersConfirmed(paths, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(normalized) != 2 {
		t.Fatalf("normalized=%v", normalized)
	}
	confirmed := svc.chapterConfirmedMap()
	for _, path := range paths {
		if !confirmed[path] {
			t.Fatalf("expected %s confirmed, got %v", path, confirmed)
		}
	}

	if _, err := svc.SetChaptersConfirmed([]string{paths[0], "chapters/missing.md"}, false); err == nil {
		t.Fatal("expected missing chapter path to reject the whole batch")
	}
	if confirmed = svc.chapterConfirmedMap(); !confirmed[paths[0]] || !confirmed[paths[1]] {
		t.Fatalf("failed batch must not change stored state: %v", confirmed)
	}

	if _, err := svc.SetChaptersConfirmed([]string{paths[0], paths[0]}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetChaptersConfirmed(paths, false); err != nil {
		t.Fatal(err)
	}
	confirmed = svc.chapterConfirmedMap()
	if len(confirmed) != 0 {
		t.Fatalf("expected empty confirmations, got %v", confirmed)
	}
}
