package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// ModelCall captures one provider invocation received by ScriptedModel.
type ModelCall struct {
	Messages []*agentschema.Message
	Options  *agentmodel.Options
	Tools    []*agentschema.ToolInfo
}

// ModelStep describes one scripted response for Generate or Stream.
type ModelStep struct {
	Message    *agentschema.Message
	Chunks     []*agentschema.Message
	Err        error
	StreamErr  error
	GenerateFn func(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentschema.Message, error)
	StreamFn   func(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error)
}

// ScriptedModel is a shared fake ToolCallingChatModel for unit and integration tests.
type ScriptedModel struct {
	mu      *sync.Mutex
	calls   *[]ModelCall
	steps   []ModelStep
	handler func(context.Context, int, []*agentschema.Message, ...agentmodel.ModelOption) ModelStep
	tools   []*agentschema.ToolInfo
	index   *int
}

func NewScriptedModel(steps ...ModelStep) *ScriptedModel {
	idx := 0
	calls := make([]ModelCall, 0)
	return &ScriptedModel{mu: &sync.Mutex{}, calls: &calls, steps: steps, index: &idx}
}

func NewHandlerModel(fn func(context.Context, int, []*agentschema.Message, ...agentmodel.ModelOption) ModelStep) *ScriptedModel {
	idx := 0
	calls := make([]ModelCall, 0)
	return &ScriptedModel{mu: &sync.Mutex{}, calls: &calls, handler: fn, index: &idx}
}

func TextStep(content string) ModelStep {
	return ModelStep{Message: agentschema.AssistantMessage(content, nil)}
}

func ToolCallStep(calls ...agentschema.ToolCall) ModelStep {
	return ModelStep{Message: agentschema.AssistantMessage("", calls)}
}

func ChunksStep(chunks ...*agentschema.Message) ModelStep {
	return ModelStep{Chunks: chunks}
}

func ErrStep(err error) ModelStep {
	return ModelStep{Err: err}
}

func (m *ScriptedModel) WithTools(tools []*agentschema.ToolInfo) (agentmodel.ToolCallingChatModel, error) {
	clone := *m
	clone.tools = agentschema.CloneToolInfos(tools)
	return &clone, nil
}

func (m *ScriptedModel) Calls() []ModelCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ModelCall, len(*m.calls))
	copy(out, *m.calls)
	return out
}

func (m *ScriptedModel) CallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(*m.calls)
}

func (m *ScriptedModel) nextStep(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (ModelStep, error) {
	common := agentmodel.GetCommonOptions(nil, opts...)
	m.mu.Lock()
	callIdx := *m.index
	*m.index++
	*m.calls = append(*m.calls, ModelCall{
		Messages: agentschema.CloneMessages(input),
		Options:  common,
		Tools:    agentschema.CloneToolInfos(m.tools),
	})
	handler := m.handler
	var step ModelStep
	hasStep := callIdx < len(m.steps)
	if hasStep {
		step = m.steps[callIdx]
	}
	m.mu.Unlock()
	if handler != nil {
		return handler(ctx, callIdx, input, opts...), nil
	}
	if !hasStep {
		return ModelStep{}, fmt.Errorf("unexpected model call %d (have %d scripted steps)", callIdx+1, len(m.steps))
	}
	return step, nil
}

func (m *ScriptedModel) Generate(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	step, err := m.nextStep(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	if step.GenerateFn != nil {
		return step.GenerateFn(ctx, input, opts...)
	}
	if step.Err != nil {
		return nil, step.Err
	}
	if step.Message != nil {
		return step.Message.Clone(), nil
	}
	if len(step.Chunks) > 0 {
		return agentschema.ConcatMessages(agentschema.CloneMessages(step.Chunks))
	}
	return nil, errors.New("scripted model step has no message")
}

func (m *ScriptedModel) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	step, err := m.nextStep(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	if step.StreamFn != nil {
		return step.StreamFn(ctx, input, opts...)
	}
	if step.Err != nil {
		return nil, step.Err
	}
	if step.GenerateFn != nil {
		msg, err := step.GenerateFn(ctx, input, opts...)
		if err != nil {
			return nil, err
		}
		return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), nil
	}
	if step.StreamErr != nil {
		reader, writer := agentstream.Pipe[*agentschema.Message](len(step.Chunks) + 1)
		for _, ch := range step.Chunks {
			writer.Send(ch.Clone(), nil)
		}
		writer.Send(nil, step.StreamErr)
		writer.Close()
		return reader, nil
	}
	if len(step.Chunks) > 0 {
		return agentstream.StreamReaderFromArray(agentschema.CloneMessages(step.Chunks)), nil
	}
	if step.Message != nil {
		return agentstream.StreamReaderFromArray([]*agentschema.Message{step.Message.Clone()}), nil
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{}), nil
}

// FuncTool builds a ToolDefinition for tests with sensible defaults.
type FuncTool struct {
	ToolInfo *agentschema.ToolInfo
	RunFn    func(context.Context, string, ...agenttool.ToolOption) (agentschema.ToolResult, error)
}

func (t FuncTool) Info(context.Context) (*agentschema.ToolInfo, error) { return t.ToolInfo, nil }
func (t FuncTool) Run(ctx context.Context, args string, opts ...agenttool.ToolOption) (agentschema.ToolResult, error) {
	if t.RunFn == nil {
		return agentschema.ToolResult{Status: agentschema.ToolResultSuccess, ModelContent: "ok", DisplayContent: "ok"}, nil
	}
	return t.RunFn(ctx, args, opts...)
}

func ReadOnlyTool(name string, fn func(context.Context, string) (string, error)) agenttool.ToolDefinition {
	return CustomTool(name, agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead,
		MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
		Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultProtected, Steering: agenttool.SteeringFinishCurrent,
		MaxResultBytes: 64 * 1024,
	}, fn)
}

func WriteTool(name string, fn func(context.Context, string) (string, error)) agenttool.ToolDefinition {
	return CustomTool(name, agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceWrite, Execution: agenttool.ToolExecutionWorkspaceExclusive,
		MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange,
		Recovery: agenttool.ToolRecoveryReconcilable, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultProtected, Steering: agenttool.SteeringFinishCurrent,
		MaxResultBytes: 64 * 1024,
	}, fn)
}

func CustomTool(name string, desc agenttool.ToolDescriptor, fn func(context.Context, string) (string, error)) agenttool.ToolDefinition {
	return agenttool.ToolDefinition{
		Tool: FuncTool{
			ToolInfo: &agentschema.ToolInfo{Name: name, Desc: name + " tool"},
			RunFn: func(ctx context.Context, args string, _ ...agenttool.ToolOption) (agentschema.ToolResult, error) {
				if fn == nil {
					return agentschema.ToolResult{Status: agentschema.ToolResultSuccess, ModelContent: "ok", DisplayContent: "ok"}, nil
				}
				out, err := fn(ctx, args)
				if err != nil {
					return agentschema.ToolResult{}, err
				}
				return agentschema.ToolResult{Status: agentschema.ToolResultSuccess, ModelContent: out, DisplayContent: out}, nil
			},
		},
		Descriptor: desc,
	}
}

func MakeToolCall(id, name, args string) agentschema.ToolCall {
	if args == "" {
		args = "{}"
	}
	return agentschema.ToolCall{
		ID:       id,
		Type:     "function",
		Function: agentschema.FunctionCall{Name: name, Arguments: args},
	}
}

func MustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
