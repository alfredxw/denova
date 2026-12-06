package external

import (
	"context"
	"errors"
	"fmt"
	"testing"

	agentchat "denova/internal/agents/chat"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestNativeGuidanceIsCanonicalBeforeSubsequentWork(t *testing.T) {
	service, request, _ := operationFixture(t)
	guidance := Guidance{Request: agentchat.ChatRequest{CommandID: "live-guidance", Message: "Keep the ending"}, Count: 1, StartsNewReply: true}
	request.PrepareGuidance = func(_ context.Context, input agentchat.ChatRequest) (StartRequest, error) {
		return StartRequest{Input: Input{Text: input.Message}, Message: agentschema.Message{Role: agentschema.User, Content: input.Message}, Metadata: session.MessageMetadata{MessageID: input.CommandID + "-input"}}, nil
	}
	request.Adapter = adapterFunc(func(ctx context.Context, _ Input, host Host) (Result, error) {
		if err := host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "Original draft"}}); err != nil {
			return Result{}, err
		}
		pending := true
		controls := &Steering{Next: func(context.Context) (Guidance, bool, error) { return guidance, pending, nil }, Delivered: func(Guidance) { pending = false }}
		check := func(count int) error {
			return request.Session.ReadExternal(ctx, func(state session.ExternalState) error {
				for _, operation := range state.Projection.Operations {
					if operation.GuidanceCount != count {
						return fmt.Errorf("guidance prefix=%d, want %d", operation.GuidanceCount, count)
					}
				}
				return nil
			})
		}
		if err := controls.Deliver(ctx, host, func(context.Context, Input) error { return ErrSteerUnavailable }); err != nil || !pending {
			return Result{}, fmt.Errorf("ended native turn consumed input: %v", err)
		}
		if err := controls.Deliver(ctx, host, func(_ context.Context, input Input) error {
			if input.Text != guidance.Request.Message {
				return errors.New("prepared guidance changed")
			}
			return check(0)
		}); err != nil {
			return Result{}, err
		}
		if err := check(1); err != nil {
			return Result{}, err
		}
		if err := host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "Kept the ending"}}); err != nil {
			return Result{}, err
		}
		return Result{Text: "Original draftKept the ending", Settled: true}, nil
	})
	operation, err := service.Start(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if outcome := operation.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("outcome: %+v", outcome)
	}
	if operation.ConsumedGuidance() != 1 {
		t.Fatal("accepted guidance prefix was lost")
	}
	history, err := PrepareHistory(t.Context(), request.Session, "")
	if err != nil {
		t.Fatal(err)
	}
	messages, err := history.Messages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 4 || messages[1].Role != "assistant" || messages[1].Text != "Original draft" ||
		messages[2].Role != "user" || messages[2].Text != guidance.Request.Message ||
		messages[3].Role != "assistant" || messages[3].Text != "Kept the ending" {
		t.Fatalf("canonical guidance sequence: %+v", messages)
	}
	// Force reload from canonical facts, independent of the live operation.
	if err := service.Recover(t.Context(), request.ProjectID, request.Session); err != nil {
		t.Fatal(err)
	}
	if err := request.Session.ReadExternal(t.Context(), func(state session.ExternalState) error {
		if state.Projection.Operations[operation.id].GuidanceCount != 1 {
			return errors.New("recovery lost native guidance receipt")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
