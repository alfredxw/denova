package toolresult_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	agentconversation "denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/agents/toolresult"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func TestToolContextRecoveryAndMalformedArguments(t *testing.T) {
	t.Parallel()
	call := func(id, name, args string) agentschema.ToolCall {
		return agentschema.ToolCall{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: name, Arguments: args}}
	}

	// Missing tool result gets deterministic unknown-effect recovery.
	msgs := []*agentschema.Message{agentschema.UserMessage("update"), agentschema.AssistantMessage("", []agentschema.ToolCall{call("c1", "write", `{"path":"ch.md"}`)}), agentschema.UserMessage("continue")}
	first := toolresult.ApplyContextPolicy(msgs, toolresult.ContextPolicy{Enabled: false})
	second := toolresult.ApplyContextPolicy(first, toolresult.ContextPolicy{Enabled: false})
	if len(first) != 4 || len(second) != 4 || first[2].ToolCallID != "c1" || first[2].ToolName != "write" ||
		first[2].ToolResult.SyntheticReason != agentschema.ToolSyntheticEffectUnknown || second[2].Content != first[2].Content {
		t.Fatalf("unknown effect recovery: %#v", first)
	}
	var payload struct {
		Schema, Status string
		AutomaticRetry bool `json:"automatic_retry"`
	}
	if err := json.Unmarshal([]byte(first[2].Content), &payload); err != nil || payload.Schema != "agent.tool_result.recovery.v1" || payload.Status != "effect_unknown" || payload.AutomaticRetry {
		t.Fatalf("payload=%+v err=%v", payload, err)
	}

	// Parallel batch completes only missing half.
	par := toolresult.ApplyContextPolicy([]*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{call("r1", "read", `{"path":"a.md"}`), call("w1", "write", `{"path":"b.md"}`)}),
		agentschema.ToolMessage(agentschema.TextToolResult("read ok"), "r1", agentschema.WithToolName("read")),
	}, toolresult.ContextPolicy{Enabled: true})
	if len(par) != 3 || !toolresult.IsUnknownEffectResult(par[1].Content) || par[2].Content != "read ok" {
		t.Fatalf("parallel=%#v", par)
	}

	// Recoverable malformed arguments normalized to {}.
	mal := toolresult.ApplyContextPolicy([]*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{call("m1", "read", `[`)}),
		agentschema.ToolMessage(agenttool.SyntheticToolResult(agentschema.ToolResultError, agentschema.ToolSyntheticInvalidArguments, `{"error":{"code":"invalid_arguments","received_arguments":"["}}`), "m1", agentschema.WithToolName("read")),
	}, toolresult.ContextPolicy{Enabled: true})
	if len(mal) != 2 || mal[0].ToolCalls[0].Function.Arguments != `{}` || !strings.Contains(mal[1].Content, `"received_arguments":"["`) {
		t.Fatalf("malformed=%#v", mal)
	}

	// Reused call ID scoped to its assistant batch.
	reused := toolresult.ApplyContextPolicy([]*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{call("dup", "write", `{"path":"one.md"}`)}),
		agentschema.UserMessage("next"),
		agentschema.AssistantMessage("", []agentschema.ToolCall{call("dup", "read", `{"path":"two.md"}`)}),
		agentschema.ToolMessage(agentschema.TextToolResult("second"), "dup"),
	}, toolresult.ContextPolicy{Enabled: true})
	if len(reused) != 5 || !toolresult.IsUnknownEffectResult(reused[1].Content) || reused[1].ToolName != "write" || reused[4].ToolName != "read" || reused[4].Content != "second" {
		t.Fatalf("reused=%#v", reused)
	}

	// Canonical session history projects unknown tool effect into next model context.
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.Create("recovery")
	if err != nil {
		t.Fatal(err)
	}
	_ = sess.Append(agentschema.UserMessage("update"))
	_ = sess.AppendContextMessage(agentschema.AssistantMessage("", []agentschema.ToolCall{call("canon", "write", `{"path":"ch.md"}`)}))
	conv := agentconversation.NewSessionConversationForAgent(sess, &config.Config{}, agentrun.AgentKindIDE)
	proj, err := conv.AssembleModelContext(context.Background(), "", agentcontext.ModelContextInput{UserMessage: "next", Budget: conv.ModelContextBudget()})
	if err != nil || len(proj.Messages) < 4 || proj.Messages[2].ToolCallID != "canon" || !toolresult.IsUnknownEffectResult(proj.Messages[2].Content) {
		t.Fatalf("canonical projection=%#v err=%v", proj.Messages, err)
	}
}
