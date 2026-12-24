package openairesponses

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/openaiclient"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/openai/openai-go/v3/responses"
)

const (
	ExtraKeyRequestID  = "openai-request-id"
	ExtraKeyProvider   = "provider"
	ExtraKeyProtocol   = "protocol"
	ExtraKeyResponseID = "response_id"
	ExtraKeyModel      = "model"
	ExtraKeyCreated    = "created"
	ExtraKeyStatus     = "response_status"
)

func responseMessage(resp *responses.Response, rawResp *http.Response, config providers.ModelConfig) (*agentschema.Message, error) {
	msg := &agentschema.Message{
		Role:         agentschema.Assistant,
		ResponseMeta: &agentschema.ResponseMeta{FinishReason: responseFinishReason(resp)},
		Extra:        responseIdentityExtra(resp, rawResp, string(config.Provider)),
	}
	var content, reasoning strings.Builder
	for _, item := range resp.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					content.WriteString(part.Text)
				case "refusal":
					content.WriteString(part.Refusal)
				}
			}
		case "function_call":
			call := item.AsFunctionCall()
			msg.ToolCalls = append(msg.ToolCalls, agentschema.ToolCall{
				ID: call.CallID, Type: "function", Function: agentschema.FunctionCall{Name: call.Name, Arguments: call.Arguments},
			})
		case "reasoning":
			r := item.AsReasoning()
			for _, s := range r.Summary {
				reasoning.WriteString(s.Text)
			}
			for _, p := range r.Content {
				reasoning.WriteString(p.Text)
			}
		}
	}
	msg.Content, msg.ReasoningContent = content.String(), reasoning.String()
	if resp.Status != "" {
		msg.Extra[ExtraKeyStatus] = string(resp.Status)
	}
	if err := attachContinuation(msg.Extra, resp.Output, config); err != nil {
		return nil, err
	}
	if resp.JSON.Usage.Valid() {
		msg.ResponseMeta.Usage = responseUsage(resp.Usage)
	}
	return msg, nil
}

func attachContinuation(extra map[string]any, items []responses.ResponseOutputItemUnion, config providers.ModelConfig) error {
	if len(items) == 0 {
		return nil
	}
	out := make([]any, 0, len(items))
	for i, item := range items {
		var value any
		if err := json.Unmarshal([]byte(item.RawJSON()), &value); err != nil {
			return fmt.Errorf("openai responses: preserve output item %d: %w", i, err)
		}
		out = append(out, value)
	}
	cont, err := providers.NewContinuation(config, out)
	if err != nil {
		return err
	}
	extra[providers.ExtraKeyContinuation] = cont
	return nil
}

func responseUsage(usage responses.ResponseUsage) *agentschema.TokenUsage {
	return &agentschema.TokenUsage{
		PromptTokens: int(usage.InputTokens), CompletionTokens: int(usage.OutputTokens), TotalTokens: int(usage.TotalTokens),
		PromptTokenDetails:      agentschema.PromptTokenDetails{CachedTokens: int(usage.InputTokensDetails.CachedTokens)},
		CompletionTokensDetails: agentschema.CompletionTokensDetails{ReasoningTokens: int(usage.OutputTokensDetails.ReasoningTokens)},
	}
}

func responseFinishReason(resp *responses.Response) string {
	if resp == nil {
		return ""
	}
	if resp.Status == responses.ResponseStatusIncomplete {
		if reason := strings.TrimSpace(resp.IncompleteDetails.Reason); reason != "" {
			return reason
		}
		return "incomplete"
	}
	for _, item := range resp.Output {
		if item.Type == "function_call" {
			return "tool_calls"
		}
	}
	if resp.Status != "" && resp.Status != responses.ResponseStatusCompleted {
		return string(resp.Status)
	}
	return "stop"
}

func responseIdentityExtra(resp *responses.Response, rawResp *http.Response, provider string) map[string]any {
	var id, model string
	if resp != nil {
		id, model = resp.ID, string(resp.Model)
	}
	out := llmhttp.ResponseExtra(provider, string(providers.ProtocolOpenAIResponses), id, model, ExtraKeyRequestID, openaiclient.ResponseRequestID(rawResp))
	if resp != nil && resp.CreatedAt != 0 {
		out[ExtraKeyCreated] = int64(resp.CreatedAt)
	}
	return out
}

type streamState struct {
	rawResponse   *http.Response
	config        providers.ModelConfig
	pendingExtra  map[string]any
	toolIndices   map[string]int
	nextToolIndex int
}

func (s *streamState) convert(event responses.ResponseStreamEventUnion) (*agentschema.Message, error) {
	switch event.Type {
	case "response.created":
		created := event.AsResponseCreated()
		s.pendingExtra = responseIdentityExtra(&created.Response, s.rawResponse, string(s.config.Provider))
		return nil, nil
	case "response.output_text.delta", "response.refusal.delta":
		return s.attachPending(&agentschema.Message{Role: agentschema.Assistant, Content: event.Delta}), nil
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		return s.attachPending(&agentschema.Message{Role: agentschema.Assistant, ReasoningContent: event.Delta}), nil
	case "response.output_item.added":
		added := event.AsResponseOutputItemAdded()
		switch added.Item.Type {
		case "message", "reasoning":
			return nil, nil
		case "function_call":
			idx := s.nextToolIndex
			s.nextToolIndex++
			s.toolIndices[added.Item.ID] = idx
			call := added.Item.AsFunctionCall()
			return s.attachPending(&agentschema.Message{
				Role:      agentschema.Assistant,
				ToolCalls: []agentschema.ToolCall{{Index: &idx, ID: call.CallID, Type: "function", Function: agentschema.FunctionCall{Name: call.Name}}},
			}), nil
		default:
			return nil, fmt.Errorf("openai responses stream: unsupported output item type %q", added.Item.Type)
		}
	case "response.function_call_arguments.delta":
		idx, ok := s.toolIndices[event.ItemID]
		if !ok {
			return nil, fmt.Errorf("openai responses stream: arguments arrived before function call item %q", event.ItemID)
		}
		return s.attachPending(&agentschema.Message{
			Role:      agentschema.Assistant,
			ToolCalls: []agentschema.ToolCall{{Index: &idx, Type: "function", Function: agentschema.FunctionCall{Arguments: event.Delta}}},
		}), nil
	case "response.completed", "response.incomplete":
		resp := event.Response
		msg := &agentschema.Message{
			Role:         agentschema.Assistant,
			ResponseMeta: &agentschema.ResponseMeta{FinishReason: responseFinishReason(&resp)},
			Extra:        map[string]any{ExtraKeyStatus: string(resp.Status)},
		}
		if resp.JSON.Usage.Valid() {
			msg.ResponseMeta.Usage = responseUsage(resp.Usage)
		}
		if err := attachContinuation(msg.Extra, resp.Output, s.config); err != nil {
			return nil, err
		}
		return s.attachPending(msg), nil
	case "response.failed":
		return nil, responseFailure(&event.Response, s.rawResponse)
	case "error":
		msg := strings.TrimSpace(event.Message)
		if event.Code != "" {
			msg = event.Code + ": " + msg
		}
		return nil, &providers.APIError{RequestID: openaiclient.ResponseRequestID(s.rawResponse), Message: strings.TrimSpace(msg)}
	case "response.in_progress", "response.queued", "response.metadata",
		"response.content_part.added", "response.content_part.done",
		"response.output_item.done", "response.output_text.done",
		"response.refusal.done", "response.function_call_arguments.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
		"response.reasoning_summary_text.done", "response.reasoning_text.done":
		return nil, nil
	default:
		return nil, fmt.Errorf("openai responses stream: unsupported event type %q", event.Type)
	}
}

func (s *streamState) attachPending(msg *agentschema.Message) *agentschema.Message {
	if msg == nil || len(s.pendingExtra) == 0 {
		return msg
	}
	if msg.Extra == nil {
		msg.Extra = make(map[string]any, len(s.pendingExtra))
	}
	for k, v := range s.pendingExtra {
		if _, exists := msg.Extra[k]; !exists {
			msg.Extra[k] = v
		}
	}
	s.pendingExtra = nil
	return msg
}
