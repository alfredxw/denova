package interactive

import (
	"strings"

	"denova/internal/agents/toolresult"

	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

// AgentMessagesFromModelContext is the common persisted Game message codec.
// Provider-owned continuation stays in the private model projection.
func AgentMessagesFromModelContext(messages []ModelContextMessage) []*agentschema.Message {
	result := make([]*agentschema.Message, 0, len(messages))
	for _, stored := range messages {
		message := AgentMessageFromModelContext(stored)
		continuation := providers.ContinuationExtra(stored.ProviderContinuation)
		if len(continuation) > 0 {
			if message.Extra == nil {
				message.Extra = make(map[string]any)
			}
			for key, value := range continuation {
				message.Extra[key] = value
			}
		}
		result = append(result, message)
	}
	return result
}

func ModelTurnMessages(turn StoryModelTurn, policy toolresult.ContextPolicy) []*agentschema.Message {
	messages := []*agentschema.Message{agentschema.UserMessageWithAttachments(turn.User, turn.Attachments)}
	projected := AgentMessagesFromModelContext(turn.ModelContextMessages)
	if !HasInteractiveNarrativeCandidate(turn.ModelContextMessages) {
		projected = append(projected, agentschema.AssistantMessage(turn.Narrative, nil))
	} else if turn.NarrativeRevised {
		applyRevisedNarrative(projected, turn.Narrative)
	}
	messages = append(messages, projected...)
	return toolresult.ApplyContextPolicy(messages, policy)
}

func PlayerInputContextMessages(batches []ModelContextBatchEvent, user *agentschema.Message) []*agentschema.Message {
	messages := []*agentschema.Message{user}
	for _, batch := range batches {
		messages = append(messages, AgentMessagesFromModelContext(batch.Messages)...)
	}
	return messages
}

func isInteractiveSubmissionToolName(name string) bool {
	switch strings.TrimSpace(name) {
	case "submit_interactive_turn", "submit_actor_state_patches", "submit_choices":
		return true
	default:
		return false
	}
}

// HasInteractiveNarrativeCandidate reports whether messages already contain a
// canonical narrative-bearing assistant message (plain text or submission-only
// tool call with non-empty prose), so no trailing assistant message is derived
// from TurnEvent.Narrative.
func HasInteractiveNarrativeCandidate(messages []ModelContextMessage) bool {
	for _, message := range messages {
		if strings.TrimSpace(message.Role) != string(agentschema.Assistant) || strings.TrimSpace(message.Content) == "" {
			continue
		}
		if allModelContextCallsSubmission(message.ToolCalls) {
			return true
		}
	}
	return false
}

func allModelContextCallsSubmission(calls []ModelContextToolCall) bool {
	for _, call := range calls {
		if !isInteractiveSubmissionToolName(call.Function.Name) {
			return false
		}
	}
	return true
}

func allSchemaCallsSubmission(calls []agentschema.ToolCall) bool {
	for _, call := range calls {
		if !isInteractiveSubmissionToolName(call.Function.Name) {
			return false
		}
	}
	return true
}

// applyRevisedNarrative updates the narrative-bearing assistant message in place
// and clears its opaque provider continuation so protocol adapters replay the
// creator's edited text rather than stale raw blocks.
func applyRevisedNarrative(messages []*agentschema.Message, revised string) {
	target := -1
	lastPlainAssistant := -1
	lastAssistant := -1
	for index, message := range messages {
		if message == nil || message.Role != agentschema.Assistant {
			continue
		}
		lastAssistant = index
		if len(message.ToolCalls) == 0 {
			lastPlainAssistant = index
		}
		if target < 0 && strings.TrimSpace(message.Content) != "" && allSchemaCallsSubmission(message.ToolCalls) {
			target = index
		}
	}
	if target < 0 {
		target = lastPlainAssistant
	}
	if target < 0 {
		target = lastAssistant
	}
	if target < 0 {
		return
	}
	messages[target].Content = revised
	messages[target].Extra = agentschema.ClearProviderContinuation(messages[target].Extra)
}
