package interactive

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"denova/internal/agents/toolresult"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func AgentMessagesFromModelContext(messages []ModelContextMessage) []*agentschema.Message {
	res := make([]*agentschema.Message, 0, len(messages))
	for _, stored := range messages {
		msg := AgentMessageFromModelContext(stored)
		if cont := providers.ContinuationExtra(stored.ProviderContinuation); len(cont) > 0 {
			if msg.Extra == nil {
				msg.Extra = map[string]any{}
			}
			for k, v := range cont {
				msg.Extra[k] = v
			}
		}
		res = append(res, msg)
	}
	return res
}

func ModelTurnMessages(turn StoryModelTurn, policy toolresult.ContextPolicy) []*agentschema.Message {
	msgs := []*agentschema.Message{agentschema.UserMessageWithAttachments(turn.User, turn.Attachments)}
	projected := AgentMessagesFromModelContext(turn.ModelContextMessages)
	if !HasInteractiveNarrativeCandidate(turn.ModelContextMessages) {
		projected = append(projected, agentschema.AssistantMessage(turn.Narrative, nil))
	} else if turn.NarrativeRevised {
		applyRevisedNarrative(projected, turn.Narrative)
	}
	return toolresult.ApplyContextPolicy(append(msgs, projected...), policy)
}

func PlayerInputContextMessages(batches []ModelContextBatchEvent, user *agentschema.Message) []*agentschema.Message {
	msgs := []*agentschema.Message{user}
	for _, b := range batches {
		msgs = append(msgs, AgentMessagesFromModelContext(b.Messages)...)
	}
	return msgs
}

func isInteractiveSubmissionToolName(name string) bool {
	switch strings.TrimSpace(name) {
	case "submit_interactive_turn", "submit_actor_state_patches", "submit_choices":
		return true
	}
	return false
}

func HasInteractiveNarrativeCandidate(messages []ModelContextMessage) bool {
	for _, m := range messages {
		if strings.TrimSpace(m.Role) == string(agentschema.Assistant) && strings.TrimSpace(m.Content) != "" && allCallsSubmission(m.ToolCalls) {
			return true
		}
	}
	return false
}

func allCallsSubmission(calls []agentschema.ToolCall) bool {
	for _, c := range calls {
		if !isInteractiveSubmissionToolName(c.Function.Name) {
			return false
		}
	}
	return true
}

func applyRevisedNarrative(messages []*agentschema.Message, revised string) {
	target, lastPlain, lastAsst := -1, -1, -1
	for i, m := range messages {
		if m == nil || m.Role != agentschema.Assistant {
			continue
		}
		lastAsst = i
		if len(m.ToolCalls) == 0 {
			lastPlain = i
		}
		if target < 0 && strings.TrimSpace(m.Content) != "" && allCallsSubmission(m.ToolCalls) {
			target = i
		}
	}
	if target < 0 {
		target = lastPlain
	}
	if target < 0 {
		target = lastAsst
	}
	if target >= 0 {
		messages[target].Content = revised
		messages[target].Extra = agentschema.ClearProviderContinuation(messages[target].Extra)
	}
}

type modelContextProviderContinuationEvent struct {
	V                    int            `json:"v"`
	Type                 string         `json:"type"`
	ID                   string         `json:"id"`
	ParentID             string         `json:"parent_id"`
	BranchID             string         `json:"branch_id"`
	Ts                   string         `json:"ts"`
	OwnerID              string         `json:"owner_id"`
	MessageIndex         int            `json:"message_index"`
	ProviderContinuation map[string]any `json:"provider_continuation"`
}

func newModelContextProviderContinuationEvents(ownerID, branchID, ts string, messages []ModelContextMessage) ([]any, error) {
	res := make([]any, 0)
	for i, m := range messages {
		cont, err := normalizeProviderContinuation(m.ProviderContinuation)
		if err != nil {
			return nil, err
		}
		if len(cont) > 0 {
			res = append(res, modelContextProviderContinuationEvent{
				V: schemaVersion, Type: StoryEventTypeModelContextProviderContinuation,
				ID: deterministicModelContextProviderContinuationID(ownerID, i), ParentID: ownerID,
				BranchID: strings.TrimSpace(branchID), Ts: strings.TrimSpace(ts), OwnerID: ownerID,
				MessageIndex: i, ProviderContinuation: cont,
			})
		}
	}
	return res, nil
}

func normalizeProviderContinuation(extra map[string]any) (map[string]any, error) {
	sel := providers.ContinuationExtra(extra)
	if len(sel) == 0 {
		return nil, nil
	}
	cloned, err := jsonClone(sel)
	if err != nil {
		return nil, fmt.Errorf("normalize Game provider continuation: %w", err)
	}
	return cloned, nil
}

func cloneProviderContinuation(extra map[string]any) map[string]any {
	return agentschema.CloneMessage(&agentschema.Message{Extra: providers.ContinuationExtra(extra)}).Extra
}

func normalizeModelContextProviderContinuationEvent(ev modelContextProviderContinuationEvent) (modelContextProviderContinuationEvent, error) {
	ev.OwnerID, ev.ParentID, ev.BranchID, ev.Ts = strings.TrimSpace(ev.OwnerID), strings.TrimSpace(ev.ParentID), strings.TrimSpace(ev.BranchID), strings.TrimSpace(ev.Ts)
	if ev.V <= 0 || ev.V > schemaVersion || ev.Type != StoryEventTypeModelContextProviderContinuation ||
		ev.OwnerID == "" || ev.ParentID != ev.OwnerID || ev.BranchID == "" || ev.Ts == "" || ev.MessageIndex < 0 ||
		strings.TrimSpace(ev.ID) != deterministicModelContextProviderContinuationID(ev.OwnerID, ev.MessageIndex) {
		return modelContextProviderContinuationEvent{}, fmt.Errorf("Game model-context provider continuation event is invalid")
	}
	cont, err := normalizeProviderContinuation(ev.ProviderContinuation)
	if err != nil {
		return modelContextProviderContinuationEvent{}, err
	}
	if len(cont) == 0 {
		return modelContextProviderContinuationEvent{}, fmt.Errorf("Game model-context provider continuation event is empty")
	}
	ev.ProviderContinuation = cont
	return ev, nil
}

func modelContextProviderContinuationsByOwner(lines []StoryEventRecord) (map[string]map[int]map[string]any, error) {
	res := map[string]map[int]map[string]any{}
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeModelContextProviderContinuation {
			continue
		}
		var ev modelContextProviderContinuationEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return nil, fmt.Errorf("decode Game model-context provider continuation event: %w", err)
		}
		ev, err := normalizeModelContextProviderContinuationEvent(ev)
		if err != nil {
			return nil, err
		}
		if res[ev.OwnerID] == nil {
			res[ev.OwnerID] = map[int]map[string]any{}
		}
		if _, dup := res[ev.OwnerID][ev.MessageIndex]; dup {
			return nil, fmt.Errorf("Game model-context owner %s has duplicate provider continuation for message %d", ev.OwnerID, ev.MessageIndex)
		}
		res[ev.OwnerID][ev.MessageIndex] = ev.ProviderContinuation
	}
	return res, nil
}

func hydrateModelContextProviderContinuations(messages []ModelContextMessage, ownerID string, continuations map[string]map[int]map[string]any) ([]ModelContextMessage, error) {
	res := sanitizeModelContextMessages(messages)
	for i, cont := range continuations[strings.TrimSpace(ownerID)] {
		if i < 0 || i >= len(res) || res[i].Role != "assistant" {
			return nil, fmt.Errorf("Game model-context owner %s has provider continuation for invalid message %d", ownerID, i)
		}
		res[i].ProviderContinuation = cloneProviderContinuation(cont)
	}
	return res, nil
}

func deterministicModelContextProviderContinuationID(ownerID string, idx int) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(ownerID) + "\x00" + fmt.Sprint(idx)))
	return "model-provider-continuation-" + hex.EncodeToString(sum[:16])
}
