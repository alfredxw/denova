package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alfredxw/denova/agent"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/invopop/jsonschema"
)

func blockingModel(release <-chan struct{}, reply string) *testkit.ScriptedModel {
	// Use a handler model so pause/resume/abort flows that invoke Stream more
	// than once do not exhaust a single-step scripted queue.
	return testkit.NewHandlerModel(func(context.Context, int, []*agentschema.Message, ...agentmodel.ModelOption) testkit.ModelStep {
		return testkit.ModelStep{
			StreamFn: func(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
				select {
				case <-release:
					return agentstream.StreamReaderFromArray([]*agentschema.Message{agentschema.AssistantMessage(reply, nil)}), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}
	})
}

func newTaskAgent(t *testing.T, store agentsession.Store, model agentmodel.BaseChatModel) *agent.Agent {
	t.Helper()
	owner := testkit.Must(agent.New(t.Context(), agent.Definition{
		Name: "researcher", Model: model,
		ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.task.model", Version: 1},
	}, agent.WithSessionStore(store)))(t)
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	return owner
}

func newTaskExecutor(t *testing.T, owner *agent.Agent, parents ...*agent.Session) *LocalTasks {
	t.Helper()
	opts := LocalTaskOptions{Parallelism: 4}
	if len(parents) > 0 {
		opts.CompletionParent = parents[0]
	}
	return testkit.Must(NewLocalTasks(opts, LocalTaskAgent{
		Name: "researcher", Description: "Research", Opener: owner,
		Identity: agentschema.CapabilityIdentity{Kind: "test.task.researcher", Version: 1},
	}))(t)
}

func taskDefinition(t *testing.T, executor TaskExecutor, name string) agenttool.ToolDefinition {
	t.Helper()
	for _, d := range testkit.Must(Tasks(executor).PrepareTools(t.Context(), agenttool.ToolRequest{}))(t) {
		if info, _ := d.Tool.Info(t.Context()); info != nil && info.Name == name {
			return d
		}
	}
	t.Fatalf("tool %q not prepared", name)
	return agenttool.ToolDefinition{}
}

type schemaTaskExecutor struct{ TaskExecutor }

func (schemaTaskExecutor) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "tasks.schema-test", Version: 1}
}

type lateBoundTaskExecutor struct{ TaskExecutor }

func (*lateBoundTaskExecutor) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.task.late-bound", Version: 1}
}

func TestLocalTasksCoreLifecycleAndRecovery(t *testing.T) {
	t.Run("default_agent_status_and_cold_observation_with_route_stability", func(t *testing.T) {
		if got, err := taskFromSnapshot(TaskRef{Run: "run"}, agentevent.SessionSnapshot{ActiveRunID: "run", PendingInteractions: []agentinteraction.InteractionRequest{{ID: "ask"}}}); err != nil || got.Status != "waiting_input" {
			t.Fatalf("waiting=%q err=%v", got.Status, err)
		}
		if got, err := taskFromSnapshot(TaskRef{Run: "run"}, agentevent.SessionSnapshot{ActiveRunID: "run", ActiveAbortPending: true}); err != nil || got.Status != "aborting" {
			t.Fatalf("aborting=%q err=%v", got.Status, err)
		}
		// Default omitted agent -> general-purpose.
		defOwner := newTaskAgent(t, agentsession.Memory(), testkit.NewScriptedModel(testkit.TextStep("default")))
		defEx, _ := NewLocalTasks(LocalTaskOptions{Parallelism: 1}, LocalTaskAgent{Name: DefaultTaskAgentName, Opener: defOwner, Identity: agentschema.CapabilityIdentity{Kind: "test.def", Version: 1}})
		if task, err := defEx.Start(t.Context(), TaskRequest{Prompt: "inspect", IdempotencyKey: "def"}); err != nil || task.Ref.Agent != DefaultTaskAgentName || task.Ref.Session == "" || task.Ref.Run == "" {
			t.Fatalf("default task=%#v err=%v", task, err)
		}

		// Cold observation + head cursor + route lookup after parent cycle changes.
		store := agentsession.Memory()
		first := newTaskAgent(t, store, testkit.NewScriptedModel(testkit.TextStep("cold durable answer")))
		ex1, _ := NewLocalTasks(LocalTaskOptions{Parallelism: 4}, LocalTaskAgent{
			Name: "researcher", Opener: first, Identity: agentschema.CapabilityIdentity{Kind: "test.route", Version: 1},
			Attributes: map[string]string{"parent": "stable", "route": "cycle-one"}, LookupAttributes: map[string]string{"parent": "stable"},
		})
		task := testkit.Must(ex1.Start(t.Context(), TaskRequest{Agent: "researcher", Prompt: "research", IdempotencyKey: "stable"}))(t)
		_ = testkit.Must(ex1.Wait(t.Context(), []TaskRef{task.Ref}))(t)
		_ = first.Close(t.Context())

		cold := newTaskAgent(t, store, testkit.NewScriptedModel())
		ex2, _ := NewLocalTasks(LocalTaskOptions{Parallelism: 4}, LocalTaskAgent{
			Name: "researcher", Opener: cold, Identity: agentschema.CapabilityIdentity{Kind: "test.route", Version: 1},
			Attributes: map[string]string{"parent": "stable", "route": "cycle-two"}, LookupAttributes: map[string]string{"parent": "stable"},
		})
		obs, err := ex2.Observe(t.Context(), task.Ref, "0")
		if err != nil || obs.Task.Status != string(agentschema.ResultCompleted) || obs.Output != "cold durable answer" || len(obs.Events) != 0 || obs.Cursor == "" || obs.Incomplete {
			t.Fatalf("cold obs=%#v err=%v", obs, err)
		}
		if head, err := ex2.Observe(t.Context(), task.Ref, obs.Cursor); err != nil || head.Output != "cold durable answer" || head.Task.Status != string(agentschema.ResultCompleted) {
			t.Fatalf("cold head=%#v err=%v", head, err)
		}
		if keys, err := cold.ListSessions(t.Context(), agentsession.Selector{Namespace: "task.researcher", ID: task.Ref.Session}); err != nil || len(keys) != 1 || keys[0].Attributes["route"] != "cycle-one" {
			t.Fatalf("keys=%#v err=%v", keys, err)
		}
	})

	t.Run("wait_first_ready_capacity_and_cancellation", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		fast := newTaskAgent(t, agentsession.Memory(), testkit.NewScriptedModel(testkit.TextStep("fast")))
		release := make(chan struct{})
		slow := newTaskAgent(t, agentsession.Memory(), blockingModel(release, "slow"))
		ex, _ := NewLocalTasks(LocalTaskOptions{Parallelism: 2},
			LocalTaskAgent{Name: "fast", Opener: fast, Identity: agentschema.CapabilityIdentity{Kind: "test.fast", Version: 1}},
			LocalTaskAgent{Name: "slow", Opener: slow, Identity: agentschema.CapabilityIdentity{Kind: "test.slow", Version: 1}},
		)
		ft, _ := ex.Start(ctx, TaskRequest{Agent: "fast", Prompt: "f", IdempotencyKey: "f"})
		st, _ := ex.Start(ctx, TaskRequest{Agent: "slow", Prompt: "s", IdempotencyKey: "s"})
		out, err := ex.Wait(ctx, []TaskRef{ft.Ref, st.Ref})
		if err != nil || !out[0].Ready || out[0].Task.Output != "" || out[1].Ready || out[1].Task.Status != "running" {
			t.Fatalf("wait=%#v err=%v", out, err)
		}
		// Capacity enforcement + idempotent retry + cancelled wait leaves task running.
		exCap, _ := NewLocalTasks(LocalTaskOptions{Parallelism: 1}, LocalTaskAgent{Name: "slow", Opener: slow, Identity: agentschema.CapabilityIdentity{Kind: "test.cap", Version: 1}})
		if ret, err := exCap.Start(ctx, TaskRequest{Agent: "slow", Prompt: "s", IdempotencyKey: "s"}); err != nil || ret.Ref != st.Ref {
			t.Fatalf("idempotent retry=%#v err=%v", ret, err)
		}
		if _, err := exCap.Start(ctx, TaskRequest{Agent: "slow", Prompt: "s2", IdempotencyKey: "s2"}); !errors.Is(err, ErrTaskCapacityExceeded) {
			t.Fatalf("capacity err=%v", err)
		}
		cctx, cstop := context.WithCancel(ctx)
		cstop()
		if _, err := exCap.Wait(cctx, []TaskRef{st.Ref}); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled wait err=%v", err)
		}
		close(release)
		if out, err := ex.Wait(ctx, []TaskRef{st.Ref}); err != nil || !out[0].Ready || out[0].Task.Status != string(agentschema.ResultCompleted) {
			t.Fatalf("final slow=%#v err=%v", out, err)
		}
	})

	t.Run("completion_mailbox_parent_final_block_reconcile_and_typed_forwarding", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		release := make(chan struct{})
		child := newTaskAgent(t, agentsession.Memory(), blockingModel(release, "child result"))

		proxy := &lateBoundTaskExecutor{}
		secondStarted := make(chan struct{})
		var once sync.Once
		parentModel := testkit.NewScriptedModel(
			testkit.ToolCallStep(testkit.MakeToolCall("del", "send", `{"items":[{"action":"delegate","message":"inspect"}]}`)),
			testkit.ModelStep{StreamFn: func(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
				once.Do(func() { close(secondStarted) })
				return agentstream.StreamReaderFromArray([]*agentschema.Message{agentschema.AssistantMessage("parent final", nil)}), nil
			}},
			testkit.TextStep("parent final after child"),
		)
		parentOwner, _ := agent.New(ctx, agent.Definition{
			Name: "root", Model: parentModel, ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.pc", Version: 1}, Tools: Tasks(proxy),
		}, agent.WithSessionStore(agentsession.Memory()))
		defer parentOwner.Close(context.Background())
		parent, _ := parentOwner.Session(ctx, agentsession.Named("task-parent-final"))
		local, _ := NewLocalTasks(LocalTaskOptions{Parallelism: 1, CompletionParent: parent, MaxResultBytes: 4096}, LocalTaskAgent{
			Name: DefaultTaskAgentName, Opener: child, Identity: agentschema.CapabilityIdentity{Kind: "test.cc", Version: 1},
		})
		proxy.TaskExecutor = local

		run := testkit.Must(parent.Run(ctx, agent.Text("delegate")))(t)
		<-secondStarted
		probeCtx, stopProbe := context.WithTimeout(ctx, 20*time.Millisecond)
		if _, err := run.Wait(probeCtx); !errors.Is(err, context.DeadlineExceeded) {
			stopProbe()
			t.Fatalf("parent settled before child: err=%v", err)
		}
		stopProbe()
		close(release)
		if res, err := run.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted {
			t.Fatalf("parent=%#v err=%v", res, err)
		}
		var nested []agentevent.NestedEvent
		for ev := range run.Events() {
			if n, ok := ev.Payload.(agentevent.NestedEvent); ok {
				nested = append(nested, n)
			}
		}
		if len(nested) == 0 || nested[0].Source.InvocationID == "" || nested[0].Source.InvocationType != "task" {
			t.Fatalf("nested=%#v", nested)
		}
		calls := parentModel.Calls()
		if len(calls) != 3 {
			t.Fatalf("parent calls=%d want 3", len(calls))
		}
		comps := 0
		for _, m := range calls[2].Messages {
			if m.TaskCompletion != nil {
				comps++
			}
		}
		if comps != 1 {
			t.Fatalf("completion messages=%d", comps)
		}

		// Cold reconciliation of durable child completion.
		pStore, cStore := agentsession.Memory(), agentsession.Memory()
		po := newTaskAgent(t, pStore, testkit.NewScriptedModel())
		ps, _ := po.Session(ctx, agentsession.Named("cold-parent"))
		co := newTaskAgent(t, cStore, testkit.NewScriptedModel(testkit.TextStep("cold mailbox")))
		stEx := newTaskExecutor(t, co, ps)
		ct, _ := stEx.Start(ctx, TaskRequest{Agent: "researcher", Prompt: "r", IdempotencyKey: "cm"})
		_, _ = stEx.Wait(ctx, []TaskRef{ct.Ref})
		_ = co.Close(ctx)
		_ = po.Close(ctx)
		po2 := newTaskAgent(t, pStore, testkit.NewScriptedModel())
		ps2, _ := po2.Session(ctx, agentsession.Named("cold-parent"))
		co2 := newTaskAgent(t, cStore, testkit.NewScriptedModel())
		testkit.MustOK(t, newTaskExecutor(t, co2, ps2).ReconcileTaskCompletions(ctx))
		id := taskCompletionID(ct.Ref)
		if w, err := ps2.WatchTaskCompletions(ctx, []string{id}); err != nil || len(w.PendingIDs) != 1 || w.PendingIDs[0] != id {
			t.Fatalf("reconciled=%#v err=%v", w.PendingIDs, err)
		}

		// Typed child identity forwarding via await under synctest.
		synctest.Test(t, func(t *testing.T) {
			sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer scancel()
			rel := make(chan struct{})
			own := newTaskAgent(t, agentsession.Memory(), blockingModel(rel, "stream"))
			ex := newTaskExecutor(t, own)
			started, _ := ex.Start(sctx, TaskRequest{Agent: "researcher", Prompt: "r", IdempotencyKey: "fwd"})
			args, _ := json.Marshal(taskWaitInput{Targets: []taskWaitTarget{{Ref: started.Ref}}})
			pa, _ := agent.New(sctx, agent.Definition{
				Name: "root", ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.fwd", Version: 1}, Tools: Tasks(ex),
				Model: testkit.NewScriptedModel(
					testkit.ToolCallStep(testkit.MakeToolCall("w", "await", string(args))),
					testkit.TextStep("done"),
				),
			})
			defer pa.Close(context.Background())
			r, _ := pa.Run(sctx, agent.Text("go"))
			synctest.Wait()
			close(rel)
			var fwd []agentevent.NestedEvent
			for ev := range r.Events() {
				if n, ok := ev.Payload.(agentevent.NestedEvent); ok {
					fwd = append(fwd, n)
				}
			}
			if res, err := r.Wait(sctx); err != nil || res.Status != agentschema.ResultCompleted || len(fwd) == 0 || fwd[0].Source.Name != "researcher" || fwd[0].SessionID != started.Ref.Session || fwd[0].Child.RunID != started.Ref.Run {
				t.Fatalf("fwd=%#v res=%#v err=%v", fwd, res, err)
			}
		})
	})
}

type stagedWaitExecutor struct {
	schemaTaskExecutor
	calls                      [][]TaskRef
	attention, failRemaining   bool
}

func (e *stagedWaitExecutor) Wait(_ context.Context, refs []TaskRef) ([]TaskWaitOutcome, error) {
	e.calls = append(e.calls, append([]TaskRef(nil), refs...))
	out := make([]TaskWaitOutcome, len(refs))
	for i, ref := range refs {
		if e.failRemaining && len(e.calls) > 1 {
			out[i].Err = ErrTaskNotFound
			continue
		}
		st, ready := "running", false
		if i == 0 {
			st, ready = "completed", true
			if e.attention {
				st = "suspended"
			}
		}
		out[i] = TaskWaitOutcome{Task: &Task{Ref: ref, Status: st}, Ready: ready}
	}
	return out, nil
}

type partialTaskExecutor struct {
	schemaTaskExecutor
	observed []TaskRef
	starts   []TaskRequest
	limit    int
}

func (e *partialTaskExecutor) ResultLimit() int { return e.limit }
func (e *partialTaskExecutor) Start(_ context.Context, req TaskRequest) (Task, error) {
	e.starts = append(e.starts, req)
	if req.Agent == "full" {
		return Task{}, ErrTaskCapacityExceeded
	}
	return Task{Ref: TaskRef{Agent: req.Agent, Session: "s", Run: "r"}, Status: "running", Receipt: &agentevent.CommandReceipt{CommandID: "ok", Cursor: 1}}, nil
}
func (e *partialTaskExecutor) Observe(_ context.Context, ref TaskRef, cur string) (TaskObservation, error) {
	e.observed = append(e.observed, ref)
	return TaskObservation{Task: Task{Ref: ref, Status: "running"}, Cursor: cur}, nil
}
func (e *partialTaskExecutor) Wait(_ context.Context, refs []TaskRef) ([]TaskWaitOutcome, error) {
	out := make([]TaskWaitOutcome, len(refs))
	for i, ref := range refs {
		if ref.Run == "missing" {
			out[i].Err = ErrTaskNotFound
		} else {
			out[i] = TaskWaitOutcome{Task: &Task{Ref: ref, Status: string(agentschema.ResultCompleted), Output: "done"}, Ready: true}
		}
	}
	return out, nil
}

type closingSessionOpener struct {
	*agent.Agent
	closeNext bool
}

func (o *closingSessionOpener) Session(ctx context.Context, key agentsession.Key) (*agent.Session, error) {
	s, err := o.Agent.Session(ctx, key)
	if err == nil && o.closeNext {
		o.closeNext = false
		err = s.Close(ctx)
	}
	return s, err
}

func TestAgentCoordinationInteractionsHostDataAndReads(t *testing.T) {
	t.Run("controls_receipts_resumed_completion_and_list_agents", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		release := make(chan struct{})
		store := agentsession.Memory()
		owner := newTaskAgent(t, store, blockingModel(release, "done"))
		ex := newTaskExecutor(t, owner)
		first := testkit.Must(ex.Start(ctx, TaskRequest{Agent: "researcher", Prompt: "first", IdempotencyKey: "first"}))(t)
		if ret, err := ex.Start(ctx, TaskRequest{Agent: "researcher", Prompt: "first", IdempotencyKey: "first"}); err != nil || ret.Ref != first.Ref || *ret.Receipt != *first.Receipt {
			t.Fatalf("retry=%#v err=%v", ret, err)
		}
		next, err := ex.FollowUp(ctx, first.Ref, agent.Input{Text: "next", IdempotencyKey: "next"})
		if err != nil || next.Ref.Run == first.Ref.Run {
			t.Fatalf("followup=%#v err=%v", next, err)
		}
		if p, err := ex.Interrupt(ctx, first.Ref, agent.SuspendRequest{Reason: "review", IdempotencyKey: "pause"}); err != nil || p.CommandID != "pause" {
			t.Fatalf("pause=%#v err=%v", p, err)
		}
		_ = testkit.Must(ex.Steer(ctx, first.Ref, agent.Input{Text: "focus", IdempotencyKey: "steer"}))(t)
		zero := 0
		if r, err := awaitAgents(ctx, ex, taskWaitInput{Targets: []taskWaitTarget{{Ref: first.Ref}}, TimeoutMS: &zero}); err != nil || !strings.Contains(r.ModelContent, `"reason":"attention"`) {
			t.Fatalf("paused=%s err=%v", r.ModelContent, err)
		}
		if res, err := ex.Resume(ctx, first.Ref, agent.ResumeRequest{IdempotencyKey: "resume"}); err != nil || res.Ref != first.Ref {
			t.Fatalf("resume=%#v err=%v", res, err)
		}
		_, _ = ex.Interrupt(ctx, first.Ref, agent.SuspendRequest{Reason: "again", IdempotencyKey: "pause-2"})
		_, _ = ex.Resume(ctx, first.Ref, agent.ResumeRequest{IdempotencyKey: "resume"})
		if obs, err := ex.Observe(ctx, first.Ref, ""); err != nil || obs.Task.Status != "suspended" {
			t.Fatalf("old resume overrode new pause: %#v %v", obs.Task, err)
		}
		if _, err := ex.Resume(ctx, next.Ref, agent.ResumeRequest{IdempotencyKey: "bad"}); !errors.Is(err, agentschema.ErrNoActiveRun) {
			t.Fatalf("queued resume err=%v", err)
		}
		close(release)
		_ = testkit.Must(ex.Abort(ctx, first.Ref, agentevent.AbortRequest{Reason: "obsolete", IdempotencyKey: "abort"}))(t)
		if out, err := ex.Wait(ctx, []TaskRef{next.Ref}); err != nil || !out[0].Ready || out[0].Task.Status != "completed" {
			t.Fatalf("abort lost followup: %#v err=%v", out, err)
		}
		if _, err := ex.Interrupt(ctx, first.Ref, agent.SuspendRequest{Reason: "stale", IdempotencyKey: "stale"}); !errors.Is(err, agentschema.ErrNoActiveRun) {
			t.Fatalf("stale pause err=%v", err)
		}

		// ListAgents replays without writer lease and rejects cross-kind/scope cursors.
		lStore := agentsession.Memory()
		lo := newTaskAgent(t, lStore, testkit.NewScriptedModel(testkit.TextStep("1"), testkit.TextStep("2")))
		lex := newTaskExecutor(t, lo)
		for _, id := range []string{"one", "two"} {
			tk, _ := lex.Start(ctx, TaskRequest{Agent: "researcher", Prompt: id, IdempotencyKey: id})
			_, _ = lex.Wait(ctx, []TaskRef{tk.Ref})
		}
		_ = lo.Close(ctx)
		cold := newTaskAgent(t, lStore, testkit.NewScriptedModel())
		reader := newTaskExecutor(t, cold)
		reader.self = TaskRef{Agent: "parent", Session: "p1"}
		page, err := reader.ListAgents(ctx, ListAgentsInput{Limit: 1})
		if err != nil || len(page.Agents) != 1 || page.NextCursor == "" || page.Agents[0].LastSettledRun == nil {
			t.Fatalf("page=%#v err=%v", page, err)
		}
		leaseCtx, stop := context.WithTimeout(ctx, 50*time.Millisecond)
		lease, err := lStore.Open(leaseCtx, localTaskSessionKey(reader.agents["researcher"], page.Agents[0].Ref.Session))
		stop()
		if err != nil {
			t.Fatalf("list took writer lease: %v", err)
		}
		_ = lease.Close()
		if p2, err := reader.ListAgents(ctx, ListAgentsInput{Limit: 1, Cursor: page.NextCursor}); err != nil || len(p2.Agents) != 1 || p2.NextCursor != "" {
			t.Fatalf("p2=%#v err=%v", p2, err)
		}
		if _, err := reader.ListAgents(ctx, ListAgentsInput{Kind: "definitions", Cursor: page.NextCursor}); !errors.Is(err, ErrTaskInvalidInput) {
			t.Fatalf("cross-kind err=%v", err)
		}
		reader.self.Session = "p2"
		if _, err := reader.ListAgents(ctx, ListAgentsInput{Cursor: page.NextCursor}); !errors.Is(err, ErrTaskInvalidInput) {
			t.Fatalf("cross-scope err=%v", err)
		}
	})

	t.Run("send_and_await_partial_budget_timeout_all_and_attention", func(t *testing.T) {
		small := &partialTaskExecutor{limit: 512}
		if r, err := taskDefinition(t, small, "send").Tool.Run(t.Context(), `{"items":[{"action":"delegate","message":"inspect"}]}`); err != nil || len(small.starts) != 0 || !strings.Contains(r.ModelContent, `"code":"result_too_large"`) {
			t.Fatalf("budget reject=%s starts=%d err=%v", r.ModelContent, len(small.starts), err)
		}
		pe := &partialTaskExecutor{}
		r, err := taskDefinition(t, pe, "send").Tool.Run(t.Context(), `{"items":[{"action":"delegate","agent":"researcher","message":"ok"},{"action":"delegate","agent":"full","message":"ok"},{"action":"delegate"},{"action":"delegate","message":22},{"action":"unknown"},{"action":"delegate","message":"def"}]}`)
		var sresp struct{ Results []sendResult `json:"results"` }
		if err != nil || json.Unmarshal([]byte(r.ModelContent), &sresp) != nil || sresp.Results[0].Outcome != "accepted" || sresp.Results[5].Outcome != "accepted" || sresp.Results[1].Error.Code != "capacity_exceeded" || sresp.Results[2].Error.Code != "invalid_input" {
			t.Fatalf("partial send=%s err=%v", r.ModelContent, err)
		}
		ar, err := taskDefinition(t, pe, "await").Tool.Run(t.Context(), `{"targets":[{"ref":{"agent":"researcher","session":"1","run":"done"}},{"ref":{"agent":"researcher","session":"2","run":"missing"}},{"ref":{"agent":"researcher","session":"3"}},{"ref":42}]}`)
		var aresp awaitReport
		if err != nil || json.Unmarshal([]byte(ar.ModelContent), &aresp) != nil || aresp.Reason != "ready" || !*aresp.Results[0].Ready || aresp.Results[0].Output != nil || aresp.Results[1].Error.Code != "not_found" || aresp.Results[2].Error.Code != "invalid_input" || aresp.Results[3].Error.Code != "invalid_input" {
			t.Fatalf("partial await=%s err=%v", ar.ModelContent, err)
		}
		if z, err := taskDefinition(t, pe, "await").Tool.Run(t.Context(), `{"timeout_ms":0,"targets":[{"ref":{"agent":"researcher","session":"1","run":"running"}}]}`); err != nil || len(pe.observed) != 1 || !strings.Contains(z.ModelContent, `"output"`) || strings.Contains(z.ModelContent, `"events"`) {
			t.Fatalf("zero await=%s err=%v", z.ModelContent, err)
		}
		// Staged await all / attention / failRemaining + timeout & output budget.
		for _, tc := range []struct {
			att, fail bool
			wantCalls int
			wantReas  string
		}{{false, false, 2, "ready"}, {true, false, 1, "attention"}, {false, true, 2, "ready"}} {
			se := &stagedWaitExecutor{attention: tc.att, failRemaining: tc.fail}
			res, err := awaitAgents(t.Context(), se, taskWaitInput{Until: "all", Targets: []taskWaitTarget{{Ref: TaskRef{Agent: "a", Session: "s", Run: "1"}}, {Ref: TaskRef{Agent: "a", Session: "s", Run: "2"}}}})
			var rep awaitReport
			if err != nil || json.Unmarshal([]byte(res.ModelContent), &rep) != nil || len(se.calls) != tc.wantCalls || rep.Reason != tc.wantReas {
				t.Fatalf("staged tc=%+v calls=%d rep=%s err=%v", tc, len(se.calls), res.ModelContent, err)
			}
			if tc.fail && (rep.Results[1].Outcome != "error" || rep.Results[1].Run != nil || rep.Results[1].Error.Code != "not_found") {
				t.Fatalf("failed target kept stale snapshot: %s", res.ModelContent)
			}
		}
		rel := make(chan struct{})
		own := newTaskAgent(t, agentsession.Memory(), blockingModel(rel, strings.Repeat("\x01界", 2000)))
		ex := newTaskExecutor(t, own)
		ex.maxResultBytes = 2048
		tk, _ := ex.Start(t.Context(), TaskRequest{Agent: "researcher", Prompt: "p", IdempotencyKey: "b"})
		to := 20
		in := taskWaitInput{Targets: []taskWaitTarget{{Ref: tk.Ref}}, TimeoutMS: &to}
		res, _ := awaitAgents(t.Context(), ex, in)
		var rep awaitReport
		if json.Unmarshal([]byte(res.ModelContent), &rep) != nil || rep.Reason != "timeout" || rep.Results[0].Output != nil {
			t.Fatalf("timeout=%s", res.ModelContent)
		}
		close(rel)
		_, _ = ex.Wait(t.Context(), []TaskRef{tk.Ref})
		to = 0
		res, _ = awaitAgents(t.Context(), ex, in)
		if json.Unmarshal([]byte(res.ModelContent), &rep) != nil || len(res.ModelContent) > ex.maxResultBytes || rep.Results[0].Output == nil || !rep.Results[0].Output.Incomplete {
			t.Fatalf("budget=%s", res.ModelContent)
		}
	})

	t.Run("child_interactions_attached_rejection_host_data_and_closed_reads", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		// Child interaction routed via await.
		childOwn, _ := agent.New(ctx, agent.Definition{
			Name: "researcher", Tools: Ask(), ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.ci", Version: 1},
			Model: testkit.NewScriptedModel(
				testkit.ToolCallStep(testkit.MakeToolCall("ask-1", "ask", `{"questions":[{"id":"scope","prompt":"Scope?"}]}`)),
				testkit.TextStep("interaction resumed"),
			),
		}, agent.WithSessionStore(agentsession.Memory()))
		defer childOwn.Close(context.Background())
		started, _ := newTaskExecutor(t, childOwn).Start(ctx, TaskRequest{Agent: "researcher", Prompt: "inspect", IdempotencyKey: "ci"})
		reopened := newTaskExecutor(t, childOwn)
		args, _ := json.Marshal(taskWaitInput{Targets: []taskWaitTarget{{Ref: started.Ref}}})
		parent, _ := agent.New(ctx, agent.Definition{
			Name: "root", Tools: Tasks(reopened), ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.cp", Version: 1},
			Model: testkit.NewScriptedModel(
				testkit.ToolCallStep(testkit.MakeToolCall("w1", "await", string(args))),
				testkit.ToolCallStep(testkit.MakeToolCall("w2", "await", string(args))),
				testkit.TextStep("parent resumed"),
			),
		})
		defer parent.Close(context.Background())
		run, _ := parent.Run(ctx, agent.Text("wait"))
		interactions := 0
		for ev := range run.Events() {
			if req, ok := ev.Payload.(agentevent.InteractionRequested); ok {
				interactions++
				_ = run.Respond(ctx, req.Request.ID, agentinteraction.InteractionResponse{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "scope", Text: "repo"}}})
			}
		}
		if res, err := run.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted || interactions != 1 {
			t.Fatalf("routed interaction res=%#v i=%d err=%v", res, interactions, err)
		}
		if obs, err := reopened.Observe(ctx, started.Ref, "0"); err != nil || obs.Output != "interaction resumed" {
			t.Fatalf("obs=%#v err=%v", obs, err)
		}

		// Attached child rejects interaction instead of blocking for user.
		pOwn := newTaskAgent(t, agentsession.Memory(), testkit.NewScriptedModel())
		pSess, _ := pOwn.Session(ctx, agentsession.Named("ni-parent"))
		niChild, _ := agent.New(ctx, agent.Definition{
			Name: DefaultTaskAgentName, Tools: Ask(), ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.ni", Version: 1},
			Model: testkit.NewScriptedModel(
				testkit.ToolCallStep(testkit.MakeToolCall("a", "ask", `{"questions":[{"id":"s","prompt":"?"}]}`)),
				testkit.TextStep("returned blocker to parent"),
			),
		}, agent.WithSessionStore(agentsession.Memory()))
		defer niChild.Close(context.Background())
		niEx, _ := NewLocalTasks(LocalTaskOptions{Parallelism: 1, CompletionParent: pSess, MaxResultBytes: 4096}, LocalTaskAgent{
			Name: DefaultTaskAgentName, Opener: niChild, Identity: agentschema.CapabilityIdentity{Kind: "test.ni", Version: 1},
		})
		niTask, _ := niEx.Start(ctx, TaskRequest{Prompt: "inspect", IdempotencyKey: "ni"})
		_, _ = niEx.Wait(ctx, []TaskRef{niTask.Ref})
		if obs, err := niEx.Observe(ctx, niTask.Ref, "0"); err != nil || obs.Output != "returned blocker to parent" {
			t.Fatalf("attached reject obs=%#v err=%v", obs, err)
		}

		// Cold resume keeps original HostData; follow-up uses current HostData.
		hStore := agentsession.Memory()
		host := func(p string) *agent.HostData {
			return &agent.HostData{Type: "test.writing", Version: 1, Data: json.RawMessage(`{"parent":"` + p + `"}`)}
		}
		prepared := make(chan agent.PrepareRequest, 8)
		mkOwner := func(m agentmodel.BaseChatModel) *agent.Agent {
			o, _ := agent.New(ctx, agent.SourceFunc(func(_ context.Context, req agent.PrepareRequest) (agent.Definition, error) {
				prepared <- req
				return agent.Definition{Key: "same-child", Name: "researcher", Model: m, ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.hr", Version: 1}}, nil
			}), agent.WithSessionStore(hStore))
			return o
		}
		mkEx := func(o *agent.Agent, p string) *LocalTasks {
			e, _ := NewLocalTasks(LocalTaskOptions{Parallelism: 1}, LocalTaskAgent{
				Name: "researcher", Opener: o, Identity: agentschema.CapabilityIdentity{Kind: "test.hc", Version: 1},
				Attributes: map[string]string{"parent": "stable", "parent_route": "rA"}, LookupAttributes: map[string]string{"parent": "stable"}, HostData: host(p),
			})
			return e
		}
		o1 := mkOwner(blockingModel(make(chan struct{}), ""))
		tkA, _ := mkEx(o1, "A").Start(ctx, TaskRequest{Agent: "researcher", Prompt: "First", IdempotencyKey: "first"})
		req1 := <-prepared
		s1, _ := o1.Session(ctx, req1.Session.Key)
		_, _ = s1.SuspendAndClose(ctx, agent.SuspendRequest{RunID: tkA.Ref.Run, IdempotencyKey: "pause-A"})
		_ = o1.Close(ctx)
		o2 := mkOwner(testkit.NewScriptedModel(testkit.TextStep("A done"), testkit.TextStep("B done")))
		defer o2.Close(context.Background())
		exB := mkEx(o2, "B")
		_, _ = exB.Resume(ctx, tkA.Ref, agent.ResumeRequest{IdempotencyKey: "resume-A"})
		_, _ = exB.Wait(ctx, []TaskRef{tkA.Ref})
		tkB, _ := exB.FollowUp(ctx, tkA.Ref, agent.Input{Text: "Second", IdempotencyKey: "second"})
		_, _ = exB.Wait(ctx, []TaskRef{tkB.Ref})
		s2, _ := o2.Session(ctx, req1.Session.Key)
		for _, tc := range []struct{ run, p string }{{tkA.Ref.Run, "A"}, {tkB.Ref.Run, "B"}} {
			in, ok, err := s2.RunInput(ctx, tc.run)
			pr := <-prepared
			if err != nil || !ok || !reflect.DeepEqual(in.HostData, host(tc.p)) || !reflect.DeepEqual(pr.HostData, host(tc.p)) {
				t.Fatalf("host %s mismatch: in=%+v pr=%+v err=%v", tc.p, in.HostData, pr.HostData, err)
			}
		}

		// Closed task read retry stops on cancel/storage errors & reopens concurrently closed sessions.
		for _, rErr := range []error{agentschema.ErrSessionClosed, errors.New("corrupt")} {
			cctx, cc := context.WithCancel(t.Context())
			calls := 0
			_, err := retryClosedTaskRead(cctx, func() (Task, error) { calls++; cc(); return Task{}, rErr })
			want := rErr
			if errors.Is(rErr, agentschema.ErrSessionClosed) {
				want = context.Canceled
			}
			if !errors.Is(err, want) || calls != 1 {
				t.Fatalf("retry read err=%v calls=%d", err, calls)
			}
		}
		ro := newTaskAgent(t, agentsession.Memory(), testkit.NewScriptedModel(testkit.TextStep("completed output")))
		opener := &closingSessionOpener{Agent: ro}
		rex, _ := NewLocalTasks(LocalTaskOptions{Parallelism: 1}, LocalTaskAgent{Name: "reader", Opener: opener, Identity: agentschema.CapabilityIdentity{Kind: "test.cr", Version: 1}})
		rtk, _ := rex.Start(ctx, TaskRequest{Agent: "reader", Prompt: "r", IdempotencyKey: "r"})
		_, _ = rex.Wait(ctx, []TaskRef{rtk.Ref})
		opener.closeNext = true
		if obs, err := rex.Observe(ctx, rtk.Ref, "0"); err != nil || obs.Task.Output != "completed output" {
			t.Fatalf("reopened observe=%#v err=%v", obs, err)
		}
		opener.closeNext = true
		if snap, err := rex.taskSnapshot(ctx, rtk.Ref); err != nil || snap.Output != "completed output" {
			t.Fatalf("reopened snapshot=%#v err=%v", snap, err)
		}

		// Repeated pause/resume still delivers child completion to parent mailbox.
		rpOwn := newTaskAgent(t, agentsession.Memory(), testkit.NewScriptedModel())
		rpSess, _ := rpOwn.Session(ctx, agentsession.Named("rp"))
		rel := make(chan struct{})
		rcOwn := newTaskAgent(t, agentsession.Memory(), blockingModel(rel, "resumed"))
		rEx := newTaskExecutor(t, rcOwn, rpSess)
		rTk, _ := rEx.Start(ctx, TaskRequest{Agent: "researcher", Prompt: "r", IdempotencyKey: "s"})
		for i := range 6 {
			k := fmt.Sprintf("p-%d", i)
			_, _ = rEx.Interrupt(ctx, rTk.Ref, agent.SuspendRequest{Reason: "r", IdempotencyKey: k})
			_, _ = rEx.Resume(ctx, rTk.Ref, agent.ResumeRequest{IdempotencyKey: "r-" + k})
		}
		close(rel)
		for {
			w, _ := rpSess.WatchTaskCompletions(ctx, []string{taskCompletionID(rTk.Ref)})
			if len(w.PendingIDs) == 1 {
				break
			}
			select {
			case <-w.Activity:
			case <-ctx.Done():
				t.Fatal("resumed child did not deliver completion")
			}
		}
	})
}

type recordingTodoStore struct {
	loads    int
	requests []TodoApplyRequest
}

func (*recordingTodoStore) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.todo.schema", Version: 1}
}
func (s *recordingTodoStore) Load(context.Context) ([]TodoItem, uint64, error) { s.loads++; return nil, 0, nil }
func (s *recordingTodoStore) Apply(_ context.Context, r TodoApplyRequest) (TodoApplyResult, error) {
	s.requests = append(s.requests, r)
	return TodoApplyResult{Revision: r.ExpectedRevision + 1}, nil
}

type recordingTaskExecutor struct {
	schemaTaskExecutor
	calls int
}

func (e *recordingTaskExecutor) Start(context.Context, TaskRequest) (Task, error) { e.calls++; return Task{}, nil }
func (e *recordingTaskExecutor) Observe(context.Context, TaskRef, string) (TaskObservation, error) {
	e.calls++
	return TaskObservation{}, nil
}
func (e *recordingTaskExecutor) Steer(context.Context, TaskRef, agent.Input) (agentevent.CommandReceipt, error) {
	e.calls++
	return agentevent.CommandReceipt{CommandID: "steer", Cursor: 1}, nil
}
func (e *recordingTaskExecutor) Abort(context.Context, TaskRef, agentevent.AbortRequest) (agentevent.CommandReceipt, error) {
	e.calls++
	return agentevent.CommandReceipt{CommandID: "abort", Cursor: 1}, nil
}

func schemaPropNames(s *jsonschema.Schema) []string {
	var out []string
	if s != nil && s.Properties != nil {
		for p := s.Properties.Oldest(); p != nil; p = p.Next() {
			out = append(out, p.Key)
		}
	}
	sort.Strings(out)
	return out
}

func preparedNamedSchema(t *testing.T, ts agenttool.Toolset, name string) *jsonschema.Schema {
	t.Helper()
	defs := testkit.Must(ts.PrepareTools(t.Context(), agenttool.ToolRequest{}))(t)
	for _, d := range defs {
		info, _ := d.Tool.Info(t.Context())
		if name == "" || info.Name == name {
			return testkit.Must(info.ParamsOneOf.ToJSONSchema())(t)
		}
	}
	t.Fatalf("tool %q not found", name)
	return nil
}

func TestActionToolSchemasAndValidation(t *testing.T) {
	t.Run("direct_object_schemas_for_send_todo_await_ask", func(t *testing.T) {
		sendS := preparedNamedSchema(t, Tasks(schemaTaskExecutor{}), "send")
		if sendS.Type != "object" || len(sendS.OneOf) != 0 || len(sendS.AnyOf) != 0 || !reflect.DeepEqual(schemaPropNames(sendS), []string{"items"}) || !reflect.DeepEqual(sendS.Required, []string{"items"}) {
			t.Fatalf("send schema=%#v", sendS)
		}
		todoS := preparedNamedSchema(t, Todo(), "todo")
		if todoS.Type != "object" || len(todoS.OneOf) != 0 || !reflect.DeepEqual(schemaPropNames(todoS), []string{"action", "expected_revision", "items", "mutations"}) || !reflect.DeepEqual(todoS.Required, []string{"action"}) {
			t.Fatalf("todo schema=%#v", todoS)
		}
		awaitS := preparedNamedSchema(t, Tasks(schemaTaskExecutor{}), "await")
		enc, _ := json.Marshal(awaitS)
		if awaitS.Type != "object" || !slices.Contains(awaitS.Required, "targets") || !reflect.DeepEqual(schemaPropNames(awaitS), []string{"targets", "timeout_ms", "until"}) || !strings.Contains(string(enc), `"additionalProperties":false`) {
			t.Fatalf("await schema=%s", enc)
		}
		askS := preparedNamedSchema(t, Ask(), "")
		q, _ := askS.Properties.Get("questions")
		if q == nil || q.Items == nil || !reflect.DeepEqual(schemaPropNames(q.Items), []string{"id", "multiple", "options", "prompt"}) || !reflect.DeepEqual(q.Items.Required, []string{"id", "prompt"}) {
			t.Fatalf("ask schema=%#v", q)
		}
		info := &agentschema.ToolInfo{Name: "ask", ParamsOneOf: agentschema.NewParamsOneOfByJSONSchema(askS)}
		for _, okArgs := range []string{
			`{"questions":[{"id":"s","prompt":"?"}]}`,
			`{"questions":[{"id":"s","prompt":"?","options":[]}]}`,
			`{"questions":[{"id":"s","prompt":"?","options":[{"value":"a","label":"A","recommended":true},{"value":"b","label":"B","recommended":true}]}]}`,
		} {
			testkit.Must(agenttool.NormalizeToolArguments(info, okArgs))(t)
		}
	})

	t.Run("todo_and_send_reject_invalid_action_fields_before_execution", func(t *testing.T) {
		store := &recordingTodoStore{}
		defs, _ := Todo(store).PrepareTools(t.Context(), agenttool.ToolRequest{})
		for _, bad := range []string{
			`{"action":"replace","items":[]}`, `{"action":"replace","expected_revision":0}`,
			`{"action":"replace","expected_revision":0,"items":null}`, `{"action":"clear"}`,
			`{"action":"update","expected_revision":0,"mutations":[]}`, `{"action":"read","items":[]}`,
			`{"action":"update","expected_revision":0,"mutations":[{"id":"one","text":"One"}],"items":[]}`,
			`{"action":"replace","expected_revision":0,"items":[],"mutations":[]}`, `{"action":"clear","expected_revision":0,"items":[]}`,
		} {
			if _, err := defs[0].Tool.Run(t.Context(), bad); err == nil {
				t.Errorf("todo accepted invalid %s", bad)
			}
		}
		if len(store.requests) != 0 || store.loads != 0 {
			t.Fatalf("invalid todo touched store: %#v", store)
		}
		if _, err := defs[0].Tool.Run(t.Context(), `{"action":"replace","expected_revision":0,"items":[]}`); err != nil || len(store.requests) != 1 || store.requests[0].Mode != TodoApplyReplace {
			t.Fatalf("valid empty replace=%#v err=%v", store.requests, err)
		}
		exec := &recordingTaskExecutor{}
		res, err := taskDefinition(t, exec, "send").Tool.Run(t.Context(), `{"items":[
			{"action":"delegate","message":"inspect","to":{"agent":"a","session":"s"}},
			{"action":"steer","to":{"agent":"a","session":"s","run":"r"}},
			{"action":"steer","to":{"agent":"a","session":"s","run":"r"},"message":"continue","reason":"extra"},
			{"action":"abort","to":{"agent":"a","session":"s","run":"r"},"reason":" "},
			{"action":"message","to":{"agent":"a","session":"s","run":"r"},"message":"context"},
			{"action":"resume","to":{"agent":"a","session":"s","run":"r"},"message":"extra"}]}`)
		var resp struct{ Results []sendResult `json:"results"` }
		if err != nil || json.Unmarshal([]byte(res.ModelContent), &resp) != nil || len(resp.Results) != 6 || exec.calls != 0 {
			t.Fatalf("send=%s calls=%d err=%v", res.ModelContent, exec.calls, err)
		}
		for _, it := range resp.Results {
			if it.Error == nil || it.Error.Code != "invalid_input" {
				t.Fatalf("item=%#v", it)
			}
		}
	})

	t.Run("ask_derives_free_text_and_retries_invalid_choices", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			recA, recB bool
		}{{"none", false, false}, {"one", true, false}, {"two", true, true}} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				owner := testkit.Must(agent.New(ctx, agent.Definition{
					Name: "ask-schema", ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.ask", Version: 1}, Tools: Ask(),
					Model: testkit.NewScriptedModel(
						testkit.ToolCallStep(testkit.MakeToolCall("bad", "ask", `{"questions":[{"id":"choice","prompt":"Pick one","options":[{"value":"a","label":"A"}]}]}`)),
						testkit.ToolCallStep(testkit.MakeToolCall("ok", "ask", fmt.Sprintf(`{"questions":[{"id":"text","prompt":"Describe scope"},{"id":"choice","prompt":"Pick one","options":[{"value":"a","label":"A","recommended":%t},{"value":"b","label":"B","recommended":%t}]}]}`, tc.recA, tc.recB))),
						testkit.TextStep("done"),
					),
				}))(t)
				defer owner.Close(context.Background())
				run := testkit.Must(owner.Run(ctx, agent.Text("ask")))(t)
				interactions, failures := 0, 0
				for ev := range run.Events() {
					switch p := ev.Payload.(type) {
					case agentevent.ToolFinished:
						if p.IsError {
							failures++
							if !strings.Contains(p.Result, "two to four options") {
								t.Errorf("unhelpful error: %s", p.Result)
							}
						}
					case agentevent.InteractionRequested:
						interactions++
						qs := p.Request.Questions
						if len(qs) != 2 || !qs[0].AllowFreeText || qs[1].AllowFreeText || !p.Request.AllowOther || qs[1].Options[0].Recommended != tc.recA || qs[1].Options[1].Recommended != tc.recB {
							t.Fatalf("questions=%#v", p.Request)
						}
						testkit.MustOK(t, run.Respond(ctx, p.Request.ID, agentinteraction.InteractionResponse{Answers: []agentinteraction.InteractionAnswer{
							{QuestionID: "text", Text: "whole project"}, {QuestionID: "choice", Values: []string{"a"}},
						}}))
					}
				}
				if res, err := run.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted || interactions != 1 || failures != 1 {
					t.Fatalf("res=%#v i=%d f=%d err=%v", res, interactions, failures, err)
				}
			})
		}
	})
}
