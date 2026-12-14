package goal_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alfredxw/denova/agent"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

type fixedGoalModelOptionMiddleware struct{ agentmiddleware.BaseMiddleware }

func (*fixedGoalModelOptionMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, _ *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	call.Options = append(call.Options,
		agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "lookup", Desc: "Lookup evidence"}}),
		agentmodel.WithMaxTokens(777),
		agentmodel.WithSessionKey("goal-cache-session"),
	)
	return ctx, call, nil
}

func newGoalSession(t *testing.T, name string, model agentmodel.BaseChatModel, manager agentgoal.GoalManager, mws ...agentmiddleware.Middleware) (*agent.Agent, *agent.Session) {
	t.Helper()
	owner := testkit.Must(agent.New(t.Context(), agent.Definition{Model: model, Goal: manager, Middlewares: mws}))(t)
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	return owner, testkit.Must(owner.Session(t.Context(), agentsession.Named(name)))(t)
}

func runGoal(t *testing.T, s *agent.Session, obj, text string) agentgoal.GoalState {
	t.Helper()
	created := testkit.Must(s.UpdateGoal(t.Context(), agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: obj}))(t)
	run := testkit.Must(s.Run(t.Context(), agent.Text(text)))(t)
	if res, err := run.Wait(t.Context()); err != nil || res.Status != agentschema.ResultCompleted {
		t.Fatalf("res=%#v err=%v", res, err)
	}
	return created
}

func TestStandardGoalEvaluatorLifecycle(t *testing.T) {
	t.Run("forks_exact_final_request_and_completes", func(t *testing.T) {
		now := time.Date(2026, time.August, 10, 10, 0, 0, 0, time.UTC)
		var streamFlags []bool
		model := testkit.NewScriptedModel(
			testkit.ModelStep{StreamFn: func(_ context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
				streamFlags = append(streamFlags, true)
				return agentstream.StreamReaderFromArray([]*agentschema.Message{agentschema.AssistantMessage("实现和验证都已完成。", nil)}), nil
			}},
			testkit.ModelStep{GenerateFn: func(_ context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
				streamFlags = append(streamFlags, false)
				return agentschema.AssistantMessage(`{"verdict":"complete","reason":"目标已经完整实现并通过验证。","next_instruction":""}`, nil), nil
			}},
		)
		_, s := newGoalSession(t, "goal-complete", model, agentgoal.Standard(agentgoal.WithClock(func() time.Time { return now })),
			agentmiddleware.IdentifyMiddleware(&fixedGoalModelOptionMiddleware{}, agentschema.CapabilityIdentity{Kind: "test.goal.options", Version: 1}))
		created := runGoal(t, s, "完整实现目标并验证结果", "开始执行")
		cur, ok, err := s.Goal(t.Context())
		if err != nil || !ok || cur.Status != agentgoal.GoalCompleted || cur.Revision != created.Revision+1 || cur.Report != "目标已经完整实现并通过验证。" {
			t.Fatalf("goal=%#v ok=%t err=%v", cur, ok, err)
		}
		calls := model.Calls()
		if len(calls) != 2 || !streamFlags[0] || streamFlags[1] {
			t.Fatalf("calls=%d streams=%v", len(calls), streamFlags)
		}
		p, e := calls[0], calls[1]
		if p.Options.MaxTokens == nil || *p.Options.MaxTokens != 777 || len(p.Options.Tools) != 1 ||
			e.Options.MaxTokens == nil || *e.Options.MaxTokens != 512 || !reflect.DeepEqual(e.Options.Tools, p.Options.Tools) ||
			e.Options.SessionKey != p.Options.SessionKey || e.Options.CachePrefixMessages != p.Options.CachePrefixMessages {
			t.Fatalf("options mismatch: primary=%#v eval=%#v", p.Options, e.Options)
		}
		if len(e.Messages) != len(p.Messages)+2 || !reflect.DeepEqual(e.Messages[:len(p.Messages)], p.Messages) {
			t.Fatal("evaluator did not preserve exact primary request prefix")
		}
		prompt := e.Messages[len(e.Messages)-1]
		if e.Messages[len(e.Messages)-2].Content != "实现和验证都已完成。" || !strings.Contains(prompt.Content, "same language as the active objective") || strings.Contains(prompt.Content, "English") {
			t.Fatalf("unexpected evaluator tail: %#v", e.Messages[len(e.Messages)-2:])
		}
	})

	t.Run("continues_until_complete_without_leaking_evaluator_prompt", func(t *testing.T) {
		model := testkit.NewScriptedModel(
			testkit.TextStep("第一步已经完成。"),
			testkit.TextStep(`{"verdict":"continue","reason":"仍有工作。","next_instruction":"完成剩余实现并运行验证。"}`),
			testkit.TextStep("剩余实现和验证已经完成。"),
			testkit.TextStep(`{"verdict":"complete","reason":"全部要求均已验证。","next_instruction":""}`),
		)
		_, s := newGoalSession(t, "goal-continue", model, agentgoal.Standard())
		created := runGoal(t, s, "完成全部实现和验证", "先完成第一步")
		cur, ok, err := s.Goal(t.Context())
		if err != nil || !ok || cur.Status != agentgoal.GoalCompleted || cur.Revision != created.Revision+1 {
			t.Fatalf("goal=%#v ok=%t err=%v", cur, ok, err)
		}
		calls := model.Calls()
		if len(calls) != 4 {
			t.Fatalf("calls=%d, want 4", len(calls))
		}
		evalPrompt := calls[1].Messages[len(calls[1].Messages)-1].Content
		hasCont, leaked := false, false
		for _, m := range calls[2].Messages {
			if strings.Contains(m.Content, "完成剩余实现并运行验证。") {
				hasCont = true
			}
			if strings.Contains(m.Content, evalPrompt) {
				leaked = true
			}
		}
		if !hasCont || leaked {
			t.Fatalf("continuation=%t leaked=%t", hasCont, leaked)
		}
	})

	t.Run("blocks_and_persists_localized_reason", func(t *testing.T) {
		model := testkit.NewScriptedModel(
			testkit.TextStep("需要外部密钥。"),
			testkit.TextStep(`{"verdict":"blocked","reason":"缺少完成目标所必需的外部密钥。","next_instruction":""}`),
		)
		_, s := newGoalSession(t, "goal-blocked", model, agentgoal.Standard())
		created := runGoal(t, s, "使用外部密钥完成部署", "继续部署")
		if cur, ok, err := s.Goal(t.Context()); err != nil || !ok || cur.Status != agentgoal.GoalBlocked || cur.Revision != created.Revision+1 || cur.Report != "缺少完成目标所必需的外部密钥。" {
			t.Fatalf("goal=%#v ok=%t err=%v", cur, ok, err)
		}
	})

	t.Run("evaluator_failure_stops_without_false_completion", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			eval *agentschema.Message
		}{
			{"malformed", agentschema.AssistantMessage("not-json", nil)},
			{"tool_call", agentschema.AssistantMessage(`{"verdict":"complete","reason":"invalid"}`, []agentschema.ToolCall{{ID: "d", Type: "function", Function: agentschema.FunctionCall{Name: "unexpected", Arguments: `{}`}}})},
		} {
			t.Run(tc.name, func(t *testing.T) {
				model := testkit.NewScriptedModel(testkit.TextStep("主回合仍应正常完成。"), testkit.ModelStep{Message: tc.eval})
				_, s := newGoalSession(t, "goal-fail-"+tc.name, model, agentgoal.Standard())
				obsCtx, cancelObs := context.WithCancel(t.Context())
				obs := testkit.Must(s.Observe(obsCtx, 0))(t)
				created := runGoal(t, s, "不能被误判完成", "执行一次")
				if cur, ok, err := s.Goal(t.Context()); err != nil || !ok || cur.Status != agentgoal.GoalActive || cur.Revision != created.Revision || len(model.Calls()) != 2 {
					t.Fatalf("goal=%#v calls=%d err=%v", cur, len(model.Calls()), err)
				}
				cancelObs()
				var failure *agentevent.GoalEvaluationFailed
				for ev := range obs.Events {
					if p, ok := ev.Payload.(agentevent.GoalEvaluationFailed); ok {
						cp := p
						failure = &cp
					}
				}
				if failure == nil || failure.GoalID != created.ID || failure.GoalRevision != created.Revision || failure.Code != "agent_runtime.goal_evaluation_failed" || strings.TrimSpace(failure.Detail) == "" {
					t.Fatalf("failure event=%#v", failure)
				}
			})
		}
	})

	t.Run("discards_stale_evaluation", func(t *testing.T) {
		var s *agent.Session
		model := testkit.NewScriptedModel(
			testkit.TextStep("旧目标似乎已经完成。"),
			testkit.ModelStep{GenerateFn: func(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
				cur, _, _ := s.Goal(ctx)
				if _, err := s.UpdateGoal(ctx, agentschema.GoalMutation{Kind: agentschema.GoalPause, ExpectedID: cur.ID, ExpectedRevision: cur.Revision}); err != nil {
					return nil, err
				}
				return agentschema.AssistantMessage(`{"verdict":"complete","reason":"旧快照。","next_instruction":""}`, nil), nil
			}},
		)
		_, s = newGoalSession(t, "goal-stale", model, agentgoal.Standard())
		created := runGoal(t, s, "在评估期间可能被暂停", "执行旧快照")
		if cur, ok, err := s.Goal(t.Context()); err != nil || !ok || cur.Status != agentgoal.GoalPaused || cur.Revision != created.Revision+1 {
			t.Fatalf("stale evaluator overwrote goal=%#v err=%v", cur, err)
		}
	})
}

func TestStandardGoalStateMachineAndPreparation(t *testing.T) {
	now := time.Date(2026, time.August, 10, 10, 0, 0, 0, time.UTC)
	mgr := agentgoal.Standard(agentgoal.WithClock(func() time.Time { return now }))
	created := testkit.Must(mgr.Apply(t.Context(), agentgoal.GoalApplyRequest{Mutation: agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "ship", MutationID: "m1"}}))(t)
	if rep, err := mgr.Apply(t.Context(), agentgoal.GoalApplyRequest{Present: true, Current: created, Mutation: agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "ignored", MutationID: "m1"}}); err != nil || !reflect.DeepEqual(rep, created) {
		t.Fatalf("idempotent replay=%#v err=%v", rep, err)
	}
	if _, err := mgr.Apply(t.Context(), agentgoal.GoalApplyRequest{Present: true, Current: created, Mutation: agentschema.GoalMutation{Kind: agentschema.GoalPause, ExpectedRevision: created.Revision + 1, MutationID: "m2"}}); !errors.Is(err, agentgoal.ErrRevisionConflict) {
		t.Fatalf("stale err=%v", err)
	}

	_, s := newGoalSession(t, "goal-sm", testkit.NewScriptedModel(), agentgoal.Standard())
	apply := func(m agentschema.GoalMutation) agentgoal.GoalState { return testkit.Must(s.UpdateGoal(t.Context(), m))(t) }
	st := apply(agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "first"})
	st = apply(agentschema.GoalMutation{Kind: agentschema.GoalPause, ExpectedID: st.ID, ExpectedRevision: st.Revision})
	st = apply(agentschema.GoalMutation{Kind: agentschema.GoalResume, ExpectedID: st.ID, ExpectedRevision: st.Revision})
	st = apply(agentschema.GoalMutation{Kind: agentschema.GoalComplete, ExpectedID: st.ID, ExpectedRevision: st.Revision})
	st = apply(agentschema.GoalMutation{Kind: agentschema.GoalClear, ExpectedID: st.ID, ExpectedRevision: st.Revision})
	st = apply(agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "second"})
	st = apply(agentschema.GoalMutation{Kind: agentschema.GoalBlock, ExpectedID: st.ID, ExpectedRevision: st.Revision})
	if st.Status != agentgoal.GoalBlocked || st.Objective != "second" {
		t.Fatalf("final=%#v", st)
	}

	for _, tc := range []struct {
		present bool
		status  agentgoal.GoalStatus
	}{{false, ""}, {true, agentgoal.GoalPaused}, {true, agentgoal.GoalCompleted}} {
		if p, err := mgr.Prepare(t.Context(), agentgoal.GoalPrepareRequest{Present: tc.present, State: agentgoal.GoalState{Status: tc.status}}); err != nil || len(p.Tools) != 0 || len(p.Context) != 0 || p.ReservedTokens != 0 {
			t.Fatalf("inactive=%#v err=%v", p, err)
		}
	}
	p, err := mgr.Prepare(t.Context(), agentgoal.GoalPrepareRequest{Present: true, State: agentgoal.GoalState{ID: `goal-<unsafe>`, Objective: `Ship <complete> & "verified"`, Status: agentgoal.GoalActive, Revision: 7}})
	if err != nil || len(p.Tools) != 0 || len(p.Context) != 1 || p.ReservedTokens < 512 {
		t.Fatalf("active=%#v err=%v", p, err)
	}
	for _, want := range []string{`goal-&lt;unsafe&gt;`, `Ship &lt;complete&gt; &amp; &#34;verified&#34;`, "entire objective", "intermediate milestone", "user input or an external state change", "evaluated by the runtime"} {
		if !strings.Contains(p.Context[0].Content, want) {
			t.Fatalf("missing %q in %s", want, p.Context[0].Content)
		}
	}
	if strings.Contains(p.Context[0].Content, `Ship <complete>`) {
		t.Fatal("objective was not escaped")
	}
}
