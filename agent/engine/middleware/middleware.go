// Package middleware defines model and tool interception points. Its contexts
// carry public request metadata, never private loop or checkpoint state.
package middleware

import (
	"context"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// ToolCallEndpoint is the single middleware seam for structured tool calls.
type ToolCallEndpoint func(context.Context, string, ...agenttool.ToolOption) (agentschema.ToolResult, error)

// ToolContext identifies one concrete tool call.
type ToolContext struct {
	Index          int
	Name           string
	ExecutionID    string
	ProviderCallID string
	ParentCallID   string
	Definition     agenttool.ToolDefinitionSnapshot
}

// ModelContext contains read-only metadata for a model invocation.
type ModelContext struct {
	Tools                []*agentschema.ToolInfo
	Iteration            int // zero-based model step within the current Agent run
	Attempt              int // zero-based provider attempt for this model step
	contextNormalization *ContextNormalizationMetrics
}

// ContextNormalizationMetrics is a bounded, provider-neutral count report
// produced by a presentation middleware when it repairs the final model request.
type ContextNormalizationMetrics struct {
	RepairCount    int
	MessagesBefore int
	MessagesAfter  int
}

func (c *ModelContext) ReportContextNormalization(metrics ContextNormalizationMetrics) {
	if c == nil || metrics.RepairCount <= 0 {
		return
	}
	metrics.MessagesBefore = max(0, metrics.MessagesBefore)
	metrics.MessagesAfter = max(0, metrics.MessagesAfter)
	metrics.RepairCount = min(metrics.RepairCount, max(1, metrics.MessagesBefore+metrics.MessagesAfter))
	if c.contextNormalization == nil {
		c.contextNormalization = &metrics
		return
	}
	c.contextNormalization.RepairCount = min(
		c.contextNormalization.RepairCount+metrics.RepairCount,
		max(1, c.contextNormalization.MessagesBefore+metrics.MessagesAfter),
	)
	c.contextNormalization.MessagesAfter = metrics.MessagesAfter
}

func (c *ModelContext) ContextNormalization() (ContextNormalizationMetrics, bool) {
	if c == nil || c.contextNormalization == nil {
		return ContextNormalizationMetrics{}, false
	}
	return *c.contextNormalization, true
}

func (c *ModelContext) TakeContextNormalization() (ContextNormalizationMetrics, bool) {
	metrics, present := c.ContextNormalization()
	if c != nil {
		c.contextNormalization = nil
	}
	return metrics, present
}

// RunContext is mutable once at the beginning of a run.
type RunContext struct {
	Instruction string
	Tools       []agenttool.ToolDefinition
}

// RunState is the in-memory transcript for one run.
type RunState struct {
	Messages  []*agentschema.Message
	ToolInfos []*agentschema.ToolInfo
	Extra     map[string]any
}

// Middleware customizes the native loop without owning it.
type Middleware interface {
	BeforeAgent(context.Context, *RunContext) (context.Context, *RunContext, error)
	AfterAgent(context.Context, *RunState) (context.Context, error)
	BeforeAgentCompletion(context.Context, *RunState) (context.Context, []agentschema.ContextFragment, error)
	BeforeModelRewriteState(context.Context, *RunState, *ModelContext) (context.Context, *RunState, error)
	AfterModelRewriteState(context.Context, *RunState, *ModelContext) (context.Context, *RunState, error)
	WrapModel(context.Context, agentmodel.BaseChatModel, *ModelContext) (agentmodel.BaseChatModel, error)
	BeforeModelCall(context.Context, *agentmodel.ModelCall, *ModelContext) (context.Context, *agentmodel.ModelCall, error)
	ReviewModelOutput(context.Context, agentmodel.ModelOutput) (agentmodel.ModelOutputReview, error)
	WrapToolCall(context.Context, ToolCallEndpoint, *ToolContext) (ToolCallEndpoint, error)
}

// BaseMiddleware provides no-op implementations for selective embedding.
type BaseMiddleware struct{}

func (*BaseMiddleware) BeforeAgent(ctx context.Context, run *RunContext) (context.Context, *RunContext, error) {
	return ctx, run, nil
}
func (*BaseMiddleware) AfterAgent(ctx context.Context, _ *RunState) (context.Context, error) {
	return ctx, nil
}
func (*BaseMiddleware) BeforeAgentCompletion(ctx context.Context, _ *RunState) (context.Context, []agentschema.ContextFragment, error) {
	return ctx, nil, nil
}
func (*BaseMiddleware) BeforeModelRewriteState(ctx context.Context, state *RunState, _ *ModelContext) (context.Context, *RunState, error) {
	return ctx, state, nil
}
func (*BaseMiddleware) AfterModelRewriteState(ctx context.Context, state *RunState, _ *ModelContext) (context.Context, *RunState, error) {
	return ctx, state, nil
}
func (*BaseMiddleware) WrapModel(_ context.Context, model agentmodel.BaseChatModel, _ *ModelContext) (agentmodel.BaseChatModel, error) {
	return model, nil
}
func (*BaseMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, _ *ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	return ctx, call, nil
}
func (*BaseMiddleware) ReviewModelOutput(context.Context, agentmodel.ModelOutput) (agentmodel.ModelOutputReview, error) {
	return agentmodel.ModelOutputReview{Action: agentmodel.ModelOutputAccept}, nil
}
func (*BaseMiddleware) WrapToolCall(_ context.Context, endpoint ToolCallEndpoint, _ *ToolContext) (ToolCallEndpoint, error) {
	return endpoint, nil
}

// IdentifiedMiddleware gives behavior-changing middleware a stable identity for
// Definition validation and traceability.
type IdentifiedMiddleware interface {
	Middleware
	Identity() agentschema.CapabilityIdentity
}

type identifiedMiddleware struct {
	Middleware
	identity agentschema.CapabilityIdentity
}

func (m identifiedMiddleware) Identity() agentschema.CapabilityIdentity { return m.identity }
func (m identifiedMiddleware) unwrap() Middleware                       { return m.Middleware }

// IdentifyMiddleware associates a stable behavior identity with an existing Middleware.
func IdentifyMiddleware(mw Middleware, identity agentschema.CapabilityIdentity) IdentifiedMiddleware {
	if mw == nil {
		return nil
	}
	return identifiedMiddleware{Middleware: mw, identity: identity}
}

// MiddlewareImplementation returns the concrete host middleware beneath an
// identity decorator. Agent execution itself never unwraps middleware.
func MiddlewareImplementation(mw Middleware) Middleware {
	for mw != nil {
		wrapped, ok := mw.(interface{ unwrap() Middleware })
		if !ok {
			return mw
		}
		next := wrapped.unwrap()
		if next == mw {
			return mw
		}
		mw = next
	}
	return nil
}
