package conversationconfig

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"denova/config"
)

func unmarshalPatch(t *testing.T, body string) Patch {
	t.Helper()
	var p Patch
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatalf("unmarshal %s: %v", body, err)
	}
	return p
}

func TestExternalConversationPatchAndIsolation(t *testing.T) {
	rt := &config.Config{AgentRuntimes: config.AgentRuntimeSettings{IDE: &config.RuntimePreferences{
		Selected: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "writing-model"},
	}}}
	sel, err := DefaultWithCustomAgent(rt, config.AgentKindIDE, "")
	if err != nil {
		t.Fatal(err)
	}
	sel.ProfileID, sel.ThinkingLevel = "removed-native-profile", "old-native-value"
	if err := Apply(rt, sel); err != nil || !reflect.DeepEqual(rt.ActiveAgentRuntime, sel.Runtime) {
		t.Fatalf("apply=%v active=%#v", err, rt.ActiveAgentRuntime)
	}
	native := config.RuntimeSelection{Kind: config.RuntimeNative}
	if _, err := Merge(rt, sel, Patch{Runtime: &native}); err == nil {
		t.Fatal("switching to Native must validate model")
	}
	for _, field := range []string{"profile_id", "thinking_level", "approval_mode"} {
		if _, err := Merge(rt, sel, unmarshalPatch(t, `{"`+field+`":"ask"}`)); !errors.Is(err, ErrRuntimeCapabilityUnsupported) {
			t.Fatalf("inactive field %s accepted: %v", field, err)
		}
	}

	base := Config{AgentKind: config.AgentKindIDE, ProfileID: "default", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalAsk}
	for _, raw := range []string{`{"runtime":null}`, `{"runtime":{"kind":"codex","codex":{"model":"x","unknown":true}}}`} {
		var p Patch
		if err := json.Unmarshal([]byte(raw), &p); err == nil {
			t.Fatalf("invalid patch accepted: %s", raw)
		}
	}
	for _, raw := range []string{`{"runtime":{"kind":"unknown"}}`, `{"runtime":{"kind":"native","codex":{"model":"x"}}}`, `{"runtime":{"kind":"codex"}}`} {
		if _, err := Merge(&config.Config{}, base, unmarshalPatch(t, raw)); err == nil {
			t.Fatalf("invalid branch accepted: %s", raw)
		}
	}
	p := unmarshalPatch(t, `{"runtime":{"kind":"codex","codex":{"model":"x"}}}`)
	next, err := Merge(&config.Config{}, base, p)
	if err != nil || next.ProfileID != base.ProfileID || base.Runtime != nil {
		t.Fatalf("next=%+v err=%v", next, err)
	}
	p.Runtime.Codex.Model = "mutated"
	if next.Engine().Codex.Model != "x" {
		t.Fatal("snapshot aliases patch")
	}
	game := base
	game.AgentKind = config.AgentKindInteractiveStory
	if selected, err := Merge(&config.Config{}, game, p); err != nil || selected.Engine().Kind != config.RuntimeCodex {
		t.Fatalf("game selection=%+v err=%v", selected, err)
	}
}

func TestCLIRuntimeModelPatchesRemainAtomicAndDetached(t *testing.T) {
	for _, engine := range []config.RuntimeID{config.RuntimeCodex, config.RuntimeClaude, config.RuntimeGrok, config.RuntimeAntigravity} {
		e := string(engine)
		for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral, config.AgentKindInteractiveStory} {
			t.Run(e+"/"+kind, func(t *testing.T) {
				initial := unmarshalPatch(t, `{"runtime":{"kind":"`+e+`","`+e+`":{"model":"first","effort":"high"}}}`)
				base := Config{AgentKind: kind, ProfileID: "dormant", Runtime: initial.Runtime}
				patch := unmarshalPatch(t, `{"`+e+`":{"model":"second"}}`)
				next, err := Merge(&config.Config{}, base, patch)
				if err != nil || next.ProfileID != base.ProfileID {
					t.Fatalf("merge=%+v err=%v", next, err)
				}
				clone := next.Clone()
				switch engine {
				case config.RuntimeCodex:
					clone.Runtime.Codex.Model = "changed"
				case config.RuntimeClaude:
					clone.Runtime.Claude.Model = "changed"
				case config.RuntimeGrok:
					clone.Runtime.Grok.Model = "changed"
				case config.RuntimeAntigravity:
					clone.Runtime.Antigravity.Model = "changed"
				}
				if reflect.DeepEqual(clone, next) {
					t.Fatal("clone aliases snapshot")
				}
				for _, bad := range []string{
					`{"` + e + `":{}}`, `{"` + e + `":{"model":" "}}`,
					`{"` + e + `":{"model":"x"},"runtime":{"kind":"` + e + `","` + e + `":{"model":"y"}}}`,
					`{"` + e + `":{"model":"x"},"custom_agent_id":"other"}`,
					`{"` + e + `":{"model":"x"},"thinking_level":"high"}`,
				} {
					if _, err := Merge(&config.Config{}, base, unmarshalPatch(t, bad)); err == nil {
						t.Fatalf("invalid patch accepted: %s", bad)
					}
				}
				base.Runtime = nil
				if _, err := Merge(&config.Config{}, base, patch); !errors.Is(err, ErrRuntimeCapabilityUnsupported) {
					t.Fatalf("model patch switched Native: %v", err)
				}
			})
		}
		for _, raw := range []string{`{"` + e + `":null}`, `{"` + e + `":{"model":"x","unknown":true}}`} {
			var p Patch
			if err := json.Unmarshal([]byte(raw), &p); err == nil {
				t.Fatalf("invalid shape accepted: %s", raw)
			}
		}
	}
	if _, err := Merge(&config.Config{}, Config{AgentKind: config.AgentKindGeneral, Runtime: &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "opus"}}}, unmarshalPatch(t, `{"claude":{"model":"sonnet"},"codex":{"model":"other"}}`)); err == nil {
		t.Fatal("multi-engine patch accepted")
	}
}

func TestCustomAgentSnapshotCaptureArchiveAndLegacyDefault(t *testing.T) {
	disabled := false
	rt := &config.Config{
		AgentModels:   config.AgentModelSettings{IDE: config.AgentModelOverride{ProfileID: "default", ThinkingLevel: "low"}},
		AgentRuntimes: config.AgentRuntimeSettings{IDE: &config.RuntimePreferences{Selected: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "built-in"}}},
		CustomAgents: []config.CustomAgentConfig{
			{ID: "writer", Name: "Writer", Contract: config.AgentContractWritingPrimary, Model: config.AgentModelOverride{ThinkingLevel: "high"}, Instructions: "ORIGINAL", Tools: config.AgentToolOverride{config.AgentToolWebSearch: false}},
			{ID: "retired", Name: "Retired", Contract: config.AgentContractWritingPrimary, Enabled: &disabled},
		},
	}
	native, err := DefaultWithCustomAgent(rt, config.AgentKindIDE, "writer")
	if err != nil || native.Engine().Kind != config.RuntimeNative || native.ThinkingLevel != "high" || native.CustomAgent == nil {
		t.Fatalf("custom native=%+v err=%v", native, err)
	}
	if _, err := DefaultWithCustomAgent(rt, config.AgentKindGeneral, "writer"); err == nil {
		t.Fatal("wrong kind accepted")
	}
	rt.CustomAgents[0].Instructions, rt.CustomAgents[0].Tools[config.AgentToolWebSearch] = "CHANGED", true
	if err := Apply(rt, native); err != nil || rt.AgentPrompts.IDE.FlowPrompt != "ORIGINAL" || rt.AgentTools.IDE[config.AgentToolWebSearch] {
		t.Fatalf("followed changed library: err=%v prompt=%q tools=%#v", err, rt.AgentPrompts.IDE.FlowPrompt, rt.AgentTools.IDE)
	}

	rt.CustomAgents[0].Runtime = &config.RuntimePreferences{Selected: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "custom"}}
	ext, err := DefaultWithCustomAgent(rt, config.AgentKindIDE, "writer")
	if err != nil {
		t.Fatal(err)
	}
	rt.CustomAgents[0].Runtime.Codex.Model, ext.Runtime.Codex.Model = "later", "session"
	if err := Apply(rt, ext); err != nil || rt.ActiveAgentRuntime.Codex.Model != "session" || ext.CustomAgent.Runtime.Codex.Model != "custom" {
		t.Fatalf("external custom apply=%v", err)
	}
	if legacy := LegacyDefault(rt, config.AgentKindIDE); legacy.Runtime != nil || legacy.Engine().Kind != config.RuntimeNative {
		t.Fatal("legacy followed external defaults")
	}

	retired := Config{AgentKind: config.AgentKindIDE, CustomAgentID: "retired", ProfileID: "default", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalAsk}
	if Validate(rt, retired, config.AgentKindIDE) == nil || ValidatePersisted(rt, retired, config.AgentKindIDE) != nil || Apply(rt, retired) != nil {
		t.Fatal("archived custom agent validation mismatch")
	}
}
