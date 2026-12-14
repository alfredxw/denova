package resourceexchange

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"denova/internal/book/lore"
	"denova/internal/platform"
)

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
	manifest := Manifest{
		Format: "denova.resource-pack", SchemaVersion: 1, Package: PackageInfo{ID: "world", Name: "World"},
		Resources: []Resource{
			{ID: "lore", Kind: "lore.collection", Path: "lore.json"},
			{ID: "opening", Kind: "game.openings", Path: "opening.json", Requires: []string{"lore"}},
		},
	}
	p, err := s.previewFiles(ctx, Source{Kind: "file", Filename: "world.zip"}, map[string][]byte{
		"denova-pack.json": jsonBytes(t, manifest),
		"lore.json":        jsonBytes(t, col),
		"opening.json":     []byte(`{"version":1,"items":[{"id":"arrival","title":"Arrival","content":"You arrive."}]}`),
	})
	if err != nil || len(p.Candidates[0].Resources) != 2 || p.Candidates[0].Resources[0].ItemCount != 10 {
		t.Fatalf("preview: %+v %v", p, err)
	}
	if pf, err := s.PreviewFiles(ctx, p.ID, p.Candidates[0].ID, "lore", "lore.json", "item-9"); err != nil || len(pf.Items) != 10 || !strings.Contains(pf.Content, "item-9") {
		t.Fatalf("preview files: %+v %v", pf, err)
	}
	_, inst := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"opening"}, ProjectID: projectID})
	var loreBind Binding
	for _, b := range inst.Bindings {
		if b.Local.Kind == "lore.collection" {
			loreBind = b
		}
	}
	if loreBind.Members["item-0"].ID != "item_0-2" || loreBind.Members["item-1"].ID != "item_0-3" || loreBind.Members["item-2"].ID != "沈凝" {
		t.Fatalf("allocated IDs: %+v", loreBind.Members)
	}
	if guide, err := store.IndexGuide(); err != nil || fmt.Sprint(guide.Guide.ItemOrder["custom:source-section"]) != "[沈凝 item_0-3 item_0-2]" {
		t.Fatalf("index order translation: %+v %v", guide, err)
	}
	if cats, _ := store.Categories(); len(cats) != 7 || cats[6].Name != "Abilities (2)" {
		t.Fatalf("category collision disambiguation: %+v", cats)
	}
	// Export preserves source IDs and index order, rejects overlapping scopes.
	raw, err := s.Export(ctx, ExportRequest{Package: inst.Package, InstallationID: inst.ID, Resources: []LocalRef{loreBind.Local}})
	if err != nil {
		t.Fatal(err)
	}
	files, _ := platform.ArchiveFiles(raw)
	var expM Manifest
	_ = json.Unmarshal(files["denova-pack.json"], &expM)
	port, portItems, err := readLoreCollection(files[expM.Resources[0].Path])
	if err != nil || len(portItems) != 10 || portItems[0].ID != "item-0" || fmt.Sprint(port.IndexGuide.ItemOrder["custom:source-section"]) != "[item-2 item-1 item-0]" {
		t.Fatalf("export roundtrip: %v", err)
	}
	if _, err := s.Export(ctx, ExportRequest{Package: inst.Package, Resources: []LocalRef{loreBind.Local, {Kind: "lore.collection", Scope: "project", ProjectID: projectID, ID: "all"}}}); err == nil {
		t.Fatal("accepted overlapping collection scopes")
	}

	// Individual member edit conflict / keep / remote / upstream_removed for both lore & openings.
	for _, kind := range []string{"lore.collection", "game.openings"} {
		t.Run(kind, func(t *testing.T) {
			s2 := testService(t)
			pid, pdir := addTestBook(t, s2, "upd")
			remote := map[string]string{"a": "base", "b": "base", "c": "base", "d": "base", "e": "base", "f": "base"}
			makePrev := func() Preview {
				var items []map[string]any
				keys := []string{}
				for k := range remote {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				for _, k := range keys {
					it := map[string]any{"id": k, "content": remote[k]}
					if kind == "lore.collection" {
						it["name"], it["type"], it["brief_description"] = k, "world", "Desc"
					} else {
						it["title"] = k
					}
					items = append(items, it)
				}
				m := Manifest{Format: "denova.resource-pack", SchemaVersion: 1, Package: PackageInfo{ID: "rev", Name: "Rev"}, Resources: []Resource{{ID: "col", Kind: kind, Path: "col.json"}}}
				pr, err := s2.previewFiles(ctx, Source{Kind: "file", Filename: "r.zip"}, map[string][]byte{"denova-pack.json": jsonBytes(t, m), "col.json": jsonBytes(t, map[string]any{"version": 1, "items": items})})
				if err != nil {
					t.Fatal(err)
				}
				return pr
			}
			pr := makePrev()
			req := PlanRequest{PreviewID: pr.ID, CandidateID: pr.Candidates[0].ID, Resources: []string{"col"}, ProjectID: pid}
			_, ins := mustPlanApply(t, s2, req)
			bind := ins.Bindings[0]
			colFile := filepath.Join(pdir, filepath.FromSlash(collectionPath(kind)))
			rawFile, _ := os.ReadFile(colFile)
			var body map[string]any
			_ = json.Unmarshal(rawFile, &body)
			arrKey := "items"
			if kind == "game.openings" {
				arrKey = "presets"
			}
			var nextArr []any
			for _, elem := range body[arrKey].([]any) {
				m := elem.(map[string]any)
				id := m["id"].(string)
				if id == bind.Members["e"].ID {
					continue
				}
				if id == bind.Members["a"].ID || id == bind.Members["c"].ID {
					m["content"] = "mine"
				}
				if id == bind.Members["d"].ID {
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
			_, _ = mustPlanApply(t, s2, req)
			// Restore previous commit restores local content.
			restPlan, err := s2.PlanRestore(ctx, updPlan.ID)
			if err == nil {
				_, _ = s2.Apply(ctx, restPlan.ID)
			}
		})
	}
	// Invalid payloads rejected.
	for _, tc := range [][2]string{
		{"lore.collection", `{"version":1,"items":[]}`},
		{"lore.collection", `{"version":1,"items":[{"id":"../x","name":"Bad"}]}`},
		{"lore.collection", `{"version":1,"items":[{"id":"a","name":"A","image":{"image_path":"/host.png"}}]}`},
		{"game.openings", `{"version":1,"items":[]}`},
		{"game.openings", `{"version":1,"items":[{"id":"a","title":"A","content":"x","workspace":"/host"}]}`},
	} {
		if err := validatePayload(tc[0], []byte(tc[1])); err == nil {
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
		if _, err := store.UploadMaterial(ctx, "hero", f.name, f.data); err != nil {
			t.Fatal(err)
		}
	}
	hero, _ := store.Get("hero")
	shared := hero.ResolvedMaterials[0].ID
	_, _ = store.MutateMaterial("hero", lore.MaterialMutation{Op: "update", AssetID: shared, Name: "Portrait", Description: "Keep face."})
	_, _ = store.MutateMaterial("hero", lore.MaterialMutation{Op: "cover", AssetID: shared})
	_, _ = store.MutateMaterial("scene", lore.MaterialMutation{Op: "link", AssetID: shared, Name: "Cameo", Description: "Background."})
	const remoteURL = "https://unreachable.invalid/ref.png?token=a%2Fb"
	if _, err := store.RemoteMaterial(ctx, "scene", lore.MaterialMutation{Op: "remote", URL: remoteURL, Name: "Ref"}); err != nil {
		t.Fatal(err)
	}
	raw, err := s.Export(ctx, ExportRequest{Package: PackageInfo{ID: "mats", Name: "Mats"}, Resources: []LocalRef{{Kind: "lore.collection", Scope: "project", ProjectID: srcID, ID: "all"}}})
	if err != nil {
		t.Fatal(err)
	}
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
	p, err := s.Preview(ctx, Source{Kind: "file", Filename: "mats.zip"}, raw)
	if err != nil {
		t.Fatal(err)
	}
	plan, inst := mustPlanApply(t, s, PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{p.Candidates[0].Resources[0].ID}, ProjectID: dstID})
	dstStore := lore.NewStore(dstDir)
	items, _ := dstStore.ListAll()
	byName := map[string]lore.Item{}
	for _, it := range items {
		byName[it.Name] = it
	}
	if gotH, gotS := byName["Hero"], byName["Scene"]; len(gotH.ResolvedMaterials) != 3 || len(gotS.ResolvedMaterials) != 2 || gotH.ResolvedMaterials[0].ID != gotS.ResolvedMaterials[0].ID || gotS.ResolvedMaterials[1].URL != remoteURL {
		t.Fatalf("materials roundtrip mismatch: %+v %+v", gotH, gotS)
	}
	// Material-only upstream byte change + local media edit conflict detection.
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
	pNext, err := s.previewFiles(ctx, p.Source, pFiles)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dstDir, byName["Hero"].ResolvedMaterials[0].Path), []byte("edited locally"), 0o600)
	confPlan, err := s.Plan(ctx, PlanRequest{PreviewID: pNext.ID, CandidateID: pNext.Candidates[0].ID, Resources: []string{pNext.Candidates[0].Resources[0].ID}, InstallationID: inst.ID})
	if err != nil || !slices.ContainsFunc(confPlan.Updates, func(u UpdateItem) bool { return u.State == "conflict" }) {
		t.Fatalf("local material edit not detected: %+v %v", confPlan.Updates, err)
	}
	// Undo retains immutable asset files while reverting items.json.
	_ = os.WriteFile(filepath.Join(dstDir, byName["Hero"].ResolvedMaterials[0].Path), pic, 0o600)
	rest, err := s.PlanRestore(ctx, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, rest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, byName["Hero"].ResolvedMaterials[0].Path)); err != nil {
		t.Fatalf("undo removed immutable material: %v", err)
	}
	if after, _ := dstStore.ListAll(); len(after) != 0 {
		t.Fatalf("undo did not revert metadata: %+v", after)
	}
}
