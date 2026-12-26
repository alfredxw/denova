package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentengine "github.com/alfredxw/denova/agent/engine"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentretry "github.com/alfredxw/denova/agent/internal/retry"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const (
	publicRunEventBuffer = 1024
	turnCheckpointRecord = "turn.checkpoint"
)

type runSessionOwnership uint8

const (
	runUsesSession runSessionOwnership = iota
	runOwnsTemporarySession
)

type pendingInteraction struct {
	snapshot agentengine.InteractionSnapshot
	request  agentinteraction.InteractionRequest
}

type persistedCycle struct {
	RunID        string                         `json:"run_id"`
	CommandID    string                         `json:"command_id"`
	Cycle        int                            `json:"cycle"`
	StartedAt    time.Time                      `json:"started_at"`
	Delivery     agentschema.TurnDelivery       `json:"delivery"`
	Autonomous   bool                           `json:"autonomous,omitempty"`
	InputCommit  *agentengine.DomainCommitState `json:"input_commit,omitempty"`
	OutputCommit *agentengine.DomainCommitState `json:"output_commit,omitempty"`
}

func cycleFact(s agentengine.TurnSnapshot) persistedCycle {
	return persistedCycle{
		RunID: s.OperationID, CommandID: s.CommandID, Cycle: s.Cycle,
		StartedAt: s.StartedAt, Delivery: s.Delivery, Autonomous: s.Autonomous,
		InputCommit: s.InputCommit, OutputCommit: s.OutputCommit,
	}
}

// Run is an in-process execution handle. Its event stream and controls can be
// reattached while this process is alive.
type Run struct {
	session         *Session
	id, commandID   string
	receipt         agentevent.Cursor
	input           agentschema.Input
	events          chan agentevent.Event
	done            chan struct{}
	executionDone   chan struct{}
	ctx             context.Context
	cancel          context.CancelFunc
	controls        chan agentengine.Control
	ownership       runSessionOwnership
	eventMu         sync.Mutex
	eventDrops      eventDropState
	lastEventCursor agentevent.Cursor
	eventsEnd       bool
	endOnce         sync.Once
	finishMu        sync.Mutex

	// activeCycle and preemptSentCycle are guarded by run.session.mu so steering
	// preemption targets only the currently executing cycle and never leaks into
	// the replacement cycle.
	activeCycle      int
	preemptSentCycle int

	mu                                                           sync.RWMutex
	result                                                       agentschema.Result
	err                                                          error
	settled, resuming                                            bool
	treeResumeID, abortReason, suspendReason                     string
	startedAt, finishedAt                                        time.Time
	cycle, modelResponseOrdinal, modelContentStart, modelThinkingStart int
	snapshot                                                     agentengine.TurnSnapshot
	delivery                                                     agentschema.TurnDelivery
	interactions                                                 map[string]pendingInteraction
	responses                                                    map[string]persistedInteractionResponse
	tools                                                        map[string]agentengine.PersistedTool
	content, thinking                                            strings.Builder
	toolSources                                                  map[string]agentevent.EventSource
	openTools                                                    map[string]agentevent.OpenToolSnapshot
}

func newPublicRun(s *Session, id, commandID string, input agentschema.Input, delivery agentschema.TurnDelivery, ownership runSessionOwnership) *Run {
	ctx, cancel := context.WithCancel(s.agent.ctx)
	return &Run{
		session: s, id: id, commandID: commandID, input: cloneInput(input),
		events: make(chan agentevent.Event, publicRunEventBuffer), done: make(chan struct{}),
		executionDone: make(chan struct{}), ctx: ctx, cancel: cancel,
		controls: make(chan agentengine.Control, 32), ownership: ownership,
		interactions: make(map[string]pendingInteraction), toolSources: make(map[string]agentevent.EventSource),
		responses: make(map[string]persistedInteractionResponse), tools: make(map[string]agentengine.PersistedTool),
		openTools: make(map[string]agentevent.OpenToolSnapshot), delivery: delivery,
	}
}

func (run *Run) ID() string {
	if run == nil {
		return ""
	}
	return run.id
}

func (run *Run) CommandID() string {
	if run == nil {
		return ""
	}
	return run.commandID
}

func (run *Run) Receipt() agentevent.CommandReceipt {
	if run == nil {
		return agentevent.CommandReceipt{}
	}
	run.mu.RLock()
	defer run.mu.RUnlock()
	return agentevent.CommandReceipt{CommandID: run.commandID, RunID: run.id, Cursor: run.receipt}
}

func (run *Run) Events() <-chan agentevent.Event {
	if run == nil {
		ch := make(chan agentevent.Event)
		close(ch)
		return ch
	}
	return run.events
}

func (run *Run) EventCursor() agentevent.Cursor {
	if run == nil {
		return 0
	}
	run.eventMu.Lock()
	defer run.eventMu.Unlock()
	return run.lastEventCursor
}

func (run *Run) Steer(ctx context.Context, input agentschema.Input) (agentevent.CommandReceipt, error) {
	if run == nil || run.session == nil {
		return agentevent.CommandReceipt{}, agentschema.ErrRunSettled
	}
	receipt, _, err := run.session.receiveInput(ctx, input, inputSteer, run.id, runUsesSession)
	return receipt, err
}

func (run *Run) Abort(ctx context.Context, req agentevent.AbortRequest) (agentevent.CommandReceipt, error) {
	if _, err := commandContext(ctx); err != nil {
		return agentevent.CommandReceipt{}, err
	}
	if run == nil || run.session == nil {
		return agentevent.CommandReceipt{}, agentschema.ErrRunSettled
	}
	if err := run.session.usable(); err != nil {
		return agentevent.CommandReceipt{}, err
	}
	cmdID, reason := normalizeCommandID(req.IdempotencyKey, "command"), defaultString(req.Reason, "Agent Run aborted")
	run.session.mu.Lock()
	if run.session.closing {
		run.session.mu.Unlock()
		return agentevent.CommandReceipt{}, agentschema.ErrSessionClosed
	}
	if _, found := run.session.controlReceipts[cmdID]; found {
		receipt, err := run.session.acceptControlLocked(ctx, "abort", run.id, cmdID, reason)
		run.session.mu.Unlock()
		return receipt, err
	}
	if run.session.runs[run.id] != run || run.isSettled() {
		run.session.mu.Unlock()
		return agentevent.CommandReceipt{}, agentschema.ErrRunSettled
	}
	receipt, err := run.session.acceptControlLocked(ctx, "abort", run.id, cmdID, reason)
	run.session.mu.Unlock()
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	if run.isSuspended() {
		run.finish(agentschema.Result{Status: agentschema.ResultAborted, Reason: reason}, nil)
		return receipt, nil
	}
	if run.abortPending(reason) {
		return receipt, nil
	}
	run.setAbortReason(reason)
	select {
	case run.controls <- agentengine.Control{Kind: agentengine.ControlAbort}:
	case <-run.done:
		return receipt, agentschema.ErrRunSettled
	}
	return receipt, nil
}

func (run *Run) Wait(ctx context.Context) (agentschema.Result, error) {
	if run == nil {
		return agentschema.Result{}, agentschema.ErrRunSettled
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-run.done:
		run.mu.RLock()
		defer run.mu.RUnlock()
		return run.result, run.err
	case <-ctx.Done():
		return agentschema.Result{}, ctx.Err()
	}
}

func (run *Run) usable() error {
	if run == nil || run.session == nil || run.isSettled() {
		return agentschema.ErrRunSettled
	}
	run.session.mu.RLock()
	current := run.session.runs[run.id] == run
	run.session.mu.RUnlock()
	if !current {
		return agentschema.ErrRunSettled
	}
	return run.session.usable()
}

func (run *Run) startAsync() {
	agentasync.SafeGo(run.execute, func(err error) {
		run.finish(agentschema.Result{Status: agentschema.ResultFailed, Reason: err.Error()}, err)
	})
}

func (run *Run) execute() {
	defer close(run.executionDone)
	fail := func(err error) { run.finish(agentschema.Result{Status: agentschema.ResultFailed, Reason: err.Error()}, err) }
	if run.resuming {
		status, err := run.awaitRecoveryInput()
		if err != nil {
			fail(err)
			return
		}
		switch status {
		case agentengine.Aborted:
			run.finish(agentschema.Result{Status: agentschema.ResultAborted, Reason: run.currentAbortReason()}, nil)
			return
		case agentengine.Suspended:
			run.suspendExecution()
			return
		case "":
		default:
			fail(errors.New("invalid recovery gate status"))
			return
		}
	}
	input, delivery, autonomous := cloneInput(run.input), run.delivery, false
	if run.cycle > 0 {
		input, _ = agentengine.DecodeInput(run.snapshot.Input)
		input.IdempotencyKey, delivery, autonomous = run.snapshot.CommandID, run.snapshot.Delivery, run.snapshot.Autonomous
	}
	for {
		if err := run.admitWork(run.ctx); err != nil {
			if run.suspensionRequested() {
				run.suspendExecution()
			} else {
				fail(err)
			}
			return
		}
		if run.suspensionRequested() {
			run.suspendExecution()
			return
		}
		result, cont, err := run.executeCycle(input, delivery, autonomous)
		if err != nil {
			if run.suspensionRequested() && errors.Is(err, context.Canceled) {
				run.suspendExecution()
				return
			}
			if errors.Is(err, context.Canceled) && run.ctx.Err() != nil {
				run.finish(agentschema.Result{Status: agentschema.ResultAborted, Reason: "Agent Run cancelled"}, nil)
			} else {
				reason := err.Error()
				var coded interface{ ModelErrorReason() string }
				if errors.As(err, &coded) && coded.ModelErrorReason() != "" {
					reason = coded.ModelErrorReason()
					slog.ErrorContext(run.ctx, "Agent model input rejected", "reason", reason, "error", err)
				}
				res := agentschema.Result{Status: agentschema.ResultFailed, Reason: reason}
				run.finish(res, &agentevent.RunError{Result: res, Cause: err})
			}
			return
		}
		switch result.Status {
		case agentengine.Suspended:
			run.suspendExecution()
			return
		case agentengine.Aborted:
			run.finish(agentschema.Result{Status: agentschema.ResultAborted, Reason: run.currentAbortReason()}, nil)
			return
		case agentengine.Preempted:
			if next, nextDelivery, ok := run.nextQueuedInput(); ok {
				input, delivery, autonomous = next, nextDelivery, false
				continue
			}
			res := agentschema.Result{Status: agentschema.ResultIncomplete, Reason: "Agent Run interrupted"}
			run.finish(res, &agentevent.RunError{Result: res})
			return
		case agentengine.Incomplete:
			run.finish(agentschema.Result{Status: agentschema.ResultIncomplete, Reason: result.Reason}, nil)
			return
		case agentengine.Completed:
			if cont != nil {
				next, decErr := agentengine.DecodeInput(cont.Input)
				if decErr != nil {
					fail(decErr)
					return
				}
				next.IdempotencyKey = cont.CommandID
				input, delivery, autonomous = next, agentschema.TurnDeliveryFollowUp, cont.Autonomous
				continue
			}
			if next, nextDelivery, ok := run.nextQueuedInput(); ok {
				input, delivery, autonomous = next, nextDelivery, false
				continue
			}
			run.finish(agentschema.Result{Status: agentschema.ResultCompleted}, nil)
			return
		default:
			fail(errors.New("Agent engine returned an invalid status"))
			return
		}
	}
}

func (run *Run) executeCycle(input agentschema.Input, delivery agentschema.TurnDelivery, autonomous bool) (agentengine.Result, *agentengine.Continuation, error) {
	cycleCtx := context.WithValue(run.ctx, resumeTreePermitKey{}, run.treeResumeID)
	cycleCtx = agentasync.ContextWithAdmission(cycleCtx, run.admitWork)
	cycleCtx = agentcanonical.ContextWithProductAcceptor(cycleCtx, runJournalPort{run: run})
	run.mu.Lock()
	resume := run.resuming
	run.resuming = false
	if !resume {
		run.cycle++
	}
	run.content.Reset()
	run.thinking.Reset()
	run.modelResponseOrdinal, run.modelContentStart, run.modelThinkingStart = 0, 0, 0
	clear(run.openTools)
	cycle := run.cycle
	run.mu.Unlock()

	cmdID := defaultString(input.IdempotencyKey, run.commandID)
	encoded, runInput, err := agentengine.EncodeInput(input)
	if err != nil {
		return agentengine.Result{}, nil, err
	}
	runInput.Envelope = encoded
	snap := agentengine.TurnSnapshot{
		CommandID: cmdID, OperationID: run.id, Cycle: cycle,
		StartedAt: time.Now().UTC(), Delivery: delivery, Autonomous: autonomous, Input: runInput,
	}
	if resume {
		run.mu.RLock()
		snap = run.snapshot
		run.mu.RUnlock()
	}
	if autonomous && !resume {
		if _, err := run.session.Queue(cycleCtx, input); err != nil {
			return agentengine.Result{}, nil, err
		}
	}
	run.session.mu.RLock()
	snap.ContextCursor, snap.State, snap.Capabilities = uint64(run.session.revision), cloneBytes(run.session.engineState), agentschema.CloneRawStateMap(run.session.capabilities)
	run.session.mu.RUnlock()

	updates, err := run.session.engine.PrepareAdmission(cycleCtx, snap)
	if err != nil {
		return agentengine.Result{}, nil, err
	}
	if err := run.applyCapabilityUpdates(updates); err != nil {
		return agentengine.Result{}, nil, err
	}
	run.session.mu.RLock()
	snap.Capabilities = agentschema.CloneRawStateMap(run.session.capabilities)
	run.session.mu.RUnlock()

	if snap.InputCommit == nil {
		if snap.InputCommit, err = run.session.engine.EnsureInputMaterialized(cycleCtx, runJournalPort{run: run}, snap); err != nil {
			return agentengine.Result{}, nil, err
		}
	}
	run.session.mu.RLock()
	snap.State = cloneBytes(run.session.engineState)
	run.session.mu.RUnlock()
	if err := run.checkpointCycle(run.ctx, snap); err != nil {
		return agentengine.Result{}, nil, err
	}
	startedAt := run.startedAtValue()
	if startedAt.IsZero() {
		startedAt = snap.StartedAt
		run.markStarted(startedAt)
	}
	run.publish(agentevent.RunStarted{Cycle: cycle, CommandID: cmdID, Delivery: string(snap.Delivery), StartedAt: startedAt})

	var cont *agentengine.Continuation
	engineCtx := agentengine.ContextWithTaskCompletionSession(cycleCtx, sessionTaskCompletions{session: run.session})
	req := agentengine.Request{Journal: runJournalPort{run: run}, Snapshot: snap, Controls: run.controls}
	sink := func(ev agentengine.Event) error {
		if final, ok := ev.(agentengine.AssistantFinal); ok {
			cont = final.Continuation
		}
		return run.handleEngineEvent(ev)
	}
	var res agentengine.Result
	run.beginCyclePreemption(snap.Cycle, cmdID)
	if run.session.runHook != nil {
		res, err = run.session.runHook(engineCtx, req, sink)
	} else {
		res, err = run.session.engine.Run(engineCtx, req, sink)
	}
	run.endCyclePreemption(snap.Cycle)
	if err == nil && res.Status == agentengine.Aborted {
		err = run.persistEngineTranscript()
	}
	return res, cont, err
}

func (run *Run) handleEngineEvent(ev agentengine.Event) error {
	switch v := ev.(type) {
	case agentengine.LiveEvent:
		switch p := v.Payload.(type) {
		case agentevent.AssistantDelta:
			if !p.DisplayOnly {
				run.mu.Lock()
				run.beginModelResponseLocked(p.ResponseOrdinal)
				run.content.WriteString(p.Delta)
				run.mu.Unlock()
			}
		case agentevent.ThinkingDelta:
			if !p.DisplayOnly {
				run.mu.Lock()
				run.beginModelResponseLocked(p.ResponseOrdinal)
				run.thinking.WriteString(p.Delta)
				run.mu.Unlock()
			}
		case agentevent.ModelRetry:
			if p.OutputState != agentretry.ModelOutputComplete {
				run.mu.Lock()
				if run.modelResponseOrdinal == p.ResponseOrdinal {
					c, th := run.content.String()[:run.modelContentStart], run.thinking.String()[:run.modelThinkingStart]
					run.content.Reset()
					run.content.WriteString(c)
					run.thinking.Reset()
					run.thinking.WriteString(th)
				}
				run.mu.Unlock()
			}
		case agentevent.ToolInputStarted:
			run.mu.Lock()
			run.toolSources[p.CallID] = p.Source
			run.mu.Unlock()
		case agentevent.ArtifactProduced:
			if p.Source.Name == "" && len(p.Source.Path) == 0 {
				run.mu.RLock()
				p.Source = run.toolSources[p.CallID]
				run.mu.RUnlock()
			}
			run.publish(p)
			return nil
		}
		run.publish(v.Payload)
	case agentengine.TranscriptUpdated:
		if len(v.CapabilityStates) != 0 {
			return run.commitContextCheckpoint(v)
		}
		if len(v.TaskCompletionIDs) != 0 {
			return run.persistTaskCompletionCheckpoint(v.State, v.TaskCompletionIDs)
		}
		return run.updateEngineTranscript(v.State, true)
	case agentengine.CapabilityState:
		return run.applyCapabilityUpdates([]agentengine.CapabilityState{v})
	case agentengine.InteractionRequested:
		req, err := run.recordInteraction(v)
		if err != nil {
			return err
		}
		run.publish(agentevent.InteractionRequested{Request: req})
	case agentengine.AssistantFinal:
		if err := run.updateEngineTranscript(v.State, true); err != nil {
			return err
		}
		if err := run.applyCapabilityUpdates(v.CapabilityUpdates); err != nil {
			return err
		}
		run.publish(agentevent.AssistantFinal{Content: v.Content, Thinking: v.Thinking})
	case agentengine.ToolStarted:
		if err := run.recordToolStart(v); err != nil {
			return err
		}
		if v.ExecutionAuthorized {
			run.mu.Lock()
			run.openTools[v.Event.CallID] = agentevent.OpenToolSnapshot{CallID: v.Event.CallID, Name: v.Event.Name, RunID: run.id, Cycle: run.cycle, Source: v.Event.Source}
			run.mu.Unlock()
			run.publish(v.Event)
		}
	case agentengine.ToolFinished:
		run.mu.Lock()
		delete(run.openTools, v.Event.CallID)
		run.mu.Unlock()
		if err := run.recordToolResult(v.Event); err != nil {
			return err
		}
		run.publish(v.Event)
	default:
		return fmt.Errorf("unsupported Agent engine event %T", ev)
	}
	return nil
}

func applyCapUpdatesToMap(target map[string]json.RawMessage, updates []agentengine.CapabilityState) bool {
	changed := false
	for _, u := range updates {
		if u.CheckOnly {
			continue
		}
		changed = true
		if u.Delete {
			delete(target, u.Capability)
		} else {
			target[u.Capability] = cloneBytes(u.State)
		}
	}
	return changed
}

func (run *Run) applyCapabilityUpdates(updates []agentengine.CapabilityState) error {
	if len(updates) == 0 {
		return nil
	}
	run.session.mu.Lock()
	for _, u := range updates {
		if u.CompareCurrent {
			cur, present := run.session.capabilities[u.Capability]
			if present != u.ExpectedPresent || (present && !bytes.Equal(cur, u.ExpectedState)) {
				run.session.mu.Unlock()
				return agentexecution.ErrCapabilityStateConflict
			}
		}
	}
	changed := applyCapUpdatesToMap(run.session.capabilities, updates)
	if changed {
		if err := run.session.persistCapabilitiesLocked(context.Background()); err != nil {
			run.session.mu.Unlock()
			return err
		}
	}
	run.session.mu.Unlock()
	if !changed {
		return nil
	}
	run.mu.Lock()
	if run.snapshot.Capabilities == nil {
		run.snapshot.Capabilities = make(map[string]json.RawMessage)
	}
	applyCapUpdatesToMap(run.snapshot.Capabilities, updates)
	run.mu.Unlock()
	for _, u := range updates {
		if !u.CheckOnly {
			run.publishCapabilityUpdate(u)
		}
	}
	return nil
}

func (run *Run) publishCapabilityUpdate(u agentengine.CapabilityState) {
	switch u.Capability {
	case agentgoal.GoalCapability:
		if u.Delete {
			run.publish(agentevent.GoalUpdated{})
		} else if st, err := agentgoal.DecodeGoalState(u.State); err == nil {
			run.publish(agentevent.GoalUpdated{State: st, Present: st.Visible()})
		}
	case agentexecution.TodoCapability:
		if st, err := decodeJSON[agentevent.TodoState](u.State); !u.Delete && err == nil {
			run.publish(agentevent.TodoUpdated{State: st})
		}
	case agenthistory.CompactionCapability:
		if st, err := agenthistory.DecodeCompactionState(u.State); !u.Delete && err == nil {
			if st.Removed {
				run.publish(agentevent.CompactionRemoved{ID: st.ID, Revision: st.Revision})
			} else {
				run.publish(agentevent.CompactionCommitted{State: *agenthistory.CompactionStatePointer(st, true), Metrics: st.Metrics, Automatic: run.cycleValue() > 0})
			}
		}
	}
}

func (run *Run) checkpointCycle(ctx context.Context, snap agentengine.TurnSnapshot) error {
	s := run.session
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := sessionRecord(turnCheckpointRecord, cycleFact(snap))
	if err != nil {
		return err
	}
	recs := []agentsession.Record{rec}
	item := s.inputs[snap.CommandID]
	if item == nil {
		return errors.New("Agent cycle has no durably accepted input")
	}
	if item.status == inputPending {
		consumed, err := sessionRecord(sessionInputUpdateRecord, persistedInputUpdate{
			CommandID: snap.CommandID, RunID: run.id, Status: inputConsumed, Delivery: snap.Delivery,
		})
		if err != nil {
			return err
		}
		recs = append(recs, consumed)
	}
	if err := s.appendRecordsLocked(ctx, recs...); err != nil {
		return err
	}
	for _, r := range recs {
		if r.Kind != turnCheckpointRecord {
			if err := s.replayInput(r); err != nil {
				return err
			}
		}
	}
	run.mu.Lock()
	run.snapshot = snap
	run.mu.Unlock()
	return nil
}

func (s *Session) replayCycle(data json.RawMessage) error {
	c, err := decodeJSON[persistedCycle](data)
	if err != nil {
		return err
	}
	run, item := s.runs[c.RunID], s.inputs[c.CommandID]
	if run == nil || item == nil || c.Cycle < 1 {
		return errors.New("persisted Agent cycle has no accepted Run/input")
	}
	run.cycle = c.Cycle
	run.snapshot = agentengine.TurnSnapshot{
		OperationID: run.id, CommandID: c.CommandID, Cycle: c.Cycle,
		StartedAt: c.StartedAt, Delivery: c.Delivery, Autonomous: c.Autonomous,
		Input: item.Input, InputCommit: c.InputCommit, OutputCommit: c.OutputCommit,
	}
	return nil
}

func (run *Run) updateEngineTranscript(state json.RawMessage, persist bool) error {
	if state == nil {
		return nil
	}
	run.mu.RLock()
	outCommit := run.snapshot.OutputCommit
	run.mu.RUnlock()
	run.session.mu.Lock()
	if run.session.canonicalMessages {
		var err error
		if state, err = agentengine.AlignCheckpoint(state, run.session.messageCheckpoint, outCommit); err != nil {
			run.session.mu.Unlock()
			return err
		}
	}
	run.session.engineState = cloneBytes(state)
	var err error
	if persist {
		err = run.session.persistTranscriptLocked(context.Background())
	}
	state = cloneBytes(run.session.engineState)
	run.session.mu.Unlock()
	run.mu.Lock()
	run.snapshot.State = state
	run.mu.Unlock()
	return err
}

func (run *Run) persistEngineTranscript() error {
	run.session.mu.Lock()
	defer run.session.mu.Unlock()
	return run.session.persistTranscriptLocked(context.Background())
}

func (run *Run) persistTaskCompletionCheckpoint(state json.RawMessage, ids []string) error {
	if err := run.session.commitTaskCompletionCheckpoint(context.Background(), state, ids); err != nil {
		return err
	}
	run.mu.Lock()
	run.snapshot.State = cloneBytes(state)
	run.mu.Unlock()
	return nil
}

func (run *Run) snapshotForCurrentCycle() (agentengine.TurnSnapshot, error) {
	run.mu.RLock()
	snap := run.snapshot
	snap.State, snap.Capabilities = cloneBytes(snap.State), agentschema.CloneRawStateMap(snap.Capabilities)
	run.mu.RUnlock()
	if snap.OperationID == "" {
		return agentengine.TurnSnapshot{}, agentschema.ErrInteractionStale
	}
	return snap, nil
}

func (run *Run) beginModelResponseLocked(ordinal int) {
	if ordinal != run.modelResponseOrdinal {
		run.modelResponseOrdinal, run.modelContentStart, run.modelThinkingStart = ordinal, run.content.Len(), run.thinking.Len()
	}
}

func (run *Run) nextQueuedInput() (agentschema.Input, agentschema.TurnDelivery, bool) {
	run.session.mu.RLock()
	defer run.session.mu.RUnlock()
	for _, item := range run.session.inputOrder {
		if item.targetRunID == run.id && item.status == inputPending && (item.Kind == inputQueue || item.Kind == inputSteer) {
			return cloneInput(item.input), item.delivery, true
		}
	}
	return agentschema.Input{}, "", false
}

func (run *Run) beginCyclePreemption(cycle int, commandID string) {
	s := run.session
	s.mu.Lock()
	defer s.mu.Unlock()
	run.activeCycle = cycle
	run.preemptSentCycle = 0
	var after agentevent.Cursor
	if item := s.inputs[commandID]; item != nil {
		after = max(item.Receipt.Cursor, item.steerCursor)
	}
	if s.hasPendingSteerAfterLocked(run.id, after) {
		run.notifyPreemptionLocked()
	}
}

func (run *Run) endCyclePreemption(cycle int) {
	s := run.session
	s.mu.Lock()
	if run.activeCycle == cycle {
		run.activeCycle = 0
	}
	s.mu.Unlock()
}

func (run *Run) notifyPreemptionLocked() {
	if run == nil || run.isSuspended() || run.activeCycle <= 0 || run.preemptSentCycle == run.activeCycle {
		return
	}
	select {
	case run.controls <- agentengine.Control{Kind: agentengine.ControlPreempt, TargetCycle: run.activeCycle}:
		run.preemptSentCycle = run.activeCycle
	default:
	}
}

func (s *Session) hasPendingSteerAfterLocked(runID string, after agentevent.Cursor) bool {
	for _, item := range s.inputOrder {
		if item.targetRunID == runID && item.status == inputPending && item.delivery == agentschema.TurnDeliverySteer && item.steerCursor > after {
			return true
		}
	}
	return false
}

func (run *Run) publish(payload agentevent.EventPayload) {
	if run == nil || payload == nil {
		return
	}
	run.eventMu.Lock()
	defer run.eventMu.Unlock()
	ev := agentevent.Event{RunID: run.id, Payload: payload}
	run.session.mu.Lock()
	run.session.publishLocked(ev)
	ev.Cursor = run.session.cursor
	run.session.mu.Unlock()
	run.lastEventCursor = ev.Cursor
	if !run.eventsEnd {
		publishLatestEvent(run.events, ev, &run.eventDrops)
	}
}

func (run *Run) finish(result agentschema.Result, err error) {
	if run == nil {
		return
	}
	run.finishMu.Lock()
	defer run.finishMu.Unlock()
	run.mu.RLock()
	if run.settled {
		run.mu.RUnlock()
		return
	}
	if err == nil && (result.Status == agentschema.ResultFailed || result.Status == agentschema.ResultIncomplete || result.Status == agentschema.ResultBlocked) {
		err = &agentevent.RunError{Result: result}
	}
	output, receiptCursor := run.content.String(), run.receipt
	run.mu.RUnlock()
	run.cancel()

	var next *Run
	run.session.mu.Lock()
	finishedActive := run.session.active == run
	kind := turnFinishedRecord
	if result.Status != agentschema.ResultCompleted && result.Status != agentschema.ResultAborted {
		kind = turnInterruptedRecord
	}
	finishedAt := time.Now().UTC()
	if appendErr := run.session.appendRecordLocked(context.Background(), kind, persistedTurn{
		RunID: run.id, CommandID: run.commandID, Status: result.Status, Reason: result.Reason, Output: output, At: finishedAt,
	}); appendErr != nil {
		err = errors.Join(err, appendErr)
		run.session.mu.Unlock()
		err = errors.Join(err, run.session.closeWriterWithReason(writerClosedBeforeActivation))
		run.mu.Lock()
		run.result, run.err = agentschema.Result{Status: agentschema.ResultSuspended, Reason: "Agent journal requires reopening after a write failure"}, err
		run.mu.Unlock()
		run.endHandle()
		return
	}
	if finishedActive {
		run.session.active = nil
	}
	run.session.removePendingLocked(run)
	run.mu.Lock()
	run.settled, run.result, run.err, run.finishedAt = true, result, err, finishedAt
	run.mu.Unlock()
	run.session.addRecentLocked(agentevent.RunSummary{
		ID: run.id, CommandID: run.commandID, ReceiptCursor: receiptCursor, Status: result.Status, Reason: result.Reason, Output: output,
	})
	if finishedActive && err == nil {
		next, err = run.session.advancePendingLocked(run.id)
	}
	run.session.retireRunLocked(run)
	storageErr := run.session.storageErr
	run.session.mu.Unlock()
	if storageErr != nil {
		err = errors.Join(err, run.session.closeWriterWithReason(writerClosedBeforeActivation))
	}
	run.mu.Lock()
	run.err = err
	run.mu.Unlock()
	run.publish(agentevent.RunSettled{Status: result.Status, Reason: result.Reason})
	run.endHandle()
	if next != nil {
		next.startAsync()
	}
	if run.ownership == runOwnsTemporarySession {
		_ = run.session.Delete(context.Background())
	}
}

func (s *Session) advancePendingLocked(completedID string) (*Run, error) {
	if s.active != nil || len(s.pending) == 0 || s.closed || s.closing || s.treeControl.sealed() {
		return nil, nil
	}
	if done := s.recovery.Runs[completedID]; done.Status != agentschema.ResultCompleted && done.Status != agentschema.ResultAborted {
		return nil, nil
	}
	next, startedAt := s.pending[0], time.Now().UTC()
	if err := s.appendRecordLocked(context.Background(), turnStartedRecord, persistedTurn{RunID: next.id, CommandID: next.commandID, At: startedAt}); err != nil {
		return nil, err
	}
	s.pending = s.pending[1:]
	next.markStarted(startedAt)
	s.active = next
	return next, nil
}

func (s *Session) removePendingLocked(run *Run) {
	for i, cand := range s.pending {
		if cand == run {
			s.pending = append(s.pending[:i], s.pending[i+1:]...)
			return
		}
	}
}

func (run *Run) endHandle() {
	run.endOnce.Do(func() {
		close(run.done)
		run.eventMu.Lock()
		run.eventsEnd = true
		close(run.events)
		run.eventMu.Unlock()
	})
}

func (run *Run) abort(reason string) {
	if run == nil || run.isSettled() {
		return
	}
	run.setAbortReason(reason)
	select {
	case run.controls <- agentengine.Control{Kind: agentengine.ControlAbort}:
	default:
		run.cancel()
	}
}

func (run *Run) suspensionRequested() bool    { run.mu.RLock(); defer run.mu.RUnlock(); return run.suspendReason != "" }
func (run *Run) setAbortReason(reason string) { run.mu.Lock(); run.abortReason = defaultString(reason, "Agent Run aborted"); run.mu.Unlock() }
func (run *Run) abortRequested() bool         { return run != nil && func() bool { run.mu.RLock(); defer run.mu.RUnlock(); return run.abortReason != "" }() }
func (run *Run) currentAbortReason() string   { run.mu.RLock(); defer run.mu.RUnlock(); return defaultString(run.abortReason, "Agent Run aborted") }
func (run *Run) isSettled() bool              { return run == nil || func() bool { run.mu.RLock(); defer run.mu.RUnlock(); return run.settled }() }
func (run *Run) isSuspended() bool            { return run != nil && func() bool { run.mu.RLock(); defer run.mu.RUnlock(); return run.result.Status == agentschema.ResultSuspended }() }
func (run *Run) cycleValue() int              { run.mu.RLock(); defer run.mu.RUnlock(); return run.cycle }

func (run *Run) abortPending(reason string) bool {
	run.session.mu.Lock()
	for i, cand := range run.session.pending {
		if cand == run {
			run.session.pending = append(run.session.pending[:i], run.session.pending[i+1:]...)
			run.session.mu.Unlock()
			run.finish(agentschema.Result{Status: agentschema.ResultAborted, Reason: reason}, nil)
			return true
		}
	}
	run.session.mu.Unlock()
	return false
}

func (run *Run) markStarted(at time.Time) {
	if run == nil || at.IsZero() {
		return
	}
	run.mu.Lock()
	if run.startedAt.IsZero() {
		run.startedAt = at.UTC()
	}
	run.mu.Unlock()
}

func (run *Run) startedAtValue() time.Time {
	if run == nil {
		return time.Time{}
	}
	run.mu.RLock()
	defer run.mu.RUnlock()
	return run.startedAt
}

func (run *Run) outputSnapshot() agentevent.ActiveOutputSnapshot {
	run.mu.RLock()
	defer run.mu.RUnlock()
	return agentevent.ActiveOutputSnapshot{Content: run.content.String(), Thinking: run.thinking.String()}
}

func (run *Run) pendingInteractionRequests() []agentinteraction.InteractionRequest {
	run.mu.RLock()
	defer run.mu.RUnlock()
	out := make([]agentinteraction.InteractionRequest, 0, len(run.interactions))
	for _, p := range run.interactions {
		out = append(out, p.request)
	}
	return out
}

func (run *Run) openToolSnapshots() []agentevent.OpenToolSnapshot {
	run.mu.RLock()
	defer run.mu.RUnlock()
	out := make([]agentevent.OpenToolSnapshot, 0, len(run.openTools))
	for _, t := range run.openTools {
		out = append(out, t)
	}
	return out
}

func (s *Session) queuedSnapshotsLocked() []agentevent.QueuedRunSnapshot {
	var out []agentevent.QueuedRunSnapshot
	for _, item := range s.inputOrder {
		if item.status == inputPending && (item.Kind == inputQueue || item.Kind == inputSteer) {
			out = append(out, agentevent.QueuedRunSnapshot{
				ID: item.targetRunID, CommandID: item.Receipt.CommandID, ReceiptCursor: item.Receipt.Cursor,
				Delivery: publicInputDelivery(item.delivery), Text: item.input.Text, InterruptRequested: item.delivery == agentschema.TurnDeliverySteer,
			})
		}
	}
	return out
}

func publicInputDelivery(d agentschema.TurnDelivery) agentevent.InputDelivery {
	return map[agentschema.TurnDelivery]agentevent.InputDelivery{
		agentschema.TurnDeliverySteer:    agentevent.DeliverySteer,
		agentschema.TurnDeliveryFollowUp: agentevent.DeliveryFollowUp,
		agentschema.TurnDeliveryNextTurn: agentevent.DeliveryNextTurn,
	}[d]
}

func commandContext(ctx context.Context) (context.Context, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return ctx, ctx.Err()
}

func normalizeCommandID(raw, prefix string) string {
	if id := strings.TrimSpace(raw); id != "" {
		return id
	}
	return newPublicID(prefix)
}

func defaultString(raw, fallback string) string {
	if s := strings.TrimSpace(raw); s != "" {
		return s
	}
	return fallback
}
