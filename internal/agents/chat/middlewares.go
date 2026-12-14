package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"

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

// PublicRunTraceBinder attaches the Denova run ledger to the generic Agent context.
type PublicRunTraceBinder interface {
	BindPublicRunTrace(context.Context, string) context.Context
}

// PublicHostMiddleware installs Denova-only trace, review scope, and plan-mode context.
type PublicHostMiddleware struct {
	*agentmiddleware.BaseMiddleware
	request ChatRequest
	options agentrun.Options
	trace   PublicRunTraceBinder
}

func NewPublicHostMiddleware(request ChatRequest, options agentrun.Options, trace PublicRunTraceBinder) *PublicHostMiddleware {
	return &PublicHostMiddleware{BaseMiddleware: &agentmiddleware.BaseMiddleware{}, request: request, options: options, trace: trace}
}

func (m *PublicHostMiddleware) BeforeAgent(ctx context.Context, run *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
	runID := ""
	if scope, ok := agentexecution.InvocationScopeFromContext(ctx); ok {
		runID = scope.OperationID
	}
	if runID == "" {
		if id, ok := agentexecution.InvocationIdentityFromContext(ctx); ok {
			runID = firstNonEmpty(id.OperationID, id.RunID)
		}
	}
	if m.trace != nil {
		ctx = m.trace.BindPublicRunTrace(ctx, runID)
	}
	ctx = producttools.ContextWithWorkspaceChangeScope(ctx, producttools.WorkspaceChangeScope{
		RunID: runID, SessionID: m.options.SessionID, ReviewThreadID: m.options.ReviewThreadID,
	})
	if m.request.PlanMode {
		ctx = agenttoolruntime.ContextWithToolAccessMode(ctx, agenttoolruntime.ToolAccessModePlanReadOnly)
	}
	return ctx, run, nil
}

// NewModelContextMiddlewares returns Denova's model-only history policy and presentation normalizer.
func NewModelContextMiddlewares(policy toolresult.ContextPolicy) []agentmiddleware.Middleware {
	return []agentmiddleware.Middleware{NewModelHistoryProjectionMiddleware(policy), NewContextNormalizerMiddleware()}
}

type modelHistoryProjectionMiddleware struct {
	*agentmiddleware.BaseMiddleware
	policy toolresult.ContextPolicy
}

func NewModelHistoryProjectionMiddleware(policy toolresult.ContextPolicy) agentmiddleware.IdentifiedMiddleware {
	return &modelHistoryProjectionMiddleware{BaseMiddleware: &agentmiddleware.BaseMiddleware{}, policy: policy.Normalize()}
}

func (m *modelHistoryProjectionMiddleware) Identity() agentschema.CapabilityIdentity {
	encoded, _ := json.Marshal(m.policy)
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: "denova.model.history_projection", Version: 1, ConfigHash: hex.EncodeToString(digest[:])}
}

func (m *modelHistoryProjectionMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, modelContext *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	if m == nil || call == nil {
		return ctx, call, nil
	}
	activeUser := -1
	for i := len(call.Messages) - 1; i >= 0; i-- {
		if call.Messages[i] != nil && call.Messages[i].Role == agentschema.User {
			activeUser = i
			break
		}
	}
	if activeUser <= 0 {
		return ctx, call, nil
	}
	projected := toolresult.ApplyContextPolicy(call.Messages[:activeUser], m.policy)
	messages := make([]*agentschema.Message, 0, len(projected)+len(call.Messages)-activeUser)
	messages = append(messages, projected...)
	for _, msg := range call.Messages[activeUser:] {
		messages = append(messages, agentschema.CloneMessage(msg))
	}
	if reflect.DeepEqual(call.Messages, messages) {
		return ctx, call, nil
	}
	if modelContext != nil {
		modelContext.ReportContextNormalization(agentmiddleware.ContextNormalizationMetrics{RepairCount: 1, MessagesBefore: len(call.Messages), MessagesAfter: len(messages)})
	}
	next := *call
	next.Messages = messages
	return ctx, &next, nil
}

type contextNormalizerMiddleware struct {
	*agentmiddleware.BaseMiddleware
}

func NewContextNormalizerMiddleware() agentmiddleware.Middleware {
	return &contextNormalizerMiddleware{BaseMiddleware: &agentmiddleware.BaseMiddleware{}}
}

func (m *contextNormalizerMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, modelContext *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	if call == nil {
		return ctx, call, nil
	}
	normalized, err := agentcontext.NormalizeModelContextMessages(call.Messages)
	if err != nil {
		return ctx, call, fmt.Errorf("normalize provider-neutral model context: %w", err)
	}
	if !reflect.DeepEqual(call.Messages, normalized) {
		modelContext.ReportContextNormalization(agentmiddleware.ContextNormalizationMetrics{RepairCount: 1, MessagesBefore: len(call.Messages), MessagesAfter: len(normalized)})
	}
	next := *call
	next.Messages = normalized
	return ctx, &next, nil
}

type defaultMaxTokensMiddleware struct {
	*agentmiddleware.BaseMiddleware
	maxOutputTokens int
}

func NewDefaultMaxTokensMiddleware(maxOutputTokens int) agentmiddleware.Middleware {
	return &defaultMaxTokensMiddleware{BaseMiddleware: &agentmiddleware.BaseMiddleware{}, maxOutputTokens: maxOutputTokens}
}

func (m *defaultMaxTokensMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, _ *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	if call == nil || m.maxOutputTokens <= 0 || agentmodel.GetCommonOptions(&agentmodel.Options{}, call.Options...).MaxTokens != nil {
		return ctx, call, nil
	}
	next := *call
	next.Options = append(append([]agentmodel.ModelOption(nil), call.Options...), agentmodel.WithMaxTokens(m.maxOutputTokens))
	return ctx, &next, nil
}

var _ agentmiddleware.Middleware = (*PublicHostMiddleware)(nil)
