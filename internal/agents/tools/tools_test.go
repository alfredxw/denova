package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"denova/config"
	novaskills "denova/internal/agents/skills"
	"denova/internal/agents/toolartifact"
	"denova/internal/book/lore"
	"denova/internal/book/versions"
	browserruntime "denova/internal/browser"
	"denova/internal/interactive"
	workspacefs "denova/internal/workspace/fs"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/anthropicmessages"
	"github.com/alfredxw/denova/agent/model/providers/protocols/openaichatcompletions"
	"github.com/alfredxw/denova/agent/model/providers/protocols/openairesponses"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	toolresult "github.com/alfredxw/denova/agent/tool/result"
	agentscript "github.com/alfredxw/denova/agent/tool/script"
)

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); noErr(t, err); return v }
}

func runTool(t *testing.T, tl agenttool.Tool, ctx context.Context, args string) agentschema.ToolResult {
	t.Helper()
	return must(tl.Run(ctx, args))(t)
}

func toolMap(defs []agenttool.ToolDefinition) map[string]agenttool.Tool {
	out := make(map[string]agenttool.Tool, len(defs))
	for _, d := range defs {
		info, _ := d.Tool.Info(context.Background())
		out[info.Name] = d.Tool
	}
	return out
}

type (
	stubBrowserController   struct{ actions []string }
	schemaOnlyTaskExecutor  struct{ publictools.TaskExecutor }
	schemaOnlyCommandRunner struct{ publictools.CommandRunner }
)

func (c *stubBrowserController) Open(context.Context, browserruntime.OpenRequest) (browserruntime.Result, error) {
	c.actions = append(c.actions, "open")
	return browserruntime.Result{}, nil
}
func (c *stubBrowserController) Run(context.Context, browserruntime.RunRequest) (browserruntime.Result, error) {
	c.actions = append(c.actions, "run")
	return browserruntime.Result{}, nil
}
func (c *stubBrowserController) Close(context.Context, browserruntime.CloseRequest) (browserruntime.Result, error) {
	c.actions = append(c.actions, "close")
	return browserruntime.Result{}, nil
}
func (schemaOnlyTaskExecutor) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.schema.tasks", Version: 1}
}
func (schemaOnlyCommandRunner) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.schema.shell", Version: 1}
}

func TestBuiltinSchemasExposeSameParametersAcrossProtocols(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{NovaDir: t.TempDir(), Workspace: t.TempDir(), ProjectStoreDir: t.TempDir()}
	settings := config.ResolvedAgentToolSettings{
		config.AgentToolFilesystemRead: true, config.AgentToolWorkspaceWrite: true, config.AgentToolLoreRead: true,
		config.AgentToolLoreWrite: true, config.AgentToolImageGeneration: true, config.AgentToolConfigRead: true,
		config.AgentToolConfigApply: true, config.AgentToolWebSearch: true, config.AgentToolWebFetch: true,
	}
	cat := NewCatalog(cfg, nil, RuntimeExecutables{})
	var b toolBuilder
	b.addAll(cat.Workspace(settings))
	b.add(publictools.Bash(schemaOnlyCommandRunner{}))
	b.add(publictools.Pwsh(schemaOnlyCommandRunner{}))
	b.addAll(cat.IDE()(settings))
	b.addAll(cat.WebAccess(settings))
	b.addAll(cat.InteractiveStory(InteractiveContext{
		Store: &interactive.Store{}, StoryID: "schema-test",
		SubmitStateSchemaBatch: func(context.Context, interactive.ActorStateSchemaBatch) (interactive.ActorStateSchemaBatchResult, error) {
			panic("schema")
		},
		PrepareTurn: func(context.Context, interactive.TurnCheckRequest) (interactive.RuleResolution, error) {
			panic("schema")
		},
		SelectStoryProtagonist: func(context.Context, string) (interactive.StoryProtagonist, error) { panic("schema") },
		SubmitTurnResult: func(context.Context, interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) {
			panic("schema")
		},
	})(config.ResolvedAgentToolSettings{}))
	for _, ts := range []agenttool.Toolset{publictools.Ask(), publictools.Todo(), publictools.Tasks(schemaOnlyTaskExecutor{})} {
		b.addAll(ts.PrepareTools(ctx, agenttool.ToolRequest{}))
	}
	b.add(newBrowserToolWithFactory(&stubBrowserController{}, nil, 0))
	b.add(cat.Skill(ctx, novaskills.NewBackend(nil), 65536))
	eng, _ := agentscript.NewEngine(agentscript.Config{})
	b.add(publictools.Script(publictools.ScriptConfig{Engine: eng, MaxResultBytes: 65536}))
	defs := must(b.result())(t)

	infos, expected := make([]*agentschema.ToolInfo, 0, len(defs)), make(map[string]map[string]any, len(defs))
	for _, d := range defs {
		info := must(d.Tool.Info(ctx))(t)
		raw, _ := json.Marshal(must(info.ParamsOneOf.ToJSONSchema())(t))
		var sch map[string]any
		_ = json.Unmarshal(raw, &sch)
		assertDirectSchema(t, info.Name, sch)
		infos, expected[info.Name] = append(infos, info), sch
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Name < infos[j].Name })
	responses := map[providers.ProtocolID]string{
		providers.ProtocolOpenAIChatCompletions: `{"id":"t","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`,
		providers.ProtocolOpenAIResponses:       `{"id":"t","object":"response","status":"completed","model":"t","output":[{"id":"m","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}]}`,
		providers.ProtocolAnthropicMessages:     `{"id":"t","type":"message","role":"assistant","model":"t","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`,
	}
	for _, adapter := range []providers.ProtocolAdapter{openaichatcompletions.NewAdapter(), openairesponses.NewAdapter(), anthropicmessages.NewAdapter()} {
		t.Run(string(adapter.ID()), func(t *testing.T) {
			bodies := make(chan map[string]any, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				bodies <- body
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, responses[adapter.ID()])
			}))
			defer srv.Close()
			model := must(adapter.New(ctx, providers.ModelConfig{Provider: providers.ProviderOpenAICompatible, Protocol: adapter.ID(), Model: "test", BaseURL: srv.URL, APIKey: "test", HTTPClient: srv.Client()}))(t)
			must(model.Generate(ctx, []*agentschema.Message{agentschema.UserMessage("inspect")}, agentmodel.WithTools(infos)))(t)
			wire := (<-bodies)["tools"].([]any)
			if len(wire) != len(infos) {
				t.Fatalf("wire tool count = %d, want %d", len(wire), len(infos))
			}
			for _, raw := range wire {
				m := raw.(map[string]any)
				if fn, ok := m["function"].(map[string]any); ok {
					m = fn
				}
				name := m["name"].(string)
				sch, ok := m["parameters"].(map[string]any)
				if !ok {
					sch, ok = m["input_schema"].(map[string]any)
				}
				if !ok {
					t.Fatalf("tool %s missing schema", name)
				}
				assertDirectSchema(t, name, sch)
				if !reflect.DeepEqual(sch, expected[name]) {
					t.Errorf("%s schema changed on wire", name)
				}
			}
		})
	}
}

func assertDirectSchema(t *testing.T, name string, sch map[string]any) {
	t.Helper()
	if props, ok := sch["properties"].(map[string]any); sch["type"] != "object" || !ok || len(props) == 0 {
		t.Fatalf("%s hides properties: %#v", name, sch)
	}
	var walk func(string, any)
	walk = func(path string, v any) {
		switch m := v.(type) {
		case map[string]any:
			for _, kw := range strings.Fields("oneOf anyOf allOf contains if then else") {
				if val, ok := m[kw]; ok {
					if arr, ok := val.([]any); kw == "anyOf" && ok && len(arr) == 2 {
						a, ok1 := arr[0].(map[string]any)
						b, ok2 := arr[1].(map[string]any)
						if ok1 && ok2 && len(a) == 1 && len(b) == 1 && (a["type"] == "string" || a["type"] == "object") && b["type"] == "null" {
							continue
						}
					}
					t.Errorf("%s uses conditional keyword %s", path, kw)
				}
			}
			for k, c := range m {
				walk(path+"."+k, c)
			}
		case []any:
			for _, c := range m {
				walk(path+"[]", c)
			}
		}
	}
	walk(name, sch)
}

func TestBrowserAndConfigurationCatalogContracts(t *testing.T) {
	ctx, ctrl := context.Background(), &stubBrowserController{}
	def := must(newBrowserToolWithFactory(ctrl, nil, 0))(t)
	info, _ := def.Tool.Info(ctx)
	sch, _ := info.ToJSONSchema()
	for _, p := range strings.Fields("action tab url command selector text key values expression full_page timeout_seconds all") {
		if _, ok := sch.Properties.Get(p); !ok {
			t.Errorf("browser schema missing %s", p)
		}
	}
	for _, bad := range []string{`{"action":"open"}`, `{"action":"run","tab":"main"}`, `{"action":"run","command":"observe"}`, `{"action":"close"}`, `{"action":"close","all":false}`, `{"action":"open","tab":"main","command":"observe"}`, `{"action":"run","tab":"main","command":"observe","all":true}`, `{"action":"close","all":true,"url":"https://example.com"}`} {
		if _, err := def.Tool.Run(ctx, bad); err == nil {
			t.Errorf("browser accepted invalid args: %s", bad)
		}
	}
	if len(ctrl.actions) != 0 {
		t.Fatalf("invalid browser calls reached controller: %v", ctrl.actions)
	}
	for _, good := range []string{`{"action":"open","tab":"main"}`, `{"action":"run","tab":"main","command":"observe"}`, `{"action":"close","all":true}`} {
		runTool(t, def.Tool, ctx, good)
	}
	if len(ctrl.actions) != 3 {
		t.Fatalf("valid browser calls = %v", ctrl.actions)
	}
	cat, settings := NewCatalog(&config.Config{NovaDir: t.TempDir(), Workspace: t.TempDir()}, nil, RuntimeExecutables{}), config.ResolvedAgentToolSettings{config.AgentToolConfigRead: true, config.AgentToolConfigApply: true}
	for name, f := range map[string]Factory{"general": cat.Configuration(), "ide": cat.IDE()} {
		if got := toolMap(must(f(settings))(t)); len(got) != 2 || got["config_read"] == nil || got["config_apply"] == nil {
			t.Fatalf("%s config tools = %v", name, got)
		}
	}
}

func TestInteractiveStoryToolsContracts(t *testing.T) {
	ctx, picked := context.Background(), ""
	pDefs := must(buildInteractiveStoryTools(InteractiveContext{SelectStoryProtagonist: func(_ context.Context, id string) (interactive.StoryProtagonist, error) {
		picked = id
		return interactive.StoryProtagonist{Mode: interactive.StoryProtagonistModeLore, Name: "顾岚", SourceLoreItemID: id}, nil
	}}))(t)
	if r := runTool(t, pDefs[0].Tool, ctx, `{"lore_item_id":"companion"}`); picked != "companion" || !strings.Contains(r.ModelContent, `"source_lore_item_id": "companion"`) {
		t.Fatalf("protagonist run failed: picked=%q res=%s", picked, r.ModelContent)
	}
	prepDefs := must(NewInteractiveTurn(InteractiveContext{PrepareTurn: func(context.Context, interactive.TurnCheckRequest) (interactive.RuleResolution, error) {
		return interactive.RuleResolution{
			ID: "rr_hidden", Request: interactive.TurnCheckRequest{Cost: "Patrol", Difficulty: "hard"},
			Result: interactive.RuleResult{Label: "Lock", Dice: "1d20", RollMode: "normal", Rolls: []int{20}, KeptRoll: 20, BonusTotal: 10, BaseTarget: 15, Total: 30, Target: 18, DifficultyShift: 1, Outcome: "critical_success", Result: "Opens silently."},
		}, nil
	}}))(t)
	prepInfo, _ := prepDefs[0].Tool.Info(ctx)
	prepSch, _ := prepInfo.ParamsOneOf.ToJSONSchema()
	if rule, _ := prepSch.Properties.Get("rule"); rule == nil {
		t.Fatal("missing rule schema")
	} else if _, exposed := rule.Properties.Get("modifier"); exposed {
		t.Fatal("rule.modifier exposed")
	}
	prepRes := runTool(t, prepDefs[0].Tool, ctx, `{"action":"pick","intent":"enter","challenge":"lock","cost":"patrol","state":"tools","difficulty":"hard","outcomes":{"critical_success":{"result":"a"},"success":{"result":"b"},"failure":{"result":"c"},"critical_failure":{"result":"d"}}}`)
	if !json.Valid(prepRes.Details) || !strings.Contains(prepRes.DisplayContent, `"target": 18`) || !strings.Contains(prepRes.ModelContent, `"outcome": "critical_success"`) {
		t.Fatalf("prepare result invalid: %+v", prepRes)
	}
	for _, hidden := range strings.Fields("target total rolls bonus_total difficulty_shift") {
		if strings.Contains(prepRes.ModelContent, `"`+hidden+`"`) {
			t.Fatalf("prepare model output exposed %s", hidden)
		}
	}
	var gotSub interactive.TurnSubmissionInput
	for _, hostSelected := range []bool{false, true} {
		st := must(newSubmitInteractiveTurnTool("test", func(_ context.Context, in interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) {
			gotSub = in
			return interactive.TurnSubmissionReceipt{Ready: true}, nil
		}, nil, hostSelected))(t)
		si, _ := st.Info(t.Context())
		ss, _ := si.ParamsOneOf.ToJSONSchema()
		if _, exists := ss.Properties.Get("presentation"); exists == hostSelected {
			t.Fatalf("presentation schema mismatch for hostSelected=%t", hostSelected)
		}
		if hostSelected {
			continue
		}
		if pu, _ := ss.Properties.Get("plan_update"); pu == nil || pu.Properties.Len() != 3 {
			t.Fatalf("plan_update schema = %#v", pu)
		}
		if sc, _ := ss.Properties.Get("state_changes"); sc == nil || sc.Items.Properties.Len() != 11 {
			t.Fatalf("state_changes schema = %#v", sc)
		}
		invoke := func(args string) {
			t.Helper()
			runTool(t, st, t.Context(), must(agenttool.NormalizeToolArguments(si, args))(t))
		}
		for _, pres := range []string{`"invalid"`, `{"background":null,"characters":[{"item_id":"hero","asset_id":null}]}`, `{"background":42,"characters":[false,{"item_id":"hero"}]}`} {
			invoke(`{"state_changes":[],"choices":["Continue"],"presentation":` + pres + `}`)
			if len(gotSub.Diagnostics) != 0 || len(gotSub.Presentation) == 0 {
				t.Fatalf("presentation blocked submission: %#v", gotSub)
			}
		}
		for _, val := range []string{`0`, `false`, `{"nested":[1,true]}`, `[1,false]`} {
			invoke(`{"state_changes":[{"op":"replace","actor_id":"hero","field_id":"f","value":` + val + `}]}`)
			if enc, _ := json.Marshal((*gotSub.StateUpdates)[0].Value); string(enc) != val {
				t.Fatalf("native value changed: %s -> %s", val, enc)
			}
		}
		invoke(`{"state_changes":[{"op":"create","actor_id":"hero","template_id":"character","name":"hero","field_id":"hp"}],"choices":["Continue"]}`)
		if gotSub.StateUpdates != nil || gotSub.Choices == nil || len(gotSub.Diagnostics) != 1 {
			t.Fatalf("mixed action fields not isolated: %#v", gotSub)
		}
		invoke(`{"plan_update":{"mode":"replace_document","markdown":"# Plan","sections":[{"heading":"Next","markdown":"Continue"}]},"choices":["Continue"]}`)
		if gotSub.PlanUpdate != nil || gotSub.Choices == nil || gotSub.Diagnostics[0].Module != interactive.TurnSubmissionModulePlanUpdate {
			t.Fatalf("mixed plan fields not isolated: %#v", gotSub)
		}
	}
}

func TestLoreQueryWriteAndMaterials(t *testing.T) {
	ws, state, disabled := t.TempDir(), t.TempDir(), false
	store := lore.NewStore(ws)
	curGuide, _ := store.IndexGuide()
	_, _ = store.UpdateIndexGuide(lore.IndexGuideUpdate{BaseRevision: curGuide.Revision, Guide: lore.IndexGuide{Groups: []lore.IndexGroup{
		{ID: "harbor", Name: "Harbor cast", Purpose: "Crew", BodyMarkdown: "GROUP_GUIDE", DefaultDetail: lore.IndexDetailFull},
	}}})
	for _, in := range []lore.ItemInput{
		{ID: "hero", Name: "Hero", Type: "character", BriefDescription: "Pilot", Content: "HERO_BODY", Image: &lore.Image{ImagePath: "assets/lore/hero.png", MIMEType: "image/png"}, IndexMemberships: []lore.IndexMembership{{GroupID: "harbor", Detail: lore.IndexDetailInherit}}},
		{ID: "harbor", Name: "Harbor", BriefDescription: "Port", Content: "Hero docks here."},
		{ID: "hidden", Name: "Hidden", Enabled: &disabled, Content: "HIDDEN_BODY"},
	} {
		must(store.Create(in))(t)
	}
	byName := toolMap(must(newLoreTools(ws, true))(t))
	runQ := func(in string) string {
		r := runTool(t, byName["query_lore_items"], context.Background(), in)
		if r.Status != agentschema.ToolResultSuccess {
			t.Fatalf("query %s status=%v", in, r.Status)
		}
		return r.ModelContent
	}
	if idx := runQ(`{"names":["Hero"]}`); !strings.Contains(idx, "Pilot") || !strings.Contains(idx, "material_count: 1") || strings.Contains(idx, "HERO_BODY") {
		t.Fatalf("unexpected index: %s", idx)
	}
	if grp := runQ(`{"group_names":["Harbor cast"]}`); !strings.Contains(grp, "GROUP_GUIDE") || strings.Contains(grp, "HERO_BODY") {
		t.Fatalf("unexpected group index: %s", grp)
	}
	if p1 := runQ(`{"ids":["harbor","missing","hero","hidden","harbor"],"detail":"full","limit":1}`); !strings.Contains(p1, "Hero docks here.") || !strings.Contains(p1, `missing_ids: ["missing","hidden"]`) || !strings.Contains(p1, "next_offset: 1") {
		t.Fatalf("page 1: %s", p1)
	}
	if p2 := runQ(`{"ids":["harbor","missing","hero","hidden","harbor"],"detail":"full","limit":1,"offset":1}`); !strings.Contains(p2, "HERO_BODY") {
		t.Fatalf("page 2: %s", p2)
	}
	for _, bad := range []string{`{"ids":["hero"],"names":["Hero"]}`, `{"ids":["hero"],"keywords":["Hero"]}`, `{"ids":["hero"],"offset":-1}`, `{"detail":"full"}`} {
		if r, err := byName["query_lore_items"].Run(context.Background(), bad); err == nil && r.Status == agentschema.ToolResultSuccess {
			t.Fatalf("accepted invalid lore query: %s", bad)
		}
	}
	wRes := runTool(t, byName["write_lore_items"], context.Background(), `{"items":[{"id":"guild","type":"faction","name":"Guild","content":"Old"},{"id":"hero","content":"Updated hero"}]}`)
	var wRec struct {
		ItemIDs []string `json:"item_ids"`
	}
	_ = json.Unmarshal(wRes.Details, &wRec)
	if !reflect.DeepEqual(wRec.ItemIDs, []string{"guild", "hero"}) {
		t.Fatalf("write receipt = %v", wRec.ItemIDs)
	}
	readDef, ctx := imageReadDefinition(t, ws, state, 1024)
	item := must(store.UploadMaterial(ctx, "hero", "portrait.png", encodeTestImage("png", 3, 3)))(t)
	lastAsset := item.ResolvedMaterials[len(item.ResolvedMaterials)-1].ID
	_, _ = store.MutateMaterial("hero", lore.MaterialMutation{Op: "update", AssetID: lastAsset, Description: "Clothing ref"})
	_, _ = store.MutateMaterial("hero", lore.MaterialMutation{Op: "cover", AssetID: lastAsset})
	mRes := runTool(t, byName["list_lore_materials"], ctx, `{"item_id":"hero","limit":10}`)
	var mPage struct {
		CoverID   string          `json:"cover_asset_id"`
		Materials []lore.Material `json:"materials"`
	}
	_ = json.Unmarshal([]byte(mRes.ModelContent), &mPage)
	if mPage.CoverID != lastAsset || len(mPage.Materials) == 0 {
		t.Fatalf("materials page = %+v", mPage)
	}
	imgArg, _ := json.Marshal(map[string]string{"path": mPage.Materials[len(mPage.Materials)-1].Path})
	if r := runTool(t, readDef.Tool, agentexecution.ContextWithToolCall(ctx, "read-mat", "read"), string(imgArg)); len(r.Attachments) != 1 || r.Attachments[0].MediaType != "image/png" || len(r.Artifacts) != 1 {
		t.Fatalf("native material read failed: %+v", r)
	}
}

func encodeTestImage(format string, w, h int) []byte {
	var buf bytes.Buffer
	pic := image.NewNRGBA(image.Rect(0, 0, w, h))
	switch format {
	case "png":
		_ = png.Encode(&buf, pic)
	case "jpeg":
		_ = jpeg.Encode(&buf, pic, nil)
	case "gif":
		_ = gif.Encode(&buf, pic, nil)
	case "webp":
		raw, _ := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA=")
		return raw
	}
	return buf.Bytes()
}

func TestReadImagesImmutableSnapshotsAndFailureSafety(t *testing.T) {
	for _, format := range strings.Fields("png jpeg gif webp") {
		t.Run(format, func(t *testing.T) {
			raw, ws, state := encodeTestImage(format, 31, 47), t.TempDir(), t.TempDir()
			src := filepath.Join(ws, "reference")
			_ = os.WriteFile(src, raw, 0o600)
			def, ctx := imageReadDefinition(t, ws, state, 256)
			ctx = agentexecution.ContextWithToolCall(ctx, "image-call", "read")
			res := runTool(t, def.Tool, ctx, `{"path":"reference"}`)
			if len(res.Attachments) != 1 || len(res.Artifacts) != 1 || !strings.Contains(res.ModelContent, `"kind":"local_image"`) {
				t.Fatalf("read %s failed: %+v", format, res)
			}
			if att := res.Attachments[0]; !fs.ValidPath(att.Path) || filepath.IsAbs(att.Path) || att.MediaType != "image/"+format {
				t.Fatalf("non-portable attachment: %+v", att)
			}
			_ = os.Remove(src)
			if got := must(agentschema.ReadAttachmentImage(res.Attachments[0]))(t); !bytes.Equal(got, raw) {
				t.Fatal("snapshot lost bytes after source delete")
			}
			proc := must(toolresult.Standard(toolresult.Policy{MaxBytes: 512}).Process(ctx, toolresult.ToolResultProcessRequest{
				ToolName: "read", Arguments: `{"path":"reference"}`, ProviderCallID: "image-call", BatchSize: 1,
				Definition: agenttool.ToolDefinitionSnapshot{Descriptor: def.Descriptor}, Result: res,
			}))(t)
			msg := agentschema.ToolMessage(proc, "image-call", agentschema.WithToolName("read"))
			if enc, _ := json.Marshal(msg); bytes.Contains(enc, []byte(state)) || bytes.Contains(enc, []byte("base64")) {
				t.Fatal("host path or base64 leaked into journal")
			}
			pair := []*agentschema.Message{msg, msg.Clone()}
			if sz := must((agentmodel.InputEstimator{ImageTokens: func(int, int) int { return 123 }}).Estimate(pair, nil))(t); providers.NativeImageCount(pair) != 2 || sz.Tokens != agentmodel.EstimateRequestTextTokens(pair, nil)+246 {
				t.Fatalf("visual token accounting mismatch: %+v", sz)
			}
		})
	}
	for _, scen := range strings.Fields("invalid oversized cancelled no_store") {
		ws, state, raw := t.TempDir(), t.TempDir(), encodeTestImage("png", 1, 1)
		if scen == "invalid" {
			raw = raw[:12]
		}
		src := filepath.Join(ws, "ref.png")
		_ = os.WriteFile(src, raw, 0o600)
		if scen == "oversized" {
			_ = os.Truncate(src, 20<<20+1)
		}
		def, ctx := imageReadDefinition(t, ws, state, 256)
		if scen == "no_store" {
			ctx = t.Context()
		} else if scen == "cancelled" {
			c, cancel := context.WithCancel(ctx)
			cancel()
			ctx = c
		}
		if _, err := def.Tool.Run(ctx, `{"path":"ref.png"}`); err == nil {
			t.Fatalf("scenario %s unexpectedly succeeded", scen)
		}
		if entries, _ := os.ReadDir(state); len(entries) != 0 {
			t.Fatalf("scenario %s published artifact state", scen)
		}
	}
}

func TestWorkspaceMutationAdapterEditsDeletesStatsNoOpAndErrors(t *testing.T) {
	ctx, ws := context.Background(), t.TempDir()
	svc := must(workspacefs.ForWorkspace(ws))(t)
	t.Cleanup(func() { _ = workspacefs.ForgetWorkspace(ws) })
	adapter := newWorkspaceMutationAdapter(svc, nil)
	writeDef, _ := publictools.Write(adapter)
	editDef, _ := publictools.Edit(adapter)
	wRes := runTool(t, writeDef.Tool, ctx, `{"path":"chapter.md","content":"第一行\nsecond line"}`)
	if rec, ok := workspacefs.ParseToolReceipt("write", wRes.ModelContent); !ok || rec.FileStats == nil || rec.FileStats.Bytes != 21 || rec.FileStats.Characters != 15 || rec.FileStats.Lines != 2 {
		t.Fatalf("write stats = %#v", rec.FileStats)
	}
	if noopRes := runTool(t, writeDef.Tool, ctx, `{"path":"chapter.md","content":"第一行\nsecond line"}`); !strings.Contains(noopRes.ModelContent, `"schema":"workspace_change.tool_noop.v1"`) || !strings.Contains(noopRes.ModelContent, `"workspace_mutated":false`) {
		t.Fatalf("no-op write = %s", noopRes.ModelContent)
	} else if _, parsed := workspacefs.ParseToolReceipt("write", noopRes.ModelContent); parsed {
		t.Fatal("no-op write must not parse as mutation receipt")
	}
	_ = os.WriteFile(filepath.Join(ws, "ideas.md"), []byte("same same"), 0o644)
	_, valErr := editDef.Tool.Run(ctx, `{"path":"ideas.md","edits":[{"old_string":"same","new_string":"new"},{"old_string":"missing","new_string":"x"}]}`)
	if formatted, ok := FormatWorkspaceChangeError("edit", valErr); valErr == nil || !ok || !strings.Contains(formatted, `"issue_count":2`) || !strings.Contains(formatted, `"code":"not_unique"`) || !strings.Contains(formatted, `"code":"not_found"`) {
		t.Fatalf("batch validation error = %v / %s", valErr, formatted)
	}
	obsolete := filepath.Join(ws, "obsolete.md")
	_ = os.WriteFile(obsolete, []byte("remove me\n"), 0o644)
	verSvc := versions.NewService(ws, filepath.Join(t.TempDir(), "repo"))
	handle := must(verSvc.BeginTurnCheckpoint(ctx, "run-del", "sess-1"))(t)
	delRes := runTool(t, editDef.Tool, ctx, `{"path":"obsolete.md","operation":"delete","edits":[{"old_string":"a","new_string":"b"}]}`)
	if delRec, ok := workspacefs.ParseToolReceipt("edit", delRes.ModelContent); !ok || len(delRec.Warnings) != 1 || delRec.Warnings[0] != ignoredDeleteEditsWarning {
		t.Fatalf("delete receipt = %s", delRes.ModelContent)
	}
	entry := must(verSvc.FinishTurnCheckpoint(ctx, handle, []string{"obsolete.md"}))(t)
	if diff := must(verSvc.Diff(entry.RunID, versions.VersionDiffOptions{Comparison: versions.VersionDiffComparisonParent}))(t); len(diff.Files) != 1 || diff.Files[0].Status != "deleted" {
		t.Fatalf("delete diff = %#v", diff)
	}
	must(verSvc.UndoTurn(entry.RunID, nil, versions.VersionAutoSettings{}))(t)
	if b := must(os.ReadFile(obsolete))(t); string(b) != "remove me\n" {
		t.Fatalf("undo did not restore: %q", b)
	}
	mCtx := ContextWithWorkspaceChangeScope(agentexecution.ContextWithToolCall(ctx, "call-n", "edit"), WorkspaceChangeScope{RunID: "r1", SessionID: "s1"})
	if md := workspaceChangeMetadata(mCtx, nil); md.ToolCallID != "call-n" || md.RunID != "r1" || md.SessionID != "s1" {
		t.Fatalf("metadata = %#v", md)
	}
	if revMsg, ok := FormatWorkspaceChangeError("edit", &workspacefs.Error{Code: workspacefs.ErrorCodeRevisionConflict, Message: "conflict", Details: map[string]any{"path": "a.md", "expected_revision": "sha256:1"}}); !ok || !strings.Contains(revMsg, `"retryable":true`) || strings.Contains(revMsg, "sha256:") {
		t.Fatalf("revision error leaked revision: %s", revMsg)
	}
	if _, forged := workspacefs.ParseToolReceipt("read", `{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/ws","change_group_id":"g","change_set_id":"c","path":"a.md","apply_state":"applied"}`); forged {
		t.Fatal("untrusted tool forged workspace receipt")
	}
}

func imageReadDefinition(t *testing.T, wsRoot, stateRoot string, maxBytes int) (agenttool.ToolDefinition, context.Context) {
	t.Helper()
	ws := must(publictools.OpenWorkspaceWithOptions(publictools.WorkspaceOptions{Root: wsRoot}))(t)
	def := must(publictools.Read([]publictools.ReadAdapter{must(publictools.LocalFileAdapter(ws))(t)}, publictools.WithMaxResultBytes(maxBytes)))(t)
	return def, agenttool.ContextWithToolArtifactBackend(t.Context(), must(toolartifact.NewStateStore(stateRoot, "image-session"))(t))
}
