package lifecycle

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

const recoveryCheckpointVersion = 2

// RecoveryLog is an optional storage optimization returning an owned rebuildable index.
type RecoveryLog interface {
	Recovery(context.Context) (*RecoveryIndex, error)
	ReadRecord(context.Context, agentsession.Revision) (agentsession.Record, error)
}

// RecoveryIndex separates unfinished execution facts from historical lookup.
type RecoveryIndex struct {
	Recent       []RecoveryRun                  `json:"recent,omitempty"`
	Cursor       agentevent.Cursor              `json:"cursor,omitempty"`
	Children     childTasks                     `json:"children"`
	Revision     agentsession.Revision          `json:"revision"`
	Inputs       map[string]RecoveryInput       `json:"inputs,omitempty"`
	Runs         map[string]RecoveryRun         `json:"runs,omitempty"`
	Interactions map[string]RecoveryInteraction `json:"interactions,omitempty"`
	Records      map[string]RecoveryRecord      `json:"records,omitempty"`
}

type RecoveryInput struct {
	Receipt  agentevent.CommandReceipt `json:"receipt"`
	Kind     sessionInputKind          `json:"kind"`
	Hash     string                    `json:"hash"`
	Revision agentsession.Revision     `json:"revision"`
	Status   inputStatus               `json:"status"`
	RunID    string                    `json:"run_id,omitempty"`
}

type RecoveryRun struct {
	Receipt    agentevent.CommandReceipt `json:"receipt"`
	Started    bool                      `json:"started"`
	Status     agentschema.ResultStatus  `json:"status,omitempty"`
	FinishedAt time.Time                 `json:"finished_at,omitempty"`
	Settlement agentsession.Revision     `json:"settlement,omitempty"`
}

type RecoveryInteraction struct {
	RunID    string                `json:"run_id"`
	Request  agentsession.Revision `json:"request"`
	Response agentsession.Revision `json:"response,omitempty"`
}

type RecoveryRecord struct {
	Record    agentsession.Record `json:"record"`
	RunID     string              `json:"run_id,omitempty"`
	CommandID string              `json:"command_id,omitempty"`
}

type recoveryCheckpoint struct {
	Version int `json:"version"`
	RecoveryIndex
}

func (*RecoveryIndex) New() agentsession.CheckpointProjection { return &RecoveryIndex{} }
func (idx *RecoveryIndex) Reset() error                       { *idx = RecoveryIndex{}; return nil }

func (idx *RecoveryIndex) ensureMaps() {
	if idx.Inputs == nil {
		idx.Inputs = make(map[string]RecoveryInput)
	}
	if idx.Runs == nil {
		idx.Runs = make(map[string]RecoveryRun)
	}
	if idx.Interactions == nil {
		idx.Interactions = make(map[string]RecoveryInteraction)
	}
	if idx.Records == nil {
		idx.Records = make(map[string]RecoveryRecord)
	}
}

func (idx *RecoveryIndex) Restore(data json.RawMessage) error {
	cp, err := decodeJSON[recoveryCheckpoint](data)
	if err != nil {
		return err
	}
	if cp.Version != recoveryCheckpointVersion {
		return fmt.Errorf("unsupported Agent recovery checkpoint version %d", cp.Version)
	}
	*idx = cp.RecoveryIndex
	idx.ensureMaps()
	return nil
}

func (idx *RecoveryIndex) Checkpoint() (json.RawMessage, error) {
	return json.Marshal(recoveryCheckpoint{Version: recoveryCheckpointVersion, RecoveryIndex: *idx})
}

func (idx *RecoveryIndex) CurrentCheckpoint() (json.RawMessage, error) {
	return idx.Current().Checkpoint()
}

// CapabilityRecord returns an owned copy of the latest set or delete record.
func (idx *RecoveryIndex) CapabilityRecord(capability string) (agentsession.Record, bool) {
	entry, found := idx.Records["capability:"+capability]
	rec := entry.Record
	rec.Data = cloneBytes(rec.Data)
	return rec, found
}

// Apply consumes canonical records in revision order.
func (idx *RecoveryIndex) Apply(rec agentsession.Record) error {
	if rec.Version != sessionRecordVersion {
		return fmt.Errorf("unsupported Agent recovery record version %d", rec.Version)
	}
	if err := agentsession.ValidateRecord(rec); err != nil {
		return err
	}
	idx.ensureMaps()
	key, runID, cmdID := rec.Kind, "", ""
	switch rec.Kind {
	case sessionTranscriptRecord, sessionMessageCheckpointRecord:
	case sessionCapabilitySetRecord, sessionCapabilityDeleteRecord:
		v, err := decodeJSON[persistedCapability](rec.Data)
		if err != nil {
			return err
		}
		key = "capability:" + v.Capability
	case sessionInputRecord:
		v, err := decodeJSON[persistedInput](rec.Data)
		if err != nil {
			return err
		}
		if v.Receipt.CommandID == "" || v.Hash == "" {
			return fmt.Errorf("invalid Agent input receipt")
		}
		cmdID, runID = v.Receipt.CommandID, v.Receipt.RunID
		idx.Inputs[cmdID] = RecoveryInput{Receipt: v.Receipt, Kind: v.Kind, Hash: v.Hash, Revision: rec.Revision, Status: inputPending, RunID: runID}
		idx.Cursor = max(idx.Cursor, v.Receipt.Cursor)
		if v.Kind == inputRun || v.Kind == inputFollowUp {
			idx.Runs[runID] = RecoveryRun{Receipt: v.Receipt}
		}
		key += ":" + cmdID
	case sessionInputUpdateRecord:
		v, err := decodeJSON[persistedInputUpdate](rec.Data)
		if err != nil {
			return err
		}
		in, found := idx.Inputs[v.CommandID]
		if !found {
			return fmt.Errorf("input update has no accepted command %q", v.CommandID)
		}
		cmdID, runID = v.CommandID, v.RunID
		in.Status, in.RunID = v.Status, v.RunID
		idx.Inputs[cmdID] = in
		if orig, ok := idx.Records[sessionInputRecord+":"+cmdID]; ok {
			orig.RunID = runID
			idx.Records[sessionInputRecord+":"+cmdID] = orig
		}
		if v.HostData != nil {
			idx.keep("binding:"+cmdID, rec, runID, cmdID)
		}
		if v.Control != nil {
			idx.Cursor = max(idx.Cursor, v.Control.Receipt.Cursor)
			idx.keep("input-control:"+v.Control.Receipt.CommandID, rec, "", "")
		}
		key += ":" + cmdID
	case turnStartedRecord, turnFinishedRecord, turnInterruptedRecord:
		v, err := decodeJSON[persistedTurn](rec.Data)
		if err != nil {
			return err
		}
		runID = v.RunID
		run := idx.Runs[runID]
		if run.Receipt.CommandID == "" {
			run.Receipt = agentevent.CommandReceipt{CommandID: v.CommandID, RunID: runID}
		}
		if rec.Kind == turnStartedRecord {
			run.Started = true
		} else {
			run.Status, run.FinishedAt, run.Settlement = v.Status, v.At, rec.Revision
			recent := idx.Recent[:0]
			for _, prev := range idx.Recent {
				if prev.Receipt.RunID != runID {
					recent = append(recent, prev)
				}
			}
			idx.Recent = append(recent, run)
			if len(idx.Recent) > 32 {
				idx.Recent = append([]RecoveryRun(nil), idx.Recent[len(idx.Recent)-32:]...)
			}
		}
		idx.Runs[runID] = run
		if rec.Kind != turnStartedRecord && v.Status != agentschema.ResultSuspended {
			idx.retire(runID)
			idx.Revision = rec.Revision
			return nil
		}
		key += ":" + runID
	case turnCheckpointRecord:
		v, err := decodeJSON[persistedCycle](rec.Data)
		if err != nil {
			return err
		}
		runID = v.RunID
		key += ":" + runID
	case turnToolRecord:
		v, err := decodeJSON[struct {
			RunID  string `json:"run_id"`
			CallID string `json:"call_id"`
		}](rec.Data)
		if err != nil {
			return err
		}
		runID = v.RunID
		key += ":" + runID + ":" + v.CallID
	case turnInteractionRecord, turnInteractionResponseRecord:
		v, err := decodeJSON[struct {
			RunID string `json:"run_id"`
			ID    string `json:"interaction_id"`
		}](rec.Data)
		if err != nil {
			return err
		}
		runID = v.RunID
		inter := idx.Interactions[v.ID]
		inter.RunID = runID
		if rec.Kind == turnInteractionRecord {
			inter.Request = rec.Revision
		} else {
			inter.Response = rec.Revision
		}
		idx.Interactions[v.ID] = inter
		key += ":" + v.ID
	case sessionControlRecord:
		v, err := decodeJSON[persistedSessionControl](rec.Data)
		if err != nil {
			return err
		}
		idx.Cursor = max(idx.Cursor, v.Receipt.Cursor)
		key += ":" + v.Receipt.CommandID
	case sessionChildTasksRecord:
		st, err := decodeChildTasks(rec.Data)
		if err != nil {
			return err
		}
		idx.Children = st
	case sessionTaskCompletionDeliveryRecord:
		key += fmt.Sprint(rec.Revision)
	default:
		return fmt.Errorf("unsupported Agent recovery record %q", rec.Kind)
	}
	idx.keep(key, rec, runID, cmdID)
	if cmdID != "" && idx.Inputs[cmdID].Status == inputCancelled {
		delete(idx.Records, sessionInputRecord+":"+cmdID)
		delete(idx.Records, "binding:"+cmdID)
		delete(idx.Records, sessionInputUpdateRecord+":"+cmdID)
	}
	idx.Revision = rec.Revision
	return nil
}

func (idx *RecoveryIndex) keep(key string, rec agentsession.Record, runID, cmdID string) {
	rec.Data = cloneBytes(rec.Data)
	idx.Records[key] = RecoveryRecord{Record: rec, RunID: runID, CommandID: cmdID}
}

func (idx *RecoveryIndex) retire(runID string) {
	for k, e := range idx.Records {
		if e.RunID != runID {
			continue
		}
		if e.CommandID != "" {
			if in := idx.Inputs[e.CommandID]; in.Status == inputPending {
				if in.Kind == inputQueue || in.Kind == inputSteer {
					continue
				}
				in.Status = inputCancelled
				idx.Inputs[e.CommandID] = in
			}
		}
		delete(idx.Records, k)
	}
}

// ReplayRecords contains current context/capabilities, command controls, and unfinished execution facts.
func (idx *RecoveryIndex) ReplayRecords() []agentsession.Record {
	unique := make(map[agentsession.Revision]agentsession.Record, len(idx.Records))
	for _, e := range idx.Records {
		unique[e.Record.Revision] = e.Record
	}
	recs := make([]agentsession.Record, 0, len(unique))
	for _, r := range unique {
		r.Data = cloneBytes(r.Data)
		recs = append(recs, r)
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Revision < recs[j].Revision })
	return recs
}

// Current returns the bounded observation projection.
func (idx *RecoveryIndex) Current() *RecoveryIndex {
	res := &RecoveryIndex{
		Revision: idx.Revision, Cursor: idx.Cursor, Children: idx.Children.clone(),
		Inputs: make(map[string]RecoveryInput), Runs: make(map[string]RecoveryRun),
		Interactions: make(map[string]RecoveryInteraction), Records: make(map[string]RecoveryRecord),
	}
	var lastCtrl, lastTree RecoveryRecord
	for k, e := range idx.Records {
		switch e.Record.Kind {
		case sessionControlRecord:
			if ctrl, _ := decodeJSON[persistedSessionControl](e.Record.Data); isTreeControlKind(ctrl.Kind) {
				if e.Record.Revision > lastTree.Record.Revision {
					lastTree = e
				}
			} else if e.Record.Revision > lastCtrl.Record.Revision {
				lastCtrl = e
			}
			continue
		case sessionTranscriptRecord, sessionMessageCheckpointRecord, sessionTaskCompletionDeliveryRecord:
			continue
		case sessionInputUpdateRecord:
			if e.CommandID == "" {
				continue
			}
		}
		res.Records[k] = e
		if e.CommandID != "" {
			res.Inputs[e.CommandID] = idx.Inputs[e.CommandID]
		}
		if e.RunID != "" {
			res.Runs[e.RunID] = idx.Runs[e.RunID]
		}
	}
	for _, e := range []RecoveryRecord{lastCtrl, lastTree} {
		if e.Record.Revision != 0 {
			res.Records[fmt.Sprint(e.Record.Revision)] = e
		}
	}
	for _, recent := range idx.Recent {
		res.Recent = append(res.Recent, recent)
		res.Runs[recent.Receipt.RunID] = recent
	}
	for id, inter := range idx.Interactions {
		if _, active := res.Runs[inter.RunID]; active && inter.Response == 0 {
			res.Interactions[id] = inter
		}
	}
	return res
}

// Clone returns an independent deep copy of the recovery index so cached
// projections can be shared across readers without JSON round-trips.
func (idx *RecoveryIndex) Clone() *RecoveryIndex {
	if idx == nil {
		return nil
	}
	res := &RecoveryIndex{
		Revision:     idx.Revision,
		Cursor:       idx.Cursor,
		Children:     idx.Children.clone(),
		Recent:       slices.Clone(idx.Recent),
		Inputs:       make(map[string]RecoveryInput, len(idx.Inputs)),
		Runs:         make(map[string]RecoveryRun, len(idx.Runs)),
		Interactions: make(map[string]RecoveryInteraction, len(idx.Interactions)),
		Records:      make(map[string]RecoveryRecord, len(idx.Records)),
	}
	for k, v := range idx.Inputs {
		res.Inputs[k] = v
	}
	for k, v := range idx.Runs {
		res.Runs[k] = v
	}
	for k, v := range idx.Interactions {
		res.Interactions[k] = v
	}
	for k, v := range idx.Records {
		v.Record.Data = cloneBytes(v.Record.Data)
		res.Records[k] = v
	}
	return res
}
