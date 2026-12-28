package agentruntime

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"
	"denova/internal/observability"

	publicgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	maxAttempts          = 3
	goalEvaluationPrompt = `[Goal evaluation request]
This is a one-turn, read-only evaluation side fork. Do not call tools. Evaluate the active goal from the preceding context against all work and evidence available in the conversation.
Return only one JSON object: {"verdict":"continue|complete|blocked","reason":"concise explanation","next_instruction":"concise instruction"}.
Use complete only when the entire objective, including required or implied verification, is achieved. A milestone, plan or unverified claim is not completion.
Use blocked only when no meaningful in-scope progress remains possible without user input or an external state change. Difficulty, uncertainty and remaining work are not blockers.
Use continue otherwise, with the most useful concrete next action. For complete or blocked, next_instruction must be empty. Write fields in the language of the objective.`
)

var retryBackoff = time.Second

// ExternalRun drains journaled inputs on the product task goroutine.
type ExternalRun struct {
	control       *ExternalCoordinator
	factory       ExternalCycleFactory
	emit          func(agentrun.Event)
	receipt       agentrun.CommandReceipt
	cancel        context.CancelCauseFunc
	once          sync.Once
	outcome       agentrun.Outcome
	goal          publicgoal.GoalState
	goalEvaluated bool
	guidance      int
	steering      chan struct{}
	replayed      bool
	recoveryKey   string
	attempted     string
	attempts      int
}

func (run *ExternalRun) Receipt() agentrun.CommandReceipt { return run.receipt }

func (run *ExternalRun) Wait(ctx context.Context) agentrun.Outcome {
	if run.replayed {
		return run.outcome
	}
	run.once.Do(func() {
		defer func() {
			if v := recover(); v != nil {
				err := fmt.Errorf("external product controller panic: %v", v)
				slog.ErrorContext(ctx, "External product controller panicked", "operation_id", run.receipt.OperationID, "error", err)
				run.outcome = agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: err}
			}
			run.control.mu.Lock()
			if run.recoveryKey != "" {
				if err := run.control.update(context.WithoutCancel(ctx), func(st *externalControlState) error {
					return st.setOutcome(run.recoveryKey, run.outcome.Status)
				}); err != nil {
					slog.ErrorContext(ctx, "Could not save external recovery outcome", "error", err)
				}
			}
			if run.cancel != nil {
				run.cancel(context.Canceled)
				run.cancel = nil
			}
			if run.control.active == run {
				run.control.active = nil
			}
			run.control.mu.Unlock()
			switch run.outcome.Status {
			case agentrun.OutcomeCompleted:
				run.send(agentrun.Event{Type: "done", Data: map[string]any{}})
			case agentrun.OutcomeAborted:
				run.send(agentrun.NewAbortedEvent(agentrun.AbortReasonUserRequested))
			case agentrun.OutcomeSuspended:
				if run.outcome.Error != nil && !errors.Is(run.outcome.Error, context.Canceled) {
					slog.ErrorContext(ctx, "External task suspended after failure", "operation_id", run.receipt.OperationID, "error", run.outcome.Error)
					run.emitError(run.outcome.Error)
				}
				run.send(agentrun.Event{Type: "suspended", Data: map[string]any{"reason": "runtime_paused"}})
			case agentrun.OutcomeFailed:
				run.emitError(run.outcome.Error)
			}
		}()
		run.outcome = run.drain(ctx)
	})
	return run.outcome
}

func (run *ExternalRun) emitError(err error) {
	run.send(agentrun.Event{Type: "error", Data: map[string]any{
		"error_key": external.FailureKey(err), "details": map[string]any{"detail": observability.ErrorCause(err)}, "run_id": string(run.receipt.OperationID),
	}})
}

func goalNextTurn(goal publicgoal.GoalState, msg string) ExternalCycleInput {
	return ExternalCycleInput{
		Request:  agentchat.ChatRequest{CommandID: "goal-" + rand.Text(), Message: msg, InputVisibility: agentrun.InputModelOnly},
		Delivery: agentrun.DeliveryNextTurn, GoalID: goal.ID, GoalRevision: goal.Revision,
	}
}

func (run *ExternalRun) drain(ctx context.Context) agentrun.Outcome {
	c := run.control
	last := agentrun.Outcome{Status: agentrun.OutcomeCompleted}
	for {
		c.mu.Lock()
		state, err := c.read(context.WithoutCancel(ctx))
		if err != nil {
			c.mu.Unlock()
			return agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: err}
		}
		if state.Phase == agentrun.RunPhaseSuspended {
			c.mu.Unlock()
			return agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: last.Error}
		}
		if state.Phase == agentrun.RunPhaseIdle {
			c.mu.Unlock()
			return agentrun.Outcome{Status: agentrun.OutcomeAborted}
		}
		if ctx.Err() != nil {
			err = c.update(context.WithoutCancel(ctx), func(cur *externalControlState) error { cur.suspend(); return nil })
			c.mu.Unlock()
			return agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: errors.Join(ctx.Err(), err)}
		}
		if state.Current == nil {
			err = c.update(ctx, func(cur *externalControlState) error {
				if len(cur.Queue) == 0 {
					cur.Phase = agentrun.RunPhaseIdle
					cur.Last = &agentrun.OperationSummary{OperationID: cur.OperationID, CommandID: cur.CommandID, Status: agentrun.OperationSucceeded, ReceiptCursor: run.receipt.Cursor}
					return cur.setOutcome(string(cur.CommandID), agentrun.OutcomeCompleted)
				}
				input := cur.Queue[0]
				cur.Current, cur.Queue = &input, cur.Queue[1:]
				return nil
			})
			c.mu.Unlock()
			if err != nil {
				return agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: err}
			}
			if len(state.Queue) == 0 {
				return last
			}
			continue
		}
		if key := string(state.OperationID) + "|" + state.Current.Request.CommandID; run.attempted != key {
			run.attempted, run.attempts = key, 0
		}
		input := *state.Current
		if run.attempts > 0 {
			input.Resume = true
		}
		run.goalEvaluated, run.guidance, input.OperationID, run.goal = false, len(input.Guidance), state.OperationID, publicgoal.GoalState{}
		if supportsGoal(c.binding.AgentKind) && c.store.supportsGoal() {
			run.goal, _, err = c.store.Goal(ctx)
		}
		if err != nil {
			c.mu.Unlock()
			return agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: err}
		}
		if input.GoalID != "" && (run.goal.ID != input.GoalID || run.goal.Revision != input.GoalRevision || !run.goal.Active()) {
			err = c.update(ctx, func(cur *externalControlState) error { cur.Current = nil; return nil })
			c.mu.Unlock()
			if err != nil {
				return agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: err}
			}
			continue
		}
		cycleCtx, cancel := context.WithCancelCause(ctx)
		run.cancel, run.steering = cancel, make(chan struct{}, 1)
		cycleCtx = external.WithSteering(cycleCtx, &external.Steering{
			RequireSameTurn: c.binding.AgentKind == config.AgentKindInteractiveStory,
			Changed:         run.steering,
			Next: func(ctx context.Context) (external.Guidance, bool, error) {
				c.mu.Lock()
				defer c.mu.Unlock()
				st, err := c.read(ctx)
				if err != nil || st.Phase != agentrun.RunPhaseRunning || st.Current == nil || len(st.Current.Guidance) <= run.guidance {
					return external.Guidance{}, false, err
				}
				return external.Guidance{Request: st.Current.Guidance[run.guidance], Count: run.guidance + 1}, true, nil
			},
			Delivered: func(g external.Guidance) { c.mu.Lock(); run.guidance = g.Count; c.mu.Unlock() },
			Interrupt: func() { cancel(external.ErrSteered) },
		})
		c.mu.Unlock()

		run.attempts++
		cycle, err := run.factory(cycleCtx, input, run.cycleEvent, run.afterCommit)
		outcome := agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: err}
		if err == nil {
			outcome = cycle.Wait(cycleCtx)
		}
		consumedGuidance := len(input.Guidance)
		if receipt, ok := cycle.(interface{ ConsumedGuidance() int }); ok {
			consumedGuidance = receipt.ConsumedGuidance()
		}

		c.mu.Lock()
		cause := context.Cause(cycleCtx)
		cancel(context.Canceled)
		run.cancel, run.steering = nil, nil
		if outcome.Status != agentrun.OutcomeCompleted && external.IsRetryable(outcome.Error) &&
			run.attempts < maxAttempts && !errors.Is(cause, external.ErrSteered) && ctx.Err() == nil {
			c.mu.Unlock()
			slog.InfoContext(ctx, "External cycle failed with a retryable error", "operation_id", run.receipt.OperationID, "attempt", run.attempts)
			select {
			case <-time.After(retryBackoff):
			case <-ctx.Done():
			}
			continue
		}
		var pendingGoal publicgoal.GoalState
		if outcome.Status == agentrun.OutcomeCompleted && run.goal.Active() && !run.goalEvaluated {
			goal, present, goalErr := c.store.Goal(context.WithoutCancel(ctx))
			if goalErr != nil {
				c.mu.Unlock()
				return agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: goalErr}
			}
			if present && goal.Active() && goal.ID == run.goal.ID && goal.Revision == run.goal.Revision {
				pendingGoal = goal
			}
		}
		err = c.update(context.WithoutCancel(ctx), func(cur *externalControlState) error {
			if cur.Phase == agentrun.RunPhaseIdle {
				return nil
			}
			if outcome.Status == agentrun.OutcomeCompleted {
				if cur.Current != nil && len(cur.Current.Guidance) > consumedGuidance {
					for _, req := range cur.Current.Guidance[consumedGuidance:] {
						cur.Queue = append(cur.Queue, ExternalCycleInput{Request: req, Delivery: agentrun.DeliveryFollowUp})
					}
				}
				cur.Current = nil
				if pendingGoal.Active() && len(cur.Queue) == 0 && (input.Resume || cur.Phase == agentrun.RunPhaseSuspended) {
					cur.Queue = append(cur.Queue, goalNextTurn(pendingGoal, "Continue the active goal from the confirmed work. Verify what remains before making further changes."))
				}
				return nil
			}
			if cur.Current != nil {
				cur.Current.Resume = true
			}
			if !errors.Is(cause, external.ErrSteered) {
				cur.Phase = agentrun.RunPhaseSuspended
			}
			return nil
		})
		c.mu.Unlock()
		if err != nil {
			return agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: err}
		}
		last = outcome
	}
}

func (run *ExternalRun) send(event agentrun.Event) {
	if run.emit != nil {
		run.emit(event)
	}
}

func (run *ExternalRun) cycleEvent(event agentrun.Event) {
	if event.Type == "done" || event.Type == "aborted" || event.Type == "suspended" || event.Type == "error" {
		return
	}
	if src, ok := event.Data.(map[string]any); ok {
		data := maps.Clone(src)
		data["operation_id"] = string(run.receipt.OperationID)
		event.Data = data
	}
	run.send(event)
	if event.Type == "tool_result" || event.Type == "ask_resolved" {
		run.deliverFollowUps()
	}
}

func (run *ExternalRun) deliverFollowUps() {
	c := run.control
	c.mu.Lock()
	defer c.mu.Unlock()
	if run.cancel == nil {
		return
	}
	state, readErr := c.read(context.Background())
	if readErr == nil {
		if state.Phase != agentrun.RunPhaseRunning || state.Current == nil {
			return
		}
		hasFollowUp := false
		for _, in := range state.Queue {
			if in.Delivery == agentrun.DeliveryFollowUp {
				hasFollowUp = true
				break
			}
		}
		if !hasFollowUp {
			return
		}
	}
	delivered := false
	err := c.update(context.Background(), func(st *externalControlState) error {
		if st.Phase != agentrun.RunPhaseRunning || st.Current == nil {
			return nil
		}
		pending := st.Queue[:0]
		for _, in := range st.Queue {
			if in.Delivery == agentrun.DeliveryFollowUp {
				st.addGuidance(in.Request)
				delivered = true
			} else {
				pending = append(pending, in)
			}
		}
		st.Queue = pending
		return nil
	})
	if err != nil {
		slog.Error("Could not deliver external follow-up input", "operation_id", run.receipt.OperationID, "error", err)
		run.cancel(err)
	} else if delivered {
		run.notifySteering()
	}
}

func (run *ExternalRun) notifySteering() {
	if run.steering != nil {
		select {
		case run.steering <- struct{}{}:
		default:
		}
	}
}

func (run *ExternalRun) afterCommit(ctx context.Context, rt *external.RuntimeSession) error {
	if !run.goal.Active() || rt == nil {
		return nil
	}
	c := run.control
	canEvaluate := func(st externalControlState) bool {
		return st.Phase == agentrun.RunPhaseRunning && len(st.Queue) == 0 && (st.Current == nil || len(st.Current.Guidance) <= run.guidance)
	}
	c.mu.Lock()
	state, err := c.read(ctx)
	c.mu.Unlock()
	if err != nil || !canEvaluate(state) {
		return err
	}
	goal, present, err := c.store.Goal(ctx)
	if err != nil || !present || goal.ID != run.goal.ID || goal.Revision != run.goal.Revision || !goal.Active() {
		return err
	}
	verdict, err := evaluateExternalGoal(ctx, rt)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		run.goalEvaluated = true
		slog.WarnContext(ctx, "External Goal evaluation failed", "operation_id", run.receipt.OperationID, "error", err)
		run.send(agentrun.Event{Type: "goal_evaluation_failed", Data: map[string]any{"code": "goal_evaluation_failed", "goal_id": goal.ID, "goal_revision": goal.Revision}})
		return nil
	}
	c.mu.Lock()
	state, err = c.read(ctx)
	if err != nil || !canEvaluate(state) {
		c.mu.Unlock()
		return err
	}
	if verdict.Verdict == publicgoal.GoalVerdictContinue {
		err = c.update(ctx, func(cur *externalControlState) error {
			cur.Queue = append(cur.Queue, goalNextTurn(goal, verdict.Input.Text))
			return nil
		})
		c.mu.Unlock()
		run.goalEvaluated = err == nil
		return err
	}
	kind := agentschema.GoalComplete
	if verdict.Verdict == publicgoal.GoalVerdictBlocked {
		kind = agentschema.GoalBlock
	}
	updated, err := c.store.UpdateGoal(ctx, agentschema.GoalMutation{
		Kind: kind, ExpectedID: goal.ID, ExpectedRevision: goal.Revision,
		Report: verdict.Reason, MutationID: fmt.Sprintf("%s-evaluate-%d", run.receipt.OperationID, goal.Revision),
	})
	c.mu.Unlock()
	if errors.Is(err, publicgoal.ErrRevisionConflict) {
		return nil
	}
	if err != nil {
		return err
	}
	run.goalEvaluated = true
	data, _ := json.Marshal(updated)
	payload, _ := external.DecodeJSON[map[string]any](data)
	payload["schema"], payload["present"] = "agent.goal.v1", true
	run.send(agentrun.Event{Type: "goal_updated", Data: payload})
	return nil
}

func evaluateExternalGoal(ctx context.Context, rt *external.RuntimeSession) (publicgoal.GoalAfterRunDecision, error) {
	res, err := rt.Evaluate(ctx, goalEvaluationPrompt)
	var decision publicgoal.GoalAfterRunDecision
	if err != nil {
		return decision, err
	}
	text := strings.TrimSpace(strings.ToValidUTF8(res.Text, "\uFFFD"))
	start := strings.IndexByte(text, '{')
	if len(text) > 256<<10 || start < 0 {
		return decision, errors.New("Goal evaluation requires a bounded JSON object")
	}
	var payload struct {
		Verdict string `json:"verdict"`
		Reason  string `json:"reason"`
		Next    string `json:"next_instruction"`
	}
	if err := json.NewDecoder(strings.NewReader(text[start:])).Decode(&payload); err != nil {
		return decision, err
	}
	verdicts := map[string]publicgoal.GoalVerdict{
		"complete": publicgoal.GoalVerdictComplete, "completed": publicgoal.GoalVerdictComplete,
		"block": publicgoal.GoalVerdictBlocked, "blocked": publicgoal.GoalVerdictBlocked,
		"continue": publicgoal.GoalVerdictContinue, "incomplete": publicgoal.GoalVerdictContinue, "not_complete": publicgoal.GoalVerdictContinue,
	}
	var ok bool
	if decision.Verdict, ok = verdicts[strings.ToLower(strings.TrimSpace(payload.Verdict))]; !ok {
		return decision, errors.New("invalid Goal evaluation verdict")
	}
	decision.Reason = strings.TrimSpace(payload.Reason)
	if decision.Verdict == publicgoal.GoalVerdictContinue {
		decision.Input.Text = strings.TrimSpace(payload.Next)
	}
	if decision.Reason == "" || len(decision.Reason) > 64<<10 || (decision.Verdict == publicgoal.GoalVerdictContinue && (decision.Input.Text == "" || len(decision.Input.Text) > 64<<10)) {
		return decision, errors.New("Goal evaluation fields are empty or too large")
	}
	return decision, nil
}
