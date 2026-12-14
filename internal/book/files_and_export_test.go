package book

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFilesTreeSafePathAndReplacer(t *testing.T) {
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
	rev, _ := svc.FileRevision("chapters/final.md")
	_ = svc.WriteFile("chapters/final.md", "agent")
	if _, err := svc.WriteFileIfRevision("chapters/final.md", "stale", rev); !errors.Is(err, ErrFileRevisionConflict) {
		t.Fatalf("expected revision conflict: %v", err)
	}
	_ = svc.Create("chapters/vol/a.md", "file", "a")
	if err := svc.Delete("chapters/vol"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete("chapters/ch01-new.md"); err != nil {
		t.Fatal(err)
	}

	// File tree: hides dotfiles, sorts dirs before files, and sorts Chinese chapter/volume ordinals.
	wsT := t.TempDir()
	_ = os.MkdirAll(filepath.Join(wsT, ".nova"), 0o755)
	_ = os.MkdirAll(filepath.Join(wsT, "z_dir"), 0o755)
	_ = os.MkdirAll(filepath.Join(wsT, "a_dir"), 0o755)
	_ = os.WriteFile(filepath.Join(wsT, "b.md"), []byte("b"), 0o644)
	_ = os.WriteFile(filepath.Join(wsT, "a.md"), []byte("a"), 0o644)
	tree, _ := BuildFileTree(wsT)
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
	ordTree, _ := BuildFileTree(wsOrd)
	var names []string
	for _, c := range ordTree[0].Children {
		names = append(names, c.Name)
	}
	if !reflect.DeepEqual(names, []string{"第一卷-开局", "第十卷-交锋", "第十一卷-潮声", "序章.md", "第一章-开局.md", "第十章-交锋.md", "第十一章-潮声.md", "第一百一十一章-归途.md"}) {
		t.Fatalf("chinese ordinal sort=%v", names)
	}

	// Replacer: literal, CJK, regex captures, template edges, case-sensitivity, validation, candidate filtering.
	for _, tc := range []struct {
		pat, rep, in, want string
		regex              bool
		count              int
	}{
		{"hello", "hi", "Hello HELLO hello world", "hi hi hi world", false, 3},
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
			t.Fatalf("empty-matching regex %q: %v", pat, err)
		}
	}
	wsR := t.TempDir()
	stateRoot := filepath.Join(wsR, "stores", "p1")
	_ = os.MkdirAll(stateRoot, 0o755)
	_ = os.WriteFile(filepath.Join(stateRoot, "s.json"), []byte("x"), 0o644)
	_ = NewService(wsR).Create("chapters/ch01.md", "file", "a")
	_ = NewService(wsR).Create("cover.png", "file", "bin")
	if cands, err := ListReplaceCandidateFiles(wsR, stateRoot); err != nil || !reflect.DeepEqual(cands, []string{"chapters/ch01.md"}) {
		t.Fatalf("candidates=%v err=%v", cands, err)
	}
}

func TestExportTextAndScopes(t *testing.T) {
	// Empty book fails with ErrNoExportableChapters.
	empty := t.TempDir()
	_ = os.MkdirAll(filepath.Join(empty, "chapters"), 0o755)
	_ = os.WriteFile(filepath.Join(empty, "chapters", "ch00001-空.md"), nil, 0o644)
	if _, err := NewService(empty).ExportText(BookMeta{Title: "空"}); !errors.Is(err, ErrNoExportableChapters) {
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
		"setting/outline.md":                                     "# 大纲\n\n不导出",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	_ = os.MkdirAll(filepath.Join(root, "chapters", "v00004-第四卷-空卷"), 0o755)
	svc, meta := NewService(root), BookMeta{Title: "星河边境", Author: "Denova"}

	full, err := svc.ExportText(meta)
	if err != nil || full.ChapterCount != 7 || strings.Contains(full.Content, "# 第一章 开局") || strings.Contains(full.Content, "第二章 空章") {
		t.Fatalf("full export: count=%d err=%v", full.ChapterCount, err)
	}
	if rootRes, err := svc.ExportTextWithScope(meta, TextExportScope{Target: "chapters"}); err != nil || rootRes.Content != full.Content {
		t.Fatalf("root scope differed: err=%v", err)
	}
	for _, tc := range []struct {
		scope  TextExportScope
		count  int
		want   []string
		forbid []string
	}{
		{TextExportScope{Target: "chapters/v00001-第一卷-风起"}, 3, []string{"第一卷 风起", "正文1。", "正文3。", "正文4。"}, []string{"第二章 空章", "第二卷 云涌"}},
		{TextExportScope{Target: "chapters/v00002-第二卷-云涌/g01-上篇-初入"}, 1, []string{"第二卷 云涌", "上篇1。"}, []string{"下篇3。"}},
		{TextExportScope{Target: "chapters/v00003-第三卷-星海/ch00001-第一章-启航/s00002-第二节-夜色.md"}, 1, []string{"第三卷 星海", "星海2。"}, []string{"星海1。"}},
		{TextExportScope{From: "chapters/v00001-第一卷-风起/ch00002-第二章-空章.md", To: "chapters/v00002-第二卷-云涌/g01-上篇-初入/ch00001-第一章-远行.md"}, 3, []string{"正文3。", "正文4。", "上篇1。"}, []string{"正文1。", "下篇3。"}},
		{TextExportScope{From: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md", To: "chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"}, 1, []string{"正文1。"}, []string{"正文3。"}},
	} {
		got, err := svc.ExportTextWithScope(meta, tc.scope)
		if err != nil || got.ChapterCount != tc.count {
			t.Fatalf("scope %+v: count=%d err=%v", tc.scope, got.ChapterCount, err)
		}
		last := -1
		for _, w := range tc.want {
			idx := strings.Index(got.Content, w)
			if idx <= last {
				t.Fatalf("scope %+v missing/out-of-order %q", tc.scope, w)
			}
			last = idx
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
		if _, err := svc.ExportTextWithScope(meta, tc.scope); !errors.Is(err, tc.want) {
			t.Fatalf("scope %+v err=%v want %v", tc.scope, err, tc.want)
		}
	}
}
