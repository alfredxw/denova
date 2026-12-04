package model

import (
	"encoding/json"
	"unicode"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

// EstimateMessagesTextTokens estimates the textual part of messages. Use
// InputEstimator for a complete request, including native image inputs.
func EstimateMessagesTextTokens(messages []*agentschema.Message) int {
	tokens := 0
	for _, message := range messages {
		tokens += EstimateMessageTextTokens(message)
	}
	return tokens
}

// EstimateMessageTextTokens includes structured content, tool-call envelopes,
// and attachment instructions, but excludes native image pixels.
func EstimateMessageTextTokens(message *agentschema.Message) int {
	if message == nil {
		return 0
	}
	content := message.Content
	if message.Role == agentschema.User {
		content = agentschema.ModelUserContent(message)
	}
	tokens := 4 + EstimateTextTokens(string(message.Role))
	bodyTokens := EstimateTextTokens(content) + EstimateTextTokens(message.ReasoningContent)
	for _, value := range []any{
		message.ToolCalls,
		message.MultiContent,
		message.UserInputMultiContent,
		message.AssistantGenMultiContent,
	} {
		encoded, err := json.Marshal(value)
		if err == nil && string(encoded) != "null" && string(encoded) != "[]" {
			bodyTokens += EstimateTextTokens(string(encoded))
		}
	}
	if continuation, ok := message.Extra[agentschema.ExtraKeyProviderContinuation]; ok && continuation != nil {
		bodyTokens = max(bodyTokens, estimateContinuationTokens(continuation))
	}
	tokens += bodyTokens
	tokens += EstimateTextTokens(message.ToolName) + EstimateTextTokens(message.ToolCallID)
	return tokens
}

// estimateContinuationTokens estimates text and opaque reasoning payloads inside
// provider-continuation without double-counting structural JSON keys or IDs.
func estimateContinuationTokens(raw any) int {
	encoded, err := json.Marshal(raw)
	if err != nil || len(encoded) == 0 {
		return 0
	}
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
	}
	target := encoded
	if err := json.Unmarshal(encoded, &envelope); err == nil && len(envelope.Payload) > 0 {
		target = envelope.Payload
	}
	var decoded any
	if err := json.Unmarshal(target, &decoded); err != nil {
		return 0
	}
	return estimateContinuationValueTokens(decoded)
}

func estimateContinuationValueTokens(value any) int {
	switch typed := value.(type) {
	case string:
		return EstimateTextTokens(typed)
	case []any:
		total := 0
		for _, item := range typed {
			total += estimateContinuationValueTokens(item)
		}
		return total
	case map[string]any:
		total := 0
		for key, item := range typed {
			switch key {
			case "type", "id", "call_id", "role", "status", "phase":
				continue
			}
			total += estimateContinuationValueTokens(item)
		}
		return total
	default:
		return 0
	}
}

// EstimateTextTokens keeps the established mixed ASCII/CJK estimate stable.
func EstimateTextTokens(content string) int {
	if content == "" {
		return 0
	}
	tokens, asciiRunes := 0, 0
	flushASCII := func() {
		if asciiRunes > 0 {
			tokens += (asciiRunes + 3) / 4
			asciiRunes = 0
		}
	}
	for _, value := range content {
		if value <= unicode.MaxASCII {
			asciiRunes++
		} else {
			flushASCII()
			tokens++
		}
	}
	flushASCII()
	return max(1, tokens)
}

// EstimateRequestTextTokens includes message text and tool schemas. Complete
// model requests must use InputEstimator to include native images as well.
func EstimateRequestTextTokens(messages []*agentschema.Message, tools []*agentschema.ToolInfo) int {
	tokens := EstimateMessagesTextTokens(messages)
	if encoded, err := json.Marshal(tools); err == nil && string(encoded) != "null" {
		tokens += EstimateTextTokens(string(encoded))
	}
	return max(1, tokens)
}
