package task

import (
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"

	"denova/internal/agents/run"
)

const taskDisplayCheckpointVersion = 2

type checkpointEntry struct {
	event      agentrun.Event
	data       map[string]any
	textField  string
	textBuf    *strings.Builder
	mergeKey   string
	toolKey    string
	replaceKey string
	segmentID  string
	size       int
}

func (e *checkpointEntry) materialize() agentrun.Event {
	ev := e.event
	if e.data != nil {
		cloned := maps.Clone(e.data)
		if e.textBuf != nil && e.textField != "" {
			cloned[e.textField] = e.textBuf.String()
		}
		ev.Data = cloned
	}
	return ev
}

func (t *Task) displayCheckpointLocked() DisplayCheckpoint {
	events := make([]agentrun.Event, len(t.checkpointEntries))
	for i := range t.checkpointEntries {
		events[i] = t.checkpointEntries[i].materialize()
	}
	return DisplayCheckpoint{
		Version:                 taskDisplayCheckpointVersion,
		TaskID:                  t.id,
		Cursor:                  t.checkpointCursor,
		Complete:                t.checkpointComplete,
		Settled:                 t.finished,
		Status:                  t.status,
		TerminalReason:          t.terminalReason,
		TerminalReasonTruncated: t.terminalReasonTruncated,
		PersistenceRequired:     t.gameTurnPersistenceRequired,
		Events:                  events,
	}
}

func (t *Task) DisplayReplayBytes() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.retainedBytes + t.checkpointSize
}

func (t *Task) DisplayReplayCharge() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return t.retainedBytes + t.checkpointSize
	}
	byteLimit := t.retainedByteLimit
	if byteLimit <= 0 {
		byteLimit = DefaultRetainedByteLimit
	}
	return 2 * byteLimit
}

func (t *Task) ReleaseDisplayReplay() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.finished {
		return 0
	}
	released := t.retainedBytes + t.checkpointSize
	t.events, t.eventBytes, t.retainedBytes = nil, nil, 0
	t.eventBaseCursor = t.nextCursor
	t.checkpointEntries, t.checkpointToolIndex, t.checkpointSize = nil, nil, 0
	t.checkpointCursor, t.checkpointComplete = t.nextCursor, false
	return released
}

func (t *Task) projectDisplayCheckpointLocked(item Event) {
	ev := item.Event
	switch ev.Type {
	case "agent_cycle_started":
		t.gameTurnPersistenceRequired = true
		t.checkpointEntries, t.checkpointToolIndex, t.checkpointSize, t.checkpointComplete = nil, nil, 0, true
	case "interactive_turn_persisted":
		t.gameTurnPersistenceRequired = false
	case "model_retry":
		t.retractDisplayCheckpointRetryLocked(ev.Data)
	}
	if t.checkpointCursor == 0 {
		t.checkpointComplete = true
	}
	if !t.mergeDisplayCheckpointEventLocked(ev) {
		entry := buildCheckpointEntry(ev)
		t.checkpointEntries = append(t.checkpointEntries, entry)
		if entry.toolKey != "" {
			if t.checkpointToolIndex == nil {
				t.checkpointToolIndex = make(map[string]int)
			}
			t.checkpointToolIndex[entry.toolKey] = len(t.checkpointEntries) - 1
		}
		t.checkpointSize += entry.size
	}
	t.checkpointCursor = item.Cursor
	t.boundDisplayCheckpointLocked()
}

func (t *Task) retractDisplayCheckpointRetryLocked(raw any) {
	data, ok := readTaskDisplayDataMap(raw)
	if !ok {
		return
	}
	discard := readStringSet(data["discard_ids"])
	if len(discard) == 0 || len(t.checkpointEntries) == 0 {
		return
	}
	kept := t.checkpointEntries[:0]
	removed := false
	for _, entry := range t.checkpointEntries {
		if entry.segmentID != "" && discard[entry.segmentID] {
			t.checkpointSize -= entry.size
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		return
	}
	clear(t.checkpointEntries[len(kept):])
	t.checkpointEntries = kept
	t.rebuildCheckpointToolIndexLocked()
}

func (t *Task) mergeDisplayCheckpointEventLocked(ev agentrun.Event) bool {
	switch ev.Type {
	case "chunk", "thinking":
		return t.mergeDisplayCheckpointTextLocked(ev, "content")
	case "tool_args_delta":
		return t.mergeDisplayCheckpointToolArgsLocked(ev) || t.mergeDisplayCheckpointTextLocked(ev, "delta")
	case "tool_call", "tool_result", "done", "error", "aborted", "suspended", "agent_cycle_started":
		return false
	}
	data, ok := readTaskDisplayDataMap(ev.Data)
	if !ok {
		return false
	}
	key := taskDisplayReplacementKey(ev.Type, data)
	if key == "" {
		return false
	}
	for i := len(t.checkpointEntries) - 1; i >= 0; i-- {
		if t.checkpointEntries[i].replaceKey != key {
			continue
		}
		replacement := buildCheckpointEntry(ev)
		t.checkpointSize += replacement.size - t.checkpointEntries[i].size
		t.checkpointEntries[i] = replacement
		return true
	}
	return false
}

func (t *Task) mergeDisplayCheckpointTextLocked(ev agentrun.Event, field string) bool {
	if len(t.checkpointEntries) == 0 {
		return false
	}
	last := &t.checkpointEntries[len(t.checkpointEntries)-1]
	if last.event.Type != ev.Type || last.textBuf == nil || last.textField != field {
		return false
	}
	next, ok := readTaskDisplayDataMap(ev.Data)
	if !ok {
		return false
	}
	delta, ok := next[field].(string)
	if !ok || taskDisplayMergeKey(next, field) != last.mergeKey {
		return false
	}
	last.textBuf.WriteString(delta)
	last.size += len(delta)
	t.checkpointSize += len(delta)
	return true
}

func (t *Task) mergeDisplayCheckpointToolArgsLocked(ev agentrun.Event) bool {
	if len(t.checkpointToolIndex) == 0 {
		return false
	}
	data, ok := readTaskDisplayDataMap(ev.Data)
	if !ok {
		return false
	}
	delta, ok := data["delta"].(string)
	if !ok || delta == "" {
		return false
	}
	idx, exists := t.checkpointToolIndex[taskDisplayToolKey(data)]
	if !exists || idx < 0 || idx >= len(t.checkpointEntries) {
		return false
	}
	entry := &t.checkpointEntries[idx]
	if entry.event.Type != "tool_call" || entry.textBuf == nil {
		return false
	}
	entry.textBuf.WriteString(delta)
	entry.size += len(delta)
	t.checkpointSize += len(delta)
	return true
}

func buildCheckpointEntry(ev agentrun.Event) checkpointEntry {
	entry := checkpointEntry{event: ev, size: taskEventSize(Event{Event: ev})}
	data, ok := taskDisplayDataMap(ev.Data)
	if !ok {
		return entry
	}
	entry.data, entry.event.Data = data, data
	switch ev.Type {
	case "chunk", "thinking":
		entry.segmentID, _ = data["display_segment_id"].(string)
		if content, ok := data["content"].(string); ok {
			entry.textField, entry.textBuf = "content", newStringBuilder(content)
			entry.mergeKey = taskDisplayMergeKey(data, "content")
			delete(data, "content")
		}
	case "tool_args_delta":
		if delta, ok := data["delta"].(string); ok {
			entry.textField, entry.textBuf = "delta", newStringBuilder(delta)
			entry.mergeKey = taskDisplayMergeKey(data, "delta")
			delete(data, "delta")
		}
	case "tool_call":
		entry.segmentID, _ = data["id"].(string)
		entry.toolKey = taskDisplayToolKey(data)
		args, _ := data["args"].(string)
		entry.textField, entry.textBuf = "args", newStringBuilder(args)
		delete(data, "args")
	default:
		entry.replaceKey = taskDisplayReplacementKey(ev.Type, data)
	}
	return entry
}

func newStringBuilder(initial string) *strings.Builder {
	var b strings.Builder
	b.WriteString(initial)
	return &b
}

func (t *Task) boundDisplayCheckpointLocked() {
	eventLimit, byteLimit := t.retainedEventLimit, t.retainedByteLimit
	if eventLimit <= 0 {
		eventLimit = DefaultRetainedEventLimit
	}
	if byteLimit <= 0 {
		byteLimit = DefaultRetainedByteLimit
	}
	evicted := false
	for len(t.checkpointEntries) > 0 && (len(t.checkpointEntries) > eventLimit || t.checkpointSize > byteLimit) {
		drop := 0
		if t.checkpointEntries[0].event.Type == "agent_cycle_started" && len(t.checkpointEntries) > 1 {
			drop = 1
		}
		t.checkpointSize -= t.checkpointEntries[drop].size
		copy(t.checkpointEntries[drop:], t.checkpointEntries[drop+1:])
		t.checkpointEntries[len(t.checkpointEntries)-1] = checkpointEntry{}
		t.checkpointEntries = t.checkpointEntries[:len(t.checkpointEntries)-1]
		t.checkpointComplete = false
		evicted = true
	}
	if evicted {
		t.rebuildCheckpointToolIndexLocked()
	}
}

func (t *Task) rebuildCheckpointToolIndexLocked() {
	if len(t.checkpointEntries) == 0 {
		t.checkpointToolIndex = nil
		return
	}
	clear(t.checkpointToolIndex)
	for i := range t.checkpointEntries {
		if key := t.checkpointEntries[i].toolKey; key != "" {
			if t.checkpointToolIndex == nil {
				t.checkpointToolIndex = make(map[string]int)
			}
			t.checkpointToolIndex[key] = i
		}
	}
}

func readTaskDisplayDataMap(value any) (map[string]any, bool) {
	if value == nil {
		return nil, false
	}
	if data, ok := value.(map[string]any); ok {
		return data, true
	}
	return taskDisplayDataMap(value)
}

func taskDisplayDataMap(value any) (map[string]any, bool) {
	switch data := value.(type) {
	case nil:
		return map[string]any{}, true
	case map[string]any:
		return maps.Clone(data), true
	case map[string]string:
		clone := make(map[string]any, len(data))
		for k, v := range data {
			clone[k] = v
		}
		return clone, true
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var out map[string]any
	return out, json.Unmarshal(raw, &out) == nil
}

func taskDisplayMergeKey(data map[string]any, skipField string) string {
	if len(data) == 0 {
		return ""
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		if k != skipField {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%v\x1f", k, data[k])
	}
	return b.String()
}

func taskDisplayToolKey(data map[string]any) string {
	scope := checkpointScope(data)
	for _, key := range []string{"id", "index", "name"} {
		if v, ok := data[key]; ok {
			return fmt.Sprintf("%s%s=%v", scope, key, v)
		}
	}
	return ""
}

func taskDisplayReplacementKey(eventType string, data map[string]any) string {
	var b strings.Builder
	b.WriteString(eventType)
	b.WriteByte(':')
	found := false
	for _, key := range []string{"id", "operation_id", "command_id", "change_set_id", "resolution_id", "compaction_id"} {
		if v, ok := data[key]; ok {
			found = true
			fmt.Fprintf(&b, "%s=%v\x1f", key, v)
		}
	}
	if !found {
		return ""
	}
	b.WriteString(checkpointScope(data))
	return b.String()
}

func checkpointScope(data map[string]any) string {
	var b strings.Builder
	for _, key := range []string{"run_id", "agent_name", "subagent_session_id", "run_path"} {
		if v, ok := data[key]; ok {
			fmt.Fprintf(&b, "%s=%v\x1f", key, v)
		}
	}
	return b.String()
}

func readStringSet(raw any) map[string]bool {
	out := map[string]bool{}
	switch typed := raw.(type) {
	case []string:
		for _, s := range typed {
			if s != "" {
				out[s] = true
			}
		}
	case []any:
		for _, item := range typed {
			if s, ok := item.(string); ok && s != "" {
				out[s] = true
			}
		}
	}
	return out
}
