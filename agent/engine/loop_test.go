package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentretry "github.com/alfredxw/denova/agent/internal/retry"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type recordedLoopRun struct {
	mu           sync.Mutex
	deltas       strings.Builder
	thinking     strings.Builder
	assistants   []*agentschema.Message
	toolMessages []recordedToolMsg
	toolEvents   []toolExecutionEvent
	retries      []agentevent.ModelRetry
	nested       []agentevent.NestedEvent
	toolInputs   []agentevent.ToolInputStarted
	batches      []toolBatchPhase
	ordinals     []int
	err          error
}

type recordedToolMsg struct {
	msg            *agentschema.Message
	executionID    string
	providerCallID string
}

func runTestLoop(
	t *testing.T, ctx context.Context, cfg loopConfig, input *loopInput, cancel *cancelControl, extra func(*loopObserver, *recordedLoopRun),
) *recordedLoopRun {
	t.Helper()
	loop := testkit.Must(newModelToolLoop(ctx, cfg))(t)
	rec := &recordedLoopRun{}
	locked := func(fn func()) error { rec.mu.Lock(); fn(); rec.mu.Unlock(); return nil }
	obs := &loopObserver{
		onModelAttempt:     func(o int) error { return locked(func() { rec.ordinals = append(rec.ordinals, o) }) },
		onToolInputStarted: func(ev agentevent.ToolInputStarted) error { return locked(func() { rec.toolInputs = append(rec.toolInputs, ev) }) },
		onAssistantMessage: func(m *agentschema.Message, _ int, _ bool) error { return locked(func() { rec.assistants = append(rec.assistants, m.Clone()) }) },
		onToolMessage:      func(m *agentschema.Message, eid, pid string) error { return locked(func() { rec.toolMessages = append(rec.toolMessages, recordedToolMsg{m.Clone(), eid, pid}) }) },
		onToolExecution:    func(ev *toolExecutionEvent) error { return locked(func() { rec.toolEvents = append(rec.toolEvents, *ev) }) },
		onModelRetry:       func(r agentevent.ModelRetry) error { return locked(func() { rec.retries = append(rec.retries, r) }) },
		onNestedEvent:      func(ev agentevent.NestedEvent) error { return locked(func() { rec.nested = append(rec.nested, ev) }) },
		onToolBatch:        func(p toolBatchPhase, _ []*agentschema.Message) error { return locked(func() { rec.batches = append(rec.batches, p) }) },
		onAssistantDelta: func(_ int, d string, thinking bool) error {
			return locked(func() {
				if thinking {
					rec.thinking.WriteString(d)
				} else {
					rec.deltas.WriteString(d)
				}
			})
		},
	}
	if extra != nil {
		extra(obs, rec)
	}
	if input == nil {
		input = &loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("go")}}
	}
	rec.err = loop.run(ctx, input, cancel, obs)
	return rec
}

func runTestLoopAsync(
	t *testing.T, ctx context.Context, cfg loopConfig, input *loopInput, cancel *cancelControl, extra func(*loopObserver, *recordedLoopRun),
) <-chan *recordedLoopRun {
	t.Helper()
	done := make(chan *recordedLoopRun, 1)
	go func() { done <- runTestLoop(t, ctx, cfg, input, cancel, extra) }()
	return done
}

func testToolDefinition(tool agenttool.Tool) agenttool.ToolDefinition {
	return agenttool.ToolDefinition{Tool: tool, Descriptor: agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead,
		MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
		Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred,
		Steering:        agenttool.SteeringFinishCurrent, MaxResultBytes: 1 << 20,
	}}
}

func retryEveryTestError(context.Context, agentretry.RetryContext) agentretry.RetryDecision {
	return agentretry.RetryDecision{Action: agentretry.RetryAgain, Reason: "test_transient"}
}

type panicBeforeAgentMiddleware struct{ agentmiddleware.BaseMiddleware }

func (*panicBeforeAgentMiddleware) BeforeAgent(context.Context, *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
	panic("before agent panic")
}

func TestNativeLoopReportsRecoveredRunPanic(t *testing.T) {
	model := testkit.NewScriptedModel(testkit.TextStep("unused"))
	rec := runTestLoop(t, t.Context(), loopConfig{
		Name: "panic", Model: model, Middlewares: []agentmiddleware.Middleware{&panicBeforeAgentMiddleware{}},
	}, nil, nil, nil)
	var panicErr *agentasync.PanicError
	if !errors.As(rec.err, &panicErr) || panicErr.Value != "before agent panic" {
		t.Fatalf("err = %#v", rec.err)
	}
}

func TestNativeLoopSingleStreamingTurn(t *testing.T) {
	model := testkit.NewScriptedModel(testkit.ChunksStep(
		&agentschema.Message{Role: agentschema.Assistant, Content: "hel", ReasoningContent: "rea"},
		&agentschema.Message{Content: "lo", ReasoningContent: "son"},
		&agentschema.Message{ResponseMeta: &agentschema.ResponseMeta{FinishReason: "stop", Usage: &agentschema.TokenUsage{TotalTokens: 9}}},
	))
	rec := runTestLoop(t, t.Context(), loopConfig{Name: "writer", Instruction: "be useful", Model: model},
		&loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("hi")}, EnableStreaming: true}, nil, nil)
	testkit.MustOK(t, rec.err)
	if rec.deltas.String() != "hello" || rec.thinking.String() != "reason" {
		t.Fatalf("deltas=%q thinking=%q", rec.deltas.String(), rec.thinking.String())
	}
	if len(rec.assistants) != 1 || rec.assistants[0].Content != "hello" || rec.assistants[0].ResponseMeta.Usage.TotalTokens != 9 {
		t.Fatalf("assistants=%#v", rec.assistants)
	}
	calls := model.Calls()
	if len(calls) != 1 || len(calls[0].Messages) != 2 || calls[0].Messages[0].Role != agentschema.System || calls[0].Messages[1].Role != agentschema.User {
		t.Fatalf("model input = %#v", calls)
	}
}

func TestNativeLoopMergesStreamingToolCalls(t *testing.T) {
	zero, one := 0, 1
	model := testkit.NewScriptedModel(
		testkit.ChunksStep(
			&agentschema.Message{Role: agentschema.Assistant, ToolCalls: []agentschema.ToolCall{
				{Index: &one, ID: "b", Type: "function", Function: agentschema.FunctionCall{Name: "beta", Arguments: `{"value":`}},
				{Index: &zero, ID: "a", Type: "function", Function: agentschema.FunctionCall{Name: "alpha", Arguments: `{"value":`}},
			}},
			&agentschema.Message{ToolCalls: []agentschema.ToolCall{
				{Index: &zero, Function: agentschema.FunctionCall{Arguments: `1}`}},
				{Index: &one, Function: agentschema.FunctionCall{Arguments: `2}`}},
			}},
			&agentschema.Message{ResponseMeta: &agentschema.ResponseMeta{FinishReason: "tool_calls"}},
		),
		testkit.ChunksStep(
			&agentschema.Message{Role: agentschema.Assistant, Content: "done"},
			&agentschema.Message{ResponseMeta: &agentschema.ResponseMeta{FinishReason: "stop"}},
		),
	)
	var mu sync.Mutex
	args := map[string]string{}
	makeTool := func(name string) agenttool.ToolDefinition {
		return testkit.ReadOnlyTool(name, func(_ context.Context, raw string) (string, error) {
			mu.Lock()
			args[name] = raw
			mu.Unlock()
			return name, nil
		})
	}
	rec := runTestLoop(t, t.Context(), loopConfig{
		Name: "stream-tools", Model: model, Tools: []agenttool.ToolDefinition{makeTool("alpha"), makeTool("beta")},
	}, &loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("go")}, EnableStreaming: true}, nil, nil)
	testkit.MustOK(t, rec.err)
	if len(rec.toolMessages) != 2 || rec.toolMessages[0].msg.ToolName != "alpha" || rec.toolMessages[1].msg.ToolName != "beta" {
		t.Fatalf("tool messages = %#v", rec.toolMessages)
	}
	if args["alpha"] != `{"value":1}` || args["beta"] != `{"value":2}` {
		t.Fatalf("merged args = %#v", args)
	}
}

func TestNativeLoopCancellationModes(t *testing.T) {
	t.Run("immediate cancel interrupts blocking stream", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		defer close(release)
		model := testkit.NewHandlerModel(func(ctx context.Context, _ int, _ []*agentschema.Message, _ ...agentmodel.ModelOption) testkit.ModelStep {
			return testkit.ModelStep{StreamFn: func(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
				close(started)
				<-release
				return agentstream.StreamReaderFromArray([]*agentschema.Message{agentschema.AssistantMessage("late", nil)}), nil
			}}
		})
		ctrl := newLoopCancellation()
		done := runTestLoopAsync(t, t.Context(), loopConfig{Name: "block", Model: model},
			&loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("go")}, EnableStreaming: true}, ctrl, nil)
		<-started
		if !ctrl.request(cancelImmediately, 0) {
			t.Fatal("cancel did not contribute")
		}
		select {
		case rec := <-done:
			var cancelErr *cancelError
			if !errors.As(rec.err, &cancelErr) || cancelErr.Info.Mode != cancelImmediately || ctrl.wait() != nil {
				t.Fatalf("err=%#v wait=%v", rec.err, ctrl.wait())
			}
		case <-time.After(time.Second):
			t.Fatal("immediate cancel timed out waiting for blocking model")
		}
	})

	t.Run("immediate cancel escalates pending safe-point", func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		model := testkit.NewHandlerModel(func(context.Context, int, []*agentschema.Message, ...agentmodel.ModelOption) testkit.ModelStep {
			return testkit.ModelStep{StreamFn: func(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
				close(started)
				<-release
				return nil, nil
			}}
		})
		ctrl := newLoopCancellation()
		done := runTestLoopAsync(t, t.Context(), loopConfig{Name: "esc", Model: model},
			&loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("go")}, EnableStreaming: true}, ctrl, nil)
		<-started
		if !ctrl.request(cancelAfterModel|cancelAfterTools, 0) || !ctrl.request(cancelImmediately, 0) {
			t.Fatal("cancel did not contribute")
		}
		var cancelErr *cancelError
		if err := (<-done).err; !errors.As(err, &cancelErr) || cancelErr.Info.Mode != cancelImmediately || ctrl.wait() != nil {
			t.Fatalf("err=%#v wait=%v", err, ctrl.wait())
		}
	})

	t.Run("cancel timeout escalates only when configured", func(t *testing.T) {
		started := make(chan struct{})
		model := testkit.NewHandlerModel(func(ctx context.Context, _ int, _ []*agentschema.Message, _ ...agentmodel.ModelOption) testkit.ModelStep {
			return testkit.ModelStep{GenerateFn: func(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
				close(started)
				<-ctx.Done()
				return nil, ctx.Err()
			}}
		})
		ctrl := newLoopCancellation()
		done := runTestLoopAsync(t, t.Context(), loopConfig{Name: "timeout", Model: model}, nil, ctrl, nil)
		<-started
		if !ctrl.request(cancelAfterTools, 5*time.Millisecond) {
			t.Fatal("cancel did not contribute")
		}
		var cancelErr *cancelError
		if err := (<-done).err; !errors.As(err, &cancelErr) || !cancelErr.Info.Escalated || !cancelErr.Info.Timeout || cancelErr.Info.Mode != cancelAfterTools || !errors.Is(ctrl.wait(), errCancelTimeout) {
			t.Fatalf("err=%#v wait=%v", err, ctrl.wait())
		}
	})

	t.Run("cancel after model skips tools", func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var toolCalls atomic.Int32
		model := testkit.NewHandlerModel(func(context.Context, int, []*agentschema.Message, ...agentmodel.ModelOption) testkit.ModelStep {
			return testkit.ModelStep{GenerateFn: func(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentschema.Message, error) {
				close(started)
				<-release
				return agentschema.AssistantMessage("", []agentschema.ToolCall{testkit.MakeToolCall("1", "never", "{}")}), nil
			}}
		})
		ctrl := newLoopCancellation()
		done := runTestLoopAsync(t, t.Context(), loopConfig{
			Name: "after-model", Model: model,
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("never", func(context.Context, string) (string, error) {
				toolCalls.Add(1)
				return "", nil
			})},
		}, nil, ctrl, nil)
		<-started
		ctrl.request(cancelAfterModel, 0)
		close(release)
		var cancelErr *cancelError
		if err := (<-done).err; !errors.As(err, &cancelErr) || cancelErr.Info.Mode != cancelAfterModel || toolCalls.Load() != 0 || ctrl.wait() != nil {
			t.Fatalf("err=%#v toolCalls=%d wait=%v", err, toolCalls.Load(), ctrl.wait())
		}
	})

	t.Run("cancel after completion does not contribute", func(t *testing.T) {
		ctrl := newLoopCancellation()
		testkit.MustOK(t, runTestLoop(t, t.Context(), loopConfig{Name: "done", Model: testkit.NewScriptedModel(testkit.TextStep("done"))}, nil, ctrl, nil).err)
		if ctrl.request(cancelImmediately, 0) || !errors.Is(ctrl.wait(), errExecutionEnded) {
			t.Fatalf("wait=%v", ctrl.wait())
		}
	})

	t.Run("external context cancel terminates loop", func(t *testing.T) {
		started := make(chan struct{})
		model := testkit.NewHandlerModel(func(context.Context, int, []*agentschema.Message, ...agentmodel.ModelOption) testkit.ModelStep {
			return testkit.ModelStep{StreamFn: func(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
				close(started)
				return agentstream.StreamReaderWithConvert(agentstream.StreamReaderFromArray([]bool{true}), func(bool) (*agentschema.Message, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				}), nil
			}}
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := runTestLoopAsync(t, ctx, loopConfig{Name: "ctx", Model: model},
			&loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("go")}, EnableStreaming: true}, nil, nil)
		<-started
		cancel()
		if err := (<-done).err; !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
}

type retryNormalizationMiddleware struct {
	agentmiddleware.BaseMiddleware
	mu       sync.Mutex
	attempts []int
}

func (m *retryNormalizationMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, mc *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	m.mu.Lock()
	m.attempts = append(m.attempts, mc.Attempt)
	m.mu.Unlock()
	next := *call
	roundTrip, err := json.Marshal(agentschema.CloneMessages(call.Messages))
	if err != nil {
		return ctx, call, err
	}
	if err := json.Unmarshal(roundTrip, &next.Messages); err != nil {
		return ctx, call, err
	}
	for _, msg := range next.Messages {
		if msg != nil {
			msg.Content = strings.ReplaceAll(msg.Content, "BROKEN_RETRY_FEEDBACK", "NORMALIZED_RETRY_FEEDBACK")
		}
	}
	return ctx, &next, nil
}

func (*retryNormalizationMiddleware) ReviewModelOutput(_ context.Context, output agentmodel.ModelOutput) (agentmodel.ModelOutputReview, error) {
	if output.Message.Content != "reject me" {
		return agentmodel.ModelOutputReview{Action: agentretry.ModelOutputAccept}, nil
	}
	return agentmodel.ModelOutputReview{
		Action: agentretry.ModelOutputRepair, Reason: "invalid_output",
		Feedback: []agentschema.ContextFragment{{
			Source: "test_review", Purpose: "repair_invalid_output", Content: "BROKEN_RETRY_FEEDBACK", HardLimit: 128,
		}},
	}, nil
}

func messagesContainContent(messages []*agentschema.Message, content string) bool {
	for _, msg := range messages {
		if msg != nil && strings.Contains(msg.Content, content) {
			return true
		}
	}
	return false
}

func TestRetryReentersCompleteModelSeamAndKeepsFeedbackEphemeral(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%t", streaming), func(t *testing.T) {
			identity := agentschema.CapabilityIdentity{Kind: "test.retry-model", Version: 1}
			replies := []*agentschema.Message{
				agentschema.AssistantMessage("reject me", nil),
				agentschema.AssistantMessage("", []agentschema.ToolCall{testkit.MakeToolCall("retry-tool", "echo", "{}")}),
				agentschema.AssistantMessage("done", nil),
			}
			model := testkit.NewHandlerModel(func(_ context.Context, idx int, input []*agentschema.Message, opts ...agentmodel.ModelOption) testkit.ModelStep {
				msg := replies[idx].Clone()
				msg.ResponseMeta = &agentschema.ResponseMeta{
					Usage:         &agentschema.TokenUsage{PromptTokens: agentmodel.EstimateRequestTextTokens(input, agentmodel.GetCommonOptions(nil, opts...).Tools)},
					InputEstimate: &agentschema.ModelInputEstimate{Tokens: 1, Model: agentschema.CapabilityIdentity{Kind: "wrong", Version: 1}},
				}
				if streaming {
					body := msg.Clone()
					body.ResponseMeta = nil
					return testkit.ChunksStep(body, &agentschema.Message{ResponseMeta: msg.ResponseMeta})
				}
				return testkit.ModelStep{Message: msg}
			})
			mw := &retryNormalizationMiddleware{}
			gateCalls, restarted := 0, false
			ctx := agentmodel.ContextWithSessionKey(t.Context(), "stable-cache-key")
			rec := runTestLoop(t, ctx, loopConfig{
				Name: "retry-seam", Model: model, ModelIdentity: identity,
				Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("echo", func(context.Context, string) (string, error) { return "echoed", nil })},
				Middlewares: []agentmiddleware.Middleware{mw}, ModelMaxAttempts: 2,
				modelCallGate: func(_ context.Context, call *modelCall, mc *modelStepContext) (*preparedModelCall, error) {
					gateCalls++
					if mc.Attempt == 1 && !restarted {
						if !messagesContainContent(call.Messages, "NORMALIZED_RETRY_FEEDBACK") {
							return nil, errors.New("retry maintenance ran before normalization")
						}
						restarted = true
						return mc.prepareCompaction([]*agentschema.Message{agentschema.UserMessage("COMPACTED_ACCEPTED_BASE")}, 0)
					}
					return nil, nil
				},
			}, &loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("source")}, EnableStreaming: streaming}, nil, nil)
			if rec.err != nil {
				t.Fatal(rec.err)
			}
			calls := model.Calls()
			if len(calls) != 3 {
				t.Fatalf("calls=%d want 3", len(calls))
			}
			if !messagesContainContent(calls[1].Messages, "COMPACTED_ACCEPTED_BASE") || !messagesContainContent(calls[1].Messages, "NORMALIZED_RETRY_FEEDBACK") {
				t.Fatalf("retry input=%#v", calls[1].Messages)
			}
			if messagesContainContent(calls[2].Messages, "RETRY_FEEDBACK") {
				t.Fatalf("feedback leaked into accepted transcript: %#v", calls[2].Messages)
			}
			if calls[1].Options.SessionKey != "stable-cache-key" || len(calls[1].Options.Tools) != 1 {
				t.Fatalf("options=%#v", calls[1].Options)
			}
			if fmt.Sprint(mw.attempts) != "[0 1 1 0]" || gateCalls != 3 || !restarted {
				t.Fatalf("attempts=%v gateCalls=%d restarted=%v", mw.attempts, gateCalls, restarted)
			}
			if len(rec.assistants) != 2 {
				t.Fatalf("published=%d want 2", len(rec.assistants))
			}
			for i, msg := range rec.assistants {
				want := agentmodel.EstimateRequestTextTokens(calls[i+1].Messages, calls[i+1].Options.Tools)
				if msg.ResponseMeta.InputEstimate == nil || msg.ResponseMeta.InputEstimate.Model != identity || msg.ResponseMeta.InputEstimate.Tokens != want {
					t.Fatalf("response %d estimate mismatch: %+v want %d", i, msg.ResponseMeta, want)
				}
			}
		})
	}
}

func TestNativeLoopRetriesAndStreamFailureEdges(t *testing.T) {
	t.Run("retries stream error before first chunk and keeps tool identity aligned", func(t *testing.T) {
		model := testkit.NewScriptedModel(
			testkit.ModelStep{StreamErr: errors.New("before first chunk")},
			testkit.ToolCallStep(testkit.MakeToolCall("reused", "echo", "{}")),
			testkit.TextStep("recovered"),
		)
		rec := runTestLoop(t, t.Context(), loopConfig{
			Name: "retry-id", Model: model,
			Tools:            []agenttool.ToolDefinition{testkit.ReadOnlyTool("echo", func(context.Context, string) (string, error) { return "ok", nil })},
			ModelMaxAttempts: 2, Retry: &agentretry.RetryConfig{Decide: retryEveryTestError},
		}, &loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("go")}, EnableStreaming: true}, nil, nil)
		if rec.err != nil || len(rec.retries) != 1 || model.CallCount() != 3 {
			t.Fatalf("err=%v retries=%d calls=%d", rec.err, len(rec.retries), model.CallCount())
		}
		if len(rec.toolInputs) != 1 || len(rec.toolMessages) != 1 || rec.toolInputs[0].CallID != rec.toolMessages[0].executionID {
			t.Fatalf("tool identity diverged: input=%+v msg=%+v", rec.toolInputs, rec.toolMessages)
		}
	})

	t.Run("rejects empty stream", func(t *testing.T) {
		rec := runTestLoop(t, t.Context(), loopConfig{
			Name: "empty", Model: testkit.NewScriptedModel(testkit.ModelStep{}),
		}, &loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("go")}, EnableStreaming: true}, nil, nil)
		if rec.err == nil || !strings.Contains(rec.err.Error(), "ended before first message chunk") {
			t.Fatalf("err=%v", rec.err)
		}
	})

	t.Run("bounds retries after partial publication without executing unaccepted tools", func(t *testing.T) {
		streamErr := errors.New("connection lost")
		var toolCalls atomic.Int32
		partial := agentschema.AssistantMessage("partial", []agentschema.ToolCall{testkit.MakeToolCall("u", "echo", "{}")})
		model := testkit.NewScriptedModel(
			testkit.ModelStep{Chunks: []*agentschema.Message{partial}, StreamErr: streamErr},
			testkit.ModelStep{Chunks: []*agentschema.Message{partial}, StreamErr: streamErr},
			testkit.ModelStep{Chunks: []*agentschema.Message{partial}, StreamErr: streamErr},
		)
		rec := runTestLoop(t, t.Context(), loopConfig{
			Name: "partial", Model: model,
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("echo", func(context.Context, string) (string, error) {
				toolCalls.Add(1)
				return "", nil
			})},
			ModelMaxAttempts: 3, Retry: &agentretry.RetryConfig{Decide: retryEveryTestError},
		}, &loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("go")}, EnableStreaming: true}, nil, nil)
		if !errors.Is(rec.err, streamErr) || len(rec.retries) != 2 || toolCalls.Load() != 0 || len(rec.ordinals) != 3 {
			t.Fatalf("err=%v retries=%d toolCalls=%d ordinals=%v", rec.err, len(rec.retries), toolCalls.Load(), rec.ordinals)
		}
	})

	t.Run("retry and output repair share budget", func(t *testing.T) {
		model := testkit.NewScriptedModel(testkit.ErrStep(errors.New("transient")), testkit.TextStep("reject me"))
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: model, ModelMaxAttempts: 2, Retry: &agentretry.RetryConfig{Decide: retryEveryTestError},
			Middlewares: []agentmiddleware.Middleware{&retryNormalizationMiddleware{}},
		}, nil, nil, nil)
		if rec.err == nil || !strings.Contains(rec.err.Error(), "after 2 attempts") || model.CallCount() != 2 {
			t.Fatalf("err=%v calls=%d", rec.err, model.CallCount())
		}
	})

	t.Run("retry backoff can be cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		model := testkit.NewScriptedModel(testkit.ModelStep{StreamErr: errors.New("lost")})
		rec := runTestLoop(t, ctx, loopConfig{
			Model: model, ModelMaxAttempts: 2,
			Retry: &agentretry.RetryConfig{Decide: func(context.Context, agentretry.RetryContext) agentretry.RetryDecision {
				return agentretry.RetryDecision{Action: agentretry.RetryAgain, Delay: time.Hour, Reason: "test_wait"}
			}},
		}, &loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("go")}, EnableStreaming: true}, nil, func(obs *loopObserver, _ *recordedLoopRun) {
			obs.onModelRetry = func(agentevent.ModelRetry) error { cancel(); return nil }
		})
		if rec.err == nil || model.CallCount() != 1 {
			t.Fatalf("err=%v calls=%d", rec.err, model.CallCount())
		}
	})

	t.Run("retry and nested event sink forwarding", func(t *testing.T) {
		model := testkit.NewScriptedModel(
			testkit.ErrStep(errors.New("transient")),
			testkit.ToolCallStep(testkit.MakeToolCall("child-call", "child", "{}")),
			testkit.TextStep("done"),
		)
		child := testkit.ReadOnlyTool("child", func(ctx context.Context, _ string) (string, error) {
			return "child-result", agentevent.ForwardNestedEvent(ctx, agentevent.NestedEvent{
				Source:    agentevent.EventSource{Name: "nested", Path: []string{"retry", "nested"}},
				SessionID: "nested-session",
				Child:     agentevent.Event{Cursor: 1, RunID: "nested-run", Payload: agentevent.ToolProgress{Delta: "progress"}},
			})
		})
		rec := runTestLoop(t, t.Context(), loopConfig{
			Name: "retry", Model: model, Tools: []agenttool.ToolDefinition{child},
			ModelMaxAttempts: 2, Retry: &agentretry.RetryConfig{Decide: retryEveryTestError},
		}, nil, nil, nil)
		if rec.err != nil || len(rec.nested) != 1 || rec.nested[0].Source.Name != "nested" || model.CallCount() != 3 {
			t.Fatalf("err=%v nested=%#v calls=%d", rec.err, rec.nested, model.CallCount())
		}
	})
}

type completionFeedbackMiddleware struct{ agentmiddleware.BaseMiddleware }

func (*completionFeedbackMiddleware) BeforeAgentCompletion(ctx context.Context, state *agentmiddleware.RunState) (context.Context, []agentschema.ContextFragment, error) {
	if state.Messages[len(state.Messages)-1].Content != "accepted prose" {
		return ctx, nil, nil
	}
	return ctx, []agentschema.ContextFragment{{Source: "test", Purpose: "finish work", Content: "Continue the accepted response", HardLimit: 1024}}, nil
}

func TestAcceptedResponseContinuationWaitsForCommitAndDoesNotUseRetry(t *testing.T) {
	commitFailure := errors.New("context commit failed")
	for _, commitErr := range []error{nil, commitFailure} {
		model := testkit.NewScriptedModel(testkit.TextStep("accepted prose"), testkit.TextStep("done"))
		commits := 0
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: model, ModelMaxAttempts: 1,
			Middlewares: []agentmiddleware.Middleware{&completionFeedbackMiddleware{}},
		}, &loopInput{Messages: []*agentschema.Message{agentschema.UserMessage("work")}}, nil, func(obs *loopObserver, _ *recordedLoopRun) {
			obs.onContinuation = func(msgs []*agentschema.Message) error {
				commits++
				if model.CallCount() != 1 || len(msgs) != 2 || msgs[0].Content != "accepted prose" || !agentschema.IsAgentContinuationMessage(msgs[1]) {
					t.Fatalf("bad continuation batch: calls=%d msgs=%#v", model.CallCount(), msgs)
				}
				return commitErr
			}
		})
		if commits != 1 || !errors.Is(rec.err, commitErr) {
			t.Fatalf("commits=%d err=%v want=%v", commits, rec.err, commitErr)
		}
		if commitErr != nil {
			if model.CallCount() != 1 {
				t.Fatal("uncommitted continuation reached provider")
			}
			continue
		}
		calls := model.Calls()
		if len(calls) != 2 || len(calls[1].Messages) != 3 || !agentschema.IsAgentContinuationMessage(calls[1].Messages[2]) {
			t.Fatalf("continuation order wrong: %#v", calls)
		}
	}
}
