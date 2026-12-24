// Package agentruntime is Denova's runtime boundary. It binds product sessions
// to Native execution or external adapters without modifying the agent module.
package agentruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	"denova/internal/agents/sessionjournal"
	"denova/internal/interactive"

	sdkexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

var (
	ErrOperationActive = errors.New("agent operation is already active")
	ErrOperationPaused = errors.New("agent operation is paused")
)

type Command struct {
	Kind            agentexecution.CommandKind
	CommandID       string
	OperationID     agentrun.OperationID
	TargetCommandID agentrun.CommandID
	Reason          string
	Input           agentchat.ChatRequest
}

func RecoveryActionKey(action agentexecution.RuntimeRecoveryAction) string {
	return strings.Join([]string{action.ActionID, string(action.Kind), string(action.CommandID), string(action.OperationID)}, "\x00")
}

func ValidateRecoveryAction(status agentrun.RuntimeStatus, selected agentexecution.RuntimeRecoveryAction) error {
	for _, action := range agentexecution.RuntimeRecoveryActions(status) {
		if action == selected {
			return nil
		}
	}
	return fmt.Errorf("%w: action_id=%q kind=%q command_id=%q operation_id=%q",
		agentexecution.ErrRecoveryActionChanged, selected.ActionID, selected.Kind, selected.CommandID, selected.OperationID)
}

// Session is the application control boundary for a bound product conversation.
type Session struct {
	options    agentrun.Options
	native     *agentexecution.Runtime
	control    *ExternalCoordinator
	operations *external.Service
	journal    *session.Session
	engines    *Engines
	selection  config.RuntimeSelection
}

func NativeSession(runtime *agentexecution.Runtime, options agentrun.Options) *Session {
	return &Session{native: runtime, options: options}
}

func (engines *Engines) ConversationSession(runtime *agentexecution.Runtime, options agentrun.Options, journal *session.Session, selection config.RuntimeSelection) (*Session, error) {
	var bound *Session
	if selection.Kind == config.RuntimeNative {
		bound = NativeSession(runtime, options)
	} else {
		state, err := SessionState(options, journal)
		if err != nil {
			return nil, err
		}
		if bound, err = engines.ExternalSession(options, state, journal); err != nil {
			return nil, err
		}
	}
	bound.engines, bound.journal, bound.selection = engines, journal, selection
	return bound, nil
}

func (engines *Engines) ExternalSession(options agentrun.Options, state ProductState, journal *session.Session) (*Session, error) {
	control, err := engines.ExternalControl(options, state)
	if err != nil {
		return nil, err
	}
	return &Session{options: options, control: control, operations: &engines.Operations, journal: journal}, nil
}

func (bound *Session) Status(ctx context.Context) (status agentrun.RuntimeStatus, err error) {
	defer func() {
		if err != nil && !errors.Is(err, agentexecution.ErrRuntimeProjectionUnavailable) {
			slog.WarnContext(ctx, "Agent session status unavailable", "agent_kind", bound.options.AgentKind, "project_id", bound.options.ProjectID,
				"session_id", bound.options.SessionID, "story_id", bound.options.StoryID, "branch_id", bound.options.BranchID, "error", err)
		}
	}()
	if bound.control == nil {
		return bound.native.RuntimeStatusProjection(ctx, bound.options)
	}
	status, err = bound.control.Status(ctx)
	if err == nil && bound.journal != nil {
		status.PendingInteractions, status.OpenToolCalls, err = bound.operations.OpenInteractions(ctx, bound.options.ProjectID, bound.journal)
	}
	return status, err
}

func (bound *Session) Submit(ctx context.Context, command Command, emit func(agentrun.Event)) (agentrun.CommandReceipt, error) {
	request := agentexecution.CommandRequest{
		Kind: command.Kind, CommandID: command.CommandID, OperationID: command.OperationID,
		TargetCommandID: command.TargetCommandID, Reason: command.Reason, Options: bound.options,
	}
	switch command.Kind {
	case agentexecution.CommandAbort, agentexecution.CommandSuspend, agentexecution.CommandSteerQueued, agentexecution.CommandCancelQueued:
	case agentexecution.CommandSteer, agentexecution.CommandFollowUp, agentexecution.CommandNextTurn:
		request.AfterOperationID, request.Request, request.Emit = command.OperationID, command.Input, emit
	default:
		return agentrun.CommandReceipt{}, fmt.Errorf("%w: unsupported session command %q", agentrun.ErrInvalidCommand, command.Kind)
	}
	if bound.control != nil {
		return bound.control.Submit(ctx, command)
	}
	return bound.native.SubmitCommand(ctx, request)
}

func (bound *Session) supportsGoal() bool {
	return supportsGoal(bound.options.AgentKind) && bound.selection.Kind != config.RuntimeGrok && bound.selection.Kind != config.RuntimeAntigravity
}

func (bound *Session) Goal(ctx context.Context) (agentgoal.GoalState, bool, error) {
	if !bound.supportsGoal() {
		return agentgoal.GoalState{}, false, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
	if bound.control != nil {
		return bound.control.store.Goal(ctx)
	}
	return bound.native.Goal(ctx, bound.options)
}

func (bound *Session) UpdateGoal(ctx context.Context, mutation agentschema.GoalMutation) (agentgoal.GoalState, error) {
	if !bound.supportsGoal() {
		return agentgoal.GoalState{}, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
	if bound.engines != nil && bound.journal != nil {
		release, err := bound.engines.AdmitExecution(ctx, bound.journal, &bound.selection)
		if err != nil {
			return agentgoal.GoalState{}, err
		}
		defer release()
	}
	if bound.control != nil {
		return bound.control.store.UpdateGoal(ctx, mutation)
	}
	return bound.native.UpdateGoal(ctx, bound.options, mutation)
}

func GoalMutation(action, objective string, revision uint64) (agentschema.GoalMutation, error) {
	kinds := map[string]agentschema.GoalMutationKind{"set": agentschema.GoalSet, "pause": agentschema.GoalPause, "resume": agentschema.GoalResume, "clear": agentschema.GoalClear}
	kind, ok := kinds[action]
	if !ok {
		return agentschema.GoalMutation{}, fmt.Errorf("unsupported goal action %q", action)
	}
	m := agentschema.GoalMutation{Kind: kind, ExpectedRevision: revision}
	if kind == agentschema.GoalSet {
		m.Objective = objective
	}
	return m, nil
}

// ProductState gives a peer runtime atomic access to canonical product capability records.
type ProductState struct {
	engine   config.RuntimeID
	Read     func(context.Context, string) (json.RawMessage, bool, error)
	Transact func(context.Context, string, func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error
}

func SessionState(options agentrun.Options, sess *session.Session) (ProductState, error) {
	key, err := agentrun.AgentSessionKeyForOptions(options)
	if err != nil {
		return ProductState{}, err
	}
	selection, _ := sess.RuntimeConfig()
	return ProductState{
		engine: selection.Engine().Kind,
		Read: func(ctx context.Context, cap string) (json.RawMessage, bool, error) {
			return sess.LoadCapability(ctx, key, cap)
		},
		Transact: func(ctx context.Context, upgrade string, update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
			return sess.UpdateCapabilities(ctx, key, upgrade, update)
		},
	}, nil
}

func GameState(options agentrun.Options, store *interactive.Store) (ProductState, error) {
	key, err := agentrun.AgentSessionKeyForOptions(options)
	if err != nil {
		return ProductState{}, err
	}
	return ProductState{
		Read: func(ctx context.Context, cap string) (json.RawMessage, bool, error) {
			return store.LoadCapability(ctx, options.StoryID, key, cap)
		},
		Transact: func(ctx context.Context, upgrade string, update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
			return store.UpdateCapabilities(ctx, options.StoryID, key, upgrade, update)
		},
	}, nil
}

func (store ProductState) Update(ctx context.Context, capability string, update func(json.RawMessage, bool) (json.RawMessage, error)) error {
	return store.Transact(ctx, "runtime-controls-v1", func(read sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
		raw, present, err := read(capability)
		if err != nil {
			return nil, err
		}
		next, err := update(raw, present)
		return map[string]json.RawMessage{capability: next}, err
	})
}

func readCap[T any](ctx context.Context, store ProductState, capability string) (T, bool, error) {
	var state T
	raw, present, err := store.Read(ctx, capability)
	if err == nil && present {
		err = json.Unmarshal(raw, &state)
	}
	return state, present, err
}

func updateCap[T any](ctx context.Context, store ProductState, capability string, mutate func(T, bool) (T, error)) (T, error) {
	var result T
	err := store.Update(ctx, capability, func(raw json.RawMessage, present bool) (json.RawMessage, error) {
		var cur T
		if present {
			if err := json.Unmarshal(raw, &cur); err != nil {
				return nil, err
			}
		}
		var err error
		if result, err = mutate(cur, present); err != nil {
			return nil, err
		}
		return json.Marshal(result)
	})
	return result, err
}

func (store ProductState) Goal(ctx context.Context) (agentgoal.GoalState, bool, error) {
	return readCap[agentgoal.GoalState](ctx, store, "agent.goal")
}

func (store ProductState) UpdateGoal(ctx context.Context, mutation agentschema.GoalMutation) (agentgoal.GoalState, error) {
	return updateCap(ctx, store, "agent.goal", func(cur agentgoal.GoalState, present bool) (agentgoal.GoalState, error) {
		return agentgoal.Standard().Apply(ctx, agentgoal.GoalApplyRequest{Current: cur, Present: present, Mutation: mutation})
	})
}

func (store ProductState) GoalContext(ctx context.Context) (string, error) {
	if !store.supportsGoal() {
		return "", nil
	}
	state, present, err := store.Goal(ctx)
	if err != nil {
		return "", err
	}
	prep, err := agentgoal.Standard().Prepare(ctx, agentgoal.GoalPrepareRequest{State: state, Present: present})
	if err != nil {
		return "", err
	}
	text := ""
	for _, f := range prep.Context {
		text += f.Content + "\n\n"
	}
	return text, nil
}

func (store ProductState) supportsGoal() bool {
	return store.engine != config.RuntimeGrok && store.engine != config.RuntimeAntigravity
}

func (store ProductState) Plan(ctx context.Context) ([]agentevent.TodoItem, error) {
	state, _, err := readCap[agentevent.TodoState](ctx, store, sdkexecution.TodoCapability)
	return state.Items, err
}

func (store ProductState) ObservePlan(ctx context.Context, event agentrun.Event) error {
	if event.Type != "todo_updated" {
		return nil
	}
	items, err := external.PlanItems(event)
	if err != nil {
		return err
	}
	_, err = updateCap(ctx, store, sdkexecution.TodoCapability, func(state agentevent.TodoState, _ bool) (agentevent.TodoState, error) {
		state.Revision++
		state.Items = items
		return state, nil
	})
	return err
}

func (store ProductState) PrepareExternalHistory(ctx context.Context, prep external.HistoryPreparation) (external.Input, error) {
	const capability = "denova.external.checkpoint.v1"
	if store.Read != nil {
		cp, found, err := readCap[externaljournal.Checkpoint](ctx, store, capability)
		if err != nil {
			return external.Input{}, err
		}
		if found {
			prep.Checkpoint = &cp
		}
		prep.SaveCheckpoint = func(cp externaljournal.Checkpoint) error {
			return store.Update(ctx, capability, func(json.RawMessage, bool) (json.RawMessage, error) { return json.Marshal(cp) })
		}
	}
	return prep.Prepare(ctx)
}
