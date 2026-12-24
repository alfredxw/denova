package anthropicmessages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/anthropics/anthropic-sdk-go"
)

func responseMessage(response *anthropic.Message, rawResp *http.Response, config providers.ModelConfig) (*agentschema.Message, error) {
	if response == nil {
		return nil, fmt.Errorf("anthropic messages: empty response")
	}
	message := &agentschema.Message{
		Role:         agentschema.Assistant,
		ResponseMeta: &agentschema.ResponseMeta{FinishReason: string(response.StopReason), Usage: responseUsage(response.Usage)},
		Extra:        responseExtra(response, rawResp, config),
	}
	var content, reasoning strings.Builder
	for _, block := range response.Content {
		switch block.Type {
		case "text":
			content.WriteString(block.Text)
		case "thinking":
			reasoning.WriteString(block.Thinking)
		case "tool_use":
			message.ToolCalls = append(message.ToolCalls, agentschema.ToolCall{
				ID: block.ID, Type: "function", Function: agentschema.FunctionCall{Name: block.Name, Arguments: string(block.Input)},
			})
		}
	}
	message.Content, message.ReasoningContent = content.String(), reasoning.String()
	continuation, err := responseContinuation(response, config)
	if err != nil {
		return nil, err
	}
	if continuation != nil {
		message.Extra[providers.ExtraKeyContinuation] = continuation
	}
	return message, nil
}

func responseContinuation(response *anthropic.Message, config providers.ModelConfig) (any, error) {
	if response == nil || len(response.Content) == 0 {
		return nil, nil
	}
	blocks := make([]any, 0, len(response.Content))
	for i, block := range response.Content {
		data, err := json.Marshal(block)
		if err != nil {
			return nil, fmt.Errorf("anthropic messages: preserve content block %d: %w", i, err)
		}
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, fmt.Errorf("anthropic messages: preserve content block %d: %w", i, err)
		}
		blocks = append(blocks, value)
	}
	return providers.NewContinuation(config, blocks)
}

func responseUsage(usage anthropic.Usage) *agentschema.TokenUsage {
	prompt := usage.InputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens
	return &agentschema.TokenUsage{
		PromptTokens: int(prompt), CompletionTokens: int(usage.OutputTokens), TotalTokens: int(prompt + usage.OutputTokens),
		PromptTokenDetails:      agentschema.PromptTokenDetails{CachedTokens: int(usage.CacheReadInputTokens), CacheWriteTokens: int(usage.CacheCreationInputTokens)},
		CompletionTokensDetails: agentschema.CompletionTokensDetails{ReasoningTokens: int(usage.OutputTokensDetails.ThinkingTokens)},
	}
}

func responseExtra(response *anthropic.Message, rawResp *http.Response, config providers.ModelConfig) map[string]any {
	var id, model, reqID string
	if response != nil {
		id, model = response.ID, string(response.Model)
	}
	if rawResp != nil {
		reqID = llmhttp.FirstHeader(rawResp.Header, "request-id", "x-request-id")
	}
	return llmhttp.ResponseExtra(string(config.Provider), string(providers.ProtocolAnthropicMessages), id, model, "anthropic-request-id", reqID)
}

func streamMessage(event anthropic.MessageStreamEventUnion, acc *anthropic.Message, rawResp *http.Response, config providers.ModelConfig) (*agentschema.Message, error) {
	switch event.Type {
	case "message_start":
		return &agentschema.Message{Role: agentschema.Assistant, Extra: responseExtra(acc, rawResp, config)}, nil
	case "content_block_start":
		if event.ContentBlock.Type != "tool_use" {
			return nil, nil
		}
		idx := int(event.Index)
		return &agentschema.Message{
			Role:      agentschema.Assistant,
			ToolCalls: []agentschema.ToolCall{{Index: &idx, ID: event.ContentBlock.ID, Type: "function", Function: agentschema.FunctionCall{Name: event.ContentBlock.Name}}},
		}, nil
	case "content_block_delta":
		switch event.Delta.Type {
		case "text_delta":
			return &agentschema.Message{Role: agentschema.Assistant, Content: event.Delta.Text}, nil
		case "thinking_delta":
			return &agentschema.Message{Role: agentschema.Assistant, ReasoningContent: event.Delta.Thinking}, nil
		case "input_json_delta":
			idx := int(event.Index)
			return &agentschema.Message{
				Role:      agentschema.Assistant,
				ToolCalls: []agentschema.ToolCall{{Index: &idx, Type: "function", Function: agentschema.FunctionCall{Arguments: event.Delta.PartialJSON}}},
			}, nil
		default:
			return nil, nil
		}
	case "message_delta":
		return &agentschema.Message{
			Role:         agentschema.Assistant,
			ResponseMeta: &agentschema.ResponseMeta{FinishReason: string(acc.StopReason), Usage: responseUsage(acc.Usage)},
		}, nil
	case "message_stop":
		cont, err := responseContinuation(acc, config)
		if err != nil || cont == nil {
			return nil, err
		}
		return &agentschema.Message{Role: agentschema.Assistant, Extra: map[string]any{providers.ExtraKeyContinuation: cont}}, nil
	case "content_block_stop":
		return nil, nil
	default:
		return nil, fmt.Errorf("anthropic messages stream: unsupported event type %q", event.Type)
	}
}
