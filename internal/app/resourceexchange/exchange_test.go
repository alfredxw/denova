package resourceexchange

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"denova/internal/agents/skills"
	"denova/internal/app/resourcecatalog"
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

func testService(t *testing.T) *Service {
	t.Helper()
	root := t.TempDir()
	reg := project.NewRegistry(root)
	return New(root, reg, resourcecatalog.NewService(root, skillSource{root}), platform.New(root, reg))
}

func addTestBook(t *testing.T, s *Service, name string) (string, string) {
	t.Helper()
	dir := filepath.Join(s.root, "projects", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec, err := s.registry.Add(dir, project.TypeBook, name)
	if err != nil {
		t.Fatal(err)
	}
	return rec.ID, dir
}

func testPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func jsonBytes(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mustPlanApply(t *testing.T, s *Service, req PlanRequest) (Plan, Installation) {
	t.Helper()
	ctx := context.Background()
	plan, err := s.Plan(ctx, req)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	inst, err := s.Apply(ctx, plan.ID)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return plan, inst
}

func previewFixture(t *testing.T, s *Service) (Preview, PackagePreview) {
	t.Helper()
	manifest := Manifest{
		Format: "denova.resource-pack", SchemaVersion: 1,
		Package: PackageInfo{ID: "mixed", Name: "Mixed"},
		Resources: []Resource{
			{ID: "image", Kind: "preset.image", Path: "image.json"},
			{ID: "skill", Kind: "skill", Path: "skill", Requires: []string{"image"}},
		},
	}
	files := map[string][]byte{
		"denova-pack.json": jsonBytes(t, manifest),
		"image.json":       []byte(`{"name":"Fixture","description":"Image","prompt":"Draw a tree"}`),
		"skill/SKILL.md":   []byte("---\nname: fixture\ndescription: A fixture\n---\nRun the fixture.\n"),
	}
	p, err := s.previewFiles(context.Background(), Source{Kind: "file", Filename: "fixture.zip"}, files)
	if err != nil {
		t.Fatal(err)
	}
	return p, p.Candidates[0]
}

func TestMixedInstallRestartExportBackupRestoreAndCAS(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	preview, cand := previewFixture(t, s)
	plan, err := s.Plan(ctx, PlanRequest{PreviewID: preview.ID, CandidateID: cand.ID, Resources: []string{"skill"}})
	if err != nil || len(plan.Items) != 2 {
		t.Fatalf("plan: %+v %v", plan.Items, err)
	}
	// Reload service before applying persisted plan and verify idempotent retry.
	s = New(s.root, s.registry, s.catalog, platform.New(s.root, s.registry))
	installed, err := s.Apply(ctx, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.Apply(ctx, plan.ID); err != nil || again.ID != installed.ID {
		t.Fatalf("retry: %v", err)
	}
	imgIdx := slices.IndexFunc(installed.Bindings, func(b Binding) bool { return b.Local.Kind == "preset.image" })
	if def, err := s.catalog.ImagePreset(installed.Bindings[imgIdx].Local.ID); err != nil || len(def.Slots) != 1 || def.Slots[0].Content != "Draw a tree" {
		t.Fatalf("image: %#v %v", def, err)
	}
	if doc, err := s.catalog.SkillDocument(ctx, resourcecatalog.GlobalSkills(), skills.ScopeUser, "fixture"); err != nil || !strings.Contains(doc.Content, "Run the fixture") {
		t.Fatalf("skill: %#v %v", doc, err)
	}
	// Export definition, frozen snapshot, and roundtrip re-import.
	refs := []LocalRef{installed.Bindings[0].Local, installed.Bindings[1].Local}
	expReq := ExportRequest{InstallationID: installed.ID, Package: installed.Package, Resources: refs}
	def, err := s.SaveExportDefinition(ctx, ExportDefinition{ExportRequest: expReq})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveExportDefinition(ctx, ExportDefinition{ExportRequest: expReq}); !errors.Is(err, revisionfile.ErrRevisionConflict) {
		t.Fatalf("expected revision conflict: %v", err)
	}
	exported, err := s.PrepareExport(ctx, expReq)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.ReadExport(ctx, exported.ID)
	if err != nil {
		t.Fatal(err)
	}
	skillFile := filepath.Join(s.root, "skills", "fixture", "SKILL.md")
	beforeSkill, _ := os.ReadFile(skillFile)
	// Backup list, download ZIP, edit protection, and atomic restore.
	if backups, err := s.Backups(ctx, installed.ID); err != nil || len(backups) != 1 {
		t.Fatalf("backups: %+v %v", backups, err)
	}
	if bZip, err := s.DownloadBackup(ctx, plan.ID); err != nil {
		t.Fatal(err)
	} else if _, err := platform.ArchiveFiles(bZip); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(skillFile, []byte("local draft"), 0o600)
	// Frozen export bytes must remain unchanged after local edit.
	if afterExp, err := s.ReadExport(ctx, exported.ID); err != nil || !bytes.Equal(raw, afterExp) {
		t.Fatal("frozen export changed after local edit")
	}
	if _, err := s.PlanRestore(ctx, plan.ID); !errors.Is(err, ErrLocalModified) {
		t.Fatalf("expected ErrLocalModified on restore: %v", err)
	}
	_ = os.WriteFile(skillFile, beforeSkill, 0o600)
	restore, err := s.PlanRestore(ctx, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, restore.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(skillFile); !os.IsNotExist(err) {
		t.Fatalf("restore did not remove skill: %v", err)
	}
	if items, err := s.Installations(ctx); err != nil || len(items) != 0 {
		t.Fatalf("restore did not clear installation: %+v %v", items, err)
	}
	if err := s.DeleteExportDefinition(ctx, def.Package.ID, def.Revision); err != nil {
		t.Fatal(err)
	}
	// Concurrent write invalidates whole batch on CAS.
	third := testService(t)
	p, c := previewFixture(t, third)
	stale, err := third.Plan(ctx, PlanRequest{PreviewID: p.ID, CandidateID: c.ID, Resources: []string{"skill"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = writeFiles(third.root, map[string][]byte{"skills/fixture/SKILL.md": []byte("local draft")})
	if _, err := third.Apply(ctx, stale.ID); err == nil {
		t.Fatal("stale plan committed")
	}
	if rows, err := third.Installations(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("partial installation: %v %v", rows, err)
	}
}

func TestStagingRecoveryAndRelocation(t *testing.T) {
	writeInterrupted := func(root string, target FileTarget, old, next []byte) string {
		id := uuid.NewString()
		ap := backupArchivePath(target)
		m := backupManifest{
			Backup:  Backup{ID: id, State: "committed", Files: 1},
			Entries: []backupFileEntry{{Target: target, Expected: revisionfile.Revision(old), AfterRev: revisionfile.Revision(next), Existed: true, ArchivePath: ap}},
		}
		z, err := archiveBytes(map[string][]byte{"backup.json": jsonBytes(t, m.Backup), "restore.json": jsonBytes(t, m), ap: old})
		if err != nil {
			t.Fatal(err)
		}
		if err := writeFiles(root, map[string][]byte{"resource-exchange/backups/" + id + ".zip": z, "resource-exchange/staging/" + id + ".json": []byte(`{"id":"` + id + `"}`)}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	parent := t.TempDir()
	root := filepath.Join(parent, "old")
	target := FileTarget{Path: "styles/fixture.md"}
	if err := writeFiles(root, map[string][]byte{target.Path: []byte("after")}); err != nil {
		t.Fatal(err)
	}
	writeInterrupted(root, target, []byte("before"), []byte("after"))
	moved := filepath.Join(parent, "new")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := Recover(moved, nil); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(moved, target.Path)); err != nil || string(raw) != "before" {
		t.Fatalf("recover after relocation: %q %v", raw, err)
	}
	// External edits must not be overwritten during recovery.
	extRoot := t.TempDir()
	if err := writeFiles(extRoot, map[string][]byte{"fixture.json": []byte("external")}); err != nil {
		t.Fatal(err)
	}
	writeInterrupted(extRoot, FileTarget{Path: "fixture.json"}, []byte("before"), []byte("after"))
	if err := Recover(extRoot, nil); err == nil {
		t.Fatal("external edit overwritten")
	}
	// Corrupt historical backup zip does not block recovery when staging is empty.
	histRoot := t.TempDir()
	id := uuid.NewString()
	if err := commitFiles(context.Background(), histRoot, nil, id, uuid.NewString(), []fileChange{{Target: FileTarget{Path: "a.json"}, Expected: revisionfile.MissingRevision, After: []byte("ok")}}); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(histRoot, "resource-exchange", "backups", id+".zip"), []byte("corrupt"), 0o600)
	if err := Recover(histRoot, nil); err != nil {
		t.Fatalf("history read during recovery: %v", err)
	}
}

func TestExtensionBatchAndPresetDependencyRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	files := map[string][]byte{"skill/SKILL.md": []byte("---\nname: mixed-extension\ndescription: Mixed\n---\nUse extension.\n")}
	for _, fixture := range []string{"runtime", "tool"} {
		part, err := readFiles(filepath.Join("..", "..", "platform", "testdata", fixture))
		if err != nil {
			t.Fatal(err)
		}
		for name, raw := range part {
			files["plugin/"+name] = raw
		}
	}
	manifest := Manifest{
		Format: "denova.resource-pack", SchemaVersion: 1,
		Package:   PackageInfo{ID: "extension-bundle", Name: "Extension bundle"},
		Resources: []Resource{{ID: "plugin", Kind: "extension.plugin", Path: "plugin"}, {ID: "skill", Kind: "skill", Path: "skill", Requires: []string{"plugin"}}},
	}
	files["denova-pack.json"] = jsonBytes(t, manifest)
	preview, err := s.previewFiles(ctx, Source{Kind: "file", Filename: "bundle.zip"}, files)
	if err != nil {
		t.Fatal(err)
	}
	req := PlanRequest{PreviewID: preview.ID, CandidateID: preview.Candidates[0].ID, Resources: []string{"skill"}}
	denied, err := s.Plan(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, denied.ID); err == nil {
		t.Fatal("missing consent accepted")
	}
	req.Grants = map[string][]string{"plugin": preview.Candidates[0].Resources[0].Extension.Manifest.Permissions.Required}
	_, inst := mustPlanApply(t, s, req)
	plugins, _ := s.platform.List(platform.Plugin)
	if len(plugins) != 1 || plugins[0].CurrentRelease != preview.Candidates[0].Resources[0].Extension.Digest {
		t.Fatalf("plugin install mismatch: %+v", plugins)
	}
	rawExt, err := s.Export(ctx, ExportRequest{Native: true, Resources: []LocalRef{inst.Bindings[0].Local}})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Preview(ctx, Source{Kind: "file", Filename: "plugin.zip"}, rawExt)
	if err != nil {
		t.Fatal(err)
	}
	refPlan, _ := mustPlanApply(t, s, PlanRequest{PreviewID: again.ID, CandidateID: again.Candidates[0].ID, Resources: []string{"extension"}})
	if refPlan.Items[0].Action != "reference" {
		t.Fatalf("expected reference action, got %+v", refPlan.Items[0])
	}

	// Preset export with typed dependencies and identity remapping.
	styleRef, err := style.NewLibrary(s.root).Create(style.WriteRequest{Name: "Portable style", Filename: "source-style", Content: "Concrete details."})
	if err != nil {
		t.Fatal(err)
	}
	narr, err := s.catalog.CreateTeller(teller.Definition{Name: "Portable narrative", StyleRefs: []string{styleRef.Path}, Slots: []teller.PromptSlot{{ID: "system", Name: "System", Target: "system", Enabled: true, Content: "Tell the story."}}})
	if err != nil {
		t.Fatal(err)
	}
	presetRefs := []LocalRef{
		{Kind: "preset.narrative", Scope: "global", ID: narr.ID},
		{Kind: "preset.image", Scope: "global", ID: imagepreset.DefaultID},
		{Kind: "preset.game_planning", Scope: "global", ID: interactive.DefaultGamePlanningTemplateID},
		{Kind: "preset.events", Scope: "global", ID: interactive.DefaultEventPackageID},
		{Kind: "preset.rules", Scope: "global", ID: interactive.DefaultRuleSystemID},
		{Kind: "preset.actor_state", Scope: "global", ID: interactive.DefaultActorStateModuleID},
	}
	rawPresets, err := s.Export(ctx, ExportRequest{Package: PackageInfo{ID: "all-presets", Name: "All presets"}, Resources: presetRefs})
	if err != nil {
		t.Fatal(err)
	}
	next := testService(t)
	p2, err := next.Preview(ctx, Source{Kind: "file", Filename: "all-presets.zip"}, rawPresets)
	if err != nil {
		t.Fatal(err)
	}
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
	if got, err := next.catalog.Teller(narrID); err != nil || styleID == "" || !slices.Equal(got.StyleRefs, []string{style.StoragePath(styleID)}) || got.ID == narr.ID {
		t.Fatalf("dependency remapping failed: %+v style=%q err=%v", got, styleID, err)
	}
}

func TestSharedImportMetadataAndExportVisibility(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	// PackageInfo metadata roundtrip.
	info := PackageInfo{
		ID: "localized", Name: "中文资源包", Description: "创作素材", Author: "Author", Version: "1.0.0", Locale: "zh-CN",
		Usage: "导入后选用", Compatibility: "需要图像模型", Tags: []string{"writing"}, Cover: "https://example.com/cover.png", UpdatedAt: "2026-09-29",
		Translations: map[string]PackageTranslation{"en-US": {Name: "Creative kit", Description: "Writing resources"}},
	}
	m := Manifest{Format: "denova.resource-pack", SchemaVersion: 1, Package: info, Resources: []Resource{
		{ID: "skill", Kind: "skill", Path: "skill"},
		{ID: "image", Kind: "preset.image", Path: "image.json"},
		{ID: "lore", Kind: "lore.collection", Path: "lore.json"},
	}}
	p, err := s.previewFiles(ctx, Source{Kind: "file", Filename: "shared.zip"}, map[string][]byte{
		"denova-pack.json": jsonBytes(t, m),
		"skill/SKILL.md":   []byte(skills.DefaultContent("shared", "Original")),
		"image.json":       []byte(`{"name":"Shared image","prompt":"Draw"}`),
		"lore.json":        []byte(`{"version":1,"items":[{"id":"hero","name":"Hero","type":"character","content":"A hero"}]}`),
	})
	if err != nil || !reflect.DeepEqual(p.Candidates[0].Package, info) {
		t.Fatalf("preview metadata: %v", err)
	}
	b1, _ := addTestBook(t, s, "first")
	b2, _ := addTestBook(t, s, "second")
	_, inst1 := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"skill", "image", "lore"}, ProjectID: b1})
	// Default second import reuses shared skill + preset and keeps project lore isolated.
	plan2, inst2 := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"skill", "image", "lore"}, ProjectID: b2})
	if plan2.Items[0].Action != "reference" || inst1.Bindings[0].Local != inst2.Bindings[0].Local || inst1.Bindings[2].Local == inst2.Bindings[2].Local {
		t.Fatalf("shared reuse failed: %+v", inst2.Bindings)
	}
	// Explicit copy allocates portable renamed Skills (including max-length/CJK).
	for i, name := range []string{"shared", strings.Repeat("a", 64), strings.Repeat("界", 64)} {
		b3, _ := addTestBook(t, s, fmt.Sprintf("copy-%d", i))
		cp, _ := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, ProjectID: b3, Resources: []string{"skill"}, Names: map[string]string{"skill": name}, SharedResources: "copy"})
		if err := skills.ValidateName(cp.Items[0].Local.ID); err != nil {
			t.Fatal(err)
		}
	}
	// ExportResources hides unmodified builtin presets and builtin skills.
	s2 := testService(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	bookID, ws := addTestBook(t, s2, "exp")
	dirs := skills.NewDirectories(t.TempDir(), s2.root, ws)
	s2.catalog = resourcecatalog.NewService(s2.root, staticSkillDirs(dirs))
	for _, d := range dirs {
		n := string(d.Scope) + "-skill"
		_ = writeFiles(filepath.Join(d.Path, n), map[string][]byte{skills.SkillFileName: []byte(skills.DefaultContent(n, "Fixture"))})
	}
	resList, err := s2.ExportResources(ctx, bookID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range resList {
		if strings.HasPrefix(r.Local.Kind, "preset.") || (r.Local.Kind == "skill" && r.Local.Scope == "builtin") {
			t.Fatalf("builtin leaked into ExportResources: %+v", r)
		}
	}
	builtin, _ := s2.catalog.ImagePreset(imagepreset.DefaultID)
	builtin.Name = "Edited builtin"
	if _, err := s2.catalog.UpdateImagePreset(builtin.ID, builtin, builtin.Revision); err != nil {
		t.Fatal(err)
	}
	resList, _ = s2.ExportResources(ctx, bookID)
	if !slices.ContainsFunc(resList, func(r ExportResource) bool { return r.Local.Kind == "preset.image" && r.Local.ID == builtin.ID }) {
		t.Fatal("overridden builtin preset missing from ExportResources")
	}
}
