// Package history computes active context, message coordinates, compaction, and
// elision from detached values. It owns no running handles, goroutines, or stores.
package history

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

const ClearCapability = "agent.clear"

type ClearState struct {
	Revision                  uint64    `json:"revision"`
	CompactionRevisionAtClear uint64    `json:"compaction_revision_at_clear,omitempty"`
	ClearedAt                 time.Time `json:"cleared_at"`
}

func DecodeClearState(raw json.RawMessage) (ClearState, error) {
	var state ClearState
	if err := json.Unmarshal(raw, &state); err != nil {
		return ClearState{}, err
	}
	if state.Revision == 0 || state.ClearedAt.IsZero() {
		return ClearState{}, errors.New("durable Clear state is invalid")
	}
	return state, nil
}

func ClearStateFrom(states map[string]json.RawMessage) (ClearState, bool, error) {
	raw, present := states[ClearCapability]
	if !present {
		return ClearState{}, false, nil
	}
	state, err := DecodeClearState(raw)
	return state, true, err
}

func ClearCompaction(current CompactionRecord, present bool, clearState ClearState, clearPresent bool) (CompactionRecord, bool) {
	if clearPresent && present && current.Revision <= clearState.CompactionRevisionAtClear {
		return CompactionRecord{}, false
	}
	return current, present
}

type ContextFragmentIdentity struct {
	Source, Purpose, Resource, Revision string
	StateID                             string
	Stability                           agentschema.ContextStability
	Placement                           agentschema.ContextPlacement
	Rendering                           agentschema.ContextRendering
	Role                                agentschema.RoleType
	ContentHash                         string
	Bytes                               int
}

func EffectiveContextRendering(r agentschema.ContextRendering) agentschema.ContextRendering {
	if r == "" {
		return agentschema.ContextRenderAttributed
	}
	return r
}

func RenderContextFragment(f agentschema.ContextFragment) string {
	if EffectiveContextRendering(f.Rendering) == agentschema.ContextRenderVerbatim {
		return f.Content
	}
	prov := fmt.Sprintf("Source: %s\nPurpose: %s\nResource: %s", f.Source, f.Purpose, f.Resource)
	if rev := strings.TrimSpace(f.Revision); rev != "" {
		prov += "\nRevision: " + rev
	}
	return "# Context\n\n" + prov + "\n\n" + f.Content
}

// HistoryArchive omits one compacted interval while preserving raw coordinates.
type HistoryArchive struct {
	From     int   `json:"from"`
	To       int   `json:"to"`
	Retained []int `json:"retained,omitempty"`
}

func (a *HistoryArchive) Local(index int) int {
	if a == nil || index < a.From {
		return index
	}
	if index < a.To {
		return a.From + sort.SearchInts(a.Retained, index)
	}
	return index - (a.To - a.From - len(a.Retained))
}

func (a *HistoryArchive) Raw(index int) int {
	if a == nil || index < a.From {
		return index
	}
	if index < a.From+len(a.Retained) {
		return a.Retained[index-a.From]
	}
	return index + a.To - a.From - len(a.Retained)
}

func (a *HistoryArchive) Count(messages []*agentschema.Message) int { return a.Raw(len(messages)) }

func (a *HistoryArchive) Contains(index int) bool {
	if a == nil || index < a.From || index >= a.To {
		return true
	}
	i := sort.SearchInts(a.Retained, index)
	return i < len(a.Retained) && a.Retained[i] == index
}

func (a *HistoryArchive) Validate(messages []*agentschema.Message) error {
	if a == nil {
		return nil
	}
	if a.From < 0 || a.To <= a.From || a.From+len(a.Retained) > len(messages) {
		return errors.New("invalid archived history interval")
	}
	prev := a.From - 1
	for _, idx := range a.Retained {
		if idx <= prev || idx >= a.To {
			return errors.New("invalid retained history coordinate")
		}
		prev = idx
	}
	return nil
}

func (a *HistoryArchive) SelectMessages(full []*agentschema.Message) ([]*agentschema.Message, error) {
	if a == nil {
		return full, nil
	}
	if a.To > len(full) {
		return nil, errors.New("archived history is outside canonical messages")
	}
	out := make([]*agentschema.Message, 0, len(full)-(a.To-a.From)+len(a.Retained))
	out = append(out, full[:a.From]...)
	for _, idx := range a.Retained {
		out = append(out, full[idx])
	}
	return append(out, full[a.To:]...), nil
}

func ArchiveHistory(messages []*agentschema.Message, previous *HistoryArchive, compact CompactionRecord, state ContextStateSnapshot) ([]*agentschema.Message, *HistoryArchive) {
	if compact.Removed || compact.ReplacementTo <= compact.ReplacementFrom || compact.ReplacementTo > previous.Count(messages) {
		return messages, previous
	}
	keep := make(map[int]bool, len(state.Sections))
	for _, s := range state.Sections {
		keep[s.MessageIndex] = true
	}
	next := &HistoryArchive{From: compact.ReplacementFrom, To: compact.ReplacementTo}
	var result []*agentschema.Message
	for local, msg := range messages {
		idx := previous.Raw(local)
		if idx >= next.From && idx < next.To {
			if !keep[idx] && !(compact.RetainedUserFrom != nil && idx >= *compact.RetainedUserFrom && msg.Role == agentschema.User && !IsContextStateMessage(msg)) {
				continue
			}
			next.Retained = append(next.Retained, idx)
		}
		result = append(result, msg)
	}
	return result, next
}

const (
	contextStateMessageExtraKey  = "agent.context_state"
	contextStateMessageVersion   = "v1"
	contextStateOperationExtra   = "agent.context_state.operation"
	contextStateIDExtra          = "agent.context_state.id"
	contextStateSourceExtra      = "agent.context_state.source"
	contextStatePurposeExtra     = "agent.context_state.purpose"
	contextStateResourceExtra    = "agent.context_state.resource"
	contextStateRevisionExtra    = "agent.context_state.revision"
	contextStateFingerprintExtra = "agent.context_state.fingerprint"
)

type ContextStateSnapshot struct {
	Generation uint64                         `json:"generation,omitempty"`
	Sections   map[string]contextStateSection `json:"sections,omitempty"`
}

type contextStateSection struct {
	StateID      string `json:"state_id"`
	Source       string `json:"source"`
	Purpose      string `json:"purpose"`
	Resource     string `json:"resource"`
	Revision     string `json:"revision,omitempty"`
	Fingerprint  string `json:"fingerprint"`
	MessageIndex int    `json:"message_index"`
	Removed      bool   `json:"removed,omitempty"`
}

func IsContextStateMessage(m *agentschema.Message) bool {
	if m == nil || m.Extra == nil {
		return false
	}
	v, _ := m.Extra[contextStateMessageExtraKey].(string)
	return v == contextStateMessageVersion
}

func CloneContextStateSnapshot(state ContextStateSnapshot) ContextStateSnapshot {
	clone := ContextStateSnapshot{Generation: state.Generation}
	if len(state.Sections) == 0 {
		return clone
	}
	clone.Sections = make(map[string]contextStateSection, len(state.Sections))
	for id, s := range state.Sections {
		clone.Sections[id] = s
	}
	return clone
}

func (archive *HistoryArchive) AdvanceContextState(raw []*agentschema.Message, fragments []agentschema.ContextFragment, current ContextStateSnapshot, compaction CompactionRecord, compactionPresent bool) ([]*agentschema.Message, ContextStateSnapshot, error) {
	next := CloneContextStateSnapshot(current)
	if next.Sections == nil {
		next.Sections = make(map[string]contextStateSection)
	}
	active := make(map[string]agentschema.ContextFragment)
	var ordered []agentschema.ContextFragment
	for _, f := range fragments {
		if f.Placement == agentschema.ContextStateMessage {
			active[f.StateID] = f
			ordered = append(ordered, f)
		}
	}
	var appended []*agentschema.Message
	appendUpsert := func(f agentschema.ContextFragment, fp, op, prevRev string) {
		idx := archive.Count(raw) + len(appended)
		appended = append(appended, NewContextStateMessage(f, fp, op, prevRev))
		next.Sections[f.StateID] = contextStateSection{
			StateID: f.StateID, Source: f.Source, Purpose: f.Purpose, Resource: f.Resource,
			Revision: f.Revision, Fingerprint: fp, MessageIndex: idx,
		}
	}
	for _, f := range ordered {
		if f.Placement != agentschema.ContextStateMessage || f.Stability != agentschema.ContextSessionState {
			return nil, ContextStateSnapshot{}, errors.New("fingerprint Context State requires a session_state fragment")
		}
		fp, err := agentschema.HashCanonical(struct {
			StateID, Source, Purpose, Resource, Revision string
			Rendering                                    agentschema.ContextRendering
			Content                                      string
			HardLimit                                    int
		}{f.StateID, f.Source, f.Purpose, f.Resource, f.Revision, EffectiveContextRendering(f.Rendering), f.Content, f.HardLimit})
		if err != nil {
			return nil, ContextStateSnapshot{}, err
		}
		if sec, ok := next.Sections[f.StateID]; !ok || sec.Removed {
			appendUpsert(f, fp, "initialize", "")
		} else if sec.Fingerprint != fp {
			appendUpsert(f, fp, "update", sec.Revision)
		}
	}
	var removed []string
	for id, sec := range next.Sections {
		if _, ok := active[id]; !ok && !sec.Removed {
			removed = append(removed, id)
		}
	}
	sort.Strings(removed)
	for _, id := range removed {
		sec := next.Sections[id]
		sec.MessageIndex, sec.Removed = archive.Count(raw)+len(appended), true
		appended = append(appended, newContextStateRemovalMessage(sec))
		next.Sections[id] = sec
	}
	if compactionPresent && !compaction.Removed {
		ids := make([]string, 0, len(next.Sections))
		for id := range next.Sections {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			sec := next.Sections[id]
			if sec.MessageIndex < compaction.ReplacementFrom || sec.MessageIndex >= compaction.ReplacementTo {
				continue
			}
			if sec.Removed {
				sec.MessageIndex = archive.Count(raw) + len(appended)
				appended = append(appended, newContextStateRemovalMessage(sec))
				next.Sections[id] = sec
				continue
			}
			f, ok := active[id]
			if !ok {
				return nil, ContextStateSnapshot{}, fmt.Errorf("active Context State section %q has no materialized fragment", id)
			}
			appendUpsert(f, sec.Fingerprint, "restore", sec.Revision)
		}
	}
	if len(appended) > 0 {
		next.Generation++
	}
	return appended, next, nil
}

func contextStateExtra(op, id, src, purpose, res, rev, fp string) map[string]any {
	return map[string]any{
		contextStateMessageExtraKey: contextStateMessageVersion, contextStateOperationExtra: op,
		contextStateIDExtra: id, contextStateSourceExtra: src, contextStatePurposeExtra: purpose,
		contextStateResourceExtra: res, contextStateRevisionExtra: rev, contextStateFingerprintExtra: fp,
	}
}

func NewContextStateMessage(f agentschema.ContextFragment, fp, op, prevRev string) *agentschema.Message {
	sum := sha256.Sum256([]byte(f.Content))
	lines := []string{
		"# Context state update", "",
		"State ID: " + f.StateID, "Source: " + f.Source, "Purpose: " + f.Purpose, "Resource: " + f.Resource,
	}
	if rev := strings.TrimSpace(f.Revision); rev != "" {
		lines = append(lines, "Revision: "+rev)
	}
	if prevRev = strings.TrimSpace(prevRev); prevRev != "" && prevRev != strings.TrimSpace(f.Revision) {
		lines = append(lines, "Previous revision: "+prevRev)
	}
	lines = append(lines, "Content SHA-256: "+hex.EncodeToString(sum[:]), "Operation: "+op, "", f.Content)
	m := agentschema.UserMessage(strings.Join(lines, "\n"))
	m.Extra = contextStateExtra("upsert", f.StateID, f.Source, f.Purpose, f.Resource, f.Revision, fp)
	return m
}

func newContextStateRemovalMessage(s contextStateSection) *agentschema.Message {
	m := agentschema.UserMessage(strings.Join([]string{
		"# Context state update", "",
		"State ID: " + s.StateID, "Source: " + s.Source, "Purpose: " + s.Purpose, "Resource: " + s.Resource,
		"Operation: remove", "",
		"This state section is no longer active. Do not rely on values from its earlier updates.",
	}, "\n"))
	m.Extra = contextStateExtra("remove", s.StateID, s.Source, s.Purpose, s.Resource, s.Revision, s.Fingerprint)
	return m
}

func RebuildContextStateSnapshot(messages []*agentschema.Message) (ContextStateSnapshot, error) {
	state := ContextStateSnapshot{Sections: make(map[string]contextStateSection)}
	for i, m := range messages {
		if !IsContextStateMessage(m) {
			continue
		}
		str := func(k string) string { v, _ := m.Extra[k].(string); return v }
		id, op, src, purpose, res, rev, fp := str(contextStateIDExtra), str(contextStateOperationExtra), str(contextStateSourceExtra), str(contextStatePurposeExtra), str(contextStateResourceExtra), str(contextStateRevisionExtra), str(contextStateFingerprintExtra)
		if strings.TrimSpace(id) == "" || strings.TrimSpace(src) == "" || strings.TrimSpace(purpose) == "" ||
			strings.TrimSpace(res) == "" || len(fp) != 64 || (op != "upsert" && op != "remove") {
			return ContextStateSnapshot{}, fmt.Errorf("canonical Context State message %d is incomplete", i)
		}
		state.Generation++
		state.Sections[id] = contextStateSection{
			StateID: id, Source: src, Purpose: purpose, Resource: res, Revision: rev,
			Fingerprint: fp, MessageIndex: i, Removed: op == "remove",
		}
	}
	if len(state.Sections) == 0 {
		state.Sections = nil
	}
	return state, ValidateContextStateSnapshotInArchive(state, messages, nil)
}

func ValidateContextStateSnapshotInArchive(state ContextStateSnapshot, messages []*agentschema.Message, archive *HistoryArchive) error {
	for id, sec := range state.Sections {
		if strings.TrimSpace(id) == "" || sec.StateID != id || strings.TrimSpace(sec.Source) == "" ||
			strings.TrimSpace(sec.Purpose) == "" || strings.TrimSpace(sec.Resource) == "" ||
			len(sec.Fingerprint) != 64 || sec.MessageIndex < 0 || sec.MessageIndex >= archive.Count(messages) || !archive.Contains(sec.MessageIndex) {
			return fmt.Errorf("Agent transcript Context State section %q is invalid", id)
		}
		m := messages[archive.Local(sec.MessageIndex)]
		if m == nil {
			return fmt.Errorf("Agent transcript Context State section %q lost its latest update", id)
		}
		msgID, _ := m.Extra[contextStateIDExtra].(string)
		op, _ := m.Extra[contextStateOperationExtra].(string)
		wantOp := "upsert"
		if sec.Removed {
			wantOp = "remove"
		}
		if !IsContextStateMessage(m) || msgID != id || op != wantOp {
			return fmt.Errorf("Agent transcript Context State section %q lost its latest update", id)
		}
	}
	return nil
}
