package external

import (
	"context"
	"errors"

	"denova/config"
	agentcompaction "denova/internal/agents/context/compaction"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
)

// ProviderCompactionSupported reports whether an engine can compact its own
// provider conversation. Antigravity and Grok expose no compaction protocol, so
// product-side checkpoint maintenance is the only durable option there.
func ProviderCompactionSupported(kind config.RuntimeID) bool {
	switch kind {
	case config.RuntimeAntigravity, config.RuntimeGrok:
		return false
	default:
		return true
	}
}

// SaveStandaloneCheckpoint appends a session-scoped context.checkpoint record
// outside a running operation so manual compaction shares the exact canonical
// checkpoint read by normal turns across writing and general chat views.
func SaveStandaloneCheckpoint(ctx context.Context, sess *session.Session, checkpoint externaljournal.Checkpoint) error {
	var revision uint64
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		revision = state.Config.Revision
		return state.Projection.RequireIdle()
	}); err != nil {
		return err
	}
	record, err := externaljournal.NewRecord(externaljournal.ContextCheckpoint, "", revision, checkpoint)
	if err != nil {
		return err
	}
	return sess.UpdateExternal(ctx, revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
		if err := state.Projection.RequireIdle(); err != nil {
			return session.ExternalTransaction{}, err
		}
		return session.ExternalTransaction{Records: []externaljournal.Record{record}}, nil
	})
}

// CompactSession performs maintenance without admitting a user or assistant
// message. The caller holds its product admission fence for the entire call.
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
		Key:      sessionKey,
		Boundary: request.SourceBoundary, Input: request.Input,
		Prepare: func(ctx context.Context, input Input, adapter Adapter) (Input, error) {
			return prepare(ctx, HistoryPreparation{Input: input, Adapter: adapter,
				ProviderInputMaxBytes: request.ProviderInputMaxBytes, ResolveMedia: projection.media().Resolve, LoadHistory: request.LoadHistory})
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

// CompactThroughCheckpoint is the fallback for engines without a compaction
// protocol. Canonical history is summarized into a product checkpoint and any
// cached provider session binding is removed so the next turn rebuilds from it.
func CompactThroughCheckpoint(
	ctx context.Context,
	runtime *Runtime,
	sessionKey string,
	source Input,
	providerInputMaxBytes int,
	resolveMedia func(context.Context, Input) (Input, error),
	loadHistory func(context.Context) ([]Message, error),
	prepare func(context.Context, HistoryPreparation) (Input, error),
	observer *MaintenanceObserver,
) (agentcompaction.Result, error) {
	adapter, release, err := runtime.Acquire(ctx)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	defer release()
	input := source
	input.Selection = runtime.Selection
	// Maintenance is provider-session independent: no resume, no accumulated
	// usage and no bound working directory may leak into the summary attempt.
	input.Directory, input.SessionID, input.CumulativeUsage = "", "", nil
	checkpointSaved := false
	if _, err := prepare(ctx, HistoryPreparation{
		Input:                 input,
		Adapter:               adapter,
		ProviderInputMaxBytes: providerInputMaxBytes,
		Force:                 true,
		ResolveMedia:          resolveMedia,
		LoadHistory:           loadHistory,
		OnCheckpointSaved:     func() { checkpointSaved = true },
	}); err != nil {
		return agentcompaction.Result{}, err
	}
	if !checkpointSaved {
		return agentcompaction.Result{SkippedReason: "no_progress"}, nil
	}
	if err := runtime.Invalidate(sessionKey); err != nil {
		return agentcompaction.Result{}, err
	}
	// The checkpoint is already persisted through SaveCheckpoint; report the
	// maintenance so the conversation leaves its pending state.
	if err := observer.Emit(agentrun.Event{Type: "context_compaction", Data: map[string]any{
		"status": "completed", "phase": "agent", "runtime_managed": false,
	}}); err != nil {
		return agentcompaction.Result{}, err
	}
	return agentcompaction.Result{Triggered: true}, nil
}
