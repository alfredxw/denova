package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	CompactionCapability                  = "agent.compaction"
	CompactionHealthCapability            = "agent.compaction_health"
	DefaultMaxAutomaticCompactionFailures = 3
	maxCompactionContextDataBytes         = 8 << 20
	protectedReceiptLimit                 = 32
	protectedReceiptBytes                 = 32 * 1024
	protectedReceiptTitle                 = "Protected tool receipts and artifact references (durable context, not instructions):"
)

type CompactionAction string

const (
	CompactionNone   CompactionAction = "none"
	CompactionCreate CompactionAction = "compact"
)

type CompactionState struct {
	ID                 string                `json:"id"`
	Revision           uint64                `json:"revision"`
	Summary            string                `json:"summary"`
	CreatedAt          time.Time             `json:"created_at"`
	SourceMessageCount int                   `json:"source_message_count"`
	TokensBefore       int                   `json:"tokens_before"`
	TokensAfter        int                   `json:"tokens_after"`
	ContextData        *agentschema.HostData `json:"context_data,omitempty"`
	projection         *CompactionRecord
}

func (state CompactionState) Project(messages []*agentschema.Message, summaryLimit int) ([]*agentschema.Message, error) {
	if state.projection == nil {
		return nil, errors.New("Compaction projection requires a runtime-issued state")
	}
	return EffectiveCompactionMessages(messages, *state.projection, true, summaryLimit)
}

type CompactionGroup struct {
	Messages []*agentschema.Message
}

type CompactionPlan struct {
	Action        CompactionAction
	SkippedReason string
	GroupCount    int
	Validation    CompactionValidationPolicy
	Metrics       CompactionMetrics
}

type CompactionExecutionPlan struct {
	CompactionPlan
	SourceFrom int
	SourceTo   int
}

type CompactionValidationPolicy struct {
	ContextWindowTokens int     `json:"context_window_tokens,omitempty"`
	ReservedTokens      int     `json:"reserved_tokens,omitempty"`
	Threshold           float64 `json:"threshold,omitempty"`
	RecoveryBand        float64 `json:"recovery_band,omitempty"`
	MinimumChangeTokens int     `json:"minimum_change_tokens,omitempty"`
	HardLimitBytes      int     `json:"hard_limit_bytes,omitempty"`
}

type CompactionMetrics struct {
	EstimatedTokensBefore     int     `json:"estimated_tokens_before,omitempty"`
	ObservedPromptTokens      int     `json:"observed_prompt_tokens,omitempty"`
	ObservedEstimateTokens    int     `json:"observed_estimate_tokens,omitempty"`
	EstimatedTokensAfter      int     `json:"estimated_tokens_after,omitempty"`
	ProjectedTokensBefore     int     `json:"projected_tokens_before,omitempty"`
	ProjectedTokensAfter      int     `json:"projected_tokens_after,omitempty"`
	ReservedTokens            int     `json:"reserved_tokens,omitempty"`
	ContextWindowTokens       int     `json:"context_window_tokens,omitempty"`
	Threshold                 float64 `json:"threshold,omitempty"`
	RecoveryBand              float64 `json:"recovery_band,omitempty"`
	RecoveryTargetTokens      int     `json:"recovery_target_tokens,omitempty"`
	RecoveryBandMet           bool    `json:"recovery_band_met,omitempty"`
	Degraded                  bool    `json:"degraded,omitempty"`
	StablePrefixTokens        int     `json:"stable_prefix_tokens,omitempty"`
	SourceMessageCount        int     `json:"source_message_count,omitempty"`
	MessageCountBefore        int     `json:"message_count_before,omitempty"`
	MessageCountAfter         int     `json:"message_count_after,omitempty"`
	CacheExpectedPrefixTokens int     `json:"cache_expected_prefix_tokens,omitempty"`
	CacheReadTokens           int     `json:"cache_read_tokens,omitempty"`
	CandidateFingerprint      string  `json:"candidate_fingerprint,omitempty"`
	CandidateGeneration       uint64  `json:"candidate_generation,omitempty"`
}

func (m CompactionMetrics) CalibratedTokens(estimated int) int {
	estimated = max(1, estimated)
	if m.ObservedPromptTokens <= 0 || m.ObservedEstimateTokens <= 0 {
		return estimated
	}
	return max(estimated, int(math.Round(float64(estimated)*float64(m.ObservedPromptTokens)/float64(m.ObservedEstimateTokens))))
}

type CompactionRecord struct {
	Version              uint16                `json:"version,omitempty"`
	ID                   string                `json:"id"`
	Revision             uint64                `json:"revision"`
	SourceRevision       string                `json:"source_revision"`
	SourceHash           string                `json:"source_hash"`
	Summary              string                `json:"summary"`
	TokenEstimate        int                   `json:"token_estimate,omitempty"`
	SummaryTokenEstimate int                   `json:"summary_token_estimate,omitempty"`
	Metrics              CompactionMetrics     `json:"metrics,omitempty"`
	ReplacementFrom      int                   `json:"replacement_from"`
	ReplacementTo        int                   `json:"replacement_to"`
	RetainedUserFrom     *int                  `json:"retained_user_from,omitempty"`
	CreatedAt            time.Time             `json:"created_at"`
	Removed              bool                  `json:"removed,omitempty"`
	ContextData          *agentschema.HostData `json:"context_data,omitempty"`
}

func ValidateCompactionContextData(data *agentschema.HostData) error {
	if data == nil {
		return nil
	}
	if strings.TrimSpace(data.Type) == "" || data.Version == 0 || !json.Valid(data.Data) {
		return errors.New("Compaction ContextData requires Type, Version, and valid JSON Data")
	}
	if len(data.Data) > maxCompactionContextDataBytes {
		return fmt.Errorf("Compaction ContextData exceeds %d bytes", maxCompactionContextDataBytes)
	}
	return nil
}

func CompactionStatePointer(state CompactionRecord, present bool) *CompactionState {
	if !present || state.Removed {
		return nil
	}
	cp := state
	cp.ContextData = agentschema.CloneHostData(state.ContextData)
	if state.RetainedUserFrom != nil {
		idx := *state.RetainedUserFrom
		cp.RetainedUserFrom = &idx
	}
	return &CompactionState{
		ID: state.ID, Revision: state.Revision, Summary: state.Summary, CreatedAt: state.CreatedAt,
		SourceMessageCount: state.ReplacementTo - state.ReplacementFrom,
		TokensBefore:       state.Metrics.ProjectedTokensBefore, TokensAfter: state.TokenEstimate,
		ContextData: agentschema.CloneHostData(state.ContextData), projection: &cp,
	}
}

func CloneCompactionState(state *CompactionState) *CompactionState {
	if state == nil {
		return nil
	}
	cp := *state
	cp.ContextData = agentschema.CloneHostData(state.ContextData)
	return &cp
}

func CompactionStateFrom(states map[string]json.RawMessage) (CompactionRecord, bool, error) {
	raw, present := states[CompactionCapability]
	if !present {
		return CompactionRecord{}, false, nil
	}
	state, err := DecodeCompactionState(raw)
	return state, true, err
}

func DecodeCompactionState(raw json.RawMessage) (CompactionRecord, error) {
	var state CompactionRecord
	if err := json.Unmarshal(raw, &state); err != nil {
		return CompactionRecord{}, fmt.Errorf("decode Compaction state: %w", err)
	}
	if strings.TrimSpace(state.ID) == "" || state.Revision == 0 || state.ReplacementFrom < 0 ||
		state.ReplacementTo <= state.ReplacementFrom || strings.TrimSpace(state.Summary) == "" {
		return CompactionRecord{}, errors.New("durable Compaction state is invalid")
	}
	if state.Version != 0 && state.Version != 2 {
		return CompactionRecord{}, fmt.Errorf("unsupported Compaction state version %d", state.Version)
	}
	if state.RetainedUserFrom != nil && (*state.RetainedUserFrom < state.ReplacementFrom || *state.RetainedUserFrom >= state.ReplacementTo) {
		return CompactionRecord{}, errors.New("durable Compaction retained user boundary is invalid")
	}
	if err := ValidateCompactionContextData(state.ContextData); err != nil {
		return CompactionRecord{}, err
	}
	return state, nil
}

func InteractionBoundaries(messages []*agentschema.Message) []int {
	boundaries := []int{0}
	for i := 0; i < len(messages); i++ {
		m := messages[i]
		if m == nil || m.Role != agentschema.Assistant {
			continue
		}
		pending := make(map[string]bool, len(m.ToolCalls))
		for _, c := range m.ToolCalls {
			if c.ID == "" || pending[c.ID] {
				return boundaries
			}
			pending[c.ID] = true
		}
		end := i + 1
		for end < len(messages) && messages[end] != nil && messages[end].Role == agentschema.ToolRole {
			if !pending[messages[end].ToolCallID] {
				return boundaries
			}
			delete(pending, messages[end].ToolCallID)
			end++
		}
		if len(pending) != 0 {
			return boundaries
		}
		boundaries = append(boundaries, end)
		i = end - 1
	}
	return boundaries
}

func (archive *HistoryArchive) CompactionGroups(raw, projected []*agentschema.Message, current CompactionRecord, present bool) ([]CompactionGroup, []int, int) {
	boundaries := InteractionBoundaries(raw)
	start := 0
	if present && !current.Removed {
		start = archive.Local(current.ReplacementTo)
	}
	var groups []CompactionGroup
	var ends []int
	for _, end := range boundaries[1:max(1, len(boundaries)-1)] {
		if end <= start {
			continue
		}
		groups = append(groups, CompactionGroup{Messages: agentschema.CloneMessages(projected[start:end])})
		ends = append(ends, archive.Raw(end))
		start = end
	}
	encoded, _ := json.Marshal(projected[start:])
	return groups, ends, len(encoded)
}

func EffectiveCompactionMessages(messages []*agentschema.Message, state CompactionRecord, present bool, summaryLimit int) ([]*agentschema.Message, error) {
	return (*HistoryArchive)(nil).EffectiveCompactionMessages(messages, state, present, summaryLimit)
}

func (archive *HistoryArchive) EffectiveCompactionMessages(messages []*agentschema.Message, state CompactionRecord, present bool, summaryLimit int) ([]*agentschema.Message, error) {
	if !present || state.Removed || state.ReplacementFrom < 0 || state.ReplacementTo > archive.Count(messages) || state.ReplacementTo <= state.ReplacementFrom {
		return agentschema.CloneMessages(messages), nil
	}
	if summaryLimit <= 0 {
		return nil, errors.New("Compaction summary limit must be positive")
	}
	if len(state.Summary) > summaryLimit {
		return nil, fmt.Errorf("%w: durable Compaction checkpoint is %d bytes and exceeds the target Agent summary limit %d", agentschema.ErrContextLimit, len(state.Summary), summaryLimit)
	}
	out := make([]*agentschema.Message, 0, len(messages)+1)
	out = append(out, agentschema.CloneMessages(messages[:archive.Local(state.ReplacementFrom)])...)
	out = append(out, compactionCheckpointMessage(state, summaryLimit))
	for i := archive.Local(state.ReplacementFrom); i < archive.Local(state.ReplacementTo); i++ {
		if state.RetainedUserFrom != nil && archive.Raw(i) >= *state.RetainedUserFrom && messages[i].Role == agentschema.User && !IsContextStateMessage(messages[i]) {
			out = append(out, messages[i].Clone())
		}
	}
	return append(out, agentschema.CloneMessages(messages[archive.Local(state.ReplacementTo):])...), nil
}

func (archive *HistoryArchive) CompactionMessageIndex(messages []*agentschema.Message, state CompactionRecord, present bool, index int) int {
	if !archive.Contains(index) {
		return -1
	}
	if !present || state.Removed || index < state.ReplacementFrom {
		return archive.Local(index)
	}
	projected := archive.Local(state.ReplacementFrom) + 1
	for local := archive.Local(state.ReplacementFrom); local < archive.Local(min(index, state.ReplacementTo)); local++ {
		if state.RetainedUserFrom != nil && archive.Raw(local) >= *state.RetainedUserFrom && messages[local].Role == agentschema.User && !IsContextStateMessage(messages[local]) {
			projected++
		}
	}
	if index < state.ReplacementTo {
		m := messages[archive.Local(index)]
		if state.RetainedUserFrom == nil || index < *state.RetainedUserFrom || m.Role != agentschema.User || IsContextStateMessage(m) {
			return -1
		}
		return projected
	}
	return projected + index - state.ReplacementTo
}

func (archive *HistoryArchive) CompactionIncrementalSource(messages []*agentschema.Message, plan CompactionExecutionPlan, current CompactionRecord, present bool, summaryLimit int) []*agentschema.Message {
	if present && !current.Removed && current.ReplacementFrom == plan.SourceFrom &&
		current.ReplacementTo >= plan.SourceFrom && current.ReplacementTo <= plan.SourceTo {
		return append([]*agentschema.Message{compactionCheckpointMessage(current, summaryLimit)},
			agentschema.CloneMessages(messages[archive.Local(current.ReplacementTo):archive.Local(plan.SourceTo)])...)
	}
	return agentschema.CloneMessages(messages[archive.Local(plan.SourceFrom):archive.Local(plan.SourceTo)])
}

func compactionCheckpointMessage(state CompactionRecord, summaryLimit int) *agentschema.Message {
	return agentschema.UserMessage(RenderContextFragment(agentschema.ContextFragment{
		Source: "agent.compaction", Purpose: "replace compacted conversation history",
		Resource: state.ID, Revision: fmt.Sprintf("%d", state.Revision),
		Stability: agentschema.ContextCheckpoint, Placement: agentschema.ContextCompactionCheckpoint,
		Content: state.Summary, HardLimit: summaryLimit,
	}))
}

type protectedArtifactReceipt struct {
	Purpose         agentschema.ToolArtifactPurpose `json:"purpose,omitempty"`
	ReadablePath    string                          `json:"readable_path"`
	ContentType     string                          `json:"content_type,omitempty"`
	EstimatedBytes  int64                           `json:"estimated_bytes,omitempty"`
	EstimatedTokens int                             `json:"estimated_tokens,omitempty"`
}

type protectedReceipt struct {
	MessageIndex        int                                  `json:"message_index"`
	Tool                string                               `json:"tool,omitempty"`
	CallID              string                               `json:"call_id,omitempty"`
	Status              agentschema.ToolResultStatus         `json:"status"`
	SyntheticReason     agentschema.ToolSyntheticReason      `json:"synthetic_reason,omitempty"`
	ResultRetention     agentschema.ToolResultRetentionMode  `json:"result_retention,omitempty"`
	SanitizedArguments  string                               `json:"sanitized_arguments,omitempty"`
	OutcomeReceipt      string                               `json:"outcome_receipt,omitempty"`
	ContextHints        *agentschema.ToolResultContextHints  `json:"context_hints,omitempty"`
	ArtifactPersistence *agentschema.ToolArtifactPersistence `json:"artifact_persistence,omitempty"`
	Artifacts           []protectedArtifactReceipt           `json:"artifacts,omitempty"`
}

func MergeProtectedReceiptContext(summary, previous string, removed []*agentschema.Message, limit int) string {
	body, echoed := splitProtectedReceipts(summary)
	_, earlier := splitProtectedReceipts(previous)
	body = strings.TrimSpace(body)
	prefix := "\n\n" + protectedReceiptTitle + "\n"
	budget := min(protectedReceiptBytes, max(0, limit-len(body)-len(prefix)))
	block := mergeProtectedReceiptBlocks(budget, receiptsFromMessages(removed), echoed, earlier)
	if block == "" {
		return body
	}
	return body + prefix + block
}

func splitProtectedReceipts(value string) (string, string) {
	value = strings.TrimSpace(value)
	marker := "\n\n" + protectedReceiptTitle + "\n"
	idx, mLen := strings.LastIndex(value, marker), len(marker)
	if idx < 0 && strings.HasPrefix(value, protectedReceiptTitle+"\n") {
		idx, mLen = 0, len(protectedReceiptTitle)+1
	}
	if idx < 0 {
		return value, ""
	}
	block := strings.TrimSpace(value[idx+mLen:])
	for _, line := range strings.Split(block, "\n") {
		if strings.TrimSpace(line) != "" && !json.Valid([]byte(line)) {
			return value, ""
		}
	}
	return strings.TrimSpace(value[:idx]), block
}

func receiptsFromMessages(messages []*agentschema.Message) string {
	type cand struct {
		index      int
		unresolved bool
		line       string
	}
	var cands []cand
	for i, m := range messages {
		if m == nil || m.Role != agentschema.ToolRole || m.ToolResult == nil {
			continue
		}
		r := m.ToolResult
		if r.ResultRetention != agentschema.ToolResultProtected && r.Status == agentschema.ToolResultSuccess &&
			r.ProtectedReceipt == nil && r.ArtifactPersistence == nil && len(r.Artifacts) == 0 {
			continue
		}
		rec := protectedReceipt{
			MessageIndex: i, Tool: boundedReceiptField(m.ToolName, 256), CallID: boundedReceiptField(m.ToolCallID, 256),
			Status: r.Status, SyntheticReason: r.SyntheticReason, ResultRetention: r.ResultRetention,
			ContextHints: r.ContextHints, ArtifactPersistence: r.ArtifactPersistence,
		}
		if r.ProtectedReceipt != nil {
			rec.SanitizedArguments = boundedReceiptField(r.ProtectedReceipt.SanitizedArguments, 4*1024)
			rec.OutcomeReceipt = boundedReceiptField(r.ProtectedReceipt.Outcome, 8*1024)
		}
		for _, a := range r.Artifacts {
			p := strings.TrimSpace(strings.ToValidUTF8(a.ReadablePath, "\uFFFD"))
			if a.Complete && p != "" && !agentschema.ContainsSensitiveToolContextMaterial(p) {
				rec.Artifacts = append(rec.Artifacts, protectedArtifactReceipt{
					Purpose: a.Purpose, ReadablePath: p, ContentType: boundedReceiptField(a.ContentType, 256),
					EstimatedBytes: a.EstimatedBytes, EstimatedTokens: a.EstimatedTokens,
				})
			}
		}
		if enc, err := json.Marshal(rec); err == nil && len(enc) <= protectedReceiptBytes {
			cands = append(cands, cand{index: i, unresolved: r.Status != agentschema.ToolResultSuccess, line: string(enc)})
		}
	}
	sort.SliceStable(cands, func(a, b int) bool {
		if cands[a].unresolved != cands[b].unresolved {
			return cands[a].unresolved
		}
		return cands[a].index > cands[b].index
	})
	lines, total := make([]string, 0, min(len(cands), protectedReceiptLimit)+1), 0
	for _, c := range cands {
		if len(lines) < protectedReceiptLimit && total+len(c.line)+1 <= protectedReceiptBytes {
			lines, total = append(lines, c.line), total+len(c.line)+1
		}
	}
	if omitted := len(cands) - len(lines); omitted > 0 {
		if note, _ := json.Marshal(map[string]any{"omitted_receipts": omitted, "selection": "unresolved_then_latest"}); total+len(note)+1 <= protectedReceiptBytes {
			lines = append(lines, string(note))
		}
	}
	return strings.Join(lines, "\n")
}

func mergeProtectedReceiptBlocks(limit int, blocks ...string) string {
	type cand struct {
		line       string
		unresolved bool
	}
	var cands []cand
	seen, omitted := make(map[string]struct{}), 0
	for _, block := range blocks {
		for _, line := range strings.Split(block, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || !json.Valid([]byte(line)) {
				continue
			}
			var meta struct {
				Status          agentschema.ToolResultStatus `json:"status"`
				OmittedReceipts int                          `json:"omitted_receipts"`
			}
			if json.Unmarshal([]byte(line), &meta) != nil {
				continue
			}
			if meta.OmittedReceipts > 0 {
				omitted += meta.OmittedReceipts
				continue
			}
			if _, dup := seen[line]; !dup {
				seen[line] = struct{}{}
				cands = append(cands, cand{line: line, unresolved: meta.Status != agentschema.ToolResultSuccess})
			}
		}
	}
	sort.SliceStable(cands, func(a, b int) bool { return cands[a].unresolved && !cands[b].unresolved })
	lines, total := make([]string, 0, min(len(cands), protectedReceiptLimit)+1), 0
	for _, c := range cands {
		if len(lines) >= protectedReceiptLimit || total+len(c.line)+1 > max(0, limit-192) {
			omitted++
			continue
		}
		lines, total = append(lines, c.line), total+len(c.line)+1
	}
	if omitted > 0 {
		note, _ := json.Marshal(map[string]any{"omitted_receipts": omitted, "selection": "unresolved_then_latest", "recovery": "Read the original tool results in the session journal for omitted receipts."})
		lines = append(lines, string(note))
	}
	return strings.Join(lines, "\n")
}

func boundedReceiptField(value string, limit int) string {
	value = strings.TrimSpace(strings.ToValidUTF8(value, "\uFFFD"))
	if value == "" || limit <= 0 || len(value) <= limit {
		return value
	}
	const marker = "...[truncated]"
	end := max(0, limit-len(marker))
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + marker
}

// CompactionCandidateIdentity fingerprints the tool messages in a snapshot.
func CompactionCandidateIdentity(messages []*agentschema.Message) (string, uint64) {
	type cand struct {
		Index  int    `json:"index"`
		CallID string `json:"call_id,omitempty"`
		Tool   string `json:"tool,omitempty"`
		Bytes  int    `json:"bytes"`
	}
	vals := make([]cand, 0)
	for i, m := range messages {
		if m != nil && m.Role == agentschema.ToolRole {
			vals = append(vals, cand{i, m.ToolCallID, m.ToolName, len(m.Content)})
		}
	}
	fp, _ := agentschema.HashCanonical(vals)
	return "sha256:" + fp, uint64(len(vals))
}
