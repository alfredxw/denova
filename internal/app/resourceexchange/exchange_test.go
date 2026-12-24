package resourceexchange

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/skills"
	"denova/internal/app/resourcecatalog"
	"denova/internal/book/character"
	"denova/internal/book/lore"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/platform"
	"denova/internal/project"
	"denova/internal/revisionfile"
	"denova/internal/style"
	"github.com/google/uuid"
)

type skillSource struct{ root string }

func (s skillSource) SkillDirectories(resourcecatalog.SkillTarget) ([]skills.Directory, error) {
	return []skills.Directory{{Scope: skills.ScopeUser, Path: filepath.Join(s.root, "skills"), Writable: true}}, nil
}

type staticSkillDirs []skills.Directory

func (d staticSkillDirs) SkillDirectories(resourcecatalog.SkillTarget) ([]skills.Directory, error) {
	return d, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testService(t *testing.T) *Service {
	t.Helper()
	root := t.TempDir()
	reg := project.NewRegistry(root)
	return New(root, reg, resourcecatalog.NewService(root, skillSource{root}), platform.New(root, reg))
}

func addTestBook(t *testing.T, s *Service, name string) (string, string) {
	t.Helper()
	dir := filepath.Join(s.root, "projects", name)
	noErr(t, os.MkdirAll(dir, 0o700))
	return must(s.registry.Add(dir, project.TypeBook, name))(t).ID, dir
}

func testPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	noErr(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	return buf.Bytes()
}

func testWAV() []byte {
	w := make([]byte, 46)
	copy(w, "RIFF")
	binary.LittleEndian.PutUint32(w[4:], uint32(len(w)-8))
	copy(w[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(w[16:], 16)
	binary.LittleEndian.PutUint16(w[20:], 1)
	binary.LittleEndian.PutUint16(w[22:], 1)
	binary.LittleEndian.PutUint32(w[24:], 8000)
	binary.LittleEndian.PutUint32(w[28:], 16000)
	binary.LittleEndian.PutUint16(w[32:], 2)
	binary.LittleEndian.PutUint16(w[34:], 16)
	copy(w[36:], "data")
	binary.LittleEndian.PutUint32(w[40:], 2)
	return w
}

func buildTestCardPNG(t *testing.T, cardJSON []byte) []byte {
	t.Helper()
	data := testPNG(t)
	chunk := append([]byte("tEXtchara\x00"), []byte(base64.StdEncoding.EncodeToString(cardJSON))...)
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(chunk)-4))
	out := append(append(append([]byte{}, data[:len(data)-12]...), length[:]...), chunk...)
	binary.BigEndian.PutUint32(length[:], crc32.ChecksumIEEE(chunk))
	return append(append(out, length[:]...), data[len(data)-12:]...)
}

func jsonBytes(t *testing.T, v any) []byte { t.Helper(); return must(json.Marshal(v))(t) }

func mustPlanApply(t *testing.T, s *Service, req PlanRequest) (Plan, Installation) {
	t.Helper()
	ctx := context.Background()
	plan := must(s.Plan(ctx, req))(t)
	return plan, must(s.Apply(ctx, plan.ID))(t)
}

func previewPack(t *testing.T, s *Service, src Source, pkg PackageInfo, res []Resource, files map[string][]byte) Preview {
	t.Helper()
	files["denova-pack.json"] = jsonBytes(t, Manifest{Format: "denova.resource-pack", SchemaVersion: 1, Package: pkg, Resources: res})
	return must(s.previewFiles(context.Background(), src, files))(t)
}

func previewFixture(t *testing.T, s *Service) (Preview, PackagePreview) {
	t.Helper()
	p := previewPack(t, s, Source{Kind: "file", Filename: "fixture.zip"}, PackageInfo{ID: "mixed", Name: "Mixed"},
		[]Resource{{ID: "image", Kind: "preset.image", Path: "image.json"}, {ID: "skill", Kind: "skill", Path: "skill", Requires: []string{"image"}}},
		map[string][]byte{"image.json": []byte(`{"name":"Fixture","description":"Image","prompt":"Draw a tree"}`), "skill/SKILL.md": []byte("---\nname: fixture\ndescription: A fixture\n---\nRun the fixture.\n")},
	)
	return p, p.Candidates[0]
}

func TestMixedInstallRestartExportBackupRestoreAndCAS(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	preview, cand := previewFixture(t, s)
	plan := must(s.Plan(ctx, PlanRequest{PreviewID: preview.ID, CandidateID: cand.ID, Resources: []string{"skill"}}))(t)
	if len(plan.Items) != 2 {
		t.Fatalf("plan: %+v", plan.Items)
	}
	s = New(s.root, s.registry, s.catalog, platform.New(s.root, s.registry))
	installed := must(s.Apply(ctx, plan.ID))(t)
	if again := must(s.Apply(ctx, plan.ID))(t); again.ID != installed.ID {
		t.Fatalf("retry mismatch: %v", again.ID)
	}
	imgIdx := slices.IndexFunc(installed.Bindings, func(b Binding) bool { return b.Local.Kind == "preset.image" })
	if def := must(s.catalog.ImagePreset(installed.Bindings[imgIdx].Local.ID))(t); len(def.Slots) != 1 || def.Slots[0].Content != "Draw a tree" {
		t.Fatalf("image: %#v", def)
	}
	if doc := must(s.catalog.SkillDocument(ctx, resourcecatalog.GlobalSkills(), skills.ScopeUser, "fixture"))(t); !strings.Contains(doc.Content, "Run the fixture") {
		t.Fatalf("skill: %#v", doc)
	}
	expReq := ExportRequest{InstallationID: installed.ID, Package: installed.Package, Resources: []LocalRef{installed.Bindings[0].Local, installed.Bindings[1].Local}}
	def := must(s.SaveExportDefinition(ctx, ExportDefinition{ExportRequest: expReq}))(t)
	if _, err := s.SaveExportDefinition(ctx, ExportDefinition{ExportRequest: expReq}); !errors.Is(err, revisionfile.ErrRevisionConflict) {
		t.Fatalf("expected revision conflict: %v", err)
	}
	exported := must(s.PrepareExport(ctx, expReq))(t)
	raw := must(s.ReadExport(ctx, exported.ID))(t)
	skillFile := filepath.Join(s.root, "skills", "fixture", "SKILL.md")
	beforeSkill, _ := os.ReadFile(skillFile)
	if backups := must(s.Backups(ctx, installed.ID))(t); len(backups) != 1 {
		t.Fatalf("backups: %+v", backups)
	}
	must(platform.ArchiveFiles(must(s.DownloadBackup(ctx, plan.ID))(t)))(t)
	_ = os.WriteFile(skillFile, []byte("local draft"), 0o600)
	if afterExp := must(s.ReadExport(ctx, exported.ID))(t); !bytes.Equal(raw, afterExp) {
		t.Fatal("frozen export changed after local edit")
	}
	if _, err := s.PlanRestore(ctx, plan.ID); !errors.Is(err, ErrLocalModified) {
		t.Fatalf("expected ErrLocalModified on restore: %v", err)
	}
	_ = os.WriteFile(skillFile, beforeSkill, 0o600)
	must(s.Apply(ctx, must(s.PlanRestore(ctx, plan.ID))(t).ID))(t)
	if _, err := os.Stat(skillFile); !os.IsNotExist(err) {
		t.Fatalf("restore did not remove skill: %v", err)
	}
	if items := must(s.Installations(ctx))(t); len(items) != 0 {
		t.Fatalf("restore did not clear installation: %+v", items)
	}
	noErr(t, s.DeleteExportDefinition(ctx, def.Package.ID, def.Revision))

	third := testService(t)
	p, c := previewFixture(t, third)
	stale := must(third.Plan(ctx, PlanRequest{PreviewID: p.ID, CandidateID: c.ID, Resources: []string{"skill"}}))(t)
	_ = writeFiles(third.root, map[string][]byte{"skills/fixture/SKILL.md": []byte("local draft")})
	if _, err := third.Apply(ctx, stale.ID); err == nil {
		t.Fatal("stale plan committed")
	}
	if rows := must(third.Installations(ctx))(t); len(rows) != 0 {
		t.Fatalf("partial installation: %v", rows)
	}
}

func TestStagingRecoveryAndRelocation(t *testing.T) {
	writeInterrupted := func(root string, target FileTarget, old, next []byte) string {
		id, ap := uuid.NewString(), backupArchivePath(target)
		m := backupManifest{
			Backup:  Backup{ID: id, State: "committed", Files: 1},
			Entries: []backupFileEntry{{Target: target, Expected: revisionfile.Revision(old), AfterRev: revisionfile.Revision(next), Existed: true, ArchivePath: ap}},
		}
		z := must(archiveBytes(map[string][]byte{"backup.json": jsonBytes(t, m.Backup), "restore.json": jsonBytes(t, m), ap: old}))(t)
		noErr(t, writeFiles(root, map[string][]byte{"resource-exchange/backups/" + id + ".zip": z, "resource-exchange/staging/" + id + ".json": []byte(`{"id":"` + id + `"}`)}))
		return id
	}
	parent := t.TempDir()
	root, moved, target := filepath.Join(parent, "old"), filepath.Join(parent, "new"), FileTarget{Path: "styles/fixture.md"}
	noErr(t, writeFiles(root, map[string][]byte{target.Path: []byte("after")}))
	writeInterrupted(root, target, []byte("before"), []byte("after"))
	noErr(t, os.Rename(root, moved))
	noErr(t, Recover(moved, nil))
	if raw := must(os.ReadFile(filepath.Join(moved, target.Path)))(t); string(raw) != "before" {
		t.Fatalf("recover after relocation: %q", raw)
	}
	extRoot := t.TempDir()
	noErr(t, writeFiles(extRoot, map[string][]byte{"fixture.json": []byte("external")}))
	writeInterrupted(extRoot, FileTarget{Path: "fixture.json"}, []byte("before"), []byte("after"))
	if Recover(extRoot, nil) == nil {
		t.Fatal("external edit overwritten")
	}
	histRoot, id := t.TempDir(), uuid.NewString()
	noErr(t, commitFiles(context.Background(), histRoot, nil, id, uuid.NewString(), []fileChange{{Target: FileTarget{Path: "a.json"}, Expected: revisionfile.MissingRevision, After: []byte("ok")}}))
	_ = os.WriteFile(filepath.Join(histRoot, "resource-exchange", "backups", id+".zip"), []byte("corrupt"), 0o600)
	noErr(t, Recover(histRoot, nil))
}

func TestExtensionBatchAndPresetDependencyRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	files := map[string][]byte{"skill/SKILL.md": []byte("---\nname: mixed-extension\ndescription: Mixed\n---\nUse extension.\n")}
	for _, fixture := range []string{"runtime", "tool"} {
		for name, raw := range must(readFiles(filepath.Join("..", "..", "platform", "testdata", fixture)))(t) {
			files["plugin/"+name] = raw
		}
	}
	preview := previewPack(t, s, Source{Kind: "file", Filename: "bundle.zip"}, PackageInfo{ID: "extension-bundle", Name: "Extension bundle"},
		[]Resource{{ID: "plugin", Kind: "extension.plugin", Path: "plugin"}, {ID: "skill", Kind: "skill", Path: "skill", Requires: []string{"plugin"}}}, files)
	req := PlanRequest{PreviewID: preview.ID, CandidateID: preview.Candidates[0].ID, Resources: []string{"skill"}}
	if _, err := s.Apply(ctx, must(s.Plan(ctx, req))(t).ID); err == nil {
		t.Fatal("missing consent accepted")
	}
	req.Grants = map[string][]string{"plugin": preview.Candidates[0].Resources[0].Extension.Manifest.Permissions.Required}
	_, inst := mustPlanApply(t, s, req)
	if plugins, _ := s.platform.List(platform.Plugin); len(plugins) != 1 || plugins[0].CurrentRelease != preview.Candidates[0].Resources[0].Extension.Digest {
		t.Fatalf("plugin install mismatch: %+v", plugins)
	}
	rawExt := must(s.Export(ctx, ExportRequest{Native: true, Resources: []LocalRef{inst.Bindings[0].Local}}))(t)
	again := must(s.Preview(ctx, Source{Kind: "file", Filename: "plugin.zip"}, rawExt))(t)
	if refPlan, _ := mustPlanApply(t, s, PlanRequest{PreviewID: again.ID, CandidateID: again.Candidates[0].ID, Resources: []string{"extension"}}); refPlan.Items[0].Action != "reference" {
		t.Fatalf("expected reference action, got %+v", refPlan.Items[0])
	}

	styleRef := must(style.NewLibrary(s.root).Create(style.WriteRequest{Name: "Portable style", Filename: "source-style", Content: "Concrete details."}))(t)
	narr := must(s.catalog.CreateTeller(teller.Definition{Name: "Portable narrative", StyleRefs: []string{styleRef.Path}, Slots: []teller.PromptSlot{{ID: "system", Name: "System", Target: "system", Enabled: true, Content: "Tell the story."}}}))(t)
	rawPresets := must(s.Export(ctx, ExportRequest{
		Package: PackageInfo{ID: "all-presets", Name: "All presets"},
		Resources: []LocalRef{
			{Kind: "preset.narrative", Scope: "global", ID: narr.ID}, {Kind: "preset.image", Scope: "global", ID: imagepreset.DefaultID},
			{Kind: "preset.game_planning", Scope: "global", ID: interactive.DefaultGamePlanningTemplateID}, {Kind: "preset.events", Scope: "global", ID: interactive.DefaultEventPackageID},
			{Kind: "preset.rules", Scope: "global", ID: interactive.DefaultRuleSystemID}, {Kind: "preset.actor_state", Scope: "global", ID: interactive.DefaultActorStateModuleID},
		},
	}))(t)
	next := testService(t)
	p2 := must(next.Preview(ctx, Source{Kind: "file", Filename: "all-presets.zip"}, rawPresets))(t)
	var sel []string
	for _, r := range p2.Candidates[0].Resources {
		if r.Kind != "style.reference" {
			sel = append(sel, r.ID)
		}
	}
	_, inst2 := mustPlanApply(t, next, PlanRequest{PreviewID: p2.ID, CandidateID: p2.Candidates[0].ID, Resources: sel})
	var narrID, styleID string
	for _, b := range inst2.Bindings {
		if b.Local.Kind == "preset.narrative" {
			narrID = b.Local.ID
		} else if b.Local.Kind == "style.reference" {
			styleID = b.Local.ID
		}
	}
	if got := must(next.catalog.Teller(narrID))(t); styleID == "" || !slices.Equal(got.StyleRefs, []string{style.StoragePath(styleID)}) || got.ID == narr.ID {
		t.Fatalf("dependency remapping failed: %+v style=%q", got, styleID)
	}
}

func TestSharedImportMetadataAndExportVisibility(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	info := PackageInfo{
		ID: "localized", Name: "中文资源包", Description: "创作素材", Author: "Author", Version: "1.0.0", Locale: "zh-CN",
		Usage: "导入后选用", Compatibility: "需要图像模型", Tags: []string{"writing"}, Cover: "https://example.com/cover.png", UpdatedAt: "2026-09-29",
		Translations: map[string]PackageTranslation{"en-US": {Name: "Creative kit", Description: "Writing resources"}},
	}
	p := previewPack(t, s, Source{Kind: "file", Filename: "shared.zip"}, info,
		[]Resource{{ID: "skill", Kind: "skill", Path: "skill"}, {ID: "image", Kind: "preset.image", Path: "image.json"}, {ID: "lore", Kind: "lore.collection", Path: "lore.json"}},
		map[string][]byte{
			"skill/SKILL.md": []byte(skills.DefaultContent("shared", "Original")),
			"image.json":     []byte(`{"name":"Shared image","prompt":"Draw"}`),
			"lore.json":      []byte(`{"version":1,"items":[{"id":"hero","name":"Hero","type":"character","content":"A hero"}]}`),
		},
	)
	if !reflect.DeepEqual(p.Candidates[0].Package, info) {
		t.Fatalf("preview metadata mismatch")
	}
	b1, _ := addTestBook(t, s, "first")
	b2, _ := addTestBook(t, s, "second")
	_, inst1 := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"skill", "image", "lore"}, ProjectID: b1})
	plan2, inst2 := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"skill", "image", "lore"}, ProjectID: b2})
	if plan2.Items[0].Action != "reference" || inst1.Bindings[0].Local != inst2.Bindings[0].Local || inst1.Bindings[2].Local == inst2.Bindings[2].Local {
		t.Fatalf("shared reuse failed: %+v", inst2.Bindings)
	}
	for i, name := range []string{"shared", strings.Repeat("a", 64), strings.Repeat("界", 64)} {
		b3, _ := addTestBook(t, s, fmt.Sprintf("copy-%d", i))
		cp, _ := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, ProjectID: b3, Resources: []string{"skill"}, Names: map[string]string{"skill": name}, SharedResources: "copy"})
		noErr(t, skills.ValidateName(cp.Items[0].Local.ID))
	}
	s2, home := testService(t), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	bookID, ws := addTestBook(t, s2, "exp")
	dirs := skills.NewDirectories(t.TempDir(), s2.root, ws)
	s2.catalog = resourcecatalog.NewService(s2.root, staticSkillDirs(dirs))
	for _, d := range dirs {
		n := string(d.Scope) + "-skill"
		_ = writeFiles(filepath.Join(d.Path, n), map[string][]byte{skills.SkillFileName: []byte(skills.DefaultContent(n, "Fixture"))})
	}
	for _, r := range must(s2.ExportResources(ctx, bookID))(t) {
		if strings.HasPrefix(r.Local.Kind, "preset.") || (r.Local.Kind == "skill" && r.Local.Scope == "builtin") {
			t.Fatalf("builtin leaked into ExportResources: %+v", r)
		}
	}
	builtin, _ := s2.catalog.ImagePreset(imagepreset.DefaultID)
	builtin.Name = "Edited builtin"
	must(s2.catalog.UpdateImagePreset(builtin.ID, builtin, builtin.Revision))(t)
	if !slices.ContainsFunc(must(s2.ExportResources(ctx, bookID))(t), func(r ExportResource) bool { return r.Local.Kind == "preset.image" && r.Local.ID == builtin.ID }) {
		t.Fatal("overridden builtin preset missing from ExportResources")
	}
}

func TestLoreAndOpeningCollectionLifecycle(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	projectID, dir := addTestBook(t, s, "col")
	store := lore.NewStore(dir)
	_, _ = store.Create(lore.ItemInput{ID: "personal", Name: "Personal", Content: "My notes"})
	_, _ = store.Create(lore.ItemInput{ID: "item_0", Name: "Reserved", Content: "Keep identity"})
	_, _ = store.MutateCategory(lore.CategoryMutation{Op: "create", Name: "Abilities"})

	col := portableCollection[json.RawMessage]{
		Version:    1,
		Categories: append(lore.DefaultCategories(), lore.Category{ID: "ability-category", Name: "Abilities"}),
		IndexGuide: &lore.IndexGuide{
			AutomaticDetails: map[string]string{"auto:ability-category": lore.IndexDetailBrief},
			IntroMarkdown:    "Imported guide",
			Groups:           []lore.IndexGroup{{ID: "source-section", Name: "Abilities guide", Purpose: "Pick ability", DefaultDetail: lore.IndexDetailBrief}},
			GroupOrder:       []string{"automatic:auto:ability-category", "custom:source-section"},
			ItemOrder:        map[string][]string{"custom:source-section": {"item-2", "item-1", "item-0"}},
		},
	}
	for i := range 10 {
		name := fmt.Sprintf("Item %d", i)
		if i == 1 {
			name = "Item+0"
		} else if i == 2 {
			name = "沈凝"
		}
		col.Items = append(col.Items, jsonBytes(t, map[string]any{
			"id": fmt.Sprintf("item-%d", i), "name": name, "type": "ability-category", "content": fmt.Sprintf("Setting %d", i),
			"index_memberships": []lore.IndexMembership{{GroupID: "source-section", Detail: lore.IndexDetailInherit}},
		}))
	}
	p := previewPack(t, s, Source{Kind: "file", Filename: "world.zip"}, PackageInfo{ID: "world", Name: "World"},
		[]Resource{{ID: "lore", Kind: "lore.collection", Path: "lore.json"}, {ID: "opening", Kind: "game.openings", Path: "opening.json", Requires: []string{"lore"}}},
		map[string][]byte{"lore.json": jsonBytes(t, col), "opening.json": []byte(`{"version":1,"items":[{"id":"arrival","title":"Arrival","content":"You arrive."}]}`)},
	)
	if len(p.Candidates[0].Resources) != 2 || p.Candidates[0].Resources[0].ItemCount != 10 {
		t.Fatalf("preview: %+v", p)
	}
	if pf := must(s.PreviewFiles(ctx, p.ID, p.Candidates[0].ID, "lore", "lore.json", "item-9"))(t); len(pf.Items) != 10 || !strings.Contains(pf.Content, "item-9") {
		t.Fatalf("preview files: %+v", pf)
	}
	_, inst := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"opening"}, ProjectID: projectID})
	loreBind, _ := findBy(inst.Bindings, func(b Binding) bool { return b.Local.Kind == "lore.collection" })
	if loreBind.Members["item-0"].ID != "item_0-2" || loreBind.Members["item-1"].ID != "item_0-3" || loreBind.Members["item-2"].ID != "沈凝" {
		t.Fatalf("allocated IDs: %+v", loreBind.Members)
	}
	if guide := must(store.IndexGuide())(t); fmt.Sprint(guide.Guide.ItemOrder["custom:source-section"]) != "[沈凝 item_0-3 item_0-2]" {
		t.Fatalf("index order translation: %+v", guide)
	}
	if cats, _ := store.Categories(); len(cats) != 7 || cats[6].Name != "Abilities (2)" {
		t.Fatalf("category collision disambiguation: %+v", cats)
	}
	files, _ := platform.ArchiveFiles(must(s.Export(ctx, ExportRequest{Package: inst.Package, InstallationID: inst.ID, Resources: []LocalRef{loreBind.Local}}))(t))
	expM, _ := fromJSON[Manifest](files["denova-pack.json"])
	port, portItems, err := readLoreCollection(files[expM.Resources[0].Path])
	if err != nil || len(portItems) != 10 || portItems[0].ID != "item-0" || fmt.Sprint(port.IndexGuide.ItemOrder["custom:source-section"]) != "[item-2 item-1 item-0]" {
		t.Fatalf("export roundtrip: %v", err)
	}
	if _, err := s.Export(ctx, ExportRequest{Package: inst.Package, Resources: []LocalRef{loreBind.Local, {Kind: "lore.collection", Scope: "project", ProjectID: projectID, ID: "all"}}}); err == nil {
		t.Fatal("accepted overlapping collection scopes")
	}

	for _, kind := range []string{"lore.collection", "game.openings"} {
		t.Run(kind, func(t *testing.T) {
			s2 := testService(t)
			pid, pdir := addTestBook(t, s2, "upd")
			remote := map[string]string{"a": "base", "b": "base", "c": "base", "d": "base", "e": "base", "f": "base"}
			makePrev := func() Preview {
				var items []map[string]any
				for _, k := range slices.Sorted(maps.Keys(remote)) {
					it := map[string]any{"id": k, "content": remote[k]}
					if kind == "lore.collection" {
						it["name"], it["type"], it["brief_description"] = k, "world", "Desc"
					} else {
						it["title"] = k
					}
					items = append(items, it)
				}
				return previewPack(t, s2, Source{Kind: "file", Filename: "r.zip"}, PackageInfo{ID: "rev", Name: "Rev"},
					[]Resource{{ID: "col", Kind: kind, Path: "col.json"}}, map[string][]byte{"col.json": jsonBytes(t, map[string]any{"version": 1, "items": items})})
			}
			pr := makePrev()
			req := PlanRequest{PreviewID: pr.ID, CandidateID: pr.Candidates[0].ID, Resources: []string{"col"}, ProjectID: pid}
			_, ins := mustPlanApply(t, s2, req)
			bind, colFile := ins.Bindings[0], filepath.Join(pdir, filepath.FromSlash(collectionPath(kind)))
			body, _ := readJSONFile[map[string]any](colFile)
			arrKey := "items"
			if kind == "game.openings" {
				arrKey = "presets"
			}
			var nextArr []any
			for _, elem := range body[arrKey].([]any) {
				m := elem.(map[string]any)
				switch m["id"].(string) {
				case bind.Members["e"].ID:
					continue
				case bind.Members["a"].ID, bind.Members["c"].ID:
					m["content"] = "mine"
				case bind.Members["d"].ID:
					m["content"] = "converged"
				}
				nextArr = append(nextArr, m)
			}
			body[arrKey] = nextArr
			_ = os.WriteFile(colFile, jsonBytes(t, body), 0o600)
			remote["b"], remote["c"], remote["d"], remote["e"], remote["g"] = "next", "upstream", "converged", "restore", "new"
			delete(remote, "f")
			pr = makePrev()
			req.PreviewID, req.CandidateID, req.InstallationID = pr.ID, pr.Candidates[0].ID, ins.ID
			updPlan, ins := mustPlanApply(t, s2, req)
			states := map[string]string{}
			for _, u := range updPlan.Updates {
				states[u.MemberID] = u.State
			}
			for id, want := range map[string]string{"a": "keep", "b": "update", "c": "conflict", "d": "unchanged", "e": "conflict", "f": "upstream_removed", "g": "create"} {
				if states[id] != want {
					t.Fatalf("%s: got %s want %s", id, states[id], want)
				}
			}
			if ins.RemoteState != "update_available" {
				t.Fatal("unresolved conflict lost")
			}
			req.Resolutions = map[string]map[string]string{"col": {"c": "keep", "e": "remote"}}
			mustPlanApply(t, s2, req)
			if restPlan, err := s2.PlanRestore(ctx, updPlan.ID); err == nil {
				_, _ = s2.Apply(ctx, restPlan.ID)
			}
		})
	}
	for _, tc := range [][2]string{
		{"lore.collection", `{"version":1,"items":[]}`},
		{"lore.collection", `{"version":1,"items":[{"id":"../x","name":"Bad"}]}`},
		{"lore.collection", `{"version":1,"items":[{"id":"a","name":"A","image":{"image_path":"/host.png"}}]}`},
		{"game.openings", `{"version":1,"items":[]}`},
		{"game.openings", `{"version":1,"items":[{"id":"a","title":"A","content":"x","workspace":"/host"}]}`},
	} {
		if validatePayload(tc[0], []byte(tc[1])) == nil {
			t.Fatalf("accepted invalid %s: %s", tc[0], tc[1])
		}
	}
}

func TestLoreMaterialsRoundTripRemoteAndUpdateBytes(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	srcID, srcDir := addTestBook(t, s, "src")
	dstID, dstDir := addTestBook(t, s, "dst")
	store := lore.NewStore(srcDir)
	_, _ = store.Create(lore.ItemInput{ID: "hero", Name: "Hero", Type: "character", Content: "Hero"})
	_, _ = store.Create(lore.ItemInput{ID: "scene", Name: "Scene", Type: "character", Content: "Scene"})
	pic, wav := testPNG(t), testWAV()
	for _, f := range []struct {
		name string
		data []byte
	}{{"portrait.png", pic}, {"dup.png", pic}, {"voice.wav", wav}} {
		must(store.UploadMaterial(ctx, "hero", f.name, f.data))(t)
	}
	hero, _ := store.Get("hero")
	shared := hero.ResolvedMaterials[0].ID
	_, _ = store.MutateMaterial("hero", lore.MaterialMutation{Op: "update", AssetID: shared, Name: "Portrait", Description: "Keep face."})
	_, _ = store.MutateMaterial("hero", lore.MaterialMutation{Op: "cover", AssetID: shared})
	_, _ = store.MutateMaterial("scene", lore.MaterialMutation{Op: "link", AssetID: shared, Name: "Cameo", Description: "Background."})
	const remoteURL = "https://unreachable.invalid/ref.png?token=a%2Fb"
	must(store.RemoteMaterial(ctx, "scene", lore.MaterialMutation{Op: "remote", URL: remoteURL, Name: "Ref"}))(t)
	raw := must(s.Export(ctx, ExportRequest{Package: PackageInfo{ID: "mats", Name: "Mats"}, Resources: []LocalRef{{Kind: "lore.collection", Scope: "project", ProjectID: srcID, ID: "all"}}}))(t)
	archive, _ := platform.ArchiveFiles(raw)
	mediaCount := 0
	for name, data := range archive {
		if strings.HasPrefix(name, "assets/") {
			mediaCount++
		}
		if strings.HasSuffix(name, ".json") && (bytes.Contains(data, []byte(srcDir)) || bytes.Contains(data, []byte(shared))) {
			t.Fatalf("leaked local identity in %s", name)
		}
	}
	if mediaCount != 3 {
		t.Fatalf("expected 3 media files, got %d", mediaCount)
	}
	p := must(s.Preview(ctx, Source{Kind: "file", Filename: "mats.zip"}, raw))(t)
	plan, inst := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{p.Candidates[0].Resources[0].ID}, ProjectID: dstID})
	dstStore := lore.NewStore(dstDir)
	byName := indexBy(must(dstStore.ListAll())(t), func(it lore.Item) string { return it.Name })
	if gotH, gotS := byName["Hero"], byName["Scene"]; len(gotH.ResolvedMaterials) != 3 || len(gotS.ResolvedMaterials) != 2 || gotH.ResolvedMaterials[0].ID != gotS.ResolvedMaterials[0].ID || gotS.ResolvedMaterials[1].URL != remoteURL {
		t.Fatalf("materials roundtrip mismatch: %+v %+v", gotH, gotS)
	}
	_, pDir, _ := s.loadPreview(p.ID)
	pFiles, _ := readFiles(filepath.Join(pDir, "files"))
	img2 := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img2.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf2 bytes.Buffer
	_ = png.Encode(&buf2, img2)
	for k := range pFiles {
		if strings.HasPrefix(k, "assets/") && strings.HasSuffix(k, ".png") {
			pFiles[k] = buf2.Bytes()
		}
	}
	pNext := must(s.previewFiles(ctx, p.Source, pFiles))(t)
	_ = os.WriteFile(filepath.Join(dstDir, byName["Hero"].ResolvedMaterials[0].Path), []byte("edited locally"), 0o600)
	if confPlan := must(s.Plan(ctx, PlanRequest{PreviewID: pNext.ID, CandidateID: pNext.Candidates[0].ID, Resources: []string{pNext.Candidates[0].Resources[0].ID}, InstallationID: inst.ID}))(t); !slices.ContainsFunc(confPlan.Updates, func(u UpdateItem) bool { return u.State == "conflict" }) {
		t.Fatalf("local material edit not detected: %+v", confPlan.Updates)
	}
	_ = os.WriteFile(filepath.Join(dstDir, byName["Hero"].ResolvedMaterials[0].Path), pic, 0o600)
	must(s.Apply(ctx, must(s.PlanRestore(ctx, plan.ID))(t).ID))(t)
	if _, err := os.Stat(filepath.Join(dstDir, byName["Hero"].ResolvedMaterials[0].Path)); err != nil {
		t.Fatalf("undo removed immutable material: %v", err)
	}
	if after, _ := dstStore.ListAll(); len(after) != 0 {
		t.Fatalf("undo did not revert metadata: %+v", after)
	}
}

func TestCharacterCardConversionAndCustomCategories(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	card := buildTestCardPNG(t, []byte(`{"spec":"chara_card_v2","data":{"name":"Explorer","description":"A careful explorer.","first_mes":"You arrive.","alternate_greetings":["Welcome back."],"character_book":{"entries":[{"keys":["Harbor"],"comment":"Harbor","content":"A quiet harbor.","enabled":true}]}}}`))
	preview := must(s.Preview(ctx, Source{Kind: "file", Filename: "explorer.png"}, card))(t)
	if preview.Character == nil || preview.Character.OpeningPresetCount != 2 {
		t.Fatalf("card preview: %+v", preview.Character)
	}
	bookID, ws := addTestBook(t, s, "card")
	var sel []string
	for _, r := range preview.Candidates[0].Resources {
		sel = append(sel, r.ID)
	}
	mustPlanApply(t, s, PlanRequest{PreviewID: preview.ID, CandidateID: preview.Candidates[0].ID, ProjectID: bookID, Resources: sel})
	if items, _ := lore.NewStore(ws).ListAll(); len(items) != preview.Character.ItemCount {
		t.Fatalf("items: %+v", items)
	}
	if coverBytes := must(os.ReadFile(filepath.Join(ws, filepath.FromSlash(coverPath))))(t); !bytes.Equal(coverBytes, card) {
		t.Fatal("book cover mismatch")
	}

	book2, ws2 := addTestBook(t, s, "custom-card")
	store2 := lore.NewStore(ws2)
	cats, _ := store2.MutateCategory(lore.CategoryMutation{Op: "create", Name: "Abilities"})
	customID := cats[len(cats)-1].ID
	cats, _ = store2.MutateCategory(lore.CategoryMutation{Op: "delete", ID: "location", DestinationID: "world"})
	calls := 0
	p2 := must(s.PreviewCharacter(ctx, Source{Kind: "file", Filename: "e.json"}, []byte(`{"spec":"chara_card_v2","data":{"name":"Explorer","description":"Desc","character_book":{"entries":[{"comment":"Ascension","content":"Flight.","enabled":true},{"comment":"Location: Harbor","content":"Harbor.","enabled":true}]}}}`), character.ImportOptions{
		ClassificationMode: lore.ClassificationModeSemantic,
		ClassifyLore: func(in []lore.ClassificationInput) ([]lore.ClassificationSuggestion, error) {
			calls++
			return []lore.ClassificationSuggestion{{ID: in[0].ID, Type: customID, Confidence: lore.ClassificationConfidenceHigh}}, nil
		},
	}, cats))(t)
	mustPlanApply(t, s, PlanRequest{PreviewID: p2.ID, CandidateID: p2.Candidates[0].ID, ProjectID: book2, Resources: []string{p2.Candidates[0].Resources[0].ID}})
	if actualCats, _ := store2.Categories(); calls != 1 || lore.HasCategory(actualCats, "location") {
		t.Fatalf("category/classifier mismatch: calls=%d cats=%+v", calls, actualCats)
	}
}

func TestCharacterCardOverrideReviewAndGuards(t *testing.T) {
	ctx := context.Background()
	if !moreDetailed(lore.Item{DetailFields: 3, Content: "x"}, lore.Item{DetailFields: 1, Content: "longer"}) ||
		!moreDetailed(lore.Item{DetailFields: 1, Content: "abcdef"}, lore.Item{DetailFields: 1, Content: "abc"}) ||
		moreDetailed(lore.Item{DetailFields: 1, Content: "abc"}, lore.Item{DetailFields: 1, Content: "abc"}) ||
		detailFields(lore.Item{Content: "hand"}) != 1 || detailFields(lore.Item{}) != 0 {
		t.Fatal("detail scoring invariant failed")
	}
	planCard := func(s *Service, pid string, items []map[string]any, override bool) Plan {
		p := previewPack(t, s, Source{Kind: "file", Filename: "c.zip"}, PackageInfo{ID: "card", Name: "Card"},
			[]Resource{{ID: "lore", Kind: "lore.collection", Path: "lore.json"}}, map[string][]byte{"lore.json": jsonBytes(t, map[string]any{"version": 1, "items": items})})
		return must(s.Plan(ctx, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"lore"}, ProjectID: pid, OverrideByDetail: override}))(t)
	}
	confirm := func(s *Service, held Plan, choices map[string]string) (Plan, error) {
		return s.Plan(ctx, PlanRequest{
			PreviewID: held.PreviewID, CandidateID: held.CandidateID, Resources: []string{"lore"},
			ProjectID: held.Installation.ProjectID, OverrideByDetail: true,
			ConfirmReview: &ConfirmReview{Duplicates: held.ImportDuplicates, Choices: choices},
		})
	}
	s := testService(t)
	pid, dir := addTestBook(t, s, "rev")
	store := lore.NewStore(dir)
	_, _ = store.Create(lore.ItemInput{ID: "alpha", Name: "Alpha", Type: "character", Content: "Short"})
	_, _ = store.Create(lore.ItemInput{ID: "beta", Name: "Beta", Type: "character", Content: "Rich local description", DetailFields: 5})
	incoming := []map[string]any{
		{"id": "alpha", "name": "Alpha", "type": "character", "content": "Detailed incoming Alpha", "detail_fields": 5},
		{"id": "beta", "name": "Beta", "type": "character", "content": "Brief", "detail_fields": 1},
	}
	held := planCard(s, pid, incoming, true)
	if len(held.ImportDuplicates) != 2 || held.ImportDuplicates[0].Suggested != "override" || held.ImportDuplicates[1].Suggested != "keep" {
		t.Fatalf("suggestions: %+v", held.ImportDuplicates)
	}
	if _, err := s.Apply(ctx, held.ID); !errors.Is(err, ErrImportReviewRequired) {
		t.Fatalf("pending plan applied: %v", err)
	}
	if _, err := confirm(s, held, map[string]string{"Ghost": "override"}); err == nil {
		t.Fatal("accepted unreviewed ghost choice")
	}
	if _, err := confirm(s, held, map[string]string{"Alpha": "replace"}); err == nil {
		t.Fatal("accepted invalid choice")
	}
	if empty := must(confirm(s, held, nil))(t); len(empty.ImportUnreviewed) != 2 {
		t.Fatalf("empty choices did not stay unreviewed: %+v", empty)
	}
	confirmed := must(confirm(s, held, map[string]string{"Alpha": "override", "Beta": "keep"}))(t)
	if len(confirmed.ImportOverrides) != 1 || len(confirmed.ImportSkipped) != 1 {
		t.Fatalf("confirmed: %+v", confirmed)
	}
	_, _ = store.Update("alpha", lore.ItemInput{ID: "alpha", Name: "Alpha", Type: "character", Content: "Concurrent edit"})
	var conflict *revisionfile.ConflictError
	if _, err := s.Apply(ctx, confirmed.ID); !errors.As(err, &conflict) {
		t.Fatalf("expected revision conflict, got %v", err)
	}
	if stale := must(confirm(s, held, map[string]string{"Alpha": "override", "Beta": "keep"}))(t); len(stale.ImportChanged) != 1 {
		t.Fatalf("edited entry not reported changed: %+v", stale)
	}
	_ = store.Delete("alpha")
	if del := must(confirm(s, held, map[string]string{"Alpha": "override", "Beta": "keep"}))(t); len(del.ImportChanged) != 1 {
		t.Fatalf("deleted entry not reported changed: %+v", del)
	}
	okPlan := must(confirm(s, planCard(s, pid, incoming, true), map[string]string{"Beta": "override"}))(t)
	must(s.Apply(ctx, okPlan.ID))(t)
	if got, _ := store.ReadAny("beta"); got.Content != "Brief" {
		t.Fatalf("confirmed override not applied: %+v", got)
	}
	if err := s.DiscardPlan(held.ID); err != nil || s.DiscardPlan(held.ID) != nil {
		t.Fatal("DiscardPlan idempotency failed")
	}
}

func TestGameDefaultsAdoptionConflictAndExport(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	pid, ws := addTestBook(t, s, "defaults")
	_, layout, _ := s.registry.Resolve(pid, true)
	cfgPath := layout.ConfigPath()
	before := []byte("theme = 'dark'\n[game_creation_defaults]\nnarrative_style_id = ''\n")
	_ = os.WriteFile(cfgPath, before, 0o600)

	manifest := Manifest{
		Format: "denova.resource-pack", SchemaVersion: 1, Package: PackageInfo{ID: "defaults", Name: "Defaults"},
		Resources:    []Resource{{ID: "lore", Kind: "lore.collection", Path: "lore.json", Assets: []string{"assets/bg.png"}}, {ID: "style", Kind: "preset.narrative", Path: "style.json"}},
		GameDefaults: &PackageGameDefaults{NarrativeStyleID: "style", DefaultBackground: &PackageDefaultBackground{ResourceID: "lore", ItemID: "scene", AssetPath: "assets/bg.png"}},
	}
	files := map[string][]byte{
		"denova-pack.json": jsonBytes(t, manifest), "assets/bg.png": testPNG(t),
		"style.json": []byte(`{"name":"Pkg style","slots":[{"id":"system","name":"Narrative","target":"system","enabled":true,"content":"Tell."}]}`),
		"lore.json":  []byte(`{"version":1,"items":[{"id":"scene","enabled":true,"type":"world","name":"Moonlit Scene","content":"Setting","materials":{"entries":[{"asset_path":"assets/bg.png","name":"BG"}]}}]}`),
	}
	p := must(s.previewFiles(ctx, Source{Kind: "file", Filename: "d.zip"}, files))(t)
	req := PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"lore", "style"}, ProjectID: pid}
	_, inst := mustPlanApply(t, s, req)
	if raw, _ := os.ReadFile(cfgPath); !bytes.Equal(raw, before) {
		t.Fatal("ordinary import modified project settings")
	}
	req.InstallationID, req.GameDefaultsFields = inst.ID, []string{"default_background"}
	plan, inst := mustPlanApply(t, s, req)
	if plan.GameDefaultsBefore.NarrativeStyleID == nil || plan.GameDefaultsApplied.NarrativeStyleID != nil {
		t.Fatal("adoption did not preserve explicit narrative choice")
	}
	if saved := must(config.ReadSettingsFile(cfgPath))(t); saved.Theme != "dark" || !reflect.DeepEqual(saved.GameCreationDefaults.DefaultBackground, inst.GameDefaults.DefaultBackground) {
		t.Fatalf("adopted settings mismatch: %+v", saved)
	}
	if _, err := s.Plan(ctx, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"style"}, ProjectID: pid, GameDefaultsFields: []string{"narrative_style_id"}, automatic: true}); err == nil {
		t.Fatal("automatic update adopted defaults")
	}
	_, _ = lore.NewStore(ws).Update("moonlit_scene", lore.ItemInput{Name: "Moonlit Scene", Content: "My local edit"})
	files["lore.json"] = bytes.ReplaceAll(files["lore.json"], []byte("Setting"), []byte("Upstream edit"))
	p2 := must(s.previewFiles(ctx, p.Source, files))(t)
	req.PreviewID, req.GameDefaultsFields = p2.ID, []string{"default_background", "narrative_style_id"}
	defPlan := must(s.Plan(ctx, req))(t)
	if !reflect.DeepEqual(defPlan.GameDefaultsUnavailable, []string{"default_background"}) {
		t.Fatalf("expected unavailable default_background: %+v", defPlan.GameDefaultsUnavailable)
	}
	if _, err := s.Apply(ctx, defPlan.ID); err == nil {
		t.Fatal("applied plan with unavailable defaults")
	}
	req.Resolutions = map[string]map[string]string{"lore": {"scene": "remote"}}
	mustPlanApply(t, s, req)
	rawExp := must(s.Export(ctx, ExportRequest{InstallationID: inst.ID, Package: inst.Package, Resources: []LocalRef{inst.Bindings[0].Local, inst.Bindings[1].Local}}))(t)
	if rt := must(testService(t).Preview(ctx, Source{Kind: "file", Filename: "rt.zip"}, rawExp))(t); rt.Candidates[0].GameDefaults == nil || rt.Candidates[0].GameDefaults.DefaultBackground.ItemID != "scene" {
		t.Fatalf("export lost game defaults: %+v", rt.Candidates[0].GameDefaults)
	}
	pDir, _ := s.previewPath(p.ID)
	bad := p.Candidates[0]
	bad.GameDefaults = &PackageGameDefaults{NarrativeStyleID: "lore"}
	if validatePackageGameDefaults(pDir, bad) == nil {
		t.Fatal("accepted mismatched game default kind")
	}
}

func TestUpdateDecisionMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, source, local, incoming, choice, state string
		apply, acknowledge                           bool
	}{
		{"unchanged", "base", "base", "base", "", "unchanged", false, true},
		{"remote only", "next", "base", "next", "", "update", true, true},
		{"local only", "base", "mine", "base", "", "keep", false, true},
		{"converged", "next", "next", "next", "", "unchanged", false, true},
		{"conflict", "next", "mine", "next", "", "conflict", false, false},
		{"keep conflict", "next", "mine", "next", "keep", "keep", false, true},
		{"replace conflict", "next", "mine", "next", "remote", "update", true, true},
		{"deleted locally", "base", "missing", "base", "", "keep", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := updateReview{choices: map[string]map[string]string{"r": {"": tc.choice}}}
			if apply, ack := r.decide("r", "", "Resource", "base", tc.source, "base", tc.local, tc.incoming); apply != tc.apply || ack != tc.acknowledge || r.items[0].State != tc.state {
				t.Fatalf("got apply=%v ack=%v state=%s", apply, ack, r.items[0].State)
			}
		})
	}
}

func TestFileAndAutomaticUpdatesWithDependencyGuards(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	src := Source{Kind: "github", URL: "https://github.com/author/review", Ref: "main", Path: "examples/story", Commit: strings.Repeat("a", 40)}
	makePreview := func(text string) Preview {
		files := map[string][]byte{}
		for _, n := range []string{"base", "dependent", "independent"} {
			files[n+"/SKILL.md"] = []byte(skills.DefaultContent(n, text))
		}
		return previewPack(t, s, src, PackageInfo{ID: "review", Name: "Review"},
			[]Resource{{ID: "base", Kind: "skill", Path: "base"}, {ID: "dependent", Kind: "skill", Path: "dependent", Requires: []string{"base"}}, {ID: "independent", Kind: "skill", Path: "independent"}}, files)
	}
	p := makePreview("Before")
	req := PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"dependent", "independent"}, UpdateMode: "auto_apply"}
	_, inst := mustPlanApply(t, s, req)

	_ = os.WriteFile(filepath.Join(s.root, "skills", "base", "SKILL.md"), []byte(skills.DefaultContent("base", "Mine")), 0o600)
	p2 := makePreview("After")
	item, snap, _ := s.loadInstallation(ctx, inst.ID)
	item.CheckedAt, item.RemoteState, item.PendingPreviewID = time.Now().UTC(), "update_available", p2.ID
	recFile, _ := resolveTarget(s.root, s.registry, installationTarget(item.ID))
	_, _ = revisionfile.ReplaceIfRevision(ctx, recFile, snap.Revision, jsonBytes(t, item), revisionfile.Options{})

	calls := 0
	s.UpdateDue(ctx, time.Now(), func(context.Context, string) (Installation, error) { calls++; return Installation{}, ErrResourcesBusy })
	if _, _, err := s.loadPreview(p2.ID); calls != 1 || err != nil {
		t.Fatalf("busy retry lost pending preview: calls=%d err=%v", calls, err)
	}
	s = New(s.root, s.registry, s.catalog, platform.New(s.root, s.registry))
	s.UpdateDue(ctx, time.Now(), s.Apply)
	for name, want := range map[string]string{"base": "Mine", "dependent": "Before", "independent": "After"} {
		if raw, _ := os.ReadFile(filepath.Join(s.root, "skills", name, "SKILL.md")); string(raw) != skills.DefaultContent(name, want) {
			t.Fatalf("%s mismatch: %s", name, raw)
		}
	}

	p3 := makePreview("After")
	req.PreviewID, req.CandidateID, req.InstallationID, req.Resolutions = p3.ID, p3.Candidates[0].ID, inst.ID, map[string]map[string]string{"base": {"": "remote"}}
	guardPlan := must(s.Plan(ctx, req))(t)
	extra := filepath.Join(s.root, "skills", "base", "my-script.txt")
	_ = os.WriteFile(extra, []byte("new work"), 0o600)
	if _, err := s.Apply(ctx, guardPlan.ID); !errors.Is(err, ErrLocalModified) {
		t.Fatalf("expected ErrLocalModified on post-plan skill file: %v", err)
	}
	appliedPlan, _ := mustPlanApply(t, s, req)
	if _, err := os.Stat(extra); !os.IsNotExist(err) {
		t.Fatal("replacement kept untracked file")
	}
	must(s.Apply(ctx, must(s.PlanRestore(ctx, appliedPlan.ID))(t).ID))(t)
	if raw := must(os.ReadFile(extra))(t); string(raw) != "new work" {
		t.Fatalf("restore lost local script: %q", raw)
	}
	noErr(t, s.SetUpdateMode(ctx, inst.ID, "manual"))
	s.UpdateDue(ctx, time.Now().Add(48*time.Hour), func(context.Context, string) (Installation, error) {
		t.Fatal("manual subscription updated automatically")
		return Installation{}, nil
	})
	otherSrc := src
	otherSrc.URL += "-other"
	pOther := previewPack(t, s, otherSrc, PackageInfo{ID: "review", Name: "Review"},
		[]Resource{{ID: "base", Kind: "skill", Path: "base"}}, map[string][]byte{"base/SKILL.md": []byte(skills.DefaultContent("base", "X"))})
	if _, err := s.Plan(ctx, PlanRequest{PreviewID: pOther.ID, CandidateID: pOther.Candidates[0].ID, Resources: []string{"base"}, InstallationID: inst.ID}); !errors.Is(err, ErrSourceChanged) {
		t.Fatalf("expected ErrSourceChanged: %v", err)
	}
}

func TestMarketProxyCacheOfflineAndValidation(t *testing.T) {
	ctx := context.Background()
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connects.Add(1)
		http.Error(w, "offline", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	for _, k := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Setenv(k, proxy.URL)
	}
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	mProxy := NewMarket(t.TempDir())
	mProxy.client.Timeout = 5 * time.Second
	if _, err := mProxy.Catalog(ctx, CatalogURL, true); err == nil || connects.Load() != 1 {
		t.Fatalf("proxy bypassed: connects=%d err=%v", connects.Load(), err)
	}

	cat := Catalog{SchemaVersion: 1, Entries: []MarketEntry{{
		ID: "writing", Name: map[string]string{"en-US": "Writing"}, Description: map[string]string{"en-US": "Skill"},
		Author: "Author", Format: "skill", Kinds: []string{"skill"}, Tags: []string{"writing"}, UpdatedAt: "2026-09-24",
		Discovery: "github_topic", Source: Source{Kind: "github", URL: "https://github.com/author/skills", Ref: "main"},
	}}}
	m, body, calls, fail := NewMarket(t.TempDir()), string(jsonBytes(t, cat)), 0, false
	m.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if fail {
			return nil, errors.New("offline")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if first := must(m.Catalog(ctx, CatalogURL, false))(t); len(first.Entries) != 1 || calls != 1 {
		t.Fatalf("first fetch: %+v", first)
	}
	if _, err := m.Catalog(ctx, CatalogURL, false); err != nil || calls != 1 {
		t.Fatal("fresh cache refetched")
	}
	fail = true
	if stale := must(m.Catalog(ctx, CatalogURL, true))(t); !stale.Stale || len(stale.Entries) != 1 {
		t.Fatalf("offline fallback failed: %+v", stale)
	}
	fail, body = false, `{"schema_version":2,"entries":[]}`
	if bad := must(m.Catalog(ctx, CatalogURL, true))(t); !bad.Stale || len(bad.Entries) != 1 {
		t.Fatalf("invalid refresh replaced cache: %+v", bad)
	}
	dup := cat
	dup.Entries = append(slices.Clone(cat.Entries), cat.Entries[0])
	if validateCatalog(dup) == nil {
		t.Fatal("duplicate entry accepted")
	}
	for _, s := range []Source{{Kind: "github", URL: "https://user:pass@github.com/a/b"}, {Kind: "https_zip", URL: "http://example.com/a.zip"}, {Kind: "command", URL: "https://example.com"}} {
		if validateSource(s) == nil {
			t.Fatalf("invalid source accepted: %+v", s)
		}
	}
}
