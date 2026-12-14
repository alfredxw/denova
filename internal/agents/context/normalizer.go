package context

import (
	"errors"
	"fmt"
	"strings"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// ErrInvalidModelContextProtocol means the final provider-neutral transcript
// still contains a tool call/result ordering or identity violation.
var ErrInvalidModelContextProtocol = errors.New("model context violates the tool call/result protocol")

type toolCallOcc struct {
	msgIdx, callIdx int
	valid           bool
}

type toolBatchKey struct {
	ownerIdx int
	callID   string
}

type toolResultOcc struct {
	msgIdx, ownerIdx int
	canonicalID      bool
}

// NormalizeModelContextMessages repairs the provider-neutral tool protocol
// without applying retention, cleanup, or summarization policy.
func NormalizeModelContextMessages(messages []*agentschema.Message) ([]*agentschema.Message, error) {
	if len(messages) == 0 {
		return messages, nil
	}

	callOccs := make(map[toolBatchKey][]toolCallOcc)
	resultOccs := make(map[toolBatchKey][]toolResultOcc)
	owner := -1
	for i, msg := range messages {
		if msg == nil {
			continue
		}
		switch msg.Role {
		case agentschema.Assistant:
			owner = -1
			if len(msg.ToolCalls) > 0 {
				owner = i
				for ci, call := range msg.ToolCalls {
					if key := strings.TrimSpace(call.ID); key != "" {
						bk := toolBatchKey{ownerIdx: i, callID: key}
						callOccs[bk] = append(callOccs[bk], toolCallOcc{msgIdx: i, callIdx: ci, valid: ValidToolCall(call)})
					}
				}
			}
		case agentschema.ToolRole:
			if key := strings.TrimSpace(msg.ToolCallID); key != "" && owner >= 0 {
				bk := toolBatchKey{ownerIdx: owner, callID: key}
				resultOccs[bk] = append(resultOccs[bk], toolResultOcc{msgIdx: i, ownerIdx: owner, canonicalID: msg.ToolCallID == key})
			}
		default:
			owner = -1
		}
	}

	keptCalls := make(map[int]map[int]bool)
	keptResults := make(map[int]bool)
	normalizedCalls := make(map[int]map[int]agentschema.ToolCall)
	remember := func(c toolCallOcc) {
		if keptCalls[c.msgIdx] == nil {
			keptCalls[c.msgIdx] = make(map[int]bool)
		}
		keptCalls[c.msgIdx][c.callIdx] = true
	}
	for bk, calls := range callOccs {
		if len(calls) != 1 {
			continue
		}
		call, results := calls[0], resultOccs[bk]
		switch len(results) {
		case 0:
			if call.valid {
				remember(call)
			}
		case 1:
			res := results[0]
			if !res.canonicalID || res.ownerIdx != call.msgIdx {
				continue
			}
			norm, err := agenttool.NormalizeToolCallForModelContext(messages[call.msgIdx].ToolCalls[call.callIdx], messages[res.msgIdx].ToolResult)
			if err != nil {
				continue
			}
			remember(call)
			if normalizedCalls[call.msgIdx] == nil {
				normalizedCalls[call.msgIdx] = make(map[int]agentschema.ToolCall)
			}
			normalizedCalls[call.msgIdx][call.callIdx] = norm
			keptResults[res.msgIdx] = true
		}
	}

	normalized := make([]*agentschema.Message, 0, len(messages))
	for i, msg := range messages {
		if msg == nil {
			continue
		}
		switch msg.Role {
		case agentschema.ToolRole:
			if keptResults[i] {
				next := msg.Clone()
				next.ToolCalls = nil
				normalized = append(normalized, next)
			}
		case agentschema.Assistant:
			next := msg.Clone()
			hadCalls := len(next.ToolCalls) > 0
			next.ToolCallID, next.ToolName, next.ToolResult = "", "", nil
			if hadCalls {
				calls := make([]agentschema.ToolCall, 0, len(next.ToolCalls))
				for ci, call := range next.ToolCalls {
					if keptCalls[i][ci] {
						if norm, ok := normalizedCalls[i][ci]; ok {
							call = norm
						}
						calls = append(calls, call)
					}
				}
				next.ToolCalls = calls
			}
			if !hadCalls || len(next.ToolCalls) > 0 || AssistantHasIndependentContent(next) {
				normalized = append(normalized, next)
			}
		default:
			next := msg.Clone()
			next.ToolCalls, next.ToolCallID, next.ToolName, next.ToolResult = nil, "", "", nil
			normalized = append(normalized, next)
		}
	}

	normalized = completeUnknownToolResults(normalized)
	if err := validateNormalizedModelContext(normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

func ValidToolCall(call agentschema.ToolCall) bool {
	_, err := agenttool.NormalizeToolCallForModelContext(call, nil)
	return err == nil
}

func AssistantHasIndependentContent(m *agentschema.Message) bool {
	return m != nil && (m.Content != "" || m.Name != "" || m.ReasoningContent != "" || len(m.MultiContent) > 0 || len(m.AssistantGenMultiContent) > 0)
}

func ValidateToolArgumentsJSON(arguments string) error {
	return agenttool.ValidateToolArgumentsJSON(arguments)
}

func IsUnknownToolEffectResult(content string) bool {
	return strings.TrimSpace(content) == agenttool.UnknownToolEffectResult
}

func validateNormalizedModelContext(messages []*agentschema.Message) error {
	protoErr := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidModelContextProtocol, fmt.Sprintf(format, args...))
	}
	pending := make(map[string]bool)
	for i, msg := range messages {
		if msg == nil {
			return protoErr("message %d is nil", i)
		}
		switch msg.Role {
		case agentschema.Assistant:
			if len(pending) > 0 {
				return protoErr("message %d starts before the previous tool batch is complete", i)
			}
			if msg.ToolCallID != "" || msg.ToolName != "" || msg.ToolResult != nil {
				return protoErr("assistant message %d contains result-only fields", i)
			}
			for _, call := range msg.ToolCalls {
				if !ValidToolCall(call) {
					return protoErr("assistant message %d contains an invalid tool call", i)
				}
				if pending[call.ID] {
					return protoErr("tool call id %q is duplicated", call.ID)
				}
				pending[call.ID] = true
			}
		case agentschema.ToolRole:
			if len(msg.ToolCalls) > 0 {
				return protoErr("tool result message %d contains nested tool calls", i)
			}
			callID := strings.TrimSpace(msg.ToolCallID)
			if callID == "" || msg.ToolCallID != callID || !pending[callID] {
				return protoErr("tool result message %d is orphaned or duplicated", i)
			}
			delete(pending, callID)
		case agentschema.System, agentschema.User, agentschema.RoleType("developer"):
			if len(pending) > 0 {
				return protoErr("message %d interrupts an incomplete tool batch", i)
			}
			if len(msg.ToolCalls) > 0 || msg.ToolCallID != "" || msg.ToolName != "" || msg.ToolResult != nil {
				return protoErr("message %d contains misplaced tool protocol fields", i)
			}
		default:
			return protoErr("message %d has unsupported role %q", i, msg.Role)
		}
	}
	if len(pending) > 0 {
		return protoErr("final tool batch is incomplete")
	}
	return nil
}

func completeUnknownToolResults(messages []*agentschema.Message) []*agentschema.Message {
	completed := make([]*agentschema.Message, 0, len(messages))
	for i := 0; i < len(messages); {
		msg := messages[i]
		if msg == nil {
			i++
			continue
		}
		completed = append(completed, msg)
		if msg.Role != agentschema.Assistant || len(msg.ToolCalls) == 0 {
			i++
			continue
		}
		batchEnd := i + 1
		for batchEnd < len(messages) && messages[batchEnd] != nil && messages[batchEnd].Role == agentschema.ToolRole {
			batchEnd++
		}
		callCounts := make(map[string]int, len(msg.ToolCalls))
		resultCounts := make(map[string]int, batchEnd-i-1)
		for _, call := range msg.ToolCalls {
			if id := strings.TrimSpace(call.ID); id != "" {
				callCounts[id]++
			}
		}
		for ri := i + 1; ri < batchEnd; ri++ {
			if id := strings.TrimSpace(messages[ri].ToolCallID); id != "" {
				resultCounts[id]++
			}
		}
		for _, call := range msg.ToolCalls {
			id := strings.TrimSpace(call.ID)
			if ValidToolCall(call) && callCounts[id] == 1 && resultCounts[id] == 0 {
				completed = append(completed, agentschema.ToolMessage(
					agenttool.SyntheticToolResult(agentschema.ToolResultError, agentschema.ToolSyntheticEffectUnknown, agenttool.UnknownToolEffectResult),
					id, agentschema.WithToolName(call.Function.Name),
				))
			}
		}
		completed = append(completed, messages[i+1:batchEnd]...)
		i = batchEnd
	}
	return completed
}
