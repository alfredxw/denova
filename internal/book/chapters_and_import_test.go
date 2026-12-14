package book

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func zhLabels() OrdinalLabels {
	return OrdinalLabels{
		Chapter: func(order int) string { return fmt.Sprintf("第%d章", order) },
		Section: func(order int) string { return fmt.Sprintf("第%d节", order) },
	}
}

func TestNumeralsOrdinalsAndPathRemap(t *testing.T) {
	for n := 1; n <= 10000; n++ {
		if f := formatChineseNumber(n); parseChineseNumber(f) != n {
			t.Fatalf("chinese %d -> %q -> %d", n, f, parseChineseNumber(f))
		}
	}
	for _, tc := range []struct {
		n    int
		want string
	}{{10, "十"}, {14, "十四"}, {110, "一百一十"}, {10005, "一万零五"}} {
		if got := formatChineseNumber(tc.n); got != tc.want {
			t.Fatalf("formatChineseNumber(%d)=%q want %q", tc.n, got, tc.want)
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
		"chapters/ch00001-第1章-甲.md":                             "chapters/ch00001-第1章-甲.md",
		"chapters/ch00002-第2章-乙.md":                             "chapters/ch00003-第3章-乙.md",
		"chapters/ch00003-第3章-丙.md":                             "chapters/ch00004-第4章-丙.md",
		"chapters/v00002-第二卷/ch00003-第3章/s00001-第1节.md":         "chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md",
		"chapters/v00002-第二卷/ch00003-第3章/s00002-第2节.md":         "chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md",
		"chapters/v00002-第二卷/ch00009-序章.md":                     "chapters/v00001-第一卷/ch00009-序章.md",
	} {
		if got := RemapManuscriptPath(in, renames); got != want {
			t.Fatalf("Remap(%q)=%q want %q", in, got, want)
		}
	}
}

func TestChapterInsertDeletePrologueVolumesSectionsAndGuards(t *testing.T) {
	// 1. Flat chapters: insert, BOM/CRLF heading sync, delete with/without renumber, append with gap.
	ws := t.TempDir()
	svc := NewService(ws)
	_ = InitializeChapterStructure(ws, StructureChapters)
	_ = svc.Create("chapters/ch00001-第1章-启程.md", "file", "# 第1章 启程\n\n正文1\n")
	_ = svc.Create("chapters/ch00002-第2章-相遇.md", "file", "\ufeff# 第二章 相遇\r\n\r\n正文2\r\n")
	_ = svc.Create("chapters/ch00003-第3章-决战.md", "file", "夜雨落下。\n")
	_ = svc.SetChapterConfirmed("chapters/ch00002-第2章-相遇.md", true)

	ins, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "夜雨", AnchorPath: "chapters/ch00002-第2章-相遇.md", Position: InsertBefore, Labels: zhLabels()})
	if err != nil || ins.CreatedPath != "chapters/ch00002-第2章-夜雨.md" || len(ins.Renames) != 2 || !ins.Renames[0].HeadingUpdated || ins.Renames[1].HeadingUpdated {
		t.Fatalf("insert: %+v err=%v", ins, err)
	}
	if body, _ := svc.ReadFile("chapters/ch00003-第3章-相遇.md"); body != "\ufeff# 第三章 相遇\r\n\r\n正文2\r\n" {
		t.Fatalf("BOM/CRLF heading: %q", body)
	}
	if sum, _ := svc.Summary(); len(sum.Chapters) != 4 || !sum.Chapters[2].Confirmed {
		t.Fatalf("confirmed lost: %+v", sum.Chapters)
	}
	if del, err := svc.DeleteManuscriptItem("chapters/ch00002-第2章-夜雨.md", true); err != nil || len(del.Renames) != 2 {
		t.Fatalf("delete renumber: %+v err=%v", del, err)
	}
	if body, _ := svc.ReadFile("chapters/ch00002-第2章-相遇.md"); body != "\ufeff# 第二章 相遇\r\n\r\n正文2\r\n" {
		t.Fatalf("heading after delete: %q", body)
	}
	if noRen, err := svc.DeleteManuscriptItem("chapters/ch00002-第2章-相遇.md", false); err != nil || len(noRen.Renames) != 0 || svc.chapterConfirmedMap()["chapters/ch00002-第2章-相遇.md"] {
		t.Fatalf("delete no-renumber: %+v err=%v", noRen, err)
	}
	if app, err := svc.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "尾章", ParentPath: "chapters", Position: InsertAppend, Labels: zhLabels()}); err != nil || app.CreatedPath != "chapters/ch00004-第4章-尾章.md" {
		t.Fatalf("append gap: %+v err=%v", app, err)
	}

	// 2. Prologue/epilogue preservation, Chinese numeral style, and unprefixed legacy files.
	ws2 := t.TempDir()
	svc2 := NewService(ws2)
	_ = InitializeChapterStructure(ws2, StructureChapters)
	_ = svc2.Create("chapters/ch00001-序章-风暴.md", "file", "# 序章 风暴\n")
	_ = svc2.Create("chapters/ch00002-第一章-启程.md", "file", "# 第一章 启程\n")
	_ = svc2.Create("chapters/ch00003-第二章-相遇.md", "file", "第二章 相遇\n\n正文。\n")
	_ = svc2.Create("chapters/ch00004-尾声-归途.md", "file", "# 尾声 归途\n")
	if r, err := svc2.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "夜雨", AnchorPath: "chapters/ch00003-第二章-相遇.md", Position: InsertBefore, Labels: zhLabels()}); err != nil || r.CreatedPath != "chapters/ch00003-第二章-夜雨.md" {
		t.Fatalf("chinese style insert: %+v err=%v", r, err)
	}
	if r, err := svc2.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "楔子", AnchorPath: "chapters/ch00002-第一章-启程.md", Position: InsertBefore, Labels: zhLabels()}); err != nil || r.CreatedPath != "chapters/ch00002-楔子.md" {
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
	if r, err := svcL.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "middle", AnchorPath: "chapters/beta.md", Position: InsertBefore, Labels: zhLabels()}); err != nil {
		t.Fatal(err)
	} else if s, _ := svcL.Summary(); len(s.Chapters) != 3 || s.Chapters[1].Path != r.CreatedPath {
		t.Fatalf("legacy order: %+v", s.Chapters)
	}

	// 3. Volumes (continuous + delete volume, per-volume restart + mode switch).
	ws3 := t.TempDir()
	svc3 := NewService(ws3)
	_ = InitializeChapterStructure(ws3, StructureVolumes)
	_ = svc3.Create("chapters/v00001-第一卷-远行/ch00001-第1章-甲.md", "file", "# 第1章 甲\n")
	_ = svc3.Create("chapters/v00001-第一卷-远行/ch00002-第2章-乙.md", "file", "# 第2章 乙\n")
	_ = svc3.Create("chapters/v00002-第二卷-归途/ch00003-第3章-丙.md", "file", "# 第3章 丙\n")
	_ = svc3.SetChapterConfirmed("chapters/v00002-第二卷-归途/ch00003-第3章-丙.md", true)
	if _, err := svc3.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "过渡", ParentPath: "chapters/v00001-第一卷-远行", Position: InsertAppend, Labels: zhLabels()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc3.ReadFile("chapters/v00002-第二卷-归途/ch00004-第4章-丙.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc3.DeleteManuscriptItem("chapters/v00001-第一卷-远行", true); err != nil {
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
	_, _ = svc4.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "新章", AnchorPath: "chapters/v00001-第一卷/ch00001-第一章-甲.md", Position: InsertBefore, Labels: zhLabels()})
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

	// 4. Sections, validation guards, and symlink rejection.
	ws5 := t.TempDir()
	svc5 := NewService(ws5)
	_ = InitializeChapterStructure(ws5, StructureSections)
	_ = svc5.Create("chapters/v00001-远行/ch00001-第1章-启程/s00001-第1节-晨.md", "file", "# 第1节 晨\n")
	_ = svc5.Create("chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-夜.md", "file", "# 第2节 夜\n")
	_ = svc5.SetChapterConfirmed("chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-夜.md", true)
	_, _ = svc5.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemSection, Title: "午", AnchorPath: "chapters/v00001-远行/ch00001-第1章-启程/s00002-第2节-夜.md", Position: InsertBefore, Labels: zhLabels()})
	chIns, err := svc5.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "前奏", AnchorPath: "chapters/v00001-远行/ch00001-第1章-启程", Position: InsertBefore, Labels: zhLabels()})
	if err != nil || chIns.CreatedPath != "chapters/v00001-远行/ch00001-第1章-前奏" || !svc5.chapterConfirmedMap()["chapters/v00001-远行/ch00002-第2章-启程/s00003-第3节-夜.md"] {
		t.Fatalf("section/chapter insert: %+v err=%v", chIns, err)
	}
	if _, err := svc5.DeleteManuscriptItem(`chapters\v00001-远行`, true); !errors.Is(err, ErrInvalidManuscriptTarget) {
		t.Fatalf("backslash error: %v", err)
	}
	if _, err := svc5.DeleteManuscriptItem("chapters", true); !errors.Is(err, ErrInvalidManuscriptTarget) {
		t.Fatalf("root delete error: %v", err)
	}
	if _, err := svc5.InsertManuscriptItem(ManuscriptInsertOptions{Kind: ManuscriptItemChapter, Title: "...", ParentPath: "chapters/v00001-远行", Position: InsertAppend, Labels: zhLabels()}); !errors.Is(err, ErrInvalidManuscriptFormat) {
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
	// 1. Markdown, GB18030, volumes, English/Chinese filename styles, txt line breaks & markdown escaping.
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

	// 2. Local/Agent/Custom regex, fallback warning, sample clamping, and unsupported file errors.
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

	// 3. Three-level import & structure conversion round-trips.
	ws3 := t.TempDir()
	src3 := "第一卷 启程\n第一章 清晨\n章引言。\n第一节 出发\n甲正文。\n第二节 夜色\n乙正文。\n第二章 相遇\n第一节 出发\n丙正文。"
	p3, paths3, err := ImportNovelToWorkspace(ws3, "旅程.txt", []byte(src3))
	if err != nil || p3.Structure != StructureSections || len(paths3) != 4 {
		t.Fatalf("3-level import: %+v paths=%v err=%v", p3, paths3, err)
	}
	exp3, err := NewService(ws3).ExportText(BookMeta{Title: "旅程"})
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
		if ex, _ := svcC.ExportText(BookMeta{}); strings.Count(ex.Content, "完整正文。") != 1 {
			t.Fatalf("prose lost on %s", target)
		}
	}
	_ = os.WriteFile(filepath.Join(wsConv, "chapters", "notes.pdf"), []byte("owned"), 0o644)
	if _, err := svcC.PreviewStructure(StructureVolumes, titles); err == nil {
		t.Fatal("accepted extra non-chapter file during conversion")
	}
}
