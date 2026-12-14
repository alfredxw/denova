package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alfredxw/denova/agent"
	agentcontext "github.com/alfredxw/denova/agent/context"
	"github.com/alfredxw/denova/agent/context/compaction"
	"github.com/alfredxw/denova/agent/engine"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/openaichatcompletions"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/alfredxw/denova/agent/tool/permission"
	toolresult "github.com/alfredxw/denova/agent/tool/result"
)

type estimatedModel struct {
	*testkit.ScriptedModel
	estimator agentmodel.InputEstimator
}

func (m *estimatedModel) InputEstimator() agentmodel.InputEstimator { return m.estimator }

func newGenModel(fn func(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentschema.Message, error)) *testkit.ScriptedModel {
	return testkit.NewHandlerModel(func(_ context.Context, _ int, _ []*agentschema.Message, _ ...agentmodel.ModelOption) testkit.ModelStep {
		return testkit.ModelStep{GenerateFn: fn}
	})
}

func openTestSession(t *testing.T, ctx context.Context, def agent.Definition, store agentsession.Store, name string) (*agent.Agent, *agent.Session) {
	t.Helper()
	owner := testkit.Must(agent.New(ctx, def, agent.WithSessionStore(store)))(t)
	sess, err := owner.Session(ctx, agentsession.Named(name))
	if err != nil {
		_ = owner.Close(context.Background())
		t.Fatal(err)
	}
	return owner, sess
}

func reopenTestSession(t *testing.T, ctx context.Context, prev *agent.Agent, def agent.Definition, store agentsession.Store, name string) (*agent.Agent, *agent.Session) {
	t.Helper()
	testkit.MustOK(t, prev.Close(ctx))
	return openTestSession(t, ctx, def, store, name)
}

func waitCh(t *testing.T, ch <-chan struct{}, timeout time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		t.Fatal(msg)
	}
}

func mustWaitStatus(t *testing.T, ctx context.Context, run *agent.Run, want agentschema.ResultStatus) {
	t.Helper()
	if res, err := run.Wait(ctx); err != nil || res.Status != want {
		t.Fatalf("run: got %+v err=%v, want %s", res, err, want)
	}
}

func containsMsgText(msgs []*agentschema.Message, substr string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Content, substr) {
			return true
		}
	}
	return false
}

func readEvidenceToolset[I any](t *testing.T, idKind, name string, retention agentschema.ToolResultRetentionMode, maxBytes int, fn func(context.Context, I) (string, error)) agenttool.Toolset {
	t.Helper()
	def := agenttool.ToolDefinition{
		Tool: testkit.Must(agenttool.InferTool(name, "Read one source", fn))(t),
		Descriptor: agenttool.ToolDescriptor{
			Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead,
			MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
			Recovery: agenttool.ToolRecoveryReadOnly, ResultRecoveryKind: agentschema.ToolResultRecoveryRead,
			ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: retention,
			Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: maxBytes,
		},
	}
	if idKind != "" {
		return testkit.Must(agenttool.StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: idKind, Version: 1}, def))(t)
	}
	return testkit.Must(agenttool.StaticTools(def))(t)
}

func TestPublicEngineRestoresCheckpointAndHonorsCommitFailure(t *testing.T) {
	provider := testkit.NewHandlerModel(func(_ context.Context, _ int, _ []*agentschema.Message, _ ...agentmodel.ModelOption) testkit.ModelStep {
		return testkit.TextStep("saved answer")
	})
	cfg := engine.Config{Source: engine.Definition{Model: provider}, Session: agentsession.Named("public-engine")}
	var state json.RawMessage
	var final string
	accept := func(u engine.Event) error {
		switch u := u.(type) {
		case engine.TranscriptUpdated:
			state = append(json.RawMessage(nil), u.State...)
		case engine.AssistantFinal:
			state = append(json.RawMessage(nil), u.State...)
			final = u.Content
		}
		return nil
	}
	for _, text := range []string{"first question", "follow-up question"} {
		runner := testkit.Must(engine.New(cfg))(t)
		_, input, err := engine.EncodeInput(agentschema.Text(text))
		testkit.MustOK(t, err)
		res, err := runner.Run(t.Context(), engine.Request{Snapshot: engine.TurnSnapshot{
			CommandID: text, OperationID: text, Cycle: 1, Delivery: agentschema.TurnDeliveryStart, Input: input, State: state,
		}}, accept)
		if err != nil || res.Status != engine.Completed || final != "saved answer" || len(state) == 0 {
			t.Fatalf("cycle %q: res=%+v final=%q state=%s err=%v", text, res, final, state, err)
		}
	}
	calls := provider.Calls()
	if len(calls) != 2 {
		t.Fatalf("expected two model calls, got %d", len(calls))
	}
	var got []string
	for _, m := range calls[1].Messages {
		got = append(got, string(m.Role)+":"+m.Content)
	}
	want := []string{"user:first question", "assistant:saved answer", "user:follow-up question"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cold engine lost or duplicated history: got=%v want=%v", got, want)
	}
	runner := testkit.Must(engine.New(cfg))(t)
	commitErr := errors.New("journal rejected checkpoint")
	_, err := runner.Run(t.Context(), engine.Request{Snapshot: engine.TurnSnapshot{
		CommandID: "rejected", OperationID: "rejected", Cycle: 1,
		Delivery: agentschema.TurnDeliveryStart, Input: engine.UserInput{Text: "must not reach provider"}, State: state,
	}}, func(engine.Event) error { return commitErr })
	if !errors.Is(err, commitErr) || provider.CallCount() != 2 {
		t.Fatalf("commit failure did not stop execution: calls=%d err=%v", provider.CallCount(), err)
	}
}

func TestManualCompactionDoesNotRecalibrateRetainedUsageFromShorterHistory(t *testing.T) {
	for _, scenario := range []string{"manual", "manual_reopen", "automatic_pause_reopen"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			var mu sync.Mutex
			summaries, paused := 0, false
			var inputs [][]*agentschema.Message
			var pause chan struct{}
			if scenario == "automatic_pause_reopen" {
				pause = make(chan struct{})
			}
			model := newGenModel(func(ctx context.Context, msgs []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
				mu.Lock()
				defer mu.Unlock()
				if strings.HasPrefix(msgs[len(msgs)-1].Content, "[Runtime context compaction request]") {
					summaries++
					return agentschema.AssistantMessage(strings.Repeat("checkpoint ", 360), nil), nil
				}
				if pause != nil && summaries > 0 && !paused {
					paused = true
					close(pause)
					<-ctx.Done()
					return nil, ctx.Err()
				}
				inputs = append(inputs, msgs)
				ans := agentschema.AssistantMessage(strings.Repeat("a", 24_000), nil)
				ans.ResponseMeta = &agentschema.ResponseMeta{Usage: &agentschema.TokenUsage{
					PromptTokens: agentmodel.EstimateRequestTextTokens(msgs, agentmodel.GetCommonOptions(nil, opts...).Tools),
				}}
				return ans, nil
			})
			def := agent.Definition{
				Name: "calibration", Model: model,
				ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.calibration", Version: 1},
				Instructions:  strings.Repeat("s", 80_000),
				Compaction: compaction.Standard(compaction.StandardConfig{
					ContextWindowTokens: 100_000, ReservedTokens: 12_048, TriggerBytes: 340_000, KeepRecentBytes: 68_000,
				}),
			}
			store := agentsession.Memory()
			owner, conv := openTestSession(t, ctx, def, store, "calibration")
			defer func() { _ = owner.Close(context.Background()) }()
			testkit.MustOK(t, conv.LoadCanonicalMessages(ctx, []*agentschema.Message{
				agentschema.UserMessage(strings.Repeat("o", 160_000)), agentschema.AssistantMessage("Old answer", nil),
				agentschema.UserMessage(strings.Repeat("r", 24_000)), agentschema.AssistantMessage("Recent answer", nil),
			}))
			mustWaitStatus(t, ctx, testkit.Must(conv.Run(ctx, agent.Text(strings.Repeat("u", 16_000))))(t), agentschema.ResultCompleted)
			runID := ""
			if scenario == "automatic_pause_reopen" {
				run := testkit.Must(conv.Run(ctx, agent.Text(strings.Repeat("n", 2000))))(t)
				waitCh(t, pause, 3*time.Second, "automatic checkpoint did not reach the next provider call")
				runID = run.ID()
				testkit.Must(conv.SuspendAndClose(ctx, agent.SuspendRequest{RunID: runID, IdempotencyKey: "pause-after-checkpoint"}))(t)
			} else if compacted, err := conv.Compact(ctx, compaction.CompactionRequest{Force: true}); err != nil || !compacted.Changed {
				t.Fatalf("manual compaction: %+v %v", compacted, err)
			}
			if scenario != "manual" {
				owner, conv = reopenTestSession(t, ctx, owner, def, store, "calibration")
			}
			var run *agent.Run
			if runID != "" {
				run = testkit.Must(conv.ResumeRun(ctx, agent.ResumeRequest{RunID: runID, IdempotencyKey: "resume-after-checkpoint"}))(t)
			} else {
				run = testkit.Must(conv.Run(ctx, agent.Text(strings.Repeat("n", 16_000))))(t)
			}
			mustWaitStatus(t, ctx, run, agentschema.ResultCompleted)
			mu.Lock()
			defer mu.Unlock()
			if len(inputs) != 2 || summaries != 1 {
				t.Fatalf("after compaction: primary calls=%d summaries=%d; want 2 and 1", len(inputs), summaries)
			}
			var retained *agentschema.ResponseMeta
			for _, m := range inputs[1] {
				if m.Role == agentschema.Assistant && m.ResponseMeta != nil && m.ResponseMeta.Usage != nil {
					retained = m.ResponseMeta
				}
			}
			if retained == nil || retained.InputEstimate == nil || retained.InputEstimate.Version != agentmodel.InputEstimateVersion || retained.InputEstimate.Tokens != retained.Usage.PromptTokens || retained.InputEstimate.Model != def.ModelIdentity {
				t.Fatalf("retained response lost its original request estimate: %+v", retained)
			}
		})
	}
}

func TestImageCompactionContinuesAndReopens(t *testing.T) {
	for _, mode := range []string{"automatic", "manual"} {
		t.Run(mode, func(t *testing.T) {
			ctx, root := t.Context(), t.TempDir()
			imgPath := filepath.Join(root, "reference.png")
			f := testkit.Must(os.Create(imgPath))(t)
			testkit.MustOK(t, png.Encode(f, image.NewGray(image.Rect(0, 0, 2048, 2048))))
			_ = f.Close()
			data := testkit.Must(os.ReadFile(imgPath))(t)
			est := (providers.ModelConfig{Model: "claude-sonnet-4-7"}).InputEstimator()
			var primary, summary [][]*agentschema.Message
			model := &estimatedModel{
				estimator: est,
				ScriptedModel: newGenModel(func(_ context.Context, msgs []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
					size, err := est.Estimate(msgs, agentmodel.GetCommonOptions(nil, opts...).Tools)
					if err != nil {
						return nil, err
					}
					if size.Tokens > 64_000 {
						return nil, fmt.Errorf("image context exceeds window: %d > 64000", size.Tokens)
					}
					if containsMsgText(msgs, "[Runtime context compaction request]") {
						summary = append(summary, msgs)
						return agentschema.AssistantMessage("The reference shows a blue station with a red door. Continue the current task.", nil), nil
					}
					primary = append(primary, msgs)
					return agentschema.AssistantMessage("Continued with the reference images.", nil), nil
				}),
			}
			def := agent.Definition{
				Name: "image-compaction", Model: model, AttachmentRoot: root,
				Compaction: compaction.Standard(compaction.StandardConfig{
					ContextWindowTokens: 64_000, TriggerBytes: 217_600, KeepRecentBytes: 64 << 10,
				}),
			}
			store := agentsession.Memory()
			owner, conv := openTestSession(t, ctx, def, store, "images")
			defer func() { _ = owner.Close(context.Background()) }()
			var history []*agentschema.Message
			hash := fmt.Sprintf("%x", sha256.Sum256(data))
			for i := range 14 {
				att := agentschema.Attachment{ID: fmt.Sprintf("image-%d", i), Name: "reference.png", MediaType: "image/png", Path: "reference.png", Size: int64(len(data)), SHA256: hash}
				history = append(history, agentschema.UserMessageWithAttachments("Inspect the reference.", []agentschema.Attachment{att}), agentschema.AssistantMessage("Seen.", nil))
			}
			testkit.MustOK(t, conv.LoadCanonicalMessages(ctx, history))
			if mode == "manual" {
				if res, err := conv.Compact(ctx, compaction.CompactionRequest{Force: true}); err != nil || !res.Changed {
					t.Fatalf("manual image compaction: changed=%v err=%v", res.Changed, err)
				}
			}
			mustWaitStatus(t, ctx, testkit.Must(conv.Run(ctx, agent.Text("Continue from the references.")))(t), agentschema.ResultCompleted)
			before, err := conv.Snapshot(ctx)
			if err != nil || before.Compaction == nil || len(summary) == 0 {
				t.Fatalf("image pressure produced no checkpoint: %+v err=%v", before.Compaction, err)
			}
			summaryImages := 0
			for _, call := range summary {
				for _, m := range call {
					summaryImages += len(m.Attachments)
				}
			}
			if summaryImages == 0 {
				t.Fatal("image checkpoint was generated without any native visual input")
			}
			owner, conv = reopenTestSession(t, ctx, owner, def, store, "images")
			mustWaitStatus(t, ctx, testkit.Must(conv.Run(ctx, agent.Text("Continue after reopening.")))(t), agentschema.ResultCompleted)
			checkpoint, newest := false, false
			for _, m := range primary[len(primary)-1] {
				checkpoint = checkpoint || strings.Contains(m.Content, "blue station with a red door")
				for _, att := range m.Attachments {
					if _, err := agentschema.AttachmentBase64(att); err != nil {
						t.Fatalf("retained image cannot be reopened: %v", err)
					}
					newest = newest || att.ID == "image-13"
				}
			}
			if !checkpoint || !newest {
				t.Fatalf("reopened context lost checkpoint or protected image: checkpoint=%v newest=%v", checkpoint, newest)
			}
		})
	}
}

type continuationCtxKey struct{}

type continuationContext struct{ unavailable bool }

func (*continuationContext) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.continuation-context", Version: 1}
}
func (s *continuationContext) Materialize(_ context.Context, r agentcontext.ContextRequest) ([]agentschema.ContextFragment, error) {
	if s.unavailable {
		return nil, errors.New("project instructions are unavailable after reopen")
	}
	content := "Original context before compaction"
	if r.Compaction != nil {
		content = "Accepted context after compaction"
	}
	return []agentschema.ContextFragment{{Source: "project", Purpose: "compaction context projection", Resource: "AGENTS.md",
		Placement: agentschema.ContextLeadingMessage, Stability: agentschema.ContextStablePrefix, Content: content, HardLimit: 1024}}, nil
}

type continuationPrep struct {
	agentmiddleware.BaseMiddleware
	checkpoints      [][]*agentschema.Message
	iterations       []int
	beforeAgentCalls int
	failure          string
}

func (m *continuationPrep) BeforeAgent(ctx context.Context, run *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
	m.beforeAgentCalls++
	run.Instruction = "Instruction resolved by BeforeAgent"
	return context.WithValue(ctx, continuationCtxKey{}, "active invocation"), run, nil
}
func (m *continuationPrep) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, meta *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	for _, msg := range call.Messages {
		if strings.Contains(msg.Content, "Old history checkpoint") {
			call.Messages = append(call.Messages, agentschema.UserMessage(fmt.Sprintf("CHECKPOINT_PREPARATION_%d", len(m.checkpoints)+1)))
			m.checkpoints = append(m.checkpoints, call.Snapshot().Messages())
			m.iterations = append(m.iterations, meta.Iteration)
			if m.failure == "preparation" {
				return ctx, nil, errors.New("injected candidate preparation failure")
			}
			if m.failure == "validation" {
				call.Messages = append(call.Messages, agentschema.UserMessage(strings.Repeat("oversized candidate ", 8000)))
			}
			break
		}
	}
	return ctx, call, nil
}

func TestCompactionPreservesLiveToolTailAndExecutesValidatedRequest(t *testing.T) {
	const evidence = "LIVE_TOOL_EVIDENCE_72519"
	for _, failure := range []string{"", "preparation", "validation", "abort", "resume", "post_compaction_resume"} {
		name := failure
		if name == "" {
			name = "success"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var inputs [][]*agentschema.Message
			requireCtx := true
			var postCompaction chan struct{}
			if failure == "post_compaction_resume" {
				postCompaction = make(chan struct{})
			}
			model := newGenModel(func(ctx context.Context, msgs []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if requireCtx && ctx.Value(continuationCtxKey{}) != "active invocation" {
					return nil, errors.New("model lost the active middleware context")
				}
				inputs = append(inputs, msgs)
				if len(inputs) == 1 {
					return agentschema.AssistantMessage("Reading current evidence", []agentschema.ToolCall{testkit.MakeToolCall("live-read", "read_live", "{}")}), nil
				}
				if len(inputs) == 2 && postCompaction != nil {
					close(postCompaction)
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return agentschema.AssistantMessage("Completed", nil), nil
			})
			mw := &continuationPrep{failure: failure}
			toolCalls, summaryCalls := 0, 0
			summaryStarted := make(chan struct{})
			tools := readEvidenceToolset(t, "test.continuation-tools", "read_live", agentschema.ToolResultProtected, 64<<10, func(context.Context, struct{}) (string, error) {
				toolCalls++
				return strings.Repeat(evidence+" ", 1000), nil
			})
			mgr := compaction.Standard(compaction.StandardConfig{
				Summarizer: compaction.SummarizerFunc{
					Capability: agentschema.CapabilityIdentity{Kind: "test.continuation-summary", Version: 1},
					Func: func(ctx context.Context, req compaction.SummaryRequest) (compaction.CompactionCheckpoint, error) {
						summaryCalls++
						if containsMsgText(req.Messages, evidence) {
							t.Error("active tool result entered the old-history summary source")
						}
						if failure == "abort" || failure == "resume" && summaryCalls == 1 {
							close(summaryStarted)
							<-ctx.Done()
							return compaction.CompactionCheckpoint{}, ctx.Err()
						}
						return compaction.CompactionCheckpoint{Summary: "Old history checkpoint"}, nil
					},
				},
				TriggerBytes: 12_000, KeepRecentBytes: 100, HardLimitBytes: 1 << 20, SummaryLimitBytes: 8192,
			})
			store, ctxSource := agentsession.Memory(), &continuationContext{}
			def := agent.Definition{Name: "continuation", Model: model, Tools: tools, Permission: permission.FullAccess(), Compaction: mgr, Middlewares: []agentmiddleware.Middleware{mw}}
			if failure == "post_compaction_resume" {
				def.Context = ctxSource
			}
			owner, conv := openTestSession(t, ctx, def, store, "active-turn")
			t.Cleanup(func() { _ = owner.Close(ctx) })
			testkit.MustOK(t, conv.LoadCanonicalMessages(ctx, []*agentschema.Message{
				agentschema.UserMessage(strings.Repeat("Historical instructions. ", 180)), agentschema.AssistantMessage("Old answer", nil),
				agentschema.UserMessage("Recent request"), agentschema.AssistantMessage("Recent answer", nil),
			}))
			run := testkit.Must(conv.Run(ctx, agent.Text("Use the current tool evidence")))(t)
			wantStatus := agentschema.ResultCompleted
			if failure == "abort" || failure == "resume" || failure == "post_compaction_resume" {
				ch := summaryStarted
				if failure == "post_compaction_resume" {
					ch = postCompaction
				}
				waitCh(t, ch, 2*time.Second, "pause point did not start")
				if failure == "abort" {
					testkit.Must(run.Abort(ctx, agentevent.AbortRequest{Reason: "Cancel during compaction"}))(t)
					wantStatus = agentschema.ResultAborted
				} else {
					runID := run.ID()
					testkit.Must(conv.SuspendAndClose(ctx, agent.SuspendRequest{RunID: runID, IdempotencyKey: "pause-summary"}))(t)
					ctxSource.unavailable = true
					owner, conv = reopenTestSession(t, ctx, owner, def, store, "active-turn")
					run = testkit.Must(conv.ResumeRun(ctx, agent.ResumeRequest{RunID: runID, IdempotencyKey: "resume-summary"}))(t)
				}
			}
			mustWaitStatus(t, ctx, run, wantStatus)
			snap, err := conv.Snapshot(ctx)
			wantSummary, wantBefore, wantIter, wantCP := 1, 1, []int{1}, 1
			if failure == "resume" {
				wantSummary, wantBefore, wantIter = 2, 2, []int{0}
			} else if failure == "post_compaction_resume" {
				wantBefore, wantIter, wantCP = 2, []int{1, 0}, 2
			}
			compacted := failure == "" || failure == "resume" || failure == "post_compaction_resume"
			if err != nil || summaryCalls != wantSummary || (snap.Compaction != nil) != compacted || toolCalls != 1 {
				t.Fatalf("state mismatch: snap=%+v summary=%d tools=%d err=%v", snap, summaryCalls, toolCalls, err)
			}
			if mw.beforeAgentCalls != wantBefore || failure != "abort" && !reflect.DeepEqual(mw.iterations, wantIter) {
				t.Fatalf("middleware mismatch: before=%d iter=%v", mw.beforeAgentCalls, mw.iterations)
			}
			last := inputs[len(inputs)-1]
			if failure == "post_compaction_resume" && (!containsMsgText(last, "Accepted context after compaction") || containsMsgText(last, "Original context before compaction")) {
				t.Fatal("post-compaction resume context mismatch")
			}
			var liveResult *agentschema.Message
			if failure == "abort" {
				if len(inputs) != 1 || len(mw.checkpoints) != 0 {
					t.Fatal("aborted compaction continued")
				}
				liveResult = &agentschema.Message{Role: agentschema.ToolRole, ToolCallID: "live-read", Content: strings.Repeat(evidence+" ", 1000)}
			}
			for _, m := range last {
				if m.Role == agentschema.ToolRole && strings.Contains(m.Content, evidence) {
					liveResult = m
				}
			}
			if liveResult == nil {
				t.Fatal("post-compaction provider request lost the live tool result")
			}
			if failure != "abort" && len(mw.checkpoints) != wantCP {
				t.Fatalf("candidate prepared %d times", len(mw.checkpoints))
			}
			if compacted {
				if !reflect.DeepEqual(last, mw.checkpoints[len(mw.checkpoints)-1]) {
					t.Fatal("provider did not use validated request")
				}
			} else if failure != "abort" && (!containsMsgText(last, "Historical instructions.") || containsMsgText(last, "Old history checkpoint")) {
				t.Fatal("failed candidate altered original history")
			}
			requireCtx = false
			owner, conv = reopenTestSession(t, ctx, owner, agent.Definition{Name: "continuation", Model: model, Compaction: compaction.Disabled(1<<20, 8192)}, store, "active-turn")
			mustWaitStatus(t, ctx, testkit.Must(conv.Run(ctx, agent.Text("Continue after reopen")))(t), agentschema.ResultCompleted)
			for _, m := range inputs[len(inputs)-1] {
				if m.Role == agentschema.ToolRole && m.ToolCallID == liveResult.ToolCallID && m.Content == liveResult.Content {
					return
				}
			}
			t.Fatal("reopen did not retain the canonical live tool result")
		})
	}
}

type strictCompactionContext struct{}

func (strictCompactionContext) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.strict-compaction-context", Version: 1}
}
func (strictCompactionContext) Materialize(context.Context, agentcontext.ContextRequest) ([]agentschema.ContextFragment, error) {
	return []agentschema.ContextFragment{
		{Source: "project.creator", Purpose: "creative instructions", Resource: "CREATOR.md", Stability: agentschema.ContextStablePrefix, Placement: agentschema.ContextLeadingMessage, Role: agentschema.User, Content: "Preserve the stated budget.", HardLimit: 1024},
		{Source: "project.workspace", Purpose: "stable workspace sources", Resource: "sources", Stability: agentschema.ContextStablePrefix, Placement: agentschema.ContextLeadingMessage, Role: agentschema.User, Content: "Verify sources through the evidence tool.", HardLimit: 1024},
	}, nil
}

type repeatedCompactionManager struct {
	summarize func(context.Context, compaction.CompactionCompactRequest) (compaction.CompactionCheckpoint, error)
}

func (repeatedCompactionManager) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.repeated-manager", Version: 1}
}
func (repeatedCompactionManager) SummaryLimitBytes() int { return 8192 }
func (repeatedCompactionManager) Plan(_ context.Context, r compaction.CompactionPlanRequest) (compaction.CompactionPlan, error) {
	if len(r.Groups) == 0 {
		return compaction.CompactionPlan{Action: compaction.CompactionNone}, nil
	}
	return compaction.CompactionPlan{Action: compaction.CompactionCreate, GroupCount: len(r.Groups), Validation: compaction.CompactionValidationPolicy{HardLimitBytes: 1 << 20}}, nil
}
func (m repeatedCompactionManager) Compact(ctx context.Context, r compaction.CompactionCompactRequest) (compaction.CompactionCheckpoint, error) {
	return m.summarize(ctx, r)
}

func newStrictChatCompletionsModel(t *testing.T, backing agentmodel.BaseChatModel) agentmodel.ToolCallingChatModel {
	t.Helper()
	srv := testkit.NewProtocolServer(t, func(_ int, w http.ResponseWriter, r *http.Request, capReq testkit.CapturedRequest) {
		var in struct {
			Messages []*agentschema.Message `json:"messages"`
			Stream   bool                   `json:"stream"`
		}
		if err := json.Unmarshal(capReq.Body, &in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for i, m := range in.Messages {
			if m.Role == agentschema.System && i != 0 {
				testkit.WriteJSON(w, http.StatusBadRequest, `{"error":{"message":"System message must be at the beginning.","type":"invalid_request_error"}}`)
				return
			}
		}
		msg, err := backing.Generate(r.Context(), in.Messages)
		if err != nil {
			testkit.WriteJSON(w, http.StatusBadRequest, testkit.MustJSON(map[string]any{"error": map[string]any{"message": err.Error(), "type": "invalid_request_error"}}))
			return
		}
		if in.Stream {
			testkit.WriteSSEData(w, testkit.MustJSON(map[string]any{"id": "compaction", "choices": []any{map[string]any{"index": 0, "delta": msg}}}), "[DONE]")
			return
		}
		testkit.WriteJSON(w, http.StatusOK, testkit.MustJSON(map[string]any{"id": "compaction", "choices": []any{map[string]any{"index": 0, "message": msg}}}))
	})
	return testkit.Must(openaichatcompletions.NewAdapter().New(t.Context(), providers.ModelConfig{
		Provider: providers.ProviderOpenAICompatible, Protocol: providers.ProtocolOpenAIChatCompletions,
		BaseURL: srv.URL() + "/v1", Model: "strict-test-model", HTTPClient: srv.Server.Client(),
	}))(t)
}

func TestCompactionRepeatsWithinOneUserRun(t *testing.T) {
	for _, extension := range []string{"builtin", "summarizer", "manager", "chat_completions"} {
		for _, interruption := range []string{"none", "pause", "abort", "summary_failure"} {
			t.Run(extension+"/"+interruption, func(t *testing.T) {
				ctx := context.Background()
				step, summaries := 0, 0
				executions := map[int]int{}
				interrupted := make(chan struct{})
				summarize := func(ctx context.Context, req compaction.CompactionCompactRequest) (compaction.CompactionCheckpoint, error) {
					summaries++
					if summaries == 4 {
						if interruption == "summary_failure" {
							return compaction.CompactionCheckpoint{}, errors.New("injected summary failure after three checkpoints")
						}
						if interruption == "pause" || interruption == "abort" {
							close(interrupted)
							<-ctx.Done()
							return compaction.CompactionCheckpoint{}, ctx.Err()
						}
					}
					if extension != "builtin" && extension != "chat_completions" {
						if len(req.Messages) == 0 || (summaries > 1 && !strings.Contains(req.Messages[0].Content, "Incremental checkpoint")) {
							t.Error("invalid summary delta or missing previous checkpoint")
						}
						if req.Current != nil && (req.Current.ContextData == nil || string(req.Current.ContextData.Data) != `{"budget":72519}`) {
							t.Error("structured checkpoint data did not reach extension")
						}
					}
					return compaction.CompactionCheckpoint{
						Summary:     fmt.Sprintf("Incremental checkpoint %d. Budget 72519. Sources checked; continue verification.", summaries),
						ContextData: &agent.HostData{Type: "test.evidence", Version: 1, Data: json.RawMessage(`{"budget":72519}`)},
					}, nil
				}
				model := newGenModel(func(ctx context.Context, msgs []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
					if len(msgs) > 0 && (strings.HasPrefix(msgs[len(msgs)-1].Content, "[Runtime context compaction request]") || strings.HasPrefix(msgs[0].Content, "Create a continuation checkpoint")) {
						cp, err := summarize(ctx, compaction.CompactionCompactRequest{})
						return agentschema.AssistantMessage(cp.Summary, nil), err
					}
					intent, latest, calls := false, step == 0, map[string]bool{}
					for _, m := range msgs {
						intent = intent || m.Content == "Keep budget 72519; verify every source before finishing."
						for _, c := range m.ToolCalls {
							calls[c.ID] = true
						}
						if m.Role == agentschema.ToolRole {
							if !calls[m.ToolCallID] {
								t.Errorf("orphan result %s", m.ToolCallID)
							}
							latest = latest || m.ToolCallID == fmt.Sprintf("step-%d", step)
						}
					}
					if !intent || !latest {
						t.Errorf("step %d lost intent=%v or newest result=%v", step, intent, latest)
					}
					if step == 10 {
						return agentschema.AssistantMessage("Verified all sources within budget 72519.", nil), nil
					}
					step++
					return agentschema.AssistantMessage("Checking the next source", []agentschema.ToolCall{
						testkit.MakeToolCall(fmt.Sprintf("step-%d", step), "evidence", fmt.Sprintf(`{"step":%d}`, step)),
					}), nil
				})
				tools := readEvidenceToolset(t, "test.incremental-tools", "evidence", agentschema.ToolResultProtected, 64<<10, func(_ context.Context, in struct {
					Step int `json:"step"`
				}) (string, error) {
					executions[in.Step]++
					return strings.Repeat(fmt.Sprintf("source-%d: verified 72519. ", in.Step), 320), nil
				})
				var mgr compaction.CompactionManager
				switch extension {
				case "builtin", "chat_completions":
					mgr = compaction.Standard(compaction.StandardConfig{ContextWindowTokens: 6000})
				case "summarizer":
					mgr = compaction.Standard(compaction.StandardConfig{
						Summarizer: compaction.SummarizerFunc{Capability: agentschema.CapabilityIdentity{Kind: "test.incremental-summary", Version: 1}, Func: func(ctx context.Context, r compaction.SummaryRequest) (compaction.CompactionCheckpoint, error) {
							return summarize(ctx, compaction.CompactionCompactRequest{Messages: r.Messages, Current: r.Current})
						}},
						TriggerBytes: 12000, KeepRecentBytes: 1000, HardLimitBytes: 1 << 20, SummaryLimitBytes: 8192,
					})
				case "manager":
					mgr = repeatedCompactionManager{summarize: summarize}
				}
				def := agent.Definition{Name: "incremental", Model: model, Tools: tools, Permission: permission.FullAccess(), Compaction: mgr}
				if extension == "chat_completions" {
					def.Model = newStrictChatCompletionsModel(t, model)
					def.Instructions = "Keep the exact user constraints and verify every source."
					def.Context = strictCompactionContext{}
				}
				store := agentsession.Memory()
				owner, conv := openTestSession(t, ctx, def, store, "one-long-run")
				defer func() { _ = owner.Close(ctx) }()
				run := testkit.Must(conv.Run(ctx, agent.Text("Keep budget 72519; verify every source before finishing.")))(t)
				wantStatus := agentschema.ResultCompleted
				if interruption == "pause" || interruption == "abort" {
					waitCh(t, interrupted, 3*time.Second, "fourth checkpoint did not start")
					if interruption == "abort" {
						testkit.Must(run.Abort(ctx, agentevent.AbortRequest{Reason: "Cancel after three checkpoints"}))(t)
						wantStatus = agentschema.ResultAborted
					} else {
						runID := run.ID()
						testkit.Must(conv.SuspendAndClose(ctx, agent.SuspendRequest{RunID: runID, IdempotencyKey: "pause-fourth-checkpoint"}))(t)
						owner, conv = reopenTestSession(t, ctx, owner, def, store, "one-long-run")
						if before, err := conv.Snapshot(ctx); err != nil || before.Compaction == nil || before.Compaction.Revision != 3 {
							t.Fatalf("interrupted checkpoint was published: %+v %v", before.Compaction, err)
						}
						run = testkit.Must(conv.ResumeRun(ctx, agent.ResumeRequest{RunID: runID, IdempotencyKey: "resume-fourth-checkpoint"}))(t)
					}
				}
				mustWaitStatus(t, ctx, run, wantStatus)
				if summaries < 3 {
					t.Fatalf("single user Run compacted %d times; want >= 3", summaries)
				}
				for s := 1; s <= step; s++ {
					if executions[s] != 1 {
						t.Errorf("source %d executed %d times", s, executions[s])
					}
				}
				committed := summaries
				if interruption != "none" {
					committed--
				}
				snap, err := conv.Snapshot(ctx)
				if err != nil || snap.Compaction == nil || snap.Compaction.Revision != uint64(committed) {
					t.Fatalf("checkpoint=%+v summaries=%d err=%v", snap.Compaction, summaries, err)
				}
				if extension != "builtin" && extension != "chat_completions" && (snap.Compaction.ContextData == nil || string(snap.Compaction.ContextData.Data) != `{"budget":72519}`) {
					t.Fatal("structured checkpoint state was not persisted")
				}
				owner, conv = reopenTestSession(t, ctx, owner, def, store, "one-long-run")
				if restored, err := conv.Snapshot(ctx); err != nil || !reflect.DeepEqual(restored.Compaction, snap.Compaction) {
					t.Fatalf("reopened checkpoint differs: %#v %v", restored.Compaction, err)
				}
				if extension == "chat_completions" {
					insp := testkit.Must(conv.Inspect(ctx, agent.Text("Keep budget 72519; verify every source before finishing.")))(t)
					if _, err := def.Model.Generate(ctx, insp.ModelRequest.Messages); err != nil {
						t.Fatalf("reopened context rejected by strict template: %v", err)
					}
				}
			})
		}
	}
}

func TestElisionAvoidsSummariesAndSurvivesRestartAndSuspend(t *testing.T) {
	for _, mode := range []string{"summary_only", "elision", "suspend", "elision_then_summary", "summary_failure"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			step, sawElision, paused := 0, false, false
			protectedGrowth := mode == "elision_then_summary" || mode == "summary_failure"
			var pause chan struct{}
			if mode == "suspend" {
				pause = make(chan struct{})
			}
			model := newGenModel(func(ctx context.Context, msgs []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
				for _, m := range msgs {
					if strings.HasPrefix(m.Content, "[Earlier tool output elided;") {
						sawElision = true
						if pause != nil && !paused {
							paused = true
							close(pause)
							<-ctx.Done()
							return nil, ctx.Err()
						}
					}
				}
				if step == 18 {
					return agentschema.AssistantMessage("Verified 18 sources; budget 72519.", nil), nil
				}
				if !containsMsgText(msgs, "Keep budget 72519") {
					t.Error("Elision lost the active user instruction")
				}
				step++
				content := "Read the next source"
				if protectedGrowth && step >= 12 {
					content += strings.Repeat("Retain this analysis until summarization. ", 150)
				}
				return agentschema.AssistantMessage(content, []agentschema.ToolCall{
					testkit.MakeToolCall(fmt.Sprintf("evidence-%d", step), "evidence", fmt.Sprintf(`{"source":%d}`, step)),
				}), nil
			})
			executions := map[int]int{}
			tools := readEvidenceToolset(t, "", "evidence", agentschema.ToolResultDeferred, 32<<10, func(_ context.Context, in struct {
				Source int `json:"source"`
			}) (string, error) {
				executions[in.Source]++
				return fmt.Sprintf("source %d\n", in.Source) + strings.Repeat("data ", 850), nil
			})
			summaries, summarySawElision := 0, false
			def := agent.Definition{
				Model: model, Instructions: "Stable project instructions", Tools: tools, Permission: permission.FullAccess(),
				ResultProcessor: toolresult.Standard(toolresult.Policy{MaxBytes: 32 << 10, ContextWindowTokens: 12_000}),
				Compaction: compaction.Standard(compaction.StandardConfig{
					ContextWindowTokens: 12_000, TriggerRatio: .85, SummaryLimitBytes: 4096,
					Summarizer: compaction.SummarizerFunc{Capability: agentschema.CapabilityIdentity{Kind: "test.elision-summary", Version: 1}, Func: func(_ context.Context, r compaction.SummaryRequest) (compaction.CompactionCheckpoint, error) {
						summaries++
						summarySawElision = summarySawElision || containsMsgText(r.Messages, "[Earlier tool output elided;")
						if mode == "summary_failure" {
							return compaction.CompactionCheckpoint{}, errors.New("injected summary failure after Elision")
						}
						return compaction.CompactionCheckpoint{Summary: "Checked earlier sources. Continue; budget 72519."}, nil
					}},
				}),
			}
			if mode != "summary_only" {
				def.Elision = &agentcontext.ElisionPolicy{ContextWindowTokens: 12_000}
			}
			store := agentsession.Memory()
			owner, conv := openTestSession(t, ctx, def, store, "elision-recovery")
			defer func() { _ = owner.Close(ctx) }()
			run := testkit.Must(conv.Run(ctx, agent.Text("Keep budget 72519 and verify 18 sources.")))(t)
			if mode == "suspend" {
				waitCh(t, pause, 2*time.Second, "Elision did not reach the model")
				runID := run.ID()
				testkit.Must(conv.SuspendAndClose(ctx, agent.SuspendRequest{RunID: runID, IdempotencyKey: "pause-after-elision"}))(t)
				owner, conv = reopenTestSession(t, ctx, owner, def, store, "elision-recovery")
				run = testkit.Must(conv.ResumeRun(ctx, agent.ResumeRequest{RunID: runID, IdempotencyKey: "resume-after-elision"}))(t)
			}
			mustWaitStatus(t, ctx, run, agentschema.ResultCompleted)
			for s := 1; s <= 18; s++ {
				if executions[s] != 1 {
					t.Fatalf("source %d executed %d times", s, executions[s])
				}
			}
			if mode == "summary_only" {
				if summaries == 0 || sawElision {
					t.Fatalf("baseline: summaries=%d elision=%v", summaries, sawElision)
				}
				return
			}
			if (!protectedGrowth && summaries != 0) || (protectedGrowth && summaries == 0) || !sawElision {
				t.Fatalf("Elision mismatch: summaries=%d elision=%v", summaries, sawElision)
			}
			before, err := conv.Inspect(ctx, agent.Text("Continue"))
			if err != nil || before.ElisionMetrics.ResultsElided == 0 {
				t.Fatalf("inspection=%+v err=%v", before.ElisionMetrics, err)
			}
			owner, conv = reopenTestSession(t, ctx, owner, def, store, "elision-recovery")
			after, err := conv.Inspect(ctx, agent.Text("Continue"))
			if err != nil || !reflect.DeepEqual(before.ModelRequest.Messages, after.ModelRequest.Messages) {
				t.Fatalf("cold Elision projection differs: %v", err)
			}
			if mode != "summary_failure" {
				if compacted, err := conv.Compact(ctx, compaction.CompactionRequest{Force: true}); err != nil || !compacted.Changed || !summarySawElision {
					t.Fatalf("summary did not consume elided source: changed=%v elision=%v err=%v", compacted.Changed, summarySawElision, err)
				}
			} else if !containsMsgText(after.ModelRequest.Messages, "[Earlier tool output elided;") || !summarySawElision {
				t.Fatal("summary failure reverted committed Elision")
			}
			fresh := testkit.Must(owner.Session(ctx, agentsession.Named("elision-new-conversation")))(t)
			if insp, err := fresh.Inspect(ctx, agent.Text("New task")); err != nil || insp.ElisionMetrics.ResultsElided != 0 || containsMsgText(insp.ModelRequest.Messages, "Earlier tool") {
				t.Fatalf("new conversation inherited Elision: %+v %v", insp.ElisionMetrics, err)
			}
		})
	}
}
