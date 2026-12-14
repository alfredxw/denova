package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	agentplan "denova/internal/agents/plan"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	displaySegmentIDEventKey = "display_segment_id"
	displayPhaseEventKey     = "display_phase"
	segThinking              = 0
	segAssistant             = 1

	flushPending uint8 = 1 << iota
	flushSealed
	flushActive
	flushAllParts = flushPending | flushSealed | flushActive
)

var (
	segRoleNames  = [2]string{"thinking", "assistant"}
	segEventNames = [2]string{"thinking", "chunk"}
)

type (
	displayEventSourceKey struct {
		runID, agentName, runPath, subAgentSessionID string
		cycle                                        int
		subAgent                                     bool
	}
	displayTextSegment struct {
		strings.Builder
		id   string
		meta agentEventMetadata
	}
	displaySealedSegment struct {
		roleIdx int
		segment displayTextSegment
	}
	displaySourceRecorder struct {
		key             displayEventSourceKey
		sealed          []displaySealedSegment
		active, pending [2]displayTextSegment // 0=thinking, 1=assistant
	}
	displayEventRecorder struct {
		appender interface {
			AppendDisplayEvent(session.DisplayEvent) error
		}
		sources                       []*displaySourceRecorder
		segmentSeq, cycle             int
		suppressRootAssistantSegments bool
	}
)

func (s *displayTextSegment) take() (out displayTextSegment) {
	out, *s = *s, displayTextSegment{}
	return
}
func (src *displaySourceRecorder) seal(roleIdx int) {
	if src.active[roleIdx].Len() > 0 {
		src.sealed = append(src.sealed, displaySealedSegment{roleIdx, src.active[roleIdx].take()})
	}
}
func (r *displayEventRecorder) source(meta agentEventMetadata, create bool) *displaySourceRecorder {
	key := displayEventSourceKey{meta.RunID, meta.AgentName, strings.Join(meta.RunPath, "\x00"), meta.SubAgentSessionID, cmp.Or(meta.AgentCycle, r.cycle), meta.SubAgent}
	for _, src := range r.sources {
		if src.key == key {
			return src
		}
	}
	if !create {
		return nil
	}
	src := &displaySourceRecorder{key: key}
	r.sources = append(r.sources, src)
	return src
}
func (r *displayEventRecorder) recordText(meta agentEventMetadata, roleIdx int, data map[string]any, content string) {
	if r.appender == nil || content == "" {
		return
	}
	src := r.source(meta, true)
	r.flush(src, flushPending, session.DisplayPhaseProgress)
	if roleIdx == segThinking || meta.SubAgent {
		src.seal(1 - roleIdx)
	}
	seg := &src.active[roleIdx]
	if seg.Len() == 0 {
		r.segmentSeq++
		cleanID := strings.Trim(strings.Map(func(ch rune) rune {
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
				return ch
			}
			return '-'
		}, strings.TrimSpace(meta.RunID)), "-_")
		ord := ""
		if meta.ResponseOrdinal > 0 {
			ord = fmt.Sprintf("-response-%03d", meta.ResponseOrdinal)
		}
		seg.id = fmt.Sprintf("%s-cycle-%03d%s-display-%03d-%s", firstNonEmpty(cleanID, "run"), r.cycle, ord, r.segmentSeq, segRoleNames[roleIdx])
	}
	if data != nil {
		data[displaySegmentIDEventKey] = seg.id
		if roleIdx == segAssistant && !meta.SubAgent {
			data[displayPhaseEventKey] = session.DisplayPhaseCandidate
		}
	}
	seg.meta = meta
	seg.WriteString(content)
}
func (r *displayEventRecorder) completeModelStep(meta agentEventMetadata, hasTools bool) {
	src := r.source(meta, false)
	if r.appender == nil || src == nil {
		return
	}
	switch {
	case meta.SubAgent:
		r.flush(src, flushSealed|flushActive, "")
	case meta.AgentKind == agentrun.AgentKindInteractiveStory:
		r.flush(src, flushPending, session.DisplayPhaseProgress)
		r.flush(src, flushSealed, "")
		r.persistSegment(src.active[segThinking].take(), segThinking, "")
		src.active[segAssistant] = displayTextSegment{}
	case hasTools:
		r.flush(src, flushAllParts, session.DisplayPhaseProgress)
	case len(src.sealed) > 0 || src.active[0].Len() > 0 || src.active[1].Len() > 0:
		r.flush(src, flushPending|flushSealed, session.DisplayPhaseProgress)
		src.pending, src.active = src.active, [2]displayTextSegment{}
	}
}
func (r *displayEventRecorder) finalizeCycle(status agentschema.ResultStatus) {
	if r.appender == nil {
		return
	}
	if status != agentschema.ResultCompleted {
		r.flushAll(flushAllParts, session.DisplayPhasePartial)
		return
	}
	for _, src := range r.sources {
		if src.key.subAgent {
			r.flush(src, flushSealed|flushActive, "")
		} else {
			*src = displaySourceRecorder{key: src.key}
		}
	}
}
func (r *displayEventRecorder) flush(src *displaySourceRecorder, flags uint8, phase string) {
	if r.appender == nil || src == nil {
		return
	}
	flushPair := func(pair *[2]displayTextSegment) {
		r.persistSegment(pair[segThinking].take(), segThinking, "")
		r.persistSegment(pair[segAssistant].take(), segAssistant, phase)
	}
	if flags&flushPending != 0 {
		flushPair(&src.pending)
	}
	if flags&flushSealed != 0 {
		items := src.sealed
		src.sealed = nil
		for _, it := range items {
			r.persistSegment(it.segment, it.roleIdx, phase)
		}
	}
	if flags&flushActive != 0 {
		flushPair(&src.active)
	}
}
func (r *displayEventRecorder) flushAll(flags uint8, rootPhase string) {
	for _, src := range r.sources {
		r.flush(src, flags, rootPhase)
	}
}
func (r *displayEventRecorder) persistSegment(seg displayTextSegment, roleIdx int, phase string) {
	content := seg.String()
	if r.appender == nil || strings.TrimSpace(content) == "" || (roleIdx == segAssistant && r.suppressRootAssistantSegments && !seg.meta.SubAgent) {
		return
	}
	out := baseDisplayEvent(seg.meta, seg.id, segRoleNames[roleIdx])
	out.Content = content
	if roleIdx == segAssistant && !seg.meta.SubAgent {
		out.DisplayPhase = phase
	}
	r.append(out, out.Role)
}
func (r *displayEventRecorder) appendTool(meta agentEventMetadata, id, name, args, status, result string, pres *agenttool.ToolPresentation, ill *session.ChapterIllustration, label string) {
	out := baseDisplayEvent(meta, id, "tool_call")
	out.Content, out.Name, out.Args, out.Status, out.Result, out.ToolPresentation, out.Illustration = name, name, args, status, result, pres, ill
	r.append(out, label)
}
func (r *displayEventRecorder) append(ev session.DisplayEvent, label string) {
	if r.appender != nil {
		if err := r.appender.AppendDisplayEvent(ev); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] persist display %s failed id=%s err=%v", label, ev.ID, err))
		}
	}
}
func (r *displayEventRecorder) recordAsk(meta agentEventMetadata, evType string, ask *session.AskInteraction) {
	if r.appender == nil {
		return
	}
	r.flush(r.source(meta, false), flushAllParts, session.DisplayPhaseProgress)
	cp := *ask
	cp.ID, cp.ToolCallID, cp.AgentKind, cp.Status = strings.TrimSpace(cp.ID), strings.TrimSpace(cp.ToolCallID), strings.TrimSpace(cp.AgentKind), strings.TrimSpace(cp.Status)
	if cp.ID == "" || cp.ToolCallID == "" || cp.AgentKind == "" || (cp.Status != session.AskPending && cp.Status != session.AskAnswered && cp.Status != session.AskCancelled) {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] ignore invalid display Ask event type=%s", evType))
		return
	}
	if recorder, ok := r.appender.(interface {
		RecordDisplayAsk(session.DisplayEvent) error
	}); ok {
		out := baseDisplayEvent(meta, cp.ID, "ask")
		out.Status, out.Ask, out.CreatedAt = cp.Status, &cp, cp.CreatedAt
		if err := recorder.RecordDisplayAsk(out); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] persist display Ask failed id=%s status=%s err=%v", cp.ID, cp.Status, err))
		}
	}
}
func (r *displayEventRecorder) recordProduct(ev agentrun.Event) {
	if r.appender == nil {
		return
	}
	data, _ := ev.Data.(map[string]any)
	meta := eventMetadataFromData(ev.Data)
	switch ev.Type {
	case "thinking", interactiveContentReclassifiedEvent:
		r.recordText(meta, segThinking, data, ev.DataString("content"))
	case "chunk":
		r.recordText(meta, segAssistant, data, ev.DataString("content"))
	case "tool_call":
		src := r.source(meta, true)
		r.flush(src, flushPending, session.DisplayPhaseProgress)
		src.seal(segThinking)
		src.seal(segAssistant)
	case "tool_result":
		r.flush(r.source(meta, false), flushAllParts, session.DisplayPhaseProgress)
		if name := firstNonEmpty(ev.DataString("name"), "unknown_tool"); !agentplan.IsToolName(name) {
			var illPtr *session.ChapterIllustration
			if ill, ok := decodeEventJSON[session.ChapterIllustration](data["illustration"]); ok && strings.TrimSpace(ill.Schema) != "" && strings.TrimSpace(ill.ImagePath) != "" {
				illPtr = &ill
			}
			r.appendTool(meta, ev.DataString("id"), name, ev.DataString("args"), firstNonEmpty(ev.DataString("status"), "success"), ev.DataString("content"), eventDataToolPresentation(ev.Data), illPtr, "tool_result")
		}
	case "ask_pending", "ask_resolved":
		if ask, ok := decodeEventJSON[session.AskInteraction](ev.Data); ok {
			r.recordAsk(meta, ev.Type, &ask)
		}
	case "subagent_settled":
		r.flush(r.source(meta, false), flushSealed|flushActive, "")
	case "context_compaction":
		if status := ev.DataString("status"); status == "completed" || status == "failed" {
			r.flushAll(flushAllParts, session.DisplayPhaseProgress)
			out, _ := decodeEventJSON[session.DisplayEvent](ev.Data)
			out.Role, out.Status, out.Content = "context_compaction", "error", ev.DataString("summary")
			if status == "completed" {
				out.Status = "success"
			}
			r.append(out, "context_compaction")
		}
	case "token_usage":
		r.flushAll(flushSealed|flushActive, session.DisplayPhaseProgress)
		out, _ := decodeEventJSON[session.DisplayEvent](ev.Data)
		out.ID, out.Role, out.Name = firstNonEmpty(out.ID, meta.RunID), "token_usage", "token_usage"
		r.append(out, "token_usage")
	case "execution_summary":
		r.flushAll(flushSealed|flushActive, session.DisplayPhaseProgress)
		out, _ := decodeEventJSON[session.DisplayEvent](ev.Data)
		out.ID, out.Role = firstNonEmpty(out.ID, meta.RunID), "execution_summary"
		r.append(out, "execution_summary")
	case "proposed_plan":
		src := r.source(meta, true)
		r.flush(src, flushPending|flushSealed, session.DisplayPhaseProgress)
		r.persistSegment(src.active[segThinking].take(), segThinking, "")
		if content := ev.DataString("content"); strings.TrimSpace(content) != "" {
			out := baseDisplayEvent(meta, ev.DataString("id"), ev.Type)
			out.Content, out.Status = content, ev.DataString("status")
			r.append(out, ev.Type)
		}
	case "error", "aborted", "suspended":
		r.flushAll(flushAllParts, session.DisplayPhasePartial)
	case "done":
		for _, src := range r.sources {
			if !src.key.subAgent {
				src.pending = [2]displayTextSegment{}
			}
		}
		r.flushAll(flushSealed|flushActive, session.DisplayPhaseProgress)
	}
}
func eventMetadataFromData(data any) agentEventMetadata {
	d, _ := decodeEventJSON[struct {
		RunID             string   `json:"run_id"`
		AgentKind         string   `json:"agent_kind"`
		AgentName         string   `json:"agent_name"`
		RootAgentName     string   `json:"root_agent_name"`
		RunPath           []string `json:"run_path"`
		SubAgent          bool     `json:"subagent"`
		SubAgentSessionID string   `json:"subagent_session_id"`
		SubAgentType      string   `json:"subagent_type"`
		ParentCallID      string   `json:"parent_call_id"`
		AgentCycle        int      `json:"agent_cycle"`
		ResponseOrdinal   int      `json:"response_ordinal"`
	}](data)
	return agentEventMetadata{
		Metadata: agentplan.Metadata{
			RunID: d.RunID, AgentKind: d.AgentKind, AgentName: d.AgentName, RootAgentName: d.RootAgentName,
			RunPath: d.RunPath, SubAgent: d.SubAgent, SubAgentSessionID: d.SubAgentSessionID, SubAgentType: d.SubAgentType,
		},
		ParentCallID: d.ParentCallID, AgentCycle: d.AgentCycle, ResponseOrdinal: d.ResponseOrdinal,
	}
}
func baseDisplayEvent(meta agentEventMetadata, id, role string) session.DisplayEvent {
	return session.DisplayEvent{
		ID: id, Role: role, RunID: meta.RunID, AgentCycle: meta.AgentCycle, AgentKind: meta.AgentKind,
		AgentName: meta.AgentName, RootAgentName: meta.RootAgentName, RunPath: slices.Clone(meta.RunPath),
		SubAgent: meta.SubAgent, SubAgentSessionID: meta.SubAgentSessionID, SubAgentType: meta.SubAgentType,
	}
}
func decodeEventJSON[T any](value any) (out T, ok bool) {
	if value == nil {
		return out, false
	}
	if direct, ok := value.(T); ok {
		return direct, true
	}
	raw, err := json.Marshal(value)
	return out, err == nil && json.Unmarshal(raw, &out) == nil
}
func normalizePresentation(value any) *agenttool.ToolPresentation {
	if d, ok := value.(*agenttool.ToolDescriptor); ok {
		if d == nil {
			return nil
		}
		value = d.Presentation
	}
	if pres, ok := decodeEventJSON[agenttool.ToolPresentation](value); ok {
		if norm, err := pres.Normalize(); err == nil {
			return &norm
		}
	}
	return nil
}
func eventDataToolPresentation(data any) *agenttool.ToolPresentation {
	m, _ := data.(map[string]any)
	return normalizePresentation(m["tool_presentation"])
}
