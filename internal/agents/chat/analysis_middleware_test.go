package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/agents/prompts"
	"denova/internal/agents/toolresult"

	"github.com/alfredxw/denova/agent"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestContextAnalysisCapacityAndSafeContinuationMetadata(t *testing.T) {
	maxOutput, disableTool := 4000, false
	cfg := &config.Config{
		OpenAIContextWindowTokens: 10_000,
		AgentContexts:             config.AgentContextSettings{IDE: config.AgentContextOverride{ToolResultContextEnabled: &disableTool}},
	}
	analysis, err := BuildInspectedContextAnalysis(cfg, config.AgentKindIDE, "ide", prompts.SystemPromptComposition{}, agent.Inspection{
		ModelRequest: agentmodel.ModelRequestInspection{
			Messages: []*agentschema.Message{agentschema.UserMessage("short request")},
			Options:  agentmodel.Options{MaxTokens: &maxOutput},
		},
	})
	if err != nil || analysis.ReservedCompletionTokens != 2500 || analysis.ReservedToolResultTokens != 0 || analysis.ProjectedTokenEstimate != analysis.TokenEstimate+2500 {
		t.Fatalf("capacity analysis=%+v err=%v", analysis, err)
	}

	mcfg := providers.ModelConfig{Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses, Model: "gpt-5.6", BaseURL: "https://api.openai.com/v1"}
	cont, err := providers.NewContinuation(mcfg, []json.RawMessage{json.RawMessage(`{"id":"r1","type":"reasoning","encrypted_content":"must-not-leak"}`)})
	if err != nil {
		t.Fatal(err)
	}
	msg := agentschema.AssistantMessage("Inspecting.", []agentschema.ToolCall{{ID: "c1", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}})
	msg.ReasoningContent = "Need contents."
	msg.Extra = map[string]any{providers.ExtraKeyContinuation: cont}
	part := contextAnalysisPartFromMessage("m1", "test", "resp", msg)
	wantKinds := []string{"reasoning", "body", "tool_call", "provider_continuation"}
	if len(part.Parts) != len(wantKinds) {
		t.Fatalf("parts=%#v", part.Parts)
	}
	for i, k := range wantKinds {
		if part.Parts[i].Kind != k {
			t.Fatalf("part[%d].Kind=%q want=%q", i, part.Parts[i].Kind, k)
		}
	}
	cp := part.Parts[3]
	if strings.Contains(cp.Title+cp.Note+cp.Content, "must-not-leak") || !strings.Contains(cp.Note, "provider=openai") || !strings.Contains(cp.Note, "protocol=openai-responses") {
		t.Fatalf("unsafe or incomplete continuation part: %#v", cp)
	}
}

func TestModelContextMiddlewares(t *testing.T) {
	mws := NewModelContextMiddlewares(toolresult.ContextPolicy{Enabled: true})
	if len(mws) != 2 {
		t.Fatalf("middleware count=%d", len(mws))
	}
	if _, ok := mws[0].(*modelHistoryProjectionMiddleware); !ok {
		t.Fatalf("first=%T", mws[0])
	}
	if _, ok := mws[1].(*contextNormalizerMiddleware); !ok {
		t.Fatalf("second=%T", mws[1])
	}

	// DefaultMaxTokens applies profile cap unless explicitly overridden.
	maxMW := NewDefaultMaxTokensMiddleware(4096)
	_, defCall, _ := maxMW.BeforeModelCall(context.Background(), &agentmodel.ModelCall{}, &agentmiddleware.ModelContext{})
	_, ovCall, _ := maxMW.BeforeModelCall(context.Background(), &agentmodel.ModelCall{Options: []agentmodel.ModelOption{agentmodel.WithMaxTokens(512)}}, &agentmiddleware.ModelContext{})
	if got := agentmodel.GetCommonOptions(&agentmodel.Options{}, defCall.Options...).MaxTokens; got == nil || *got != 4096 {
		t.Fatalf("default max tokens=%v", got)
	}
	if got := agentmodel.GetCommonOptions(&agentmodel.Options{}, ovCall.Options...).MaxTokens; got == nil || *got != 512 {
		t.Fatalf("override max tokens=%v", got)
	}

	// History projection hides disabled settled tools while keeping provider reasoning and active turn tools.
	oldCall := agentschema.ToolCall{ID: "hist", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}
	curCall := agentschema.ToolCall{ID: "cur", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}
	histAns := agentschema.AssistantMessage("old answer", nil)
	histAns.ReasoningContent = "hist reasoning"
	curMsg := agentschema.AssistantMessage("", []agentschema.ToolCall{curCall})
	curMsg.ReasoningContent = "cur reasoning"
	projMW := NewModelHistoryProjectionMiddleware(toolresult.ContextPolicy{Enabled: false})
	_, projected, err := projMW.BeforeModelCall(context.Background(), &agentmodel.ModelCall{Messages: []*agentschema.Message{
		agentschema.UserMessage("old"), agentschema.AssistantMessage("", []agentschema.ToolCall{oldCall}),
		{Role: agentschema.ToolRole, ToolCallID: "hist", ToolName: "read", Content: "old res"}, histAns,
		agentschema.UserMessage("cur"), curMsg, {Role: agentschema.ToolRole, ToolCallID: "cur", ToolName: "read", Content: "cur res"},
	}}, &agentmiddleware.ModelContext{})
	if err != nil || len(projected.Messages) != 5 || projected.Messages[1].ReasoningContent != "hist reasoning" ||
		projected.Messages[3].ReasoningContent != "cur reasoning" || projected.Messages[4].ToolCallID != "cur" {
		t.Fatalf("history projection failed: %#v err=%v", projected.Messages, err)
	}

	// Context normalizer emits bounded repair metric.
	mc := &agentmiddleware.ModelContext{}
	_, norm, err := NewContextNormalizerMiddleware().BeforeModelCall(context.Background(), &agentmodel.ModelCall{Messages: []*agentschema.Message{
		agentschema.SystemMessage("s"), agentschema.AssistantMessage("", []agentschema.ToolCall{oldCall}),
	}}, mc)
	if metrics, ok := mc.ContextNormalization(); err != nil || len(norm.Messages) != 3 || !ok || metrics != (agentmiddleware.ContextNormalizationMetrics{RepairCount: 1, MessagesBefore: 2, MessagesAfter: 3}) {
		t.Fatalf("normalizer failed: len=%d metrics=%#v ok=%t err=%v", len(norm.Messages), metrics, ok, err)
	}
}
