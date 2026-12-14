package external

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"denova/config"
	agentcompaction "denova/internal/agents/context/compaction"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

var (
	ErrSessionUnavailable = errors.New("runtime session cache is unavailable")
	ErrSuspended          = errors.New("external execution suspended")
	ErrSteered            = errors.New("external execution redirected")
)

const runtimeCacheVersion uint16 = 2

// Runtime owns disposable provider session bindings at the application boundary.
type Runtime struct {
	Selection                config.RuntimeSelection
	Acquire                  func(context.Context) (Adapter, func(), error)
	CacheRoot, ConnectionKey string
}

type SessionRequest struct {
	Key, Boundary string
	Input         Input
	Prepare       func(context.Context, Input, Adapter) (Input, error)
}

type runtimeCache struct {
	Version         uint16                  `json:"version"`
	SessionID       string                  `json:"session_id"`
	Boundary        string                  `json:"boundary"`
	PrefixKey       string                  `json:"prefix_key"`
	CumulativeUsage *agentschema.TokenUsage `json:"cumulative_usage,omitempty"`
}

type SessionResult struct {
	Result
	Session *RuntimeSession
}

// RuntimeSession owns a provider lease through canonical commit and optional Goal evaluation.
type RuntimeSession struct {
	EvaluationUsage  func(context.Context, *agentschema.TokenUsage) error
	adapter          Adapter
	release          func()
	once             sync.Once
	input            Input
	cache            runtimeCache
	file, leaseFile  string
	leased, accepted bool
	stashed          []byte
	prepareInput     func(context.Context, Input, Adapter) (Input, error)
	rebuildAllowed   bool
}

func hashJSON(v any) (string, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	d := sha256.Sum256(body)
	return hex.EncodeToString(d[:]), nil
}

func (rt *Runtime) cacheDir(sessionKey string) (string, error) {
	root := rt.CacheRoot
	if root == "" {
		dir, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(dir, "denova", "runtime-sessions")
	}
	digest, err := hashJSON(struct {
		Key        string
		Selection  config.RuntimeSelection
		Connection string
	}{sessionKey, rt.Selection, rt.ConnectionKey})
	return filepath.Join(root, digest), err
}

func (rt *Runtime) Invalidate(sessionKey string) error {
	if rt == nil || sessionKey == "" {
		return nil
	}
	dir, err := rt.cacheDir(sessionKey)
	if err != nil {
		return err
	}
	var removeErr error
	for _, name := range []string{"binding.json", "binding.json.lease"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			removeErr = errors.Join(removeErr, err)
		}
	}
	return removeErr
}

func (rt *Runtime) prepare(ctx context.Context, req SessionRequest) (*RuntimeSession, error) {
	if rt.Acquire == nil || req.Key == "" {
		return nil, errors.New("runtime requires a connection source and product identity")
	}
	dir, err := rt.cacheDir(req.Key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	prefixKey, err := hashJSON(struct {
		Instructions  string
		Tools         []Tool
		PolicyVersion int
		Roots         [3]string
	}{req.Input.NativeInstructions(), req.Input.Tools, 2, [3]string{req.Input.Workspace, req.Input.StoreRoot, req.Input.DataRoot}})
	if err != nil {
		return nil, err
	}
	file := filepath.Join(dir, "binding.json")
	lease := &RuntimeSession{
		file: file, leaseFile: file + ".lease", input: req.Input, prepareInput: req.Prepare, rebuildAllowed: true,
		cache: runtimeCache{Version: runtimeCacheVersion, Boundary: req.Boundary, PrefixKey: prefixKey},
	}
	lease.input.Selection, lease.input.Directory = rt.Selection, dir
	if data, readErr := os.ReadFile(lease.file); readErr == nil {
		if err := os.Rename(lease.file, lease.leaseFile); err != nil {
			return nil, err
		}
		lease.leased = true
		if cached, err := DecodeJSON[runtimeCache](data); err == nil && cached.Version == runtimeCacheVersion && cached.Boundary == req.Boundary && cached.PrefixKey == prefixKey {
			lease.input.SessionID, lease.input.CumulativeUsage, lease.stashed = cached.SessionID, cached.CumulativeUsage, data
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	}
	if lease.adapter, lease.release, err = rt.Acquire(ctx); err != nil {
		_ = lease.Close()
		return nil, err
	}
	return lease, nil
}

func (rt *Runtime) Run(ctx context.Context, req SessionRequest, host Host) (SessionResult, error) {
	lease, err := rt.prepare(ctx, req)
	if err != nil {
		return SessionResult{}, err
	}
	res, err := lease.run(ctx, host)
	return SessionResult{Result: res, Session: lease}, err
}

func (lease *RuntimeSession) run(ctx context.Context, host Host) (Result, error) {
	attempt := func(input Input) (Result, error) {
		if lease.prepareInput != nil {
			var err error
			if input, err = lease.prepareInput(ctx, input, lease.adapter); err != nil {
				return Result{}, err
			}
		}
		return lease.adapter.Run(ctx, input, host)
	}
	input := lease.input
	if input.SessionID != "" {
		input.History = nil
	}
	slog.InfoContext(ctx, "[external-runtime] provider session", "resume", input.SessionID, "history", len(input.History))
	result, err := attempt(input)
	if errors.Is(err, ErrSessionUnavailable) && input.SessionID != "" && lease.rebuildAllowed {
		slog.InfoContext(ctx, "Rebuilding runtime cache from canonical conversation")
		input = lease.input
		input.SessionID, input.CumulativeUsage = "", nil
		result, err = attempt(input)
	}
	if err == nil || result.Settled {
		lease.input.SessionID, lease.cache.SessionID = result.SessionID, result.SessionID
		lease.input.CumulativeUsage, lease.cache.CumulativeUsage = result.CumulativeUsage, result.CumulativeUsage
		if result.Plan != nil {
			lease.input.Plan = result.Plan.Items
		}
		lease.input.History, lease.rebuildAllowed = nil, false
	}
	return result, err
}

func (lease *RuntimeSession) Continue(ctx context.Context, input Input, host Host) (Result, error) {
	lease.input.Text, lease.input.Attachments, lease.input.Tools = input.Text, input.Attachments, input.Tools
	return lease.run(ctx, host)
}

func (lease *RuntimeSession) Accept(_ context.Context, boundary string) error {
	if lease.cache.SessionID == "" {
		return nil
	}
	lease.cache.Boundary = boundary
	body, err := json.Marshal(lease.cache)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(lease.file, body); err != nil {
		return err
	}
	lease.accepted = true
	if lease.leased {
		_ = os.Remove(lease.leaseFile)
	}
	return nil
}

func (lease *RuntimeSession) Close() error {
	lease.once.Do(func() {
		if lease.release != nil {
			lease.release()
		}
		if !lease.accepted && len(lease.stashed) > 0 {
			if _, err := os.Stat(lease.file); errors.Is(err, os.ErrNotExist) {
				_ = writeFileAtomic(lease.file, lease.stashed)
			}
		}
		if lease.leased {
			_ = os.Remove(lease.leaseFile)
		}
	})
	return nil
}

func writeFileAtomic(path string, body []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(body); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (lease *RuntimeSession) Evaluate(ctx context.Context, prompt string) (Result, error) {
	if lease.input.SessionID == "" {
		return Result{}, errors.New("runtime cannot fork without a session handle")
	}
	input := lease.input
	input.Mode, input.Text, input.Tools, input.History, input.Attachments = OperationEvaluate, prompt, nil, nil, nil
	res, err := lease.adapter.Run(ctx, input, MaintenanceHost{})
	if lease.EvaluationUsage != nil && res.Usage != nil {
		err = errors.Join(err, lease.EvaluationUsage(context.WithoutCancel(ctx), res.Usage))
	}
	return res, err
}

func (rt *Runtime) Compact(ctx context.Context, req SessionRequest, host Host) (Result, error) {
	req.Input.Mode = OperationCompact
	res, err := rt.Run(ctx, req, host)
	if res.Session != nil {
		defer res.Session.Close()
	}
	if err != nil {
		return res.Result, err
	}
	return res.Result, res.Session.Accept(ctx, req.Boundary)
}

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
	mapped, runtimeManaged := "error", true
	if status == "completed" {
		mapped = "success"
	}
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
	snap, err := DecodeJSON[struct {
		Items []agentevent.TodoItem `json:"items"`
	}](raw)
	if err != nil {
		return nil, err
	}
	for _, item := range snap.Items {
		if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.Text) == "" {
			return nil, errors.New("runtime plan requires item identity and text")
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
