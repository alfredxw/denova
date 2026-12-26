package agentrun

import (
	"cmp"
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
	"slices"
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
	defaultTraceRetentionRuns       = 100
	modelInputLogMaxLines           = 10
	obsFlagDecision           uint8 = 1 << iota
	obsFlagResult
)

var (
	traceCaptureOff      atomic.Bool
	traceRetentionRuns   atomic.Int64
	traceContentCapture  atomic.Bool
	modelInputLogEnabled atomic.Bool
	modelInputLogSeq     atomic.Uint64
	modelInputLogMu      sync.Mutex
	modelInputLogPath    = filepath.Join("log", "llm-inputs.jsonl")
)

type (
	traceContextKey struct{}
	runObserverKey  struct{}
	traceContext    struct {
		traceID, parentSpanID string
		ledger                *Ledger
	}
	TraceSpanRecord struct {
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
	Span struct {
		ledger         *Ledger
		span           TraceSpanRecord
		observer       *Observer
		once           sync.Once
		statisticsRoot string
		statisticsCall *statistics.Call
		statisticsOnce sync.Once
	}
	LLMOutcome struct {
		FinishReason, ProviderRequestID string
		RequestedTools                  []string
	}
	Observer struct {
		ledger                                *Ledger
		runID, sessionID, rootSpanID, llmSpan string
		lastLLMOutcome                        LLMOutcome
		pendingTools, toolSpans               map[string]*Span
		toolSeen                              map[string]uint8
		toolExecutions                        []agenttool.ExecutionRecord
		llmSpanCount                          int
		mu                                    sync.Mutex
	}
	modelInputLoggingMiddleware struct {
		agentmiddleware.BaseMiddleware
		agentKind                                  string
		config                                     providers.ModelConfig
		contextWindowTokens, providerInputMaxBytes int
	}
	modelInputLoggingChatModel struct {
		*modelInputLoggingMiddleware
		inner agentmodel.BaseChatModel
		tools []*agentschema.ToolInfo
	}
)

func SetTraceRuntimeConfig(captureLevel, _ string, retentionRuns int) {
	traceCaptureOff.Store(strings.EqualFold(strings.TrimSpace(captureLevel), "off"))
	traceRetentionRuns.Store(int64(max(0, retentionRuns)))
}
func SetTraceContentCaptureEnabled(enabled bool) { traceContentCapture.Store(enabled) }
func SetModelInputLoggingEnabled(enabled bool)   { modelInputLogEnabled.Store(enabled) }

func ContextWithRunTrace(ctx context.Context, traceID string, ledger *Ledger, parentSpanID string) context.Context {
	if ctx == nil || ledger == nil || strings.TrimSpace(traceID) == "" {
		return ctx
	}
	return context.WithValue(ctx, traceContextKey{}, traceContext{strings.TrimSpace(traceID), strings.TrimSpace(parentSpanID), ledger})
}
func traceContextFromContext(ctx context.Context) (tc traceContext) {
	if ctx != nil {
		tc, _ = ctx.Value(traceContextKey{}).(traceContext)
	}
	return tc
}

func WithStandaloneTrace(ctx context.Context, cfg *config.Config, agentKind, source, mode string, attrs map[string]any) (context.Context, func(error)) {
	scope := ""
	if cfg != nil {
		ctx = statistics.WithProject(ctx, cfg.ProjectStoreDir)
		scope = cmp.Or(strings.TrimSpace(cfg.ProjectID), strings.TrimSpace(cfg.Workspace))
	}
	if _, ok := agentmodel.SessionKeyFromContext(ctx); !ok {
		ctx = agentmodel.ContextWithSessionKey(ctx, deriveSessionKey("standalone", scope, strings.TrimSpace(agentKind), strings.TrimSpace(source)))
	}
	noop := func(error) {}
	if traceContextFromContext(ctx).ledger != nil || cfg == nil || strings.TrimSpace(cfg.Workspace) == "" {
		return ctx, noop
	}
	options := Options{AgentKind: strings.TrimSpace(agentKind), ProjectID: cfg.ProjectID, StateRoot: cfg.ProjectStoreDir, Workspace: cfg.Workspace, Mode: strings.TrimSpace(mode)}
	ledger, err := NewLedgerForRun(cfg.Workspace, LedgerPolicy{Enabled: true}, options, "")
	if err != nil || ledger == nil {
		if err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("[agent-trace] standalone trace unavailable agent_kind=%s source=%s workspace=%s err=%v", agentKind, source, cfg.Workspace, err))
		}
		return ctx, noop
	}
	rootAttrs := map[string]any{"project_id": cfg.ProjectID, "agent_kind": options.AgentKind, "source": strings.TrimSpace(source), "mode": options.Mode}
	maps.Copy(rootAttrs, attrs)
	root := StartRootTraceSpan(ledger, rootAttrs)
	traceCtx := ContextWithObserver(ContextWithRunTrace(ctx, ledger.ID(), ledger, root.SpanID()), NewObserver(ledger, root.SpanID()))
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
	return newSpan(ledger.ID(), ledger, "", "agent_run", attrs)
}
func StartTraceSpan(ctx context.Context, name string, attrs map[string]any) (*Span, context.Context) {
	tc := traceContextFromContext(ctx)
	if tc.ledger == nil || tc.traceID == "" {
		return nil, ctx
	}
	span := newSpan(tc.traceID, tc.ledger, tc.parentSpanID, name, attrs)
	span.observer = ObserverFromContext(ctx)
	return span, ContextWithRunTrace(ctx, tc.traceID, tc.ledger, span.SpanID())
}
func newSpan(traceID string, ledger *Ledger, parentSpanID, name string, attrs map[string]any) *Span {
	if ledger == nil || strings.TrimSpace(traceID) == "" {
		return nil
	}
	return &Span{ledger: ledger, span: TraceSpanRecord{
		TraceID: strings.TrimSpace(traceID), SpanID: NewID("span"), ParentSpanID: strings.TrimSpace(parentSpanID),
		Name: strings.TrimSpace(name), StartedAt: time.Now().UTC(), Attrs: maps.Clone(attrs),
	}}
}
func (h *Span) SpanID() string {
	if h != nil {
		return h.span.SpanID
	}
	return ""
}
func (h *Span) Finish(status string, attrs map[string]any) {
	if h == nil || h.ledger == nil {
		return
	}
	h.once.Do(func() {
		ended := time.Now().UTC()
		if h.span.StartedAt.IsZero() {
			h.span.StartedAt = ended
		}
		h.span.EndedAt, h.span.DurationMS, h.span.Status = ended, ended.Sub(h.span.StartedAt).Milliseconds(), cmp.Or(strings.TrimSpace(status), "success")
		if len(attrs) > 0 {
			if h.span.Attrs == nil {
				h.span.Attrs = make(map[string]any, len(attrs))
			}
			for k, v := range attrs {
				if text, ok := v.(string); k == "error" && ok {
					h.span.Error = text
				} else {
					h.span.Attrs[k] = v
				}
			}
		}
		_ = h.ledger.RecordTraceSpan(h.span)
	})
}

func BeginLLMCallTrace(ctx context.Context, agentKind, source, mode string, cfg providers.ModelConfig, messages []*agentschema.Message, tools []*agentschema.ToolInfo, stream bool) (*Span, string, context.Context) {
	callID := fmt.Sprintf("llm-%d", modelInputLogSeq.Add(1))
	tc := traceContextFromContext(ctx)
	hasSpan := tc.ledger != nil && tc.traceID != ""
	needsInputLog := modelInputLogEnabled.Load()
	needsContentCapture := hasSpan && traceContentCapture.Load()
	var logTools []map[string]any
	var modelCfg map[string]any
	var cache map[string]string
	if needsInputLog || needsContentCapture || hasSpan {
		logTools = modelInputLogTools(tools)
		cache = modelInputLogCacheAttribution(messages, logTools)
	}
	if needsInputLog || needsContentCapture {
		modelCfg = modelInputLogConfig(cfg)
	}
	attrs := map[string]any{
		"call_id": callID, "agent_kind": strings.TrimSpace(agentKind), "source": strings.TrimSpace(source), "mode": strings.TrimSpace(mode),
		"provider": strings.TrimSpace(string(cfg.Provider)), "protocol": strings.TrimSpace(string(cfg.Protocol)),
		"model": strings.TrimSpace(cfg.Model), "base_url": strings.TrimSpace(cfg.BaseURL),
		"stream": stream, "message_count": len(messages), "tool_count": len(tools),
	}
	if len(cache) > 0 {
		attrs["cache_attribution"] = cache
	}
	observer, root := ObserverFromContext(ctx), statistics.ProjectRoot(ctx)
	span, spanCtx := StartTraceSpan(ctx, "llm_call", attrs)
	if span == nil && (observer != nil || root != "") {
		span = &Span{observer: observer}
	}
	if root != "" && span != nil {
		span.statisticsRoot, span.statisticsCall = root, &statistics.Call{ID: callID, At: time.Now().UTC(), Kind: statistics.ModelCall, Model: cfg.Model, Runtime: "native"}
	}
	spanID, traceID := span.SpanID(), ""
	if spanID != "" {
		observer.recordLLMSpan(spanID)
		traceID = traceContextFromContext(spanCtx).traceID
	}
	if needsInputLog {
		logFullModelInput(callID, traceID, spanID, agentKind, source, mode, modelCfg, cache, messages, logTools)
	}
	if needsContentCapture {
		emitTraceContent(span, "llm_input", callID, map[string]any{
			"source": traceContentSource, "purpose": traceContentPurpose, "model_config": modelCfg,
			"message_count": len(messages), "tool_count": len(tools), "messages": messages, "tools": logTools,
		})
	}
	return span, callID, spanCtx
}

func FinishLLMCallTrace(span *Span, callID, agentKind, source, mode, modelName string, callIndex int, msg *agentschema.Message, err error, extra map[string]any) {
	if span != nil && span.statisticsCall != nil {
		span.statisticsOnce.Do(func() {
			call := *span.statisticsCall
			call.DurationMS, call.Failed = time.Since(call.At).Milliseconds(), err != nil
			if v, ok := extra["ttft_ms"].(int64); ok && v > 0 {
				call.TTFTMS = &v
			}
			if msg != nil && msg.ResponseMeta != nil && msg.ResponseMeta.Usage != nil {
				u := msg.ResponseMeta.Usage
				call.Usage = &statistics.Usage{Prompt: int64(u.PromptTokens), Cached: int64(u.PromptTokenDetails.CachedTokens), CacheWrite: int64(u.PromptTokenDetails.CacheWriteTokens), Output: int64(u.CompletionTokens), Total: int64(u.TotalTokens)}
			}
			statistics.RecordCall(span.statisticsRoot, call)
		})
	}
	attrs := maps.Clone(extra)
	if attrs == nil {
		attrs = map[string]any{}
	}
	var outcome LLMOutcome
	if msg != nil {
		if reqID := strings.TrimSpace(stringField(msg.Extra, "openai-request-id")); reqID != "" {
			runID := ""
			if span != nil {
				runID = strings.TrimSpace(span.span.TraceID)
			}
			slog.InfoContext(context.Background(), fmt.Sprintf("[model-response] provider_request_id=%s agent=%s source=%s mode=%s model=%q run_id=%s call_index=%d",
				reqID, strings.TrimSpace(agentKind), strings.TrimSpace(source), strings.TrimSpace(mode), strings.TrimSpace(modelName), runID, callIndex))
			attrs["provider_request_id"], outcome.ProviderRequestID = reqID, reqID
		}
		if msg.ResponseMeta != nil {
			outcome.FinishReason = strings.TrimSpace(msg.ResponseMeta.FinishReason)
			attrs["finish_reason"] = outcome.FinishReason
			AddTokenUsageAttrs(attrs, msg.ResponseMeta.Usage)
		}
		if tools := ToolNamesFromCalls(msg.ToolCalls); len(tools) > 0 {
			attrs["requested_tools"], outcome.RequestedTools = tools, tools
		}
	}
	if span != nil && (outcome.FinishReason != "" || len(outcome.RequestedTools) > 0 || outcome.ProviderRequestID != "") {
		span.observer.RecordLLMOutcome(outcome)
	}
	status, payload := "success", map[string]any{"source": traceContentSource, "purpose": traceContentPurpose, "status": "success", "message": msg}
	if err != nil {
		status, attrs["error"], payload["status"], payload["error_class"] = "error", err.Error(), "error", errorClass(err.Error())
	}
	emitTraceContent(span, "llm_output", callID, payload)
	span.Finish(status, attrs)
}

func AddTokenUsageAttrs(attrs map[string]any, u *agentschema.TokenUsage) {
	if attrs == nil || u == nil {
		return
	}
	if u.PromptTokens > 0 {
		attrs["prompt_tokens"], attrs["cached_prompt_tokens"], attrs["uncached_prompt_tokens"] = u.PromptTokens, u.PromptTokenDetails.CachedTokens, UncachedPromptTokens(u.PromptTokens, u.PromptTokenDetails.CachedTokens)
		if u.PromptTokenDetails.CacheWriteTokens > 0 {
			attrs["cache_write_prompt_tokens"] = u.PromptTokenDetails.CacheWriteTokens
		}
	}
	for k, v := range map[string]int{"completion_tokens": u.CompletionTokens, "reasoning_tokens": u.CompletionTokensDetails.ReasoningTokens, "total_tokens": u.TotalTokens} {
		if v > 0 {
			attrs[k] = v
		}
	}
}

func NewObserver(ledger *Ledger, rootSpanID string) *Observer {
	return NewObserverWithIdentity(ledger, rootSpanID, ledger.ID(), "")
}
func NewObserverWithIdentity(ledger *Ledger, rootSpanID, runID, sessionID string) *Observer {
	return &Observer{
		ledger: ledger, runID: strings.TrimSpace(runID), sessionID: strings.TrimSpace(sessionID), rootSpanID: rootSpanID,
		pendingTools: map[string]*Span{}, toolSpans: map[string]*Span{}, toolSeen: map[string]uint8{},
	}
}
func ContextWithObserver(ctx context.Context, obs *Observer) context.Context {
	if obs == nil {
		return ctx
	}
	return context.WithValue(ctx, runObserverKey{}, obs)
}
func ObserverFromContext(ctx context.Context) (obs *Observer) {
	if ctx != nil {
		obs, _ = ctx.Value(runObserverKey{}).(*Observer)
	}
	return obs
}
func (o *Observer) withLock(fn func()) {
	if o != nil {
		o.mu.Lock()
		defer o.mu.Unlock()
		fn()
	}
}
func (o *Observer) recordLLMSpan(spanID string) {
	if spanID != "" {
		o.withLock(func() { o.llmSpan, o.llmSpanCount = spanID, o.llmSpanCount+1 })
	}
}
func (o *Observer) LLMSpanCount() (n int) { o.withLock(func() { n = o.llmSpanCount }); return }
func (o *Observer) RecordLLMOutcome(outcome LLMOutcome) {
	outcome.FinishReason, outcome.ProviderRequestID, outcome.RequestedTools = strings.TrimSpace(outcome.FinishReason), strings.TrimSpace(outcome.ProviderRequestID), slices.Clone(outcome.RequestedTools)
	o.withLock(func() { o.lastLLMOutcome = outcome })
}
func (o *Observer) LastLLMOutcome() (out LLMOutcome) {
	o.withLock(func() { out = o.lastLLMOutcome })
	out.RequestedTools = slices.Clone(out.RequestedTools)
	return
}
func (o *Observer) RunID() string {
	if o != nil {
		return o.runID
	}
	return ""
}
func (o *Observer) SessionID() string {
	if o != nil {
		return o.sessionID
	}
	return ""
}
func (o *Observer) hasToolFlag(flag uint8, id, name string) (ok bool) {
	o.withLock(func() { ok = o.toolSeen[cmp.Or(id, name)]&flag != 0 })
	return
}
func (o *Observer) HasToolDecision(id, name string) bool {
	return o.hasToolFlag(obsFlagDecision, id, name)
}
func (o *Observer) HasToolExecution(id, name string) bool {
	return o.hasToolFlag(obsFlagResult, id, name)
}
func (o *Observer) newToolSpan(execID, parentCallID string, attrs map[string]any) *Span {
	parentSpanID := cmp.Or(o.toolSpans[strings.TrimSpace(parentCallID)].SpanID(), o.llmSpan, o.rootSpanID)
	span := newSpan(o.ledger.ID(), o.ledger, parentSpanID, "tool_call", attrs)
	if execID != "" {
		o.toolSpans[execID] = span
	}
	return span
}
func (o *Observer) RecordToolDecision(d agenttool.Decision) {
	o.withLock(func() {
		if o.ledger == nil {
			return
		}
		key := cmp.Or(d.ExecutionID, d.ToolName)
		o.toolSeen[key] |= obsFlagDecision
		_ = o.ledger.RecordToolDecision(d)
		o.pendingTools[key] = o.newToolSpan(d.ExecutionID, d.ParentCallID, toolDecisionAttrs(d))
	})
}
func (o *Observer) RecordToolExecution(r agenttool.ExecutionRecord) {
	r = cloneExecutionRecord(r)
	o.withLock(func() {
		key := cmp.Or(r.ExecutionID, r.ToolName)
		o.toolSeen[key] |= obsFlagResult
		o.toolExecutions = append(o.toolExecutions, r)
		if o.ledger == nil {
			return
		}
		_ = o.ledger.RecordToolExecution(r)
		span := o.pendingTools[key]
		delete(o.pendingTools, key)
		if span == nil {
			span = o.newToolSpan(r.ExecutionID, r.ParentCallID, map[string]any{"tool_name": r.ToolName, "execution_id": r.ExecutionID, "provider_call_id": r.ProviderCallID})
		}
		attrs := toolExecutionAttrs(r)
		attrs["recorded_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		if r.Error != "" {
			attrs["error"] = r.Error
		}
		emitTraceContent(span, "tool_output", cmp.Or(strings.TrimSpace(r.ProviderCallID), strings.TrimSpace(r.ExecutionID)), map[string]any{
			"source": traceToolSource, "purpose": traceContentPurpose, "tool_name": r.ToolName, "provider_call_id": r.ProviderCallID,
			"execution_id": r.ExecutionID, "status": r.Status, "result": r.Result, "error": r.Error,
			"original_bytes": r.OriginalBytes, "returned_bytes": r.ReturnedBytes, "truncated": r.Truncated,
		})
		span.Finish(cmp.Or(r.Status, "success"), attrs)
	})
}
func (o *Observer) ToolExecutions() (out []agenttool.ExecutionRecord) {
	o.withLock(func() {
		out = make([]agenttool.ExecutionRecord, len(o.toolExecutions))
		for i, r := range o.toolExecutions {
			out[i] = cloneExecutionRecord(r)
		}
	})
	return
}
func cloneExecutionRecord(r agenttool.ExecutionRecord) agenttool.ExecutionRecord {
	r.RetryModules, r.LoreItemIDs, r.DeletedLoreItemIDs = slices.Clone(r.RetryModules), slices.Clone(r.LoreItemIDs), slices.Clone(r.DeletedLoreItemIDs)
	return r
}
func modelInputLogCacheAttribution(messages []*agentschema.Message, tools []map[string]any) map[string]string {
	fp := func(v any) string {
		if data, err := json.Marshal(v); err == nil && len(data) > 0 {
			sum := sha256.Sum256(data)
			return hex.EncodeToString(sum[:8])
		}
		return ""
	}
	var system []*agentschema.Message
	for _, m := range messages {
		if m != nil && m.Role == agentschema.System {
			system = append(system, m)
		}
	}
	return nonEmptyAttrs("message_fingerprint", fp(messages), "system_prompt_fingerprint", fp(system), "tool_schema_fingerprint", fp(tools))
}
func modelInputLogConfig(cfg providers.ModelConfig) map[string]any {
	m := compactLedgerMap(map[string]any{
		"provider": string(cfg.Provider), "protocol": string(cfg.Protocol), "model": cfg.Model, "base_url": cfg.BaseURL,
		"max_output_tokens": cfg.MaxOutputTokens, "temperature": cfg.Temperature, "output_format": cfg.OutputFormat,
	})
	m["thinking_level"] = cfg.ThinkingLevel
	return m
}
func modelInputLogTools(tools []*agentschema.ToolInfo) (out []map[string]any) {
	for _, t := range tools {
		if t == nil {
			continue
		}
		item := compactLedgerMap(map[string]any{"name": t.Name, "description": t.Desc})
		if len(t.Extra) > 0 {
			item["extra"] = t.Extra
		}
		if t.ParamsOneOf != nil {
			if params, err := t.ParamsOneOf.ToJSONSchema(); err != nil {
				item["parameters_error"] = err.Error()
			} else {
				item["parameters"] = params
			}
		}
		out = append(out, item)
	}
	return out
}
func logFullModelInput(callID, runID, spanID, agentKind, source, mode string, modelCfg map[string]any, cache map[string]string, messages []*agentschema.Message, tools []map[string]any) string {
	if !modelInputLogEnabled.Load() {
		return ""
	}
	if callID = strings.TrimSpace(callID); callID == "" {
		callID = fmt.Sprintf("llm-%d", modelInputLogSeq.Add(1))
	}
	rec := compactLedgerMap(map[string]any{
		"type": "model_input", "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "call_id": callID,
		"run_id": strings.TrimSpace(runID), "span_id": strings.TrimSpace(spanID),
		"agent_kind": strings.TrimSpace(agentKind), "source": strings.TrimSpace(source), "mode": strings.TrimSpace(mode),
	})
	rec["model_config"], rec["message_count"], rec["tool_count"], rec["cache_attribution"], rec["messages"] = modelCfg, len(messages), len(tools), cache, messages
	if len(tools) > 0 {
		rec["tools"] = tools
	}
	payload, err := json.Marshal(rec)
	if err != nil {
		slog.Warn("[llm-input-log] marshal failed", "call_id", callID, "error", err)
		return ""
	}
	modelInputLogMu.Lock()
	defer modelInputLogMu.Unlock()
	if err = os.MkdirAll(filepath.Dir(modelInputLogPath), 0o755); err == nil {
		var lines []string
		if existing, readErr := os.ReadFile(modelInputLogPath); readErr == nil && len(strings.TrimSpace(string(existing))) > 0 {
			lines = strings.Split(strings.TrimSpace(string(existing)), "\n")
		}
		if lines = append(lines, string(payload)); len(lines) > modelInputLogMaxLines {
			lines = lines[len(lines)-modelInputLogMaxLines:]
		}
		err = os.WriteFile(modelInputLogPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	}
	if err != nil {
		slog.Warn("[llm-input-log] write failed", "call_id", callID, "error", err)
		return ""
	}
	return callID
}
func NewModelInputLoggingMiddleware(agentKind string, cfg providers.ModelConfig, contextWindowTokens, providerInputMaxBytes int, _ prompts.SystemPromptComposition) agentmiddleware.Middleware {
	return &modelInputLoggingMiddleware{agentKind: agentKind, config: cfg, contextWindowTokens: contextWindowTokens, providerInputMaxBytes: providerInputMaxBytes}
}
func (m *modelInputLoggingMiddleware) WrapModel(_ context.Context, wrapped agentmodel.BaseChatModel, mc *agentmiddleware.ModelContext) (agentmodel.BaseChatModel, error) {
	var tools []*agentschema.ToolInfo
	if mc != nil {
		tools = cloneToolInfos(mc.Tools)
	}
	return &modelInputLoggingChatModel{m, wrapped, tools}, nil
}
func (m *modelInputLoggingChatModel) InputEstimator() agentmodel.InputEstimator {
	return m.config.InputEstimator()
}
func (m *modelInputLoggingChatModel) prepareCall(ctx context.Context, input []*agentschema.Message, opts []agentmodel.ModelOption, mode string, stream bool) (*Span, string, string, context.Context, []agentmodel.ModelOption, error) {
	if err := modelio.ValidateInput(m.agentKind, m.config, input, m.tools, m.providerInputMaxBytes, m.contextWindowTokens); err != nil {
		return nil, "", "", ctx, nil, err
	}
	source := modelio.TraceSource(ctx)
	span, callID, spanCtx := BeginLLMCallTrace(ctx, m.agentKind, source, mode, m.config, input, m.tools, stream)
	if len(m.tools) > 0 {
		opts = append(slices.Clone(opts), agentmodel.WithTools(cloneToolInfos(m.tools)))
	}
	return span, callID, source, spanCtx, opts, nil
}
func (m *modelInputLoggingChatModel) Generate(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	span, callID, source, spanCtx, callOpts, err := m.prepareCall(ctx, input, opts, "generate", false)
	if err != nil {
		return nil, err
	}
	msg, err := m.inner.Generate(spanCtx, input, callOpts...)
	FinishLLMCallTrace(span, callID, m.agentKind, source, "generate", m.config.Model, 0, msg, err, nil)
	return msg, err
}
func (m *modelInputLoggingChatModel) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	span, callID, source, spanCtx, callOpts, err := m.prepareCall(ctx, input, opts, "stream", true)
	if err != nil {
		return nil, err
	}
	started := time.Now()
	var firstChunk time.Time
	var chunks []*agentschema.Message
	finish := func(msg *agentschema.Message, runErr error, extra map[string]any) {
		FinishLLMCallTrace(span, callID, m.agentKind, source, "stream", m.config.Model, 0, msg, runErr, extra)
	}
	ttftExtra := func() map[string]any {
		if firstChunk.IsZero() {
			return map[string]any{"ttft_ms": int64(0)}
		}
		return map[string]any{"ttft_ms": firstChunk.Sub(started).Milliseconds()}
	}
	stream, err := m.inner.Stream(spanCtx, input, callOpts...)
	if err != nil {
		finish(nil, err, nil)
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
	}, agentstream.WithErrWrapper(func(err error) error { finish(nil, err, ttftExtra()); return err }), agentstream.WithOnEOF(func() (any, error) {
		msg, concatErr := agentschema.ConcatMessages(chunks)
		finish(msg, concatErr, ttftExtra())
		return nil, io.EOF
	})), nil
}
func cloneToolInfos(tools []*agentschema.ToolInfo) (out []*agentschema.ToolInfo) {
	for _, item := range tools {
		if item == nil {
			continue
		}
		var cloned agentschema.ToolInfo
		if data, err := json.Marshal(item); err == nil && json.Unmarshal(data, &cloned) == nil {
			out = append(out, &cloned)
		} else {
			out = append(out, &agentschema.ToolInfo{Name: item.Name, Desc: item.Desc, ParamsOneOf: item.ParamsOneOf})
		}
	}
	return out
}
