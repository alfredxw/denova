package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentscript "github.com/alfredxw/denova/agent/tool/script"
	"github.com/invopop/jsonschema"
)

const ScriptToolName = "script"

type ScriptConfig struct {
	Engine         *agentscript.Engine
	MaxResultBytes int
	Timeout        time.Duration
}

func Script(config ScriptConfig) (agenttool.ToolDefinition, error) {
	if config.Engine == nil {
		return agenttool.ToolDefinition{}, errors.New("Script Tool requires an Engine")
	}
	if config.MaxResultBytes <= 0 {
		return agenttool.ToolDefinition{}, errors.New("Script Tool result limit must be positive")
	}
	if config.Timeout < 0 {
		return agenttool.ToolDefinition{}, errors.New("Script Tool timeout cannot be negative")
	}
	schema := &jsonschema.Schema{}
	if err := json.Unmarshal([]byte(`{"type":"object","additionalProperties":false,"required":["source"],"properties":{"source":{"type":"string","minLength":1,"description":"Synchronous JavaScript function body to execute."},"input":{"type":"object","description":"Optional JSON input exposed to the script as input."}}}`), schema); err != nil {
		return agenttool.ToolDefinition{}, fmt.Errorf("build script schema: %w", err)
	}
	return agenttool.ToolDefinition{
		Tool: &scriptTool{
			name: ScriptToolName,
			description: "Execute a synchronous JavaScript function body that orchestrates the tools available to this Agent. " +
				"Use ctx.tools.call(name, input) for one call and ctx.tools.parallel(calls) for an ordered batch. " +
				"Each call returns {tool, ok, status, output, truncated, artifacts, reason}. " +
				"Return one JSON-compatible value. Scripts cannot invoke the script tool recursively.",
			schema: schema, engine: config.Engine, timeout: config.Timeout,
		},
		Descriptor: agenttool.ToolDescriptor{
			Source: agenttool.ToolSourceOther, Capability: ScriptToolName, Execution: agenttool.ToolExecutionChild,
			MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
			Recovery: agenttool.ToolRecoveryNonIdempotent, ResultProjection: agentschema.ToolResultBoundedModelContext,
			ResultRetention: agentschema.ToolResultProtected, Steering: agenttool.SteeringFinishCurrent,
			MaxResultBytes: config.MaxResultBytes, Presentation: agenttool.UniformToolPresentation(agenttool.ToolPresentationScript),
		},
		ImplementationIdentity: agentschema.CapabilityIdentity{Kind: "tools.script", Version: agentscript.ContractVersion},
	}, nil
}

type scriptTool struct {
	name, description string
	schema            *jsonschema.Schema
	engine            *agentscript.Engine
	timeout           time.Duration
}

func (tool *scriptTool) Info(context.Context) (*agentschema.ToolInfo, error) {
	if tool == nil || tool.engine == nil || tool.schema == nil {
		return nil, errors.New("Script Tool is not configured")
	}
	return &agentschema.ToolInfo{Name: tool.name, Desc: tool.description, ParamsOneOf: agentschema.NewParamsOneOfByJSONSchema(tool.schema)}, nil
}

type scriptToolStackKey struct{}

func (tool *scriptTool) Run(ctx context.Context, arguments string, _ ...agenttool.ToolOption) (agentschema.ToolResult, error) {
	if tool == nil || tool.engine == nil {
		return agentschema.ToolResult{}, errors.New("Script Tool is not configured")
	}
	stack, _ := ctx.Value(scriptToolStackKey{}).([]string)
	if slices.Contains(stack, tool.name) {
		return agenttool.SyntheticToolResult(
			agentschema.ToolResultBlocked, agentschema.ToolSyntheticPolicyBlocked,
			fmt.Sprintf("Script Tool %q cannot call itself directly or indirectly.", tool.name),
		), nil
	}
	ctx = context.WithValue(ctx, scriptToolStackKey{}, append(append([]string(nil), stack...), tool.name))
	var req struct {
		Source string          `json:"source"`
		Input  json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal([]byte(arguments), &req); err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("decode script arguments: %w", err)
	}
	if len(req.Input) == 0 {
		req.Input = json.RawMessage(`{}`)
	}
	program, diagnostics := tool.engine.Compile(ctx, agentscript.Source{Name: "script.js", Code: req.Source})
	if len(diagnostics) != 0 {
		return scriptErrorResult(struct {
			Error       string                   `json:"error"`
			Diagnostics []agentscript.Diagnostic `json:"diagnostics"`
		}{"Script compilation failed.", diagnostics}, "Script compilation failed."), nil
	}
	runCtx, stop := ctx, func() {}
	if tool.timeout > 0 {
		runCtx, stop = context.WithTimeout(ctx, tool.timeout)
	}
	defer stop()
	host := &scriptHost{}
	run, err := tool.engine.Run(runCtx, program, host, req.Input)
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	if host.effectUnknown {
		return agenttool.SyntheticToolResult(
			agentschema.ToolResultBlocked, agentschema.ToolSyntheticEffectUnknown,
			"A nested tool may have changed state without a confirmed receipt; inspect the recorded tool call before retrying.",
		), nil
	}
	if run.Failure != nil {
		return scriptErrorResult(struct {
			Error *agentscript.Failure `json:"error"`
			Logs  []string             `json:"logs,omitempty"`
		}{run.Failure, run.Logs}, run.Failure.Message), nil
	}
	model := string(run.Value)
	res := agentschema.TextToolResult(model)
	if len(run.Logs) != 0 {
		res.DisplayContent = strings.Join(run.Logs, "\n") + "\n\n" + model
	}
	if details, err := json.Marshal(run); err == nil {
		res.Details = details
	}
	return res, nil
}

func scriptErrorResult(payload any, fallback string) agentschema.ToolResult {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return agenttool.ToolErrorResult(fallback, fallback)
	}
	res := agenttool.ToolErrorResult(string(encoded), string(encoded))
	res.Details = encoded
	return res
}

type scriptHost struct{ effectUnknown bool }

func (host *scriptHost) CallTools(ctx context.Context, calls []agentscript.Call) ([]agentscript.Outcome, error) {
	outcomes := make([]agentscript.Outcome, len(calls))
	allowed := make([]agenttool.NestedToolCall, 0, len(calls))
	indices := make([]int, 0, len(calls))
	for i, call := range calls {
		if strings.TrimSpace(call.Name) == ScriptToolName {
			msg, _ := json.Marshal("Scripts cannot invoke the immediate script tool.")
			outcomes[i] = agentscript.Outcome{
				Tool: call.Name, Status: string(agentschema.ToolResultBlocked),
				Output: msg, Reason: string(agentschema.ToolSyntheticPolicyBlocked),
			}
			continue
		}
		indices = append(indices, i)
		allowed = append(allowed, agenttool.NestedToolCall{Name: call.Name, Arguments: call.Arguments})
	}
	if len(allowed) == 0 {
		return outcomes, nil
	}
	nested, err := agenttool.CallNestedTools(ctx, allowed)
	if err != nil {
		return nil, err
	}
	if len(nested) != len(allowed) {
		return nil, fmt.Errorf("nested executor returned %d outcomes for %d calls", len(nested), len(allowed))
	}
	for offset, res := range nested {
		if res.Reason == agentschema.ToolSyntheticEffectUnknown {
			host.effectUnknown = true
		}
		artifacts := make([]agentscript.Artifact, len(res.Artifacts))
		for j, a := range res.Artifacts {
			artifacts[j] = agentscript.Artifact{ID: a.ID, ReadablePath: a.ReadablePath, ContentType: a.ContentType, Complete: a.Complete}
		}
		outcomes[indices[offset]] = agentscript.Outcome{
			Tool: res.Name, OK: res.Status == agentschema.ToolResultSuccess, Status: string(res.Status),
			Output: append(json.RawMessage(nil), res.Output...), Truncated: res.Truncated,
			Artifacts: artifacts, Reason: string(res.Reason),
		}
	}
	return outcomes, nil
}
