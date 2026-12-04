package app

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"denova/config"
	"denova/internal/book"
)

func TestBookChaptersInsertDeleteRenumberAndBackupRestore(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	application, err := New(ctx, &config.Config{OpenAIModel: "test-model", DenovaDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	created, err := application.CreateBook(ctx, root, "Numbering Book", "", "", book.StructureChapters)
	if err != nil {
		t.Fatal(err)
	}
	files := book.NewService(created.Workspace)
	if err := files.Create("chapters/ch00001-第1章-启程.md", "file", "# 第1章 启程\n\n甲。\n"); err != nil {
		t.Fatal(err)
	}
	if err := files.Create("chapters/ch00002-第2章-相遇.md", "file", "# 第2章 相遇\n\n乙。\n"); err != nil {
		t.Fatal(err)
	}
	if err := files.SetChapterConfirmed("chapters/ch00002-第2章-相遇.md", true); err != nil {
		t.Fatal(err)
	}

	labels := book.OrdinalLabels{
		Chapter: func(order int) string { return fmt.Sprintf("第%d章", order) },
		Section: func(order int) string { return fmt.Sprintf("第%d节", order) },
	}
	inserted, err := application.InsertBookChapter(ctx, created.ProjectID, book.ManuscriptInsertOptions{
		Kind:       book.ManuscriptItemChapter,
		Title:      "插章",
		AnchorPath: "chapters/ch00002-第2章-相遇.md",
		Position:   book.InsertBefore,
		Labels:     labels,
	}, "Before inserting chapter")
	if err != nil {
		t.Fatal(err)
	}
	if inserted.BackupID == "" || inserted.CreatedPath != "chapters/ch00002-第2章-插章.md" || len(inserted.Renames) != 1 {
		t.Fatalf("inserted=%+v", inserted)
	}

	// Summary cache must immediately reflect the updated paths and heading.
	_, summary, err := application.ProjectBook().Summary(ctx, created.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Chapters) != 3 || summary.Chapters[2].Path != "chapters/ch00003-第3章-相遇.md" || !summary.Chapters[2].Confirmed {
		t.Fatalf("summary=%+v", summary.Chapters)
	}

	// Delete without renumbering creates a gap, then preview + stale check + renumber apply.
	if _, err := application.DeleteBookChapter(ctx, created.ProjectID, "chapters/ch00002-第2章-插章.md", false, "Before delete"); err != nil {
		t.Fatal(err)
	}
	preview, _, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, "", "Before renumber")
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Renames) != 1 || preview.Renames[0].To != "chapters/ch00002-第2章-相遇.md" {
		t.Fatalf("preview=%+v", preview)
	}
	if err := files.WriteFile("chapters/ch00003-第3章-相遇.md", "# 第3章 相遇\n\n乙改。\n"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, preview.Revision, "Before renumber"); !errors.Is(err, book.ErrRenumberConflict) {
		t.Fatalf("expected ErrRenumberConflict, got %v", err)
	}
	fresh, _, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, "", "Before renumber")
	if err != nil {
		t.Fatal(err)
	}
	_, backupID, err := application.BookChapterRenumber(ctx, created.ProjectID, book.NumberingModeAuto, fresh.Revision, "Before renumber")
	if err != nil || backupID == "" {
		t.Fatalf("apply err=%v backupID=%q", err, backupID)
	}
	body, err := files.ReadFile("chapters/ch00002-第2章-相遇.md")
	if err != nil || body != "# 第2章 相遇\n\n乙改。\n" {
		t.Fatalf("body=%q err=%v", body, err)
	}

	// Restoring the insert backup brings back the original 2-chapter book and prose.
	if _, err := application.RestoreProjectVersion(ctx, created.ProjectID, inserted.BackupID, nil); err != nil {
		t.Fatal(err)
	}
	restoredBody, err := files.ReadFile("chapters/ch00002-第2章-相遇.md")
	if err != nil || restoredBody != "# 第2章 相遇\n\n乙。\n" {
		t.Fatalf("restoredBody=%q err=%v", restoredBody, err)
	}
}
