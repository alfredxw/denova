package tool

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/invopop/jsonschema"
)

func testToolDefinition(t Tool) ToolDefinition {
	return ToolDefinition{
		Tool: t,
		Descriptor: ToolDescriptor{
			Source: ToolSourceRead, Execution: ToolExecutionParallelRead, MutationScope: ToolMutationNone,
			PostCheck: ToolPostCheckNone, Recovery: ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
			ResultRetention: agentschema.ToolResultDeferred, Steering: SteeringFinishCurrent, MaxResultBytes: 1024,
		},
	}
}

func toolInfoFromSchema(t *testing.T, raw string) *agentschema.ToolInfo {
	t.Helper()
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	return &agentschema.ToolInfo{Name: "test", ParamsOneOf: agentschema.NewParamsOneOfByJSONSchema(&s)}
}

func assertIssue(t *testing.T, info *agentschema.ToolInfo, args, code, path string) {
	t.Helper()
	_, err := NormalizeToolArguments(info, args)
	var argErr *ToolArgumentsError
	if !errors.As(err, &argErr) || len(argErr.Issues) == 0 || argErr.Issues[0].Code != code || argErr.Issues[0].Path != path {
		t.Fatalf("args=%s err=%#v, want code=%q path=%q", args, err, code, path)
	}
}

func TestInferToolAndRegistry(t *testing.T) {
	type in struct {
		Name  string `json:"name" jsonschema:"description=Target name"`
		Count int    `json:"count,omitempty"`
	}
	type out struct {
		Greeting string `json:"greeting"`
	}
	tool, err := InferTool("greet", "Greet target", func(_ context.Context, v in) (out, error) {
		return out{Greeting: v.Name}, nil
	}, WithSchemaModifier(func(name string, _ reflect.Type, _ reflect.StructTag, s *jsonschema.Schema) {
		if name == "count" {
			s.Description = "modified"
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	info, _ := tool.Info(t.Context())
	s, err := info.ToJSONSchema()
	if err != nil || !slices.Contains(s.Required, "name") || slices.Contains(s.Required, "count") {
		t.Fatalf("schema=%#v err=%v", s, err)
	}
	if prop, ok := s.Properties.Get("count"); !ok || prop.Description != "modified" {
		t.Fatalf("modifier not applied: %#v", prop)
	}
	if res, err := tool.Run(t.Context(), `{"name":"denova","count":"2"}`); err != nil || res.ModelContent != `{"greeting":"denova"}` {
		t.Fatalf("res=%#v err=%v", res, err)
	}
	if _, err := tool.Run(t.Context(), `{"count":1}`); err == nil {
		t.Fatal("accepted missing required field")
	}

	strTool, _ := InferTool("echo", "echo", func(_ context.Context, v struct{ Text string `json:"text"` }) (string, error) { return v.Text, nil })
	if res, err := strTool.Run(t.Context(), `{"text":"hi"}`); err != nil || res.ModelContent != "hi" {
		t.Fatalf("strTool res=%#v err=%v", res, err)
	}

	reg, err := NewRegistry(t.Context(), testToolDefinition(tool), testToolDefinition(strTool))
	if err != nil {
		t.Fatal(err)
	}
	if infos := reg.Schemas(); len(infos) != 2 || infos[0].Name != "greet" || infos[1].Name != "echo" {
		t.Fatalf("order=%#v", infos)
	}
	if _, ok := reg.Lookup("echo"); !ok {
		t.Fatal("echo not found")
	}
	if err := reg.Register(t.Context(), testToolDefinition(tool)); err == nil {
		t.Fatal("accepted duplicate")
	}
}

func TestNormalizeToolArguments(t *testing.T) {
	type constrained struct {
		Count int    `json:"count" jsonschema:"minimum=2,maximum=6,multipleOf=2"`
		Code  string `json:"code" jsonschema:"pattern=^[A-Z]{3}$"`
	}
	info, err := GoStruct2ToolInfo[constrained]("constrained", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, valid := range []string{
		`{"count":"4","code":"ABC"}`,
		`{"count":4,"code":"ABC"}}`,
		`{count: 4, code: 'ABC'}`,
		`{"count":4,"code":"ABC"`,
		"```json\n{\"count\":4,\"code\":\"ABC\"}\n```",
	} {
		if got, err := NormalizeToolArguments(info, valid); err != nil || got != `{"code":"ABC","count":4}` {
			t.Fatalf("valid=%q got=%q err=%v", valid, got, err)
		}
	}
	for _, tc := range []struct{ args, want string }{
		{`{"count":0,"code":"ABC"}`, "minimum"},
		{`{"count":8,"code":"ABC"}}`, "maximum"},
		{`{"count":3,"code":"ABC"}`, "multiple"},
		{`{"count":4,"code":"abc"}`, "pattern"},
	} {
		if _, err := NormalizeToolArguments(info, tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("args=%s err=%v want %q", tc.args, err, tc.want)
		}
	}

	strict := toolInfoFromSchema(t, `{"type":"object","properties":{"count":{"type":"integer"},"enabled":{"type":"boolean"},"mode":{"type":"string","default":"safe"}},"required":["count","enabled","mode"],"additionalProperties":false}`)
	got, err := NormalizeToolArguments(strict, `{"count":"12","enabled":"false","extra":"ignored"}`)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(got), &m)
	if !reflect.DeepEqual(m, map[string]any{"count": float64(12), "enabled": false, "mode": "safe"}) {
		t.Fatalf("got=%#v", m)
	}
	assertIssue(t, toolInfoFromSchema(t, `{"type":"object","properties":{"paths":{"type":"array","items":{"type":"string"}}},"additionalProperties":false}`), `{"pattern":"legacy"}`, "unsupported_arguments", "$")
	enumInfo := toolInfoFromSchema(t, `{"type":"object","properties":{"kind":{"type":"integer","enum":[1,2]},"paths":{"type":"array","items":{"type":"string"}}},"required":["kind","paths"],"additionalProperties":false}`)
	assertIssue(t, enumInfo, `{"kind":"1","paths":["a.md"]}`, "type_conflict", "$.kind")
	assertIssue(t, enumInfo, `{"kind":1,"paths":"a.md"}`, "type_conflict", "$.paths")
	numInfo := toolInfoFromSchema(t, `{"type":"object","properties":{"count":{"type":"integer"}},"required":["count"]}`)
	assertIssue(t, numInfo, `{"count":"2/1"}`, "type_conflict", "$.count")
	assertIssue(t, numInfo, `{"count":"+2"}`, "type_conflict", "$.count")
	assertIssue(t, numInfo, `{}`, "missing_required", "$.count")
	if got, err := NormalizeToolArguments(numInfo, `{"count":1e2}`); err != nil || got != `{"count":100}` {
		t.Fatalf("integral exponent=%q err=%v", got, err)
	}
	branchInfo := toolInfoFromSchema(t, `{"oneOf":[{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]},{"type":"object","properties":{"b":{"type":"string"}},"required":["b"]}]}`)
	assertIssue(t, branchInfo, `{"a":"x","b":"y"}`, "branch_ambiguity", "$")
}

func TestToolDescriptorAndToolsets(t *testing.T) {
	if _, err := (ToolPresentation{Call: "unknown"}).Normalize(); err == nil {
		t.Fatal("accepted unknown presentation")
	}
	base := ToolDescriptor{
		Source: ToolSource("product.lore_db-v2"), Execution: ToolExecutionParallelRead, MutationScope: ToolMutationNone,
		PostCheck: ToolPostCheckNone, Recovery: ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: SteeringFinishCurrent, MaxResultBytes: 1024,
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid descriptor rejected: %v", err)
	}
	badExec := base
	badExec.MutationScope = ToolMutationWorkspace
	if err := badExec.Validate(); err == nil {
		t.Fatal("parallel read accepted workspace mutation")
	}
	badPost := base
	badPost.Execution, badPost.MutationScope, badPost.PostCheck = ToolExecutionWorkspaceExclusive, ToolMutationWorkspace, ToolPostCheckConfigRevision
	if err := badPost.Validate(); err == nil {
		t.Fatal("mismatched post check accepted")
	}
	badWait := base
	badWait.Execution, badWait.MutationScope, badWait.Recovery, badWait.Steering = ToolExecutionWorkspaceExclusive, ToolMutationWorkspace, ToolRecoveryReconcilable, SteeringInterruptibleWait
	if err := badWait.Validate(); err == nil {
		t.Fatal("interruptible wait accepted mutating tool")
	}
	noRetention := base
	noRetention.ResultRetention = ""
	if err := noRetention.Validate(); err == nil {
		t.Fatal("missing result retention accepted")
	}

	tool, _ := InferTool("id_contract", "id", func(context.Context, struct{}) (string, error) { return "ok", nil })
	d1, d2 := testToolDefinition(tool), testToolDefinition(tool)
	d1.ImplementationIdentity = agentschema.CapabilityIdentity{Kind: "test.impl", Version: 1, ConfigHash: "one"}
	d2.ImplementationIdentity = agentschema.CapabilityIdentity{Kind: "test.impl", Version: 1, ConfigHash: "two"}
	s1, err := StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "test.static", Version: 1}, d1)
	s2, err2 := StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "test.static", Version: 1}, d2)
	if err != nil || err2 != nil || s1.Identity() == s2.Identity() {
		t.Fatalf("implementation identity did not change toolset identity: err=%v/%v", err, err2)
	}
	if _, err := StaticToolsIdentified(agentschema.CapabilityIdentity{}); err == nil {
		t.Fatal("accepted empty toolset identity")
	}
	if _, err := StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "k", Version: 1}, ToolDefinition{}); err == nil {
		t.Fatal("accepted empty tool definition")
	}
	if _, err := CombineToolsets(s1, badToolset{}); err == nil {
		t.Fatal("combined invalid child toolset")
	}
	if _, err := CallNestedTools(t.Context(), []NestedToolCall{{Name: "read", Arguments: json.RawMessage(`{}`)}}); err == nil {
		t.Fatal("nested tools allowed outside execution")
	}
	var payload struct {
		Schema, Status, Message string
		AutomaticRetry          bool `json:"automatic_retry"`
	}
	if err := json.Unmarshal([]byte(UnknownToolEffectResult), &payload); err != nil || payload.Schema != "agent.tool_result.recovery.v1" || payload.Status != "effect_unknown" || payload.AutomaticRetry || payload.Message == "" {
		t.Fatalf("unknown tool effect protocol=%#v err=%v", payload, err)
	}
}

type badToolset struct{}

func (badToolset) Identity() agentschema.CapabilityIdentity                  { return agentschema.CapabilityIdentity{} }
func (badToolset) PrepareTools(context.Context, ToolRequest) ([]ToolDefinition, error) { return nil, nil }

func TestNormalizeToolResult(t *testing.T) {
	desc := ToolDescriptor{
		Source: ToolSourceRead, Execution: ToolExecutionParallelRead, MutationScope: ToolMutationNone,
		PostCheck: ToolPostCheckNone, Recovery: ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: SteeringFinishCurrent, MaxResultBytes: 256,
	}
	res, err := NormalizeToolResult(agentschema.ToolResult{
		ModelContent: strings.Repeat("m", 400), DisplayContent: "short display",
		Details: json.RawMessage(`{"ok":true}`), Status: agentschema.ToolResultSuccess,
	}, desc)
	if err != nil || !res.Metadata.ModelTruncated || res.Metadata.DisplayTruncated || res.DisplayContent != "short display" || len(res.ModelContent) > desc.MaxResultBytes {
		t.Fatalf("isolated projection failed: %#v err=%v", res, err)
	}
	if _, err := NormalizeToolResult(agentschema.ToolResult{Status: agentschema.ToolResultSuccess, SyntheticReason: agentschema.ToolSyntheticUnknownTool}, desc); err == nil {
		t.Fatal("accepted synthetic success")
	}
	if _, err := NormalizeToolResult(agentschema.ToolResult{Status: agentschema.ToolResultSuccess, Details: json.RawMessage(`{bad`)}, desc); err == nil {
		t.Fatal("accepted invalid details json")
	}
	if _, err := NormalizeToolResult(agentschema.ToolResult{Status: agentschema.ToolResultSuccess, Artifacts: []agentschema.ToolArtifactRef{{ID: "a", ReadablePath: "p.txt", ContentType: "text/plain", Purpose: "bad"}}}, desc); err == nil {
		t.Fatal("accepted invalid artifact purpose")
	}
	// Context hints redaction and truncation.
	hinted, err := NormalizeToolResult(agentschema.ToolResult{
		Status: agentschema.ToolResultSuccess, ModelContent: "ok",
		ContextHints: &agentschema.ToolResultContextHints{
			ContextValue: agentschema.ToolResultContextDiscardable,
			Recovery: agentschema.ToolResultRecoveryHint{
				Kind:      agentschema.ToolResultRecoveryRead,
				Reference: map[string]any{"path": "chapter.md", "api_key": "secret-123", "token": "Bearer abc"},
			},
		},
	}, desc)
	if err != nil || hinted.ContextHints == nil || hinted.ContextHints.Recovery.Reference["api_key"] == "secret-123" || hinted.ContextHints.Recovery.Reference["token"] == "Bearer abc" {
		t.Fatalf("hints not redacted: %#v err=%v", hinted.ContextHints, err)
	}
	// Artifact contract without digest and metadata ceiling.
	artRes, err := NormalizeToolResult(agentschema.ToolResult{
		Status: agentschema.ToolResultSuccess, ModelContent: "ok",
		Artifacts: []agentschema.ToolArtifactRef{{ID: "art-1", ReadablePath: "out.log", ContentType: "text/plain", EstimatedBytes: 800, Complete: true, Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput}},
	}, desc)
	if err != nil || len(artRes.Artifacts) != 1 || artRes.Artifacts[0].EstimatedTokens <= 0 {
		t.Fatalf("artifact=%#v err=%v", artRes.Artifacts, err)
	}
}
