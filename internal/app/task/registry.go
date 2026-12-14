package task

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
)

const (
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

type ReplayAdmission struct {
	mu         sync.Mutex
	active     map[*Task]int
	byteLimit  int
	countLimit int
}

type ReplayAdmissionLimits struct {
	MaxBytes  int
	MaxActive int
}

type ReplayAdmissionStats struct {
	ActiveTasks int
	ActiveBytes int
}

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

func (a *ReplayAdmission) activeBytesLocked() int {
	total := 0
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

func EffectiveRegistryReplayByteLimit(configured int) int {
	if configured > 0 {
		return configured
	}
	return defaultRegistryReplayByteLimit
}

func TouchReplayKey(order []string, key string) []string {
	if i := slices.Index(order, key); i >= 0 {
		copy(order[i:], order[i+1:])
		order[len(order)-1] = key
		return order
	}
	return append(order, key)
}

func RemoveReplayKey(order []string, index int) []string {
	return slices.Delete(order, index, index+1)
}

type StartIdentity struct {
	CommandID   string
	Scope       string
	SessionID   string
	Fingerprint string
}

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
	registry *StartRegistry
	record   StartRecord
	inserted bool
	rebound  bool
	bound    bool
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
	r.order = TouchReplayKey(r.order, identity.CommandID)
	r.pruneLocked()
	record = r.records[identity.CommandID]
	if record.Task == nil {
		return nil, false, nil
	}
	return record.Task, true, nil
}

func (r *StartRegistry) Reserve(record StartRecord) (*StartReservation, error) {
	record.Identity = normalizeStartIdentity(record.Identity)
	if record.Identity.CommandID == "" {
		return nil, ErrCommandIDRequired
	}
	if record.Task == nil {
		return nil, fmt.Errorf("cannot reserve a nil %s task", r.label())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.records == nil {
		r.records = make(map[string]StartRecord)
	}
	cmdID := record.Identity.CommandID
	if existing, found := r.records[cmdID]; found {
		if existing.Identity != record.Identity || (existing.Task != nil && existing.Task != record.Task) {
			return nil, fmt.Errorf("%w: command_id=%q", ErrCommandConflict, cmdID)
		}
		rebound := existing.Task == nil
		if rebound {
			existing.Task = record.Task
			r.records[cmdID] = existing
		}
		r.order = TouchReplayKey(r.order, cmdID)
		r.pruneLocked()
		if r.registryChargeLocked() > r.replayByteLimit() {
			if rebound {
				existing.Task = nil
				r.records[cmdID] = existing
			}
			return nil, r.capacityError("command_id=%q", cmdID)
		}
		return &StartReservation{registry: r, record: record, rebound: rebound}, nil
	}
	for len(r.records) >= r.maxRecords() {
		if !r.removeOldestSettledIdentityLocked() {
			return nil, r.capacityError("records=%d", len(r.records))
		}
	}
	r.records[cmdID] = record
	r.order = TouchReplayKey(r.order, cmdID)
	r.pruneLocked()
	if r.registryChargeLocked() > r.replayByteLimit() {
		delete(r.records, cmdID)
		r.removeOrderKeyLocked(cmdID)
		return nil, r.capacityError("command_id=%q", cmdID)
	}
	return &StartReservation{registry: r, record: record, inserted: true}, nil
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
	r := res.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	cmdID := res.record.Identity.CommandID
	existing, found := r.records[cmdID]
	if !found || existing.Task != res.record.Task {
		return
	}
	if res.inserted {
		delete(r.records, cmdID)
		r.removeOrderKeyLocked(cmdID)
	} else if res.rebound {
		existing.Task = nil
		r.records[cmdID] = existing
	}
}

func (r *StartRegistry) Remember(record StartRecord) error {
	res, err := r.Reserve(record)
	if err != nil {
		return err
	}
	res.Commit()
	return nil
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
		record, found := r.records[cmdID]
		if !found || record.Identity.Scope != scope || record.Identity.SessionID != sessionID || record.Task == nil {
			continue
		}
		r.order = TouchReplayKey(r.order, cmdID)
		return record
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
		if !found {
			r.order = RemoveReplayKey(r.order, i)
			continue
		}
		if record.Identity.Scope != scope || record.Identity.SessionID != sessionID {
			continue
		}
		if record.Task != nil {
			record.Task.ReleaseDisplayReplay()
		}
		delete(r.records, cmdID)
		r.order = RemoveReplayKey(r.order, i)
	}
}

func (r *StartRegistry) pruneLocked() {
	for len(r.records) > r.maxRecords() && r.removeOldestSettledIdentityLocked() {
	}
	totalBytes, byteLimit := r.registryChargeLocked(), r.replayByteLimit()
	for _, cmdID := range r.order {
		if totalBytes <= byteLimit {
			break
		}
		record, found := r.records[cmdID]
		if !found || record.Task == nil || !record.Task.Finished() {
			continue
		}
		taskID := record.Task.ID()
		released := record.Task.ReleaseDisplayReplay()
		totalBytes -= released
		record.Task = nil
		r.records[cmdID] = record
		slog.InfoContext(context.Background(), fmt.Sprintf(
			"[app/task] evicted settled %s display replay command_id=%s task_id=%s released_bytes=%d retained_bytes=%d budget_bytes=%d",
			r.label(), cmdID, taskID, released, totalBytes, byteLimit,
		))
	}
}

func (r *StartRegistry) registryChargeLocked() int {
	total := 0
	for _, record := range r.records {
		if record.Task != nil {
			total += record.Task.DisplayReplayCharge()
		}
	}
	return total
}

func (r *StartRegistry) removeOrderKeyLocked(cmdID string) {
	if i := slices.Index(r.order, cmdID); i >= 0 {
		r.order = RemoveReplayKey(r.order, i)
	}
}

func (r *StartRegistry) removeOldestSettledIdentityLocked() bool {
	for i, cmdID := range r.order {
		record, found := r.records[cmdID]
		if !found {
			r.order = RemoveReplayKey(r.order, i)
			return true
		}
		if record.Task != nil && !record.Task.Finished() {
			continue
		}
		if record.Task != nil {
			record.Task.ReleaseDisplayReplay()
		}
		delete(r.records, cmdID)
		r.order = RemoveReplayKey(r.order, i)
		return true
	}
	return false
}

func (r *StartRegistry) maxRecords() int {
	if r != nil && r.options.MaxRecords > 0 {
		return r.options.MaxRecords
	}
	return defaultMaxRememberedStarts
}

func (r *StartRegistry) replayByteLimit() int {
	if r == nil {
		return EffectiveRegistryReplayByteLimit(0)
	}
	return EffectiveRegistryReplayByteLimit(r.options.ReplayByteLimit)
}

func (r *StartRegistry) label() string {
	if r != nil {
		if label := strings.TrimSpace(r.options.Label); label != "" {
			return label
		}
	}
	return "Agent"
}

func (r *StartRegistry) capacityError(format string, args ...any) error {
	return fmt.Errorf("%w: %s %s", ErrReplayCapacity, r.label(), fmt.Sprintf(format, args...))
}

func normalizeStartIdentity(id StartIdentity) StartIdentity {
	id.CommandID = strings.TrimSpace(id.CommandID)
	id.Scope = strings.TrimSpace(id.Scope)
	id.SessionID = strings.TrimSpace(id.SessionID)
	id.Fingerprint = strings.TrimSpace(id.Fingerprint)
	return id
}
