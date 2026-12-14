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

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func readDesc(steering agenttool.SteeringPolicy) agenttool.ToolDescriptor {
	return agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead,
		MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
		Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: steering, MaxResultBytes: 4096,
	}
}

func writeDesc() agenttool.ToolDescriptor {
	return agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceWrite, Execution: agenttool.ToolExecutionWorkspaceExclusive,
		MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange,
		Recovery: agenttool.ToolRecoveryReconcilable, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultProtected, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 4096,
	}
}

func childDesc() agenttool.ToolDescriptor {
	return agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceOther, Execution: agenttool.ToolExecutionChild,
		MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
		Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 4096,
	}
}

func customRawTool(name string, desc agenttool.ToolDescriptor, fn func(context.Context, string) (agentschema.ToolResult, error)) agenttool.ToolDefinition {
	return agenttool.ToolDefinition{
		Tool: testkit.FuncTool{
			ToolInfo: &agentschema.ToolInfo{Name: name, Desc: name},
			RunFn: func(ctx context.Context, args string, _ ...agenttool.ToolOption) (agentschema.ToolResult, error) {
				return fn(ctx, args)
			},
		},
		Descriptor: desc,
	}
}

func recvStart(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(300 * time.Millisecond):
		t.Fatal("timed out waiting for tool start")
		return ""
	}
}

func assertNoStart(t *testing.T, ch <-chan string) {
	t.Helper()
	select {
	case s := <-ch:
		t.Fatalf("tool %q crossed scheduler barrier", s)
	case <-time.After(20 * time.Millisecond):
	}
}

func notifyOnToolFinished(name string, ch chan<- struct{}) func(*loopObserver, *recordedLoopRun) {
	return func(obs *loopObserver, _ *recordedLoopRun) {
		orig := obs.onToolExecution
		obs.onToolExecution = func(ev *toolExecutionEvent) error {
			if err := orig(ev); err != nil {
				return err
			}
			if ev.Phase == toolExecutionFinished && ev.ToolName == name {
				ch <- struct{}{}
			}
			return nil
		}
	}
}

func TestToolSchedulerParallelismBarriersAndOrdering(t *testing.T) {
	t.Run("parallelism normalization", func(t *testing.T) {
		model := testkit.NewScriptedModel(testkit.TextStep("done"))
		for _, tc := range []struct{ in, want int }{{0, 8}, {-1, 8}, {1, 1}, {65, 64}} {
			loop, err := newModelToolLoop(t.Context(), loopConfig{Model: model, ToolParallelism: tc.in})
			if err != nil || loop.toolParallelism != tc.want {
				t.Fatalf("in=%d got=%d want=%d err=%v", tc.in, loop.toolParallelism, tc.want, err)
			}
		}
	})

	t.Run("bounds parallel reads", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			par  int
			want int
		}{{"default", 0, defaultToolParallelism}, {"configured", 3, 3}} {
			t.Run(tc.name, func(t *testing.T) {
				const n = 12
				calls := make([]agentschema.ToolCall, n)
				for i := range calls {
					calls[i] = testkit.MakeToolCall(fmt.Sprintf("r-%02d", i), "read", "{}")
				}
				model := testkit.NewScriptedModel(testkit.ToolCallStep(calls...), testkit.TextStep("done"))
				starts, release := make(chan string, n), make(chan struct{})
				var active, peak atomic.Int32
				tool := testkit.ReadOnlyTool("read", func(context.Context, string) (string, error) {
					cur := active.Add(1)
					for prev := peak.Load(); cur > prev && !peak.CompareAndSwap(prev, cur); prev = peak.Load() {
					}
					starts <- "read"
					<-release
					active.Add(-1)
					return "ok", nil
				})
				done := runTestLoopAsync(t, t.Context(), loopConfig{Model: model, Tools: []agenttool.ToolDefinition{tool}, ToolParallelism: tc.par}, nil, nil, nil)
				for range tc.want {
					recvStart(t, starts)
				}
				assertNoStart(t, starts)
				close(release)
				rec := <-done
				if rec.err != nil || len(rec.toolMessages) != n || peak.Load() != int32(tc.want) {
					t.Fatalf("err=%v msgs=%d peak=%d want=%d", rec.err, len(rec.toolMessages), peak.Load(), tc.want)
				}
			})
		}
	})

	t.Run("enforces read, exclusive, and child barriers", func(t *testing.T) {
		names := []string{"r1", "r2", "w", "r3", "c", "r4"}
		calls := make([]agentschema.ToolCall, len(names))
		for i, n := range names {
			calls[i] = testkit.MakeToolCall(n+"-call", n, "{}")
		}
		starts := make(chan string, len(names))
		r12Rel, wRel, r3Rel, cRel, r4Rel := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		gate := func(name string, desc agenttool.ToolDescriptor, rel chan struct{}) agenttool.ToolDefinition {
			return customRawTool(name, desc, func(context.Context, string) (agentschema.ToolResult, error) {
				starts <- name
				<-rel
				return agentschema.TextToolResult(name), nil
			})
		}
		tools := []agenttool.ToolDefinition{
			gate("r1", readDesc(agenttool.SteeringFinishCurrent), r12Rel),
			gate("r2", readDesc(agenttool.SteeringFinishCurrent), r12Rel),
			gate("w", writeDesc(), wRel),
			gate("r3", readDesc(agenttool.SteeringFinishCurrent), r3Rel),
			gate("c", childDesc(), cRel),
			gate("r4", readDesc(agenttool.SteeringFinishCurrent), r4Rel),
		}
		done := runTestLoopAsync(t, t.Context(), loopConfig{
			Model: testkit.NewScriptedModel(testkit.ToolCallStep(calls...), testkit.TextStep("done")),
			Tools: tools,
		}, nil, nil, nil)
		first := map[string]bool{recvStart(t, starts): true, recvStart(t, starts): true}
		if !first["r1"] || !first["r2"] {
			t.Fatalf("first stage = %v", first)
		}
		for _, tc := range []struct {
			rel  chan struct{}
			next string
		}{{r12Rel, "w"}, {wRel, "r3"}, {r3Rel, "c"}, {cRel, "r4"}} {
			assertNoStart(t, starts)
			close(tc.rel)
			if got := recvStart(t, starts); got != tc.next {
				t.Fatalf("expected %s, got %s", tc.next, got)
			}
		}
		close(r4Rel)
		testkit.MustOK(t, (<-done).err)
	})

	t.Run("completion events follow completion order while transcript preserves source order", func(t *testing.T) {
		model := testkit.NewScriptedModel(
			testkit.ToolCallStep(testkit.MakeToolCall("slow-id", "slow", "{}"), testkit.MakeToolCall("fast-id", "fast", "{}")),
			testkit.TextStep("done"),
		)
		slowStarted, fastStarted := make(chan struct{}), make(chan struct{})
		slowRel, fastRel := make(chan struct{}), make(chan struct{})
		fastFinished := make(chan struct{}, 1)
		tools := []agenttool.ToolDefinition{
			customRawTool("slow", readDesc(agenttool.SteeringFinishCurrent), func(ctx context.Context, _ string) (agentschema.ToolResult, error) {
				if agentexecution.ToolCallID(ctx) != "slow-id" || agentexecution.ToolName(ctx) != "slow" {
					return agentschema.ToolResult{}, errors.New("missing tool context")
				}
				close(slowStarted)
				<-slowRel
				return agentschema.ToolResult{ModelContent: "model-slow", DisplayContent: "display-slow", Status: agentschema.ToolResultSuccess}, nil
			}),
			customRawTool("fast", readDesc(agenttool.SteeringFinishCurrent), func(context.Context, string) (agentschema.ToolResult, error) {
				close(fastStarted)
				<-fastRel
				return agentschema.ToolResult{ModelContent: "model-fast", DisplayContent: "display-fast", Status: agentschema.ToolResultSuccess}, nil
			}),
		}
		done := runTestLoopAsync(t, t.Context(), loopConfig{Model: model, Tools: tools}, nil, nil, notifyOnToolFinished("fast", fastFinished))
		<-slowStarted
		<-fastStarted
		close(fastRel)
		<-fastFinished
		close(slowRel)
		rec := <-done
		testkit.MustOK(t, rec.err)
		var finishedOrder []string
		for _, ev := range rec.toolEvents {
			if ev.Phase == toolExecutionFinished {
				finishedOrder = append(finishedOrder, ev.ToolName)
			}
		}
		if fmt.Sprint(finishedOrder) != "[fast slow]" {
			t.Fatalf("completion order = %v", finishedOrder)
		}
		if len(rec.toolMessages) != 2 || rec.toolMessages[0].msg.ToolName != "slow" || rec.toolMessages[1].msg.ToolName != "fast" {
			t.Fatalf("transcript order = %#v", rec.toolMessages)
		}
		second := model.Calls()[1].Messages
		if second[2].ToolName != "slow" || second[3].ToolName != "fast" {
			t.Fatalf("model transcript order = %#v", second)
		}
	})
}

func TestToolSteeringAndDurabilityBarriers(t *testing.T) {
	t.Run("steering skips stage tail and later stages", func(t *testing.T) {
		model := testkit.NewScriptedModel(testkit.ToolCallStep(
			testkit.MakeToolCall("1", "first", "{}"), testkit.MakeToolCall("2", "second", "{}"), testkit.MakeToolCall("3", "write", "{}"),
		))
		started, rel := make(chan struct{}), make(chan struct{})
		var ran atomic.Int32
		tools := []agenttool.ToolDefinition{
			customRawTool("first", readDesc(agenttool.SteeringFinishCurrent), func(context.Context, string) (agentschema.ToolResult, error) {
				ran.Add(1)
				close(started)
				<-rel
				return agentschema.TextToolResult("first"), nil
			}),
			customRawTool("second", readDesc(agenttool.SteeringFinishCurrent), func(context.Context, string) (agentschema.ToolResult, error) {
				ran.Add(1)
				return agentschema.TextToolResult("unexpected"), nil
			}),
			customRawTool("write", writeDesc(), func(context.Context, string) (agentschema.ToolResult, error) {
				ran.Add(1)
				return agentschema.TextToolResult("unexpected"), nil
			}),
		}
		ctrl := newLoopCancellation()
		done := runTestLoopAsync(t, t.Context(), loopConfig{Model: model, Tools: tools, ToolParallelism: 1}, nil, ctrl, nil)
		<-started
		ctrl.request(cancelAfterTools, 0)
		close(rel)
		rec := <-done
		var cancelErr *cancelError
		if !errors.As(rec.err, &cancelErr) || cancelErr.Info.Mode&cancelAfterTools == 0 || ran.Load() != 1 || len(rec.toolMessages) != 3 {
			t.Fatalf("err=%v ran=%d msgs=%d", rec.err, ran.Load(), len(rec.toolMessages))
		}
		if rec.toolMessages[1].msg.ToolResult.SyntheticReason != agentschema.ToolSyntheticSteeringBeforeStart ||
			rec.toolMessages[2].msg.ToolResult.SyntheticReason != agentschema.ToolSyntheticSteeringBeforeStart {
			t.Fatalf("skipped reasons = %#v", rec.toolMessages)
		}
		if ctrl.wait() != nil {
			t.Fatal("unexpected wait err")
		}
	})

	t.Run("steering interrupts only interruptible waits", func(t *testing.T) {
		model := testkit.NewScriptedModel(testkit.ToolCallStep(
			testkit.MakeToolCall("1", "wait", "{}"), testkit.MakeToolCall("2", "finish", "{}"), testkit.MakeToolCall("3", "write", "{}"),
		))
		starts, finishRel := make(chan string, 2), make(chan struct{})
		waitDone := make(chan struct{}, 1)
		var writeCalls atomic.Int32
		tools := []agenttool.ToolDefinition{
			customRawTool("wait", readDesc(agenttool.SteeringInterruptibleWait), func(ctx context.Context, _ string) (agentschema.ToolResult, error) {
				starts <- "wait"
				<-ctx.Done()
				return agentschema.ToolResult{}, ctx.Err()
			}),
			customRawTool("finish", readDesc(agenttool.SteeringFinishCurrent), func(context.Context, string) (agentschema.ToolResult, error) {
				starts <- "finish"
				<-finishRel
				return agentschema.TextToolResult("safe"), nil
			}),
			customRawTool("write", writeDesc(), func(context.Context, string) (agentschema.ToolResult, error) {
				writeCalls.Add(1)
				return agentschema.TextToolResult("unexpected"), nil
			}),
		}
		ctrl := newLoopCancellation()
		done := runTestLoopAsync(t, t.Context(), loopConfig{Model: model, Tools: tools}, nil, ctrl, notifyOnToolFinished("wait", waitDone))
		recvStart(t, starts)
		recvStart(t, starts)
		ctrl.request(cancelAfterTools, 0)
		<-waitDone
		if writeCalls.Load() != 0 {
			t.Fatal("exclusive stage crossed barrier")
		}
		close(finishRel)
		rec := <-done
		if len(rec.toolMessages) != 3 ||
			rec.toolMessages[0].msg.ToolResult.SyntheticReason != agentschema.ToolSyntheticSteeringInterrupted ||
			rec.toolMessages[1].msg.ToolResult.Status != agentschema.ToolResultSuccess ||
			rec.toolMessages[2].msg.ToolResult.SyntheticReason != agentschema.ToolSyntheticSteeringBeforeStart {
			t.Fatalf("results = %#v", rec.toolMessages)
		}
		_ = ctrl.wait()
	})

	t.Run("durability control error waits started stage and pairs unstarted calls", func(t *testing.T) {
		model := testkit.NewScriptedModel(testkit.ToolCallStep(
			testkit.MakeToolCall("1", "ctrl", "{}"), testkit.MakeToolCall("2", "side", "{}"), testkit.MakeToolCall("3", "later", "{}"),
		))
		starts, allowCtrl, sideRel := make(chan string, 2), make(chan struct{}), make(chan struct{})
		ctrlFinished := make(chan struct{}, 1)
		var laterCalls atomic.Int32
		tools := []agenttool.ToolDefinition{
			customRawTool("ctrl", readDesc(agenttool.SteeringFinishCurrent), func(context.Context, string) (agentschema.ToolResult, error) {
				starts <- "ctrl"
				<-allowCtrl
				return agentschema.ToolResult{}, agenttool.MarkToolControlError(errors.New("journal unavailable"))
			}),
			customRawTool("side", readDesc(agenttool.SteeringFinishCurrent), func(context.Context, string) (agentschema.ToolResult, error) {
				starts <- "side"
				<-sideRel
				return agentschema.TextToolResult("receipt"), nil
			}),
			customRawTool("later", writeDesc(), func(context.Context, string) (agentschema.ToolResult, error) {
				laterCalls.Add(1)
				return agentschema.TextToolResult("unexpected"), nil
			}),
		}
		done := runTestLoopAsync(t, t.Context(), loopConfig{Model: model, Tools: tools}, nil, nil, notifyOnToolFinished("ctrl", ctrlFinished))
		recvStart(t, starts)
		recvStart(t, starts)
		close(allowCtrl)
		<-ctrlFinished
		select {
		case <-done:
			t.Fatal("scheduler returned before started side effect completed")
		case <-time.After(20 * time.Millisecond):
		}
		close(sideRel)
		rec := <-done
		if !agenttool.IsToolControlError(rec.err) || laterCalls.Load() != 0 || len(rec.toolMessages) != 3 ||
			rec.toolMessages[1].msg.ToolResult.Status != agentschema.ToolResultSuccess ||
			rec.toolMessages[2].msg.ToolResult.SyntheticReason != agentschema.ToolSyntheticPolicyBlocked {
			t.Fatalf("err=%v later=%d msgs=%#v", rec.err, laterCalls.Load(), rec.toolMessages)
		}
	})
}

func TestToolFailuresValidationProgressAndBoundaries(t *testing.T) {
	t.Run("unknown, invalid, panic, and incomplete finish reasons become paired tool messages", func(t *testing.T) {
		typedTool := testkit.Must(agenttool.InferTool("typed", "", func(_ context.Context, in struct {
			Value int `json:"value"`
		}) (string, error) {
			return fmt.Sprintf("value=%d", in.Value), nil
		}))(t)
		cases := []struct {
			name, finish, wantContent string
			call                      agentschema.ToolCall
			wantReason                agentschema.ToolSyntheticReason
		}{
			{"unknown", "", "unknown tool", testkit.MakeToolCall("1", "missing", "{}"), agentschema.ToolSyntheticUnknownTool},
			{"invalid args", "", "invalid_arguments", testkit.MakeToolCall("1", "typed", `{"value":"bad"}`), agentschema.ToolSyntheticInvalidArguments},
			{"malformed args", "", `"received_arguments":"["`, testkit.MakeToolCall("1", "typed", `[`), agentschema.ToolSyntheticInvalidArguments},
			{"panic", "", "panic recovered: boom", testkit.MakeToolCall("1", "panic", "{}"), ""},
			{"length", "length", "was not executed", testkit.MakeToolCall("1", "never", `{`), agentschema.ToolSyntheticModelIncomplete},
			{"max_output_tokens", "max_output_tokens", "was not executed", testkit.MakeToolCall("1", "never", "{}"), agentschema.ToolSyntheticModelIncomplete},
			{"content_filter", "content_filter", "was not executed", testkit.MakeToolCall("1", "never", "{}"), agentschema.ToolSyntheticModelIncomplete},
			{"context_window", "model_context_window_exceeded", "was not executed", testkit.MakeToolCall("1", "never", "{}"), agentschema.ToolSyntheticModelIncomplete},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var neverRan atomic.Int32
				first := agentschema.AssistantMessage("", []agentschema.ToolCall{tc.call})
				first.ResponseMeta = &agentschema.ResponseMeta{FinishReason: tc.finish}
				rec := runTestLoop(t, t.Context(), loopConfig{
					Model: testkit.NewScriptedModel(testkit.ModelStep{Message: first}, testkit.TextStep("ok")),
					Tools: []agenttool.ToolDefinition{
						testToolDefinition(typedTool),
						testkit.ReadOnlyTool("panic", func(context.Context, string) (string, error) { panic("boom") }),
						testkit.ReadOnlyTool("never", func(context.Context, string) (string, error) { neverRan.Add(1); return "", nil }),
					},
				}, nil, nil, nil)
				if rec.err != nil || len(rec.toolMessages) != 1 || neverRan.Load() != 0 {
					t.Fatalf("err=%v msgs=%d never=%d", rec.err, len(rec.toolMessages), neverRan.Load())
				}
				msg := rec.toolMessages[0].msg
				if !strings.Contains(msg.Content, tc.wantContent) || msg.ToolResult.SyntheticReason != tc.wantReason {
					t.Fatalf("got content=%q reason=%q", msg.Content, msg.ToolResult.SyntheticReason)
				}
			})
		}
	})

	t.Run("repaired arguments persist canonical form and bracket canonical boundaries", func(t *testing.T) {
		var executed string
		model := testkit.NewScriptedModel(
			testkit.ToolCallStep(testkit.MakeToolCall("c1", "repairable", `{value: 'ready'}`)),
			testkit.TextStep("done"),
		)
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: model,
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("repairable", func(_ context.Context, args string) (string, error) {
				executed = args
				return "ok", nil
			})},
		}, nil, nil, nil)
		if rec.err != nil || executed != `{"value":"ready"}` || fmt.Sprint(rec.batches) != "[prepared completed]" {
			t.Fatalf("err=%v executed=%q batches=%v", rec.err, executed, rec.batches)
		}
		if got := model.Calls()[1].Messages[1].ToolCalls[0].Function.Arguments; got != executed {
			t.Fatalf("retained=%q want=%q", got, executed)
		}
	})

	t.Run("progress collector builds final content and bounds overflow", func(t *testing.T) {
		tool := customRawTool("prog", agenttool.ToolDescriptor{
			Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead,
			MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
			Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
			ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 64,
		}, func(ctx context.Context, _ string) (agentschema.ToolResult, error) {
			for range 50 {
				agenttool.EmitToolProgress(ctx, "0123456789")
			}
			return agentschema.ToolResult{Status: agentschema.ToolResultSuccess}, nil
		})
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("p", "prog", "{}")), testkit.TextStep("done")),
			Tools: []agenttool.ToolDefinition{tool},
		}, nil, nil, nil)
		if rec.err != nil || len(rec.toolMessages) != 1 {
			t.Fatalf("err=%v msgs=%d", rec.err, len(rec.toolMessages))
		}
		content := rec.toolMessages[0].msg.Content
		if len(content) > 64 || !strings.HasSuffix(content, toolProgressTruncatedMarker) {
			t.Fatalf("bounded progress = %q", content)
		}
	})

	t.Run("execution IDs stay unique across reused provider call IDs", func(t *testing.T) {
		ctx := agentexecution.ContextWithInvocationIdentity(t.Context(), agentexecution.InvocationIdentity{
			Scope: "workspace:one", OperationID: "op-reuse", Cycle: 2,
		})
		rec := runTestLoop(t, ctx, loopConfig{
			Model: testkit.NewScriptedModel(
				testkit.ToolCallStep(testkit.MakeToolCall("reused", "echo", "{}")),
				testkit.ToolCallStep(testkit.MakeToolCall("reused", "echo", "{}")),
				testkit.TextStep("done"),
			),
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("echo", func(context.Context, string) (string, error) { return "ok", nil })},
		}, nil, nil, nil)
		if rec.err != nil || len(rec.toolMessages) != 2 || rec.toolMessages[0].executionID == rec.toolMessages[1].executionID {
			t.Fatalf("err=%v msgs=%#v", rec.err, rec.toolMessages)
		}
	})
}

func TestToolMiddlewarePreflightRewritePanicAndNestedTools(t *testing.T) {
	t.Run("middleware preflight block skips ToolStarted and execution", func(t *testing.T) {
		var ran atomic.Int32
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("b", "target", "{}")), testkit.TextStep("done")),
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("target", func(context.Context, string) (string, error) { ran.Add(1); return "", nil })},
			Middlewares: []agentmiddleware.Middleware{&testHookMW{wrapTool: func(_ agentmiddleware.ToolCallEndpoint, _ *agentmiddleware.ToolContext) agentmiddleware.ToolCallEndpoint {
				return func(context.Context, string, ...agenttool.ToolOption) (agentschema.ToolResult, error) {
					return agenttool.SyntheticToolResult(agentschema.ToolResultBlocked, agentschema.ToolSyntheticPolicyBlocked, "denied"), nil
				}
			}}},
		}, nil, nil, nil)
		started, finished := 0, 0
		for _, ev := range rec.toolEvents {
			if ev.Phase == toolExecutionStarted {
				started++
			} else if ev.Phase == toolExecutionFinished {
				finished++
			}
		}
		if rec.err != nil || ran.Load() != 0 || started != 0 || finished != 1 || rec.toolMessages[0].msg.ToolResult.Status != agentschema.ToolResultBlocked {
			t.Fatalf("err=%v ran=%d started=%d finished=%d", rec.err, ran.Load(), started, finished)
		}
	})

	t.Run("middleware argument rewrite cannot bypass schema", func(t *testing.T) {
		var ran atomic.Int32
		typed := testkit.Must(agenttool.InferTool("typed", "", func(context.Context, struct {
			Value int `json:"value"`
		}) (string, error) {
			ran.Add(1)
			return "ok", nil
		}))(t)
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("t", "typed", `{"value":1}`)), testkit.TextStep("done")),
			Tools: []agenttool.ToolDefinition{testToolDefinition(typed)},
			Middlewares: []agentmiddleware.Middleware{&testHookMW{wrapTool: func(ep agentmiddleware.ToolCallEndpoint, _ *agentmiddleware.ToolContext) agentmiddleware.ToolCallEndpoint {
				return func(ctx context.Context, _ string, opts ...agenttool.ToolOption) (agentschema.ToolResult, error) {
					return ep(ctx, `{"value":"wrong"}`, opts...)
				}
			}}},
		}, nil, nil, nil)
		if ran.Load() != 0 || len(rec.toolMessages) != 1 || rec.toolMessages[0].msg.ToolResult.Status != agentschema.ToolResultError {
			t.Fatalf("ran=%d msgs=%#v", ran.Load(), rec.toolMessages)
		}
	})

	t.Run("concrete panic crosses lifecycle wrapper as paired error", func(t *testing.T) {
		var events []string
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("p", "boom", "{}")), testkit.TextStep("ok")),
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("boom", func(context.Context, string) (string, error) { panic("effect panic") })},
			Middlewares: []agentmiddleware.Middleware{&testHookMW{wrapTool: func(ep agentmiddleware.ToolCallEndpoint, tc *agentmiddleware.ToolContext) agentmiddleware.ToolCallEndpoint {
				return func(ctx context.Context, args string, opts ...agenttool.ToolOption) (agentschema.ToolResult, error) {
					events = append(events, "start:"+tc.ExecutionID)
					res, err := ep(ctx, args, opts...)
					events = append(events, fmt.Sprintf("finish:%s:%v", tc.ExecutionID, err != nil))
					return res, err
				}
			}}},
		}, nil, nil, nil)
		if rec.err != nil || len(events) != 2 || !strings.HasSuffix(events[1], ":true") || !strings.Contains(rec.toolMessages[0].msg.Content, "effect panic") {
			t.Fatalf("err=%v events=%v msgs=%#v", rec.err, events, rec.toolMessages)
		}
	})

	t.Run("checks context immediately before tool execution", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var ran atomic.Int32
		rec := runTestLoop(t, ctx, loopConfig{
			Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("c", "target", "{}"))),
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("target", func(context.Context, string) (string, error) { ran.Add(1); return "", nil })},
			Middlewares: []agentmiddleware.Middleware{&testHookMW{wrapTool: func(ep agentmiddleware.ToolCallEndpoint, _ *agentmiddleware.ToolContext) agentmiddleware.ToolCallEndpoint {
				cancel()
				return ep
			}}},
		}, nil, nil, nil)
		if !errors.Is(rec.err, context.Canceled) || ran.Load() != 0 {
			t.Fatalf("err=%v ran=%d", rec.err, ran.Load())
		}
	})

	t.Run("nested tools reenter executor without adding transcript messages", func(t *testing.T) {
		var mu sync.Mutex
		var seen []string
		child := customRawTool("child", readDesc(agenttool.SteeringFinishCurrent), func(_ context.Context, args string) (agentschema.ToolResult, error) {
			return agentschema.TextToolResult(args), nil
		})
		outer := customRawTool("outer", childDesc(), func(ctx context.Context, _ string) (agentschema.ToolResult, error) {
			outcomes, err := agenttool.CallNestedTools(ctx, []agenttool.NestedToolCall{
				{Name: "child", Arguments: json.RawMessage(`{"v":1}`)},
				{Name: "missing", Arguments: json.RawMessage(`{}`)},
			})
			if err != nil {
				return agentschema.ToolResult{}, err
			}
			b, _ := json.Marshal(outcomes)
			return agentschema.TextToolResult(string(b)), nil
		})
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("o", "outer", "{}")), testkit.TextStep("done")),
			Tools: []agenttool.ToolDefinition{outer, child},
			Middlewares: []agentmiddleware.Middleware{&testHookMW{wrapTool: func(ep agentmiddleware.ToolCallEndpoint, tc *agentmiddleware.ToolContext) agentmiddleware.ToolCallEndpoint {
				return func(ctx context.Context, args string, opts ...agenttool.ToolOption) (agentschema.ToolResult, error) {
					mu.Lock()
					seen = append(seen, tc.Name)
					mu.Unlock()
					return ep(ctx, args, opts...)
				}
			}}},
		}, nil, nil, nil)
		if rec.err != nil || len(rec.toolMessages) != 1 || fmt.Sprint(seen) != "[outer child]" {
			t.Fatalf("err=%v msgs=%d seen=%v", rec.err, len(rec.toolMessages), seen)
		}
		var outerID string
		var nestedDone []toolExecutionEvent
		for _, ev := range rec.toolEvents {
			if ev.ToolName == "outer" {
				outerID = ev.ExecutionID
			} else if ev.ParentCallID != "" && ev.Phase == toolExecutionFinished {
				nestedDone = append(nestedDone, ev)
			}
		}
		if len(nestedDone) != 2 || nestedDone[0].ParentCallID != outerID || nestedDone[1].ParentCallID != outerID || nestedDone[0].ExecutionID == nestedDone[1].ExecutionID {
			t.Fatalf("outer=%q nested=%+v", outerID, nestedDone)
		}
	})
}
