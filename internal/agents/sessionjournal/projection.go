// Package sessionjournal embeds Agent lifecycle records in the sole product
// journal. Its index retains unfinished facts and historical record locators.
package sessionjournal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"denova/internal/agents/conversationjournal"

	"github.com/alfredxw/denova/agent"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const (
	RecordType               = "agent_session"
	messageCheckpointKind    = "session.message_checkpoint"
	capabilitySetKind        = "session.capability_set"
	capabilityDeleteKind     = "session.capability_delete"
	turnStartedKind          = "turn.started"
	turnFinishedKind         = "turn.finished"
	turnInterruptedKind      = "turn.interrupted"
	currentProjectionVersion = 2
)

type Envelope struct {
	Type     string                `json:"type"`
	Key      agentsession.Key      `json:"key"`
	Revision agentsession.Revision `json:"revision"`
	Deleted  bool                  `json:"deleted,omitempty"`
	Kind     string                `json:"kind"`
	Version  uint16                `json:"version"`
	Data     json.RawMessage       `json:"data,omitempty"`
}

type recordLocator struct {
	Cursor      conversationjournal.Cursor `json:"cursor"`
	RecordIndex int                        `json:"record_index,omitempty"`
}

type streamProjection struct {
	Start     recordLocator                           `json:"start"`
	Key       agentsession.Key                        `json:"key"`
	Recovery  agent.RecoveryIndex                     `json:"recovery"`
	Locations map[agentsession.Revision]recordLocator `json:"locations,omitempty"`
}

// Projection is reconstructible from canonical JSONL in both product domains.
// Locations refer to immutable physical transactions, never host paths.
type Projection struct {
	Streams map[string]*streamProjection `json:"streams,omitempty"`
}

// CapabilityReader reads one state from the transaction's canonical snapshot.
// It is valid only inside the mutation callback and must not be retained.
type CapabilityReader func(string) (json.RawMessage, bool, error)

func (projection *Projection) Reset() { projection.Streams = make(map[string]*streamProjection) }

func (projection *Projection) Normalize() error {
	if projection.Streams == nil {
		projection.Reset()
	}
	for canonical, stream := range projection.Streams {
		if stream == nil {
			return fmt.Errorf("Agent recovery stream is nil")
		}
		if key, err := agentsession.CanonicalKey(stream.Key); err != nil || key != canonical {
			return fmt.Errorf("Agent recovery key mismatch")
		}
		if stream.Start.Cursor == 0 || stream.Start.RecordIndex < 0 {
			return fmt.Errorf("Agent recovery stream start is invalid")
		}
		for _, entry := range stream.Recovery.Records {
			if entry.Record.Revision == 0 || entry.Record.Revision > stream.Recovery.Revision {
				return fmt.Errorf("Agent recovery revision is invalid")
			}
			if err := validateEmbeddedRecord(entry.Record); err != nil {
				return err
			}
		}
		if stream.Locations == nil {
			stream.Locations = make(map[agentsession.Revision]recordLocator)
		}
		for rev, loc := range stream.Locations {
			if rev == 0 || rev > stream.Recovery.Revision || loc.Cursor == 0 || loc.RecordIndex < 0 {
				return fmt.Errorf("Agent history locator is invalid")
			}
		}
	}
	return nil
}

func (projection *Projection) Apply(physical conversationjournal.Record) (bool, error) {
	var typed struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(physical.Payload, &typed); err != nil {
		return false, err
	}
	if typed.Type != RecordType {
		return false, nil
	}
	var env Envelope
	if err := json.Unmarshal(physical.Payload, &env); err != nil {
		return true, err
	}
	key, err := agentsession.NormalizeKey(env.Key)
	if err != nil {
		return true, err
	}
	canonical, _ := agentsession.CanonicalKey(key)
	if projection.Streams == nil {
		projection.Reset()
	}
	stream := projection.Streams[canonical]
	var current agentsession.Revision
	if stream != nil {
		current = stream.Recovery.Revision
	}
	if env.Revision != current+1 {
		return true, fmt.Errorf("Agent session revision gap: have=%d want=%d", env.Revision, current+1)
	}
	if env.Deleted {
		if env.Kind != "" || env.Version != 0 || len(env.Data) != 0 {
			return true, fmt.Errorf("Agent session deletion record is invalid")
		}
		delete(projection.Streams, canonical)
		return true, nil
	}
	rec := agentsession.Record{Revision: env.Revision, Kind: env.Kind, Version: env.Version, Data: env.Data}
	if err := validateEmbeddedRecord(rec); err != nil {
		return true, err
	}
	loc := recordLocator{Cursor: physical.Location.Cursor, RecordIndex: physical.Location.RecordIndex}
	if stream == nil {
		stream = &streamProjection{Key: key, Start: loc, Locations: make(map[agentsession.Revision]recordLocator)}
		projection.Streams[canonical] = stream
	}
	switch rec.Kind {
	case "session.input", turnFinishedKind, turnInterruptedKind, "turn.interaction", "turn.interaction_response":
		stream.Locations[rec.Revision] = loc
	}
	return true, stream.Recovery.Apply(rec)
}

func (projection *Projection) Revision(key agentsession.Key) (agentsession.Revision, error) {
	stream, err := projection.stream(key)
	if err != nil || stream == nil {
		return 0, err
	}
	return stream.Recovery.Revision, nil
}

func (projection *Projection) Keys() []agentsession.Key {
	keys := make([]agentsession.Key, 0, len(projection.Streams))
	for _, stream := range projection.Streams {
		key := stream.Key
		key.Attributes = maps.Clone(key.Attributes)
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b agentsession.Key) int {
		ka, _ := agentsession.CanonicalKey(a)
		kb, _ := agentsession.CanonicalKey(b)
		return strings.Compare(ka, kb)
	})
	return keys
}

func (projection *Projection) stream(key agentsession.Key) (*streamProjection, error) {
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return nil, err
	}
	return projection.Streams[canonical], nil
}

// ReadRecord resolves only the requested historical body through the canonical journal.
func (projection *Projection) ReadRecord(ctx context.Context, journal *conversationjournal.Journal, key agentsession.Key, revision agentsession.Revision) (agentsession.Record, error) {
	stream, err := projection.stream(key)
	if err != nil {
		return agentsession.Record{}, err
	}
	if stream == nil {
		return agentsession.Record{}, fmt.Errorf("Agent history stream is missing")
	}
	for _, entry := range stream.Recovery.Records {
		if entry.Record.Revision == revision {
			r := entry.Record
			r.Data = bytes.Clone(r.Data)
			return r, nil
		}
	}
	loc, ok := stream.Locations[revision]
	if !ok {
		return agentsession.Record{}, fmt.Errorf("Agent history revision %d is missing", revision)
	}
	records, err := journal.ReadRange(ctx, conversationjournal.Range{After: loc.Cursor - 1, Through: loc.Cursor})
	if err != nil {
		return agentsession.Record{}, err
	}
	expected, _ := agentsession.CanonicalKey(key)
	for _, physical := range records {
		if physical.Location.Cursor != loc.Cursor || physical.Location.RecordIndex != loc.RecordIndex {
			continue
		}
		var env Envelope
		if err := json.Unmarshal(physical.Payload, &env); err != nil {
			return agentsession.Record{}, err
		}
		if canonical, _ := agentsession.CanonicalKey(env.Key); env.Revision != revision || canonical != expected || env.Deleted {
			return agentsession.Record{}, fmt.Errorf("Agent history locator identity mismatch")
		}
		return agentsession.Record{Revision: env.Revision, Kind: env.Kind, Version: env.Version, Data: env.Data}, nil
	}
	return agentsession.Record{}, fmt.Errorf("Agent history locator record is missing")
}

// Capability reads the latest versioned state from the owning product journal.
func (projection *Projection) Capability(key agentsession.Key, capability string) (json.RawMessage, bool, error) {
	stream, err := projection.stream(key)
	if err != nil || stream == nil {
		return nil, false, err
	}
	rec, found := stream.Recovery.CapabilityRecord(capability)
	if !found || rec.Kind == capabilityDeleteKind {
		return nil, false, nil
	}
	var v struct {
		State json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(rec.Data, &v); err != nil {
		return nil, false, err
	}
	return v.State, true, nil
}

// CapabilityUpdate prepares an atomic state replacement under the product's canonical mutation fence.
func (projection *Projection) CapabilityUpdate(key agentsession.Key, capability string, update func(json.RawMessage, bool) (json.RawMessage, error)) (*Envelope, error) {
	raw, present, err := projection.Capability(key, capability)
	if err != nil {
		return nil, err
	}
	next, err := update(raw, present)
	if err != nil || next == nil || bytes.Equal(next, raw) {
		return nil, err
	}
	if !json.Valid(next) {
		return nil, fmt.Errorf("invalid capability state for %s", capability)
	}
	data, err := json.Marshal(struct {
		Capability string          `json:"capability"`
		State      json.RawMessage `json:"state"`
	}{capability, next})
	if err != nil {
		return nil, err
	}
	rev, err := projection.Revision(key)
	if err != nil {
		return nil, err
	}
	return &Envelope{Type: RecordType, Key: key, Revision: rev + 1, Kind: capabilitySetKind, Version: 1, Data: data}, nil
}

// CapabilityChanges prepares related state replacements in one transaction.
func (projection *Projection) CapabilityChanges(key agentsession.Key, update func(CapabilityReader) (map[string]json.RawMessage, error)) ([]*Envelope, error) {
	changes, err := update(func(cap string) (json.RawMessage, bool, error) { return projection.Capability(key, cap) })
	if err != nil {
		return nil, err
	}
	var records []*Envelope
	for _, cap := range slices.Sorted(maps.Keys(changes)) {
		rec, err := projection.CapabilityUpdate(key, cap, func(json.RawMessage, bool) (json.RawMessage, error) { return changes[cap], nil })
		if err != nil {
			return nil, err
		}
		if rec != nil {
			rec.Revision += agentsession.Revision(len(records))
			records = append(records, rec)
		}
	}
	return records, nil
}

// CheckpointRecords prepares the embedded Agent half of a product transaction.
func CheckpointRecords(projection *Projection, checkpoint agentcanonical.CanonicalCheckpoint, revision string) ([]any, error) {
	if checkpoint == nil {
		return nil, nil
	}
	value, err := checkpoint(agentcanonical.CommitReceipt{Revision: revision})
	if err != nil {
		return nil, err
	}
	current, err := projection.Revision(value.Session)
	if err != nil {
		return nil, err
	}
	if current != value.ExpectedRevision {
		return nil, &agentsession.RevisionConflictError{Expected: value.ExpectedRevision, Actual: current}
	}
	if len(value.Records) == 0 {
		return nil, fmt.Errorf("canonical Agent checkpoint is empty")
	}
	records := make([]any, len(value.Records))
	for i, rec := range value.Records {
		if err := agentsession.ValidateRecord(rec); err != nil {
			return nil, err
		}
		if err := validateEmbeddedRecord(rec); err != nil {
			return nil, err
		}
		records[i] = Envelope{
			Type: RecordType, Key: value.Session, Revision: current + agentsession.Revision(i) + 1,
			Kind: rec.Kind, Version: rec.Version, Data: bytes.Clone(rec.Data),
		}
	}
	return records, nil
}

// CurrentCheckpoint excludes historical receipts and locators from status reads.
func (projection *Projection) CurrentCheckpoint() (json.RawMessage, error) {
	current := Projection{Streams: make(map[string]*streamProjection, len(projection.Streams))}
	for key, stream := range projection.Streams {
		locs := make(map[agentsession.Revision]recordLocator, len(stream.Recovery.Recent))
		for _, run := range stream.Recovery.Recent {
			locs[run.Settlement] = stream.Locations[run.Settlement]
		}
		current.Streams[key] = &streamProjection{Start: stream.Start, Key: stream.Key, Recovery: *stream.Recovery.Current(), Locations: locs}
	}
	return json.Marshal(currentCheckpoint{Version: currentProjectionVersion, Projection: current})
}

func (projection *Projection) CurrentReadCursors() []conversationjournal.Cursor {
	var result []conversationjournal.Cursor
	for _, stream := range projection.Streams {
		for _, run := range stream.Recovery.Recent {
			result = append(result, stream.Locations[run.Settlement].Cursor)
		}
	}
	return result
}

type currentCheckpoint struct {
	Version int `json:"version"`
	Projection
}

// CurrentProjection reduces only Agent lifecycle facts for read-only status.
type CurrentProjection struct{ Projection }

func (p *CurrentProjection) Reset() error { p.Projection.Reset(); return nil }

func (p *CurrentProjection) Restore(data json.RawMessage) error {
	var cp currentCheckpoint
	if err := json.Unmarshal(data, &cp); err != nil {
		return err
	}
	if cp.Version != currentProjectionVersion {
		return fmt.Errorf("unsupported current projection version %d", cp.Version)
	}
	p.Projection = cp.Projection
	return p.Normalize()
}

func (p *CurrentProjection) Apply(record conversationjournal.Record) error {
	_, err := p.Projection.Apply(record)
	return err
}

func (p *CurrentProjection) Checkpoint() (json.RawMessage, error) {
	data, err := p.CurrentCheckpoint()
	if err != nil {
		return nil, err
	}
	return data, p.Restore(data)
}

func validateEmbeddedRecord(record agentsession.Record) error {
	if record.Version != 1 {
		return fmt.Errorf("unsupported embedded Agent Session record version %d", record.Version)
	}
	switch record.Kind {
	case messageCheckpointKind:
		var v struct {
			MessageCount int `json:"message_count"`
		}
		if err := json.Unmarshal(record.Data, &v); err != nil {
			return fmt.Errorf("decode Agent message checkpoint: %w", err)
		}
		if v.MessageCount < 0 {
			return fmt.Errorf("Agent message checkpoint is invalid")
		}
	case capabilitySetKind, capabilityDeleteKind:
		var v struct {
			Capability string          `json:"capability"`
			State      json.RawMessage `json:"state"`
		}
		if err := json.Unmarshal(record.Data, &v); err != nil {
			return fmt.Errorf("decode Agent capability record: %w", err)
		}
		if strings.TrimSpace(v.Capability) == "" || (record.Kind == capabilitySetKind && !json.Valid(v.State)) {
			return fmt.Errorf("Agent capability record is invalid")
		}
	case turnStartedKind, turnFinishedKind, turnInterruptedKind:
		var v struct {
			RunID     string `json:"run_id"`
			CommandID string `json:"command_id"`
			At        string `json:"at"`
		}
		if err := json.Unmarshal(record.Data, &v); err != nil {
			return fmt.Errorf("decode Agent turn record: %w", err)
		}
		if strings.TrimSpace(v.RunID) == "" || strings.TrimSpace(v.CommandID) == "" || strings.TrimSpace(v.At) == "" {
			return fmt.Errorf("Agent turn record is invalid")
		}
	case "session.input", "session.input_update", "session.control", "turn.checkpoint",
		"turn.tool", "turn.interaction", "turn.interaction_response", "session.task_completion_delivery", "session.child_tasks":
		if !json.Valid(record.Data) {
			return fmt.Errorf("invalid Agent continuation record %q", record.Kind)
		}
	default:
		return fmt.Errorf("unsupported Agent Session record %q", record.Kind)
	}
	return nil
}
