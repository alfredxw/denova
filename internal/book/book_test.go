package book

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"denova/internal/book/lore"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func zhLabels() OrdinalLabels {
	return OrdinalLabels{
		Chapter: func(order int) string { return fmt.Sprintf("第%d章", order) },
		Section: func(order int) string { return fmt.Sprintf("第%d节", order) },
	}
}

func insertItem(svc *Service, opts ManuscriptInsertOptions) (ManuscriptMutationResult, error) {
	plan, err := svc.PlanInsertManuscriptItem(opts)
	if err != nil {
		return ManuscriptMutationResult{}, err
	}
	return svc.ApplyManuscriptPlan(plan)
}

func deleteItem(svc *Service, relPath string, renumber bool) (ManuscriptMutationResult, error) {
	plan, err := svc.PlanDeleteManuscriptItem(relPath, renumber)
	if err != nil {
		return ManuscriptMutationResult{}, err
	}
	return svc.ApplyManuscriptPlan(plan)
}

func TestNumeralsOrdinalsAndPathRemap(t *testing.T) {
	for n := 1; n <= 10000; n++ {
		if f := formatChineseNumber(n); parseChineseNumber(f) != n {
			t.Fatalf("chinese %d -> %q", n, f)
		}
	}
	for n, want := range map[int]string{10: "十", 14: "十四", 110: "一百一十", 10005: "一万零五"} {
		if got := formatChineseNumber(n); got != want {
			t.Fatalf("formatChineseNumber(%d)=%q want %q", n, got, want)
		}
	}
	for n := 1; n < 4000; n++ {
		if u := formatRomanNumeral(n, false); parseRomanNumeral(u) != n {
			t.Fatalf("roman %d -> %q", n, u)
		}
	}
	for _, bad := range []struct {
		s          string
		hasPrefix  bool
		sortPrefix int
	}{{"child", false, 0}, {"ch-mix-up", false, 0}, {"2026-冬", true, 1}} {
		if _, ok := parseChapterVisibleOrdinal(bad.s, bad.hasPrefix, bad.sortPrefix, 20); ok {
			t.Fatalf("misparsed %q", bad.s)
		}
	}
	if p, ok := parseChapterVisibleOrdinal("Chapter-IV-Dawn", false, 0, 20); !ok || p.value != 4 || p.replaceIn("Chapter-IV-Dawn", 5) != "Chapter-V-Dawn" {
		t.Fatalf("roman parse: %+v ok=%v", p, ok)
	}
	if _, changed := rewriteLeadingChapterHeading("# 第99章 特别篇\n\n正文", 2, 3, "第2章 特别篇"); changed {
		t.Fatal("mismatched heading ordinal rewritten")
	}
	renames := []ManuscriptPathRename{
		{From: "chapters/ch00002-第2章-乙.md", To: "chapters/ch00003-第3章-乙.md"},
		{From: "chapters/ch00003-第3章-丙.md", To: "chapters/ch00004-第4章-丙.md"},
		{From: "chapters/v00002-第二卷", To: "chapters/v00001-第一卷", Directory: true},
		{From: "chapters/v00002-第二卷/ch00003-第3章", To: "chapters/v00001-第一卷/ch00001-第1章", Directory: true},
		{From: "chapters/v00002-第二卷/ch00003-第3章/s00002-第2节.md", To: "chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md"},
	}
	for in, want := range map[string]string{
		"chapters/ch00001-第1章-甲.md":                     "chapters/ch00001-第1章-甲.md",
		"chapters/ch00002-第2章-乙.md":                     "chapters/ch00003-第3章-乙.md",
		"chapters/ch00003-第3章-丙.md":                     "chapters/ch00004-第4章-丙.md",
		"chapters/v00002-第二卷/ch00003-第3章/s00001-第1节.md": "chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md",
		"chapters/v00002-第二卷/ch00003-第3章/s00002-第2节.md": "chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md",
		"chapters/v00002-第二卷/ch00009-序章.md":             "chapters/v00001-第一卷/ch00009-序章.md",
	} {
		if got := remapManuscriptPath(in, renames); got != want {
			t.Fatalf("remap(%q)=%q want %q", in, got, want)
		}
	}
}

func TestChapterInsertDeletePrologueVolumesSectionsAndGuards(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws)
	_ = InitializeChapterStructure(ws, StructureChapters)
	_ = svc.Create("chapters/ch00001-第1章-启程.md", "file", "# 第1章 启程\n\n正文1\n")
	_ = svc.Create("chapters/ch00002-第2章-相遇.md", "file", "\ufeff# 第二章 相遇\r\n\r\n正文2\r\n")
	_ = svc.Create("chapters/ch00003-第3章-决战.md", "file", "夜雨落下。\n")
	_ = svc.SetChapterConfirmed("chapters/ch00002-第2章-相遇.md", true)

	ins, err := insertItem(svc, ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "夜雨", AnchorPath: "chapters/ch00002-第2章-相遇.md", Position: InsertBefore, Labels: zhLabels()})
	if err != nil || ins.CreatedPath != "chapters/ch00002-第2章-夜雨.md" || len(ins.Renames) != 2 || !ins.Renames[0].HeadingUpdated || ins.Renames[1].HeadingUpdated {
		t.Fatalf("insert: %+v err=%v", ins, err)
	}
	if body, _ := svc.ReadFile("chapters/ch00003-第3章-相遇.md"); body != "\ufeff# 第三章 相遇\r\n\r\n正文2\r\n" {
		t.Fatalf("BOM/CRLF heading: %q", body)
	}
	if sum, _ := svc.Summary(); len(sum.Chapters) != 4 || !sum.Chapters[2].Confirmed {
		t.Fatalf("confirmed lost: %+v", sum.Chapters)
	}
	if del, err := deleteItem(svc, "chapters/ch00002-第2章-夜雨.md", true); err != nil || len(del.Renames) != 2 {
		t.Fatalf("delete renumber: %+v err=%v", del, err)
	}
	if body, _ := svc.ReadFile("chapters/ch00002-第2章-相遇.md"); body != "\ufeff# 第二章 相遇\r\n\r\n正文2\r\n" {
		t.Fatalf("heading after delete: %q", body)
	}
	if noRen, err := deleteItem(svc, "chapters/ch00002-第2章-相遇.md", false); err != nil || len(noRen.Renames) != 0 || svc.chapterConfirmedMap()["chapters/ch00002-第2章-相遇.md"] {
		t.Fatalf("delete no-renumber: %+v err=%v", noRen, err)
	}
	if app, err := insertItem(svc, ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "尾章", ParentPath: "chapters", Position: InsertAppend, Labels: zhLabels()}); err != nil || app.CreatedPath != "chapters/ch00004-第4章-尾章.md" {
		t.Fatalf("append gap: %+v err=%v", app, err)
	}

	ws2 := t.TempDir()
	svc2 := NewService(ws2)
	_ = InitializeChapterStructure(ws2, StructureChapters)
	_ = svc2.Create("chapters/ch00001-序章-风暴.md", "file", "# 序章 风暴\n")
	_ = svc2.Create("chapters/ch00002-第一章-启程.md", "file", "# 第一章 启程\n")
	_ = svc2.Create("chapters/ch00003-第二章-相遇.md", "file", "第二章 相遇\n\n正文。\n")
	_ = svc2.Create("chapters/ch00004-尾声-归途.md", "file", "# 尾声 归途\n")
	if r, err := insertItem(svc2, ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "夜雨", AnchorPath: "chapters/ch00003-第二章-相遇.md", Position: InsertBefore, Labels: zhLabels()}); err != nil || r.CreatedPath != "chapters/ch00003-第二章-夜雨.md" {
		t.Fatalf("chinese style insert: %+v err=%v", r, err)
	}
	if r, err := insertItem(svc2, ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "楔子", AnchorPath: "chapters/ch00002-第一章-启程.md", Position: InsertBefore, Labels: zhLabels()}); err != nil || r.CreatedPath != "chapters/ch00002-楔子.md" {
		t.Fatalf("preface insert: %+v err=%v", r, err)
	}
	sum2, _ := svc2.Summary()
	gotTitles := make([]string, len(sum2.Chapters))
	for i, c := range sum2.Chapters {
		gotTitles[i] = c.DisplayTitle
	}
	if !reflect.DeepEqual(gotTitles, []string{"序章 风暴", "楔子", "第一章 启程", "第二章 夜雨", "第三章 相遇", "尾声 归途"}) {
		t.Fatalf("titles=%v", gotTitles)
	}

	wsLegacy := t.TempDir()
	svcL := NewService(wsLegacy)
	_ = InitializeChapterStructure(wsLegacy, StructureChapters)
	_ = svcL.Create("chapters/alpha.md", "file", "A")
	_ = svcL.Create("chapters/beta.md", "file", "B")
	if r, err := insertItem(svcL, ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "middle", AnchorPath: "chapters/beta.md", Position: InsertBefore, Labels: zhLabels()}); err != nil {
		t.Fatal(err)
	} else if s, _ := svcL.Summary(); len(s.Chapters) != 3 || s.Chapters[1].Path != r.CreatedPath {
		t.Fatalf("legacy order: %+v", s.Chapters)
	}

	ws3 := t.TempDir()
	svc3 := NewService(ws3)
	_ = InitializeChapterStructure(ws3, StructureVolumes)
	_ = svc3.Create("chapters/v00001-第一卷-远行/ch00001-第1章-甲.md", "file", "# 第1章 甲\n")
	_ = svc3.Create("chapters/v00001-第一卷-远行/ch00002-第2章-乙.md", "file", "# 第2章 乙\n")
	_ = svc3.Create("chapters/v00002-第二卷-归途/ch00003-第3章-丙.md", "file", "# 第3章 丙\n")
	_ = svc3.SetChapterConfirmed("chapters/v00002-第二卷-归途/ch00003-第3章-丙.md", true)
	if _, err := insertItem(svc3, ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "过渡", ParentPath: "chapters/v00001-第一卷-远行", Position: InsertAppend, Labels: zhLabels()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc3.ReadFile("chapters/v00002-第二卷-归途/ch00004-第4章-丙.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := deleteItem(svc3, "chapters/v00001-第一卷-远行", true); err != nil {
		t.Fatal(err)
	}
	if s, _ := svc3.Summary(); len(s.Chapters) != 1 || s.Chapters[0].Path != "chapters/v00001-第一卷-归途/ch00001-第1章-丙.md" || !s.Chapters[0].Confirmed {
		t.Fatalf("after volume delete: %+v", s.Chapters)
	}

	ws4 := t.TempDir()
	svc4 := NewService(ws4)
	_ = InitializeChapterStructure(ws4, StructureVolumes)
	_ = svc4.Create("chapters/v00001-第一卷/ch00001-第一章-甲.md", "file", "# 第一章 甲\n")
	_ = svc4.Create("chapters/v00002-第二卷/ch00002-第一章-乙.md", "file", "# 第一章 乙\n")
	_, _ = insertItem(svc4, ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "新章", AnchorPath: "chapters/v00001-第一卷/ch00001-第一章-甲.md", Position: InsertBefore, Labels: zhLabels()})
	if _, err := svc4.ReadFile("chapters/v00002-第二卷/ch00003-第一章-乙.md"); err != nil {
		t.Fatalf("per-volume restart lost: %v", err)
	}
	prev, err := svc4.PreviewRenumber(NumberingModeContinuous)
	if err != nil || len(prev.Renames) != 1 {
		t.Fatalf("renumber preview: %+v err=%v", prev, err)
	}
	_, _ = svc4.ApplyRenumber(prev)
	if _, err := svc4.ReadFile("chapters/v00002-第二卷/ch00003-第三章-乙.md"); err != nil {
		t.Fatalf("continuous mode failed: %v", err)
	}

	ws5 := t.TempDir()
	svc5 := NewService(ws5)
	_ = InitializeChapterStructure(ws5, StructureSections)
	_ = svc5.Create("chapters/v00001-远行/ch00001-第1章-启程/s00001-第1节-晨.md", "file", "# 第1节 晨\n")
	_ = svc5.Create("chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-夜.md", "file", "# 第2节 夜\n")
	_ = svc5.SetChapterConfirmed("chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-夜.md", true)
	_, _ = insertItem(svc5, ManuscriptInsertOptions{Kind: ManuscriptItemSection, Title: "午", AnchorPath: "chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-夜.md", Position: InsertBefore, Labels: zhLabels()})
	chIns, err := insertItem(svc5, ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "前奏", AnchorPath: "chapters/v00001-远行/ch00001-第1章-启程", Position: InsertBefore, Labels: zhLabels()})
	if err != nil || chIns.CreatedPath != "chapters/v00001-远行/ch00001-第1章-前奏" || !svc5.chapterConfirmedMap()["chapters/v00001-远行/ch00002-第2章-启程/s00003-第3节-夜.md"] {
		t.Fatalf("section/chapter insert: %+v err=%v", chIns, err)
	}
	if _, err := deleteItem(svc5, `chapters\v00001-远行`, true); !errors.Is(err, ErrInvalidManuscriptTarget) {
		t.Fatalf("backslash error: %v", err)
	}
	if _, err := deleteItem(svc5, "chapters", true); !errors.Is(err, ErrInvalidManuscriptTarget) {
		t.Fatalf("root delete error: %v", err)
	}
	if _, err := insertItem(svc5, ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "...", ParentPath: "chapters/v00001-远行", Position: InsertAppend, Labels: zhLabels()}); !errors.Is(err, ErrInvalidManuscriptFormat) {
		t.Fatalf("dot title error: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "out.md")
	_ = os.WriteFile(outside, []byte("s"), 0o644)
	if os.Symlink(outside, filepath.Join(ws, "chapters", "ch00009-link.md")) == nil {
		if _, err := svc.PreviewRenumber(NumberingModeAuto); !errors.Is(err, ErrUnsupportedStructure) {
			t.Fatalf("symlink accepted: %v", err)
		}
	}
}

func TestNovelImportAndStructureConversion(t *testing.T) {
	if p, err := PreviewNovelImport("长夜.md", []byte("# 序章\n\n开场。\n\n第一章 风起\n\n正文1\n\n## 第二章 雨落\n\n正文2")); err != nil || p.Title != "长夜" || p.ChapterCount != 3 {
		t.Fatalf("md preview: %+v err=%v", p, err)
	}
	gb, _ := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("第一章 风起\n\n正文1\n\n第二章 雨落\n\n正文2"))
	if p, err := PreviewNovelImport("长夜.txt", gb); err != nil || p.ChapterCount != 2 || p.Chapters[0].Title != "第一章 风起" {
		t.Fatalf("gb18030 preview: %+v err=%v", p, err)
	}
	for in, want := range map[string]string{"> a": "\\> a", "# a": "\\# a", "- a": "\\- a", "1. a": "1\\. a", "```a": "\\```a", "    a": "a", "\ta": "a", "　a": "　a"} {
		if got := normalizePlainTextLineForMarkdown(in); got != want {
			t.Fatalf("escape(%q)=%q want %q", in, got, want)
		}
	}
	d1 := t.TempDir()
	_ = NewState(d1).InitWorkspace()
	p1, paths1, err := ImportNovelToWorkspace(d1, "蓝天.txt", []byte("第一卷 蓝天之上\n\n第一章 起飞\n    四空格\n\tTab\n第二章 巡航\n正文2\n\n第二卷 风暴\n\n第三章 穿云\n正文3"))
	if err != nil || p1.Language != NovelImportLanguageChinese || !reflect.DeepEqual(paths1, []string{"chapters/v00001-第一卷-蓝天之上/ch00001-第一章-起飞.md", "chapters/v00001-第一卷-蓝天之上/ch00002-第二章-巡航.md", "chapters/v00002-第二卷-风暴/ch00003-第三章-穿云.md"}) {
		t.Fatalf("volume import: %+v paths=%v err=%v", p1, paths1, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(d1, filepath.FromSlash(paths1[0]))); string(raw) != "第一章 起飞\n\n四空格\n\nTab\n" {
		t.Fatalf("txt formatting: %q", raw)
	}
	dEn := t.TempDir()
	_ = NewState(dEn).InitWorkspace()
	if pEn, pathsEn, err := ImportNovelToWorkspace(dEn, "en.txt", []byte("Chapter 1 Origin\nOne.\n\nChapter 2 Flight\nTwo.")); err != nil || pEn.Language != NovelImportLanguageEnglish || pathsEn[0] != "chapters/ch00001-Chapter-1-Origin.md" {
		t.Fatalf("en import: %+v paths=%v err=%v", pEn, pathsEn, err)
	}

	if p, err := PreviewNovelImport("蓝天.txt", []byte("序章\n开场。\n\n卷一 蓝天\n正文\n\n第一章 起飞\n正文"), NovelImportOptions{InferSplitRegex: func(string) (string, error) { t.Fatal("should not call agent"); return "", nil }}); err != nil || p.SplitStrategy != NovelImportSplitStrategyLocal || p.ChapterCount != 3 {
		t.Fatalf("local strategy: %+v err=%v", p, err)
	}
	if p, err := PreviewNovelImport("异形.txt", []byte("== A ==\n1\n\n== B ==\n2"), NovelImportOptions{SampleChars: 3000, InferSplitRegex: func(string) (string, error) { return `^==\s*(.+?)\s*==$`, nil }}); err != nil || p.SplitStrategy != NovelImportSplitStrategyAgent || p.ChapterCount != 2 || p.SampleChars != 3000 {
		t.Fatalf("agent regex: %+v err=%v", p, err)
	}
	if p, err := PreviewNovelImport("回退.txt", []byte("== A ==\n1\n\n== B ==\n2"), NovelImportOptions{InferSplitRegex: func(string) (string, error) { return "", os.ErrNotExist }}); err != nil || p.SplitStrategy != NovelImportSplitStrategyBuiltin || len(p.Warnings) == 0 || p.Warnings[0] != NovelImportAgentFallbackWarning {
		t.Fatalf("agent fallback: %+v err=%v", p, err)
	}
	if p, err := PreviewNovelImport("c.txt", []byte("@@ A\n1\n\n@@ B\n2"), NovelImportOptions{SplitRegex: `^@@\s*(.+)$`, SampleChars: 1000000}); err != nil || p.SplitStrategy != NovelImportSplitStrategyCustom || p.SampleChars != NovelImportMaxSampleChars {
		t.Fatalf("custom regex: %+v err=%v", p, err)
	}
	if _, err := PreviewNovelImport("b.txt", []byte("A\n正文"), NovelImportOptions{SplitRegex: `(`}); err == nil {
		t.Fatal("accepted invalid regex")
	}
	if _, err := PreviewNovelImport("novel.pdf", []byte("x")); err == nil {
		t.Fatal("accepted pdf")
	}
	if _, err := PreviewNovelImport("novel.txt", []byte{0xff, 0xfe}); err == nil {
		t.Fatal("accepted invalid utf-8")
	}

	ws3 := t.TempDir()
	src3 := "第一卷 启程\n第一章 清晨\n章引言。\n第一节 出发\n甲正文。\n第二节 夜色\n乙正文。\n第二章 相遇\n第一节 出发\n丙正文。"
	p3, paths3, err := ImportNovelToWorkspace(ws3, "旅程.txt", []byte(src3))
	if err != nil || p3.Structure != StructureSections || len(paths3) != 4 {
		t.Fatalf("3-level import: %+v paths=%v err=%v", p3, paths3, err)
	}
	exp3, err := NewService(ws3).ExportTextWithScope(BookMeta{Title: "旅程"}, TextExportScope{})
	if err != nil || !strings.Contains(exp3.Content, "章引言。") || !strings.Contains(exp3.Content, "第二章 相遇") {
		t.Fatalf("3-level export: %+v err=%v", exp3, err)
	}

	wsConv := t.TempDir()
	svcC := NewService(wsConv)
	_ = InitializeChapterStructure(wsConv, StructureChapters)
	_ = svcC.Create("chapters/ch00001-第一章-启程.md", "file", "# 第一章 启程\n\n完整正文。\n")
	_ = svcC.SetChapterConfirmed("chapters/ch00001-第一章-启程.md", true)
	titles := StructureTitles{Volume: "第一卷", Section: "第一节"}
	plan, _ := svcC.PreviewStructure(StructureSections, titles)
	if err := svcC.ApplyStructure(plan); err != nil {
		t.Fatal(err)
	}
	_ = svcC.Create("chapters/v00001-第一卷/ch00002-空章", "dir", "")
	for _, target := range []ChapterStructure{StructureVolumes, StructureChapters} {
		pl, err := svcC.PreviewStructure(target, titles)
		if err != nil || svcC.ApplyStructure(pl) != nil {
			t.Fatalf("convert to %s: %v", target, err)
		}
		if ex, _ := svcC.ExportTextWithScope(BookMeta{}, TextExportScope{}); strings.Count(ex.Content, "完整正文。") != 1 {
			t.Fatalf("prose lost on %s", target)
		}
	}
	_ = os.WriteFile(filepath.Join(wsConv, "chapters", "notes.pdf"), []byte("owned"), 0o644)
	if _, err := svcC.PreviewStructure(StructureVolumes, titles); err == nil {
		t.Fatal("accepted extra non-chapter file during conversion")
	}
}

func TestFilesTreeSafePathReplacerAndExport(t *testing.T) {
	ws := t.TempDir()
	for _, tc := range []struct {
		p       string
		wantErr bool
	}{
		{"chapters/ch01.md", false}, {filepath.Join(ws, "chapters/ch01.md"), true},
		{"../outside.md", true}, {".nova/session.jsonl", true}, {"chapters/.secret", true},
	} {
		if _, err := SafePath(ws, tc.p); (err != nil) != tc.wantErr {
			t.Fatalf("SafePath(%q) err=%v wantErr=%v", tc.p, err, tc.wantErr)
		}
	}

	svc := NewService(ws)
	if err := svc.Create("chapters/ch01.md", "file", "hello"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Create("chapters/ch01.md", "file", "hello"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate create: %v", err)
	}
	if np, err := svc.Rename("chapters/ch01.md", "ch01-new.md"); err != nil || np != "chapters/ch01-new.md" {
		t.Fatalf("rename: %q err=%v", np, err)
	}
	if _, err := svc.Rename("chapters/ch01-new.md", "nested/x.md"); err == nil {
		t.Fatal("accepted slash in rename")
	}
	_ = svc.Create("chapters/final.md", "file", "final")
	if _, err := svc.Rename("chapters/ch01-new.md", "FINAL.md"); err == nil || !strings.Contains(err.Error(), "portable filename collision") {
		t.Fatalf("expected portable collision: %v", err)
	}
	_ = svc.Create("chapters/vol/a.md", "file", "a")
	if err := svc.Delete("chapters/vol"); err != nil || svc.Delete("chapters/ch01-new.md") != nil {
		t.Fatal("delete failed")
	}

	wsT := t.TempDir()
	for _, d := range []string{".nova", "z_dir", "a_dir"} {
		_ = os.MkdirAll(filepath.Join(wsT, d), 0o755)
	}
	_ = os.WriteFile(filepath.Join(wsT, "b.md"), []byte("b"), 0o644)
	_ = os.WriteFile(filepath.Join(wsT, "a.md"), []byte("a"), 0o644)
	tree, _ := NewService(wsT).Tree()
	if got := []string{tree[0].Name, tree[1].Name, tree[2].Name, tree[3].Name}; !reflect.DeepEqual(got, []string{"a_dir", "z_dir", "a.md", "b.md"}) {
		t.Fatalf("tree order=%v", got)
	}
	wsOrd := t.TempDir()
	chDir := filepath.Join(wsOrd, "chapters")
	_ = os.MkdirAll(chDir, 0o755)
	for _, n := range []string{"第十一章-潮声.md", "第一百一十一章-归途.md", "第一章-开局.md", "序章.md", "第十章-交锋.md"} {
		_ = os.WriteFile(filepath.Join(chDir, n), []byte("x"), 0o644)
	}
	for _, n := range []string{"第十一卷-潮声", "第一卷-开局", "第十卷-交锋"} {
		_ = os.MkdirAll(filepath.Join(chDir, n), 0o755)
	}
	ordTree, _ := NewService(wsOrd).Tree()
	var names []string
	for _, c := range ordTree[0].Children {
		names = append(names, c.Name)
	}
	if !reflect.DeepEqual(names, []string{"第一卷-开局", "第十卷-交锋", "第十一卷-潮声", "序章.md", "第一章-开局.md", "第十章-交锋.md", "第十一章-潮声.md", "第一百一十一章-归途.md"}) {
		t.Fatalf("chinese ordinal sort=%v", names)
	}

	for _, tc := range []struct {
		pat, rep, in, want string
		regex              bool
		count              int
	}{
		{"hello", "hi", "Hello HELLO hello world", "hi hi hi world", false, 3},
		{"Alice", "Bob", "Alice met alice and ALICE", "Bob met Bob and Bob", false, 3},
		{"Chapter 1", "Chapter One", "chapter 1 / CHAPTER 1", "Chapter One / Chapter One", false, 2},
		{"Denova", "X", "unrelated text", "unrelated text", false, 0},
		{"林川", "陆离", "林川遇见小林川", "陆离遇见小陆离", false, 2},
		{`(林川)和(韩月)`, "$2与$1", "林川和韩月进城", "韩月与林川进城", true, 1},
		{`(\w+)@example\.com`, "$1 [at] cost $5 $$ $9", "contact bob@example.com now", "contact bob [at] cost $5 $ $9 now", true, 1},
		{"abc", "x", "ABC abc", "ABC x", true, 1},
		{`\d+`, "N", "第1章\n第23章\n", "第N章\n第N章\n", true, 2},
		{"none", "x", "正文", "正文", false, 0},
	} {
		r, err := NewReplacer(tc.pat, tc.rep, SearchOptions{Regex: tc.regex})
		if err != nil {
			t.Fatal(err)
		}
		if got, n := r.ReplaceAll(tc.in); got != tc.want || n != tc.count {
			t.Fatalf("Replace(%q)=%q(%d) want %q(%d)", tc.pat, got, n, tc.want, tc.count)
		}
	}
	if _, err := NewReplacer("(unclosed", "x", SearchOptions{Regex: true}); !errors.Is(err, ErrInvalidSearchRegex) {
		t.Fatalf("invalid regex: %v", err)
	}
	for _, pat := range []string{"a*", `(?:x)?`, "^"} {
		if _, err := NewReplacer(pat, "x", SearchOptions{Regex: true}); !errors.Is(err, ErrRegexMatchesEmpty) {
			t.Fatalf("empty regex %q: %v", pat, err)
		}
	}
	wsR := t.TempDir()
	stateRoot := filepath.Join(wsR, "stores", "p1")
	_ = os.MkdirAll(stateRoot, 0o755)
	_ = os.WriteFile(filepath.Join(stateRoot, "s.json"), []byte("x"), 0o644)
	_ = NewService(wsR).Create("chapters/ch01.md", "file", "a")
	_ = NewService(wsR).Create("cover.png", "file", "bin")
	if cands, err := ListReplaceCandidateFiles(wsR, ReplaceCandidateOptions{ExcludedRoots: []string{stateRoot}}); err != nil || !reflect.DeepEqual(cands, []string{"chapters/ch01.md"}) {
		t.Fatalf("candidates=%v err=%v", cands, err)
	}

	wsM := t.TempDir()
	for rel, body := range map[string]string{
		"chapters/ch01.md":                                     `He said "items" in chapter 1.`,
		"ideas.md":                                             `"items" idea`,
		"setting/outline.md":                                   `"items" outline`,
		"notes/custom.json":                                    `{"note":"items"}`,
		"setting/lore/items.json":                              `{"version":3,"items":[]}`,
		"setting/lore/backups/categories-migration-abc.json":   `{"version":2,"items":[]}`,
		"setting/interactive-openings.json":                    `{"openings":[{"title":"items"}]}`,
		"interactive/story/index.json":                         `{"version":2,"stories":[{"title":"items"}]}`,
		"interactive/story-schema/story-1-actor-state.json":    `{"version":1,"items":[]}`,
		"assets/lore/meta.json":                                `{"version":1,"files":{"a.png":{"prompt":"items"}}}`,
		"assets/writing/meta.json":                             `{"version":1,"files":{"b.png":{"prompt":"items"}}}`,
		"assets/covers/meta.json":                              `{"version":1,"files":{"c.png":{"prompt":"items"}}}`,
		"assets/game/story-A1/meta.json":                       `{"version":1,"files":{"d.png":{"prompt":"items"}}}`,
		"book.json":                                            `{"title":"items"}`,
	} {
		p := filepath.Join(wsM, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	wantEditable := []string{"chapters/ch01.md", "ideas.md", "notes/custom.json", "setting/outline.md"}
	if cands, err := ListReplaceCandidateFiles(wsM, ReplaceCandidateOptions{ExcludeManagedStructured: true}); err != nil || !reflect.DeepEqual(cands, wantEditable) {
		t.Fatalf("book replace candidates=%v want=%v err=%v", cands, wantEditable, err)
	}
	if hits, err := SearchWorkspace(wsM, "items", 100, SearchOptions{ExcludeManagedStructured: true}); err != nil {
		t.Fatalf("book search failed: %v", err)
	} else {
		for _, h := range hits {
			if IsManagedStructuredPath(h.Path) {
				t.Fatalf("book search leaked managed structured path %q: %+v", h.Path, hits)
			}
		}
		if len(hits) != len(wantEditable) {
			t.Fatalf("book search hits=%+v want %d editable paths", hits, len(wantEditable))
		}
	}
	if allCands, err := ListReplaceCandidateFiles(wsM, ReplaceCandidateOptions{}); err != nil || len(allCands) != 14 {
		t.Fatalf("unscoped replace candidates=%v err=%v", allCands, err)
	}

	empty := t.TempDir()
	_ = os.MkdirAll(filepath.Join(empty, "chapters"), 0o755)
	_ = os.WriteFile(filepath.Join(empty, "chapters", "ch00001-空.md"), nil, 0o644)
	if _, err := NewService(empty).ExportTextWithScope(BookMeta{Title: "空"}, TextExportScope{}); !errors.Is(err, ErrNoExportableChapters) {
		t.Fatalf("empty export: %v", err)
	}
	root := t.TempDir()
	for rel, body := range map[string]string{
		"chapters/v00001-第一卷-风起/ch00001-第一章-开局.md":               "# 第一章 开局\n\n正文1。",
		"chapters/v00001-第一卷-风起/ch00002-第二章-空章.md":               "",
		"chapters/v00001-第一卷-风起/ch00003-第三章-追光.md":               "# 第三章 追光\n\n正文3。",
		"chapters/v00001-第一卷-风起/ch00004-第四章-破晓.md":               "# 第四章 破晓\n\n正文4。",
		"chapters/v00002-第二卷-云涌/g01-上篇-初入/ch00001-第一章-远行.md":     "# 第一章 远行\n\n上篇1。",
		"chapters/v00002-第二卷-云涌/g02-下篇-归途/ch00003-第三章-重逢.md":     "# 第三章 重逢\n\n下篇3。",
		"chapters/v00003-第三卷-星海/ch00001-第一章-启航/s00001-第一节-清晨.md": "# 第一节 清晨\n\n星海1。",
		"chapters/v00003-第三卷-星海/ch00001-第一章-启航/s00002-第二节-夜色.md": "# 第二节 夜色\n\n星海2。",
		"chapters/v00003-第三卷-星海/ch00003-第三章-仅标题.md":              "# 第三章 仅标题\n",
		"setting/outline.md": "# 大纲\n\n不导出",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	_ = os.MkdirAll(filepath.Join(root, "chapters", "v00004-第四卷-空卷"), 0o755)
	esvc, meta := NewService(root), BookMeta{Title: "星河边境", Author: "Denova"}
	full, err := esvc.ExportTextWithScope(meta, TextExportScope{})
	if err != nil || full.ChapterCount != 7 || strings.Contains(full.Content, "# 第一章 开局") || strings.Contains(full.Content, "第二章 空章") {
		t.Fatalf("full export: count=%d err=%v", full.ChapterCount, err)
	}
	if rootRes, err := esvc.ExportTextWithScope(meta, TextExportScope{Target: "chapters"}); err != nil || rootRes.Content != full.Content {
		t.Fatalf("root scope differed: err=%v", err)
	}
	for _, tc := range []struct {
		scope        TextExportScope
		count        int
		want, forbid []string
	}{
		{TextExportScope{Target: "chapters/v00001-第一卷-风起"}, 3, []string{"第一卷 风起", "正文1。", "正文3。", "正文4。"}, []string{"第二章 空章", "第二卷 云涌"}},
		{TextExportScope{Target: "chapters/v00002-第二卷-云涌/g01-上篇-初入"}, 1, []string{"第二卷 云涌", "上篇1。"}, []string{"下篇3。"}},
		{TextExportScope{Target: "chapters/v00003-第三卷-星海/ch00001-第一章-启航/s00002-第二节-夜色.md"}, 1, []string{"第三卷 星海", "星海2。"}, []string{"星海1。"}},
		{TextExportScope{From: "chapters/v00001-第一卷-风起/ch00002-第二章-空章.md", To: "chapters/v00002-第二卷-云涌/g01-上篇-初入/ch00001-第一章-远行.md"}, 3, []string{"正文3。", "正文4。", "上篇1。"}, []string{"正文1。", "下篇3。"}},
		{TextExportScope{From: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md", To: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"}, 1, []string{"正文1。"}, []string{"正文3。"}},
	} {
		got, err := esvc.ExportTextWithScope(meta, tc.scope)
		if err != nil || got.ChapterCount != tc.count {
			t.Fatalf("scope %+v: count=%d err=%v", tc.scope, got.ChapterCount, err)
		}
		last := -1
		for _, w := range tc.want {
			if idx := strings.Index(got.Content, w); idx <= last {
				t.Fatalf("scope %+v missing/out-of-order %q", tc.scope, w)
			} else {
				last = idx
			}
		}
		for _, f := range tc.forbid {
			if strings.Contains(got.Content, f) {
				t.Fatalf("scope %+v leaked %q", tc.scope, f)
			}
		}
	}
	for _, tc := range []struct {
		scope TextExportScope
		want  error
	}{
		{TextExportScope{Target: "chapters/v00001-第一卷-风起", From: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"}, ErrInvalidExportScope},
		{TextExportScope{From: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"}, ErrInvalidExportScope},
		{TextExportScope{From: "chapters/v00001-第一卷-风起/ch00004-第四章-破晓.md", To: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"}, ErrInvalidExportScope},
		{TextExportScope{From: "chapters/v00001-第一卷-风起", To: "chapters/v00001-第一卷-风起/ch00003-第三章-追光.md"}, ErrInvalidExportScope},
		{TextExportScope{From: "chapters", To: "chapters/v00001-第一卷-风起"}, ErrInvalidExportScope},
		{TextExportScope{Target: "setting/outline.md"}, ErrInvalidExportScope},
		{TextExportScope{Target: "chapters/.structure.json"}, ErrInvalidExportScope},
		{TextExportScope{Target: "chapters/v99999-missing"}, ErrExportScopeNotFound},
		{TextExportScope{Target: "chapters/v00004-第四卷-空卷"}, ErrNoExportableChapters},
		{TextExportScope{Target: "chapters/v00003-第三卷-星海/ch00003-第三章-仅标题.md"}, ErrNoExportableChapters},
	} {
		if _, err := esvc.ExportTextWithScope(meta, tc.scope); !errors.Is(err, tc.want) {
			t.Fatalf("scope %+v err=%v want %v", tc.scope, err, tc.want)
		}
	}
}

func TestMetaStoreStateInitAndWorkspaceContext(t *testing.T) {
	parent := t.TempDir()
	firstRoot, secondRoot := filepath.Join(parent, "first"), filepath.Join(parent, "second")
	contentRoot, stateRoot := filepath.Join(firstRoot, "projects", "portable-book"), filepath.Join(firstRoot, "stores", "Portable-Book")
	_ = os.MkdirAll(filepath.Join(firstRoot, "book_meta"), 0o700)
	_ = os.MkdirAll(contentRoot, 0o700)
	raw, _ := json.Marshal(StoredMeta{Path: `C:\old-root\Projects\Portable-Book`, BookMeta: BookMeta{Title: "Portable", Author: "Writer"}})
	_ = os.WriteFile(filepath.Join(firstRoot, "book_meta", "legacy.json"), raw, 0o600)
	if err := NewMetaStore(firstRoot).MigrateLegacy(contentRoot, stateRoot); err != nil {
		t.Fatal(err)
	}
	_ = os.Rename(firstRoot, secondRoot)
	relocated, err := NewMetaStore(secondRoot).Read(filepath.Join(secondRoot, "projects", "portable-book"), filepath.Join(secondRoot, "stores", "Portable-Book"))
	if err != nil || relocated.Title != "Portable" || relocated.Author != "Writer" {
		t.Fatalf("relocated=%#v err=%v", relocated, err)
	}
	var persisted map[string]any
	metaBytes, _ := os.ReadFile(filepath.Join(secondRoot, "stores", "Portable-Book", "meta.json"))
	_ = json.Unmarshal(metaBytes, &persisted)
	if _, hasPath := persisted["path"]; hasPath {
		t.Fatalf("persisted absolute path: %s", metaBytes)
	}

	root := t.TempDir()
	bookDir := filepath.Join(root, "book-name")
	_ = os.MkdirAll(bookDir, 0o755)
	store, sRoot := NewMetaStore(filepath.Join(root, "denova")), filepath.Join(root, "denova", "stores", "book")
	if def, err := store.Read(bookDir, filepath.Join(root, "missing-state")); err != nil || def.Title != "book-name" {
		t.Fatalf("default title: %#v err=%v", def, err)
	}
	_ = os.WriteFile(filepath.Join(bookDir, "book.json"), []byte(`{"title":"Legacy","author":"LegacyA"}`), 0o644)
	if leg, err := store.Read(bookDir, filepath.Join(root, "missing-state")); err != nil || leg.Title != "Legacy" {
		t.Fatalf("legacy read: %#v err=%v", leg, err)
	}
	first, err := store.Write(bookDir, sRoot, BookMeta{Title: "Current", Author: "CurrentA"})
	if err != nil || first.CreatedAt == "" {
		t.Fatalf("write: %#v err=%v", first, err)
	}
	second, err := store.Write(bookDir, sRoot, BookMeta{Title: "Updated"})
	if err != nil || second.CreatedAt != first.CreatedAt || second.UpdatedAt == "" {
		t.Fatalf("update timestamps: %#v", second)
	}
	if got, _ := store.Read(bookDir, sRoot); got.Title != "Updated" {
		t.Fatalf("precedence: %#v", got)
	}

	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, LegacyBrainstormFileName), []byte("# 旧脑暴\n\n核心卖点"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, ".denova", "lore"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ".denova", "lore", "items.json"), []byte(`{"version":1,"items":[]}`), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, ".nova", "lore"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ".nova", "lore", "items.json"), []byte(`{"version":1,"items":[{"id":"hero","name":"林川"}]}`), 0o644)
	st := NewState(dir)
	if err := st.InitWorkspace(); err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{filepath.Join(dir, "setting", CharacterStatesFileName), st.SessionDir(), filepath.Join(dir, LegacyBrainstormFileName)} {
		if _, err := os.Stat(absent); !os.IsNotExist(err) {
			t.Fatalf("unexpected path exists: %s", absent)
		}
	}
	if ideas, _ := os.ReadFile(filepath.Join(dir, IdeasFileName)); !strings.Contains(string(ideas), "核心卖点") {
		t.Fatalf("brainstorm migration lost content: %q", ideas)
	}
	if loreData, _ := os.ReadFile(lore.ItemsPath(dir)); !strings.Contains(string(loreData), `"id": "hero"`) || !strings.Contains(string(loreData), `"version": 3`) {
		t.Fatalf("lore migration failed: %s", loreData)
	}

	d2 := t.TempDir()
	s2 := NewState(d2)
	_ = os.MkdirAll(filepath.Join(d2, "setting"), 0o755)
	_ = lore.NewStore(d2).Ensure()
	if s2.HasState() {
		t.Fatal("empty workspace should not have state")
	}
	_ = os.WriteFile(filepath.Join(d2, "setting", CharacterStatesFileName), []byte("# 角色"), 0o644)
	if !s2.HasState() {
		t.Fatal("character-states.md should count as state")
	}

	dir3 := t.TempDir()
	st3 := NewState(dir3)
	_ = st3.InitWorkspace()
	if ctx := st3.WorkspaceContext(); ctx.Markdown() != "" {
		t.Fatalf("untouched workspace context not empty: %q", ctx.Markdown())
	}
	for p, body := range map[string]string{
		filepath.Join(dir3, IdeasFileName):                                  "IDEAS_LAZY",
		filepath.Join(dir3, "setting", "outline.md"):                        "OUTLINE_LAZY",
		filepath.Join(dir3, "setting", "progress.md"):                       "PROGRESS_LAZY",
		filepath.Join(dir3, "setting", CharacterStatesFileName):             "CHAR_LAZY",
		filepath.Join(dir3, "setting", "chapter-groups", "group01-west.md"): "GROUP_LAZY",
		filepath.Join(dir3, "chapters", "ch00001-opening.md"):               "CHAP_LAZY",
	} {
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	ls := lore.NewStore(dir3)
	_, _ = ls.Create(lore.ItemInput{ID: "res", Type: "character", Name: "Hero", LoadMode: lore.LoadModeResident, Content: "RES_INLINE"})
	_, _ = ls.Create(lore.ItemInput{ID: "man", Type: "location", Name: "Archive", LoadMode: lore.LoadModeManual, Content: "LORE_LAZY"})
	wc := st3.WorkspaceContext()
	for _, want := range []string{`"ideas.md"`, `"setting/outline.md"`, "RES_INLINE", "Archive"} {
		if !strings.Contains(wc.Stable, want) {
			t.Fatalf("stable missing %q", want)
		}
	}
	for _, want := range []string{`"setting/progress.md"`, `"setting/character-states.md"`, `"chapters/ch00001-opening.md"`} {
		if !strings.Contains(wc.Dynamic, want) {
			t.Fatalf("dynamic missing %q", want)
		}
	}
	for _, lazy := range []string{"IDEAS_LAZY", "OUTLINE_LAZY", "PROGRESS_LAZY", "CHAR_LAZY", "GROUP_LAZY", "CHAP_LAZY", "LORE_LAZY"} {
		if strings.Contains(wc.Markdown(), lazy) {
			t.Fatalf("leaked lazy body %q", lazy)
		}
	}
	_ = os.WriteFile(filepath.Join(dir3, "setting", "outline.md"), []byte("changed body"), 0o644)
	_ = os.WriteFile(filepath.Join(dir3, "chapters", "ch00001-opening.md"), []byte("changed chapter"), 0o644)
	if after := st3.WorkspaceContext(); after != wc {
		t.Fatal("body-only edit rotated workspace context")
	}
	vol := filepath.Join(dir3, "chapters", "v01")
	_ = os.MkdirAll(vol, 0o755)
	_ = os.WriteFile(filepath.Join(vol, "ch01.md"), []byte("1"), 0o600)
	_ = st3.WorkspaceContext()
	info, _ := os.Stat(vol)
	_ = os.WriteFile(filepath.Join(vol, "ch02.md"), []byte("2"), 0o600)
	_ = os.Chtimes(vol, info.ModTime(), info.ModTime())
	if !strings.Contains(st3.WorkspaceContext().Dynamic, "ch02.md") {
		t.Fatal("nested chapter add missed with preserved mtime")
	}
	for i := 1; i <= workspaceContextChapterGroupLimit+1; i++ {
		_ = os.WriteFile(filepath.Join(dir3, "setting", "chapter-groups", fmt.Sprintf("group%02d.md", i)), []byte("p"), 0o644)
	}
	for i := 1; i <= workspaceContextChapterLimit+1; i++ {
		_ = os.WriteFile(filepath.Join(dir3, "chapters", fmt.Sprintf("ch%05d.md", i)), []byte("p"), 0o644)
	}
	if dyn := st3.WorkspaceContext().Dynamic; strings.Contains(dyn, "group01.md") || strings.Contains(dyn, "ch00001.md") || !strings.Contains(dyn, "ch00013.md") {
		t.Fatalf("bounds not enforced:\n%s", dyn)
	}
}

func TestDecodeNovelTextBytesKeepsValidUTF8WithReplacementChar(t *testing.T) {
	input := "第一章 惊蛰\n正文\ufffd\n第二章 开门\n正文\n"
	got, err := decodeNovelTextBytes([]byte(input))
	if err != nil {
		t.Fatalf("decodeNovelTextBytes failed: %v", err)
	}
	if got != input {
		t.Fatalf("valid UTF-8 should be returned unchanged, got %q", got)
	}
}
