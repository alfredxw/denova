package openaichatcompletions

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/openaiclient"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdk "github.com/openai/openai-go/v3"
)

const (
	ExtraKeyRequestID         = "openai-request-id"
	ExtraKeyProvider          = "provider"
	ExtraKeyProtocol          = "protocol"
	ExtraKeyResponseID        = "response_id"
	ExtraKeyModel             = "model"
	ExtraKeyCreated           = "created"
	ExtraKeyServiceTier       = "service_tier"
	ExtraKeySystemFingerprint = "system_fingerprint"
)

func responseMessage(resp *sdk.ChatCompletion, rawResp *http.Response, config providers.ModelConfig, reasoningField string) (*agentschema.Message, error) {
	choice, found := responseChoice(resp.Choices)
	if !found {
		return nil, nil
	}
	msg := &agentschema.Message{
		Role:             responseRole(string(choice.Message.Role)),
		Content:          choice.Message.Content,
		ReasoningContent: rawReasoningContent(choice.Message.RawJSON(), reasoningField),
		ToolCalls:        responseToolCalls(choice.Message.ToolCalls),
		ResponseMeta:     &agentschema.ResponseMeta{FinishReason: choice.FinishReason},
		Extra:            responseExtra(rawResp, string(config.Provider), resp.ID, resp.Model, resp.Created, string(resp.ServiceTier), resp.SystemFingerprint),
	}
	if resp.JSON.Usage.Valid() {
		msg.ResponseMeta.Usage = responseUsage(resp.Usage)
	}
	var cont continuationState
	if err := cont.add(choice.Message.RawJSON()); err != nil {
		return nil, err
	}
	retained, err := cont.message(config)
	if err != nil {
		return nil, err
	}
	if retained != nil {
		msg.Extra[providers.ExtraKeyContinuation] = retained.Extra[providers.ExtraKeyContinuation]
	}
	return msg, nil
}

func responseChoice(choices []sdk.ChatCompletionChoice) (sdk.ChatCompletionChoice, bool) {
	for _, c := range choices {
		if c.Index == 0 {
			return c, true
		}
	}
	return sdk.ChatCompletionChoice{}, false
}

func streamChoice(choices []sdk.ChatCompletionChunkChoice) (sdk.ChatCompletionChunkChoice, bool) {
	for _, c := range choices {
		if c.Index == 0 {
			return c, true
		}
	}
	return sdk.ChatCompletionChunkChoice{}, false
}

func streamMessage(chunk sdk.ChatCompletionChunk, rawResp *http.Response, includeMetadata bool, provider, reasoningField string) (*agentschema.Message, bool) {
	choice, hasChoice := streamChoice(chunk.Choices)
	hasUsage := chunk.JSON.Usage.Valid()
	if !hasChoice && !hasUsage {
		return nil, false
	}
	msg := &agentschema.Message{Role: agentschema.Assistant}
	if hasChoice {
		msg.Role = responseRole(choice.Delta.Role)
		msg.Content = choice.Delta.Content
		msg.ReasoningContent = rawReasoningContent(choice.Delta.RawJSON(), reasoningField)
		msg.ToolCalls = streamToolCalls(choice.Delta.ToolCalls)
		if choice.FinishReason != "" {
			msg.ResponseMeta = &agentschema.ResponseMeta{FinishReason: choice.FinishReason}
		}
	}
	if hasUsage {
		if msg.ResponseMeta == nil {
			msg.ResponseMeta = &agentschema.ResponseMeta{}
		}
		msg.ResponseMeta.Usage = responseUsage(chunk.Usage)
	}
	if includeMetadata {
		msg.Extra = responseExtra(rawResp, provider, chunk.ID, chunk.Model, chunk.Created, string(chunk.ServiceTier), chunk.SystemFingerprint)
	}
	return msg, true
}

func responseRole(role string) agentschema.RoleType {
	if role == "" {
		return agentschema.Assistant
	}
	return agentschema.RoleType(role)
}

func responseToolCalls(calls []sdk.ChatCompletionMessageToolCallUnion) []agentschema.ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]agentschema.ToolCall, 0, len(calls))
	for _, call := range calls {
		t := call.Type
		if t == "" {
			t = "function"
		}
		out = append(out, agentschema.ToolCall{
			ID: call.ID, Type: t, Function: agentschema.FunctionCall{Name: call.Function.Name, Arguments: call.Function.Arguments},
		})
	}
	return out
}

func streamToolCalls(calls []sdk.ChatCompletionChunkChoiceDeltaToolCall) []agentschema.ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]agentschema.ToolCall, 0, len(calls))
	for _, call := range calls {
		idx := int(call.Index)
		out = append(out, agentschema.ToolCall{
			Index: &idx, ID: call.ID, Type: call.Type,
			Function: agentschema.FunctionCall{Name: call.Function.Name, Arguments: call.Function.Arguments},
		})
	}
	return out
}

func responseUsage(usage sdk.CompletionUsage) *agentschema.TokenUsage {
	return &agentschema.TokenUsage{
		PromptTokens: int(usage.PromptTokens), CompletionTokens: int(usage.CompletionTokens), TotalTokens: int(usage.TotalTokens),
		PromptTokenDetails:      agentschema.PromptTokenDetails{CachedTokens: int(usage.PromptTokensDetails.CachedTokens)},
		CompletionTokensDetails: agentschema.CompletionTokensDetails{ReasoningTokens: int(usage.CompletionTokensDetails.ReasoningTokens)},
	}
}

func rawReasoningContent(raw, field string) string {
	field = strings.TrimSpace(field)
	if raw == "" || field == "" || !strings.Contains(raw, `"`+field+`"`) {
		return ""
	}
	var fields map[string]json.RawMessage
	var result string
	if json.Unmarshal([]byte(raw), &fields) != nil || json.Unmarshal(fields[field], &result) != nil {
		return ""
	}
	return result
}

func responseExtra(rawResp *http.Response, provider, responseID, model string, created int64, serviceTier, fingerprint string) map[string]any {
	out := llmhttp.ResponseExtra(provider, string(providers.ProtocolOpenAIChatCompletions), responseID, model, ExtraKeyRequestID, openaiclient.ResponseRequestID(rawResp))
	if created != 0 {
		out[ExtraKeyCreated] = created
	}
	if serviceTier != "" {
		out[ExtraKeyServiceTier] = serviceTier
	}
	if fingerprint != "" {
		out[ExtraKeySystemFingerprint] = fingerprint
	}
	return out
}
