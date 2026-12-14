package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentengine "github.com/alfredxw/denova/agent/engine"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

type lostToolResultStore struct{ agentsession.Store }

type lostToolResultLog struct{ agentsession.Log }

func (store lostToolResultStore) Open(ctx context.Context, key agentsession.Key) (agentsession.Log, error) {
	log, err := store.Store.Open(ctx, key)
	return lostToolResultLog{log}, err
}

func (log lostToolResultLog) Append(ctx context.Context, expected agentsession.Revision, records ...agentsession.Record) (agentsession.Revision, error) {
	for _, record := range records {
		if record.Kind == turnToolRecord {
			var fact agentengine.PersistedTool
			if err := json.Unmarshal(record.Data, &fact); err != nil {
				return expected, err
			}
			if fact.Result != nil {
				return expected, agentsession.ErrCommitUnknown
			}
		}
	}
	return log.Log.Append(ctx, expected, records...)
}

func TestUnconfirmedWriteRequiresVerificationBeforeAnyNewModelCall(t *testing.T) {
	store := agentsession.Memory()
	var executions atomic.Int32
	tool := testToolDefinition(&functionTool{name: "write", run: func(context.Context, string) (string, error) {
		executions.Add(1)
		return "effect applied", nil
	}})
	tool.Descriptor.Execution, tool.Descriptor.Source = agenttool.ToolExecutionSessionExclusive, agenttool.ToolSourceWrite
	tool.Descriptor.MutationScope, tool.Descriptor.PostCheck = agenttool.ToolMutationExternal, agenttool.ToolPostCheckExternalReceipt
	tool.Descriptor.Recovery = agenttool.ToolRecoveryNonIdempotent
	tools, err := agenttool.StaticTools(tool)
	if err != nil {
		t.Fatal(err)
	}
	policy := &permissionResolutionInvariantPolicy{decision: agentpermission.PermissionResolvedDecision{Allowed: true}}
	definition := agentengine.Definition{Name: "test", Permission: policy, Tools: tools, Model: &lifecycleModel{responses: []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "provider-reused", Type: "function", Function: agentschema.FunctionCall{Name: "write", Arguments: `{"target":"remote"}`}}}),
	}}}
	owner, err := New(context.Background(), definition, WithSessionStore(lostToolResultStore{store}))
	if err != nil {
		t.Fatal(err)
	}
	session, err := owner.Session(context.Background(), agentsession.Named("unknown-write"))
	if err != nil {
		t.Fatal(err)
	}
	run, err := session.Run(context.Background(), agentschema.Text("apply operation"))
	if err != nil {
		t.Fatal(err)
	}
	permissionID := waitPermissionInteractionID(t, run)
	if err := run.Respond(context.Background(), permissionID, agentinteraction.InteractionResponse{Permission: agentinteraction.PermissionAllowOnce}); err != nil {
		t.Fatal(err)
	}
	if result, err := run.Wait(context.Background()); !errors.Is(err, agentsession.ErrCommitUnknown) || result.Status != agentschema.ResultSuspended {
		t.Fatalf("uncertain result=%#v error=%v", result, err)
	}
	_ = owner.Close(context.Background())
	model := &lifecycleModel{responses: []*agentschema.Message{agentschema.AssistantMessage("verified", nil), agentschema.AssistantMessage("steered", nil)}}
	definition.Model = model
	owner, err = New(context.Background(), definition, WithSessionStore(store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	session, err = owner.Session(context.Background(), agentsession.Named("unknown-write"))
	if err != nil {
		t.Fatal(err)
	}
	attached, _, err := session.AttachRun(context.Background(), run.ID())
	if err != nil {
		t.Fatal(err)
	}
	questions := attached.pendingInteractionRequests()
	if len(questions) != 1 || questions[0].Verification == nil || questions[0].Verification.Tool != "write" {
		t.Fatalf("verification missing: %#v", questions)
	}
	resumed, err := session.ResumeRun(context.Background(), ResumeRequest{RunID: run.ID(), IdempotencyKey: "resume"})
	if err != nil {
		t.Fatal(err)
	}
	// Observing the replayed question proves that the recovery gate is active.
	for event := range resumed.Events() {
		if _, ok := event.Payload.(agentevent.InteractionRequested); ok {
			break
		}
	}
	if _, err := resumed.Steer(context.Background(), agentschema.Text("continue now")); err != nil {
		t.Fatal(err)
	}
	unknown := agentinteraction.InteractionResponse{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "effect", Values: []string{"unknown"}}}}
	if err := resumed.Respond(context.Background(), questions[0].ID, unknown); err != nil {
		t.Fatal(err)
	}
	if len(model.calls()) != 0 || executions.Load() != 1 || len(resumed.pendingInteractionRequests()) != 1 {
		t.Fatal("unknown effect gate was bypassed")
	}
	verified := agentinteraction.InteractionResponse{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "effect", Values: []string{"executed"}}}}
	if err := resumed.Respond(context.Background(), questions[0].ID, verified); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if result, err := resumed.Wait(ctx); err != nil || result.Status != agentschema.ResultCompleted {
		t.Fatalf("result=%#v error=%v", result, err)
	}
	if executions.Load() != 1 {
		t.Fatalf("external effect repeated %d times", executions.Load())
	}
	calls := model.calls()
	if len(calls) != 2 || !strings.Contains(calls[0][2].Content, "Original result details are unavailable") {
		t.Fatalf("verification projection=%#v", calls)
	}
}

func TestSuspendWaitsForToolAndReleasesFileLease(t *testing.T) {
	store := agentsession.Memory()
	started, stopping, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var executions atomic.Int32
	tool := testToolDefinition(&functionTool{name: "write", run: func(ctx context.Context, _ string) (string, error) {
		executions.Add(1)
		close(started)
		<-agenttool.ToolSteeringDone(ctx)
		close(stopping)
		<-release
		return "confirmed effect", nil
	}})
	toolset, err := agenttool.StaticTools(tool)
	if err != nil {
		t.Fatal(err)
	}
	definition := agentengine.Definition{Name: "test", Model: &lifecycleModel{responses: []*agentschema.Message{agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "call", Type: "function", Function: agentschema.FunctionCall{Name: "write", Arguments: `{}`}}})}}, Tools: toolset}
	owner, err := New(context.Background(), definition, WithSessionStore(store))
	if err != nil {
		t.Fatal(err)
	}
	session, err := owner.Session(context.Background(), agentsession.Named("file-pause"))
	if err != nil {
		t.Fatal(err)
	}
	run, err := session.Run(context.Background(), agentschema.Text("perform work"))
	if err != nil {
		t.Fatal(err)
	}
	<-started
	paused := make(chan error, 1)
	agentasync.SafeGo(func() {
		_, err := session.SuspendAndClose(context.Background(), SuspendRequest{RunID: run.ID(), IdempotencyKey: "pause"})
		paused <- err
	}, func(err error) { paused <- err })
	<-stopping
	select {
	case err := <-paused:
		t.Fatalf("pause completed while tool could still write: %v", err)
	default:
	}
	leaseCtx, cancelLease := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelLease()
	if _, err := store.Open(leaseCtx, session.Key()); err == nil {
		t.Fatal("writer lease released before tool stopped")
	}
	close(release)
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	model := &lifecycleModel{responses: []*agentschema.Message{agentschema.AssistantMessage("done", nil)}}
	definition.Model = model
	owner, err = New(context.Background(), definition, WithSessionStore(store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	session, err = owner.Session(context.Background(), agentsession.Named("file-pause"))
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := session.ResumeRun(context.Background(), ResumeRequest{RunID: run.ID(), IdempotencyKey: "resume"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resumed.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if executions.Load() != 1 {
		t.Fatalf("tool executions=%d", executions.Load())
	}
	if calls := model.calls(); len(calls) != 1 || len(calls[0]) != 3 || calls[0][2].Content != "confirmed effect" {
		t.Fatalf("resumed model did not receive the confirmed tool result: %#v", calls)
	}
}

func TestAskAnswerSurvivesSuspensionAndReopen(t *testing.T) {
	store := newObservingSessionStore()
	var executions atomic.Int32
	tool := testToolDefinition(&functionTool{name: "ask", run: func(ctx context.Context, _ string) (string, error) {
		executions.Add(1)
		answer, err := agentinteraction.RequestInteraction(ctx, agentinteraction.InteractionRequest{ID: "ask-" + agentexecution.CurrentToolExecutionID(ctx), Kind: agentinteraction.InteractionAsk,
			Questions: []agentinteraction.InteractionQuestion{{ID: "name", Prompt: "Name?", AllowFreeText: true}}})
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(answer)
		return string(encoded), err
	}})
	tool.Descriptor.Capability, tool.Descriptor.Execution, tool.Descriptor.Steering = "ask", agenttool.ToolExecutionInteractiveWait, agenttool.SteeringInterruptibleWait
	toolset, err := agenttool.StaticTools(tool)
	if err != nil {
		t.Fatal(err)
	}
	definition := agentengine.Definition{Name: "test", Model: &lifecycleModel{responses: []*agentschema.Message{agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "call", Type: "function", Function: agentschema.FunctionCall{Name: "ask", Arguments: `{}`}}})}}, Tools: toolset}
	owner, err := New(context.Background(), definition, WithSessionStore(store))
	if err != nil {
		t.Fatal(err)
	}
	session, err := owner.Session(context.Background(), agentsession.Named("ask-pause"))
	if err != nil {
		t.Fatal(err)
	}
	run, err := session.Run(context.Background(), agentschema.Text("choose"))
	if err != nil {
		t.Fatal(err)
	}
	var question agentinteraction.InteractionRequest
	for event := range run.Events() {
		if request, ok := event.Payload.(agentevent.InteractionRequested); ok {
			question = request.Request
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := session.SuspendAndClose(ctx, SuspendRequest{RunID: run.ID(), IdempotencyKey: "pause"}); err != nil {
		t.Fatal(err)
	}
	_ = owner.Close(context.Background())
	model := &lifecycleModel{responses: []*agentschema.Message{agentschema.AssistantMessage("done", nil)}}
	definition.Model = model
	owner, err = New(context.Background(), definition, WithSessionStore(store))
	if err != nil {
		t.Fatal(err)
	}
	session, err = owner.Session(context.Background(), agentsession.Named("ask-pause"))
	if err != nil {
		t.Fatal(err)
	}
	attached, _, err := session.AttachRun(ctx, run.ID())
	if err != nil {
		t.Fatal(err)
	}
	answer := agentinteraction.InteractionResponse{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "name", Text: "Ada"}}}
	if err := attached.Respond(ctx, question.ID, answer); err != nil {
		t.Fatal(err)
	}
	if err := attached.Respond(ctx, question.ID, answer); err != nil {
		t.Fatal(err)
	}
	if len(model.calls()) != 0 {
		t.Fatal("answer resumed execution")
	}
	if _, err := session.SuspendAndClose(ctx, SuspendRequest{RunID: run.ID(), IdempotencyKey: "close-answered"}); err != nil {
		t.Fatal(err)
	}
	_ = owner.Close(context.Background())
	owner, err = New(context.Background(), definition, WithSessionStore(store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	session, err = owner.Session(ctx, agentsession.Named("ask-pause"))
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := session.ResumeRun(ctx, ResumeRequest{RunID: run.ID(), IdempotencyKey: "resume"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resumed.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if executions.Load() != 1 {
		t.Fatalf("Ask executed again: %d", executions.Load())
	}
	calls := model.calls()
	if len(calls) != 1 || len(calls[0]) != 3 || !strings.Contains(calls[0][2].Content, "Ada") {
		t.Fatalf("answer missing from model context: %#v", calls)
	}
	if err := resumed.Respond(ctx, question.ID, agentinteraction.InteractionResponse{Cancelled: true}); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("answer rewrite error=%v", err)
	}
	request, resolution, err := session.Respond(ctx, question.ID, answer)
	if err != nil || request.ID != question.ID || len(resolution.Answers) != 1 || resolution.Answers[0].Text != "Ada" {
		t.Fatalf("repeated Session answer after reopen and settlement: request=%+v resolution=%+v error=%v", request, resolution, err)
	}
	if err := owner.Close(ctx); err != nil {
		t.Fatal(err)
	}
	definition.Model = &lifecycleModel{responses: []*agentschema.Message{agentschema.AssistantMessage("another answer", nil)}}
	owner, err = New(ctx, definition, WithSessionStore(store))
	if err != nil {
		t.Fatal(err)
	}
	session, err = owner.Session(ctx, agentsession.Named("ask-pause"))
	if err != nil {
		t.Fatal(err)
	}
	archived, found, err := session.AttachRun(ctx, run.ID())
	if err != nil || !found {
		t.Fatalf("archived Ask Run: found=%v error=%v", found, err)
	}
	if err := archived.Respond(ctx, question.ID, answer); err != nil {
		t.Fatalf("archived answer retry: %v", err)
	}
	other, err := session.Run(ctx, agentschema.Text("another task"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := other.Respond(ctx, question.ID, answer); !errors.Is(err, agentschema.ErrInteractionStale) {
		t.Fatalf("answer accepted by a different Run: %v", err)
	}
}
