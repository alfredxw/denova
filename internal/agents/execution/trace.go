package execution

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	"denova/internal/statistics"

	"github.com/alfredxw/denova/agent"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
)

// runTrace projects the public Agent lifecycle into Denova's bounded local trace.
type runTrace struct {
	mu             sync.Mutex
	runID          string
	ledger         *agentrun.Ledger
	rootSpan       *agentrun.Span
	observer       *agentrun.Observer
	openAttempted  bool
	finished       bool
	closed         bool
	modelCallCount int
	toolArgsBytes  map[string]int
	parentRunID    string
	childRuns      map[string]string
}

func newRunTrace(runID string) *runTrace {
	return &runTrace{
		runID: strings.TrimSpace(runID), toolArgsBytes: make(map[string]int), childRuns: make(map[string]string),
	}
}

func (reg *cycleRegistration) BindPublicRunTrace(ctx context.Context, runID string) context.Context {
	if reg == nil {
		return ctx
	}
	reg.mu.Lock()
	if reg.trace == nil {
		reg.trace = newRunTrace(runID)
	}
	trace, options := reg.trace, reg.options
	reg.mu.Unlock()
	return trace.bindContext(ctx, options, runID)
}

func traceForRun(reg *cycleRegistration, runID string) *runTrace {
	if reg == nil {
		return newRunTrace(runID)
	}
	reg.mu.Lock()
	if reg.trace == nil {
		reg.trace = newRunTrace(runID)
	}
	trace := reg.trace
	reg.mu.Unlock()
	trace.mu.Lock()
	if trace.runID == "" {
		trace.runID = strings.TrimSpace(runID)
	}
	trace.mu.Unlock()
	return trace
}

func (trace *runTrace) bindContext(ctx context.Context, options agentrun.Options, runID string) context.Context {
	ctx = statistics.WithProject(ctx, options.StateRoot)
	if trace == nil {
		return ctx
	}
	trace.mu.Lock()
	if trace.runID == "" {
		trace.runID = strings.TrimSpace(runID)
	}
	if err := trace.openLocked(options); err != nil {
		trace.mu.Unlock()
		slog.WarnContext(ctx, "[agent-public-runtime] bind run trace failed", "run_id", runID, "error", err)
		return ctx
	}
	ledger, rootSpan, observer := trace.ledger, trace.rootSpan, trace.observer
	trace.mu.Unlock()
	if ledger == nil || observer == nil {
		return ctx
	}
	parentSpanID := ""
	if rootSpan != nil {
		parentSpanID = rootSpan.SpanID()
	}
	return agentrun.ContextWithObserver(agentrun.ContextWithRunTrace(ctx, ledger.ID(), ledger, parentSpanID), observer)
}

func (trace *runTrace) record(reg *cycleRegistration, event agentevent.Event) error {
	if trace == nil {
		return nil
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.finished || trace.closed {
		return nil
	}
	var options agentrun.Options
	if reg != nil {
		reg.mu.RLock()
		options = reg.options
		reg.mu.RUnlock()
	}
	if err := trace.openLocked(options); err != nil || trace.ledger == nil {
		return err
	}
	switch payload := event.Payload.(type) {
	case agentevent.NestedEvent:
		return trace.recordChildRun(agentrun.RunTraceReference{
			ID: payload.Child.RunID, SessionID: payload.SessionID, AgentName: payload.Source.Name, ParentCallID: payload.ParentCallID,
		})
	case agentevent.RunAccepted:
		return trace.ledger.Record("run_started", map[string]any{"phase": "accepted", "command_id": payload.CommandID})
	case agentevent.RunStarted:
		return trace.ledger.Record("agent_cycle", map[string]any{"phase": "started", "count": payload.Cycle})
	case agentevent.ModelCompleted:
		trace.modelCallCount++
		if trace.observer != nil && trace.observer.LLMSpanCount() >= trace.modelCallCount {
			return nil
		}
		now := time.Now().UTC()
		cached := payload.Usage.PromptTokenDetails.CachedTokens
		uncached := max(payload.Usage.PromptTokens-cached, 0)
		attrs := map[string]any{
			"source": payload.Source.Name, "finish_reason": payload.FinishReason,
			"prompt_tokens": payload.Usage.PromptTokens, "cached_prompt_tokens": cached,
			"uncached_prompt_tokens": uncached, "completion_tokens": payload.Usage.CompletionTokens,
			"reasoning_tokens": payload.Usage.CompletionTokensDetails.ReasoningTokens, "total_tokens": payload.Usage.TotalTokens,
		}
		if cw := payload.Usage.PromptTokenDetails.CacheWriteTokens; cw > 0 {
			attrs["cache_write_prompt_tokens"] = cw
		}
		return trace.ledger.RecordTraceSpan(agentrun.TraceSpanRecord{
			TraceID: trace.runID, SpanID: fmt.Sprintf("model-%d", trace.modelCallCount),
			Name: "llm_call", Status: "success", StartedAt: now, EndedAt: now, Attrs: attrs,
		})
	case agentevent.ToolStarted:
		if trace.observer != nil && trace.observer.HasToolDecision(payload.CallID, payload.Name) {
			return nil
		}
		argsComplete := true
		trace.toolArgsBytes[payload.CallID] = len(payload.Arguments)
		source, descriptor := sdktool.ToolSourceOther, sdktool.ToolDescriptor{}
		if payload.Descriptor != nil {
			source, descriptor = sdktool.ToolSource(payload.Descriptor.Source), *payload.Descriptor
		}
		return trace.ledger.RecordToolDecision(agenttool.Decision{
			ToolName: payload.Name, ProviderCallID: firstNonEmpty(payload.ProviderCallID, payload.CallID),
			ExecutionID: payload.CallID, Source: source, Capability: descriptor.Capability, Action: "allowed",
			MutationScope: descriptor.MutationScope, PostCheck: descriptor.PostCheck, Descriptor: descriptor,
			ArgsBytes: len(payload.Arguments), ArgsComplete: &argsComplete,
		})
	case agentevent.ToolFinished:
		if (payload.Name == "send" || payload.Name == "task") && payload.Projection != nil {
			for _, child := range agentrun.TaskRunTraceReferences(payload.Projection.ModelContent) {
				child.ParentCallID = payload.CallID
				if err := trace.recordChildRun(child); err != nil {
					return err
				}
			}
		}
		if trace.observer != nil && trace.observer.HasToolExecution(payload.CallID, payload.Name) {
			return nil
		}
		return trace.recordToolFinished(payload)
	case agentevent.RunSettled:
		trace.finished = true
		status := traceStatus(payload.Status)
		if trace.rootSpan != nil {
			trace.rootSpan.Finish(status, nil)
		}
		return trace.ledger.RecordFinish(status, payload.Reason, 0)
	default:
		return nil
	}
}

func (trace *runTrace) openLocked(options agentrun.Options) error {
	if trace == nil || trace.ledger != nil || trace.openAttempted || trace.runID == "" {
		return nil
	}
	trace.openAttempted = true
	ledger, err := agentrun.NewLedgerForRun(options.Workspace, agentrun.DefaultLoopPolicy().RunLedger, options, trace.runID)
	if err != nil {
		return err
	}
	trace.ledger = ledger
	if ledger != nil {
		if trace.parentRunID != "" {
			if err := ledger.Record("parent_run", map[string]any{"id": trace.parentRunID}); err != nil {
				return err
			}
		}
		trace.rootSpan = agentrun.StartRootTraceSpan(ledger, map[string]any{
			"project_id": options.ProjectID, "agent_kind": options.AgentKind, "mode": options.Mode,
		})
		rootSpanID := ""
		if trace.rootSpan != nil {
			rootSpanID = trace.rootSpan.SpanID()
		}
		trace.observer = agentrun.NewObserverWithIdentity(ledger, rootSpanID, trace.runID, options.SessionID, options.ReviewThreadID)
	}
	return nil
}

func (trace *runTrace) recordChildRun(child agentrun.RunTraceReference) error {
	if callID, exists := trace.childRuns[child.ID]; exists && (callID != "" || child.ParentCallID == "") {
		return nil
	}
	if err := trace.ledger.Record("child_run", map[string]any{
		"id": child.ID, "session_id": child.SessionID, "agent_name": child.AgentName, "parent_call_id": child.ParentCallID,
	}); err != nil {
		return err
	}
	trace.childRuns[child.ID] = child.ParentCallID
	return nil
}

func (trace *runTrace) recordToolFinished(payload agentevent.ToolFinished) error {
	status := "success"
	record := agenttool.ExecutionRecord{
		ToolName: payload.Name, ProviderCallID: firstNonEmpty(payload.ProviderCallID, payload.CallID), ExecutionID: payload.CallID,
	}
	if payload.Descriptor != nil {
		record.Descriptor = *payload.Descriptor
	}
	if argsBytes, ok := trace.toolArgsBytes[payload.CallID]; ok {
		argsComplete := true
		record.ArgsBytes, record.ArgsComplete = argsBytes, &argsComplete
		delete(trace.toolArgsBytes, payload.CallID)
	}
	if p := payload.Projection; p != nil {
		status = string(p.Status)
		record.SyntheticReason = string(p.SyntheticReason)
		record.OriginalBytes, record.ReturnedBytes = p.Metadata.OriginalModelBytes, p.Metadata.ReturnedModelBytes
		record.Truncated = p.Metadata.ModelTruncated || p.Metadata.DisplayTruncated
		record.Target, record.IdempotencyKey = p.Metadata.Target, p.Metadata.IdempotencyKey
	} else if payload.IsError {
		status = "error"
	}
	record.Status = status
	if status != "success" {
		record.Error = "tool execution failed"
	}
	return trace.ledger.RecordToolExecution(record)
}

func (trace *runTrace) close() error {
	if trace == nil {
		return nil
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.ledger == nil || trace.closed {
		return nil
	}
	trace.closed = true
	if !trace.finished {
		if trace.rootSpan != nil {
			trace.rootSpan.Finish("error", nil)
		}
		if err := trace.ledger.RecordFinish("error", "public Agent event stream closed before settlement", 0); err != nil {
			_ = trace.ledger.Close()
			return err
		}
	}
	return trace.ledger.Close()
}

func traceStatus(status agent.ResultStatus) string {
	switch status {
	case agentschema.ResultCompleted:
		return "success"
	case agentschema.ResultAborted:
		return "aborted"
	case agentschema.ResultBlocked:
		return "blocked"
	default:
		return "error"
	}
}
