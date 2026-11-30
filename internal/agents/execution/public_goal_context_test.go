package execution

import (
	"context"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/agents/agentprofile"
	agentconversation "denova/internal/agents/conversation"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	"github.com/alfredxw/denova/agent"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestNativeGoalAndCustomTurnContextReachInspectionAndRun(t *testing.T) {
	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			store, err := session.NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			sess, err := store.GetOrCreate("context")
			if err != nil {
				t.Fatal(err)
			}
			runtime := NewEphemeralRuntime()
			defer runtime.Close(context.Background())
			const style, objective, request = "Use short sentences.", "Verify the ending.", "Read the final scene."
			contract, _ := config.AgentContractForRuntimeKind(kind)
			profile := config.CustomAgentConfig{ID: "editor", Name: "Editor", Contract: contract.ID,
				ContextBindings: []config.AgentContextBinding{{ID: "style", Slot: config.AgentContextSlotTurn,
					Purpose: "Apply the author's style", Content: style, HardLimitBytes: 1024}}}
			cfg := &config.Config{ActiveCustomAgentID: profile.ID, CustomAgents: []config.CustomAgentConfig{profile}}
			model := &publicBackendTestModel{responses: []*agentschema.Message{
				agentschema.AssistantMessage("The ending is verified.", nil),
				agentschema.AssistantMessage(`{"verdict":"complete","reason":"The ending was checked.","next_instruction":""}`, nil),
			}}
			cycle := Cycle{
				Definition: agent.Definition{Key: "editor", Name: "Editor", Model: model,
					ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test", Version: 1},
					Goal:          agentlifecycle.NewGoalManager(), Context: agentprofile.ContextSource(cfg, kind)},
				Conversation: agentconversation.NewSessionConversationForAgent(sess, cfg, kind),
				Request:      agentchatRequest("check-ending", request),
				Options:      agentrun.Options{ProjectID: "project", SessionID: sess.ID, AgentKind: kind, Workspace: t.TempDir(), Mode: "agent_chat"},
			}
			if _, err := runtime.UpdateGoal(ctx, cycle.Options, agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: objective}); err != nil {
				t.Fatal(err)
			}
			inspection, err := runtime.Inspect(ctx, cycle)
			if err != nil {
				t.Fatal(err)
			}
			op, err := runtime.Start(ctx, StartRequest{Cycle: cycle})
			if err != nil {
				t.Fatal(err)
			}
			if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted {
				t.Fatalf("run outcome = %+v", outcome)
			}
			if len(model.inputs) != 2 {
				t.Fatalf("model calls = %d, want primary turn and Goal evaluation", len(model.inputs))
			}
			for _, messages := range [][]*agentschema.Message{inspection.ModelRequest.Messages, model.inputs[0]} {
				text := lastPublicBackendUserContent(messages)
				if strings.Count(text, style) != 1 || strings.Count(text, objective) != 1 || strings.Count(text, request) != 1 ||
					strings.Index(text, style) > strings.Index(text, objective) || !strings.HasSuffix(text, request) {
					t.Fatalf("unexpected model-visible turn: %q", text)
				}
			}
			if goal, _, err := runtime.Goal(ctx, cycle.Options); err != nil || goal.Status != agentgoal.GoalCompleted {
				t.Fatalf("settled Goal = %+v, err = %v", goal, err)
			}
			if messages := sess.GetMessages(); len(messages) != 2 || messages[0].Content != request {
				t.Fatalf("unexpected canonical messages: %+v", messages)
			}
		})
	}
}
