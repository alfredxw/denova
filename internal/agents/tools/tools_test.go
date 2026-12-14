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

type stubBrowserController struct{ actions []string }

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

type schemaOnlyTaskExecutor struct{ publictools.TaskExecutor }

func (schemaOnlyTaskExecutor) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.schema.tasks", Version: 1}
}

type schemaOnlyCommandRunner struct{ publictools.CommandRunner }

func (schemaOnlyCommandRunner) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.schema.shell", Version: 1}
}

func TestBuiltinSchemasExposeSameParametersAcrossProtocols(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{NovaDir: t.TempDir(), Workspace: t.TempDir(), ProjectStoreDir: t.TempDir()}
	settings := config.ResolvedAgentToolSettings{
		config.AgentToolFilesystemRead: true, config.AgentToolWorkspaceWrite: true,
		config.AgentToolLoreRead: true, config.AgentToolLoreWrite: true, config.AgentToolImageGeneration: true,
		config.AgentToolConfigRead: true, config.AgentToolConfigApply: true,
		config.AgentToolWebSearch: true, config.AgentToolWebFetch: true,
	}
	catalog := NewCatalog(cfg, nil, RuntimeExecutables{})
	var defs []agenttool.ToolDefinition
	add := func(items []agenttool.ToolDefinition, err error) { noErr(t, err); defs = append(defs, items...) }
	addOne := func(d agenttool.ToolDefinition, err error) { noErr(t, err); defs = append(defs, d) }

	add(catalog.Workspace(settings))
	addOne(publictools.Bash(schemaOnlyCommandRunner{}))
	addOne(publictools.Pwsh(schemaOnlyCommandRunner{}))
	add(catalog.IDE()(settings))
	add(catalog.WebAccess(settings))
	add(catalog.InteractiveStory(InteractiveContext{
		Store: &interactive.Store{}, StoryID: "schema-test",
		SubmitStateSchemaBatch: func(context.Context, interactive.ActorStateSchemaBatch) (interactive.ActorStateSchemaBatchResult, error) { panic("schema") },
		PrepareTurn:            func(context.Context, interactive.TurnCheckRequest) (interactive.RuleResolution, error) { panic("schema") },
		SelectStoryProtagonist: func(context.Context, string) (interactive.StoryProtagonist, error) { panic("schema") },
		SubmitTurnResult:       func(context.Context, interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) { panic("schema") },
	})(config.ResolvedAgentToolSettings{}))
	for _, ts := range []agenttool.Toolset{publictools.Ask(), publictools.Todo(), publictools.Tasks(schemaOnlyTaskExecutor{})} {
		add(ts.PrepareTools(ctx, agenttool.ToolRequest{}))
	}
	addOne(NewBrowser(&stubBrowserController{}))
	addOne(NewSkill(ctx, novaskills.NewBackend(nil), 65536))
	eng, _ := agentscript.NewEngine(agentscript.Config{})
	addOne(publictools.Script(publictools.ScriptConfig{Engine: eng, MaxResultBytes: 65536}))

	infos, expected := make([]*agentschema.ToolInfo, 0, len(defs)), make(map[string]map[string]any, len(defs))
	for _, d := range defs {
		info, err := d.Tool.Info(ctx)
		noErr(t, err)
		p, err := info.ParamsOneOf.ToJSONSchema()
		noErr(t, err)
		b, _ := json.Marshal(p)
		var sch map[string]any
		_ = json.Unmarshal(b, &sch)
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
			model, err := adapter.New(ctx, providers.ModelConfig{Provider: providers.ProviderOpenAICompatible, Protocol: adapter.ID(), Model: "test", BaseURL: srv.URL, APIKey: "test", HTTPClient: srv.Client()})
			noErr(t, err)
			_, err = model.Generate(ctx, []*agentschema.Message{agentschema.UserMessage("inspect")}, agentmodel.WithTools(infos))
			noErr(t, err)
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
			for _, kw := range []string{"oneOf", "anyOf", "allOf", "contains", "if", "then", "else"} {
				if val, exists := m[kw]; exists {
					if kw == "anyOf" {
						if arr, ok := val.([]any); ok && len(arr) == 2 {
							a, ok1 := arr[0].(map[string]any)
							b, ok2 := arr[1].(map[string]any)
							if ok1 && ok2 && len(a) == 1 && len(b) == 1 && (a["type"] == "string" || a["type"] == "object") && b["type"] == "null" {
								continue
							}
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
	ctrl := &stubBrowserController{}
	def, err := NewBrowser(ctrl)
	noErr(t, err)
	info, _ := def.Tool.Info(context.Background())
	sch, _ := info.ToJSONSchema()
	for _, p := range []string{"action", "tab", "url", "command", "selector", "text", "key", "values", "expression", "full_page", "timeout_seconds", "all"} {
		if _, ok := sch.Properties.Get(p); !ok {
			t.Errorf("browser schema missing %s", p)
		}
	}
	for _, bad := range []string{`{"action":"open"}`, `{"action":"run","tab":"main"}`, `{"action":"run","command":"observe"}`, `{"action":"close"}`, `{"action":"close","all":false}`, `{"action":"open","tab":"main","command":"observe"}`, `{"action":"run","tab":"main","command":"observe","all":true}`, `{"action":"close","all":true,"url":"https://example.com"}`} {
		if _, err := def.Tool.Run(context.Background(), bad); err == nil {
			t.Errorf("browser accepted invalid args: %s", bad)
		}
	}
	if len(ctrl.actions) != 0 {
		t.Fatalf("invalid browser calls reached controller: %v", ctrl.actions)
	}
	for _, good := range []string{`{"action":"open","tab":"main"}`, `{"action":"run","tab":"main","command":"observe"}`, `{"action":"close","all":true}`} {
		_, err := def.Tool.Run(context.Background(), good)
		noErr(t, err)
	}
	if len(ctrl.actions) != 3 {
		t.Fatalf("valid browser calls = %v", ctrl.actions)
	}

	cat := NewCatalog(&config.Config{NovaDir: t.TempDir(), Workspace: t.TempDir()}, nil, RuntimeExecutables{})
	settings := config.ResolvedAgentToolSettings{config.AgentToolConfigRead: true, config.AgentToolConfigApply: true}
	for name, f := range map[string]Factory{"general": cat.Configuration(), "ide": cat.IDE()} {
		defs, err := f(settings)
		noErr(t, err)
		got := map[string]bool{}
		for _, d := range defs {
			i, _ := d.Tool.Info(context.Background())
			got[i.Name] = true
		}
		if len(got) != 2 || !got["config_read"] || !got["config_apply"] {
			t.Fatalf("%s config tools = %v", name, got)
		}
	}
}

func TestInteractiveStoryToolsContracts(t *testing.T) {
	var picked string
	pDefs, err := newInteractiveProtagonistTools(InteractiveContext{
		SelectStoryProtagonist: func(_ context.Context, id string) (interactive.StoryProtagonist, error) {
			picked = id
			return interactive.StoryProtagonist{Mode: interactive.StoryProtagonistModeLore, Name: "顾岚", SourceLoreItemID: id}, nil
		},
	})
	noErr(t, err)
	if pRes, err := pDefs[0].Tool.Run(context.Background(), `{"lore_item_id":"companion"}`); err != nil || picked != "companion" || !strings.Contains(pRes.ModelContent, `"source_lore_item_id": "companion"`) {
		t.Fatalf("protagonist run failed: picked=%q res=%s err=%v", picked, pRes.ModelContent, err)
	}

	prepDefs, err := newInteractiveTurnTools(InteractiveContext{
		PrepareTurn: func(context.Context, interactive.TurnCheckRequest) (interactive.RuleResolution, error) {
			return interactive.RuleResolution{
				ID: "rr_hidden", Request: interactive.TurnCheckRequest{Cost: "Patrol", Difficulty: "hard"},
				Result: interactive.RuleResult{Label: "Lock", Dice: "1d20", RollMode: "normal", Rolls: []int{20}, KeptRoll: 20, BonusTotal: 10, BaseTarget: 15, Total: 30, Target: 18, DifficultyShift: 1, Outcome: "critical_success", Result: "Opens silently."},
			}, nil
		},
	})
	noErr(t, err)
	prepInfo, _ := prepDefs[0].Tool.Info(context.Background())
	prepSch, _ := prepInfo.ParamsOneOf.ToJSONSchema()
	if rule, _ := prepSch.Properties.Get("rule"); rule == nil {
		t.Fatal("missing rule schema")
	} else if _, exposed := rule.Properties.Get("modifier"); exposed {
		t.Fatal("rule.modifier exposed")
	}
	prepRes, err := prepDefs[0].Tool.Run(context.Background(), `{"action":"pick","intent":"enter","challenge":"lock","cost":"patrol","state":"tools","difficulty":"hard","outcomes":{"critical_success":{"result":"a"},"success":{"result":"b"},"failure":{"result":"c"},"critical_failure":{"result":"d"}}}`)
	if err != nil || !json.Valid(prepRes.Details) || !strings.Contains(prepRes.DisplayContent, `"target": 18`) || !strings.Contains(prepRes.ModelContent, `"outcome": "critical_success"`) {
		t.Fatalf("prepare result invalid: %+v err=%v", prepRes, err)
	}
	for _, hidden := range []string{"target", "total", "rolls", "bonus_total", "difficulty_shift"} {
		if strings.Contains(prepRes.ModelContent, `"`+hidden+`"`) {
			t.Fatalf("prepare model output exposed %s", hidden)
		}
	}

	for _, hostSelected := range []bool{false, true} {
		st, err := newSubmitInteractiveTurnTool("test", func(context.Context, interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) {
			return interactive.TurnSubmissionReceipt{}, nil
		}, nil, hostSelected)
		noErr(t, err)
		si, _ := st.Info(t.Context())
		ss, _ := si.ParamsOneOf.ToJSONSchema()
		if _, exists := ss.Properties.Get("presentation"); exists == hostSelected {
			t.Fatalf("presentation schema mismatch for hostSelected=%t", hostSelected)
		}
		if !hostSelected {
			if pu, _ := ss.Properties.Get("plan_update"); pu == nil || pu.Properties.Len() != 3 {
				t.Fatalf("plan_update schema = %#v", pu)
			}
			if sc, _ := ss.Properties.Get("state_changes"); sc == nil || sc.Items.Properties.Len() != 11 {
				t.Fatalf("state_changes schema = %#v", sc)
			}
		}
	}
	var gotSub interactive.TurnSubmissionInput
	st, _ := newSubmitInteractiveTurnTool("test", func(_ context.Context, in interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) {
		gotSub = in
		return interactive.TurnSubmissionReceipt{Ready: true}, nil
	}, nil, false)
	si, _ := st.Info(t.Context())
	invoke := func(args string) {
		t.Helper()
		norm, err := agenttool.NormalizeToolArguments(si, args)
		noErr(t, err)
		_, err = st.Run(t.Context(), norm)
		noErr(t, err)
	}
	for _, pres := range []string{`"invalid"`, `{"background":null,"characters":[{"item_id":"hero","asset_id":null}]}`, `{"background":42,"characters":[false,{"item_id":"hero"}]}`} {
		invoke(`{"state_changes":[],"choices":["Continue"],"presentation":` + pres + `}`)
		if len(gotSub.Diagnostics) != 0 || len(gotSub.Presentation) == 0 {
			t.Fatalf("presentation blocked submission: %#v", gotSub)
		}
	}
	for _, val := range []string{`0`, `false`, `{"nested":[1,true]}`, `[1,false]`} {
		invoke(`{"state_changes":[{"op":"replace","actor_id":"hero","field_id":"f","value":` + val + `}]}`)
		enc, _ := json.Marshal((*gotSub.StateUpdates)[0].Value)
		if string(enc) != val {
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
		_, err := store.Create(in)
		noErr(t, err)
	}
	var observed []string
	defs, err := newLoreTools(ws, true, loreToolsOptions{ReadPolicy: &loreReadPolicy{OnRead: func(ids []string) { observed = append(observed, ids...) }}})
	noErr(t, err)
	toolsByName := map[string]agenttool.Tool{}
	for _, d := range defs {
		i, _ := d.Tool.Info(context.Background())
		toolsByName[i.Name] = d.Tool
	}
	runQ := func(in string) string {
		r, err := toolsByName["query_lore_items"].Run(context.Background(), in)
		if err != nil || r.Status != agentschema.ToolResultSuccess {
			t.Fatalf("query %s failed: %v %+v", in, err, r)
		}
		return r.ModelContent
	}
	if idx := runQ(`{"names":["Hero"]}`); !strings.Contains(idx, "Pilot") || !strings.Contains(idx, "material_count: 1") || strings.Contains(idx, "HERO_BODY") || len(observed) != 0 {
		t.Fatalf("unexpected index: %s obs=%v", idx, observed)
	}
	if grp := runQ(`{"group_names":["Harbor cast"]}`); !strings.Contains(grp, "GROUP_GUIDE") || strings.Contains(grp, "HERO_BODY") || len(observed) != 0 {
		t.Fatalf("unexpected group index: %s", grp)
	}
	if p1 := runQ(`{"ids":["harbor","missing","hero","hidden","harbor"],"detail":"full","limit":1}`); !strings.Contains(p1, "Hero docks here.") || !strings.Contains(p1, `missing_ids: ["missing","hidden"]`) || !strings.Contains(p1, "next_offset: 1") {
		t.Fatalf("page 1: %s", p1)
	}
	if p2 := runQ(`{"ids":["harbor","missing","hero","hidden","harbor"],"detail":"full","limit":1,"offset":1}`); !strings.Contains(p2, "HERO_BODY") || !reflect.DeepEqual(observed, []string{"harbor", "hero"}) {
		t.Fatalf("page 2: %s obs=%v", p2, observed)
	}
	for _, bad := range []string{`{"ids":["hero"],"names":["Hero"]}`, `{"ids":["hero"],"keywords":["Hero"]}`, `{"ids":["hero"],"offset":-1}`, `{"detail":"full"}`} {
		if r, err := toolsByName["query_lore_items"].Run(context.Background(), bad); err == nil && r.Status == agentschema.ToolResultSuccess {
			t.Fatalf("accepted invalid lore query: %s", bad)
		}
	}

	wRes, err := toolsByName["write_lore_items"].Run(context.Background(), `{"items":[{"id":"guild","type":"faction","name":"Guild","content":"Old"},{"id":"hero","content":"Updated hero"}]}`)
	noErr(t, err)
	var wRec struct {
		ItemIDs []string `json:"item_ids"`
	}
	_ = json.Unmarshal(wRes.Details, &wRec)
	if !reflect.DeepEqual(wRec.ItemIDs, []string{"guild", "hero"}) {
		t.Fatalf("write receipt = %v", wRec.ItemIDs)
	}

	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 3, 3)))
	readDef, ctx := imageReadDefinition(t, ws, state, 1024)
	item, err := store.UploadMaterial(ctx, "hero", "portrait.png", pngBuf.Bytes())
	noErr(t, err)
	lastAsset := item.ResolvedMaterials[len(item.ResolvedMaterials)-1].ID
	_, _ = store.MutateMaterial("hero", lore.MaterialMutation{Op: "update", AssetID: lastAsset, Description: "Clothing ref"})
	_, _ = store.MutateMaterial("hero", lore.MaterialMutation{Op: "cover", AssetID: lastAsset})
	mRes, err := toolsByName["list_lore_materials"].Run(ctx, `{"item_id":"hero","limit":10}`)
	noErr(t, err)
	var mPage struct {
		CoverID   string          `json:"cover_asset_id"`
		Materials []lore.Material `json:"materials"`
	}
	_ = json.Unmarshal([]byte(mRes.ModelContent), &mPage)
	if mPage.CoverID != lastAsset || len(mPage.Materials) == 0 {
		t.Fatalf("materials page = %+v", mPage)
	}
	imgArg, _ := json.Marshal(map[string]string{"path": mPage.Materials[len(mPage.Materials)-1].Path})
	if imgRes, err := readDef.Tool.Run(agentexecution.ContextWithToolCall(ctx, "read-mat", "read"), string(imgArg)); err != nil || len(imgRes.Attachments) != 1 || imgRes.Attachments[0].MediaType != "image/png" || len(imgRes.Artifacts) != 1 {
		t.Fatalf("native material read failed: %+v err=%v", imgRes, err)
	}
}

func TestReadImagesImmutableSnapshotsAndFailureSafety(t *testing.T) {
	for _, format := range []string{"png", "jpeg", "gif", "webp"} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			pic := image.NewNRGBA(image.Rect(0, 0, 31, 47))
			switch format {
			case "png":
				_ = png.Encode(&buf, pic)
			case "jpeg":
				_ = jpeg.Encode(&buf, pic, nil)
			case "gif":
				_ = gif.Encode(&buf, pic, nil)
			case "webp":
				raw, _ := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA=")
				buf.Write(raw)
			}
			ws, state := t.TempDir(), t.TempDir()
			src := filepath.Join(ws, "reference")
			_ = os.WriteFile(src, buf.Bytes(), 0o600)
			def, ctx := imageReadDefinition(t, ws, state)
			ctx = agentexecution.ContextWithToolCall(ctx, "image-call", "read")
			res, err := def.Tool.Run(ctx, `{"path":"reference"}`)
			if err != nil || len(res.Attachments) != 1 || len(res.Artifacts) != 1 || !strings.Contains(res.ModelContent, `"kind":"local_image"`) {
				t.Fatalf("read %s failed: %+v err=%v", format, res, err)
			}
			att := res.Attachments[0]
			if !fs.ValidPath(att.Path) || filepath.IsAbs(att.Path) || att.MediaType != "image/"+format {
				t.Fatalf("non-portable attachment: %+v", att)
			}
			_ = os.Remove(src)
			if gotBytes, err := agentschema.ReadAttachmentImage(att); err != nil || !bytes.Equal(gotBytes, buf.Bytes()) {
				t.Fatalf("snapshot lost bytes after source delete: %v", err)
			}
			proc, err := toolresult.Standard(toolresult.Policy{MaxBytes: 512}).Process(ctx, toolresult.ToolResultProcessRequest{
				ToolName: "read", Arguments: `{"path":"reference"}`, ProviderCallID: "image-call", BatchSize: 1,
				Definition: agenttool.ToolDefinitionSnapshot{Descriptor: def.Descriptor}, Result: res,
			})
			noErr(t, err)
			msg := agentschema.ToolMessage(proc, "image-call", agentschema.WithToolName("read"))
			enc, _ := json.Marshal(msg)
			if bytes.Contains(enc, []byte(state)) || bytes.Contains(enc, []byte("base64")) {
				t.Fatal("host path or base64 leaked into journal")
			}
			est := agentmodel.InputEstimator{ImageTokens: func(int, int) int { return 123 }}
			if sz, err := est.Estimate([]*agentschema.Message{msg, msg.Clone()}, nil); err != nil || providers.NativeImageCount([]*agentschema.Message{msg, msg.Clone()}) != 2 || sz.Tokens != agentmodel.EstimateRequestTextTokens([]*agentschema.Message{msg, msg.Clone()}, nil)+246 {
				t.Fatalf("visual token accounting mismatch: %+v %v", sz, err)
			}
		})
	}
	for _, scen := range []string{"invalid", "oversized", "cancelled", "no_store"} {
		ws, state := t.TempDir(), t.TempDir()
		var buf bytes.Buffer
		_ = png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 1, 1)))
		if scen == "invalid" {
			buf.Truncate(12)
		}
		src := filepath.Join(ws, "ref.png")
		_ = os.WriteFile(src, buf.Bytes(), 0o600)
		if scen == "oversized" {
			_ = os.Truncate(src, 20<<20+1)
		}
		def, ctx := imageReadDefinition(t, ws, state)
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
	svc, err := workspacefs.ForWorkspace(ws)
	noErr(t, err)
	t.Cleanup(func() { _ = workspacefs.ForgetWorkspace(ws) })
	adapter, err := newWorkspaceMutationAdapter(svc)
	noErr(t, err)
	writeDef, _ := publictools.Write(adapter)
	editDef, _ := publictools.Edit(adapter)

	wRes, err := writeDef.Tool.Run(ctx, `{"path":"chapter.md","content":"第一行\nsecond line"}`)
	noErr(t, err)
	if rec, ok := workspacefs.ParseToolReceipt("write", wRes.ModelContent); !ok || rec.FileStats == nil || rec.FileStats.Bytes != 21 || rec.FileStats.Characters != 15 || rec.FileStats.Lines != 2 {
		t.Fatalf("write stats = %#v", rec.FileStats)
	}
	if noopRes, err := writeDef.Tool.Run(ctx, `{"path":"chapter.md","content":"第一行\nsecond line"}`); err != nil || !strings.Contains(noopRes.ModelContent, `"schema":"workspace_change.tool_noop.v1"`) || !strings.Contains(noopRes.ModelContent, `"workspace_mutated":false`) {
		t.Fatalf("no-op write = %s err=%v", noopRes.ModelContent, err)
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
	handle, err := verSvc.BeginTurnCheckpoint(ctx, "run-del", "sess-1")
	noErr(t, err)
	delRes, err := editDef.Tool.Run(ctx, `{"path":"obsolete.md","operation":"delete","edits":[{"old_string":"a","new_string":"b"}]}`)
	noErr(t, err)
	if delRec, ok := workspacefs.ParseToolReceipt("edit", delRes.ModelContent); !ok || len(delRec.Warnings) != 1 || delRec.Warnings[0] != ignoredDeleteEditsWarning {
		t.Fatalf("delete receipt = %s", delRes.ModelContent)
	}
	entry, err := verSvc.FinishTurnCheckpoint(ctx, handle, []string{"obsolete.md"})
	noErr(t, err)
	if diff, err := verSvc.Diff(entry.RunID, versions.VersionDiffOptions{Comparison: versions.VersionDiffComparisonParent}); err != nil || len(diff.Files) != 1 || diff.Files[0].Status != "deleted" {
		t.Fatalf("delete diff = %#v %v", diff, err)
	}
	_, err = verSvc.UndoTurn(entry.RunID, nil, versions.VersionAutoSettings{})
	noErr(t, err)
	if b, err := os.ReadFile(obsolete); err != nil || string(b) != "remove me\n" {
		t.Fatalf("undo did not restore: %q %v", b, err)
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

func imageReadDefinition(t *testing.T, wsRoot, stateRoot string, maxBytes ...int) (agenttool.ToolDefinition, context.Context) {
	t.Helper()
	ws, err := publictools.OpenWorkspaceWithOptions(publictools.WorkspaceOptions{Root: wsRoot})
	noErr(t, err)
	ad, err := publictools.LocalFileAdapter(ws)
	noErr(t, err)
	lim := 256
	if len(maxBytes) > 0 {
		lim = maxBytes[0]
	}
	def, err := publictools.Read([]publictools.ReadAdapter{ad}, publictools.WithMaxResultBytes(lim))
	noErr(t, err)
	store, err := toolartifact.NewStateStore(stateRoot, "image-session")
	noErr(t, err)
	return def, agenttool.ContextWithToolArtifactBackend(t.Context(), store)
}
