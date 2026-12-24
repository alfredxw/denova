package canonical

import (
	"strings"
	"testing"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestValidateContextCommitBatchesAndProtocolIdentity(t *testing.T) {
	state := agenthistory.NewContextStateMessage(agentschema.ContextFragment{
		Source: "test.workspace", Purpose: "workspace state", Resource: "workspace", Revision: "r1",
		StateID: "workspace", Stability: agentschema.ContextSessionState, Placement: agentschema.ContextStateMessage,
		Rendering: agentschema.ContextRenderVerbatim, Content: "workspace", HardLimit: 64 << 10,
	}, strings.Repeat("a", 64), "initialize", "")
	call := agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "call-1", Type: "function", Function: agentschema.FunctionCall{Name: "inspect", Arguments: `{}`}}})
	result := agentschema.ToolMessage(agentschema.TextToolResult("complete"), "call-1", agentschema.WithToolName("inspect"))
	completion := agentschema.UserMessage("child result")
	completion.TaskCompletion = &agentschema.TaskCompletionMessageMeta{CompletionID: "c1", Author: "researcher", Recipient: "parent"}
	continuation := agentschema.UserMessage("Submit remaining")
	continuation.Extra = map[string]any{agentschema.ExtraKeyAgentContinuation: true}
	prose := agentschema.AssistantMessage("Gate is open.", nil)

	toVals := func(ms []*agentschema.Message) []agentschema.Message {
		out := make([]agentschema.Message, len(ms))
		for i, m := range ms {
			out[i] = *m.Clone()
		}
		return out
	}
	for _, valid := range [][]*agentschema.Message{{state}, {call, result}, {completion}, {prose, continuation}} {
		if err := ValidateContextCommit(ContextCommitRequest{Identity: CommitIdentity{Stage: CommitContext}, Messages: toVals(valid)}); err != nil {
			t.Fatalf("valid batch rejected: %v", err)
		}
	}
	for _, invalid := range [][]*agentschema.Message{
		{agentschema.UserMessage("req")}, {call},
		{call, agentschema.ToolMessage(agentschema.TextToolResult("ok"), "call-2")},
		{agentschema.UserMessage("no-id")}, {state, completion},
		{continuation}, {prose}, {prose, agentschema.UserMessage("req")}, {prose, result},
	} {
		if ValidateContextCommitMessages(invalid) == nil {
			t.Fatalf("invalid batch accepted: %#v", invalid)
		}
	}
	for _, badReq := range []ContextCommitRequest{
		{Identity: CommitIdentity{Stage: CommitOutput}, Messages: toVals([]*agentschema.Message{completion})},
		{Identity: CommitIdentity{Stage: CommitContext}, Sequence: -1, Messages: toVals([]*agentschema.Message{completion})},
	} {
		if ValidateContextCommit(badReq) == nil {
			t.Fatal("invalid context commit identity accepted")
		}
	}
}
