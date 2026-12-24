package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	ElisionCapability      = "agent.elision"
	MaxElisionReplacements = 4096
)

type ElisionPolicy struct {
	ContextWindowTokens  int
	ReservedTokens       int
	TriggerRatio         float64
	MinimumSavingsTokens int
}

func NormalizeElisionPolicy(policy *ElisionPolicy) (*ElisionPolicy, error) {
	if policy == nil {
		return nil, nil
	}
	cp := *policy
	if cp.TriggerRatio == 0 {
		cp.TriggerRatio = .60
	}
	if cp.ContextWindowTokens <= 0 || cp.ReservedTokens < 0 || cp.MinimumSavingsTokens < 0 ||
		!(cp.TriggerRatio > 0 && cp.TriggerRatio < 1) {
		return nil, errors.New("Elision requires a positive context window, nonnegative reserves and savings, and a trigger ratio between zero and one")
	}
	if cp.MinimumSavingsTokens == 0 {
		cp.MinimumSavingsTokens = max(256, cp.ContextWindowTokens/100)
	}
	return &cp, nil
}

type ElisionMetrics struct {
	TokensBefore              int `json:"tokens_before"`
	TokensAfter               int `json:"tokens_after"`
	ResultsElided             int `json:"results_elided"`
	CacheExpectedPrefixTokens int `json:"cache_expected_prefix_tokens"`
}

type ElisionReplacement struct {
	MessageIndex int `json:"message_index"`
}

type ElisionRecord struct {
	Version       uint16               `json:"version"`
	Revision      uint64               `json:"revision"`
	ClearRevision uint64               `json:"clear_revision,omitempty"`
	Replacements  []ElisionReplacement `json:"replacements"`
	Metrics       ElisionMetrics       `json:"metrics"`
}

func ElisionStateFrom(states map[string]json.RawMessage) (ElisionRecord, error) {
	raw, present := states[ElisionCapability]
	if !present {
		return ElisionRecord{}, nil
	}
	var state ElisionRecord
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, fmt.Errorf("decode Elision state: %w", err)
	}
	clearState, present, err := ClearStateFrom(states)
	if err != nil {
		return ElisionRecord{}, err
	}
	if present && state.ClearRevision < clearState.Revision {
		return ElisionRecord{}, nil
	}
	if state.Version != 1 || state.Revision == 0 || len(state.Replacements) == 0 || len(state.Replacements) > MaxElisionReplacements {
		return state, errors.New("durable Elision state is invalid")
	}
	prev := -1
	for _, rep := range state.Replacements {
		if rep.MessageIndex <= prev {
			return state, errors.New("durable Elision source coordinates are invalid")
		}
		prev = rep.MessageIndex
	}
	return state, nil
}

func (state ElisionRecord) Project(messages []*agentschema.Message) ([]*agentschema.Message, error) {
	return state.ProjectArchive(messages, nil)
}

func (state ElisionRecord) ProjectArchive(messages []*agentschema.Message, archive *HistoryArchive) ([]*agentschema.Message, error) {
	projected := agentschema.CloneMessages(messages)
	for _, rep := range state.Replacements {
		idx := archive.Local(rep.MessageIndex)
		if idx < 0 || idx >= len(messages) || !archive.Contains(rep.MessageIndex) {
			return nil, errors.New("Elision source is outside canonical history")
		}
		m := messages[idx]
		if m == nil || m.Role != agentschema.ToolRole {
			return nil, fmt.Errorf("Elision target at message %d is not a tool result", idx)
		}
		stub := ElisionPlaceholder(m)
		if stub == "" {
			return nil, fmt.Errorf("Elision source is no longer recoverable at message %d", idx)
		}
		projected[idx].Content = stub
	}
	return projected, nil
}

func ElisionForHistory(state ElisionRecord, compaction CompactionRecord, present bool) ElisionRecord {
	if !present || compaction.ReplacementTo <= 0 || len(state.Replacements) == 0 {
		return state
	}
	filtered := state
	filtered.Replacements = make([]ElisionReplacement, 0, len(state.Replacements))
	for _, rep := range state.Replacements {
		if rep.MessageIndex >= compaction.ReplacementTo {
			filtered.Replacements = append(filtered.Replacements, rep)
		}
	}
	if len(filtered.Replacements) == 0 {
		filtered.Metrics = ElisionMetrics{}
	}
	return filtered
}

func EffectiveHistoryMessages(messages []*agentschema.Message, elision ElisionRecord, compaction CompactionRecord, present bool, summaryLimit int) ([]*agentschema.Message, error) {
	return (*HistoryArchive)(nil).EffectiveHistoryMessages(messages, elision, compaction, present, summaryLimit)
}

func (archive *HistoryArchive) EffectiveHistoryMessages(messages []*agentschema.Message, elision ElisionRecord, compaction CompactionRecord, present bool, summaryLimit int) ([]*agentschema.Message, error) {
	projected, err := ElisionForHistory(elision, compaction, present).ProjectArchive(messages, archive)
	if err != nil {
		return nil, err
	}
	return archive.EffectiveCompactionMessages(projected, compaction, present, summaryLimit)
}

func ElisionPlaceholder(m *agentschema.Message) string {
	if m == nil || m.Role != agentschema.ToolRole || m.ToolResult == nil ||
		len(m.Attachments) != 0 || len(m.MultiContent) != 0 || len(m.AssistantGenMultiContent) != 0 {
		return ""
	}
	r := m.ToolResult
	if r.Status != agentschema.ToolResultSuccess || r.SyntheticReason != "" ||
		r.ResultRetention == agentschema.ToolResultProtected || r.ContextHints == nil ||
		(r.ArtifactPersistence != nil && r.ArtifactPersistence.Attempted && !r.ArtifactPersistence.Complete) {
		return ""
	}
	rec := r.ContextHints.Recovery
	var instruction string
	switch rec.Kind {
	case agentschema.ToolResultRecoveryRead, agentschema.ToolResultRecoveryRefetch, agentschema.ToolResultRecoveryRerun:
		if len(rec.Reference) == 0 || !completeElisionReference(rec.Reference) {
			return ""
		}
		enc, err := json.Marshal(rec.Reference)
		if err != nil {
			return ""
		}
		action := "Read current content again with the original tool"
		if rec.Kind == agentschema.ToolResultRecoveryRefetch {
			action = "Fetch the source again with the original tool"
		} else if rec.Kind == agentschema.ToolResultRecoveryRerun {
			action = "Rerun the retained read-only tool invocation"
		}
		instruction = action + " and these arguments: " + string(enc) + ". The source may have changed since this observation."
	case agentschema.ToolResultRecoveryArtifact:
		for _, a := range r.Artifacts {
			if a.ReadablePath != "" && a.ReadablePath == rec.ArtifactPath && a.Complete && a.ContentType != "" &&
				(a.Purpose == agentschema.ToolArtifactPurposeCompleteModelOutput || a.Purpose == agentschema.ToolArtifactPurposeCompleteToolOutput) {
				instruction = "Read the complete saved output at " + a.ReadablePath + ". Do not repeat the original operation to recover its output."
				break
			}
		}
		if instruction == "" {
			return ""
		}
	default:
		return ""
	}
	stub := "[Earlier tool output elided; status=success.] " + instruction
	if r.ProtectedReceipt != nil {
		enc, err := json.Marshal(r.ProtectedReceipt)
		if err != nil {
			return ""
		}
		stub += "\nOperation receipt: " + string(enc)
	}
	if len(stub) > 12*1024 {
		return ""
	}
	return stub
}

func completeElisionReference(value any) bool {
	switch v := value.(type) {
	case string:
		return !strings.Contains(v, agentschema.ToolResultHintRedactedValue) && !strings.Contains(v, agentschema.ToolResultHintTruncatedValue) &&
			!strings.HasSuffix(strings.ToLower(strings.TrimSpace(v)), "...[truncated]")
	case map[string]any:
		for k, child := range v {
			if !completeElisionReference(k) || !completeElisionReference(child) {
				return false
			}
		}
	case []any:
		for _, child := range v {
			if !completeElisionReference(child) {
				return false
			}
		}
	case nil, bool, json.Number, float64, int:
	default:
		return false
	}
	return true
}
