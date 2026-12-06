package book

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceExportTextAssemblesReadableManuscript(t *testing.T) {
	root := t.TempDir()
	chapterDir := filepath.Join(root, "chapters", "v00001-第一卷-风起")
	if err := os.MkdirAll(chapterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"ch00002-第二章-追光.md": "# 第二章 追光\n\n林川踏入雨夜。",
		"ch00001-第一章-开局.md": "第一章 开局\n\n天亮了。",
		"ch00003-第三章-空章.md": "",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(chapterDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	result, err := NewService(root).ExportText(BookMeta{Title: "星河边境", Author: "Denova"})
	if err != nil {
		t.Fatal(err)
	}

	if result.ChapterCount != 2 {
		t.Fatalf("chapter count = %d", result.ChapterCount)
	}
	wantOrder := []string{
		"星河边境",
		"作者: Denova",
		"第一卷 风起",
		"第一章 开局",
		"天亮了。",
		"第二章 追光",
		"林川踏入雨夜。",
	}
	last := -1
	for _, item := range wantOrder {
		index := strings.Index(result.Content, item)
		if index == -1 {
			t.Fatalf("export missing %q:\n%s", item, result.Content)
		}
		if index <= last {
			t.Fatalf("export order mismatch around %q:\n%s", item, result.Content)
		}
		last = index
	}
	if strings.Contains(result.Content, "# 第二章 追光") || strings.Contains(result.Content, "第三章 空章") {
		t.Fatalf("export should remove duplicate headings and skip empty chapters:\n%s", result.Content)
	}
}

func TestServiceExportTextRequiresNonEmptyChapters(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "chapters"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "chapters", "ch00001-空章.md"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := NewService(root).ExportText(BookMeta{Title: "空书"})
	if !errors.Is(err, ErrNoExportableChapters) {
		t.Fatalf("err = %v, want ErrNoExportableChapters", err)
	}
}

func TestServiceExportTextWithScopeCoversHierarchyAndRanges(t *testing.T) {
	root := t.TempDir()
	writeFiles := map[string]string{
		"chapters/v00001-第一卷-风起/ch00001-第一章-开局.md":               "# 第一章 开局\n\n第一卷第一章正文。",
		"chapters/v00001-第一卷-风起/ch00002-第二章-空章.md":               "",
		"chapters/v00001-第一卷-风起/ch00003-第三章-追光.md":               "# 第三章 追光\n\n第一卷第三章正文。",
		"chapters/v00001-第一卷-风起/ch00004-第四章-破晓.md":               "# 第四章 破晓\n\n第一卷第四章正文。",
		"chapters/v00002-第二卷-云涌/g01-上篇-初入/ch00001-第一章-远行.md":     "# 第一章 远行\n\n上篇第一章正文。",
		"chapters/v00002-第二卷-云涌/g01-上篇-初入/ch00002-第二章-旧友.md":     "# 第二章 旧友\n\n上篇第二章正文。",
		"chapters/v00002-第二卷-云涌/g02-下篇-归途/ch00003-第三章-重逢.md":     "# 第三章 重逢\n\n下篇第三章正文。",
		"chapters/v00003-第三卷-星海/ch00001-第一章-启航/s00001-第一节-清晨.md": "# 第一节 清晨\n\n第三卷第一节正文。",
		"chapters/v00003-第三卷-星海/ch00001-第一章-启航/s00002-第二节-夜色.md": "# 第二节 夜色\n\n第三卷第二节正文。",
		"chapters/v00003-第三卷-星海/ch00002-第二章-跃迁/s00001-第一节-点火.md": "# 第一节 点火\n\n跃迁第一节正文。",
		"chapters/v00003-第三卷-星海/ch00003-第三章-仅标题.md":              "# 第三章 仅标题\n",
		"setting/outline.md":                                     "# 大纲\n\n不该被导出。",
	}
	for rel, content := range writeFiles {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "chapters", "v00004-第四卷-空卷"), 0o755); err != nil {
		t.Fatal(err)
	}

	svc := NewService(root)
	meta := BookMeta{Title: "星河边境", Author: "Denova"}

	assertContainsInOrder := func(t *testing.T, content string, want []string, forbid []string) {
		t.Helper()
		last := -1
		for _, item := range want {
			idx := strings.Index(content, item)
			if idx == -1 {
				t.Fatalf("missing %q in:\n%s", item, content)
			}
			if idx <= last {
				t.Fatalf("order mismatch at %q in:\n%s", item, content)
			}
			last = idx
		}
		for _, item := range forbid {
			if strings.Contains(content, item) {
				t.Fatalf("unexpected %q in:\n%s", item, content)
			}
		}
	}

	t.Run("single volume", func(t *testing.T) {
		got, err := svc.ExportTextWithScope(meta, TextExportScope{Target: "chapters/v00001-第一卷-风起"})
		if err != nil {
			t.Fatal(err)
		}
		if got.ChapterCount != 3 {
			t.Fatalf("chapter count = %d, want 3", got.ChapterCount)
		}
		if len(got.ScopeTitles) != 1 || got.ScopeTitles[0] != "第一卷 风起" {
			t.Fatalf("scope titles = %v", got.ScopeTitles)
		}
		assertContainsInOrder(t, got.Content,
			[]string{"星河边境", "作者: Denova", "第一卷 风起", "第一章 开局", "第一卷第一章正文。", "第三章 追光", "第一卷第三章正文。", "第四章 破晓", "第一卷第四章正文。"},
			[]string{"第二章 空章", "第二卷 云涌", "第三卷 星海"},
		)
	})

	t.Run("intermediate group folder", func(t *testing.T) {
		got, err := svc.ExportTextWithScope(meta, TextExportScope{Target: "chapters/v00002-第二卷-云涌/g01-上篇-初入"})
		if err != nil {
			t.Fatal(err)
		}
		if got.ChapterCount != 2 {
			t.Fatalf("chapter count = %d, want 2", got.ChapterCount)
		}
		if len(got.ScopeTitles) != 1 || got.ScopeTitles[0] != "g01 上篇 初入" {
			t.Fatalf("scope titles = %v", got.ScopeTitles)
		}
		assertContainsInOrder(t, got.Content,
			[]string{"星河边境", "第二卷 云涌", "g01 上篇 初入", "第一章 远行", "上篇第一章正文。", "第二章 旧友", "上篇第二章正文。"},
			[]string{"下篇", "第三章 重逢", "第一卷 风起"},
		)
	})

	t.Run("chapter directory with child sections", func(t *testing.T) {
		got, err := svc.ExportTextWithScope(meta, TextExportScope{Target: "chapters/v00003-第三卷-星海/ch00001-第一章-启航"})
		if err != nil {
			t.Fatal(err)
		}
		if got.ChapterCount != 2 {
			t.Fatalf("chapter count = %d, want 2", got.ChapterCount)
		}
		assertContainsInOrder(t, got.Content,
			[]string{"星河边境", "第三卷 星海", "第一章 启航", "第一节 清晨", "第三卷第一节正文。", "第二节 夜色", "第三卷第二节正文。"},
			[]string{"第二章 跃迁", "点火"},
		)
	})

	t.Run("single section leaf", func(t *testing.T) {
		got, err := svc.ExportTextWithScope(meta, TextExportScope{Target: "chapters/v00003-第三卷-星海/ch00001-第一章-启航/s00002-第二节-夜色.md"})
		if err != nil {
			t.Fatal(err)
		}
		if got.ChapterCount != 1 {
			t.Fatalf("chapter count = %d, want 1", got.ChapterCount)
		}
		if len(got.ScopeTitles) != 1 || got.ScopeTitles[0] != "第二节 夜色" {
			t.Fatalf("scope titles = %v", got.ScopeTitles)
		}
		assertContainsInOrder(t, got.Content,
			[]string{"星河边境", "第三卷 星海", "第一章 启航", "第二节 夜色", "第三卷第二节正文。"},
			[]string{"第一节 清晨", "第三卷第一节正文。"},
		)
	})

	t.Run("single chapter leaf", func(t *testing.T) {
		got, err := svc.ExportTextWithScope(meta, TextExportScope{Target: "chapters/v00001-第一卷-风起/ch00003-第三章-追光.md"})
		if err != nil {
			t.Fatal(err)
		}
		if got.ChapterCount != 1 {
			t.Fatalf("chapter count = %d, want 1", got.ChapterCount)
		}
		assertContainsInOrder(t, got.Content,
			[]string{"星河边境", "第一卷 风起", "第三章 追光", "第一卷第三章正文。"},
			[]string{"第一章 开局", "第四章 破晓"},
		)
	})

	t.Run("chapter range inside volume including empty boundary", func(t *testing.T) {
		got, err := svc.ExportTextWithScope(meta, TextExportScope{
			From: "chapters/v00001-第一卷-风起/ch00002-第二章-空章.md",
			To:   "chapters/v00001-第一卷-风起/ch00004-第四章-破晓.md",
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.ChapterCount != 2 {
			t.Fatalf("chapter count = %d, want 2", got.ChapterCount)
		}
		if len(got.ScopeTitles) != 2 || got.ScopeTitles[0] != "第二章 空章" || got.ScopeTitles[1] != "第四章 破晓" {
			t.Fatalf("scope titles = %v", got.ScopeTitles)
		}
		assertContainsInOrder(t, got.Content,
			[]string{"第一卷 风起", "第三章 追光", "第一卷第三章正文。", "第四章 破晓", "第一卷第四章正文。"},
			[]string{"第一章 开局", "第二章 空章", "第二卷 云涌"},
		)
	})

	t.Run("cross-volume range", func(t *testing.T) {
		got, err := svc.ExportTextWithScope(meta, TextExportScope{
			From: "chapters/v00001-第一卷-风起/ch00004-第四章-破晓.md",
			To:   "chapters/v00002-第二卷-云涌/g01-上篇-初入/ch00001-第一章-远行.md",
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.ChapterCount != 2 {
			t.Fatalf("chapter count = %d, want 2", got.ChapterCount)
		}
		assertContainsInOrder(t, got.Content,
			[]string{"第一卷 风起", "第四章 破晓", "第二卷 云涌", "g01 上篇 初入", "第一章 远行"},
			[]string{"第三章 追光", "第二章 旧友"},
		)
	})

	t.Run("directory range in three-level structure", func(t *testing.T) {
		got, err := svc.ExportTextWithScope(meta, TextExportScope{
			From: "chapters/v00003-第三卷-星海/ch00001-第一章-启航",
			To:   "chapters/v00003-第三卷-星海/ch00002-第二章-跃迁",
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.ChapterCount != 3 {
			t.Fatalf("chapter count = %d, want 3", got.ChapterCount)
		}
		assertContainsInOrder(t, got.Content,
			[]string{"第三卷 星海", "第一章 启航", "第一节 清晨", "第二节 夜色", "第二章 跃迁", "第一节 点火"},
			[]string{"第二卷 云涌"},
		)
	})

	t.Run("single-node range collapses scope title", func(t *testing.T) {
		p := "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"
		got, err := svc.ExportTextWithScope(meta, TextExportScope{From: p, To: p})
		if err != nil {
			t.Fatal(err)
		}
		if got.ChapterCount != 1 || len(got.ScopeTitles) != 1 || got.ScopeTitles[0] != "第一章 开局" {
			t.Fatalf("unexpected export: count=%d titles=%v", got.ChapterCount, got.ScopeTitles)
		}
	})

	t.Run("chapters root target equals full book", func(t *testing.T) {
		scope := TextExportScope{Target: "chapters"}
		if scope.IsScoped() {
			t.Fatalf("expected chapters root not to report scoped")
		}
		full, err := svc.ExportText(meta)
		if err != nil {
			t.Fatal(err)
		}
		got, err := svc.ExportTextWithScope(meta, scope)
		if err != nil {
			t.Fatal(err)
		}
		if got.Content != full.Content || got.ChapterCount != full.ChapterCount || len(got.ScopeTitles) != 0 {
			t.Fatalf("root target differed from full export: count=%d/%d titles=%v", got.ChapterCount, full.ChapterCount, got.ScopeTitles)
		}
	})

	t.Run("validation and empty errors", func(t *testing.T) {
		cases := []struct {
			name  string
			scope TextExportScope
			want  error
		}{
			{
				name:  "target combined with from",
				scope: TextExportScope{Target: "chapters/v00001-第一卷-风起", From: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"},
				want:  ErrInvalidExportScope,
			},
			{
				name:  "missing range end",
				scope: TextExportScope{From: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"},
				want:  ErrInvalidExportScope,
			},
			{
				name:  "inverted range",
				scope: TextExportScope{From: "chapters/v00001-第一卷-风起/ch00004-第四章-破晓.md", To: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"},
				want:  ErrInvalidExportScope,
			},
			{
				name:  "ancestor to descendant range",
				scope: TextExportScope{From: "chapters/v00001-第一卷-风起", To: "chapters/v00001-第一卷-风起/ch00003-第三章-追光.md"},
				want:  ErrInvalidExportScope,
			},
			{
				name:  "descendant to ancestor range",
				scope: TextExportScope{From: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md", To: "chapters/v00001-第一卷-风起"},
				want:  ErrInvalidExportScope,
			},
			{
				name:  "range root rejected",
				scope: TextExportScope{From: "chapters", To: "chapters/v00001-第一卷-风起"},
				want:  ErrInvalidExportScope,
			},
			{
				name:  "outside chapters rejected",
				scope: TextExportScope{Target: "setting/outline.md"},
				want:  ErrInvalidExportScope,
			},
			{
				name:  "path traversal rejected",
				scope: TextExportScope{Target: "chapters/../setting/outline.md"},
				want:  ErrInvalidExportScope,
			},
			{
				name:  "hidden path rejected",
				scope: TextExportScope{Target: "chapters/.structure.json"},
				want:  ErrInvalidExportScope,
			},
			{
				name:  "missing target",
				scope: TextExportScope{Target: "chapters/v99999-不存在"},
				want:  ErrExportScopeNotFound,
			},
			{
				name:  "missing range end target",
				scope: TextExportScope{From: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md", To: "chapters/v99999-不存在.md"},
				want:  ErrExportScopeNotFound,
			},
			{
				name:  "empty volume",
				scope: TextExportScope{Target: "chapters/v00004-第四卷-空卷"},
				want:  ErrNoExportableChapters,
			},
			{
				name:  "heading only chapter",
				scope: TextExportScope{Target: "chapters/v00003-第三卷-星海/ch00003-第三章-仅标题.md"},
				want:  ErrNoExportableChapters,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := svc.ExportTextWithScope(meta, tc.scope)
				if !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}
			})
		}
	})
}
