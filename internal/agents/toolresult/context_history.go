package toolresult

import (
	"strings"

	"denova/config"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// ContextPolicy controls whether bounded rich tool exchanges are retained in canonical model history.
type ContextPolicy struct {
	AgentKind      string
	Enabled        bool
	MaxResultBytes int
}

func ResolveContextPolicy(cfg *config.Config, agentKind string) ContextPolicy {
	s := config.ResolveAgentContext(cfg, agentKind)
	return ContextPolicy{strings.TrimSpace(agentKind), s.ToolResultContextEnabled, LimitBytes(cfg)}
}

func (p ContextPolicy) Normalize() ContextPolicy {
	p.MaxResultBytes = NormalizeLimitBytes(p.MaxResultBytes)
	return p
}

func ApplyContextPolicy(messages []*agentschema.Message, policy ContextPolicy) []*agentschema.Message {
	if len(messages) == 0 {
		return messages
	}
	return filterToolContextMessages(CompleteUnknownToolResults(messages), policy.Normalize())
}

type batchCallInfo struct {
	calls, results, resultIdx int
}

func indexToolBatch(messages []*agentschema.Message, start int) (end int, info map[string]batchCallInfo) {
	end = start + 1
	for end < len(messages) && (messages[end] == nil || messages[end].Role == agentschema.ToolRole) {
		end++
	}
	m := messages[start]
	info = make(map[string]batchCallInfo, len(m.ToolCalls))
	for _, c := range m.ToolCalls {
		if id := strings.TrimSpace(c.ID); id != "" {
			cur := info[id]
			cur.calls++
			cur.resultIdx = -1
			info[id] = cur
		}
	}
	for j := start + 1; j < end; j++ {
		if messages[j] == nil {
			continue
		}
		if id := strings.TrimSpace(messages[j].ToolCallID); id != "" {
			if cur, ok := info[id]; ok {
				if cur.results++; cur.results == 1 {
					cur.resultIdx = j
				}
				info[id] = cur
			}
		}
	}
	return end, info
}

// CompleteUnknownToolResults repairs only missing result halves with a deterministic unknown-effect message.
func CompleteUnknownToolResults(messages []*agentschema.Message) []*agentschema.Message {
	if len(messages) == 0 {
		return messages
	}
	out := make([]*agentschema.Message, 0, len(messages))
	for i := 0; i < len(messages); {
		m := messages[i]
		if m == nil {
			i++
			continue
		}
		out = append(out, m)
		if m.Role != agentschema.Assistant || len(m.ToolCalls) == 0 {
			i++
			continue
		}
		end, info := indexToolBatch(messages, i)
		for _, c := range m.ToolCalls {
			id := strings.TrimSpace(c.ID)
			if _, valid := agenttool.NormalizeToolCallForModelContext(c, nil); valid == nil && info[id].calls == 1 && info[id].results == 0 {
				out = append(out, agentschema.ToolMessage(
					agenttool.SyntheticToolResult(agentschema.ToolResultError, agentschema.ToolSyntheticEffectUnknown, agenttool.UnknownToolEffectResult),
					id, agentschema.WithToolName(c.Function.Name),
				))
			}
		}
		for j := i + 1; j < end; j++ {
			if messages[j] != nil {
				out = append(out, messages[j])
			}
		}
		i = end
	}
	return out
}

func IsUnknownEffectResult(content string) bool {
	return strings.TrimSpace(content) == agenttool.UnknownToolEffectResult
}

func filterToolContextMessages(messages []*agentschema.Message, policy ContextPolicy) []*agentschema.Message {
	out := make([]*agentschema.Message, 0, len(messages))
	for i := 0; i < len(messages); {
		m := messages[i]
		if m == nil {
			i++
			continue
		}
		if m.Role != agentschema.Assistant || len(m.ToolCalls) == 0 {
			if m.Role != agentschema.ToolRole {
				out = append(out, m)
			}
			i++
			continue
		}
		end, info := indexToolBatch(messages, i)
		next, retained := m.Clone(), make(map[int]agentschema.ToolCall, len(m.ToolCalls))
		next.ToolCalls = nil
		for _, c := range m.ToolCalls {
			id := strings.TrimSpace(c.ID)
			p := info[id]
			if p.calls != 1 || p.results != 1 {
				continue
			}
			res := messages[p.resultIdx]
			if res == nil || res.ToolCallID != id || strings.TrimSpace(res.Content) == "" || (!policy.Enabled && !IsUnknownEffectResult(res.Content)) {
				continue
			}
			if norm, err := agenttool.NormalizeToolCallForModelContext(c, res.ToolResult); err == nil {
				next.ToolCalls = append(next.ToolCalls, norm)
				retained[p.resultIdx] = norm
			}
		}
		if len(next.ToolCalls) > 0 || next.Content != "" || next.Name != "" || next.ReasoningContent != "" || len(next.MultiContent) > 0 || len(next.AssistantGenMultiContent) > 0 {
			out = append(out, next)
		}
		for j := i + 1; j < end; j++ {
			if c, ok := retained[j]; ok {
				r := messages[j].Clone()
				r.ToolCalls, r.ToolName = nil, normalizeToolName(c.Function.Name)
				out = append(out, r)
			}
		}
		i = end
	}
	return out
}
