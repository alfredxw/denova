package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	agentcontext "denova/internal/agents/context"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/toolresult"
	agenttoolruntime "denova/internal/agents/toolruntime"
	producttools "denova/internal/agents/tools"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type (
	PublicRunTraceBinder interface {
		BindPublicRunTrace(context.Context, string) context.Context
	}
	publicHostMiddleware struct {
		agentmiddleware.BaseMiddleware
		request ChatRequest
		options agentrun.Options
		trace   PublicRunTraceBinder
	}
	modelHistoryProjectionMiddleware struct {
		agentmiddleware.BaseMiddleware
		policy toolresult.ContextPolicy
	}
	contextNormalizerMiddleware struct{ agentmiddleware.BaseMiddleware }
	defaultMaxTokensMiddleware  struct {
		agentmiddleware.BaseMiddleware
		maxOutputTokens int
	}
)

func NewPublicHostMiddleware(request ChatRequest, options agentrun.Options, trace PublicRunTraceBinder) agentmiddleware.Middleware {
	return &publicHostMiddleware{request: request, options: options, trace: trace}
}
func NewModelContextMiddlewares(policy toolresult.ContextPolicy) []agentmiddleware.Middleware {
	return []agentmiddleware.Middleware{
		&modelHistoryProjectionMiddleware{policy: policy.Normalize()},
		&contextNormalizerMiddleware{},
	}
}
func NewDefaultMaxTokensMiddleware(maxOutputTokens int) agentmiddleware.Middleware {
	return &defaultMaxTokensMiddleware{maxOutputTokens: maxOutputTokens}
}
func (m *publicHostMiddleware) BeforeAgent(ctx context.Context, run *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
	runID := ""
	if scope, ok := agentexecution.InvocationScopeFromContext(ctx); ok {
		runID = scope.OperationID
	} else if id, ok := agentexecution.InvocationIdentityFromContext(ctx); ok {
		runID = firstNonEmpty(id.OperationID, id.RunID)
	}
	if m.trace != nil {
		ctx = m.trace.BindPublicRunTrace(ctx, runID)
	}
	ctx = producttools.ContextWithWorkspaceChangeScope(ctx, producttools.WorkspaceChangeScope{RunID: runID, SessionID: m.options.SessionID, ReviewThreadID: m.options.ReviewThreadID})
	if m.request.PlanMode {
		ctx = agenttoolruntime.ContextWithToolAccessMode(ctx, agenttoolruntime.ToolAccessModePlanReadOnly)
	}
	return ctx, run, nil
}
func (m *modelHistoryProjectionMiddleware) Identity() agentschema.CapabilityIdentity {
	encoded, _ := json.Marshal(m.policy)
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: "denova.model.history_projection", Version: 1, ConfigHash: hex.EncodeToString(digest[:])}
}
func replaceModelMessages(call *agentmodel.ModelCall, mc *agentmiddleware.ModelContext, nextMsgs []*agentschema.Message) *agentmodel.ModelCall {
	if reflect.DeepEqual(call.Messages, nextMsgs) {
		return call
	}
	if mc != nil {
		mc.ReportContextNormalization(agentmiddleware.ContextNormalizationMetrics{RepairCount: 1, MessagesBefore: len(call.Messages), MessagesAfter: len(nextMsgs)})
	}
	next := *call
	next.Messages = nextMsgs
	return &next
}
func (m *modelHistoryProjectionMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, mc *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	if m != nil && call != nil {
		for i := len(call.Messages) - 1; i > 0; i-- {
			if call.Messages[i] != nil && call.Messages[i].Role == agentschema.User {
				return ctx, replaceModelMessages(call, mc, append(slices.Clone(toolresult.ApplyContextPolicy(call.Messages[:i], m.policy)), agentschema.CloneMessages(call.Messages[i:])...)), nil
			}
		}
	}
	return ctx, call, nil
}
func (m *contextNormalizerMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, mc *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	if call == nil {
		return ctx, call, nil
	}
	normalized, err := agentcontext.NormalizeModelContextMessages(call.Messages)
	if err != nil {
		return ctx, call, fmt.Errorf("normalize provider-neutral model context: %w", err)
	}
	return ctx, replaceModelMessages(call, mc, normalized), nil
}
func (m *defaultMaxTokensMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, _ *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	if call == nil || m.maxOutputTokens <= 0 || agentmodel.GetCommonOptions(&agentmodel.Options{}, call.Options...).MaxTokens != nil {
		return ctx, call, nil
	}
	next := *call
	next.Options = append(slices.Clone(call.Options), agentmodel.WithMaxTokens(m.maxOutputTokens))
	return ctx, &next, nil
}
