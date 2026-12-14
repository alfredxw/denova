package external

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"denova/config"
	agentcompaction "denova/internal/agents/context/compaction"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func ProviderCompactionSupported(kind config.RuntimeID) bool {
	return kind != config.RuntimeAntigravity && kind != config.RuntimeGrok
}

type MaintenanceObserver struct {
	Append    func(session.DisplayEvent) error
	EmitEvent func(agentrun.Event)
	Completed bool
}

func (o *MaintenanceObserver) Emit(event agentrun.Event) error {
	if event.Type != "context_compaction" {
		return nil
	}
	if display, ok := CompactionDisplay(event); ok {
		if err := o.Append(display); err != nil {
			return err
		}
		o.Completed = display.Status == "success"
	}
	if o.EmitEvent != nil {
		o.EmitEvent(event)
	}
	return nil
}

func (*MaintenanceObserver) CallTool(context.Context, ToolCall) (ToolResult, error) {
	return ToolResult{}, errors.New("product tools are unavailable during context maintenance")
}

func CompactionDisplay(event agentrun.Event) (session.DisplayEvent, bool) {
	status := event.DataString("status")
	if event.Type != "context_compaction" || (status != "completed" && status != "failed") {
		return session.DisplayEvent{}, false
	}
	mapped := "error"
	if status == "completed" {
		mapped = "success"
	}
	runtimeManaged := true
	if data, ok := event.Data.(map[string]any); ok {
		if v, found := data["runtime_managed"].(bool); found {
			runtimeManaged = v
		}
	}
	return session.DisplayEvent{
		ID: event.DataString("id"), Role: "context_compaction", Status: mapped,
		Content: event.DataString("summary"), Phase: event.DataString("phase"),
		RuntimeManaged: runtimeManaged, CreatedAt: time.Now().UTC(),
	}, true
}

func UsageDisplay(usage *agentschema.TokenUsage) session.DisplayEvent {
	return session.DisplayEvent{
		Role: "token_usage", PromptTokens: usage.PromptTokens, CompletionTokens: usage.CompletionTokens,
		CachedPromptTokens: usage.PromptTokenDetails.CachedTokens, CacheWritePromptTokens: usage.PromptTokenDetails.CacheWriteTokens,
		ReasoningTokens: usage.CompletionTokensDetails.ReasoningTokens, TotalTokens: usage.TotalTokens, CreatedAt: time.Now().UTC(),
	}
}

func SaveStandaloneCheckpoint(ctx context.Context, sess *session.Session, checkpoint externaljournal.Checkpoint) error {
	var revision uint64
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		revision = state.Config.Revision
		return state.Projection.RequireIdle()
	}); err != nil {
		return err
	}
	rec, err := externaljournal.NewRecord(externaljournal.ContextCheckpoint, "", revision, checkpoint)
	if err != nil {
		return err
	}
	return sess.UpdateExternal(ctx, revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
		return session.ExternalTransaction{Records: []externaljournal.Record{rec}}, state.Projection.RequireIdle()
	})
}

func CompactSession(ctx context.Context, request StartRequest, prepare func(context.Context, HistoryPreparation) (Input, error)) (agentcompaction.Result, error) {
	_, wire, err := prepareTools(ctx, request.Definitions)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	request.Input.Tools = wire
	if err := Reconcile(ctx, request.Session, request.ToolPolicy.Workspace, request.AttachmentRoot); err != nil {
		return agentcompaction.Result{}, err
	}
	var incarnation string
	if err := request.Session.ReadExternal(ctx, func(state session.ExternalState) error {
		incarnation = state.Incarnation
		return state.Projection.RequireIdle()
	}); err != nil {
		return agentcompaction.Result{}, err
	}
	sessionKey := request.ProjectID + "/" + request.Session.ID + "/" + incarnation
	projection := &Operation{request: request}
	observer := &MaintenanceObserver{Append: request.Session.AppendDisplayEvent, EmitEvent: request.Emit}
	if !ProviderCompactionSupported(request.Runtime.Selection.Kind) {
		return CompactThroughCheckpoint(ctx, request.Runtime, sessionKey, request.Input, request.ProviderInputMaxBytes, projection.media().Resolve, request.LoadHistory, prepare, observer)
	}
	result, err := request.Runtime.Compact(ctx, SessionRequest{
		Key: sessionKey, Boundary: request.SourceBoundary, Input: request.Input,
		Prepare: func(ctx context.Context, input Input, adapter Adapter) (Input, error) {
			return prepare(ctx, HistoryPreparation{Input: input, Adapter: adapter, ProviderInputMaxBytes: request.ProviderInputMaxBytes, ResolveMedia: projection.media().Resolve, LoadHistory: request.LoadHistory})
		},
	}, observer)
	if result.Usage != nil {
		display := UsageDisplay(result.Usage)
		display.AgentKind = request.ToolPolicy.AgentKind
		err = errors.Join(err, request.Session.AppendDisplayEvent(display))
	}
	if err == nil && !observer.Completed {
		err = errors.New("runtime did not acknowledge context compaction")
	}
	return agentcompaction.Result{Triggered: observer.Completed, RuntimeManaged: true}, err
}

func CompactThroughCheckpoint(ctx context.Context, runtime *Runtime, sessionKey string, source Input, providerInputMaxBytes int, resolveMedia func(context.Context, Input) (Input, error), loadHistory func(context.Context) ([]Message, error), prepare func(context.Context, HistoryPreparation) (Input, error), observer *MaintenanceObserver) (agentcompaction.Result, error) {
	adapter, release, err := runtime.Acquire(ctx)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	defer release()
	input := source
	input.Selection, input.Directory, input.SessionID, input.CumulativeUsage = runtime.Selection, "", "", nil
	saved := false
	if _, err := prepare(ctx, HistoryPreparation{
		Input: input, Adapter: adapter, ProviderInputMaxBytes: providerInputMaxBytes, Force: true,
		ResolveMedia: resolveMedia, LoadHistory: loadHistory, OnCheckpointSaved: func() { saved = true },
	}); err != nil {
		return agentcompaction.Result{}, err
	}
	if !saved {
		return agentcompaction.Result{SkippedReason: "no_progress"}, nil
	}
	if err := runtime.Invalidate(sessionKey); err != nil {
		return agentcompaction.Result{}, err
	}
	if err := observer.Emit(agentrun.Event{Type: "context_compaction", Data: map[string]any{"status": "completed", "phase": "agent", "runtime_managed": false}}); err != nil {
		return agentcompaction.Result{}, err
	}
	return agentcompaction.Result{Triggered: true}, nil
}

func PlanEvent(items []agentevent.TodoItem) agentrun.Event {
	if items == nil {
		items = []agentevent.TodoItem{}
	}
	return agentrun.Event{Type: "todo_updated", Data: map[string]any{"id": "plan-" + rand.Text(), "schema": "agent.todo.v1", "items": items, "runtime_managed": true}}
}

func PlanItems(event agentrun.Event) ([]agentevent.TodoItem, error) {
	raw, err := json.Marshal(event.Data)
	if err != nil {
		return nil, err
	}
	var snap struct {
		Items []agentevent.TodoItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, err
	}
	for _, item := range snap.Items {
		if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.Text) == "" {
			return nil, fmt.Errorf("runtime plan requires item identity and text")
		}
		if item.Status != agentevent.TodoPending && item.Status != agentevent.TodoInProgress && item.Status != agentevent.TodoCompleted {
			return nil, fmt.Errorf("unknown runtime plan status %q", item.Status)
		}
	}
	return snap.Items, nil
}

func PlanDisplay(event agentrun.Event) (session.DisplayEvent, error) {
	items, err := PlanItems(event)
	if err != nil {
		return session.DisplayEvent{}, err
	}
	content, err := json.Marshal(map[string]any{"schema": "agent.todo.v1", "items": items})
	return session.DisplayEvent{ID: event.DataString("id"), Role: "todo_updated", Content: string(content), CreatedAt: time.Now().UTC()}, err
}
