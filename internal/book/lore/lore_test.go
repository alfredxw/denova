package lore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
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

func materialImage(t *testing.T, format string) []byte {
	t.Helper()
	var buf bytes.Buffer
	pic := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	var err error
	switch format {
	case "png":
		err = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	case "jpeg":
		err = jpeg.Encode(&buf, pic, nil)
	case "gif":
		p2 := image.NewPaletted(pic.Rect, pic.Palette)
		p2.SetColorIndex(0, 0, 1)
		err = gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{pic, p2}, Delay: []int{10, 10}})
	case "webp":
		var raw []byte
		raw, err = base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA=")
		buf.Write(raw)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func materialWAV() []byte {
	d := make([]byte, 60)
	copy(d, "RIFF")
	binary.LittleEndian.PutUint32(d[4:], 52)
	copy(d[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(d[16:], 16)
	binary.LittleEndian.PutUint16(d[20:], 1)
	binary.LittleEndian.PutUint16(d[22:], 1)
	binary.LittleEndian.PutUint32(d[24:], 8000)
	binary.LittleEndian.PutUint32(d[28:], 16000)
	binary.LittleEndian.PutUint16(d[32:], 2)
	binary.LittleEndian.PutUint16(d[34:], 16)
	copy(d[36:], "data")
	binary.LittleEndian.PutUint32(d[40:], 16)
	return d
}

func TestLoreStoreCRUDConcurrencyCacheMigrationAndValidation(t *testing.T) {
	ws := t.TempDir()
	start, errs := make(chan struct{}), make(chan error, 16)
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

	ws2 := t.TempDir()
	s := NewStore(ws2)
	for _, bad := range []ItemInput{{Name: "✨---", Type: "character"}, {ID: "bad", Type: "character", Name: "[[沈凝]]"}} {
		if _, err := s.Create(bad); err == nil {
			t.Fatalf("accepted invalid input: %+v", bad)
		}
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
	if got, err := NewItemID([]Item{{ID: "world-1"}, {ID: "world-1-2"}}, "world-1"); err != nil || got != "world-1-3" {
		t.Fatalf("NewItemID suffix = %q err=%v", got, err)
	}
	if got, err := NewItemID([]Item{{ID: "huang_quan"}}, "Huang Quan"); err != nil || got != "huang_quan-2" {
		t.Fatalf("NewItemID collision = %q err=%v", got, err)
	}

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
	if backups, _ := filepath.Glob(filepath.Join(s.workspace, "setting/lore/backups/categories-migration-*.json")); len(backups) != 1 {
		t.Fatalf("backups=%v", backups)
	}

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
	if created, err := s2.Create(ItemInput{Name: "Fact", Content: "Body"}); err != nil || created.Type != "location" {
		t.Fatalf("fallback default category: %+v err=%v", created, err)
	}
	if _, err := s2.MutateCategory(CategoryMutation{Op: "create", Name: "角色"}); err == nil {
		t.Fatal("accepted duplicate localized name")
	}
}

func TestLoreQueryCatalogAndIndexGuide(t *testing.T) {
	s := NewStore(t.TempDir())
	disabled := false
	for _, in := range []ItemInput{
		{ID: "z-res", Type: "world", Name: "常驻Z", Importance: "major", LoadMode: LoadModeResident, Content: "Z正文"},
		{ID: "archive", Type: "location", Name: "旧档案室", Importance: "important", LoadMode: LoadModeAuto, Keywords: []string{"档案柜"}, BriefDescription: "旧档案室简介", Content: "暗门后藏着完整原文线索。"},
		{ID: "exact", Type: "location", Name: "旧档案时", Importance: "minor", LoadMode: LoadModeAuto, BriefDescription: "精确", Content: "正文"},
		{ID: "hidden", Enabled: &disabled, Type: "world", Name: "禁用规则", LoadMode: LoadModeAuto, Content: "禁用正文"},
	} {
		if _, err := s.Create(in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Read("hidden"); err == nil {
		t.Fatal("disabled item readable")
	}
	if _, err := s.Read("missing"); err == nil || !strings.Contains(err.Error(), "资料不存在") {
		t.Fatalf("missing read error: %v", err)
	}
	if res, err := s.Query(QueryOptions{IndexOptions: IndexOptions{Keywords: []string{"档案柜", "完整原文"}, Match: IndexMatchAll}}); err != nil || len(res.Items) != 1 || res.Items[0].ID != "archive" {
		t.Fatalf("all-match query: %+v err=%v", res, err)
	}
	if res, err := s.Query(QueryOptions{IndexOptions: IndexOptions{Keywords: []string{"旧档案时"}}}); err != nil || len(res.Items) != 2 || res.Items[0].ID != "exact" || res.Items[1].ID != "archive" {
		t.Fatalf("fuzzy ranking: %+v err=%v", res, err)
	}
	if catalog, _ := s.NameCatalogMarkdown(NameCatalogOptions{MaxBytes: 1024, ExcludeResident: true, OmitWhenEmpty: true}); !strings.Contains(catalog, "旧档案室") || strings.Contains(catalog, "常驻Z") || strings.Contains(catalog, "旧档案室简介") {
		t.Fatalf("catalog:\n%s", catalog)
	}
	if bounded, _ := s.NameCatalogMarkdown(NameCatalogOptions{MaxBytes: 128}); len(bounded) > 128 || !strings.Contains(bounded, "omitted:") {
		t.Fatalf("bounded catalog:\n%s", bounded)
	}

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

func TestMaterialsLifecycleSharingUploadsAndRemote(t *testing.T) {
	ctx := context.Background()
	s := NewStore(t.TempDir())
	item, _ := s.Create(ItemInput{ID: "hero", Name: "Hero", Type: "character", Image: &Image{ImagePath: "assets/lore/images/hero/old.png", MIMEType: "image/png"}})
	before, _ := os.ReadFile(s.itemsPath())
	got, err := s.ReadAny(item.ID)
	if err != nil || got.Materials != nil || len(got.ResolvedMaterials) != 1 || got.Image == nil {
		t.Fatalf("legacy read: %+v err=%v", got, err)
	}
	if after, _ := os.ReadFile(s.itemsPath()); !bytes.Equal(before, after) {
		t.Fatal("read mutated disk")
	}
	if got, _ = s.MutateMaterial(item.ID, MaterialMutation{Op: "remove", AssetID: got.ResolvedMaterials[0].ID}); got.Image != nil || len(got.ResolvedMaterials) != 0 {
		t.Fatalf("remove legacy: %+v", got)
	}

	s2 := NewStore(t.TempDir())
	a, _ := s2.Create(ItemInput{ID: "a", Name: "A", Content: "Keep"})
	_, _ = s2.Create(ItemInput{ID: "b", Name: "B"})
	for _, fmtName := range []string{"png", "jpeg", "webp", "gif"} {
		data := materialImage(t, fmtName)
		up, err := s2.UploadMaterial(t.Context(), "a", "../ref.jpg", data)
		if err != nil {
			t.Fatal(err)
		}
		mat := up.ResolvedMaterials[len(up.ResolvedMaterials)-1]
		if mat.MIMEType != "image/"+fmtName || filepath.Ext(mat.Path) != "."+fmtName || mat.OriginalName != "ref.jpg" || up.Image != nil {
			t.Fatalf("upload(%s): %+v", fmtName, mat)
		}
		if disk, _ := os.ReadFile(filepath.Join(s2.workspace, filepath.FromSlash(mat.Path))); !bytes.Equal(disk, data) {
			t.Fatalf("stored bytes mismatch for %s", fmtName)
		}
	}
	upWav, err := s2.UploadMaterial(t.Context(), "a", "sound.wav", materialWAV())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.MutateMaterial("a", MaterialMutation{Op: "cover", AssetID: upWav.ResolvedMaterials[len(upWav.ResolvedMaterials)-1].ID}); err == nil {
		t.Fatal("audio accepted as cover")
	}
	firstID, secondID := upWav.ResolvedMaterials[0].ID, upWav.ResolvedMaterials[1].ID
	a, _ = s2.MutateMaterial("a", MaterialMutation{Op: "cover_if_missing", AssetID: firstID})
	a, _ = s2.MutateMaterial("a", MaterialMutation{Op: "cover_if_missing", AssetID: secondID})
	if a.Image == nil || a.Materials.CoverAssetID != firstID {
		t.Fatalf("cover_if_missing replaced existing: %+v", a)
	}
	_, _ = s2.MutateMaterial("b", MaterialMutation{Op: "link", AssetID: firstID, Description: "BG"})
	if a, _ = s2.Update("a", ItemInput{Name: "A2", Content: "Keep2", Image: &Image{ImagePath: "stale.png"}}); a.Materials.CoverAssetID != firstID {
		t.Fatalf("text update altered cover: %+v", a)
	}
	_, _ = s2.MutateMaterial("a", MaterialMutation{Op: "remove", AssetID: firstID})
	if bNow, _ := s2.ReadAny("b"); bNow.ResolvedMaterials[0].Description != "BG" {
		t.Fatalf("shared link damaged: %+v", bNow)
	}
	for _, bad := range [][]byte{[]byte("invalid"), materialWAV()[:45]} {
		if _, err := s2.UploadMaterial(ctx, "a", "bad.png", bad); !errors.Is(err, ErrMaterialInvalid) {
			t.Fatalf("invalid accepted: %v", err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s2.UploadMaterial(canceled, "a", "c.png", materialImage(t, "png")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled upload: %v", err)
	}
	for _, badMat := range []string{`null`, `{}`, `{"entries":[{"asset_id":"missing"}]}`, `{"entries":[],"cover_asset_id":"missing"}`} {
		if _, err := DecodeCollection([]byte(`{"version":2,"items":[{"id":"h","name":"H","image":{"image_path":"o.png"},"materials":` + badMat + `}]}`)); err == nil {
			t.Fatalf("invalid materials accepted: %s", badMat)
		}
	}

	s3 := NewStore(t.TempDir())
	_, _ = s3.Create(ItemInput{ID: "a", Name: "a", Content: "Keep"})
	_, _ = s3.Create(ItemInput{ID: "b", Name: "b"})
	a, err = s3.RemoteMaterial(ctx, "a", MaterialMutation{Op: "remote", URL: "https://images.example.com/portrait?sig=1", Name: "Portrait"})
	if err != nil {
		t.Fatal(err)
	}
	asset := a.ResolvedMaterials[0]
	_, _ = s3.MutateMaterial("a", MaterialMutation{Op: "cover", AssetID: asset.ID})
	b, _ := s3.MutateMaterial("b", MaterialMutation{Op: "link", AssetID: asset.ID, Name: "Cameo"})
	raw, _ := os.ReadFile(s3.itemsPath())
	if paths, err := MaterialFilePaths(raw); err != nil || len(paths) != 0 {
		t.Fatalf("remote became file dep: %v %v", paths, err)
	}
	a, err = s3.RemoteMaterial(ctx, "a", MaterialMutation{Op: "remote", AssetID: asset.ID, URL: "https://images.example.com/new.png"})
	if err != nil || a.Image.ImageURL != "https://images.example.com/new.png" {
		t.Fatalf("url replace: %+v err=%v", a, err)
	}
	if bNow, _ := s3.ReadAny("b"); !reflect.DeepEqual(b, bNow) {
		t.Fatal("shared item changed")
	}
	newID := a.ResolvedMaterials[0].ID
	if a, err = s3.SaveMaterial(ctx, "a", MaterialFile{Filename: "p.png", Data: materialImage(t, "png"), Source: asset.Source, ReplaceAssetID: newID}); err != nil || a.Materials.CoverAssetID != a.ResolvedMaterials[0].ID || a.ResolvedMaterials[0].Path == "" {
		t.Fatalf("localize: %+v err=%v", a, err)
	}
	if _, err := s3.SaveMaterial(ctx, "a", MaterialFile{Filename: "late.png", Data: materialImage(t, "png"), Source: asset.Source, ReplaceAssetID: newID}); err == nil {
		t.Fatal("stale replacement succeeded")
	}

	pngData := materialImage(t, "png")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/webp":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(materialImage(t, "webp"))
		case "/image":
			_, _ = w.Write(pngData)
		case "/large":
			w.Header().Set("Content-Length", "67108865")
		case "/audio":
			_, _ = w.Write(materialWAV())
		default:
			_, _ = w.Write([]byte("<html>no</html>"))
		}
	}))
	defer srv.Close()
	if got, err := downloadMaterial(ctx, srv.Client(), srv.URL+"/webp"); err != nil || !bytes.Equal(got, materialImage(t, "webp")) {
		t.Fatalf("webp download: %v", err)
	}
	for _, tc := range []struct {
		p    string
		want error
	}{{"/image", nil}, {"/large", ErrMaterialTooLarge}, {"/audio", ErrMaterialRemoteImage}, {"/page", ErrMaterialRemoteImage}} {
		if _, err := downloadMaterial(ctx, srv.Client(), srv.URL+tc.p); !errors.Is(err, tc.want) {
			t.Fatalf("%s: got %v want %v", tc.p, err, tc.want)
		}
	}
	if _, err := downloadMaterial(ctx, materialHTTPClient(), srv.URL+"/image"); !errors.Is(err, ErrMaterialDownload) {
		t.Fatalf("allowed private destination: %v", err)
	}
	for _, badURL := range []string{"http://example.com/a.png", "https://u:p@example.com/a.png", "file:///a.png", "javascript:alert(1)"} {
		if _, err := parseMaterialURL(badURL); !errors.Is(err, ErrMaterialURL) {
			t.Fatalf("accepted %q", badURL)
		}
	}
}
