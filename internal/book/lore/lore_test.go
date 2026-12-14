package lore

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func saveTestIndex(t *testing.T, store *Store, guide IndexGuide) {
	t.Helper()
	cur, err := store.IndexGuide()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateIndexGuide(IndexGuideUpdate{Guide: guide, BaseRevision: cur.Revision}); err != nil {
		t.Fatal(err)
	}
}

func TestLoreStoreCRUDConcurrencyCacheMigrationAndValidation(t *testing.T) {
	// 1. Concurrent creates serialize cleanly across Store instances.
	ws := t.TempDir()
	start := make(chan struct{})
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					errs <- fmt.Errorf("panic: %v", r)
				}
			}()
			<-start
			_, err := NewStore(ws).Create(ItemInput{ID: fmt.Sprintf("item-%02d", idx), Type: "world", Name: fmt.Sprintf("资料-%02d", idx), Content: "并发"})
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if items, err := NewStore(ws).ListAll(); err != nil || len(items) != 16 {
		t.Fatalf("concurrent creates: len=%d err=%v", len(items), err)
	}

	// 2. CRUD, name-based IDs, duplicate guards, reference-marker validation, stale revision, ApplyOperations, and legacy sidecar isolation.
	ws2 := t.TempDir()
	s := NewStore(ws2)
	if _, err := s.Create(ItemInput{Name: "✨---", Type: "character"}); err == nil {
		t.Fatal("accepted symbol-only name")
	}
	if _, err := s.Create(ItemInput{ID: "bad", Type: "character", Name: "[[沈凝]]"}); err == nil {
		t.Fatal("accepted reserved reference markers")
	}
	if _, err := s.ApplyOperations("batch", []Operation{{Op: "create", Item: ItemInput{Name: "沈[[凝", Type: "character"}}}); err == nil {
		t.Fatal("batch accepted reserved markers")
	}
	item, err := s.Create(ItemInput{Type: "character", Name: "林川", Importance: "major", Tags: []string{"主角", "主角"}, Content: "## 林川\n\n谨慎。"})
	if err != nil || item.ID != "林川" || len(item.Tags) != 1 || !strings.Contains(item.BriefDescription, "角色 林川。") {
		t.Fatalf("created item: %#v err=%v", item, err)
	}
	if _, err := s.Create(ItemInput{ID: item.ID, Type: "character", Name: "重复"}); err == nil || !strings.Contains(err.Error(), "资料 ID 已存在") {
		t.Fatalf("expected duplicate ID error: %v", err)
	}
	if _, err := s.Create(ItemInput{Type: "character", Name: "林川"}); err == nil || !strings.Contains(err.Error(), "资料名称已存在") {
		t.Fatalf("expected duplicate name error: %v", err)
	}
	// Legacy director sidecar must remain untouched on rename/delete.
	legacySidecar := filepath.Join(ws2, "interactive", "stories", "story", "director", "main", "lore-context.md")
	_ = os.MkdirAll(filepath.Dir(legacySidecar), 0o755)
	_ = os.WriteFile(legacySidecar, []byte("[[林川]]"), 0o644)

	updated, err := s.Update(item.ID, ItemInput{Type: "location", Name: "黄泉酒馆", Importance: "important", Content: "会回应火光。", BaseRevision: item.UpdatedAt})
	if err != nil || updated.ID != item.ID || updated.Name != "黄泉酒馆" {
		t.Fatalf("update: %#v err=%v", updated, err)
	}
	if raw, _ := os.ReadFile(legacySidecar); string(raw) != "[[林川]]" {
		t.Fatalf("legacy sidecar modified: %q", raw)
	}
	if _, err := s.Update(item.ID, ItemInput{Type: "location", Name: "黄泉酒馆", Content: "stale", BaseRevision: item.UpdatedAt}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("expected revision conflict: %v", err)
	}
	res, err := s.ApplyOperations("batch", []Operation{
		{Op: "update", ID: item.ID, Item: ItemInput{Content: "新设定", Tags: []string{"据点"}}},
		{Op: "create", Item: ItemInput{Type: "character", Name: "林川", Importance: "major", Content: "重生"}},
	})
	if err != nil || len(res.Updated) != 1 || len(res.Created) != 1 || res.Created[0].ID != "林川-2" {
		t.Fatalf("apply ops: %#v err=%v", res, err)
	}
	if _, err := s.ApplyOperations("dup", []Operation{{Op: "create", Item: ItemInput{Type: "character", Name: "林川"}}}); err == nil {
		t.Fatal("batch allowed duplicate name")
	}
	// Cache isolation & same-mtime external edit invalidation.
	read, _ := s.Get(item.ID)
	read.Tags[0] = "mutated"
	if again, _ := NewStore(ws2).Get(item.ID); again.Tags[0] == "mutated" {
		t.Fatal("cached slice escaped")
	}
	p := ItemsPath(ws2)
	before, _ := os.Stat(p)
	raw, _ := os.ReadFile(p)
	_ = os.WriteFile(p, bytes.ReplaceAll(raw, []byte("新设定"), []byte("改设定")), 0o600)
	_ = os.Chtimes(p, before.ModTime(), before.ModTime())
	if again, _ := NewStore(ws2).Get(item.ID); again.Content != "改设定" {
		t.Fatalf("stale cache after equal-length edit: %q", again.Content)
	}
	if err := s.Delete(item.ID); err != nil {
		t.Fatal(err)
	}

	// 3. Unique ID generation.
	if got, err := NewItemID([]Item{{ID: "world-1"}, {ID: "world-1-2"}}, "world-1"); err != nil || got != "world-1-3" {
		t.Fatalf("NewItemID suffix = %q err=%v", got, err)
	}
	if got, err := NewItemID([]Item{{ID: "huang_quan"}}, "Huang Quan"); err != nil || got != "huang_quan-2" {
		t.Fatalf("NewItemID collision = %q err=%v", got, err)
	}

	// 4. Legacy v1 defaults, .nova migration, and invalid external edit rejection.
	ws3 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws3, ".denova", "lore"), 0o755)
	_ = os.WriteFile(filepath.Join(ws3, ".denova", "lore", "items.json"), []byte(`{"version":1,"items":[]}`), 0o644)
	_ = os.MkdirAll(filepath.Join(ws3, ".nova", "lore"), 0o755)
	_ = os.WriteFile(filepath.Join(ws3, ".nova", "lore", "items.json"), []byte(`{"version":1,"items":[{"id":"hero","type":"character","name":"林川","importance":"major","content":"旧"},{"id":"base","type":"location","name":"酒馆","importance":"important","content":"据"}]}`), 0o644)
	s3 := NewStore(ws3)
	items3, err := s3.List()
	if err != nil || len(items3) != 2 {
		t.Fatalf("legacy load: %#v err=%v", items3, err)
	}
	byID := map[string]Item{items3[0].ID: items3[0], items3[1].ID: items3[1]}
	if byID["hero"].LoadMode != LoadModeResident || byID["base"].LoadMode != LoadModeAuto || !byID["hero"].Enabled {
		t.Fatalf("legacy defaults: %#v", byID)
	}
	_, _ = s3.Create(ItemInput{ID: "new", Type: "world", Name: "新", Content: "x"})
	if canonical, _ := os.ReadFile(ItemsPath(ws3)); !strings.Contains(string(canonical), `"id": "hero"`) {
		t.Fatal("failed to migrate legacy lore into canonical file")
	}

	ws4 := t.TempDir()
	invalid := []byte(`{"version":2,"items":[{"id":"hero","name":"A"},{"id":"hero","name":"B"}]}`)
	_ = os.MkdirAll(filepath.Dir(ItemsPath(ws4)), 0o755)
	_ = os.WriteFile(ItemsPath(ws4), invalid, 0o644)
	if _, err := NewStore(ws4).ListAll(); err == nil || !strings.Contains(err.Error(), "duplicate Lore id") {
		t.Fatalf("expected duplicate id error: %v", err)
	}
	if after, _ := os.ReadFile(ItemsPath(ws4)); !bytes.Equal(after, invalid) {
		t.Fatal("invalid file was overwritten")
	}
}

func TestLoreCategoriesMigrationAndMutation(t *testing.T) {
	// Released v2 migration with backup.
	s := NewStore(t.TempDir())
	legacy := []byte(`{"version":2,"items":[{"id":"hero","type":"character","name":"Hero","content":"Id","tags":["主角"]},{"id":"guild","type":"faction","name":"Guild","content":"Org"},{"id":"rule","type":"rule","name":"Rule","content":"Canon"},{"id":"tpl","type":"other","name":"Tpl","content":"Keep","tags":["模板"],"enabled":false}]}`)
	_ = os.MkdirAll(filepath.Dir(s.itemsPath()), 0o700)
	_ = os.WriteFile(s.itemsPath(), legacy, 0o600)
	for range 2 {
		if err := s.Ensure(); err != nil {
			t.Fatal(err)
		}
	}
	col, err := s.loadOrCreate()
	if err != nil || !reflect.DeepEqual(col.Categories, DefaultCategories()) {
		t.Fatalf("migrated categories: %+v err=%v", col.Categories, err)
	}
	for i, want := range []string{"character", "faction", "world", "world"} {
		if col.Items[i].Type != want {
			t.Fatalf("item %d type=%s want %s", i, col.Items[i].Type, want)
		}
	}
	if col.Items[3].Enabled || col.Items[3].Content != "Keep" {
		t.Fatal("migration modified user content")
	}
	backups, _ := filepath.Glob(filepath.Join(s.workspace, "setting/lore/backups/categories-migration-*.json"))
	if len(backups) != 1 {
		t.Fatalf("backups=%v", backups)
	}

	// Custom category create/rename/move/delete & default category removal.
	s2 := NewStore(t.TempDir())
	cats, err := s2.MutateCategory(CategoryMutation{Op: "create", Name: "Abilities"})
	if err != nil {
		t.Fatal(err)
	}
	cid := cats[len(cats)-1].ID
	it, _ := s2.Create(ItemInput{ID: "skill", Type: cid, Name: "Flight", Content: "Stable", Tags: []string{"air"}, LoadMode: LoadModeManual})
	rev, _ := s2.AllRevision()
	_, _ = s2.MutateCategory(CategoryMutation{Op: "rename", ID: cid, Name: "Techniques"})
	if _, err := s2.ApplyTypeChanges(rev, []TypeChange{{ID: it.ID, Type: "world"}}); err != ErrRevisionConflict {
		t.Fatalf("expected revision conflict: %v", err)
	}
	if moved, err := s2.MutateCategory(CategoryMutation{Op: "move", ID: cid, Index: 1}); err != nil || moved[1].ID != cid {
		t.Fatalf("move: %+v err=%v", moved, err)
	}
	if _, err := s2.MutateCategory(CategoryMutation{Op: "delete", ID: "character", DestinationID: "world"}); err == nil {
		t.Fatal("deleted functional character category")
	}
	if _, err := s2.MutateCategory(CategoryMutation{Op: "delete", ID: cid, DestinationID: "world"}); err != nil {
		t.Fatal(err)
	}
	if saved, _ := NewStore(s2.workspace).ReadAny(it.ID); saved.Type != "world" || saved.Content != "Stable" {
		t.Fatalf("reassigned item: %+v", saved)
	}
	_, _ = s2.MutateCategory(CategoryMutation{Op: "delete", ID: "world", DestinationID: "item"})
	created, err := s2.Create(ItemInput{Name: "Fact", Content: "Body"})
	if err != nil || created.Type != "location" {
		t.Fatalf("fallback default category: %+v err=%v", created, err)
	}
	if _, err := s2.MutateCategory(CategoryMutation{Op: "create", Name: "角色"}); err == nil {
		t.Fatal("accepted duplicate localized name")
	}
}

func TestLoreContextSearchPaginationRosterAndIndexGuide(t *testing.T) {
	// 1. Disabled exclusion, resident sort & quiet hot path, Search, CompactIndex (any/all/fuzzy/pagination/budget/no-match), NameRoster.
	s := NewStore(t.TempDir())
	disabled := false
	for _, in := range []ItemInput{
		{ID: "z-res", Type: "world", Name: "常驻Z", Importance: "major", LoadMode: LoadModeResident, Content: "Z正文"},
		{ID: "a-res", Type: "location", Name: "常驻A", Importance: "major", LoadMode: LoadModeResident, Content: strings.Repeat("A正文", 2000)},
		{ID: "archive", Type: "location", Name: "旧档案室", Importance: "important", LoadMode: LoadModeAuto, Keywords: []string{"档案柜"}, BriefDescription: "旧档案室简介", Content: "暗门后藏着完整原文线索。"},
		{ID: "exact", Type: "location", Name: "旧档案时", Importance: "minor", LoadMode: LoadModeAuto, BriefDescription: "精确", Content: "正文"},
		{ID: "hidden", Enabled: &disabled, Type: "world", Name: "禁用规则", LoadMode: LoadModeAuto, Content: "禁用正文"},
	} {
		if _, err := s.Create(in); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prevLog) })
	res1, err := s.ResidentContextMarkdown()
	res2, _ := s.ResidentContextMarkdown()
	if err != nil || res1 != res2 || strings.Index(res1, "A正文") > strings.Index(res1, "Z正文") || strings.Contains(res1, "旧档案室") || strings.Contains(logs.String(), "[lore-context]") {
		t.Fatalf("resident context issue: logs=%q", logs.String())
	}
	if _, err := s.Read("hidden"); err == nil {
		t.Fatal("disabled item readable")
	}
	if _, err := s.Read("missing"); err == nil || !strings.Contains(err.Error(), "资料不存在") {
		t.Fatalf("missing read error: %v", err)
	}
	if hits, _ := s.Search("档案柜", "", 8); len(hits) != 1 || hits[0].ID != "archive" {
		t.Fatalf("search: %#v", hits)
	}
	if hits, _ := s.Search("禁用", "", 8); len(hits) != 0 {
		t.Fatalf("disabled searchable: %#v", hits)
	}
	allIdx, _ := s.SearchIndexMarkdown(IndexOptions{Keywords: []string{"档案柜", "完整原文"}, Match: IndexMatchAll})
	if !strings.Contains(allIdx, "id: archive") || !strings.Contains(allIdx, "match_sources: keywords, content") || strings.Contains(allIdx, "暗门后藏着") {
		t.Fatalf("all-match index:\n%s", allIdx)
	}
	fuzzyIdx, _ := s.SearchIndexMarkdown(IndexOptions{Keywords: []string{"旧档案时"}})
	if strings.Index(fuzzyIdx, "id: exact") > strings.Index(fuzzyIdx, "id: archive") || !strings.Contains(fuzzyIdx, "fuzzy name") {
		t.Fatalf("fuzzy ranking:\n%s", fuzzyIdx)
	}
	noMatch, _ := s.SearchIndexMarkdown(IndexOptions{Keywords: []string{"不存在的资料"}})
	if !strings.Contains(noMatch, "No match does not mean the library is empty") {
		t.Fatalf("no-match:\n%s", noMatch)
	}
	roster, _ := s.NameRosterMarkdown(1024, true)
	if !strings.Contains(roster, "旧档案室") || strings.Contains(roster, "常驻Z") || strings.Contains(roster, "旧档案室简介") {
		t.Fatalf("roster:\n%s", roster)
	}
	bounded, _ := s.NameRosterMarkdown(128, false)
	if len([]byte(bounded)) > 128 || !strings.Contains(bounded, "omitted:") {
		t.Fatalf("bounded roster:\n%s", bounded)
	}

	// Pagination & budget fallback.
	sp := NewStore(t.TempDir())
	longBrief := strings.Repeat("很长简介", 90)
	for i := range 12 {
		_, _ = sp.Create(ItemInput{ID: fmt.Sprintf("item_%02d", i), Type: "world", Name: fmt.Sprintf("资料%02d", i), LoadMode: LoadModeAuto, BriefDescription: longBrief, Content: "正文"})
	}
	p1, _ := sp.SearchIndexMarkdown(IndexOptions{Paginate: true})
	p2, _ := sp.SearchIndexMarkdown(IndexOptions{Paginate: true, Offset: 10, Limit: 2})
	if strings.Count(p1, "- id:") != IndexDefaultLimit || strings.Count(p2, "- id:") != 2 {
		t.Fatalf("pagination mismatch: p1=%d p2=%d", strings.Count(p1, "- id:"), strings.Count(p2, "- id:"))
	}
	budgeted, _ := sp.SearchIndexMarkdown(IndexOptions{MaxBytes: 1000})
	if len([]byte(budgeted)) > 1000 || !strings.Contains(budgeted, "showing IDs and names only") || strings.Contains(budgeted, "brief:") {
		t.Fatalf("budget fallback:\n%s", budgeted)
	}

	// 2. IndexGuide authored groups, cache stability, automatic precedence, rename, conflict, removal backup, and overflow.
	sg := NewStore(t.TempDir())
	guide := IndexGuide{
		IntroMarkdown:    "Explore first.",
		AutomaticDetails: map[string]string{"auto:character": IndexDetailBrief},
		Groups: []IndexGroup{
			{ID: "rules", Name: "World rules", Purpose: "Constraints", BodyMarkdown: "GUIDE", DefaultDetail: IndexDetailBrief},
			{ID: "cast", Name: "Cast", DefaultDetail: IndexDetailName},
			{ID: "full", Name: "Full", DefaultDetail: IndexDetailFull},
		},
	}
	saveTestIndex(t, sg, guide)
	cast, _ := sg.Create(ItemInput{Name: "Resident override", LoadMode: LoadModeResident, Content: "RES_BODY", IndexMemberships: []IndexMembership{{"cast", IndexDetailInherit}}})
	_, _ = sg.Create(ItemInput{Name: "Shared", LoadMode: LoadModeAuto, BriefDescription: "S_BRIEF", Content: "SHARED_BODY", IndexMemberships: []IndexMembership{{"rules", IndexDetailInherit}, {"full", IndexDetailInherit}}})
	_, _ = sg.Create(ItemInput{Name: "Captain", Type: "character", LoadMode: LoadModeAuto, BriefDescription: "CAP_BRIEF", Content: "CAP_BODY"})

	md1, err := sg.ProgressiveContextMarkdown()
	if err != nil || !strings.Contains(md1, "Explore first.") || !strings.Contains(md1, "CAP_BRIEF") || strings.Count(md1, "SHARED_BODY") != 1 || strings.Contains(md1, "RES_BODY") || strings.Contains(md1, cast.ID) {
		t.Fatalf("progressive guide:\n%s\nerr=%v", md1, err)
	}
	stale, _ := sg.IndexGuide()
	_, _ = sg.ApplyOperations("upd", []Operation{{Op: "update", ID: cast.ID, Item: ItemInput{Content: "NEW_BODY"}}})
	if md2, _ := sg.ProgressiveContextMarkdown(); md2 != md1 {
		t.Fatal("unloaded body update rotated index prefix")
	}
	if _, err := sg.UpdateIndexGuide(IndexGuideUpdate{Guide: guide, BaseRevision: stale.Revision}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("expected index conflict: %v", err)
	}
	if page, err := sg.Query(QueryOptions{IndexOptions: IndexOptions{GroupNames: []string{"Cast"}}}); err != nil || len(page.Items) != 1 || page.Items[0].Content != "NEW_BODY" {
		t.Fatalf("group query: %#v err=%v", page, err)
	}
	if _, err := sg.Query(QueryOptions{IndexOptions: IndexOptions{GroupNames: []string{"Unknown"}}}); err == nil {
		t.Fatal("unknown group succeeded")
	}
	saveTestIndex(t, sg, IndexGuide{})
	if backups, _ := filepath.Glob(filepath.Join(sg.workspace, "setting/lore/backups/categories-index-removal-*.json")); len(backups) != 1 {
		t.Fatalf("index removal backup missing: %v", backups)
	}
	// Overflow fails explicitly without losing stored content.
	so := NewStore(t.TempDir())
	og := IndexGuide{Groups: []IndexGroup{{ID: "big", Name: "Big", DefaultDetail: IndexDetailFull}}}
	saveTestIndex(t, so, og)
	big, _ := so.Create(ItemInput{Name: "Big", Content: strings.Repeat("x", IndexContextMaxBytes), IndexMemberships: []IndexMembership{{"big", IndexDetailInherit}}})
	if _, err := so.ProgressiveContextMarkdown(); err == nil {
		t.Fatal("overflow succeeded")
	}
	if prev, err := so.PreviewIndexGuide(og); err != nil || !prev.OverBudget || prev.Markdown != "" {
		t.Fatalf("overflow preview: %#v err=%v", prev, err)
	}
	if stored, _ := so.Get(big.ID); stored.Content != big.Content {
		t.Fatal("overflow damaged stored content")
	}
}
