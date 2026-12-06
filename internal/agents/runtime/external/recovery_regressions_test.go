package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type cancellingHostTool struct {
	name   string
	cancel context.CancelFunc
}

func (tool cancellingHostTool) Info(context.Context) (*agentschema.ToolInfo, error) {
	return &agentschema.ToolInfo{Name: tool.name, Desc: "Cancels mid-execution without a receipt."}, nil
}

func (tool cancellingHostTool) Run(context.Context, string, ...agenttool.ToolOption) (agentschema.ToolResult, error) {
	tool.cancel()
	return agentschema.ToolResult{}, context.Canceled
}

func TestInterruptedOperationAllowsConfigChangeAndExplicitResume(t *testing.T) {
	service, request, _ := operationFixture(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(context.Canceled)
	request.Adapter = adapterFunc(func(ctx context.Context, _ Input, host Host) (Result, error) {
		args, _ := json.Marshal(map[string]string{"path": "chapter1.md", "content": "Draft"})
		if res, err := host.CallTool(ctx, ToolCall{ID: "w1", Name: "write", Arguments: args}); err != nil || !res.Success {
			t.Fatalf("write failed: %+v %v", res, err)
		}
		cancel(ErrSuspended)
		return Result{Text: "Paused"}, ctx.Err()
	})
	first, err := service.Start(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if outcome := first.Wait(ctx); outcome.Status != agentrun.OutcomeSuspended {
		t.Fatalf("first outcome = %+v, want suspended", outcome)
	}

	// Bump runtimeConfigRevision from 1 -> 2 while latest op is Interrupted.
	snap, ok := request.Session.RuntimeConfig()
	if !ok {
		t.Fatal("missing runtime config")
	}
	nextCfg := snap.Config.Clone()
	nextCfg.Runtime.Codex.Model = "fixture-model-v2"
	updated, err := request.Session.SetRuntimeConfig(nextCfg, snap.Revision)
	if err != nil {
		t.Fatal(err)
	}

	// Explicit resume across a different ConfigRevision must succeed and inherit PriorMutations.
	resumedHistory, err := PrepareHistory(t.Context(), request.Session, string(first.Receipt().OperationID))
	if err != nil {
		t.Fatal(err)
	}
	if len(resumedHistory.PriorMutations) != 1 || resumedHistory.PriorMutations[0].Target != "chapter1.md" {
		t.Fatalf("PriorMutations = %+v, want [chapter1.md]", resumedHistory.PriorMutations)
	}
	resumeReq := request
	resumeReq.Revision = updated.Revision
	resumeReq.PreparedCursor = resumedHistory.Cursor
	resumeReq.ContinuesOperationID = resumedHistory.ContinuesOperationID
	resumeReq.Input.Selection = updated.Engine()
	resumeReq.CommandID, resumeReq.Fingerprint, resumeReq.Metadata.MessageID = "resume-1", "resume-1", "resume-1-in"
	ctx2, cancel2 := context.WithCancelCause(t.Context())
	defer cancel2(context.Canceled)
	resumeReq.Adapter = adapterFunc(func(context.Context, Input, Host) (Result, error) {
		cancel2(ErrSuspended)
		return Result{Text: "Paused again"}, ctx2.Err()
	})
	second, err := service.Start(ctx2, resumeReq)
	if err != nil {
		t.Fatalf("resume across ConfigRevision failed: %v", err)
	}
	if outcome := second.Wait(ctx2); outcome.Status != agentrun.OutcomeSuspended {
		t.Fatalf("second outcome = %+v, want suspended", outcome)
	}

	// Bump revision again (2 -> 3) and send a fresh post-abort input (continuesOperationID == "").
	nextCfg.Runtime.Codex.Model = "fixture-model-v3"
	updated, err = request.Session.SetRuntimeConfig(nextCfg, updated.Revision)
	if err != nil {
		t.Fatal(err)
	}
	freshHistory, err := PrepareHistory(t.Context(), request.Session, "")
	if err != nil {
		t.Fatal(err)
	}
	if freshHistory.ContinuesOperationID != "" || len(freshHistory.PriorMutations) != 0 {
		t.Fatalf("fresh turn leaked prior continuation: id=%q mutations=%+v", freshHistory.ContinuesOperationID, freshHistory.PriorMutations)
	}
	freshReq := request
	freshReq.Revision = updated.Revision
	freshReq.PreparedCursor = freshHistory.Cursor
	freshReq.ContinuesOperationID = ""
	freshReq.Input.Selection = updated.Engine()
	freshReq.CommandID, freshReq.Fingerprint, freshReq.Metadata.MessageID = "fresh-1", "fresh-1", "fresh-1-in"
	freshReq.Adapter = adapterFunc(func(context.Context, Input, Host) (Result, error) {
		return Result{Text: "Fresh reply"}, nil
	})
	third, err := service.Start(t.Context(), freshReq)
	if err != nil {
		t.Fatalf("fresh turn after interruption + config bump failed: %v", err)
	}
	if outcome := third.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("third outcome = %+v, want completed", outcome)
	}
}

func TestReconcileAndSettleAbortedUnblockNonReconcilableHostTools(t *testing.T) {
	cases := []struct {
		name       string
		toolName   string
		capability string
		scope      agenttool.ToolMutationScope
		recovery   agenttool.ToolRecoveryClass
	}{
		{name: "non_idempotent_image", toolName: "generate_image", capability: config.AgentToolImageGeneration, scope: agenttool.ToolMutationWorkspace, recovery: agenttool.ToolRecoveryNonIdempotent},
		{name: "reconcilable_lore", toolName: "write_lore_items", capability: config.AgentToolLoreWrite, scope: agenttool.ToolMutationWorkspace, recovery: agenttool.ToolRecoveryReconcilable},
		{name: "reconcilable_config", toolName: "config_apply", capability: config.AgentToolConfigApply, scope: agenttool.ToolMutationConfig, recovery: agenttool.ToolRecoveryReconcilable},
		{name: "pre_commit_write", toolName: "write", capability: config.AgentToolWorkspaceWrite, scope: agenttool.ToolMutationWorkspace, recovery: agenttool.ToolRecoveryReconcilable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service, request, workspace := operationFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request.ToolPolicy.ToolSettings[tc.capability] = true
			execClass := agenttool.ToolExecutionWorkspaceExclusive
			postCheck := agenttool.ToolPostCheckNone
			if tc.scope == agenttool.ToolMutationConfig {
				execClass = agenttool.ToolExecutionConfigExclusive
				postCheck = agenttool.ToolPostCheckConfigRevision
			}
			def := agenttool.ToolDefinition{
				Tool: cancellingHostTool{name: tc.toolName, cancel: cancel},
				Descriptor: agenttool.ToolDescriptor{
					Source: agenttool.ToolSourceWrite, Capability: tc.capability,
					Execution: execClass, MutationScope: tc.scope, PostCheck: postCheck, Recovery: tc.recovery,
					ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultProtected,
					Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 4096,
				},
			}
			replaced := false
			for i, existing := range request.Definitions {
				info, _ := existing.Tool.Info(ctx)
				if info != nil && info.Name == tc.toolName {
					request.Definitions[i] = def
					replaced = true
				}
			}
			if !replaced {
				request.Definitions = append(request.Definitions, def)
			}
			request.Adapter = adapterFunc(func(ctx context.Context, _ Input, host Host) (Result, error) {
				_, err := host.CallTool(ctx, ToolCall{ID: "call-1", Name: tc.toolName, Arguments: json.RawMessage(`{}`)})
				return Result{}, err
			})
			op, err := service.Start(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeSuspended {
				t.Fatalf("outcome = %+v, want suspended", outcome)
			}

			// Reconcile must settle the interrupted mutation with hostToolResultUnknown.
			if err := Reconcile(t.Context(), request.Session, workspace, request.AttachmentRoot); err != nil {
				t.Fatal(err)
			}
			if err := request.Session.ReadExternal(t.Context(), func(state session.ExternalState) error {
				if err := state.Projection.RequireIdle(); err != nil {
					return err
				}
				for _, tool := range state.Projection.Operations[string(op.Receipt().OperationID)].Tools {
					rec, err := state.Read(*tool.Finished)
					if err != nil {
						return err
					}
					var finished externaljournal.FinishedTool
					if err := json.Unmarshal(rec.Data, &finished); err != nil {
						return err
					}
					if finished.Success || finished.Result != hostToolResultUnknown {
						return fmt.Errorf("unexpected finished tool: %+v", finished)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}

	// SettleAborted closes both pending ask and unconfirmed mutating tools together.
	service, request, workspace := operationFixture(t)
	askStarted, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-abort", 1, externaljournal.StartedTool{
		ExecutionID: "ask-1", Tool: "ask", Recovery: externaljournal.ReadOnly,
		Arguments: json.RawMessage(`{"questions":[{"id":"q","prompt":"Confirm?"}]}`),
	})
	imgStarted, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-abort", 1, externaljournal.StartedTool{
		ExecutionID: "img-1", Tool: "generate_image", Recovery: externaljournal.NonReplayable,
		Arguments: json.RawMessage(`{"prompt":"harbor"}`),
	})
	accepted, _ := externaljournal.NewRecord(externaljournal.OperationAccepted, "op-abort", 1, externaljournal.Accepted{
		CommandID: "cmd-abort", Fingerprint: "fp-abort", Runtime: request.Input.Selection, InputMessageID: "in-abort",
	})
	if err := request.Session.UpdateExternal(t.Context(), 1, func(session.ExternalState) (session.ExternalTransaction, error) {
		return session.ExternalTransaction{
			Records:  []externaljournal.Record{accepted, askStarted, imgStarted},
			Message:  agentschema.UserMessage("Generate cover"),
			Metadata: session.MessageMetadata{MessageID: "in-abort"},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := service.SettleAborted(t.Context(), request.ProjectID, request.Session, workspace, request.AttachmentRoot); err != nil {
		t.Fatal(err)
	}
	if err := request.Session.ReadExternal(t.Context(), func(state session.ExternalState) error {
		return state.Projection.RequireIdle()
	}); err != nil {
		t.Fatalf("SettleAborted left session busy: %v", err)
	}
}

func TestInterruptedSettledTurnNeverBindsCacheAndReplaysAskAnswer(t *testing.T) {
	service, request, _ := operationFixture(t)
	cacheRoot := t.TempDir()
	pending := make(chan *session.AskInteraction, 1)
	request.Emit = func(event agentrun.Event) {
		if event.Type == "ask_pending" {
			pending <- event.Data.(*session.AskInteraction)
		}
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(context.Canceled)
	var seenInputs []Input
	adapter := adapterFunc(func(ctx context.Context, input Input, host Host) (Result, error) {
		seenInputs = append(seenInputs, input)
		if len(seenInputs) == 1 {
			_, _ = host.CallTool(ctx, ToolCall{
				ID: "ask-call", Name: "ask",
				Arguments: json.RawMessage(`{"questions":[{"id":"tone","prompt":"Which tone?"}]}`),
			})
			// Simulate Codex turn/completed(status: "interrupted") returning Settled: true.
			return Result{SessionID: "provider-thread-1", Settled: true}, context.Canceled
		}
		return Result{SessionID: "provider-thread-2", Text: "Used noir tone.", Settled: true}, nil
	})
	request.Runtime = &Runtime{
		Selection: request.Input.Selection,
		CacheRoot: cacheRoot,
		Acquire:   func(context.Context) (Adapter, func(), error) { return adapter, func() {}, nil },
	}
	op1, err := service.Start(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan agentrun.Outcome, 1)
	go func() {
		defer func() {
			if value := recover(); value != nil {
				done <- agentrun.NewOutcome(agentrun.OutcomeFailed, fmt.Errorf("test worker panic: %v", value), "", "", "")
			}
		}()
		done <- op1.Wait(ctx)
	}()
	ask := <-pending
	cancel(ErrSuspended)
	if outcome := <-done; outcome.Status != agentrun.OutcomeSuspended {
		t.Fatalf("first outcome = %+v, want suspended", outcome)
	}

	// Answer the ask after interruption, then resume.
	if _, err := service.Interactions.Resolve(t.Context(), request.ProjectID, request.Session, ask.ID, []conversation.HostAskAnswer{{QuestionID: "tone", CustomInput: "Noir"}}, nil); err != nil {
		t.Fatal(err)
	}
	history, err := PrepareHistory(t.Context(), request.Session, string(op1.Receipt().OperationID))
	if err != nil {
		t.Fatal(err)
	}
	resumeReq := request
	resumeReq.CommandID, resumeReq.Fingerprint, resumeReq.Metadata.MessageID = "resume-ask", "resume-ask", "resume-ask-in"
	resumeReq.PreparedCursor = history.Cursor
	resumeReq.ContinuesOperationID = history.ContinuesOperationID
	resumeReq.SourceBoundary = fmt.Sprint(history.ContextCursor)
	resumeReq.LoadHistory = history.Messages
	resumeReq.Input.Text = "Continue the accepted task."
	op2, err := service.Start(t.Context(), resumeReq)
	if err != nil {
		t.Fatal(err)
	}
	if outcome := op2.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("resume outcome = %+v, want completed", outcome)
	}
	if len(seenInputs) != 2 {
		t.Fatalf("adapter calls = %d, want 2", len(seenInputs))
	}
	if seenInputs[1].SessionID != "" {
		t.Fatalf("interrupted turn reused stale provider session %q", seenInputs[1].SessionID)
	}
	encoded, _ := json.Marshal(seenInputs[1].History)
	if !strings.Contains(string(encoded), "Noir") {
		t.Fatalf("rebuilt history dropped confirmed ask answer: %s", encoded)
	}
}

func TestForcedCheckpointCompactionSavesStandaloneCheckpointAndInvalidatesBinding(t *testing.T) {
	for _, kind := range []config.RuntimeID{config.RuntimeAntigravity, config.RuntimeGrok} {
		t.Run(string(kind), func(t *testing.T) {
			service, request, _ := operationFixture(t)
			cacheRoot := t.TempDir()
			snap, _ := request.Session.RuntimeConfig()
			nextCfg := snap.Config.Clone()
			nextCfg.Runtime = &config.RuntimeSelection{Kind: kind}
			if kind == config.RuntimeAntigravity {
				nextCfg.Runtime.Antigravity = &config.AntigravityRuntimeSettings{Model: "ag-model"}
			} else {
				nextCfg.Runtime.Grok = &config.GrokRuntimeSettings{Model: "grok-model"}
			}
			updated, err := request.Session.SetRuntimeConfig(nextCfg, snap.Revision)
			if err != nil {
				t.Fatal(err)
			}
			var turnInputs []Input
			summaryCalls := 0
			adapter := adapterFunc(func(_ context.Context, input Input, _ Host) (Result, error) {
				if input.Mode == OperationSummarize {
					summaryCalls++
					return Result{Text: "Earlier harbor clues summarized."}, nil
				}
				turnInputs = append(turnInputs, input)
				return Result{SessionID: fmt.Sprintf("sess-%d", len(turnInputs)), Text: fmt.Sprintf("Reply %d", len(turnInputs)), Settled: true}, nil
			})
			rt := &Runtime{
				Selection: updated.Engine(),
				CacheRoot: cacheRoot,
				Acquire:   func(context.Context) (Adapter, func(), error) { return adapter, func() {}, nil },
			}
			// Run 2 short completed turns so a real binding.json is cached.
			for i := 1; i <= 2; i++ {
				h, err := PrepareHistory(t.Context(), request.Session, "")
				if err != nil {
					t.Fatal(err)
				}
				req := request
				req.Revision = updated.Revision
				req.PreparedCursor = h.Cursor
				req.SourceBoundary = fmt.Sprint(h.ContextCursor)
				req.LoadHistory = h.Messages
				req.Checkpoint = h.Checkpoint
				req.Runtime = rt
				req.Input.Selection = updated.Engine()
				req.Input.Text = fmt.Sprintf("Turn %d message", i)
				req.Message = *agentschema.UserMessage(req.Input.Text)
				req.CommandID = fmt.Sprintf("turn-%d", i)
				req.Fingerprint, req.Metadata.MessageID = req.CommandID, req.CommandID+"-in"
				op, err := service.Start(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				if outcome := op.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted {
					t.Fatalf("turn %d outcome = %+v", i, outcome)
				}
			}
			if turnInputs[1].SessionID != "sess-1" || len(turnInputs[1].History) != 0 {
				t.Fatalf("turn 2 did not reuse aligned provider session: %+v", turnInputs[1])
			}
			var incarnation string
			_ = request.Session.ReadExternal(t.Context(), func(state session.ExternalState) error {
				incarnation = state.Incarnation
				return nil
			})
			cacheDir, err := rt.cacheDir(request.ProjectID + "/" + request.Session.ID + "/" + incarnation)
			if err != nil {
				t.Fatal(err)
			}
			bindingPath := filepath.Join(cacheDir, "binding.json")
			if _, err := os.Stat(bindingPath); err != nil {
				t.Fatalf("expected binding.json before compaction: %v", err)
			}

			// Manual compaction forces summary on short history, writes standalone
			// externaljournal.ContextCheckpoint, and deletes binding.json.
			runCompact := func() (bool, string) {
				t.Helper()
				h, err := PrepareHistory(t.Context(), request.Session, "")
				if err != nil {
					t.Fatal(err)
				}
				cReq := request
				cReq.Revision = updated.Revision
				cReq.Runtime = rt
				cReq.Input.Selection = updated.Engine()
				cReq.SourceBoundary = fmt.Sprint(h.ContextCursor)
				cReq.LoadHistory = h.Messages
				cReq.Checkpoint = h.Checkpoint
				res, err := CompactSession(t.Context(), cReq, func(ctx context.Context, prep HistoryPreparation) (Input, error) {
					prep.Checkpoint = cReq.Checkpoint
					prep.SaveCheckpoint = func(ckpt externaljournal.Checkpoint) error {
						return SaveStandaloneCheckpoint(ctx, request.Session, ckpt)
					}
					return prep.Prepare(ctx)
				})
				if err != nil {
					t.Fatal(err)
				}
				if res.RuntimeManaged {
					t.Fatal("checkpoint fallback must report RuntimeManaged=false")
				}
				return res.Triggered, res.SkippedReason
			}
			if triggered, skipped := runCompact(); !triggered || skipped != "" {
				t.Fatalf("first manual compaction: triggered=%t skipped=%q", triggered, skipped)
			}
			if _, err := os.Stat(bindingPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("binding.json was not invalidated: %v", err)
			}
			// Immediate repeat with no new turns reports no_progress without summarizing again.
			if triggered, skipped := runCompact(); triggered || skipped != "no_progress" || summaryCalls != 1 {
				t.Fatalf("repeat compaction: triggered=%t skipped=%q summaryCalls=%d", triggered, skipped, summaryCalls)
			}

			// Next normal turn must rebuild using the saved standalone checkpoint + latest reply.
			h, err := PrepareHistory(t.Context(), request.Session, "")
			if err != nil {
				t.Fatal(err)
			}
			if h.Checkpoint == nil || h.Checkpoint.Summary != "Earlier harbor clues summarized." {
				t.Fatalf("normal turn did not read standalone checkpoint: %+v", h.Checkpoint)
			}
			req3 := request
			req3.Revision = updated.Revision
			req3.PreparedCursor = h.Cursor
			req3.SourceBoundary = fmt.Sprint(h.ContextCursor)
			req3.LoadHistory = h.Messages
			req3.Checkpoint = h.Checkpoint
			req3.Runtime = rt
			req3.Input.Selection = updated.Engine()
			req3.Input.Text = "Turn 3 message"
			req3.Message = *agentschema.UserMessage(req3.Input.Text)
			req3.CommandID, req3.Fingerprint, req3.Metadata.MessageID = "turn-3", "turn-3", "turn-3-in"
			op3, err := service.Start(t.Context(), req3)
			if err != nil {
				t.Fatal(err)
			}
			if outcome := op3.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted {
				t.Fatalf("turn 3 outcome = %+v", outcome)
			}
			got3 := turnInputs[2]
			if got3.SessionID != "" {
				t.Fatalf("turn 3 resumed uncompacted session %q", got3.SessionID)
			}
			wantHistory := []string{"Canonical conversation checkpoint:\nEarlier harbor clues summarized.", "Reply 2"}
			gotTexts := make([]string, len(got3.History))
			for i, m := range got3.History {
				gotTexts[i] = m.Text
			}
			if !reflect.DeepEqual(gotTexts, wantHistory) {
				t.Fatalf("turn 3 rebuilt history = %v, want %v", gotTexts, wantHistory)
			}
		})
	}
}
