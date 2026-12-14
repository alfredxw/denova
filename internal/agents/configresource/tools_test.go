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
	h := harness{t: t, cfg: cfg}
	for _, d := range defs {
		info, _ := d.Tool.Info(context.Background())
		if info.Name == "config_read" {
			h.read = d
		} else if info.Name == "config_apply" {
			h.apply = d
		}
	}
	return h
}

func (h harness) run(tool agenttool.Tool, in any) (string, error) {
	args, ok := in.(string)
	if !ok {
		args = mustJSON(h.t, in)
	}
	res, err := tool.Run(context.Background(), args)
	return res.ModelContent, err
}

func (h harness) mustRead(in any) string {
	h.t.Helper()
	out, err := h.run(h.read.Tool, in)
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h harness) mustApply(in any) mutationReceipt {
	h.t.Helper()
	out, err := h.run(h.apply.Tool, in)
	if err != nil {
		h.t.Fatal(err)
	}
	var rec mutationReceipt
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		h.t.Fatal(err)
	}
	return rec
}

func (h harness) mustFail(tool agenttool.Tool, in any, substr string) {
	h.t.Helper()
	if _, err := h.run(tool, in); err == nil || (substr != "" && !strings.Contains(err.Error(), substr)) {
		h.t.Fatalf("expected error (%q) for %v, got %v", substr, in, err)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func decodeItem[T any](t *testing.T, out string) T {
	t.Helper()
	var env struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || len(env.Items) != 1 {
		t.Fatalf("items=%d err=%v out=%s", len(env.Items), err, out)
	}
	var v T
	if err := json.Unmarshal(env.Items[0], &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestConfigToolsDescriptorsAndSchemas(t *testing.T) {
	for _, withWS := range []bool{false, true} {
		cfg := &config.Config{NovaDir: t.TempDir()}
		if withWS {
			cfg.Workspace = t.TempDir()
		}
		defs, err := NewTools(cfg, 0)
		if err != nil || len(defs) != 2 {
			t.Fatalf("NewTools=%d err=%v", len(defs), err)
		}
		h := newHarness(t, cfg)
		if h.read.Descriptor.Capability != config.AgentToolConfigRead || h.read.Descriptor.Execution != agenttool.ToolExecutionParallelRead ||
			h.apply.Descriptor.Capability != config.AgentToolConfigApply || h.apply.Descriptor.Execution != agenttool.ToolExecutionConfigExclusive || h.apply.Descriptor.PostCheck != agenttool.ToolPostCheckConfigRevision {
			t.Fatalf("bad descriptors: read=%+v apply=%+v", h.read.Descriptor, h.apply.Descriptor)
		}
		descOut := h.mustRead(`{"operation":"describe"}`)
		var descs []descriptor
		if err := json.Unmarshal([]byte(descOut), &descs); err != nil {
			t.Fatal(err)
		}
		var names []any
		for _, d := range descs {
			names = append(names, d.Name)
		}
		for _, d := range defs {
			info, _ := d.Tool.Info(context.Background())
			schema, err := info.ToJSONSchema()
			if err != nil {
				t.Fatal(err)
			}
			if p, ok := schema.Properties.Get("resource"); !ok || !reflect.DeepEqual(p.Enum, names) {
				t.Errorf("%s enum=%v want=%v", info.Name, p, names)
			}
			if info.Name == "config_read" && strings.Contains(mustJSON(t, schema), `"maxItems":32`) {
				t.Fatal("config_read schema caps exact IDs")
			}
			if info.Name == "config_apply" {
				rev, _ := schema.Properties.Get("revision")
				val, _ := schema.Properties.Get("value")
				if !strings.Contains(info.Desc, "agent_profile SubAgent creates require the latest revision") || !strings.Contains(info.Desc, "agent_profile deletes require value.kind") ||
					!strings.Contains(rev.Description, "exact-scope revision") || !strings.Contains(val.Description, "agent_profile delete requires value.kind") {
					t.Fatalf("config_apply schema missing contracts")
				}
			}
		}
		for _, want := range []string{"style_reference", "narrative_style", "game_planning", "event_package", "rule_system", "state_system", "image_preset", "automation", "skill", "agent_profile"} {
			if !strings.Contains(descOut, `"name":"`+want+`"`) {
				t.Fatalf("describe missing %s", want)
			}
		}
	}
	ref, err := os.ReadFile(filepath.Join("..", "..", "..", "skills", "configuration", "references", "agent-profile.md"))
	if err != nil || !strings.Contains(string(ref), "SubAgent create requires the latest revision for the exact target scope") || !strings.Contains(string(ref), "Every delete must include `value.kind`") {
		t.Fatalf("agent-profile reference missing contracts: %v", err)
	}
}

func TestConfigReadPartialReceiptAndStyleReference(t *testing.T) {
	h := newHarness(t, nil)
	res, err := h.apply.Tool.Run(context.Background(), `{"operation":"create","resource":"style_reference","value":{"name":"Noir","filename":"noir.md","content":"# Noir"}}`)
	if err != nil {
		t.Fatal(err)
	}
	var det struct {
		Schema, Status, Resource, Operation, ID, Revision string
	}
	if err := json.Unmarshal(res.Details, &det); err != nil || det.Schema != "config.mutation_receipt.v1" || det.Status != "applied" || det.ID != ".denova/styles/noir.md" || det.Revision == "" || res.Metadata.Target != det.ID {
		t.Fatalf("bad details=%+v target=%q err=%v", det, res.Metadata.Target, err)
	}
	h.mustFail(h.apply.Tool, `{"operation":"create","resource":"style_reference","value":{"name":"Noir","filename":"noir.md","content":"dup"}}`, "")
	out := h.mustRead(m{"operation": "get", "resource": "style_reference", "ids": []string{det.ID, ".denova/styles/missing.md"}})
	var part struct {
		Items      []json.RawMessage `json:"items"`
		MissingIDs []string          `json:"missing_ids"`
		Status     string            `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &part); err != nil || len(part.Items) != 1 || !reflect.DeepEqual(part.MissingIDs, []string{".denova/styles/missing.md"}) || part.Status != "partial" {
		t.Fatalf("partial read=%s err=%v", out, err)
	}
	h.mustFail(h.read.Tool, `{"operation":"get","resource":"style_reference","ids":[".denova/styles/missing.md"]}`, "")
	updIn := m{"operation": "update", "resource": "style_reference", "id": det.ID, "revision": det.Revision, "value": m{"content": "# Updated"}}
	upd := h.mustApply(updIn)
	if upd.Revision == "" || upd.Revision == det.Revision {
		t.Fatalf("update=%+v", upd)
	}
	h.mustFail(h.apply.Tool, updIn, "")
	h.mustApply(m{"operation": "delete", "resource": "style_reference", "id": det.ID, "revision": upd.Revision})
	h.mustFail(h.apply.Tool, `{"operation":"create","resource":"automation","scope":"workspace","value":{"target":{"kind":"workspace"},"name":"R","created_at":"2026-01-01T00:00:00Z"}}`, "unknown field")
}

func TestConfigAutomationCRUDAndProjectBinding(t *testing.T) {
	ws, storeDir, outside := filepath.Join(t.TempDir(), "ws"), filepath.Join(t.TempDir(), "stores"), filepath.Join(t.TempDir(), "out")
	h := newHarness(t, &config.Config{NovaDir: t.TempDir(), ProjectID: "proj-1", Workspace: ws, ProjectStoreDir: storeDir})

	h.mustFail(h.apply.Tool, m{"operation": "create", "resource": "automation", "scope": "user", "value": m{"target": m{"kind": "user"}, "name": "Bad"}}, "")
	c := h.mustApply(m{
		"operation": "create", "resource": "automation", "scope": "workspace",
		"value": m{"target": m{"kind": "workspace", "workspace": outside}, "name": "Auto", "template": "custom_prompt", "prompt": "Review.", "session_strategy": "per_task"},
	})
	if !strings.HasPrefix(c.ID, "proj-1:") || c.Revision == "" {
		t.Fatalf("create=%+v", c)
	}
	if _, err := os.Stat(filepath.Join(storeDir, "automations", "tasks.json")); err != nil {
		t.Fatalf("missing project store file: %v", err)
	}
	for _, p := range []string{workspacelayout.Path(ws, "automations", "tasks.json"), workspacelayout.Path(outside, "automations", "tasks.json")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("leaked automation to %s", p)
		}
	}
	if out := h.mustRead(m{"operation": "get", "resource": "automation", "ids": []string{c.ID}, "scope": "workspace"}); !strings.Contains(out, `"session_strategy":"per_task"`) {
		t.Fatalf("get=%s", out)
	}
	list := h.mustRead(`{"operation":"list","resource":"automation","scope":"workspace"}`)
	for _, bad := range []string{"trigger_state", "last_run", "recent_runs", "runtime_command_id", "write_mode", "output_path", outside} {
		if strings.Contains(list, bad) {
			t.Fatalf("list leaked %q", bad)
		}
	}
	h.mustFail(h.read.Tool, `{"operation":"list","resource":"automation"}`, "")
	u := h.mustApply(m{"operation": "update", "resource": "automation", "id": c.ID, "scope": "workspace", "revision": c.Revision, "value": m{"name": "Updated"}})
	if u.Revision == "" || u.Revision == c.Revision {
		t.Fatalf("update=%+v", u)
	}
	h.mustApply(m{"operation": "delete", "resource": "automation", "id": u.ID, "scope": "workspace", "revision": u.Revision})
}

func TestAgentProfileSecretsRevisionAndCeiling(t *testing.T) {
	novaDir, ws, disabled := t.TempDir(), filepath.Join(t.TempDir(), "ws"), false
	if err := config.WriteSettingsFile(config.UserConfigPath(novaDir), config.Settings{
		OpenAIAPIKey: "top-secret",
		ModelProfiles: []config.ModelProfileSettings{{ID: "m1", APIKey: "profile-secret", Model: "model-v1"}},
		ImageAPIProfiles: []config.ImageAPIProfileSettings{{
			ID: "comfy", Provider: config.ImageProviderComfyUI, BaseURL: "http://127.0.0.1:8188",
			ComfyUI: &config.ComfyUIProfileSettings{WorkflowMode: config.ComfyUIWorkflowAPI, WorkflowName: "portrait.json", Workflow: "workflow-secret"},
		}},
		AgentPrompts:     config.AgentPromptSettings{IDE: config.AgentPromptOverride{SystemPrompt: "keep prompt"}},
		GeneralSubAgents: config.AgentGeneralSubAgentSettings{IDE: &disabled},
		SubAgents:        []config.SubAgentConfig{{ID: "researcher", Description: "Research.", SystemPrompt: "Be concise."}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := config.EnsureAgentProfiles(novaDir); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, &config.Config{NovaDir: novaDir, Workspace: ws})
	listOut := h.mustRead(`{"operation":"list","resource":"agent_profile"}`)
	for _, s := range []string{"top-secret", "profile-secret", "workflow-secret", "openai_api_key"} {
		if strings.Contains(listOut, s) {
			t.Fatalf("leaked secret %q", s)
		}
	}
	if !strings.Contains(listOut, "model-v1") || !strings.Contains(listOut, "portrait.json") || !strings.Contains(listOut, `"revisions"`) {
		t.Fatalf("missing safe fields: %s", listOut)
	}
	res := decodeItem[agentProfileReadResult](t, h.mustRead(`{"operation":"get","resource":"agent_profile","ids":["registry"],"scope":"workspace"}`))
	if res.ID != profileSnapshotID {
		t.Fatalf("id=%q", res.ID)
	}
	for _, bad := range []string{
		`{"operation":"get","resource":"agent_profile","ids":["ide"]}`,
		`{"operation":"get","resource":"agent_profile","ids":["registry"],"scope":"project"}`,
		`{"operation":"list","resource":"agent_profile","ids":["registry"]}`,
	} {
		h.mustFail(h.read.Tool, bad, "")
	}
	rev := res.Revisions.User
	for _, bad := range []m{
		{"operation": "create", "resource": "agent_profile", "scope": "user", "id": config.AgentKindIDE, "value": m{"kind": "agent", "prompt": m{"system_prompt": "x"}}},
		{"operation": "create", "resource": "agent_profile", "scope": "user", "id": config.AgentKindIDE, "revision": rev, "value": m{"kind": "agent", "prompt": m{"system_prompt": "x"}}},
		{"operation": "delete", "resource": "agent_profile", "scope": "user", "id": config.AgentKindIDE, "revision": rev},
		{"operation": "update", "resource": "agent_profile", "scope": "user", "id": config.AgentKindConfigManager, "revision": rev, "value": m{"kind": "agent", "tools": m{config.AgentToolConfigRead: true}}},
		{"operation": "update", "resource": "agent_profile", "scope": "user", "id": config.AgentKindGeneral, "revision": rev, "value": m{"kind": "agent", "tools": m{config.AgentToolEventRead: true}}},
		{"operation": "update", "resource": "agent_profile", "scope": "user", "id": config.AgentKindGeneral, "revision": rev, "value": m{"kind": "agent", "tools": m{"unknown_cap": true}}},
	} {
		h.mustFail(h.apply.Tool, bad, "")
	}
	if curRev, err := config.UserSettingsRevision(novaDir); err != nil || curRev != rev {
		t.Fatalf("rejected writes altered revision")
	}
	r1 := h.mustApply(m{"operation": "delete", "resource": "agent_profile", "scope": "user", "id": config.AgentKindIDE, "revision": rev, "value": m{"kind": "general_sub_agent"}})
	if after, _, err := config.LoadAgentProfileSettings(novaDir); err != nil || after.GeneralSubAgents.IDE != nil || after.AgentPrompts.IDE.SystemPrompt != "keep prompt" {
		t.Fatalf("general_sub_agent delete corrupted state: %+v (%v)", after, err)
	}
	r2 := h.mustApply(m{"operation": "delete", "resource": "agent_profile", "scope": "user", "id": "researcher", "revision": r1.Revision, "value": m{"kind": "sub_agent"}})
	r3 := h.mustApply(m{"operation": "create", "resource": "agent_profile", "scope": "user", "revision": r2.Revision, "value": m{"kind": "sub_agent", "sub_agent": m{"id": "analyst", "description": "Analyze.", "system_prompt": "Brief."}}})
	if r3.ID != "analyst" {
		t.Fatalf("sub_agent create=%+v", r3)
	}
	updIn := m{"operation": "update", "resource": "agent_profile", "scope": "user", "id": config.AgentKindGeneral, "revision": r3.Revision, "value": m{"kind": "agent", "tools": m{config.AgentToolFilesystemRead: true, config.AgentToolAsk: false}}}
	r4 := h.mustApply(updIn)
	h.mustFail(h.apply.Tool, updIn, "")
	r5 := h.mustApply(m{"operation": "create", "resource": "agent_profile", "scope": "user", "id": "focused-editor", "revision": r4.Revision, "value": m{"kind": "custom_agent", "custom_agent": m{"id": "focused-editor", "name": "Focused", "contract": config.AgentContractWritingPrimary, "tools": m{config.AgentToolWebSearch: false}}}})
	h.mustFail(h.apply.Tool, m{"operation": "update", "resource": "agent_profile", "scope": "user", "id": "focused-editor", "revision": r5.Revision, "value": m{"kind": "custom_agent", "custom_agent": m{"id": "focused-editor", "contract": config.AgentContractGeneralProject}}}, "immutable")
	h.mustFail(h.apply.Tool, m{"operation": "update", "resource": "agent_profile", "scope": "user", "id": "focused-editor", "revision": r5.Revision, "value": m{"kind": "custom_agent", "custom_agent": m{"id": "focused-editor", "tools": m{config.AgentToolEventRead: true}}}}, "")
}

func TestConfigSkillJSONAndPagination(t *testing.T) {
	h := newHarness(t, nil)
	h.mustApply(m{"operation": "create", "resource": "skill", "scope": "user", "value": m{"name": "research", "content": "---\nname: research\ndescription: Research.\n---\n# R\n"}})
	ref := h.mustApply(m{"operation": "create", "resource": "skill", "scope": "user", "id": "research/references/sources.md", "value": m{"content": "# Sources\n"}})
	if out := h.mustRead(m{"operation": "get", "resource": "skill", "scope": "user", "ids": []string{ref.ID}}); !strings.Contains(out, "# Sources") {
		t.Fatalf("ref get=%s", out)
	}
	updRef := h.mustApply(m{"operation": "update", "resource": "skill", "scope": "user", "id": ref.ID, "revision": ref.Revision, "value": m{"content": "# Verified\n"}})
	h.mustApply(m{"operation": "delete", "resource": "skill", "scope": "user", "id": ref.ID, "revision": updRef.Revision})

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
		c := rh.mustApply(m{"operation": "create", "resource": tc.res, "value": tc.c})
		if c.ID != tc.id || c.Revision == "" {
			t.Fatalf("%s create=%+v", tc.res, c)
		}
		updIn := m{"operation": "update", "resource": tc.res, "id": c.ID, "revision": c.Revision, "value": tc.u}
		u := rh.mustApply(updIn)
		if u.Revision == "" || u.Revision == c.Revision {
			t.Fatalf("%s update=%+v", tc.res, u)
		}
		rh.mustFail(rh.apply.Tool, updIn, "")
		rh.mustApply(m{"operation": "delete", "resource": tc.res, "id": u.ID, "revision": u.Revision})
	}

	h.mustFail(h.apply.Tool, m{"operation": "create", "resource": "event_package", "value": m{"id": "big", "name": "B", "events": []any{m{"id": "x", "type_name": "X", "enabled": true, "description_markdown": strings.Repeat("文", interactive.MaxEventCardDescriptionChars+1)}}}}, "events[0].description_markdown")
	h.mustFail(h.read.Tool, `{"operation":"get","resource":"event_package","ids":["big"]}`, "")

	// Oversized-item pagination.
	lib := teller.NewLibrary(h.cfg.NovaDir)
	var created []teller.Definition
	for _, id := range []string{"a-before", "b-large", "c-after"} {
		body := "Keep."
		if id == "b-large" {
			body = strings.Repeat("叙述🌌\"\\\n", 12000)
		}
		item, err := lib.Create(teller.Definition{ID: id, Name: id, Slots: []teller.PromptSlot{{ID: "r", Target: "system", Enabled: true, Content: body}}})
		if err != nil {
			t.Fatal(err)
		}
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
				Items      []teller.Definition `json:"items"`
				MissingIDs []string            `json:"missing_ids"`
				Processed  int                 `json:"processed"`
				Returned   int                 `json:"returned"`
				Truncated  bool                `json:"truncated"`
				NextCursor string              `json:"next_cursor"`
			}
			if err := json.Unmarshal([]byte(out), &page); err != nil {
				t.Fatal(err)
			}
			n := len(page.Items) + len(page.MissingIDs)
			if n == 0 || (req.Limit > 0 && n > req.Limit) || (req.Operation == opGet && page.Processed != n) || (req.Operation == opList && page.Returned != n) {
				t.Fatalf("bad page: %+v", page)
			}
			if len(out) > defaultToolResultMaxBytes && (n != 1 || page.Items[0].ID != "b-large") {
				t.Fatal("oversized item did not occupy own page")
			}
			items, missing = append(items, page.Items...), append(missing, page.MissingIDs...)
			if !page.Truncated {
				break
			}
			if page.NextCursor == "" || seen[page.NextCursor] {
				t.Fatal("cursor stalled")
			}
			seen[page.NextCursor], req.Cursor = true, page.NextCursor
		}
		if mustJSON(t, items) != mustJSON(t, tc.want) || !reflect.DeepEqual(missing, tc.missing) {
			t.Fatalf("pagination mismatch")
		}
	}
}

func TestLoreIndexRoundTrip(t *testing.T) {
	h := newHarness(t, nil)
	store := lore.NewStore(h.cfg.Workspace)
	get := func(res, id string) string {
		return h.mustRead(m{"operation": opGet, "resource": res, "ids": []string{id}, "scope": "workspace"})
	}
	guide := decodeItem[loreIndexDocument](t, get("lore_index", "index"))
	guide.Guide = lore.IndexGuide{
		IntroMarkdown: "Read first.",
		Groups:        []lore.IndexGroup{{ID: "harbor", Name: "Harbor", DefaultDetail: "full"}, {ID: "other", Name: "Other", DefaultDetail: "name"}},
	}
	gIn := m{"operation": opUpdate, "resource": "lore_index", "id": "index", "revision": guide.Revision, "value": guide.Guide}
	h.mustApply(gIn)
	h.mustFail(h.apply.Tool, gIn, "revision conflict")
	disabled := false
	for _, in := range []lore.ItemInput{
		{ID: "captain", Name: "Captain", Type: "character", Content: "CAPTAIN_BODY", BriefDescription: "Pilot", LoadMode: "auto", IndexMemberships: []lore.IndexMembership{{GroupID: "other", Detail: "name"}}},
		{ID: "archived", Name: "Archived", Enabled: &disabled, Content: "DISABLED_BODY", LoadMode: "resident"},
	} {
		if _, err := store.Create(in); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := store.Get("captain")
	cat := h.mustRead(m{"operation": opList, "resource": "lore_index_membership"})
	if !strings.Contains(cat, `"id":"archived"`) || strings.Contains(cat, "CAPTAIN_BODY") || strings.Contains(cat, "DISABLED_BODY") {
		t.Fatalf("bad membership catalog: %s", cat)
	}
	mem := decodeItem[loreIndexMembershipDocument](t, get("lore_index_membership", "captain"))
	next := append(mem.IndexMemberships, lore.IndexMembership{GroupID: "harbor", Detail: "inherit"})
	mIn := m{"operation": opUpdate, "resource": "lore_index_membership", "id": "captain", "revision": mem.Revision, "value": m{"index_memberships": next}}
	h.mustApply(mIn)
	h.mustFail(h.apply.Tool, mIn, "revision conflict")
	cur := decodeItem[loreIndexDocument](t, get("lore_index", "index"))
	cur.Guide.Groups = cur.Guide.Groups[1:]
	pre, _ := os.ReadFile(lore.ItemsPath(h.cfg.Workspace))
	h.mustApply(m{"operation": opUpdate, "resource": "lore_index", "id": "index", "revision": cur.Revision, "value": cur.Guide})
	backups, _ := filepath.Glob(filepath.Join(h.cfg.Workspace, "setting", "lore", "backups", "categories-index-removal-*.json"))
	if len(backups) != 1 {
		t.Fatalf("backups=%v", backups)
	}
	if b, _ := os.ReadFile(backups[0]); string(b) != string(pre) {
		t.Fatal("backup mismatch")
	}
	if after := decodeItem[loreIndexMembershipDocument](t, get("lore_index_membership", "captain")); !reflect.DeepEqual(after.IndexMemberships, before.IndexMemberships) {
		t.Fatalf("unrelated associations altered: %+v", after)
	}
	// Ensure large event collection persists without truncation.
	evs := make([]any, 30)
	for i := range evs {
		evs[i] = m{"id": fmt.Sprintf("e%02d", i), "type_name": "E", "description_markdown": "b", "enabled": true}
	}
	h.mustApply(m{"operation": "create", "resource": "event_package", "value": m{"id": "many", "name": "M", "events": evs}})
	if got := decodeItem[interactive.EventPackageModule](t, h.mustRead(`{"operation":"get","resource":"event_package","ids":["many"]}`)); len(got.Events) != 30 {
		t.Fatalf("events=%d", len(got.Events))
	}
}
