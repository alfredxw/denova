package sessionjournal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"denova/internal/agents/conversationjournal"

	"github.com/alfredxw/denova/agent"
	agentsession "github.com/alfredxw/denova/agent/session"
)

// Log adapts one exact embedded stream to the public Agent storage contract.
// The caller owns the per-Session execution lease passed as release.
type Log struct {
	journal           *conversationjournal.Journal
	projection        *Projection
	key               agentsession.Key
	canonicalMessages bool
	release           func()
	closeOnce         sync.Once
	closed            bool
	mu                sync.Mutex
}

func NewLog(journal *conversationjournal.Journal, projection *Projection, key agentsession.Key, canonicalMessages bool, release func()) (*Log, error) {
	if journal == nil || projection == nil {
		return nil, fmt.Errorf("embedded agent session journal is unavailable")
	}
	normalized, err := agentsession.NormalizeKey(key)
	if err != nil {
		return nil, err
	}
	return &Log{journal: journal, projection: projection, key: normalized, canonicalMessages: canonicalMessages, release: release}, nil
}

// OpenCurrent reads a small checkpoint plus tail without acquiring execution.
func OpenCurrent(ctx context.Context, path string, identity conversationjournal.Identity, key agentsession.Key) (agentsession.Log, error) {
	proj := &CurrentProjection{}
	journal, err := conversationjournal.OpenCurrent(ctx, path, identity, proj)
	if err != nil {
		return nil, err
	}
	log, err := NewLog(journal, &proj.Projection, key, true, nil)
	if err != nil {
		_ = journal.Close()
		return nil, err
	}
	return log, nil
}

func (log *Log) CanonicalMessages() bool { return log != nil && log.canonicalMessages }

func (log *Log) refreshTailLocked(ctx context.Context) error {
	_, err := log.journal.ReadRange(ctx, conversationjournal.Range{After: log.journal.Head().Cursor})
	return err
}

func (log *Log) Replay(ctx context.Context, apply func(agentsession.Record) error) (agentsession.ReplayStats, error) {
	if apply == nil {
		return agentsession.ReplayStats{}, fmt.Errorf("replay embedded agent session: reducer is required")
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.closed {
		return agentsession.ReplayStats{}, agentsession.ErrLogClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := log.refreshTailLocked(ctx); err != nil {
		return agentsession.ReplayStats{}, err
	}
	stream, err := log.projection.stream(log.key)
	if err != nil || stream == nil {
		return agentsession.ReplayStats{}, err
	}
	expected, _ := agentsession.CanonicalKey(log.key)
	var stats agentsession.ReplayStats
	through := log.journal.Head().Cursor
	for after := stream.Start.Cursor - 1; after < through; {
		records, err := log.journal.ReadRange(ctx, conversationjournal.Range{After: after, Through: through, Limit: 128})
		if err != nil {
			return stats, err
		}
		if len(records) == 0 {
			return stats, fmt.Errorf("Agent journal range is missing")
		}
		for _, physical := range records {
			after = physical.Location.Cursor
			if physical.Location.Cursor == stream.Start.Cursor && physical.Location.RecordIndex < stream.Start.RecordIndex {
				continue
			}
			var env Envelope
			if err := json.Unmarshal(physical.Payload, &env); err != nil {
				return stats, err
			}
			if env.Type != RecordType {
				continue
			}
			if id, _ := agentsession.CanonicalKey(env.Key); id != expected {
				continue
			}
			if env.Deleted {
				return stats, fmt.Errorf("Agent journal generation changed during replay")
			}
			rec := agentsession.Record{Revision: env.Revision, Kind: env.Kind, Version: env.Version, Data: env.Data}
			stats.RecordsRead++
			stats.BytesRead += int64(len(rec.Kind) + len(rec.Data))
			if rec, err = projectReleasedGameCompaction(rec); err != nil {
				return stats, err
			}
			if err := apply(rec); err != nil {
				return stats, err
			}
		}
	}
	return stats, nil
}

func (log *Log) Append(ctx context.Context, expected agentsession.Revision, records ...agentsession.Record) (agentsession.Revision, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.closed {
		return 0, agentsession.ErrLogClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := log.refreshTailLocked(ctx); err != nil {
		return 0, err
	}
	upgrade := ""
	for _, rec := range records {
		if err := agentsession.ValidateRecord(rec); err != nil {
			return 0, err
		}
		if err := validateEmbeddedRecord(rec); err != nil {
			return 0, err
		}
		if usesIncrementalCompaction(rec) {
			upgrade = "incremental-compaction-v2"
		} else if upgrade == "" && requiresResilienceFormat(rec.Kind) {
			upgrade = "resilience-v1"
		}
	}
	return log.commitCASLocked(ctx, upgrade, func(current agentsession.Revision) (agentsession.Revision, []json.RawMessage, error) {
		if current != expected {
			return current, nil, &agentsession.RevisionConflictError{Expected: expected, Actual: current}
		}
		if len(records) == 0 {
			return current, nil, nil
		}
		payloads := make([]json.RawMessage, len(records))
		next := current
		for i, rec := range records {
			next++
			payload, err := json.Marshal(Envelope{
				Type: RecordType, Key: log.key, Revision: next, Kind: rec.Kind, Version: rec.Version, Data: rec.Data,
			})
			if err != nil {
				return current, nil, err
			}
			payloads[i] = payload
		}
		return next, payloads, nil
	})
}

// Delete appends a tombstone to the owning product journal.
func (log *Log) Delete(ctx context.Context) error {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.closed {
		return agentsession.ErrLogClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := log.commitCASLocked(ctx, "", func(current agentsession.Revision) (agentsession.Revision, []json.RawMessage, error) {
		payload, err := json.Marshal(Envelope{Type: RecordType, Key: log.key, Revision: current + 1, Deleted: true})
		return current + 1, []json.RawMessage{payload}, err
	})
	return err
}

func (log *Log) commitCASLocked(ctx context.Context, upgrade string, build func(agentsession.Revision) (agentsession.Revision, []json.RawMessage, error)) (agentsession.Revision, error) {
	for {
		current, err := log.projection.Revision(log.key)
		if err != nil {
			return 0, err
		}
		next, payloads, err := build(current)
		if err != nil || len(payloads) == 0 {
			return next, err
		}
		head := log.journal.Head()
		guard := conversationjournal.Guard{Cursor: head.Cursor, RecordSHA256: head.RecordSHA256}
		if upgrade != "" {
			_, err = log.journal.AppendWithBackup(ctx, guard, upgrade, payloads...)
		} else {
			_, err = log.journal.Append(ctx, guard, payloads...)
		}
		if err == nil {
			return next, nil
		}
		if !errors.Is(err, conversationjournal.ErrConflict) {
			return current, err
		}
		if err := ctx.Err(); err != nil {
			return current, err
		}
	}
}

func requiresResilienceFormat(kind string) bool {
	switch kind {
	case "session.input", "session.input_update", "session.control", "turn.checkpoint", "turn.tool", "turn.interaction", "turn.interaction_response":
		return true
	}
	return false
}

func (log *Log) Close() error {
	if log == nil {
		return nil
	}
	var result error
	log.closeOnce.Do(func() {
		log.mu.Lock()
		log.closed = true
		if log.journal != nil {
			result = log.journal.Close()
		}
		log.mu.Unlock()
		if log.release != nil {
			log.release()
		}
	})
	return result
}

// Recovery clones the derived index so runtime reduction cannot mutate the product projection.
func (log *Log) Recovery(ctx context.Context) (*agent.RecoveryIndex, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.closed {
		return nil, agentsession.ErrLogClosed
	}
	if err := log.refreshTailLocked(ctx); err != nil {
		return nil, err
	}
	stream, err := log.projection.stream(log.key)
	if err != nil || stream == nil {
		return &agent.RecoveryIndex{}, err
	}
	encoded, err := json.Marshal(stream.Recovery)
	if err != nil {
		return nil, err
	}
	var recovery agent.RecoveryIndex
	if err := json.Unmarshal(encoded, &recovery); err != nil {
		return nil, err
	}
	for k, entry := range recovery.Records {
		rec, err := projectReleasedGameCompaction(entry.Record)
		if err != nil {
			return nil, err
		}
		entry.Record = rec
		recovery.Records[k] = entry
	}
	return &recovery, nil
}

func (log *Log) ReadRecord(ctx context.Context, revision agentsession.Revision) (agentsession.Record, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.closed {
		return agentsession.Record{}, agentsession.ErrLogClosed
	}
	return log.projection.ReadRecord(ctx, log.journal, log.key, revision)
}

type compactionCapabilityPayload struct {
	Capability string `json:"capability"`
	State      struct {
		Version     uint16 `json:"version"`
		ContextData *struct {
			Type    string `json:"type"`
			Version uint16 `json:"version"`
		} `json:"context_data"`
	} `json:"state"`
}

func projectReleasedGameCompaction(record agentsession.Record) (agentsession.Record, error) {
	if record.Kind != capabilitySetKind {
		return record, nil
	}
	var p compactionCapabilityPayload
	if err := json.Unmarshal(record.Data, &p); err != nil {
		return record, err
	}
	if p.Capability == "agent.compaction" && p.State.Version == 0 && p.State.ContextData != nil &&
		p.State.ContextData.Type == "denova.interactive.compaction" && p.State.ContextData.Version == 1 {
		record.Kind = capabilityDeleteKind
		record.Data = json.RawMessage(`{"capability":"agent.compaction"}`)
	}
	return record, nil
}

func usesIncrementalCompaction(record agentsession.Record) bool {
	if record.Kind != capabilitySetKind {
		return false
	}
	var p compactionCapabilityPayload
	return json.Unmarshal(record.Data, &p) == nil && p.Capability == "agent.compaction" && p.State.Version == 2
}

var (
	_ agentsession.CanonicalMessageLog = (*Log)(nil)
	_ agent.RecoveryLog                = (*Log)(nil)
)
