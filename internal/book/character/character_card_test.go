package character

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"denova/internal/book/lore"
)

func TestParseAndPreviewTavernCards(t *testing.T) {
	jsonCard, err := parseTavernCharacterCard("linqing.json", []byte(`{"spec":"chara_card_v2","data":{"name":"林青","description":"剑修","character_book":{"entries":[{"keys":["宗门"],"comment":"出身","content":"青岚宗内门弟子","enabled":true}]}}}`))
	if err != nil || jsonCard.Name != "林青" || jsonCard.entryCount() != 1 {
		t.Fatalf("unexpected json card: %#v err=%v", jsonCard, err)
	}
	pngCard, err := parseTavernCharacterCard("xumian.png", makeTestPNGTextChunk("chara", base64.StdEncoding.EncodeToString([]byte(`{"name":"许眠","description":"医生"}`))))
	if err != nil || pngCard.Name != "许眠" || pngCard.Description != "医生" {
		t.Fatalf("unexpected png card: %#v err=%v", pngCard, err)
	}

	conflictPNG := append([]byte{}, pngSignature...)
	conflictPNG = appendPNGChunk(conflictPNG, "tEXt", append([]byte("chara\x00"), []byte(base64.StdEncoding.EncodeToString([]byte(`{"name":"旧数据"}`)))...))
	conflictPNG = appendPNGChunk(conflictPNG, "tEXt", append([]byte("ccv3\x00"), []byte(base64.StdEncoding.EncodeToString([]byte(`{"name":"新数据"}`)))...))
	conflictPNG = appendPNGChunk(conflictPNG, "IEND", nil)
	preview, err := PreviewTavernCard("conflict.png", conflictPNG)
	if err != nil || preview.Name != "新数据" || !slices.Contains(preview.Compatibility.Warnings, "ccv3_conflict") {
		t.Fatalf("expected ccv3 precedence + conflict warning: %#v err=%v", preview, err)
	}

	compat, err := PreviewTavernCard("card.json", []byte(`{"data":{"name":"谢眠","first_mes":"开场","alternate_greetings":["备用"],"extensions":{"foo":"bar"},"character_book":{"entries":[{"comment":"关闭","content":"暂不启用","enabled":false}]}}}`))
	if err != nil || compat.OpeningPresetCount != 2 || compat.WillImportCover ||
		!slices.Contains(compat.Compatibility.Capabilities, "narrative_openings") ||
		!slices.Contains(compat.Compatibility.Capabilities, "disabled_lore") ||
		!slices.Contains(compat.Compatibility.DiscardedExtensions, "unknown") {
		t.Fatalf("unexpected compatibility preview: %#v err=%v", compat, err)
	}
}

func TestImportTavernCardLoreDuplicatesCoverOpeningsAndBudget(t *testing.T) {
	ws := t.TempDir()
	svc, store := NewService(ws), lore.NewStore(ws)
	if _, err := store.Create(lore.ItemInput{Type: "world", Name: "秘密", Importance: "important", Content: "既有资料"}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.ImportTavernCard("liuyun.json", []byte(`{"spec":"chara_card_v2","data":{"name":"柳云","description":"负责整理情报","character_book":{"entries":[{"keys":["暗线"],"comment":"秘密","content":"知道城主府暗线","enabled":true},{"keys":["密道"],"comment":"秘密","content":"知道城主府密道","enabled":true}]}}}`))
	if err != nil || res.TargetPath != lore.ItemsRelativePath || res.EntryCount != 2 || res.ItemCount != 3 {
		t.Fatalf("unexpected duplicate import result: %#v err=%v", res, err)
	}
	all, _ := store.ListAll()
	byID := map[string]lore.Item{}
	for _, item := range all {
		byID[item.ID] = item
	}
	for _, id := range []string{"柳云", "秘密", "秘密-2", "秘密-3"} {
		if _, ok := byID[id]; !ok {
			t.Fatalf("missing lore id %s in %#v", id, byID)
		}
	}
	if strings.Contains(byID["柳云"].BriefDescription, "负责整理情报") || !strings.Contains(byID["柳云"].BriefDescription, "角色「柳云」") {
		t.Fatalf("brief should be search hint, not excerpt: %#v", byID["柳云"])
	}

	pngWS := t.TempDir()
	pngPayload := base64.StdEncoding.EncodeToString([]byte(`{"spec":"chara_card_v2","data":{"name":"枫江月","description":"清冷的生物女老师，会称呼 {{user}}。","first_mes":"主开场：枫江月站在讲台前。","alternate_greetings":["备用开场一","备用开场二"],"character_book":{"entries":[{"keys":["实验室"],"comment":"场景","content":"实验室里有显微镜","enabled":true},{"keys":["隐藏"],"comment":"禁用场景","content":"这条暂不启用","enabled":false}]},"extensions":{"depth_prompt":{"prompt":"runtime"}}}}`))
	pngBytes := makeTestPNGTextChunk("chara", pngPayload)
	pngRes, err := NewService(pngWS).ImportTavernCard("feng.png", pngBytes, ImportOptions{UserCharacterName: "韩澈"})
	if err != nil || pngRes.CoverPath != tavernCardCoverPath || pngRes.OpeningPresetPath != interactiveOpeningPresetPath || pngRes.OpeningPresetCount != 3 || !pngRes.UserPlaceholderFound || pngRes.UserCharacterName != "韩澈" {
		t.Fatalf("unexpected png import: %#v err=%v", pngRes, err)
	}
	if cover, err := os.ReadFile(filepath.Join(pngWS, filepath.FromSlash(pngRes.CoverPath))); err != nil || !bytes.Equal(cover, pngBytes) {
		t.Fatalf("cover mismatch: %v", err)
	}
	if openings, err := os.ReadFile(filepath.Join(pngWS, filepath.FromSlash(interactiveOpeningPresetPath))); err != nil || !strings.Contains(string(openings), "备用开场二") {
		t.Fatalf("opening preset missing: %v %s", err, string(openings))
	}
	enabled, _ := lore.NewStore(pngWS).List()
	allPNG, _ := lore.NewStore(pngWS).ListAll()
	if len(enabled) != 3 || len(allPNG) != 4 {
		t.Fatalf("expected 3 enabled + 1 disabled lore items, got %d / %d", len(enabled), len(allPNG))
	}

	budgetRaw := []byte(`{"data":{"name":"预算测试","description":"角色","character_book":{"entries":[{"id":1,"comment":"规则：长设定","content":` + strconv.Quote(strings.Repeat("常驻设定", 5000)) + `,"constant":true,"enabled":true}]}}}`)
	if bp, err := PreviewTavernCard("budget.json", budgetRaw); err != nil || !bp.ResidentLoreWarning || bp.ResidentLoreWarningKB != 32 {
		t.Fatalf("expected resident lore budget warning: %#v err=%v", bp, err)
	}
	if br, err := NewService(t.TempDir()).ImportTavernCard("budget.json", budgetRaw); err != nil || br.ItemCount == 0 {
		t.Fatalf("budget warning must not block import: %#v err=%v", br, err)
	}
}

func TestWorldbookSanitizationClassificationAndOpenings(t *testing.T) {
	ws := t.TempDir()
	res, err := NewService(ws).ImportTavernCard("card.json", []byte(`{"data":{"name":"归舟","description":"一名旅者","character_book":{"entries":[
		{"id":7,"comment":"地点：旧港","keys":["旧港","港口"],"secondary_keys":["雨夜","旧港"],"content":"地点：旧港\n常年下雨。<UpdateVariable>{\"weather\":\"rain\"}</UpdateVariable>","constant":true,"selective":true,"enabled":true},
		{"id":8,"comment":"远方传闻","keys":["北境"],"content":"北境正在结冰。","constant":false,"enabled":false},
		{"id":9,"comment":"MVU变量初始化","content":"<UpdateVariable>{\"hp\":100}</UpdateVariable>","constant":true,"enabled":true}
	]}}}`))
	if err != nil || res.ItemCount != 3 {
		t.Fatalf("unexpected normalized worldbook import: %#v err=%v", res, err)
	}
	store := lore.NewStore(ws)
	items, _ := store.ListAll()
	byName := map[string]lore.Item{}
	for _, it := range items {
		byName[it.Name] = it
	}
	loc, rumor := byName["地点：旧港"], byName["远方传闻"]
	if loc.Type != "location" || loc.LoadMode != lore.LoadModeResident || strings.Join(loc.Keywords, ",") != "旧港,港口,雨夜" || strings.Contains(loc.Content, "UpdateVariable") || loc.Provenance == nil || loc.Provenance.SourceRecordID != "7" {
		t.Fatalf("unexpected location item: %#v", loc)
	}
	if rumor.Enabled || rumor.LoadMode != lore.LoadModeAuto || rumor.Type != "world" {
		t.Fatalf("unexpected rumor item: %#v", rumor)
	}
	if ctx, err := store.ProgressiveContextMarkdown(); err != nil || strings.Contains(ctx, "card.json") || strings.Contains(ctx, loc.Provenance.SourceHash) {
		t.Fatalf("provenance leaked into context: %v\n%s", err, ctx)
	}
	if q, err := store.Query(lore.QueryOptions{IndexOptions: lore.IndexOptions{Keywords: []string{"旧港"}, Match: lore.IndexMatchAny}}); err != nil || len(q.Items) == 0 || strings.Join(q.Items[0].Keywords, ", ") != "旧港, 港口, 雨夜" {
		t.Fatalf("keywords missing from query: %v\n%+v", err, q)
	}

	presets := tavernCardOpeningPresets(normalizedTavernCard{
		tavernCardData: tavernCardData{
			Name:     "命定之诗",
			FirstMes: "【首页】",
			AlternateGreetings: []string{
				`<!doctype html><html><script>boot()</script></html>`,
				`<customized>选择职业</customized>`,
				`<gametxt>清晨，钟声穿过王城。</gametxt><UpdateVariable>{"day":1}</UpdateVariable><StatusPlaceHolderImpl/>`,
				`<gametxt>海风吹过码头。</gametxt><JSONPatch>[]</JSONPatch>`,
				`<gametxt>雪落在北境。</gametxt><% state.hp = 10 %>`,
			},
		},
	})
	if len(presets) != 3 {
		t.Fatalf("expected 3 sanitized openings, got %#v", presets)
	}
	for _, p := range presets {
		if strings.Contains(p.Content, "UpdateVariable") || strings.Contains(p.Content, "JSONPatch") || strings.Contains(p.Content, "<%") {
			t.Fatalf("runtime tag leaked into opening: %#v", p)
		}
	}

	semWS, called := t.TempDir(), 0
	semRes, err := NewService(semWS).ImportTavernCard("sem.json", []byte(`{"data":{"name":"归舟","description":"旅者","character_book":{"entries":[{"id":1,"comment":"地点：旧港","content":"旧港常年下雨。","enabled":true},{"id":2,"comment":"沈凝","keys":["见证者"],"content":"她负责见证公开比试。","enabled":true}]}}}`), ImportOptions{
		ClassificationMode: lore.ClassificationModeSemantic,
		ClassifyLore: func(inputs []lore.ClassificationInput) ([]lore.ClassificationSuggestion, error) {
			called++
			if len(inputs) != 1 || inputs[0].Name != "沈凝" {
				t.Fatalf("expected only uncertain entry, got %#v", inputs)
			}
			return []lore.ClassificationSuggestion{{ID: inputs[0].ID, Type: "character", Confidence: lore.ClassificationConfidenceHigh}}, nil
		},
	})
	if err != nil || called != 1 || semRes.UncertainTypeCount != 0 || semRes.ClassificationCounts["character"] != 1 {
		t.Fatalf("unexpected semantic import: called=%d res=%#v err=%v", called, semRes, err)
	}
	lowWS := t.TempDir()
	lowRes, err := NewService(lowWS).ImportTavernCard("low.json", []byte(`{"data":{"name":"归舟","description":"旅者","character_book":{"entries":[{"id":1,"comment":"沈凝","content":"也许是人物。","enabled":true}]}}}`), ImportOptions{
		ClassificationMode: lore.ClassificationModeSemantic,
		ClassifyLore: func(inputs []lore.ClassificationInput) ([]lore.ClassificationSuggestion, error) {
			return []lore.ClassificationSuggestion{{ID: inputs[0].ID, Type: "character", Confidence: lore.ClassificationConfidenceLow}}, nil
		},
	})
	if err != nil || lowRes.UncertainTypeCount != 1 {
		t.Fatalf("low-confidence suggestion must stay uncertain: %#v err=%v", lowRes, err)
	}
}

func TestImportedCardMaterialsStayIndependentAndRollback(t *testing.T) {
	ws := t.TempDir()
	svc, store := NewService(ws), lore.NewStore(ws)
	var paths []string
	for _, name := range []string{"First", "Second"} {
		data := makeTestPNGTextChunk("chara", base64.StdEncoding.EncodeToString([]byte(`{"name":"`+name+`","description":"Desc","first_mes":"Opening"}`)))
		res, err := svc.ImportTavernCard(name+".png", data)
		if err != nil {
			t.Fatal(err)
		}
		item, err := store.ReadAny(res.ItemIDs[0])
		if err != nil || item.Image == nil || item.Materials == nil || len(item.ResolvedMaterials) != 1 || item.Image.ImagePath == tavernCardCoverPath || strings.Contains(item.Content, "![") {
			t.Fatalf("invalid lore material state: %+v err=%v", item, err)
		}
		paths = append(paths, item.Image.ImagePath)
		if saved, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(item.Image.ImagePath))); err != nil || !bytes.Equal(saved, data) {
			t.Fatalf("material bytes mismatch: %v", err)
		}
	}
	if paths[0] == paths[1] {
		t.Fatal("imports must not share material file")
	}
	snapshots, err := snapshotCharacterCardImportFiles(ws)
	if err != nil {
		t.Fatal(err)
	}
	invalid := appendPNGChunk(appendPNGChunk(append([]byte{}, pngSignature...), "tEXt", append([]byte("chara\x00"), []byte(base64.StdEncoding.EncodeToString([]byte(`{"name":"Invalid","first_mes":"Changed"}`)))...)), "IEND", nil)
	if _, err := svc.ImportTavernCard("invalid.png", invalid); err == nil {
		t.Fatal("expected invalid PNG image to fail")
	}
	for _, snap := range snapshots {
		if data, err := os.ReadFile(snap.path); err != nil || !bytes.Equal(data, snap.data) {
			t.Fatalf("rollback failed for %s: %v", snap.path, err)
		}
	}
}

func makeTestPNGTextChunk(keyword, text string) []byte {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		panic(err)
	}
	data := encoded.Bytes()
	data = data[:len(data)-12]
	data = appendPNGChunk(data, "tEXt", append(append([]byte(keyword), 0), []byte(text)...))
	return appendPNGChunk(data, "IEND", nil)
}

func appendPNGChunk(dst []byte, chunkType string, chunkData []byte) []byte {
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(chunkData)))
	dst = append(dst, length[:]...)
	dst = append(dst, []byte(chunkType)...)
	dst = append(dst, chunkData...)
	return append(dst, 0, 0, 0, 0)
}
