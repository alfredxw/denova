package task

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	agentrun "denova/internal/agents/run"
)

const (
	taskDisplayCheckpointVersion   = 2
	DefaultActiveReplayByteLimit   = 512 << 20
	DefaultMaxActiveReplayTasks    = 8
	defaultRegistryReplayByteLimit = 64 << 20
	defaultMaxRememberedStarts     = 128
)

var (
	ErrReplayCapacity    = errors.New("agent display replay capacity is full")
	ErrCommandIDRequired = errors.New("agent command_id is required")
	ErrCommandConflict   = errors.New("agent command_id was already used for a different request")
)

type checkpointEntry struct {
	event                                 agentrun.Event
	data                                  map[string]any
	textField, toolKey, replaceKey, segID string
	textBuf                               *strings.Builder
	size                                  int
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
		Version: taskDisplayCheckpointVersion, TaskID: t.id, Cursor: t.checkpointCursor,
		Complete: t.checkpointComplete, Settled: t.finished, Status: t.status,
		TerminalReason: t.terminalReason, TerminalReasonTruncated: t.terminalReasonTruncated,
		PersistenceRequired: t.gameTurnPersistenceRequired, Events: events,
	}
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
	_, byteLimit := t.retentionLimitsLocked()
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
	t.events, t.eventBytes, t.retainedBytes, t.eventBaseCursor = nil, nil, 0, t.nextCursor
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
	data, ok := taskDisplayDataMap(raw, false)
	if !ok || len(t.checkpointEntries) == 0 {
		return
	}
	discard := readStringSet(data["discard_ids"])
	if len(discard) == 0 {
		return
	}
	kept, removed := t.checkpointEntries[:0], false
	for _, entry := range t.checkpointEntries {
		if entry.segID != "" && discard[entry.segID] {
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
	data, ok := taskDisplayDataMap(ev.Data, false)
	if !ok {
		return false
	}
	key := taskDisplayReplacementKey(ev.Type, data)
	if key == "" {
		return false
	}
	for i := len(t.checkpointEntries) - 1; i >= 0; i-- {
		if t.checkpointEntries[i].replaceKey == key {
			replacement := buildCheckpointEntry(ev)
			t.checkpointSize += replacement.size - t.checkpointEntries[i].size
			t.checkpointEntries[i] = replacement
			return true
		}
	}
	return false
}

func (t *Task) appendCheckpointDeltaLocked(entry *checkpointEntry, delta string) {
	entry.textBuf.WriteString(delta)
	entry.size += len(delta)
	t.checkpointSize += len(delta)
}

func (t *Task) mergeDisplayCheckpointTextLocked(ev agentrun.Event, field string) bool {
	if len(t.checkpointEntries) == 0 {
		return false
	}
	last := &t.checkpointEntries[len(t.checkpointEntries)-1]
	if last.event.Type != ev.Type || last.textBuf == nil || last.textField != field {
		return false
	}
	next, ok := taskDisplayDataMap(ev.Data, false)
	if !ok {
		return false
	}
	delta, ok := next[field].(string)
	if !ok || !taskDisplayMetadataEqual(last.data, next, field) {
		return false
	}
	t.appendCheckpointDeltaLocked(last, delta)
	return true
}

func (t *Task) mergeDisplayCheckpointToolArgsLocked(ev agentrun.Event) bool {
	if len(t.checkpointToolIndex) == 0 {
		return false
	}
	data, ok := taskDisplayDataMap(ev.Data, false)
	if !ok {
		return false
	}
	delta, _ := data["delta"].(string)
	idx, exists := t.checkpointToolIndex[taskDisplayToolKey(data)]
	if delta == "" || !exists || idx < 0 || idx >= len(t.checkpointEntries) {
		return false
	}
	entry := &t.checkpointEntries[idx]
	if entry.event.Type != "tool_call" || entry.textBuf == nil {
		return false
	}
	t.appendCheckpointDeltaLocked(entry, delta)
	return true
}

func buildCheckpointEntry(ev agentrun.Event) checkpointEntry {
	entry := checkpointEntry{event: ev, size: taskEventSize(Event{Event: ev})}
	data, ok := taskDisplayDataMap(ev.Data, true)
	if !ok {
		return entry
	}
	entry.data, entry.event.Data = data, data
	initText := func(field, initial string) {
		var b strings.Builder
		b.WriteString(initial)
		entry.textField, entry.textBuf = field, &b
		delete(data, field)
	}
	switch ev.Type {
	case "chunk", "thinking":
		entry.segID, _ = data["display_segment_id"].(string)
		if content, ok := data["content"].(string); ok {
			initText("content", content)
		}
	case "tool_args_delta":
		if delta, ok := data["delta"].(string); ok {
			initText("delta", delta)
		}
	case "tool_call":
		entry.segID, _ = data["id"].(string)
		entry.toolKey = taskDisplayToolKey(data)
		args, _ := data["args"].(string)
		initText("args", args)
	default:
		entry.replaceKey = taskDisplayReplacementKey(ev.Type, data)
	}
	return entry
}

func (t *Task) boundDisplayCheckpointLocked() {
	eventLimit, byteLimit := t.retentionLimitsLocked()
	evicted := false
	for len(t.checkpointEntries) > 0 && (len(t.checkpointEntries) > eventLimit || t.checkpointSize > byteLimit) {
		drop := 0
		if t.checkpointEntries[0].event.Type == "agent_cycle_started" && len(t.checkpointEntries) > 1 {
			drop = 1
		}
		t.checkpointSize -= t.checkpointEntries[drop].size
		t.checkpointEntries = slices.Delete(t.checkpointEntries, drop, drop+1)
		t.checkpointComplete, evicted = false, true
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

func taskDisplayDataMap(value any, clone bool) (map[string]any, bool) {
	switch data := value.(type) {
	case nil:
		if !clone {
			return nil, false
		}
		return map[string]any{}, true
	case map[string]any:
		if clone {
			return maps.Clone(data), true
		}
		return data, true
	case map[string]string:
		out := make(map[string]any, len(data))
		for k, v := range data {
			out[k] = v
		}
		return out, true
	}
	raw, err := json.Marshal(value)
	var out map[string]any
	return out, err == nil && json.Unmarshal(raw, &out) == nil
}

// taskDisplayMetadataEqual checks whether next (ignoring skipField) carries
// identical metadata to base (which already excludes skipField) without sorting
// keys or formatting strings on every streamed token.
func taskDisplayMetadataEqual(base, next map[string]any, skipField string) bool {
	nextCount := len(next)
	if _, hasSkip := next[skipField]; hasSkip {
		nextCount--
	}
	if len(base) != nextCount {
		return false
	}
	for k, bv := range base {
		nv, ok := next[k]
		if !ok {
			return false
		}
		if !displayValueEqual(bv, nv) {
			return false
		}
	}
	return true
}

func displayValueEqual(a, b any) bool {
	switch av := a.(type) {
	case nil:
		return b == nil
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case int:
		bv, ok := b.(int)
		return ok && av == bv
	case int64:
		bv, ok := b.(int64)
		return ok && av == bv
	case float64:
		bv, ok := b.(float64)
		return ok && av == bv
	case []string:
		bv, ok := b.([]string)
		return ok && slices.Equal(av, bv)
	default:
		return fmt.Sprint(a) == fmt.Sprint(b)
	}
}

func taskDisplayToolKey(data map[string]any) string {
	scope := checkpointKeyFields(data, "run_id", "agent_name", "subagent_session_id", "run_path")
	for _, key := range []string{"id", "index", "name"} {
		if v, ok := data[key]; ok {
			return fmt.Sprintf("%s%s=%v", scope, key, v)
		}
	}
	return ""
}

func taskDisplayReplacementKey(eventType string, data map[string]any) string {
	ids := checkpointKeyFields(data, "id", "operation_id", "command_id", "change_set_id", "resolution_id", "compaction_id")
	if ids == "" {
		return ""
	}
	return eventType + ":" + ids + checkpointKeyFields(data, "run_id", "agent_name", "subagent_session_id", "run_path")
}

func checkpointKeyFields(data map[string]any, keys ...string) string {
	var b strings.Builder
	for _, key := range keys {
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

type ReplayAdmission struct {
	mu                    sync.Mutex
	active                map[*Task]int
	byteLimit, countLimit int
}

type ReplayAdmissionLimits struct{ MaxBytes, MaxActive int }
type ReplayAdmissionStats struct{ ActiveTasks, ActiveBytes int }

type ReplayReservation struct {
	admission *ReplayAdmission
	task      *Task
	once      sync.Once
}

func (a *ReplayAdmission) Configure(limits ReplayAdmissionLimits) {
	a.mu.Lock()
	a.byteLimit, a.countLimit = limits.MaxBytes, limits.MaxActive
	a.mu.Unlock()
}

func (a *ReplayAdmission) Reserve(task *Task) (*ReplayReservation, error) {
	if task == nil {
		return nil, fmt.Errorf("cannot reserve replay capacity for a nil Task")
	}
	charge := task.DisplayReplayCharge()
	if charge <= 0 {
		return nil, fmt.Errorf("Task replay reservation has no bounded charge")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active == nil {
		a.active = make(map[*Task]int)
	}
	if _, exists := a.active[task]; exists {
		return nil, fmt.Errorf("Task replay capacity is already reserved")
	}
	countLimit, byteLimit := cmp.Or(a.countLimit, DefaultMaxActiveReplayTasks), cmp.Or(a.byteLimit, DefaultActiveReplayByteLimit)
	activeBytes := a.activeBytesLocked()
	if len(a.active) >= countLimit || activeBytes+charge > byteLimit {
		return nil, fmt.Errorf("%w: active_tasks=%d requested_bytes=%d retained_bytes=%d", ErrReplayCapacity, len(a.active), charge, activeBytes)
	}
	a.active[task] = charge
	return &ReplayReservation{admission: a, task: task}, nil
}

func (a *ReplayAdmission) Stats() ReplayAdmissionStats {
	a.mu.Lock()
	defer a.mu.Unlock()
	return ReplayAdmissionStats{ActiveTasks: len(a.active), ActiveBytes: a.activeBytesLocked()}
}

func (a *ReplayAdmission) activeBytesLocked() (total int) {
	for _, charge := range a.active {
		total += charge
	}
	return total
}

func (r *ReplayReservation) Release() {
	if r == nil || r.admission == nil {
		return
	}
	r.once.Do(func() {
		r.admission.mu.Lock()
		delete(r.admission.active, r.task)
		r.admission.mu.Unlock()
	})
}

func touchReplayKey(order []string, key string) []string {
	if i := slices.Index(order, key); i >= 0 {
		copy(order[i:], order[i+1:])
		order[len(order)-1] = key
		return order
	}
	return append(order, key)
}

type StartIdentity struct{ CommandID, Scope, SessionID, Fingerprint string }
type StartRecord struct {
	Identity StartIdentity
	Task     *Task
}
type StartRegistryOptions struct {
	Label           string
	MaxRecords      int
	ReplayByteLimit int
}

// StartRegistry is a bounded process-local display replay index.
type StartRegistry struct {
	mu      sync.Mutex
	records map[string]StartRecord
	order   []string
	options StartRegistryOptions
}

type StartReservation struct {
	registry                 *StartRegistry
	record                   StartRecord
	inserted, rebound, bound bool
}

func NewStartRegistry(options StartRegistryOptions) StartRegistry {
	return StartRegistry{options: options}
}

func (r *StartRegistry) Replay(identity StartIdentity) (*Task, bool, error) {
	identity = normalizeStartIdentity(identity)
	if identity.CommandID == "" {
		return nil, false, ErrCommandIDRequired
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	record, found := r.records[identity.CommandID]
	if !found {
		r.pruneLocked()
		return nil, false, nil
	}
	if record.Identity != identity {
		r.pruneLocked()
		return nil, false, fmt.Errorf("%w: command_id=%q", ErrCommandConflict, identity.CommandID)
	}
	r.order = touchReplayKey(r.order, identity.CommandID)
	r.pruneLocked()
	record = r.records[identity.CommandID]
	return record.Task, record.Task != nil, nil
}

func (r *StartRegistry) Reserve(record StartRecord) (*StartReservation, error) {
	record.Identity = normalizeStartIdentity(record.Identity)
	if record.Identity.CommandID == "" {
		return nil, ErrCommandIDRequired
	}
	if record.Task == nil {
		return nil, fmt.Errorf("cannot reserve a nil %s task", r.opts().Label)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.records == nil {
		r.records = make(map[string]StartRecord)
	}
	opts, cmdID := r.opts(), record.Identity.CommandID
	res := &StartReservation{registry: r, record: record}
	if existing, found := r.records[cmdID]; found {
		if existing.Identity != record.Identity || (existing.Task != nil && existing.Task != record.Task) {
			return nil, fmt.Errorf("%w: command_id=%q", ErrCommandConflict, cmdID)
		}
		if existing.Task == nil {
			existing.Task = record.Task
			r.records[cmdID], res.rebound = existing, true
		}
	} else {
		for len(r.records) >= opts.MaxRecords {
			if !r.removeOldestSettledIdentityLocked() {
				return nil, fmt.Errorf("%w: %s records=%d", ErrReplayCapacity, opts.Label, len(r.records))
			}
		}
		r.records[cmdID], res.inserted = record, true
	}
	r.order = touchReplayKey(r.order, cmdID)
	r.pruneLocked()
	if r.registryChargeLocked() > opts.ReplayByteLimit {
		res.rollbackLocked()
		return nil, fmt.Errorf("%w: %s command_id=%q", ErrReplayCapacity, opts.Label, cmdID)
	}
	return res, nil
}

func (res *StartReservation) Commit() {
	if res != nil {
		res.bound = true
	}
}

func (res *StartReservation) Rollback() {
	if res == nil || res.registry == nil || res.bound {
		return
	}
	res.registry.mu.Lock()
	res.rollbackLocked()
	res.registry.mu.Unlock()
}

func (res *StartReservation) rollbackLocked() {
	r, cmdID := res.registry, res.record.Identity.CommandID
	existing, found := r.records[cmdID]
	if !found || existing.Task != res.record.Task {
		return
	}
	if res.inserted {
		delete(r.records, cmdID)
		if i := slices.Index(r.order, cmdID); i >= 0 {
			r.order = slices.Delete(r.order, i, i+1)
		}
	} else if res.rebound {
		existing.Task = nil
		r.records[cmdID] = existing
	}
}

func (r *StartRegistry) Remember(record StartRecord) error {
	res, err := r.Reserve(record)
	if err == nil {
		res.Commit()
	}
	return err
}

func (r *StartRegistry) Latest(scope, sessionID string) StartRecord {
	if r == nil {
		return StartRecord{}
	}
	scope, sessionID = strings.TrimSpace(scope), strings.TrimSpace(sessionID)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked()
	for i := len(r.order) - 1; i >= 0; i-- {
		cmdID := r.order[i]
		if record, found := r.records[cmdID]; found && record.Identity.Scope == scope && record.Identity.SessionID == sessionID && record.Task != nil {
			r.order = touchReplayKey(r.order, cmdID)
			return record
		}
	}
	return StartRecord{}
}

func (r *StartRegistry) ReleaseScope(scope, sessionID string) {
	if r == nil {
		return
	}
	scope, sessionID = strings.TrimSpace(scope), strings.TrimSpace(sessionID)
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.order) - 1; i >= 0; i-- {
		cmdID := r.order[i]
		record, found := r.records[cmdID]
		if !found || (record.Identity.Scope == scope && record.Identity.SessionID == sessionID) {
			if found {
				record.Task.ReleaseDisplayReplay()
				delete(r.records, cmdID)
			}
			r.order = slices.Delete(r.order, i, i+1)
		}
	}
}

func (r *StartRegistry) pruneLocked() {
	opts := r.opts()
	for len(r.records) > opts.MaxRecords && r.removeOldestSettledIdentityLocked() {
	}
	totalBytes := r.registryChargeLocked()
	for _, cmdID := range r.order {
		if totalBytes <= opts.ReplayByteLimit {
			break
		}
		record, found := r.records[cmdID]
		if !found || record.Task == nil || !record.Task.Finished() {
			continue
		}
		taskID, released := record.Task.ID(), record.Task.ReleaseDisplayReplay()
		totalBytes -= released
		record.Task = nil
		r.records[cmdID] = record
		slog.InfoContext(context.Background(), fmt.Sprintf(
			"[app/task] evicted settled %s display replay command_id=%s task_id=%s released_bytes=%d retained_bytes=%d budget_bytes=%d",
			opts.Label, cmdID, taskID, released, totalBytes, opts.ReplayByteLimit,
		))
	}
}

func (r *StartRegistry) registryChargeLocked() (total int) {
	for _, record := range r.records {
		total += record.Task.DisplayReplayCharge()
	}
	return total
}

func (r *StartRegistry) removeOldestSettledIdentityLocked() bool {
	for i, cmdID := range r.order {
		record, found := r.records[cmdID]
		if found && record.Task != nil && !record.Task.Finished() {
			continue
		}
		if found {
			record.Task.ReleaseDisplayReplay()
			delete(r.records, cmdID)
		}
		r.order = slices.Delete(r.order, i, i+1)
		return true
	}
	return false
}

func (r *StartRegistry) opts() StartRegistryOptions {
	var o StartRegistryOptions
	if r != nil {
		o = r.options
	}
	return StartRegistryOptions{
		Label: cmp.Or(strings.TrimSpace(o.Label), "Agent"), MaxRecords: cmp.Or(o.MaxRecords, defaultMaxRememberedStarts),
		ReplayByteLimit: cmp.Or(o.ReplayByteLimit, defaultRegistryReplayByteLimit),
	}
}

func normalizeStartIdentity(id StartIdentity) StartIdentity {
	return StartIdentity{
		CommandID: strings.TrimSpace(id.CommandID), Scope: strings.TrimSpace(id.Scope),
		SessionID: strings.TrimSpace(id.SessionID), Fingerprint: strings.TrimSpace(id.Fingerprint),
	}
}
