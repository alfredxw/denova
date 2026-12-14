package resourceexchange

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"denova/config"
	"denova/internal/book/character"
	"denova/internal/book/lore"
	"denova/internal/revisionfile"
)

func buildTestCardPNG(t *testing.T, cardJSON []byte) []byte {
	t.Helper()
	data := testPNG(t)
	chunk := append([]byte("tEXtchara\x00"), []byte(base64.StdEncoding.EncodeToString(cardJSON))...)
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(chunk)-4))
	out := append([]byte{}, data[:len(data)-12]...)
	out = append(out, length[:]...)
	out = append(out, chunk...)
	binary.BigEndian.PutUint32(length[:], crc32.ChecksumIEEE(chunk))
	out = append(out, length[:]...)
	return append(out, data[len(data)-12:]...)
}

func TestCharacterCardConversionAndCustomCategories(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	card := buildTestCardPNG(t, []byte(`{"spec":"chara_card_v2","data":{"name":"Explorer","description":"A careful explorer.","first_mes":"You arrive.","alternate_greetings":["Welcome back."],"character_book":{"entries":[{"keys":["Harbor"],"comment":"Harbor","content":"A quiet harbor.","enabled":true}]}}}`))
	preview, err := s.Preview(ctx, Source{Kind: "file", Filename: "explorer.png"}, card)
	if err != nil || preview.Character == nil || preview.Character.OpeningPresetCount != 2 {
		t.Fatalf("card preview: %+v %v", preview.Character, err)
	}
	bookID, ws := addTestBook(t, s, "card")
	var sel []string
	for _, r := range preview.Candidates[0].Resources {
		sel = append(sel, r.ID)
	}
	mustPlanApply(t, s, PlanRequest{PreviewID: preview.ID, CandidateID: preview.Candidates[0].ID, ProjectID: bookID, Resources: sel})
	items, _ := lore.NewStore(ws).ListAll()
	if len(items) != preview.Character.ItemCount {
		t.Fatalf("items: %+v", items)
	}
	if coverBytes, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(coverPath))); err != nil || !bytes.Equal(coverBytes, card) {
		t.Fatalf("book cover mismatch: %v", err)
	}

	// Custom classification and deleted categories are preserved without re-invoking classifier.
	book2, ws2 := addTestBook(t, s, "custom-card")
	store2 := lore.NewStore(ws2)
	cats, _ := store2.MutateCategory(lore.CategoryMutation{Op: "create", Name: "Abilities"})
	customID := cats[len(cats)-1].ID
	cats, _ = store2.MutateCategory(lore.CategoryMutation{Op: "delete", ID: "location", DestinationID: "world"})
	calls := 0
	p2, err := s.PreviewCharacter(ctx, Source{Kind: "file", Filename: "e.json"}, []byte(`{"spec":"chara_card_v2","data":{"name":"Explorer","description":"Desc","character_book":{"entries":[{"comment":"Ascension","content":"Flight.","enabled":true},{"comment":"Location: Harbor","content":"Harbor.","enabled":true}]}}}`), character.ImportOptions{
		ClassificationMode: lore.ClassificationModeSemantic,
		ClassifyLore: func(in []lore.ClassificationInput) ([]lore.ClassificationSuggestion, error) {
			calls++
			return []lore.ClassificationSuggestion{{ID: in[0].ID, Type: customID, Confidence: lore.ClassificationConfidenceHigh}}, nil
		},
	}, cats)
	if err != nil {
		t.Fatal(err)
	}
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

	planCard := func(t *testing.T, s *Service, pid string, items []map[string]any, override bool) Plan {
		t.Helper()
		m := Manifest{Format: "denova.resource-pack", SchemaVersion: 1, Package: PackageInfo{ID: "card", Name: "Card"}, Resources: []Resource{{ID: "lore", Kind: "lore.collection", Path: "lore.json"}}}
		p, err := s.previewFiles(ctx, Source{Kind: "file", Filename: "c.zip"}, map[string][]byte{
			"denova-pack.json": jsonBytes(t, m), "lore.json": jsonBytes(t, map[string]any{"version": 1, "items": items}),
		})
		if err != nil {
			t.Fatal(err)
		}
		plan, err := s.Plan(ctx, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"lore"}, ProjectID: pid, OverrideByDetail: override})
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	confirm := func(s *Service, held Plan, choices map[string]string) (Plan, error) {
		return s.Plan(ctx, PlanRequest{
			PreviewID: held.PreviewID, CandidateID: held.CandidateID, Resources: []string{"lore"},
			ProjectID: held.Installation.ProjectID, OverrideByDetail: true,
			ConfirmReview: &ConfirmReview{Duplicates: held.ImportDuplicates, Choices: choices},
		})
	}

	// Suggestion directions + pending review blocks Apply + DiscardPlan idempotency.
	s := testService(t)
	pid, dir := addTestBook(t, s, "rev")
	store := lore.NewStore(dir)
	_, _ = store.Create(lore.ItemInput{ID: "alpha", Name: "Alpha", Type: "character", Content: "Short"})
	_, _ = store.Create(lore.ItemInput{ID: "beta", Name: "Beta", Type: "character", Content: "Rich local description", DetailFields: 5})
	incoming := []map[string]any{
		{"id": "alpha", "name": "Alpha", "type": "character", "content": "Detailed incoming Alpha", "detail_fields": 5},
		{"id": "beta", "name": "Beta", "type": "character", "content": "Brief", "detail_fields": 1},
	}
	held := planCard(t, s, pid, incoming, true)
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
	if empty, err := confirm(s, held, nil); err != nil || len(empty.ImportUnreviewed) != 2 {
		t.Fatalf("empty choices did not stay unreviewed: %+v %v", empty, err)
	}
	// Mixed override/keep confirmation + concurrent edit CAS check.
	confirmed, err := confirm(s, held, map[string]string{"Alpha": "override", "Beta": "keep"})
	if err != nil || len(confirmed.ImportOverrides) != 1 || len(confirmed.ImportSkipped) != 1 {
		t.Fatalf("confirmed: %+v %v", confirmed, err)
	}
	_, _ = store.Update("alpha", lore.ItemInput{ID: "alpha", Name: "Alpha", Type: "character", Content: "Concurrent edit"})
	var conflict *revisionfile.ConflictError
	if _, err := s.Apply(ctx, confirmed.ID); !errors.As(err, &conflict) {
		t.Fatalf("expected revision conflict, got %v", err)
	}
	// Stale confirm detects edited & deleted local entries.
	if stale, err := confirm(s, held, map[string]string{"Alpha": "override", "Beta": "keep"}); err != nil || len(stale.ImportChanged) != 1 {
		t.Fatalf("edited entry not reported changed: %+v %v", stale, err)
	}
	_ = store.Delete("alpha")
	if del, err := confirm(s, held, map[string]string{"Alpha": "override", "Beta": "keep"}); err != nil || len(del.ImportChanged) != 1 {
		t.Fatalf("deleted entry not reported changed: %+v %v", del, err)
	}
	// Fresh confirm applies cleanly and DiscardPlan is idempotent.
	held2 := planCard(t, s, pid, incoming, true)
	okPlan, err := confirm(s, held2, map[string]string{"Beta": "override"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, okPlan.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ReadAny("beta"); got.Content != "Brief" {
		t.Fatalf("confirmed override not applied: %+v", got)
	}
	if err := s.DiscardPlan(held.ID); err != nil || s.DiscardPlan(held.ID) != nil {
		t.Fatalf("DiscardPlan idempotency failed")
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
		Resources: []Resource{
			{ID: "lore", Kind: "lore.collection", Path: "lore.json", Assets: []string{"assets/bg.png"}},
			{ID: "style", Kind: "preset.narrative", Path: "style.json"},
		},
		GameDefaults: &PackageGameDefaults{NarrativeStyleID: "style", DefaultBackground: &PackageDefaultBackground{ResourceID: "lore", ItemID: "scene", AssetPath: "assets/bg.png"}},
	}
	files := map[string][]byte{
		"denova-pack.json": jsonBytes(t, manifest),
		"assets/bg.png":    testPNG(t),
		"style.json":       []byte(`{"name":"Pkg style","slots":[{"id":"system","name":"Narrative","target":"system","enabled":true,"content":"Tell."}]}`),
		"lore.json":        []byte(`{"version":1,"items":[{"id":"scene","enabled":true,"type":"world","name":"Moonlit Scene","content":"Setting","materials":{"entries":[{"asset_path":"assets/bg.png","name":"BG"}]}}]}`),
	}
	p, err := s.previewFiles(ctx, Source{Kind: "file", Filename: "d.zip"}, files)
	if err != nil {
		t.Fatal(err)
	}
	req := PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"lore", "style"}, ProjectID: pid}
	_, inst := mustPlanApply(t, s, req)
	if raw, _ := os.ReadFile(cfgPath); !bytes.Equal(raw, before) {
		t.Fatal("ordinary import modified project settings")
	}
	// Adopt only default_background, preserving explicit empty narrative_style_id.
	req.InstallationID, req.GameDefaultsFields = inst.ID, []string{"default_background"}
	plan, inst := mustPlanApply(t, s, req)
	if plan.GameDefaultsBefore.NarrativeStyleID == nil || plan.GameDefaultsApplied.NarrativeStyleID != nil {
		t.Fatal("adoption did not preserve explicit narrative choice")
	}
	if saved, err := config.ReadSettingsFile(cfgPath); err != nil || saved.Theme != "dark" || !reflect.DeepEqual(saved.GameCreationDefaults.DefaultBackground, inst.GameDefaults.DefaultBackground) {
		t.Fatalf("adopted settings mismatch: %+v %v", saved, err)
	}
	// Concurrent edit on config.toml is rejected by CAS; automatic update cannot adopt defaults.
	if _, err := s.Plan(ctx, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"style"}, ProjectID: pid, GameDefaultsFields: []string{"narrative_style_id"}, automatic: true}); err == nil {
		t.Fatal("automatic update adopted defaults")
	}
	// Background conflict defers unavailable default until resolved.
	store := lore.NewStore(ws)
	_, _ = store.Update("moonlit_scene", lore.ItemInput{Name: "Moonlit Scene", Content: "My local edit"})
	files["lore.json"] = bytes.ReplaceAll(files["lore.json"], []byte("Setting"), []byte("Upstream edit"))
	p2, _ := s.previewFiles(ctx, p.Source, files)
	req.PreviewID, req.GameDefaultsFields = p2.ID, []string{"default_background", "narrative_style_id"}
	defPlan, err := s.Plan(ctx, req)
	if err != nil || !reflect.DeepEqual(defPlan.GameDefaultsUnavailable, []string{"default_background"}) {
		t.Fatalf("expected unavailable default_background: %+v %v", defPlan.GameDefaultsUnavailable, err)
	}
	if _, err := s.Apply(ctx, defPlan.ID); err == nil {
		t.Fatal("applied plan with unavailable defaults")
	}
	req.Resolutions = map[string]map[string]string{"lore": {"scene": "remote"}}
	_, _ = mustPlanApply(t, s, req)
	// Export roundtrip preserves recommendation identity.
	refs := []LocalRef{inst.Bindings[0].Local, inst.Bindings[1].Local}
	rawExp, err := s.Export(ctx, ExportRequest{InstallationID: inst.ID, Package: inst.Package, Resources: refs})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := testService(t).Preview(ctx, Source{Kind: "file", Filename: "rt.zip"}, rawExp)
	if err != nil || rt.Candidates[0].GameDefaults == nil || rt.Candidates[0].GameDefaults.DefaultBackground.ItemID != "scene" {
		t.Fatalf("export lost game defaults: %+v %v", rt.Candidates[0].GameDefaults, err)
	}
	// Invalid reference rejection.
	pDir, _ := s.previewPath(p.ID)
	bad := p.Candidates[0]
	bad.GameDefaults = &PackageGameDefaults{NarrativeStyleID: "lore"}
	if err := validatePackageGameDefaults(pDir, bad); err == nil {
		t.Fatal("accepted mismatched game default kind")
	}
}
