package book

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func zhLabels() OrdinalLabels {
	return OrdinalLabels{
		Chapter: func(order int) string { return fmt.Sprintf("第%d章", order) },
		Section: func(order int) string { return fmt.Sprintf("第%d节", order) },
	}
}

func TestChineseAndRomanNumeralRoundTrips(t *testing.T) {
	for n := 1; n <= 10000; n++ {
		formatted := formatChineseNumber(n)
		if got := parseChineseNumber(formatted); got != n {
			t.Fatalf("chinese round trip failed for %d: formatted=%q parsed=%d", n, formatted, got)
		}
	}
	if got := formatChineseNumber(10); got != "十" {
		t.Fatalf("formatChineseNumber(10)=%q want 十", got)
	}
	if got := formatChineseNumber(14); got != "十四" {
		t.Fatalf("formatChineseNumber(14)=%q want 十四", got)
	}
	if got := formatChineseNumber(110); got != "一百一十" {
		t.Fatalf("formatChineseNumber(110)=%q want 一百一十", got)
	}
	if got := formatChineseNumber(10005); got != "一万零五" {
		t.Fatalf("formatChineseNumber(10005)=%q want 一万零五", got)
	}

	for n := 1; n < 4000; n++ {
		upper := formatRomanNumeral(n, false)
		if got := parseRomanNumeral(upper); got != n {
			t.Fatalf("roman round trip failed for %d: formatted=%q parsed=%d", n, upper, got)
		}
	}
}

func TestRemapManuscriptPathIsSimultaneous(t *testing.T) {
	renames := []ManuscriptPathRename{
		{From: "chapters/ch00002-第2章-乙.md", To: "chapters/ch00003-第3章-乙.md"},
		{From: "chapters/ch00003-第3章-丙.md", To: "chapters/ch00004-第4章-丙.md"},
		{From: "chapters/v00002-第二卷", To: "chapters/v00001-第一卷", Directory: true},
		{From: "chapters/v00002-第二卷/ch00003-第3章", To: "chapters/v00001-第一卷/ch00001-第1章", Directory: true},
		{From: "chapters/v00002-第二卷/ch00003-第3章/s00002-第2节.md", To: "chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md"},
	}
	cases := map[string]string{
		"chapters/ch00001-第1章-甲.md":                             "chapters/ch00001-第1章-甲.md",
		"chapters/ch00002-第2章-乙.md":                             "chapters/ch00003-第3章-乙.md",
		"chapters/ch00003-第3章-丙.md":                             "chapters/ch00004-第4章-丙.md",
		"chapters/v00002-第二卷/ch00003-第3章/s00001-第1节.md":         "chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md",
		"chapters/v00002-第二卷/ch00003-第3章/s00002-第2节.md":         "chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md",
		"chapters/v00002-第二卷/ch00009-序章.md":                     "chapters/v00001-第一卷/ch00009-序章.md",
	}
	for input, want := range cases {
		if got := RemapManuscriptPath(input, renames); got != want {
			t.Fatalf("RemapManuscriptPath(%q)=%q want %q", input, got, want)
		}
	}
}

func TestInsertAndDeleteChaptersRenumberAndSyncHeadings(t *testing.T) {
	workspace := t.TempDir()
	svc := NewService(workspace)
	if err := InitializeChapterStructure(workspace, StructureChapters); err != nil {
		t.Fatal(err)
	}
	mustCreate := func(rel, content string) {
		t.Helper()
		if err := svc.Create(rel, "file", content); err != nil {
			t.Fatal(err)
		}
	}
	mustCreate("chapters/ch00001-第1章-启程.md", "# 第1章 启程\n\n第一章正文。\n")
	mustCreate("chapters/ch00002-第2章-相遇.md", "\ufeff# 第二章 相遇\r\n\r\n第二章正文。\r\n")
	mustCreate("chapters/ch00003-第3章-决战.md", "夜雨落下，没有标题行。\n")
	if err := svc.SetChapterConfirmed("chapters/ch00002-第2章-相遇.md", true); err != nil {
		t.Fatal(err)
	}

	inserted, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemChapter,
		Title:      "夜雨",
		AnchorPath: "chapters/ch00002-第2章-相遇.md",
		Position:   InsertBefore,
		Labels:     zhLabels(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if inserted.CreatedPath != "chapters/ch00002-第2章-夜雨.md" {
		t.Fatalf("created=%q", inserted.CreatedPath)
	}
	if len(inserted.Renames) != 2 {
		t.Fatalf("renames=%+v", inserted.Renames)
	}
	if !inserted.Renames[0].HeadingUpdated || inserted.Renames[1].HeadingUpdated {
		t.Fatalf("unexpected heading flags: %+v", inserted.Renames)
	}

	content3, err := svc.ReadFile("chapters/ch00003-第3章-相遇.md")
	if err != nil {
		t.Fatal(err)
	}
	if content3 != "\ufeff# 第三章 相遇\r\n\r\n第二章正文。\r\n" {
		t.Fatalf("heading not synced with BOM/CRLF preserved: %q", content3)
	}
	content4, err := svc.ReadFile("chapters/ch00004-第4章-决战.md")
	if err != nil || content4 != "夜雨落下，没有标题行。\n" {
		t.Fatalf("prose modified unexpectedly: %q err=%v", content4, err)
	}

	summary, err := svc.Summary()
	if err != nil {
		t.Fatal(err)
	}
	gotPaths := make([]string, len(summary.Chapters))
	for i, ch := range summary.Chapters {
		gotPaths[i] = ch.Path
	}
	wantPaths := []string{
		"chapters/ch00001-第1章-启程.md",
		"chapters/ch00002-第2章-夜雨.md",
		"chapters/ch00003-第3章-相遇.md",
		"chapters/ch00004-第4章-决战.md",
	}
	if !reflect.DeepEqual(gotPaths, wantPaths) {
		t.Fatalf("paths=%v want %v", gotPaths, wantPaths)
	}
	if !summary.Chapters[2].Confirmed {
		t.Fatalf("confirmed flag lost after rename: %+v", summary.Chapters[2])
	}

	// Delete inserted chapter with auto-renumber enabled.
	deleted, err := svc.DeleteManuscriptItem("chapters/ch00002-第2章-夜雨.md", true)
	if err != nil {
		t.Fatal(err)
	}
	if deleted.DeletedPath != "chapters/ch00002-第2章-夜雨.md" || len(deleted.Renames) != 2 {
		t.Fatalf("deleted=%+v", deleted)
	}
	content2, err := svc.ReadFile("chapters/ch00002-第2章-相遇.md")
	if err != nil || content2 != "\ufeff# 第二章 相遇\r\n\r\n第二章正文。\r\n" {
		t.Fatalf("heading after delete renumber=%q err=%v", content2, err)
	}

	// Delete without renumbering leaves gap intact and cleans chapter status.
	noRenumber, err := svc.DeleteManuscriptItem("chapters/ch00002-第2章-相遇.md", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(noRenumber.Renames) != 0 {
		t.Fatalf("expected no renames: %+v", noRenumber.Renames)
	}
	if _, err := svc.ReadFile("chapters/ch00003-第3章-决战.md"); err != nil {
		t.Fatalf("ch00003 should stay in place: %v", err)
	}
	if confirmed := svc.chapterConfirmedMap(); confirmed["chapters/ch00002-第2章-相遇.md"] {
		t.Fatalf("deleted chapter confirmation should be pruned: %+v", confirmed)
	}

	// Appending at tail with existing gap [1, 3] allocates 4 without renaming 3.
	appended, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemChapter,
		Title:      "尾章",
		ParentPath: "chapters",
		Position:   InsertAppend,
		Labels:     zhLabels(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if appended.CreatedPath != "chapters/ch00004-第4章-尾章.md" || len(appended.Renames) != 0 {
		t.Fatalf("append=%+v", appended)
	}
}

func TestInsertPreservesPrologueAndMatchesChineseNumeralStyle(t *testing.T) {
	workspace := t.TempDir()
	svc := NewService(workspace)
	if err := InitializeChapterStructure(workspace, StructureChapters); err != nil {
		t.Fatal(err)
	}
	_ = svc.Create("chapters/ch00001-序章-风暴.md", "file", "# 序章 风暴\n")
	_ = svc.Create("chapters/ch00002-第一章-启程.md", "file", "# 第一章 启程\n")
	_ = svc.Create("chapters/ch00003-第二章-相遇.md", "file", "第二章 相遇\n\n正文。\n")
	_ = svc.Create("chapters/ch00004-尾声-归途.md", "file", "# 尾声 归途\n")

	res, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemChapter,
		Title:      "夜雨",
		AnchorPath: "chapters/ch00003-第二章-相遇.md",
		Position:   InsertBefore,
		Labels:     zhLabels(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.CreatedPath != "chapters/ch00003-第二章-夜雨.md" {
		t.Fatalf("expected sibling Chinese numeral style, got %q", res.CreatedPath)
	}
	plainHeading, err := svc.ReadFile("chapters/ch00004-第三章-相遇.md")
	if err != nil || plainHeading != "第三章 相遇\n\n正文。\n" {
		t.Fatalf("plain title line not updated: %q err=%v", plainHeading, err)
	}

	// Inserting a standalone preface before 第一章 does not bump 第一章.
	prefRes, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemChapter,
		Title:      "楔子",
		AnchorPath: "chapters/ch00002-第一章-启程.md",
		Position:   InsertBefore,
		Labels:     zhLabels(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if prefRes.CreatedPath != "chapters/ch00002-楔子.md" {
		t.Fatalf("preface created=%q", prefRes.CreatedPath)
	}
	summary, err := svc.Summary()
	if err != nil {
		t.Fatal(err)
	}
	gotTitles := make([]string, len(summary.Chapters))
	for i, ch := range summary.Chapters {
		gotTitles[i] = ch.DisplayTitle
	}
	wantTitles := []string{"序章 风暴", "楔子", "第一章 启程", "第二章 夜雨", "第三章 相遇", "尾声 归途"}
	if !reflect.DeepEqual(gotTitles, wantTitles) {
		t.Fatalf("titles=%v want %v", gotTitles, wantTitles)
	}
}

func TestYearTitlesAndEnglishWordsNotMisparsed(t *testing.T) {
	if _, ok := parseChapterVisibleOrdinal("child", false, 0, 20); ok {
		t.Fatal("child must not parse as chapter ordinal")
	}
	if _, ok := parseChapterVisibleOrdinal("ch-mix-up", false, 0, 20); ok {
		t.Fatal("ch-mix-up must not parse as roman numeral")
	}
	if _, ok := parseChapterVisibleOrdinal("2026-冬", true, 1, 20); ok {
		t.Fatal("year title inside hidden-prefixed file must not parse as ordinal")
	}
	parsed, ok := parseChapterVisibleOrdinal("Chapter-IV-Dawn", false, 0, 20)
	if !ok || parsed.value != 4 || parsed.replaceIn("Chapter-IV-Dawn", 5) != "Chapter-V-Dawn" {
		t.Fatalf("roman parse failed: %+v ok=%v", parsed, ok)
	}
	if updated, changed := rewriteLeadingChapterHeading("# 第99章 特别篇\n\n正文", 2, 3, "第2章 特别篇"); changed || updated == "" {
		t.Fatalf("mismatched heading ordinal must not be rewritten: changed=%v updated=%q", changed, updated)
	}
}

func TestLegacyUnprefixedFilesReceiveSortPrefixesWhenNeeded(t *testing.T) {
	workspace := t.TempDir()
	svc := NewService(workspace)
	if err := InitializeChapterStructure(workspace, StructureChapters); err != nil {
		t.Fatal(err)
	}
	_ = svc.Create("chapters/alpha.md", "file", "A")
	_ = svc.Create("chapters/beta.md", "file", "B")

	res, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemChapter,
		Title:      "middle",
		AnchorPath: "chapters/beta.md",
		Position:   InsertBefore,
		Labels:     zhLabels(),
	})
	if err != nil {
		t.Fatal(err)
	}
	summary, err := svc.Summary()
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Chapters) != 3 || summary.Chapters[1].Path != res.CreatedPath {
		t.Fatalf("inserted chapter did not stay between alpha and beta: %+v created=%q", summary.Chapters, res.CreatedPath)
	}
}

func TestVolumesContinuousPerVolumeAndDeleteVolume(t *testing.T) {
	workspace := t.TempDir()
	svc := NewService(workspace)
	if err := InitializeChapterStructure(workspace, StructureVolumes); err != nil {
		t.Fatal(err)
	}
	_ = svc.Create("chapters/v00001-第一卷-远行/ch00001-第1章-甲.md", "file", "# 第1章 甲\n")
	_ = svc.Create("chapters/v00001-第一卷-远行/ch00002-第2章-乙.md", "file", "# 第2章 乙\n")
	_ = svc.Create("chapters/v00002-第二卷-归途/ch00003-第3章-丙.md", "file", "# 第3章 丙\n")
	_ = svc.SetChapterConfirmed("chapters/v00002-第二卷-归途/ch00003-第3章-丙.md", true)

	// Appending to Volume 1 shifts Volume 2 continuously.
	ins, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemChapter,
		Title:      "过渡",
		ParentPath: "chapters/v00001-第一卷-远行",
		Position:   InsertAppend,
		Labels:     zhLabels(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ins.CreatedPath != "chapters/v00001-第一卷-远行/ch00003-第3章-过渡.md" {
		t.Fatalf("created=%q", ins.CreatedPath)
	}
	if _, err := svc.ReadFile("chapters/v00002-第二卷-归途/ch00004-第4章-丙.md"); err != nil {
		t.Fatalf("volume 2 chapter not shifted: %v", err)
	}

	// Deleting Volume 1 renumbers Volume 2 -> Volume 1 and chapter 4 -> chapter 1, keeping confirmation.
	del, err := svc.DeleteManuscriptItem("chapters/v00001-第一卷-远行", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(del.Renames) != 2 {
		t.Fatalf("del.Renames=%+v", del.Renames)
	}
	summary, err := svc.Summary()
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Chapters) != 1 || summary.Chapters[0].Path != "chapters/v00001-第一卷-归途/ch00001-第1章-丙.md" || !summary.Chapters[0].Confirmed {
		t.Fatalf("summary after delete volume=%+v", summary.Chapters)
	}
	body, _ := svc.ReadFile(summary.Chapters[0].Path)
	if body != "# 第1章 丙\n" {
		t.Fatalf("heading=%q", body)
	}
}

func TestPerVolumeRestartAndExplicitRenumberModeSwitch(t *testing.T) {
	workspace := t.TempDir()
	svc := NewService(workspace)
	if err := InitializeChapterStructure(workspace, StructureVolumes); err != nil {
		t.Fatal(err)
	}
	_ = svc.Create("chapters/v00001-第一卷/ch00001-第一章-甲.md", "file", "# 第一章 甲\n")
	_ = svc.Create("chapters/v00002-第二卷/ch00002-第一章-乙.md", "file", "# 第一章 乙\n")

	// Auto mode detects per-volume restart; inserting in Vol 1 preserves Vol 2's 第一章.
	if _, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemChapter,
		Title:      "新章",
		AnchorPath: "chapters/v00001-第一卷/ch00001-第一章-甲.md",
		Position:   InsertBefore,
		Labels:     zhLabels(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadFile("chapters/v00002-第二卷/ch00003-第一章-乙.md"); err != nil {
		t.Fatalf("per-volume restart not preserved: %v", err)
	}

	// Explicit continuous renumber converts Vol 2's 第一章 -> 第三章.
	preview, err := svc.PreviewRenumber(NumberingModeContinuous)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Mode != NumberingModeContinuous || len(preview.Renames) != 1 {
		t.Fatalf("preview=%+v", preview)
	}
	if _, err := svc.ApplyRenumber(preview); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadFile("chapters/v00002-第二卷/ch00003-第三章-乙.md"); err != nil {
		t.Fatalf("continuous conversion failed: %v", err)
	}
}

func TestSectionsInsertDeleteAndValidationErrors(t *testing.T) {
	workspace := t.TempDir()
	svc := NewService(workspace)
	if err := InitializeChapterStructure(workspace, StructureSections); err != nil {
		t.Fatal(err)
	}
	_ = svc.Create("chapters/v00001-远行/ch00001-第1章-启程/s00001-第1节-晨.md", "file", "# 第1节 晨\n")
	_ = svc.Create("chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-夜.md", "file", "# 第2节 夜\n")
	_ = svc.SetChapterConfirmed("chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-夜.md", true)

	secIns, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemSection,
		Title:      "午",
		AnchorPath: "chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-夜.md",
		Position:   InsertBefore,
		Labels:     zhLabels(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if secIns.CreatedPath != "chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-午.md" {
		t.Fatalf("section created=%q", secIns.CreatedPath)
	}

	// Inserting a chapter directory before 第1章 shifts the directory and preserves nested confirmation.
	chIns, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemChapter,
		Title:      "前奏",
		AnchorPath: "chapters/v00001-远行/ch00001-第1章-启程",
		Position:   InsertBefore,
		Labels:     zhLabels(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if chIns.CreatedPath != "chapters/v00001-远行/ch00001-第1章-前奏" {
		t.Fatalf("chapter dir created=%q", chIns.CreatedPath)
	}
	if _, err := os.Stat(filepath.Join(workspace, filepath.FromSlash(chIns.CreatedPath), ".keep")); err != nil {
		t.Fatalf("new chapter directory missing .keep: %v", err)
	}
	confirmed := svc.chapterConfirmedMap()
	if !confirmed["chapters/v00001-远行/ch00002-第2章-启程/s00003-第3节-夜.md"] {
		t.Fatalf("nested section confirmation lost: %+v", confirmed)
	}

	// Validation guards: backslash, root deletion, and invalid format.
	if _, err := svc.DeleteManuscriptItem(`chapters\v00001-远行`, true); !errors.Is(err, ErrInvalidManuscriptTarget) {
		t.Fatalf("expected invalid target for backslash, got %v", err)
	}
	if _, err := svc.DeleteManuscriptItem("chapters", true); !errors.Is(err, ErrInvalidManuscriptTarget) {
		t.Fatalf("expected invalid target for chapters root, got %v", err)
	}
	if _, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:                  ManuscriptItemSection,
		Title:                 "bad",
		ParentPath:            "chapters/v00001-远行/ch00001-第1章-前奏",
		Position:              InsertAppend,
		ChapterFilenameFormat: "{title}.exe",
		Labels:                zhLabels(),
	}); err != nil {
		// Section uses DefaultSectionFilenameFormat, not ChapterFilenameFormat.
		t.Fatalf("section insert should ignore chapter format: %v", err)
	}
	if _, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{
		Kind:       ManuscriptItemChapter,
		Title:      "...",
		ParentPath: "chapters/v00001-远行",
		Position:   InsertAppend,
		Labels:     zhLabels(),
	}); !errors.Is(err, ErrInvalidManuscriptFormat) {
		t.Fatalf("expected invalid format for dot-only title, got %v", err)
	}
}

func TestSymlinkRejectedInChapterNumbering(t *testing.T) {
	workspace := t.TempDir()
	svc := NewService(workspace)
	_ = InitializeChapterStructure(workspace, StructureChapters)
	_ = svc.Create("chapters/ch00001-第1章-甲.md", "file", "a")
	outside := filepath.Join(t.TempDir(), "outside.md")
	_ = os.WriteFile(outside, []byte("secret"), 0o644)
	if err := os.Symlink(outside, filepath.Join(workspace, "chapters", "ch00002-link.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := svc.PreviewRenumber(NumberingModeAuto); !errors.Is(err, ErrUnsupportedStructure) {
		t.Fatalf("expected ErrUnsupportedStructure for symlink, got %v", err)
	}
}
