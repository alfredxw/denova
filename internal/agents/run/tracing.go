package agentrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"denova/config"
	"denova/internal/agents/modelio"
	"denova/internal/agents/prompts"
	agenttool "denova/internal/agents/tool"
	"denova/internal/statistics"

	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	TraceCaptureSummary = "summary"
	TraceCaptureDebug   = "debug"
	TraceCaptureOff     = "off"
	TraceExporterLocal  = "local"

	defaultTraceRetentionRuns         = 100
	defaultDebugRunLedgerPreviewChars = 1000
	modelInputLogMaxLines             = 10
)

type traceRuntimeConfig struct {
	CaptureLevel   string
	Exporter       string
	RetentionRuns  int
	CaptureContent bool
}

var (
	traceRuntimeMu          sync.RWMutex
	traceRuntimeConfigValue = traceRuntimeConfig{
		CaptureLevel: TraceCaptureSummary, Exporter: TraceExporterLocal, RetentionRuns: defaultTraceRetentionRuns,
	}

	modelInputLogEnabled atomic.Bool
	modelInputLogSeq     atomic.Uint64
	modelInputLogMu      sync.Mutex
	modelInputLogPath    = filepath.Join("log", "llm-inputs.jsonl")
)

func SetTraceRuntimeConfig(captureLevel, exporter string, retentionRuns int) {
	traceRuntimeMu.Lock()
	defer traceRuntimeMu.Unlock()
	switch strings.ToLower(strings.TrimSpace(captureLevel)) {
	case TraceCaptureOff:
		traceRuntimeConfigValue.CaptureLevel = TraceCaptureOff
	case TraceCaptureDebug:
		traceRuntimeConfigValue.CaptureLevel = TraceCaptureDebug
	default:
		traceRuntimeConfigValue.CaptureLevel = TraceCaptureSummary
	}
	traceRuntimeConfigValue.Exporter = TraceExporterLocal
	if retentionRuns <= 0 {
		retentionRuns = defaultTraceRetentionRuns
	}
	traceRuntimeConfigValue.RetentionRuns = retentionRuns
}

func SetTraceContentCaptureEnabled(enabled bool) {
	traceRuntimeMu.Lock()
	traceRuntimeConfigValue.CaptureContent = enabled
	traceRuntimeMu.Unlock()
}

func traceRuntimeConfigSnapshot() traceRuntimeConfig {
	traceRuntimeMu.RLock()
	defer traceRuntimeMu.RUnlock()
	return traceRuntimeConfigValue
}

type (
	traceContextKey struct{}
	runObserverKey  struct{}
)

type traceContext struct {
	traceID      string
	parentSpanID string
	sink         TraceSink
}

type TraceSpanRecord struct {
	TraceID      string         `json:"trace_id"`
	SpanID       string         `json:"span_id"`
	ParentSpanID string         `json:"parent_span_id,omitempty"`
	Name         string         `json:"name"`
	Status       string         `json:"status"`
	StartedAt    time.Time      `json:"started_at"`
	EndedAt      time.Time      `json:"ended_at"`
	DurationMS   int64          `json:"duration_ms"`
	Attrs        map[string]any `json:"attrs,omitempty"`
	Error        string         `json:"error,omitempty"`
}

type TraceContentRecord struct {
	TraceID string
	SpanID  string
	CallID  string
	Type    string
	Payload map[string]any
}

type Span struct {
	sink           TraceSink
	span           TraceSpanRecord
	observer       *Observer
	once           sync.Once
	statisticsRoot string
	statisticsCall *statistics.Call
	statisticsOnce sync.Once
}

func ContextWithRunTrace(ctx context.Context, traceID string, sink TraceSink, parentSpanID string) context.Context {
	if ctx == nil || sink == nil || strings.TrimSpace(traceID) == "" {
		return ctx
	}
	return context.WithValue(ctx, traceContextKey{}, traceContext{
		traceID: strings.TrimSpace(traceID), parentSpanID: strings.TrimSpace(parentSpanID), sink: sink,
	})
}

func traceContextFromContext(ctx context.Context) traceContext {
	if ctx == nil {
		return traceContext{}
	}
	tc, _ := ctx.Value(traceContextKey{}).(traceContext)
	return tc
}

func WithStandaloneTrace(ctx context.Context, cfg *config.Config, agentKind, source, mode string, attrs map[string]any) (context.Context, func(error)) {
	if cfg != nil {
		ctx = statistics.WithProject(ctx, cfg.ProjectStoreDir)
	}
	if _, ok := agentmodel.SessionKeyFromContext(ctx); !ok {
		ctx = agentmodel.ContextWithSessionKey(ctx, StandaloneSessionKey(cfg, agentKind, source))
	}
	if traceContextFromContext(ctx).sink != nil || cfg == nil || strings.TrimSpace(cfg.Workspace) == "" {
		return ctx, func(error) {}
	}
	options := Options{
		AgentKind: strings.TrimSpace(agentKind), ProjectID: cfg.ProjectID,
		StateRoot: cfg.ProjectStoreDir, Workspace: cfg.Workspace, Mode: strings.TrimSpace(mode),
	}
	ledger, err := NewLedgerWithOptions(cfg.Workspace, DefaultLoopPolicy().RunLedger, options)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("[agent-trace] standalone trace unavailable agent_kind=%s source=%s workspace=%s err=%v", agentKind, source, cfg.Workspace, err))
		return ctx, func(error) {}
	}
	if ledger == nil {
		return ctx, func(error) {}
	}
	rootAttrs := map[string]any{
		"project_id": cfg.ProjectID, "agent_kind": options.AgentKind,
		"source": strings.TrimSpace(source), "mode": options.Mode,
	}
	maps.Copy(rootAttrs, attrs)
	root := StartRootTraceSpan(ledger, rootAttrs)
	rootSpanID := root.SpanID()
	traceCtx := ContextWithObserver(ContextWithRunTrace(ctx, ledger.ID(), ledger, rootSpanID), NewObserver(ledger, rootSpanID))
	_ = ledger.Record("run_started", rootAttrs)
	var once sync.Once
	return traceCtx, func(runErr error) {
		once.Do(func() {
			status, reason := "success", ""
			if runErr != nil {
				status, reason = "error", runErr.Error()
			}
			root.Finish(status, map[string]any{"reason": reason})
			_ = ledger.RecordFinish(status, reason, 0)
			if err := ledger.Close(); err != nil {
				slog.ErrorContext(ctx, fmt.Sprintf("[agent-trace] standalone trace close failed run_id=%s err=%v", ledger.ID(), err))
			}
		})
	}
}

func StartRootTraceSpan(ledger *Ledger, attrs map[string]any) *Span {
	if ledger == nil || ledger.ID() == "" {
		return nil
	}
	return newSpan(ledger.ID(), ledger, "", "agent_run", attrs)
}

func StartTraceSpan(ctx context.Context, name string, attrs map[string]any) (*Span, context.Context) {
	tc := traceContextFromContext(ctx)
	if tc.sink == nil || tc.traceID == "" {
		return nil, ctx
	}
	span := newSpan(tc.traceID, tc.sink, tc.parentSpanID, name, attrs)
	if span == nil {
		return nil, ctx
	}
	span.observer = ObserverFromContext(ctx)
	return span, ContextWithRunTrace(ctx, tc.traceID, tc.sink, span.SpanID())
}

func newSpan(traceID string, sink TraceSink, parentSpanID, name string, attrs map[string]any) *Span {
	if sink == nil || strings.TrimSpace(traceID) == "" {
		return nil
	}
	cloned := maps.Clone(attrs)
	if cloned == nil {
		cloned = map[string]any{}
	}
	return &Span{
		sink: sink,
		span: TraceSpanRecord{
			TraceID: strings.TrimSpace(traceID), SpanID: NewID("span"),
			ParentSpanID: strings.TrimSpace(parentSpanID), Name: strings.TrimSpace(name),
			StartedAt: time.Now().UTC(), Attrs: cloned,
		},
	}
}

func (h *Span) SpanID() string {
	if h == nil {
		return ""
	}
	return h.span.SpanID
}

func (h *Span) Finish(status string, attrs map[string]any) {
	if h == nil || h.sink == nil {
		return
	}
	h.once.Do(func() {
		ended := time.Now().UTC()
		if h.span.StartedAt.IsZero() {
			h.span.StartedAt = ended
		}
		h.span.EndedAt = ended
		h.span.DurationMS = ended.Sub(h.span.StartedAt).Milliseconds()
		if h.span.Status = strings.TrimSpace(status); h.span.Status == "" {
			h.span.Status = "success"
		}
		if h.span.Attrs == nil {
			h.span.Attrs = map[string]any{}
		}
		for key, value := range attrs {
			if key == "error" {
				if text, ok := value.(string); ok {
					h.span.Error = text
					continue
				}
			}
			h.span.Attrs[key] = value
		}
		_ = h.sink.RecordTraceSpan(h.span)
	})
}

func BeginLLMCallTrace(ctx context.Context, agentKind, source, mode string, cfg providers.ModelConfig, messages []*agentschema.Message, tools []*agentschema.ToolInfo, stream bool) (*Span, string, context.Context) {
	callID := fmt.Sprintf("llm-%d", modelInputLogSeq.Add(1))
	attrs := map[string]any{
		"call_id": callID, "agent_kind": strings.TrimSpace(agentKind), "source": strings.TrimSpace(source),
		"mode": strings.TrimSpace(mode), "provider": strings.TrimSpace(string(cfg.Provider)),
		"protocol": strings.TrimSpace(string(cfg.Protocol)), "model": strings.TrimSpace(cfg.Model),
		"base_url": strings.TrimSpace(cfg.BaseURL), "stream": stream,
		"message_count": len(messages), "tool_count": len(tools),
	}
	if cache := modelInputLogCacheAttribution(messages, modelInputLogTools(tools)); cache.MessageFingerprint != "" || cache.ToolSchemaFingerprint != "" {
		attrs["cache_attribution"] = cache
	}
	observer := ObserverFromContext(ctx)
	span, spanCtx := StartTraceSpan(ctx, "llm_call", attrs)
	if span == nil && observer != nil {
		span = &Span{observer: observer}
	}
	if root := statistics.ProjectRoot(ctx); root != "" {
		if span == nil {
			span = &Span{}
		}
		span.statisticsRoot = root
		span.statisticsCall = &statistics.Call{ID: callID, At: time.Now().UTC(), Kind: statistics.ModelCall, Model: cfg.Model, Runtime: "native"}
	}
	spanID, traceID := span.SpanID(), ""
	if spanID != "" {
		observer.RecordLLMSpan(spanID)
		traceID = traceContextFromContext(spanCtx).traceID
	}
	logFullModelInput(modelInputLogOptions{
		CallID: callID, RunID: traceID, SpanID: spanID, AgentKind: agentKind,
		Source: source, Mode: mode, Config: cfg, Messages: messages, Tools: tools,
	})
	recordLLMInputTraceContent(span, callID, cfg, messages, tools)
	return span, callID, spanCtx
}

func FinishLLMCallTrace(span *Span, callID, agentKind, source, mode, modelName string, callIndex int, msg *agentschema.Message, err error, extra map[string]any) {
	if span != nil && span.statisticsCall != nil {
		span.statisticsOnce.Do(func() {
			call := *span.statisticsCall
			call.DurationMS = time.Since(call.At).Milliseconds()
			call.Failed = err != nil
			if value, ok := extra["ttft_ms"].(int64); ok && value > 0 {
				call.TTFTMS = &value
			}
			if msg != nil && msg.ResponseMeta != nil && msg.ResponseMeta.Usage != nil {
				u := msg.ResponseMeta.Usage
				call.Usage = &statistics.Usage{
					Prompt: int64(u.PromptTokens), Cached: int64(u.PromptTokenDetails.CachedTokens),
					CacheWrite: int64(u.PromptTokenDetails.CacheWriteTokens),
					Output:     int64(u.CompletionTokens), Total: int64(u.TotalTokens),
				}
			}
			statistics.RecordCall(span.statisticsRoot, call)
		})
	}
	attrs := maps.Clone(extra)
	if attrs == nil {
		attrs = map[string]any{}
	}
	runID := ""
	if span != nil {
		runID = span.span.TraceID
	}
	outcome := LLMOutcome{}
	if msg != nil {
		if requestID := providerRequestIDFromMessage(msg); requestID != "" {
			slog.InfoContext(context.Background(), fmt.Sprintf(
				"[model-response] provider_request_id=%s agent=%s source=%s mode=%s model=%q run_id=%s call_index=%d",
				requestID, strings.TrimSpace(agentKind), strings.TrimSpace(source), strings.TrimSpace(mode),
				strings.TrimSpace(modelName), strings.TrimSpace(runID), callIndex,
			))
			attrs["provider_request_id"], outcome.ProviderRequestID = requestID, requestID
		}
		if msg.ResponseMeta != nil {
			outcome.FinishReason = strings.TrimSpace(msg.ResponseMeta.FinishReason)
			attrs["finish_reason"] = outcome.FinishReason
			addTokenUsageAttrs(attrs, msg.ResponseMeta.Usage)
		}
		if tools := toolNamesFromCalls(msg.ToolCalls); len(tools) > 0 {
			attrs["requested_tools"], outcome.RequestedTools = tools, tools
		}
	}
	if span != nil && span.observer != nil && (outcome.FinishReason != "" || len(outcome.RequestedTools) > 0 || outcome.ProviderRequestID != "") {
		span.observer.RecordLLMOutcome(outcome)
	}
	recordLLMOutputTraceContent(span, callID, msg, err)
	if err != nil {
		attrs["error"] = err.Error()
		span.Finish("error", attrs)
		return
	}
	span.Finish("success", attrs)
}

func addTokenUsageAttrs(attrs map[string]any, usage *agentschema.TokenUsage) {
	if attrs == nil || usage == nil {
		return
	}
	if usage.PromptTokens > 0 {
		attrs["prompt_tokens"] = usage.PromptTokens
		attrs["cached_prompt_tokens"] = usage.PromptTokenDetails.CachedTokens
		if usage.PromptTokenDetails.CacheWriteTokens > 0 {
			attrs["cache_write_prompt_tokens"] = usage.PromptTokenDetails.CacheWriteTokens
		}
		attrs["uncached_prompt_tokens"] = uncachedPromptTokens(usage.PromptTokens, usage.PromptTokenDetails.CachedTokens)
	}
	if usage.CompletionTokens > 0 {
		attrs["completion_tokens"] = usage.CompletionTokens
	}
	if usage.CompletionTokensDetails.ReasoningTokens > 0 {
		attrs["reasoning_tokens"] = usage.CompletionTokensDetails.ReasoningTokens
	}
	if usage.TotalTokens > 0 {
		attrs["total_tokens"] = usage.TotalTokens
	}
}

func durationMilliseconds(start, end time.Time) int64 {
	if start.IsZero() || end.IsZero() {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

type LLMOutcome struct {
	FinishReason      string
	RequestedTools    []string
	ProviderRequestID string
}

type Observer struct {
	ledger         *Ledger
	runID          string
	sessionID      string
	reviewThreadID string
	rootSpanID     string
	llmSpanID      string
	lastLLMOutcome LLMOutcome
	pendingTools   map[string]*Span
	toolSpans      map[string]*Span
	toolDecisions  map[string]struct{}
	toolResults    map[string]struct{}
	toolExecutions []agenttool.ExecutionRecord
	llmSpanCount   int
	mu             sync.Mutex
}

func NewObserver(ledger *Ledger, rootSpanID string) *Observer {
	return NewObserverWithIdentity(ledger, rootSpanID, ledger.ID(), "", "")
}

func NewObserverWithIdentity(ledger *Ledger, rootSpanID, runID, sessionID, reviewThreadID string) *Observer {
	return &Observer{
		ledger: ledger, runID: strings.TrimSpace(runID), sessionID: strings.TrimSpace(sessionID),
		reviewThreadID: strings.TrimSpace(reviewThreadID), rootSpanID: rootSpanID,
		pendingTools: map[string]*Span{}, toolSpans: map[string]*Span{},
		toolDecisions: map[string]struct{}{}, toolResults: map[string]struct{}{},
	}
}

func ContextWithObserver(ctx context.Context, observer *Observer) context.Context {
	if observer == nil {
		return ctx
	}
	return context.WithValue(ctx, runObserverKey{}, observer)
}

func ObserverFromContext(ctx context.Context) *Observer {
	if ctx == nil {
		return nil
	}
	observer, _ := ctx.Value(runObserverKey{}).(*Observer)
	return observer
}

func (o *Observer) RecordLLMSpan(spanID string) {
	if o == nil || spanID == "" {
		return
	}
	o.mu.Lock()
	o.llmSpanID = spanID
	o.llmSpanCount++
	o.mu.Unlock()
}

func (o *Observer) LLMSpanCount() int {
	if o == nil {
		return 0
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.llmSpanCount
}

func (o *Observer) RecordLLMOutcome(outcome LLMOutcome) {
	if o == nil {
		return
	}
	outcome.FinishReason = strings.TrimSpace(outcome.FinishReason)
	outcome.ProviderRequestID = strings.TrimSpace(outcome.ProviderRequestID)
	outcome.RequestedTools = append([]string(nil), outcome.RequestedTools...)
	o.mu.Lock()
	o.lastLLMOutcome = outcome
	o.mu.Unlock()
}

func (o *Observer) LastLLMOutcome() LLMOutcome {
	if o == nil {
		return LLMOutcome{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	outcome := o.lastLLMOutcome
	outcome.RequestedTools = append([]string(nil), outcome.RequestedTools...)
	return outcome
}

func (o *Observer) RunID() string {
	if o == nil {
		return ""
	}
	return o.runID
}

func (o *Observer) SessionID() string {
	if o == nil {
		return ""
	}
	return o.sessionID
}

func (o *Observer) ReviewThreadID() string {
	if o == nil {
		return ""
	}
	return o.reviewThreadID
}

func (o *Observer) HasToolDecision(executionID, toolName string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.toolDecisions[o.toolKey(executionID, toolName)]
	return ok
}

func (o *Observer) HasToolExecution(executionID, toolName string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.toolResults[o.toolKey(executionID, toolName)]
	return ok
}

func (o *Observer) RecordToolDecision(decision agenttool.Decision) {
	if o == nil || o.ledger == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	key := o.toolKey(decision.ExecutionID, decision.ToolName)
	o.toolDecisions[key] = struct{}{}
	_ = o.ledger.RecordToolDecision(decision)
	attrs := map[string]any{
		"tool_name": decision.ToolName, "execution_id": decision.ExecutionID,
		"provider_call_id": decision.ProviderCallID, "parent_call_id": decision.ParentCallID,
		"source": decision.Source, "capability": decision.Capability, "action": decision.Action,
		"reason": decision.Reason, "mutation_scope": decision.MutationScope, "post_check": decision.PostCheck,
		"target": decision.Target,
	}
	if decision.ArgsBytes > 0 {
		attrs["args_bytes"] = decision.ArgsBytes
	}
	if decision.ArgsComplete != nil {
		attrs["args_complete"] = *decision.ArgsComplete
	}
	if decision.ModelFinishReason != "" {
		attrs["model_finish_reason"] = decision.ModelFinishReason
	}
	parentSpanID := o.parentSpanForTool(decision.ParentCallID)
	if decision.ParentCallID != "" && o.toolSpans[strings.TrimSpace(decision.ParentCallID)] == nil {
		attrs["orphaned_parent_call_id"] = decision.ParentCallID
	}
	span := newSpan(o.ledger.ID(), o.ledger, parentSpanID, "tool_call", attrs)
	o.pendingTools[key] = span
	if decision.ExecutionID != "" {
		o.toolSpans[decision.ExecutionID] = span
	}
}

func (o *Observer) RecordToolExecution(result agenttool.ExecutionRecord) {
	if o == nil {
		return
	}
	result.RetryModules = append([]string(nil), result.RetryModules...)
	result.LoreItemIDs = append([]string(nil), result.LoreItemIDs...)
	result.DeletedLoreItemIDs = append([]string(nil), result.DeletedLoreItemIDs...)
	o.mu.Lock()
	defer o.mu.Unlock()
	key := o.toolKey(result.ExecutionID, result.ToolName)
	o.toolResults[key] = struct{}{}
	o.toolExecutions = append(o.toolExecutions, result)
	if o.ledger == nil {
		return
	}
	_ = o.ledger.RecordToolExecution(result)
	span := o.pendingTools[key]
	delete(o.pendingTools, key)
	if span == nil {
		span = newSpan(o.ledger.ID(), o.ledger, o.parentSpanForTool(result.ParentCallID), "tool_call", map[string]any{
			"tool_name": result.ToolName, "execution_id": result.ExecutionID,
			"provider_call_id": result.ProviderCallID, "parent_call_id": result.ParentCallID,
		})
		if result.ExecutionID != "" {
			o.toolSpans[result.ExecutionID] = span
		}
	}
	status := result.Status
	if status == "" {
		status = "success"
	}
	attrs := compactLedgerMap(map[string]any{
		"tool_name": result.ToolName, "execution_id": result.ExecutionID, "provider_call_id": result.ProviderCallID,
		"parent_call_id": result.ParentCallID, "capability": result.Capability,
		"original_bytes": result.OriginalBytes, "returned_bytes": result.ReturnedBytes,
		"truncated": result.Truncated, "target": result.Target, "idempotency_key": result.IdempotencyKey,
		"error": result.Error, "recorded_at": time.Now().UTC().Format(time.RFC3339Nano),
		"change_group_id": result.ChangeGroupID, "review_thread_id": result.ReviewThreadID,
		"change_set_id": result.ChangeSetID, "base_revision": result.BaseRevision,
		"revision": result.Revision, "args_bytes": result.ArgsBytes, "model_finish_reason": result.ModelFinishReason,
	})
	if result.DomainStatus != "" {
		attrs["domain_status"] = result.DomainStatus
		attrs["domain_diagnostic_count"] = result.DomainDiagnosticCount
		attrs["retry_modules"] = append([]string(nil), result.RetryModules...)
	}
	if result.ArgsComplete != nil {
		attrs["args_complete"] = *result.ArgsComplete
	}
	recordToolOutputTraceContent(span, result)
	span.Finish(status, attrs)
}

func (o *Observer) ToolExecutions() []agenttool.ExecutionRecord {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	result := make([]agenttool.ExecutionRecord, len(o.toolExecutions))
	for index, record := range o.toolExecutions {
		record.RetryModules = append([]string(nil), record.RetryModules...)
		record.LoreItemIDs = append([]string(nil), record.LoreItemIDs...)
		record.DeletedLoreItemIDs = append([]string(nil), record.DeletedLoreItemIDs...)
		result[index] = record
	}
	return result
}

func (o *Observer) ResolvedMutations() ([]agenttool.Mutation, []string) {
	if o == nil {
		return nil, nil
	}
	o.mu.Lock()
	records := append([]agenttool.ExecutionRecord(nil), o.toolExecutions...)
	o.mu.Unlock()
	mutations := make([]agenttool.Mutation, 0, len(records))
	var warnings []string
	seenCalls := make(map[string]struct{}, len(records))
	for index, record := range records {
		key := strings.TrimSpace(record.ExecutionID)
		if key == "" {
			key = fmt.Sprintf("%s:%d", agenttool.NormalizeName(record.ToolName), index)
		}
		if _, exists := seenCalls[key]; exists {
			continue
		}
		seenCalls[key] = struct{}{}
		resolution := agenttool.ResolveMutation(record)
		if resolution.Committed {
			mutations = append(mutations, resolution.Mutation)
		}
		if resolution.Warning != "" {
			warnings = append(warnings, resolution.Warning)
		}
	}
	return mutations, warnings
}

func (o *Observer) RecordMutations(mutations []agenttool.Mutation) {
	if o == nil || o.ledger == nil || len(mutations) == 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	_ = o.ledger.RecordMutations(mutations)
}

func (o *Observer) RecordVerification(verification agenttool.Verification) {
	if o == nil || o.ledger == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	_ = o.ledger.RecordVerification(verification)
}

func (o *Observer) toolKey(callID, name string) string {
	if callID != "" {
		return callID
	}
	return name
}

func (o *Observer) parentSpanForTool(parentCallID string) string {
	if parent := o.toolSpans[strings.TrimSpace(parentCallID)]; parent != nil {
		return parent.SpanID()
	}
	if o.llmSpanID != "" {
		return o.llmSpanID
	}
	return o.rootSpanID
}

type modelInputLogOptions struct {
	CallID, RunID, SpanID, AgentKind, Source, Mode string
	Config                                         providers.ModelConfig
	Messages                                       []*agentschema.Message
	Tools                                          []*agentschema.ToolInfo
}

type modelInputLogCache struct {
	MessageFingerprint      string `json:"message_fingerprint,omitempty"`
	SystemPromptFingerprint string `json:"system_prompt_fingerprint,omitempty"`
	ToolSchemaFingerprint   string `json:"tool_schema_fingerprint,omitempty"`
}

type modelInputLogModelConfig struct {
	Provider        providers.ProviderID    `json:"provider,omitempty"`
	Protocol        providers.ProtocolID    `json:"protocol,omitempty"`
	Model           string                  `json:"model,omitempty"`
	BaseURL         string                  `json:"base_url,omitempty"`
	MaxOutputTokens *int                    `json:"max_output_tokens,omitempty"`
	Temperature     *float32                `json:"temperature,omitempty"`
	OutputFormat    *providers.OutputFormat `json:"output_format,omitempty"`
	ThinkingLevel   providers.ThinkingLevel `json:"thinking_level"`
}

type modelInputLogTool struct {
	Name            string         `json:"name"`
	Description     string         `json:"description,omitempty"`
	Extra           map[string]any `json:"extra,omitempty"`
	Parameters      any            `json:"parameters,omitempty"`
	ParametersError string         `json:"parameters_error,omitempty"`
}

type modelInputLogRecord struct {
	Type         string                   `json:"type"`
	Timestamp    string                   `json:"timestamp"`
	CallID       string                   `json:"call_id"`
	RunID        string                   `json:"run_id,omitempty"`
	SpanID       string                   `json:"span_id,omitempty"`
	AgentKind    string                   `json:"agent_kind,omitempty"`
	Source       string                   `json:"source,omitempty"`
	Mode         string                   `json:"mode,omitempty"`
	ModelConfig  modelInputLogModelConfig `json:"model_config"`
	MessageCount int                      `json:"message_count"`
	ToolCount    int                      `json:"tool_count"`
	Cache        modelInputLogCache       `json:"cache_attribution"`
	Messages     []*agentschema.Message   `json:"messages"`
	Tools        []modelInputLogTool      `json:"tools,omitempty"`
}

func SetModelInputLoggingEnabled(enabled bool) { modelInputLogEnabled.Store(enabled) }

func modelInputLogFingerprint(value any) string {
	data, err := json.Marshal(value)
	if err != nil || len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func modelInputLogCacheAttribution(messages []*agentschema.Message, tools []modelInputLogTool) modelInputLogCache {
	var system []*agentschema.Message
	for _, msg := range messages {
		if msg != nil && msg.Role == agentschema.System {
			system = append(system, msg)
		}
	}
	return modelInputLogCache{
		MessageFingerprint:      modelInputLogFingerprint(messages),
		SystemPromptFingerprint: modelInputLogFingerprint(system),
		ToolSchemaFingerprint:   modelInputLogFingerprint(tools),
	}
}

func logFullModelInput(opts modelInputLogOptions) string {
	if !modelInputLogEnabled.Load() {
		return ""
	}
	callID := strings.TrimSpace(opts.CallID)
	if callID == "" {
		callID = fmt.Sprintf("llm-%d", modelInputLogSeq.Add(1))
	}
	tools := modelInputLogTools(opts.Tools)
	payload, err := json.Marshal(modelInputLogRecord{
		Type: "model_input", Timestamp: time.Now().UTC().Format(time.RFC3339Nano), CallID: callID,
		RunID: strings.TrimSpace(opts.RunID), SpanID: strings.TrimSpace(opts.SpanID),
		AgentKind: strings.TrimSpace(opts.AgentKind), Source: strings.TrimSpace(opts.Source), Mode: strings.TrimSpace(opts.Mode),
		ModelConfig: modelInputLogConfig(opts.Config), MessageCount: len(opts.Messages), ToolCount: len(opts.Tools),
		Cache: modelInputLogCacheAttribution(opts.Messages, tools), Messages: opts.Messages, Tools: tools,
	})
	if err != nil {
		slog.Warn("[llm-input-log] marshal failed", "call_id", callID, "error", err)
		return ""
	}
	if err := appendModelInputLog(append(payload, '\n')); err != nil {
		slog.Warn("[llm-input-log] write failed", "call_id", callID, "error", err)
		return ""
	}
	return callID
}

func providerRequestIDFromMessage(msg *agentschema.Message) string {
	if msg == nil || msg.Extra == nil {
		return ""
	}
	requestID, _ := msg.Extra["openai-request-id"].(string)
	return strings.TrimSpace(requestID)
}

func appendModelInputLog(payload []byte) error {
	modelInputLogMu.Lock()
	defer modelInputLogMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(modelInputLogPath), 0o755); err != nil {
		return err
	}
	var lines []string
	if existing, err := os.ReadFile(modelInputLogPath); err == nil {
		for _, line := range strings.Split(strings.TrimRight(string(existing), "\n"), "\n") {
			if line != "" {
				lines = append(lines, line+"\n")
			}
		}
	}
	lines = append(lines, string(payload))
	if len(lines) > modelInputLogMaxLines {
		lines = lines[len(lines)-modelInputLogMaxLines:]
	}
	return os.WriteFile(modelInputLogPath, []byte(strings.Join(lines, "")), 0o600)
}

func modelInputLogConfig(cfg providers.ModelConfig) modelInputLogModelConfig {
	return modelInputLogModelConfig{
		Provider: cfg.Provider, Protocol: cfg.Protocol, Model: cfg.Model, BaseURL: cfg.BaseURL,
		MaxOutputTokens: cfg.MaxOutputTokens, Temperature: cfg.Temperature,
		OutputFormat: cfg.OutputFormat, ThinkingLevel: cfg.ThinkingLevel,
	}
}

func modelInputLogTools(tools []*agentschema.ToolInfo) []modelInputLogTool {
	if len(tools) == 0 {
		return nil
	}
	result := make([]modelInputLogTool, 0, len(tools))
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		item := modelInputLogTool{Name: tool.Name, Description: tool.Desc, Extra: tool.Extra}
		if tool.ParamsOneOf != nil {
			if parameters, err := tool.ParamsOneOf.ToJSONSchema(); err != nil {
				item.ParametersError = err.Error()
			} else {
				item.Parameters = parameters
			}
		}
		result = append(result, item)
	}
	return result
}

type modelInputLoggingMiddleware struct {
	*agentmiddleware.BaseMiddleware
	agentKind             string
	config                providers.ModelConfig
	contextWindowTokens   int
	providerInputMaxBytes int
}

func NewModelInputLoggingMiddleware(agentKind string, cfg providers.ModelConfig, contextWindowTokens, providerInputMaxBytes int, _ prompts.SystemPromptComposition) agentmiddleware.Middleware {
	return &modelInputLoggingMiddleware{
		BaseMiddleware: &agentmiddleware.BaseMiddleware{}, agentKind: agentKind, config: cfg,
		contextWindowTokens: contextWindowTokens, providerInputMaxBytes: providerInputMaxBytes,
	}
}

func (m *modelInputLoggingMiddleware) WrapModel(_ context.Context, wrapped agentmodel.BaseChatModel, mc *agentmiddleware.ModelContext) (agentmodel.BaseChatModel, error) {
	var tools []*agentschema.ToolInfo
	if mc != nil && len(mc.Tools) > 0 {
		tools = cloneToolInfos(mc.Tools)
	}
	return &modelInputLoggingChatModel{
		inner: wrapped, agentKind: m.agentKind, config: m.config, tools: tools,
		contextWindowTokens: m.contextWindowTokens, providerInputMaxBytes: m.providerInputMaxBytes,
	}, nil
}

type modelInputLoggingChatModel struct {
	inner                 agentmodel.BaseChatModel
	agentKind             string
	config                providers.ModelConfig
	tools                 []*agentschema.ToolInfo
	contextWindowTokens   int
	providerInputMaxBytes int
}

func (m *modelInputLoggingChatModel) InputEstimator() agentmodel.InputEstimator {
	return m.config.InputEstimator()
}

func (m *modelInputLoggingChatModel) Generate(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	if err := modelio.ValidateInput(m.agentKind, m.config, input, m.tools, m.providerInputMaxBytes, m.contextWindowTokens); err != nil {
		return nil, err
	}
	source := modelio.TraceSource(ctx)
	span, callID, spanCtx := BeginLLMCallTrace(ctx, m.agentKind, source, "generate", m.config, input, m.tools, false)
	msg, err := m.inner.Generate(spanCtx, input, stableToolModelOptions(opts, m.tools)...)
	FinishLLMCallTrace(span, callID, m.agentKind, source, "generate", m.config.Model, 0, msg, err, nil)
	return msg, err
}

func (m *modelInputLoggingChatModel) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	if err := modelio.ValidateInput(m.agentKind, m.config, input, m.tools, m.providerInputMaxBytes, m.contextWindowTokens); err != nil {
		return nil, err
	}
	source := modelio.TraceSource(ctx)
	span, callID, spanCtx := BeginLLMCallTrace(ctx, m.agentKind, source, "stream", m.config, input, m.tools, true)
	started := time.Now()
	var firstChunk time.Time
	var chunks []*agentschema.Message
	stream, err := m.inner.Stream(spanCtx, input, stableToolModelOptions(opts, m.tools)...)
	if err != nil {
		FinishLLMCallTrace(span, callID, m.agentKind, source, "stream", m.config.Model, 0, nil, err, nil)
		return nil, err
	}
	return agentstream.StreamReaderWithConvert(stream, func(msg *agentschema.Message) (*agentschema.Message, error) {
		if msg != nil {
			if firstChunk.IsZero() {
				firstChunk = time.Now()
			}
			chunks = append(chunks, msg)
		}
		return msg, nil
	}, agentstream.WithErrWrapper(func(err error) error {
		FinishLLMCallTrace(span, callID, m.agentKind, source, "stream", m.config.Model, 0, nil, err, map[string]any{"ttft_ms": durationMilliseconds(started, firstChunk)})
		return err
	}), agentstream.WithOnEOF(func() (any, error) {
		msg, concatErr := agentschema.ConcatMessages(chunks)
		FinishLLMCallTrace(span, callID, m.agentKind, source, "stream", m.config.Model, 0, msg, concatErr, map[string]any{"ttft_ms": durationMilliseconds(started, firstChunk)})
		return nil, io.EOF
	})), nil
}

func stableToolModelOptions(opts []agentmodel.ModelOption, tools []*agentschema.ToolInfo) []agentmodel.ModelOption {
	if len(tools) == 0 {
		return opts
	}
	return append(append(make([]agentmodel.ModelOption, 0, len(opts)+1), opts...), agentmodel.WithTools(cloneToolInfos(tools)))
}

func cloneToolInfos(tools []*agentschema.ToolInfo) []*agentschema.ToolInfo {
	if len(tools) == 0 {
		return nil
	}
	result := make([]*agentschema.ToolInfo, 0, len(tools))
	for _, item := range tools {
		if item == nil {
			continue
		}
		if data, err := json.Marshal(item); err == nil {
			var cloned agentschema.ToolInfo
			if json.Unmarshal(data, &cloned) == nil {
				result = append(result, &cloned)
				continue
			}
		}
		result = append(result, &agentschema.ToolInfo{Name: item.Name, Desc: item.Desc, ParamsOneOf: item.ParamsOneOf})
	}
	return result
}
