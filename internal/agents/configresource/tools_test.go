package configresource

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/book/lore"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	workspacelayout "denova/internal/workspace"

	agenttool "github.com/alfredxw/denova/agent/tool"
)

type m = map[string]any

type harness struct {
	t           *testing.T
	cfg         *config.Config
	read, apply agenttool.ToolDefinition
}

func newHarness(t *testing.T, cfg *config.Config) harness {
	t.Helper()
	if cfg == nil {
		cfg = &config.Config{NovaDir: t.TempDir(), Workspace: t.TempDir()}
	}
	defs, err := NewTools(cfg, 0)
	if err != nil {
		t.Fatal(err)
	}
	return harness{t, cfg, defs[0], defs[1]}
}
func (h harness) ok(cond bool, msg string, args ...any) {
	h.t.Helper()
	if !cond {
		h.t.Fatalf(msg, args...)
	}
}
func (h harness) run(tool agenttool.Tool, in any) (string, error) {
	args, ok := in.(string)
	if !ok {
		b, _ := json.Marshal(in)
		args = string(b)
	}
	res, err := tool.Run(context.Background(), args)
	return res.ModelContent, err
}
func (h harness) mustRead(in any) string {
	h.t.Helper()
	out, err := h.run(h.read.Tool, in)
	h.ok(err == nil, "read %v: %v", in, err)
	return out
}
func (h harness) mustApply(in any) (rec mutationReceipt) {
	h.t.Helper()
	out, err := h.run(h.apply.Tool, in)
	h.ok(err == nil && json.Unmarshal([]byte(out), &rec) == nil, "apply %v: err=%v out=%s", in, err, out)
	return rec
}
func (h harness) mustFail(tool agenttool.Tool, in any, substr string) {
	h.t.Helper()
	_, err := h.run(tool, in)
	h.ok(err != nil && (substr == "" || strings.Contains(err.Error(), substr)), "expected error (%q) for %v, got %v", substr, in, err)
}
func decodeItem[T any](t *testing.T, out string) T {
	t.Helper()
	var env struct{ Items []T }
	if err := json.Unmarshal([]byte(out), &env); err != nil || len(env.Items) != 1 {
		t.Fatalf("items=%d err=%v out=%s", len(env.Items), err, out)
	}
	return env.Items[0]
}
func opReq(op, res, scope, id, rev string, val any) m {
	req := m{"operation": op, "resource": res}
	for k, v := range map[string]string{"scope": scope, "id": id, "revision": rev} {
		if v != "" {
			req[k] = v
		}
	}
	if val != nil {
		req["value"] = val
	}
	return req
}

func TestConfigToolsDescriptorsAndSchemas(t *testing.T) {
	for _, withWS := range []bool{false, true} {
		cfg := &config.Config{NovaDir: t.TempDir()}
		if withWS {
			cfg.Workspace = t.TempDir()
		}
		h := newHarness(t, cfg)
		h.ok(h.read.Descriptor.Capability == config.AgentToolConfigRead && h.read.Descriptor.Execution == agenttool.ToolExecutionParallelRead &&
			h.apply.Descriptor.Capability == config.AgentToolConfigApply && h.apply.Descriptor.Execution == agenttool.ToolExecutionConfigExclusive &&
			h.apply.Descriptor.PostCheck == agenttool.ToolPostCheckConfigRevision, "bad descriptors")
		descOut := h.mustRead(`{"operation":"describe"}`)
		var descs []descriptor
		_ = json.Unmarshal([]byte(descOut), &descs)
		names := mapAny(descs, func(d descriptor) any { return d.Name })
		for _, d := range []agenttool.ToolDefinition{h.read, h.apply} {
			info, _ := d.Tool.Info(context.Background())
			schema, err := info.ToJSONSchema()
			p, ok := schema.Properties.Get("resource")
			raw, _ := json.Marshal(schema)
			h.ok(err == nil && ok && reflect.DeepEqual(p.Enum, names) && (info.Name != "config_read" || !strings.Contains(string(raw), `"maxItems":32`)), "%s schema mismatch", info.Name)
			if info.Name == "config_apply" {
				rev, _ := schema.Properties.Get("revision")
				val, _ := schema.Properties.Get("value")
				h.ok(strings.Contains(info.Desc, "agent_profile SubAgent creates require the latest revision") && strings.Contains(info.Desc, "agent_profile deletes require value.kind") &&
					strings.Contains(rev.Description, "exact-scope revision") && strings.Contains(val.Description, "agent_profile delete requires value.kind"), "config_apply schema missing contracts")
			}
		}
		for _, want := range []string{"style_reference", "narrative_style", "game_planning", "event_package", "rule_system", "state_system", "image_preset", "automation", "skill", "agent_profile"} {
			h.ok(strings.Contains(descOut, `"name":"`+want+`"`), "describe missing %s", want)
		}
	}
	ref, err := os.ReadFile(filepath.Join("..", "..", "..", "skills", "configuration", "references", "agent-profile.md"))
	if err != nil || !strings.Contains(string(ref), "SubAgent create requires the latest revision for the exact target scope") || !strings.Contains(string(ref), "Every delete must include `value.kind`") {
		t.Fatalf("agent-profile reference missing contracts: %v", err)
	}
}

func TestConfigResourcesCRUDReceiptsAndBinding(t *testing.T) {
	h := newHarness(t, nil)
	res, err := h.apply.Tool.Run(context.Background(), `{"operation":"create","resource":"style_reference","value":{"name":"Noir","filename":"noir.md","content":"# Noir"}}`)
	var det mutationReceipt
	h.ok(err == nil && json.Unmarshal(res.Details, &det) == nil && det.Schema == "config.mutation_receipt.v1" && det.Status == "applied" && det.ID == ".denova/styles/noir.md" && det.Revision != "" && res.Metadata.Target == det.ID, "bad details=%+v err=%v", det, err)
	h.mustFail(h.apply.Tool, `{"operation":"create","resource":"style_reference","value":{"name":"Noir","filename":"noir.md","content":"dup"}}`, "")
	out := h.mustRead(m{"operation": opGet, "resource": "style_reference", "ids": []string{det.ID, ".denova/styles/missing.md"}})
	var part struct {
		Items      []json.RawMessage `json:"items"`
		MissingIDs []string          `json:"missing_ids"`
		Status     string            `json:"status"`
	}
	h.ok(json.Unmarshal([]byte(out), &part) == nil && len(part.Items) == 1 && reflect.DeepEqual(part.MissingIDs, []string{".denova/styles/missing.md"}) && part.Status == "partial", "partial=%s", out)
	h.mustFail(h.read.Tool, `{"operation":"get","resource":"style_reference","ids":[".denova/styles/missing.md"]}`, "")
	updIn := opReq(opUpdate, "style_reference", "", det.ID, det.Revision, m{"content": "# Updated"})
	upd := h.mustApply(updIn)
	h.mustFail(h.apply.Tool, updIn, "")
	h.mustApply(opReq(opDelete, "style_reference", "", det.ID, upd.Revision, nil))
	h.mustFail(h.apply.Tool, `{"operation":"create","resource":"automation","scope":"workspace","value":{"target":{"kind":"workspace"},"name":"R","created_at":"2026-01-01T00:00:00Z"}}`, "unknown field")

	ws, storeDir, outside := filepath.Join(t.TempDir(), "ws"), filepath.Join(t.TempDir(), "stores"), filepath.Join(t.TempDir(), "out")
	ah := newHarness(t, &config.Config{NovaDir: t.TempDir(), ProjectID: "proj-1", Workspace: ws, ProjectStoreDir: storeDir})
	ah.mustFail(ah.apply.Tool, opReq(opCreate, "automation", "user", "", "", m{"target": m{"kind": "user"}, "name": "Bad"}), "")
	c := ah.mustApply(opReq(opCreate, "automation", "workspace", "", "", m{"target": m{"kind": "workspace", "workspace": outside}, "name": "Auto", "template": "custom_prompt", "prompt": "Review.", "session_strategy": "per_task"}))
	_, err = os.Stat(filepath.Join(storeDir, "automations", "tasks.json"))
	ah.ok(strings.HasPrefix(c.ID, "proj-1:") && c.Revision != "" && err == nil, "create=%+v err=%v", c, err)
	for _, p := range []string{workspacelayout.Path(ws, "automations", "tasks.json"), workspacelayout.Path(outside, "automations", "tasks.json")} {
		_, err := os.Stat(p)
		ah.ok(os.IsNotExist(err), "leaked automation to %s", p)
	}
	list := ah.mustRead(`{"operation":"list","resource":"automation","scope":"workspace"}`)
	ah.ok(strings.Contains(ah.mustRead(m{"operation": opGet, "resource": "automation", "ids": []string{c.ID}, "scope": "workspace"}), `"session_strategy":"per_task"`), "missing session_strategy")
	for _, bad := range []string{"trigger_state", "last_run", "recent_runs", "runtime_command_id", "write_mode", "output_path", outside} {
		ah.ok(!strings.Contains(list, bad), "list leaked %q", bad)
	}
	ah.mustFail(ah.read.Tool, `{"operation":"list","resource":"automation"}`, "")
	u := ah.mustApply(opReq(opUpdate, "automation", "workspace", c.ID, c.Revision, m{"name": "Updated"}))
	ah.mustApply(opReq(opDelete, "automation", "workspace", u.ID, u.Revision, nil))
}

func TestAgentProfileSecretsRevisionAndCeiling(t *testing.T) {
	novaDir, ws := t.TempDir(), filepath.Join(t.TempDir(), "ws")
	err := config.WriteSettingsFile(config.UserConfigPath(novaDir), config.Settings{
		OpenAIAPIKey: "top-secret", ModelProfiles: []config.ModelProfileSettings{{ID: "m1", APIKey: "profile-secret", Model: "model-v1"}},
		ImageAPIProfiles: []config.ImageAPIProfileSettings{{
			ID: "comfy", Provider: config.ImageProviderComfyUI, BaseURL: "http://127.0.0.1:8188",
			ComfyUI: &config.ComfyUIProfileSettings{WorkflowMode: config.ComfyUIWorkflowAPI, WorkflowName: "portrait.json", Workflow: "workflow-secret"},
		}},
		AgentPrompts:     config.AgentPromptSettings{IDE: config.AgentPromptOverride{SystemPrompt: "keep prompt"}},
		GeneralSubAgents: config.AgentGeneralSubAgentSettings{IDE: new(false)},
		SubAgents:        []config.SubAgentConfig{{ID: "researcher", Description: "Research.", SystemPrompt: "Be concise."}},
	})
	h := newHarness(t, &config.Config{NovaDir: novaDir, Workspace: ws})
	h.ok(err == nil && config.EnsureAgentProfiles(novaDir) == nil, "setup err=%v", err)
	listOut := h.mustRead(`{"operation":"list","resource":"agent_profile"}`)
	for _, s := range []string{"top-secret", "profile-secret", "workflow-secret", "openai_api_key"} {
		h.ok(!strings.Contains(listOut, s), "leaked secret %q", s)
	}
	h.ok(strings.Contains(listOut, "model-v1") && strings.Contains(listOut, "portrait.json") && strings.Contains(listOut, `"revisions"`), "missing safe fields: %s", listOut)
	res := decodeItem[agentProfileReadResult](t, h.mustRead(`{"operation":"get","resource":"agent_profile","ids":["registry"],"scope":"workspace"}`))
	for _, bad := range []string{`{"operation":"get","resource":"agent_profile","ids":["ide"]}`, `{"operation":"get","resource":"agent_profile","ids":["registry"],"scope":"project"}`, `{"operation":"list","resource":"agent_profile","ids":["registry"]}`} {
		h.mustFail(h.read.Tool, bad, "")
	}
	rev := res.Revisions.User
	ap := func(op, id, r string, val any) m { return opReq(op, "agent_profile", "user", id, r, val) }
	for _, bad := range []m{
		ap(opCreate, config.AgentKindIDE, "", m{"kind": "agent", "prompt": m{"system_prompt": "x"}}),
		ap(opCreate, config.AgentKindIDE, rev, m{"kind": "agent", "prompt": m{"system_prompt": "x"}}),
		ap(opDelete, config.AgentKindIDE, rev, nil),
		ap(opUpdate, config.AgentKindConfigManager, rev, m{"kind": "agent", "tools": m{config.AgentToolConfigRead: true}}),
		ap(opUpdate, config.AgentKindGeneral, rev, m{"kind": "agent", "tools": m{config.AgentToolEventRead: true}}),
		ap(opUpdate, config.AgentKindGeneral, rev, m{"kind": "agent", "tools": m{"unknown_cap": true}}),
	} {
		h.mustFail(h.apply.Tool, bad, "")
	}
	curRev, err := config.UserSettingsRevision(novaDir)
	h.ok(err == nil && curRev == rev, "rejected writes altered revision")
	r1 := h.mustApply(ap(opDelete, config.AgentKindIDE, rev, m{"kind": "general_sub_agent"}))
	after, _, err := config.LoadAgentProfileSettings(novaDir)
	h.ok(err == nil && after.GeneralSubAgents.IDE == nil && after.AgentPrompts.IDE.SystemPrompt == "keep prompt", "general_sub_agent delete corrupted state: %+v (%v)", after, err)
	r2 := h.mustApply(ap(opDelete, "researcher", r1.Revision, m{"kind": "sub_agent"}))
	r3 := h.mustApply(ap(opCreate, "", r2.Revision, m{"kind": "sub_agent", "sub_agent": m{"id": "analyst", "description": "Analyze.", "system_prompt": "Brief."}}))
	h.ok(r3.ID == "analyst", "sub_agent create=%+v", r3)
	updIn := ap(opUpdate, config.AgentKindGeneral, r3.Revision, m{"kind": "agent", "tools": m{config.AgentToolFilesystemRead: true, config.AgentToolAsk: false}})
	r4 := h.mustApply(updIn)
	h.mustFail(h.apply.Tool, updIn, "")
	r5 := h.mustApply(ap(opCreate, "focused-editor", r4.Revision, m{"kind": "custom_agent", "custom_agent": m{"id": "focused-editor", "name": "Focused", "contract": config.AgentContractWritingPrimary, "tools": m{config.AgentToolWebSearch: false}}}))
	h.mustFail(h.apply.Tool, ap(opUpdate, "focused-editor", r5.Revision, m{"kind": "custom_agent", "custom_agent": m{"id": "focused-editor", "contract": config.AgentContractGeneralProject}}), "immutable")
	h.mustFail(h.apply.Tool, ap(opUpdate, "focused-editor", r5.Revision, m{"kind": "custom_agent", "custom_agent": m{"id": "focused-editor", "tools": m{config.AgentToolEventRead: true}}}), "")
}

func TestConfigSkillJSONPaginationAndLore(t *testing.T) {
	h := newHarness(t, nil)
	h.mustApply(opReq(opCreate, "skill", "user", "", "", m{"name": "research", "content": "---\nname: research\ndescription: Research.\n---\n# R\n"}))
	ref := h.mustApply(opReq(opCreate, "skill", "user", "research/references/sources.md", "", m{"content": "# Sources\n"}))
	h.ok(strings.Contains(h.mustRead(m{"operation": opGet, "resource": "skill", "scope": "user", "ids": []string{ref.ID}}), "# Sources"), "ref get missing content")
	updRef := h.mustApply(opReq(opUpdate, "skill", "user", ref.ID, ref.Revision, m{"content": "# Verified\n"}))
	h.mustApply(opReq(opDelete, "skill", "user", ref.ID, updRef.Revision, nil))

	for _, tc := range []struct {
		res, id string
		c, u    m
	}{
		{"narrative_style", "c-n", m{"id": "c-n", "name": "N1", "slots": []any{m{"id": "s", "name": "S", "target": "system", "enabled": true, "content": "A"}}}, m{"id": "c-n", "name": "N2", "slots": []any{m{"id": "s", "name": "S", "target": "system", "enabled": true, "content": "B"}}}},
		{"game_planning", "c-p", m{"id": "c-p", "name": "P1", "sections": []any{m{"id": "d", "title": "D", "description": "A"}}}, m{"id": "c-p", "name": "P2", "sections": []any{m{"id": "d", "title": "D", "description": "B"}}}},
		{"event_package", "c-e", m{"id": "c-e", "name": "E1", "events": []any{}}, m{"id": "c-e", "name": "E2", "events": []any{}}},
		{"rule_system", "c-r", m{"id": "c-r", "name": "R1", "trpg_system": m{"rule_templates": []any{}}}, m{"id": "c-r", "name": "R2", "trpg_system": m{"rule_templates": []any{}}}},
		{"state_system", "c-s", m{"id": "c-s", "name": "S1", "actor_state": m{"templates": []any{m{"id": "p", "name": "P"}}}}, m{"id": "c-s", "name": "S2", "actor_state": m{"templates": []any{m{"id": "p", "name": "P"}}}}},
		{"image_preset", "c-i", m{"id": "c-i", "name": "I1", "prompt": "soft"}, m{"id": "c-i", "name": "I2", "prompt": "hard"}},
	} {
		rh := newHarness(t, nil)
		c := rh.mustApply(opReq(opCreate, tc.res, "", "", "", tc.c))
		updIn := opReq(opUpdate, tc.res, "", c.ID, c.Revision, tc.u)
		u := rh.mustApply(updIn)
		rh.ok(c.ID == tc.id && u.Revision != "" && u.Revision != c.Revision, "%s create=%+v update=%+v", tc.res, c, u)
		rh.mustFail(rh.apply.Tool, updIn, "")
		rh.mustApply(opReq(opDelete, tc.res, "", u.ID, u.Revision, nil))
	}
	h.mustFail(h.apply.Tool, opReq(opCreate, "event_package", "", "", "", m{"id": "big", "name": "B", "events": []any{m{"id": "x", "type_name": "X", "enabled": true, "description_markdown": strings.Repeat("文", interactive.MaxEventCardDescriptionChars+1)}}}), "events[0].description_markdown")
	h.mustFail(h.read.Tool, `{"operation":"get","resource":"event_package","ids":["big"]}`, "")

	lib := teller.NewLibrary(h.cfg.NovaDir)
	var created []teller.Definition
	for _, id := range []string{"a-before", "b-large", "c-after"} {
		body := "Keep."
		if id == "b-large" {
			body = strings.Repeat("叙述🌌\"\\\n", 12000)
		}
		item, err := lib.Create(teller.Definition{ID: id, Name: id, Slots: []teller.PromptSlot{{ID: "r", Target: "system", Enabled: true, Content: body}}})
		h.ok(err == nil, "create teller: %v", err)
		created = append(created, item)
	}
	cat, _ := lib.List()
	for _, tc := range []struct {
		req     configReadInput
		want    []teller.Definition
		missing []string
	}{
		{configReadInput{Operation: opList}, cat, nil},
		{configReadInput{Operation: opGet, IDs: []string{"b-large"}}, created[1:2], nil},
		{configReadInput{Operation: opGet, IDs: []string{"a-before", "b-large"}}, created[:2], nil},
		{configReadInput{Operation: opGet, IDs: []string{"m1", "a-before", "b-large", "c-after", "m2"}}, created, []string{"m1", "m2"}},
		{configReadInput{Operation: opGet, IDs: []string{"b-large", "c-after", "m2"}, Limit: 1}, created[1:], []string{"m2"}},
	} {
		req := tc.req
		req.Resource = "narrative_style"
		var items []teller.Definition
		var missing []string
		seen := map[string]bool{}
		for {
			out := h.mustRead(req)
			var page struct {
				Items               []teller.Definition `json:"items"`
				MissingIDs          []string            `json:"missing_ids"`
				Processed, Returned int
				Truncated           bool   `json:"truncated"`
				NextCursor          string `json:"next_cursor"`
			}
			_ = json.Unmarshal([]byte(out), &page)
			n := len(page.Items) + len(page.MissingIDs)
			h.ok(n > 0 && (req.Limit <= 0 || n <= req.Limit) && (req.Operation != opGet || page.Processed == n) && (req.Operation != opList || page.Returned == n) && (len(out) <= defaultToolResultMaxBytes || (n == 1 && page.Items[0].ID == "b-large")), "bad page: %+v", page)
			items, missing = append(items, page.Items...), append(missing, page.MissingIDs...)
			if !page.Truncated {
				break
			}
			h.ok(page.NextCursor != "" && !seen[page.NextCursor], "cursor stalled")
			seen[page.NextCursor], req.Cursor = true, page.NextCursor
		}
		gotB, _ := json.Marshal(items)
		wantB, _ := json.Marshal(tc.want)
		h.ok(string(gotB) == string(wantB) && reflect.DeepEqual(missing, tc.missing), "pagination mismatch")
	}

	store := lore.NewStore(h.cfg.Workspace)
	get := func(res, id string) string {
		return h.mustRead(m{"operation": opGet, "resource": res, "ids": []string{id}, "scope": "workspace"})
	}
	guide := decodeItem[loreIndexDocument](t, get("lore_index", "index"))
	guide.Guide = lore.IndexGuide{IntroMarkdown: "Read first.", Groups: []lore.IndexGroup{{ID: "harbor", Name: "Harbor", DefaultDetail: "full"}, {ID: "other", Name: "Other", DefaultDetail: "name"}}}
	gIn := opReq(opUpdate, "lore_index", "", "index", guide.Revision, guide.Guide)
	h.mustApply(gIn)
	h.mustFail(h.apply.Tool, gIn, "revision conflict")
	for _, in := range []lore.ItemInput{
		{ID: "captain", Name: "Captain", Type: "character", Content: "CAPTAIN_BODY", BriefDescription: "Pilot", LoadMode: "auto", IndexMemberships: []lore.IndexMembership{{GroupID: "other", Detail: "name"}}},
		{ID: "archived", Name: "Archived", Enabled: new(false), Content: "DISABLED_BODY", LoadMode: "resident"},
	} {
		_, err := store.Create(in)
		h.ok(err == nil, "create lore: %v", err)
	}
	before, _ := store.Get("captain")
	catOut := h.mustRead(m{"operation": opList, "resource": "lore_index_membership"})
	h.ok(strings.Contains(catOut, `"id":"archived"`) && !strings.Contains(catOut, "CAPTAIN_BODY") && !strings.Contains(catOut, "DISABLED_BODY"), "bad membership catalog: %s", catOut)
	mem := decodeItem[loreIndexMembershipDocument](t, get("lore_index_membership", "captain"))
	mIn := opReq(opUpdate, "lore_index_membership", "", "captain", mem.Revision, m{"index_memberships": append(mem.IndexMemberships, lore.IndexMembership{GroupID: "harbor", Detail: "inherit"})})
	h.mustApply(mIn)
	h.mustFail(h.apply.Tool, mIn, "revision conflict")
	cur := decodeItem[loreIndexDocument](t, get("lore_index", "index"))
	cur.Guide.Groups = cur.Guide.Groups[1:]
	pre, _ := os.ReadFile(lore.ItemsPath(h.cfg.Workspace))
	h.mustApply(opReq(opUpdate, "lore_index", "", "index", cur.Revision, cur.Guide))
	backups, _ := filepath.Glob(filepath.Join(h.cfg.Workspace, "setting", "lore", "backups", "categories-index-removal-*.json"))
	b, _ := os.ReadFile(backups[0])
	h.ok(len(backups) == 1 && string(b) == string(pre) && reflect.DeepEqual(decodeItem[loreIndexMembershipDocument](t, get("lore_index_membership", "captain")).IndexMemberships, before.IndexMemberships), "backup or associations mismatch")
	evs := make([]any, 30)
	for i := range evs {
		evs[i] = m{"id": fmt.Sprintf("e%02d", i), "type_name": "E", "description_markdown": "b", "enabled": true}
	}
	h.mustApply(opReq(opCreate, "event_package", "", "", "", m{"id": "many", "name": "M", "events": evs}))
	h.ok(len(decodeItem[interactive.EventPackageModule](t, h.mustRead(`{"operation":"get","resource":"event_package","ids":["many"]}`)).Events) == 30, "expected 30 events")
}
