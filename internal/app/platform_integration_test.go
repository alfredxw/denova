package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"denova/config"
	platformapp "denova/internal/app/platform"
	apptask "denova/internal/app/task"
	booklore "denova/internal/book/lore"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/platform"
	"denova/internal/project"
	"denova/internal/style"
)

type platformTestStoryHost struct {
	*platformapp.Stories
	app *App
}

func newPlatformStateTestHost(t *testing.T) (platformTestStoryHost, platform.Scope, *interactive.Store, project.Layout) {
	t.Helper()
	root := t.TempDir()
	ws := filepath.Join(root, "projects", "book")
	mustOK(t, os.MkdirAll(ws, 0o700))
	registry := project.NewRegistry(root)
	rec := must(registry.Add(ws, project.TypeBook, "Story"))(t)
	layout := must(registry.EnsureStore(rec))(t)
	store := interactive.NewStore(ws)
	t.Cleanup(func() { _ = store.Close() })
	story := must(store.CreateStory(interactive.CreateStoryRequest{Title: "Story", Origin: "Premise"}))(t)
	a := &App{projectRegistry: registry, workspace: ws, cfg: &config.Config{ProjectID: rec.ID, NovaDir: root}, interactive: store}
	return platformTestStoryHost{Stories: platformapp.NewStories(appHost{a}), app: a},
		platform.Scope{ProjectID: rec.ID, StoryID: story.ID, InstanceID: "test-inst"}, store, layout
}

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	mustOK(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	return buf.Bytes()
}

func readZIPMap(t *testing.T, data []byte) map[string]string {
	t.Helper()
	ar := must(zip.NewReader(bytes.NewReader(data), int64(len(data))))(t)
	out := make(map[string]string, len(ar.File))
	for _, f := range ar.File {
		rc := must(f.Open())(t)
		b := must(io.ReadAll(rc))(t)
		_ = rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

func TestPlatformResourcesLibraryImageOptionsAndBackups(t *testing.T) {
	ctx, root, raster := t.Context(), t.TempDir(), testPNGBytes(t)
	type providerReq struct {
		Model, Prompt string
		N             int    `json:"n"`
		Size          string `json:"size"`
		OutputFormat  string `json:"output_format"`
	}
	var calls atomic.Int32
	requests := make(chan providerReq, 12)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in providerReq
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/v1/images/generations" || r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Errorf("unexpected provider call: %s", r.URL.Path)
		}
		requests <- in
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"b64_json": base64.StdEncoding.EncodeToString(raster), "revised_prompt": "Quiet station"}}})
	}))
	defer provider.Close()
	mustOK(t, config.WriteSettingsFile(config.UserConfigPath(root), config.Settings{
		ImageAPIEndpoints: []config.ImageAPIEndpointSettings{
			{ID: "openai", Provider: config.ImageProviderOpenAI, Protocol: config.ImageProtocolOpenAI, APIKey: "test-secret", BaseURL: provider.URL + "/v1"},
			{ID: "ark", Provider: config.ImageProviderVolcengine, Protocol: config.ImageProtocolArk, APIKey: "test-secret", BaseURL: provider.URL + "/v1"},
			{ID: "xai", Provider: config.ImageProviderXAI, Protocol: config.ImageProtocolXAI, APIKey: "test-secret", BaseURL: provider.URL + "/v1"},
		},
		ImageAPIProfiles: []config.ImageAPIProfileSettings{
			{ID: "illustrator", EndpointID: "openai", Model: "test-image-model"},
			{ID: "ark", EndpointID: "ark", Model: "test-ark-image", DefaultResolution: "2K", DefaultOutputFormat: "png"},
			{ID: "xai", EndpointID: "xai", Model: "test-xai-image"},
		},
	}))
	application := must(New(ctx, &config.Config{DenovaDir: root, OpenAIModel: "test-text-model"}))(t)
	t.Cleanup(application.Close)
	var projects []project.Record
	for _, name := range []string{"first", "second"} {
		dir := filepath.Join(root, "projects", name)
		mustWriteFile(t, filepath.Join(dir, "assets", "portrait.png"), raster)
		rec := must(application.projectRegistry.Add(dir, project.TypeGeneral, name))(t)
		_ = must(application.projectRegistry.EnsureStore(rec))(t)
		projects = append(projects, rec)
		_ = must(booklore.NewStore(dir).Create(booklore.ItemInput{ID: name, Name: name, Type: "character", Content: "The " + name, Image: &booklore.Image{ImagePath: "assets/portrait.png"}}))(t)
	}
	host := platformapp.NewResources(appHost{application})
	if models, err := host.ImageModels(ctx, projects[1].ID); err != nil || len(models) != 3 || models[0] != (platform.ImageModel{ID: "illustrator", Name: "test-image-model", ImageInput: true}) {
		t.Fatalf("scoped image models: %#v %v", models, err)
	}
	if items, err := host.LibraryItems(ctx, projects[1].ID); err != nil || len(items) != 1 || items[0].Image == nil || items[0].Image.Path != "assets/portrait.png" {
		t.Fatalf("scoped library: %#v %v", items, err)
	}
	if data, err := host.ReadAsset(ctx, projects[1].ID, "assets/portrait.png"); err != nil || !bytes.Equal(data, raster) {
		t.Fatalf("read asset: %v", err)
	}
	if _, err := host.ReadAsset(ctx, projects[1].ID, "../first/assets/portrait.png"); err == nil {
		t.Fatal("cross-project traversal succeeded")
	}
	if _, err := host.LibraryItems(ctx, "unknown-project"); err == nil {
		t.Fatal("unknown project succeeded")
	}
	if gen, err := host.GenerateImage(ctx, projects[1].ID, "illustrator", platform.ImageRequest{CommandID: "s1", ModelSlot: "art", Prompt: "A quiet station"}); err != nil || !bytes.Equal(gen.Data, raster) || gen.RevisedPrompt != "Quiet station" {
		t.Fatalf("generate image: %#v %v", gen, err)
	}
	<-requests
	for _, tc := range []struct{ size, res, fmt, wantSize, wantFmt string }{
		{"", "", "", "2K", "png"},
		{"", "4K", "webp", "4K", "webp"},
		{"", " 1K ", " JPG ", "1K", "jpeg"},
		{"1536x1024", "4K", "png", "1536x1024", "png"},
	} {
		_ = must(host.GenerateImage(ctx, projects[1].ID, "ark", platform.ImageRequest{Prompt: "Portrait", Size: tc.size, Resolution: tc.res, OutputFormat: tc.fmt}))(t)
		if got := <-requests; got.Size != tc.wantSize || got.OutputFormat != tc.wantFmt {
			t.Fatalf("options = %+v, want %q/%q", got, tc.wantSize, tc.wantFmt)
		}
	}
	beforeCalls := calls.Load()
	for _, bad := range []struct{ profile, res, fmt, want string }{
		{"ark", "", "gif", "unsupported image format"},
		{"xai", "4K", "", "resolution must be 1k or 2k"},
	} {
		if _, err := host.GenerateImage(ctx, projects[1].ID, bad.profile, platform.ImageRequest{Prompt: "Portrait", Resolution: bad.res, OutputFormat: bad.fmt}); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Fatalf("invalid option accepted: %v", err)
		}
	}
	if calls.Load() != beforeCalls {
		t.Fatal("invalid image option reached provider")
	}
	input := platform.LibraryWrite{Item: platform.LibraryItem{ID: "avg-scholar", Name: "Scholar", Type: "character", Enabled: true, Content: "Original", Tags: []string{"avg"}}, SourceName: "Work", SourceID: "w1"}
	first := must(host.WriteLibraryItem(ctx, projects[0].ID, input))(t)
	if replayed, err := host.WriteLibraryItem(ctx, projects[0].ID, input); err != nil || replayed.UpdatedAt != first.UpdatedAt {
		t.Fatalf("identical write did not replay: %+v %v", replayed, err)
	}
	input.Item.Content = "Revised"
	if _, err := host.WriteLibraryItem(ctx, projects[0].ID, input); err == nil {
		t.Fatal("overwrite without revision succeeded")
	}
	input.BaseRevision = first.UpdatedAt
	if updated, err := host.WriteLibraryItem(ctx, projects[0].ID, input); err != nil || updated.UpdatedAt == first.UpdatedAt || updated.Content != "Revised" {
		t.Fatalf("revisioned update failed: %+v %v", updated, err)
	}
	_, layout, _ := application.projectRegistry.Resolve(projects[0].ID, true)
	entries := must(os.ReadDir(filepath.Join(layout.StoreRoot, "backups", "extension-library")))(t)
	if len(entries) != 1 {
		t.Fatalf("backup missing: %v", entries)
	}
	var prev booklore.Item
	if err := json.Unmarshal(must(os.ReadFile(filepath.Join(layout.StoreRoot, "backups", "extension-library", entries[0].Name())))(t), &prev); err != nil || prev.Content != "Original" || prev.Provenance.SourceRecordID != "w1" {
		t.Fatalf("backup corrupted: %+v %v", prev, err)
	}
	input.Item.Content = "Stale"
	if _, err := host.WriteLibraryItem(ctx, projects[0].ID, input); err == nil {
		t.Fatal("stale write succeeded")
	}
}

func TestPlatformStoryLifecycleBindingUpgradeCommandsAndScene(t *testing.T) {
	ctx := t.Context()
	host, scope, store, layout := newPlatformStateTestHost(t)
	turn := must(store.AppendTurn(scope.StoryID, interactive.AppendTurnRequest{
		BranchID: "main", User: "Open door", Narrative: "Visible text", Thinking: "Private thinking",
		ModelContextMessages: []interactive.ModelContextMessage{{Role: "system", Content: "Private instructions"}},
	}))(t)
	manager := platform.New(host.app.cfg.DataDir(), host.app.projectRegistry)
	manager.ConfigureStories(host.Stories)
	defer manager.Close(ctx)
	src := t.TempDir()
	for name, content := range map[string]string{"index.html": "<p>View</p>", "en.json": `{"writer":"Writer"}`, "zh.json": `{"writer":"作者"}`} {
		mustWriteFile(t, filepath.Join(src, name), []byte(content))
	}
	installGame := func(version string) (platform.Candidate, platform.Release) {
		raw := fmt.Sprintf(`{"manifestVersion":1,"id":"test.managed","version":%q,"apiMajor":1,"minHostVersion":"0.6.0","name":{"en-US":"Managed","zh-CN":"托管"},"locales":{"en-US":"en.json","zh-CN":"zh.json"},"permissions":{"required":["stories.read","stories.write"],"optional":[]},"modelSlots":[{"id":"writer","titleKey":"writer","kind":"text","required":false}],"views":[{"id":"stage","source":{"kind":"static","path":"index.html"}}],"game":{"viewId":"stage","storage":{"kind":"story","saveFormat":"test-v1"},"story":{"modelSlot":"writer"}}}`, version)
		mustWriteFile(t, filepath.Join(src, "denova.game.json"), []byte(raw))
		cand := must(manager.PreviewDirectory(platform.Game, src))(t)
		return cand, must(manager.Install(cand.ID, cand.Manifest.Permissions.Required))(t)
	}
	_, v1 := installGame("1.0.0")
	req := platform.CreateInstance{GameID: v1.Manifest.ID, ReleaseID: v1.Ref.ReleaseID, Title: "Journey", ProjectID: scope.ProjectID, StoryID: scope.StoryID, Setup: map[string]any{}, Models: map[string]string{}}
	inst := must(manager.CreateInstance(req))(t)
	if inst.StoryID != scope.StoryID {
		t.Fatalf("bind instance: %+v", inst)
	}
	if _, err := manager.CreateInstance(req); err == nil {
		t.Fatal("duplicate binding accepted")
	}
	if opened, err := manager.OpenInstance(ctx, inst.ID, platform.OpenOptions{ParentOrigin: "http://127.0.0.1"}); err != nil || opened.Context.Scope.StoryID != scope.StoryID {
		t.Fatalf("open instance: %+v %v", opened, err)
	}
	snap := must(host.Snapshot(ctx, platform.Scope{ProjectID: scope.ProjectID, StoryID: scope.StoryID, InstanceID: inst.ID}))(t)
	encoded, _ := json.Marshal(snap)
	if len(snap.Turns) != 1 || snap.Turns[0].ID != turn.ID || strings.Contains(string(encoded), "Private") {
		t.Fatalf("unsafe snapshot: %s", encoded)
	}
	mustWriteFile(t, filepath.Join(layout.StoreRoot, "extensions", inst.GameID, scope.StoryID, "data-resources", "cg.png"), []byte("img"))
	cand2, v2 := installGame("1.1.0")
	if upgraded, err := manager.UpgradeInstance(ctx, inst.ID, v2.Ref.ReleaseID, nil); err != nil || upgraded.ID != inst.ID || upgraded.ReleaseID != v2.Ref.ReleaseID {
		t.Fatalf("upgrade failed: %+v %v", upgraded, err)
	}
	preview, _ := manager.PreparePreview(cand2.ID, cand2.Manifest.Permissions.Required)
	prevReq := req
	prevReq.ReleaseID = preview.Ref.ReleaseID
	if _, err := manager.CreateInstance(prevReq); err == nil {
		t.Fatal("preview adopted existing story")
	}
	var exported bytes.Buffer
	mustOK(t, manager.ExportInstance(ctx, inst.ID, &exported))
	if files := readZIPMap(t, exported.Bytes()); files["assets/data-resources/cg.png"] != "img" || !strings.Contains(files["story.jsonl"], "extension_record") {
		t.Fatalf("incomplete export: %v", files)
	}
	if backup, err := manager.RemoveInstance(ctx, inst.ID); err != nil || backup == "" {
		t.Fatalf("remove: %q %v", backup, err)
	}
	if items, _ := host.Instances(ctx); len(items) != 0 {
		t.Fatalf("removed binding still listed: %+v", items)
	}
	req.ReleaseID = v2.Ref.ReleaseID
	if restored, err := manager.CreateInstance(req); err != nil || restored.ID != inst.ID {
		t.Fatalf("reattach failed: %+v %v", restored, err)
	}
	task, _ := apptask.NewDeferred(nil)
	task.RejectStart(context.Canceled)
	regenID, _ := host.app.resolveInteractiveStart(InteractiveAgentStartRequest{CommandID: "platform-test-inst-regen", StoryID: scope.StoryID, BranchID: "main", Message: "Open door", RegenerateFromTurnID: turn.ID})
	_ = host.app.interactiveStarts.Remember(apptask.StartRecord{Identity: regenID.startIdentity(), Task: task})
	_ = must(host.Command(ctx, scope, platform.StoryCommand{Kind: platform.StoryRegenerate, CommandID: "regen", TurnID: turn.ID}))(t)
	intent, _ := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{CommandID: "p", OperationID: "op", Cycle: 1}, "main", "Enter")
	inEv, _ := store.CommitPlayerInput(scope.StoryID, intent)
	inter, _ := store.MarkTurnInterrupted(scope.StoryID, "main", inEv.Event.ID, "Enter", "Partial", "cancelled")
	resID, _ := host.app.resolveInteractiveStart(InteractiveAgentStartRequest{CommandID: "platform-test-inst-resume", StoryID: scope.StoryID, BranchID: "main", Message: "Continue.", ResumeInterruptionID: inter.ID})
	_ = host.app.interactiveStarts.Remember(apptask.StartRecord{Identity: resID.startIdentity(), Task: task})
	_ = must(host.Command(ctx, scope, platform.StoryCommand{Kind: platform.StoryResume, CommandID: "resume", InterruptionID: inter.ID}))(t)
	for _, kind := range []platform.StoryCommandKind{platform.StoryResume, platform.StoryRegenerate} {
		var pErr *platform.Error
		if _, err := host.Command(ctx, scope, platform.StoryCommand{Kind: kind, CommandID: "bad"}); !errors.As(err, &pErr) || pErr.Code != "INVALID_ARGUMENT" {
			t.Fatalf("missing id %s err = %v", kind, err)
		}
	}
	otherScope := scope
	otherScope.ProjectID = "other"
	if _, err := host.Command(ctx, otherScope, platform.StoryCommand{Kind: platform.StoryAdvance, CommandID: "x", Message: "Go"}); err == nil {
		t.Fatal("cross-project command succeeded")
	}
}

func TestPlatformStoryConfigurationStateSceneAndPortablePresets(t *testing.T) {
	ctx := t.Context()
	host, scope, store, _ := newPlatformStateTestHost(t)
	before, _ := host.Snapshot(ctx, scope)
	validActor := platform.StoryInitialActor{ID: "沈清霜", Name: "沈清霜", TemplateID: "important_character"}
	for i, bad := range []platform.StoryConfiguration{
		{ModuleRefs: &platform.StoryModuleRefs{ActorStateID: "missing"}},
		{PlanningTemplateID: "missing"},
		{StateSchemaMode: "unknown"},
		{InitialActors: []platform.StoryInitialActor{validActor, validActor}},
		{InitialActors: []platform.StoryInitialActor{{ID: "bad.id", Name: "Bad", TemplateID: "important_character"}}},
		{InitialActors: []platform.StoryInitialActor{{ID: "沈清霜", Name: "沈清霜", TemplateID: "important_character", State: map[string]any{"invented": 9}}}},
		{StateSchemaMode: "generate", InitialActors: []platform.StoryInitialActor{validActor}},
	} {
		if _, err := host.Configure(ctx, scope, bad); err == nil {
			t.Fatalf("invalid config %d accepted", i)
		}
	}
	afterBad, _ := host.Snapshot(ctx, scope)
	b1, _ := json.Marshal(before)
	b2, _ := json.Marshal(afterBad)
	if string(b1) != string(b2) {
		t.Fatal("rejected config mutated story")
	}
	actorFavor := func(state map[string]any) any {
		return state["actors"].(map[string]any)["沈清霜"].(map[string]any)["state"].(map[string]any)["对主角好感度"]
	}
	cfgInput := platform.StoryConfiguration{
		Origin: "Cultivation", ModuleRefs: &platform.StoryModuleRefs{ActorStateID: interactive.ActorStateXiuxianID},
		Protagonist: &platform.StoryProtagonist{Mode: "custom", Name: "Player", Profile: "Cultivator"}, StateSchemaMode: "fixed_template",
		InitialActors: []platform.StoryInitialActor{{ID: "沈清霜", Name: "沈清霜", TemplateID: "important_character", State: map[string]any{"对主角好感度": float64(7)}}},
	}
	if snap, err := host.Configure(ctx, scope, cfgInput); err != nil || snap.StateSchema == nil || actorFavor(snap.State) != float64(7) {
		t.Fatalf("configure failed: %+v %v", snap, err)
	}
	presets := must(host.Presets(ctx, scope))(t)
	kinds := map[string]bool{}
	for _, p := range presets {
		kinds[p.Kind] = true
	}
	if encodedPresets, _ := json.Marshal(presets); len(kinds) != 6 || strings.Contains(string(encodedPresets), host.app.cfg.DataDir()) {
		t.Fatalf("presets invalid or leaked paths: kinds=%v", kinds)
	}
	first, _, err := store.AppendTurnWithState(scope.StoryID, interactive.AppendTurnWithStateRequest{
		BranchID: "main", Narrative: "Promise", Thinking: "PRIVATE_THINK",
		ActorOps: []interactive.ActorStateOp{{Op: "set", ActorID: "沈清霜", FieldID: "对主角好感度", Value: float64(12), Reason: "Kept", SourceKind: "turn_result", SourceID: "p1"}},
	})
	mustOK(t, err)
	if _, err := host.Configure(ctx, scope, cfgInput); err == nil {
		t.Fatal("post-turn configure accepted")
	}
	if tuned, err := host.Tune(ctx, scope, platform.StoryPacing{ReplyTargetChars: 2000}); err != nil || tuned.Configuration.ReplyTargetChars != 2000 {
		t.Fatalf("tune failed: %+v %v", tuned, err)
	}
	if _, err := host.Tune(ctx, scope, platform.StoryPacing{}); err == nil {
		t.Fatal("invalid pacing accepted")
	}
	second, _, _ := store.AppendTurnWithState(scope.StoryID, interactive.AppendTurnWithStateRequest{
		BranchID: "main", Narrative: "Later", ActorOps: []interactive.ActorStateOp{{Op: "set", ActorID: "沈清霜", FieldID: "对主角好感度", Value: float64(25)}},
	})
	if past, err := host.State(ctx, scope, first.ID); err != nil || actorFavor(past.State) != float64(12) {
		t.Fatalf("historical state wrong: %+v %v", past, err)
	}
	branch, _ := store.CreateBranch(scope.StoryID, interactive.CreateBranchRequest{ParentEventID: first.ID, Title: "Alt"})
	branchScope := scope
	branchScope.BranchID = branch.ID
	if _, err := host.State(ctx, branchScope, second.ID); err == nil {
		t.Fatal("sibling turn leaked across branch")
	}
	_ = store.RewindToTurnParent(scope.StoryID, interactive.RewindTurnRequest{BranchID: "main", TurnID: second.ID})
	_, _, _ = store.AppendTurnWithState(scope.StoryID, interactive.AppendTurnWithStateRequest{BranchID: "main", Narrative: "Replacement"})
	mainScope := scope
	mainScope.BranchID = "main"
	scene, err := host.Scene(ctx, mainScope, second.ID, second.ID)
	sceneJSON, _ := json.Marshal(scene)
	if err != nil || scene.Turn.ID != second.ID || scene.PreviousTurn == nil || strings.Contains(string(sceneJSON), "PRIVATE_") {
		t.Fatalf("scene projection failed: %s %v", sceneJSON, err)
	}
	var pErr *platform.Error
	if _, err := host.Scene(ctx, mainScope, second.ID, "wrong"); !errors.As(err, &pErr) || pErr.Code != "DOCUMENT_CONFLICT" {
		t.Fatalf("wrong revision err = %v", err)
	}
	recipient, rScope, rStore, _ := newPlatformStateTestHost(t)
	refStyle, _ := style.NewLibrary(host.app.cfg.DataDir()).Create(style.WriteRequest{Name: "Quiet", Content: "Restrained dialogue."})
	_, _ = teller.NewLibrary(host.app.cfg.DataDir()).Create(teller.Definition{ID: "p-nar", Name: "PNar", StyleRefs: []string{refStyle.DisplayPath}, Slots: []teller.PromptSlot{{ID: "s", Name: "S", Target: "system", Enabled: true, Content: "Keep continuity."}}})
	presets, _ = host.Presets(ctx, scope)
	imported := map[string]bool{}
	for _, p := range presets {
		if p.Kind == "state" || p.Kind == "rules" || imported[p.Kind] || (p.Kind == "narrative" && p.ID != "p-nar") {
			continue
		}
		imported[p.Kind] = true
		raw, _ := json.Marshal(p.Content)
		in := platform.StoryPresetImport{Kind: p.Kind, Name: p.Name, Description: p.Description, Content: raw}
		a, err := host.ImportPreset(ctx, scope, in)
		b, err2 := recipient.ImportPreset(ctx, rScope, in)
		if err != nil || err2 != nil || !strings.HasPrefix(a.ID, "imported-") || a.ID != b.ID {
			t.Fatalf("import %s failed: %+v %+v %v %v", p.Kind, a, b, err, err2)
		}
		if p.Kind == "planning" {
			lib := interactive.NewGamePlanningTemplateLibrary(host.app.cfg.DataDir())
			nat, _ := lib.Get(a.ID)
			nat.Name = "Edited"
			_, _ = lib.Update(nat.ID, nat, nat.Revision)
			if _, err := host.ImportPreset(ctx, scope, in); err == nil {
				t.Fatal("locally edited preset overwritten")
			}
		}
	}
	if len(imported) != 4 {
		t.Fatalf("imported kinds = %v", imported)
	}
	for _, bad := range []platform.StoryPresetImport{
		{Kind: "state", Name: "X", Content: json.RawMessage(`{}`)},
		{Kind: "image", Name: "X", Content: json.RawMessage(`{"prompt":"x","path":"secret"}`)},
		{Kind: "narrative", Name: "X", Content: json.RawMessage(`{"styleRefs":["styles/local.md"]}`)},
		{Kind: "planning", Name: "X", Content: json.RawMessage(`null`)},
	} {
		if _, err := host.ImportPreset(ctx, scope, bad); err == nil {
			t.Fatalf("unsafe import accepted: %+v", bad)
		}
	}
	sys, _ := interactive.NewActorStateLibrary(recipient.app.cfg.DataDir()).Get(interactive.ActorStateXiuxianID)
	stateRaw, _ := json.Marshal(sys.ActorState)
	rules := interactive.DefaultRuleSystemModule().TRPGSystem
	rules.RuleTemplates[0].StateBindings = []interactive.RuleStateBinding{{ID: "rel", ActorTemplateID: "important_character", Modifiers: []interactive.RuleStateBindingModifier{{Source: "actor", FieldID: "对主角好感度", Effect: "advantage", Scale: 0.1}}}}
	ruleRaw, _ := json.Marshal(rules)
	if frozen, err := recipient.Configure(ctx, rScope, platform.StoryConfiguration{Origin: "Portable", StatePreset: stateRaw, RulePreset: ruleRaw}); err != nil || frozen.Configuration.ModuleRefs.RuleSystemDisabled {
		t.Fatalf("portable rules configure: %+v %v", frozen, err)
	}
	if natSnap, _ := rStore.Snapshot(rScope.StoryID, ""); natSnap.ActorStateSchema.TRPGSystem.RuleTemplates[0].StateBindings[0].Modifiers[0].FieldID != "对主角好感度" {
		t.Fatal("frozen rules lost binding")
	}
	emptyRules, err := recipient.Configure(ctx, rScope, platform.StoryConfiguration{Origin: "Portable", StatePreset: stateRaw, RulePreset: json.RawMessage(`{"rule_templates":[]}`)})
	if err != nil || !emptyRules.Configuration.ModuleRefs.RuleSystemDisabled {
		t.Fatalf("empty rule snapshot resurrected defaults: %+v %v", emptyRules.Configuration, err)
	}
	if _, err := recipient.Configure(ctx, rScope, platform.StoryConfiguration{Origin: "P", StatePreset: stateRaw, RulePreset: ruleRaw, ModuleRefs: &platform.StoryModuleRefs{RuleSystemDisabled: true}}); err == nil {
		t.Fatal("nonempty rule snapshot enabled disabled rules")
	}
	if !reflect.DeepEqual(emptyRules.Configuration.Origin, "Portable") {
		t.Fatal("origin mismatch")
	}
}
