package toolruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"denova/config"
	"denova/internal/agents/configresource"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/toolartifact"
	"denova/internal/interactive/teller"

	"github.com/alfredxw/denova/agent"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	sdktool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
	publicresult "github.com/alfredxw/denova/agent/tool/result"
)

type observerMW struct {
	*agentmiddleware.BaseMiddleware
	obs *agentrun.Observer
}

func (m *observerMW) WrapToolCall(_ context.Context, ep agentmiddleware.ToolCallEndpoint, _ *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	return func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		return ep(agentrun.ContextWithObserver(ctx, m.obs), args, opts...)
	}, nil
}

type scriptedModel struct {
	calls    atomic.Int32
	messages []*agentschema.Message
	first    []agentschema.ToolCall
	repeat   bool
}

func (m *scriptedModel) Generate(_ context.Context, msgs []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	m.messages = msgs
	if m.calls.Add(1) == 1 || m.repeat {
		return agentschema.AssistantMessage("", m.first), nil
	}
	return agentschema.AssistantMessage("done", nil), nil
}

func (m *scriptedModel) Stream(ctx context.Context, msgs []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := m.Generate(ctx, msgs, opts...)
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), err
}

func runPublicLifecycle(t *testing.T, def agent.Definition, obs *agentrun.Observer) (agent.Result, error, map[string]agentschema.ToolResult) {
	t.Helper()
	def.Middlewares = append([]agentmiddleware.Middleware{&observerMW{&agentmiddleware.BaseMiddleware{}, obs}}, def.Middlewares...)
	def.Permission = agentpermission.FullAccess()
	owner, err := agent.New(context.Background(), def)
	noErr(t, err)
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	run, err := owner.Run(context.Background(), agent.Input{Text: "run", IdempotencyKey: "lifecycle-test"})
	noErr(t, err)
	results := map[string]agentschema.ToolResult{}
	for ev := range run.Events() {
		if fin, ok := ev.Payload.(agentevent.ToolFinished); ok && fin.Projection != nil {
			results[fin.Name] = *fin.Projection
		}
	}
	res, err := run.Wait(context.Background())
	return res, err, results
}

type memArtifactStore struct {
	req     sdktool.ToolArtifactRequest
	content strings.Builder
}

func (s *memArtifactStore) BeginToolArtifact(_ context.Context, req sdktool.ToolArtifactRequest) (sdktool.ToolArtifactWriter, error) {
	s.req = req
	s.content.Reset()
	return &memArtifactWriter{s}, nil
}
func (*memArtifactStore) VerifyToolArtifact(context.Context, agentschema.ToolArtifactRef, sdktool.ToolArtifactRequest) error {
	return errors.New("not verified")
}

type memArtifactWriter struct{ s *memArtifactStore }

func (w *memArtifactWriter) Write(p []byte) (int, error) { return w.s.content.Write(p) }
func (*memArtifactWriter) Abort() error                  { return nil }
func (w *memArtifactWriter) Commit() (agentschema.ToolArtifactRef, error) {
	return agentschema.ToolArtifactRef{
		ID: "art-42", Purpose: w.s.req.Purpose, ReadablePath: ".denova/artifacts/session/call-42.log",
		ContentType: "text/plain; charset=utf-8", EstimatedBytes: int64(w.s.content.Len()),
		EstimatedTokens: (w.s.content.Len() + 3) / 4, Complete: true,
	}, nil
}

func TestConfigReadLargeResultSurvivesNativeProcessingAndFileRead(t *testing.T) {
	const limit, args = 128 << 10, `{"operation":"get","resource":"narrative_style","ids":["large"]}`
	cfg := &config.Config{NovaDir: t.TempDir(), Workspace: t.TempDir()}
	_, err := teller.NewLibrary(cfg.NovaDir).Create(teller.Definition{
		ID: "large", Name: "Large narrative style",
		Slots: []teller.PromptSlot{
			{ID: "active", Target: "system", Enabled: true, Content: strings.Repeat("叙述🌌\"\\\n", 12000)},
			{ID: "disabled", Target: "system", Content: "Preserve this disabled rule."},
		},
	})
	noErr(t, err)
	defs, err := configresource.NewTools(cfg, limit)
	noErr(t, err)
	toolset, err := sdktool.StaticTools(defs...)
	noErr(t, err)
	for _, available := range []bool{true, false} {
		t.Run(fmt.Sprintf("store_%t", available), func(t *testing.T) {
			model := &scriptedModel{first: []agentschema.ToolCall{{ID: "c1", Type: "function", Function: agentschema.FunctionCall{Name: "config_read", Arguments: args}}}}
			def := agent.Definition{
				Name: "large-config-read", Model: model, Tools: toolset,
				Middlewares:     []agentmiddleware.Middleware{NewOrchestratorMiddleware(OrchestratorConfig{AgentKind: config.AgentKindGeneral, Workspace: cfg.Workspace, ToolResultMaxBytes: limit})},
				ResultProcessor: publicresult.Standard(publicresult.Policy{MaxBytes: limit}),
			}
			store, _ := toolartifact.NewStateStore(t.TempDir(), "config-read")
			if available {
				def.Artifacts, _ = sdktool.IdentifyToolArtifactStorage(store, agentschema.CapabilityIdentity{Kind: "test.config_artifacts", Version: 1})
			}
			outcome, runErr, results := runPublicLifecycle(t, def, agentrun.NewObserver(nil, ""))
			if !available {
				if runErr == nil || outcome.Status != agentschema.ResultFailed || model.calls.Load() != 1 {
					t.Fatalf("missing artifact store should fail run: status=%s err=%v", outcome.Status, runErr)
				}
				return
			}
			res := results["config_read"]
			if runErr != nil || outcome.Status != agentschema.ResultCompleted || res.IsError() || !res.Metadata.ModelTruncated || len(res.Artifacts) != 1 {
				t.Fatalf("large config read failed: status=%s err=%v res=%+v", outcome.Status, runErr, res)
			}
			path, err := store.ResolveToolArtifactPath(t.Context(), res.Artifacts[0].ReadablePath)
			noErr(t, err)
			complete, _ := os.ReadFile(path)
			orig, _ := defs[0].Tool.Run(t.Context(), args)
			if string(complete) != orig.ModelContent {
				t.Fatal("artifact altered config output")
			}
			ws, _ := publictools.OpenWorkspaceWithOptions(publictools.WorkspaceOptions{Root: cfg.Workspace, Limits: publictools.WorkspaceLimits{MaxResultBytes: 32 << 10}})
			adapter, _ := publictools.LocalFileAdapter(ws)
			readTool, _ := publictools.Read([]publictools.ReadAdapter{adapter}, publictools.WithMaxResultBytes(32<<10))
			var recovered strings.Builder
			byteOffset := 0
			for {
				a, _ := json.Marshal(map[string]any{"path": path, "offset": 1, "byte_offset": byteOffset, "limit": 1})
				page, err := readTool.Tool.Run(t.Context(), string(a))
				noErr(t, err)
				var env struct {
					Limits struct {
						Truncated      bool `json:"truncated"`
						NextByteOffset int  `json:"next_byte_offset"`
					} `json:"limits"`
				}
				_ = json.Unmarshal(page.Details, &env)
				_, content, found := strings.Cut(page.ModelContent, "\n1\t")
				if !found || !utf8.ValidString(content) || len(page.ModelContent) > 32<<10 {
					t.Fatal("invalid bounded UTF-8 file read")
				}
				recovered.WriteString(content)
				if !env.Limits.Truncated {
					break
				}
				byteOffset = env.Limits.NextByteOffset
			}
			if byteOffset == 0 || recovered.String() != string(complete) {
				t.Fatal("file continuation mismatch")
			}
		})
	}
}

func TestEditDiagnosticsLossyShellAndLosslessProcessorPipeline(t *testing.T) {
	ws := t.TempDir()
	path, original := filepath.Join(ws, "state.md"), "## First\n\nsame\n## Second\n\nsame\nexisting"
	_ = os.WriteFile(path, []byte(original), 0o644)
	defs, _ := NewCatalog(&config.Config{Workspace: ws}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolWorkspaceWrite: true})
	toolset, _ := sdktool.StaticTools(defs...)
	editModel := &scriptedModel{first: []agentschema.ToolCall{{
		ID: "edit-1", Type: "function",
		Function: agentschema.FunctionCall{Name: "edit", Arguments: `{"path":"state.md","edits":[{"old_string":"existing","new_string":"updated"},{"old_string":"same","new_string":"unique"},{"old_string":"missing","new_string":"found"}]}`},
	}}}
	res, err, projs := runPublicLifecycle(t, agent.Definition{
		Name: agentrun.AgentKindIDE, Instructions: "edit", Model: editModel, Tools: toolset,
		Middlewares:     []agentmiddleware.Middleware{NewOrchestratorMiddleware(OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, PolicyKind: agentrun.AgentKindIDE, Workspace: ws})},
		ResultProcessor: publicresult.Standard(publicresult.Policy{MaxBytes: 4096}),
	}, agentrun.NewObserver(nil, ""))
	if err != nil || res.Status != agentschema.ResultCompleted {
		t.Fatalf("edit diagnostics run failed: %+v %v", res, err)
	}
	var fb *agentschema.Message
	for _, m := range editModel.messages {
		if m.Role == "tool" && m.ToolName == "edit" {
			fb = m
		}
	}
	if fb == nil || projs["edit"].DisplayContent != fb.Content || !strings.Contains(fb.Content, "expand old_string") {
		t.Fatalf("edit feedback mismatch: fb=%#v proj=%#v", fb, projs["edit"])
	}
	var receipt struct {
		WorkspaceMutated bool `json:"workspace_mutated"`
		Details          struct {
			Issues []struct {
				Code string `json:"code"`
			} `json:"issues"`
		} `json:"details"`
	}
	_ = json.Unmarshal([]byte(strings.TrimPrefix(fb.Content, "[tool error]\n")), &receipt)
	if receipt.WorkspaceMutated || len(receipt.Details.Issues) != 2 || receipt.Details.Issues[0].Code != "not_unique" || receipt.Details.Issues[1].Code != "not_found" {
		t.Fatalf("unexpected edit issues: %s", fb.Content)
	}
	if b, _ := os.ReadFile(path); string(b) != original {
		t.Fatal("failed edit batch mutated file")
	}

	type cmdArgs struct {
		Command string `json:"command"`
	}
	var shellCalls, laterCalls atomic.Int32
	lossyResult := agentschema.ToolResult{
		ModelContent: `{"schema":"process.result.v1","output_truncated":true,"artifact_error":"commit_failed"}`,
		Details:      []byte(`{"schema":"process.result.v1","output_truncated":true,"artifact_error":"commit_failed"}`),
		Status:       agentschema.ToolResultSuccess,
		Metadata: agentschema.ToolResultMetadata{
			OriginalModelBytes: 64 * 1024, ModelTruncated: true,
			ArtifactPersistence: &agentschema.ToolArtifactPersistence{Attempted: true, Complete: false, FailureReason: agentschema.ToolArtifactFailureCommit},
		},
	}
	shellTool, _ := sdktool.InferTool("bash", "lossy", func(context.Context, cmdArgs) (agentschema.ToolResult, error) { shellCalls.Add(1); return lossyResult, nil })
	laterTool, _ := sdktool.InferTool("later_shell", "later", func(context.Context, cmdArgs) (agentschema.ToolResult, error) {
		laterCalls.Add(1)
		return agentschema.TextToolResult("nope"), nil
	})
	shDesc := sdktool.ToolDescriptor{
		Source: sdktool.ToolSourceShell, Execution: sdktool.ToolExecutionWorkspaceExclusive, MutationScope: sdktool.ToolMutationExternal,
		PostCheck: sdktool.ToolPostCheckExternalReceipt, Recovery: sdktool.ToolRecoveryNonIdempotent,
		ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultProtected,
		Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: 256,
	}
	shTools, _ := sdktool.StaticTools(sdktool.ToolDefinition{Tool: shellTool, Descriptor: shDesc}, sdktool.ToolDefinition{Tool: laterTool, Descriptor: shDesc})
	shRes, shErr, shOut := runPublicLifecycle(t, agent.Definition{
		Name: "lossy", Instructions: "run",
		Model: &scriptedModel{repeat: true, first: []agentschema.ToolCall{
			{ID: "c1", Type: "function", Function: agentschema.FunctionCall{Name: "bash", Arguments: `{"command":"x"}`}},
			{ID: "c2", Type: "function", Function: agentschema.FunctionCall{Name: "later_shell", Arguments: `{"command":"y"}`}},
		}},
		Tools: shTools, ResultProcessor: publicresult.Standard(publicresult.Policy{MaxBytes: 256}),
		Middlewares: []agentmiddleware.Middleware{NewOrchestratorMiddleware(OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolResultMaxBytes: 256})},
		Execution:   agentexecution.ExecutionPolicy{MaxIterations: 3},
	}, agentrun.NewObserver(nil, ""))
	if shErr == nil || shRes.Status != agentschema.ResultFailed || shellCalls.Load() != 1 || laterCalls.Load() != 0 || shOut["later_shell"].SyntheticReason != agentschema.ToolSyntheticPolicyBlocked {
		t.Fatalf("lossy shell failed to halt run: res=%#v err=%v calls=%d/%d", shRes, shErr, shellCalls.Load(), laterCalls.Load())
	}

	type pathArgs struct {
		Path string `json:"path"`
	}
	const limit = 256
	bigBody := "HEAD-SENTINEL\n" + strings.Repeat("complete output ", 100) + "\nTAIL-SENTINEL"
	writeTool, _ := sdktool.InferTool("write", "big", func(context.Context, pathArgs) (agentschema.ToolResult, error) {
		r := agentschema.TextToolResult(bigBody)
		r.Details = []byte(`{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/ws","change_group_id":"g","change_set_id":"change-large","path":"chapters/large.md","apply_state":"applied"}`)
		return r, nil
	})
	wDesc := testToolContext("write", "c").Definition.Descriptor
	wDesc.MaxResultBytes = limit
	wTools, _ := sdktool.StaticTools(sdktool.ToolDefinition{Tool: writeTool, Descriptor: wDesc})
	artStore := &memArtifactStore{}
	arts, _ := sdktool.IdentifyToolArtifactStorage(artStore, agentschema.CapabilityIdentity{Kind: "test.arts", Version: 1})
	wObs := agentrun.NewObserver(nil, "")
	wRes, wErr, wOut := runPublicLifecycle(t, agent.Definition{
		Name: "lossless", Model: &scriptedModel{first: []agentschema.ToolCall{{ID: "cw", Type: "function", Function: agentschema.FunctionCall{Name: "write", Arguments: `{"path":"chapters/large.md"}`}}}},
		Tools: wTools, Artifacts: arts, ResultProcessor: publicresult.Standard(publicresult.Policy{MaxBytes: limit}),
		Middlewares: []agentmiddleware.Middleware{NewOrchestratorMiddleware(OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolResultMaxBytes: limit})},
		Effects: agentcanonical.EffectApplierFuncs{
			CapabilityIdentity: agentschema.CapabilityIdentity{Kind: "test.eff", Version: 1},
			ApplyEffectsFn: func(_ context.Context, reqs []agentcanonical.EffectRequest) ([]agentcanonical.EffectResult, error) {
				out := make([]agentcanonical.EffectResult, len(reqs))
				for i, r := range reqs {
					out[i] = agentcanonical.EffectResult{ID: r.ID, Revision: "effect"}
				}
				return out, nil
			},
		},
	}, wObs)
	if wErr != nil || wRes.Status != agentschema.ResultCompleted || artStore.content.String() != bigBody ||
		!strings.Contains(wOut["write"].ModelContent, "HEAD-SENTINEL") || !strings.Contains(wOut["write"].ModelContent, "TAIL-SENTINEL") ||
		wObs.ToolExecutions()[0].ChangeSetID != "change-large" || len(wObs.ToolExecutions()[0].Result) > limit {
		t.Fatalf("lossless pipeline failed: res=%#v err=%v exec=%#v", wRes, wErr, wObs.ToolExecutions())
	}
}
