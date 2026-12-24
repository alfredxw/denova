package agentprofile

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"denova/config"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type profileTestTool struct{ info *agentschema.ToolInfo }

func (t *profileTestTool) Info(context.Context) (*agentschema.ToolInfo, error) { return t.info, nil }
func (*profileTestTool) Run(context.Context, string, ...agenttool.ToolOption) (agentschema.ToolResult, error) {
	return agentschema.TextToolResult("ok"), nil
}

func TestCustomAgentProfileProjections(t *testing.T) {
	cfg := &config.Config{
		ActiveCustomAgentID: "writer",
		CustomAgents: []config.CustomAgentConfig{{
			ID: "writer", Name: "Writer", Contract: config.AgentContractWritingPrimary,
			ContextBindings: []config.AgentContextBinding{
				{ID: "style", Purpose: "style", Slot: config.AgentContextSlotStable, Content: "restrained", HardLimitBytes: 1024},
				{ID: "state", Purpose: "state", Slot: config.AgentContextSlotSession, Content: "chapter 3", HardLimitBytes: 1024},
				{ID: "request", Purpose: "turn", Slot: config.AgentContextSlotTurn, Content: "short", HardLimitBytes: 1024},
				{ID: "draft", Purpose: "empty", Slot: config.AgentContextSlotStable, Content: "", HardLimitBytes: 1024},
			},
			ToolGuidance: map[string]string{"read": "Read outline first."},
			Delegation:   config.AgentDelegationPolicy{Mode: config.AgentDelegationSelected, AgentIDs: []string{"continuity", generalPurposeAgentID, "missing"}},
		}},
	}
	frags, err := ContextSource(cfg, config.AgentKindIDE).Materialize(context.Background(), agentcontext.ContextRequest{})
	if err != nil || len(frags) != 3 ||
		frags[0].Stability != agentschema.ContextStablePrefix || frags[0].Placement != agentschema.ContextLeadingMessage ||
		frags[1].Stability != agentschema.ContextSessionState || frags[1].StateID != "custom-agent:writer:state" ||
		frags[2].Stability != agentschema.ContextTurn || frags[2].Placement != agentschema.ContextFinalUserPrefix {
		t.Fatalf("frags=%#v err=%v", frags, err)
	}

	orig := &profileTestTool{info: &agentschema.ToolInfo{Name: "read", Desc: "Read canonical.", ParamsOneOf: agentschema.NewParamsOneOfByParams(map[string]*agentschema.ParameterInfo{"path": {Type: "string"}})}}
	def := agenttool.ToolDefinition{Tool: orig, Descriptor: agenttool.ToolDescriptor{Source: agenttool.ToolSourceRead, Capability: config.AgentToolFilesystemRead}, ImplementationIdentity: agentschema.CapabilityIdentity{Kind: "test.read", Version: 1, ConfigHash: "s"}}
	resolved, err := ApplyToolGuidance(context.Background(), cfg, config.AgentKindIDE, []agenttool.ToolDefinition{def})
	if err != nil || len(resolved) != 1 || resolved[0].Tool == orig || !reflect.DeepEqual(resolved[0].Descriptor, def.Descriptor) || resolved[0].ImplementationIdentity != def.ImplementationIdentity {
		t.Fatalf("resolved=%#v err=%v", resolved, err)
	}
	if info, err := resolved[0].Tool.Info(context.Background()); err != nil || !strings.Contains(info.Desc, "Read canonical.") || !strings.Contains(info.Desc, "Read outline first.") || orig.info.Desc != "Read canonical." {
		t.Fatalf("info=%#v err=%v", info, err)
	}

	filtered := FilterSubAgents(cfg, config.AgentKindIDE, []config.SubAgentConfig{{ID: "continuity"}, {ID: "research"}})
	if len(filtered) != 1 || filtered[0].ID != "continuity" || !IncludeGeneralSubAgent(cfg, config.AgentKindIDE, false) {
		t.Fatalf("delegation filtered=%#v", filtered)
	}
}
