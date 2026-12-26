// Package externaljournal defines the external execution lane embedded in a
// Product Session JSONL. Engine rollouts and runtime memory are disposable.
package externaljournal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"denova/config"
	"denova/internal/agents/conversationjournal"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	RecordType = "external_runtime"
	Version    = 1
)

type (
	Kind     string
	Status   string
	Recovery string
)

const (
	OperationAccepted Kind = "operation.accepted"
	GuidanceDelivered Kind = "guidance.delivered"
	ToolStarted       Kind = "tool.started"
	ToolFinished      Kind = "tool.finished"
	OperationClosed   Kind = "operation.closed"
	ContextCheckpoint Kind = "context.checkpoint"

	Running     Status = "running"
	Completed   Status = "completed"
	Failed      Status = "failed"
	Cancelled   Status = "cancelled"
	Interrupted Status = "interrupted"

	ReadOnly          Recovery = "read_only"
	ReceiptVerifiable Recovery = "receipt_verifiable"
	NonReplayable     Recovery = "non_replayable"
)

var (
	ErrBusy         = errors.New("external operation is running or has unresolved tools")
	validRecoveries = []Recovery{ReadOnly, ReceiptVerifiable, NonReplayable}
	validTerminals  = []Status{Completed, Failed, Cancelled, Interrupted}
)

type Record struct {
	Type           string          `json:"type"`
	Version        int             `json:"version"`
	Kind           Kind            `json:"kind"`
	OperationID    string          `json:"operation_id"`
	ConfigRevision uint64          `json:"config_revision"`
	CreatedAt      time.Time       `json:"created_at"`
	Data           json.RawMessage `json:"data"`
}

type Accepted struct {
	CommandID            string                  `json:"command_id"`
	InputCommandID       string                  `json:"input_command_id,omitempty"`
	GuidanceCount        int                     `json:"guidance_count,omitempty"`
	Fingerprint          string                  `json:"fingerprint"`
	Runtime              config.RuntimeSelection `json:"runtime"`
	InputMessageID       string                  `json:"input_message_id"`
	ContinuesOperationID string                  `json:"continues_operation_id,omitempty"`
}

type StartedTool struct {
	ExecutionID string          `json:"execution_id"`
	AgentKind   string          `json:"agent_kind,omitempty"`
	Tool        string          `json:"tool"`
	Arguments   json.RawMessage `json:"arguments"`
	Recovery    Recovery        `json:"recovery"`
}

type DeliveredGuidance struct {
	CommandID string `json:"command_id"`
	MessageID string `json:"message_id"`
	Count     int    `json:"count"`
}

type FinishedTool struct {
	ExecutionID string       `json:"execution_id"`
	Success     bool         `json:"success"`
	Result      string       `json:"result"`
	Receipt     *ToolReceipt `json:"receipt,omitempty"`
}

type ToolReceipt struct {
	Details     json.RawMessage               `json:"details,omitempty"`
	Effects     []agentschema.Effect          `json:"effects,omitempty"`
	Artifacts   []agentschema.ToolArtifactRef `json:"artifacts,omitempty"`
	Attachments []agentschema.Attachment      `json:"attachments,omitempty"`
}

type Closed struct {
	Status    Status                  `json:"status"`
	MessageID string                  `json:"message_id,omitempty"`
	ErrorCode string                  `json:"error_code,omitempty"`
	AgentKind string                  `json:"agent_kind,omitempty"`
	Usage     *agentschema.TokenUsage `json:"usage,omitempty"`
}

type Checkpoint struct {
	Version        uint16           `json:"version,omitempty"`
	Summary        string           `json:"summary"`
	SourceStart    uint64           `json:"source_start"`
	SourceEnd      uint64           `json:"source_end"`
	SourceHash     string           `json:"source_hash"`
	SourceBoundary string           `json:"source_boundary,omitempty"`
	Runtime        config.RuntimeID `json:"runtime"`
	EngineVersion  string           `json:"engine_version"`
}

type Locator struct {
	Cursor conversationjournal.Cursor `json:"cursor"`
	Index  int                        `json:"index"`
}

type ToolState struct {
	Name     string   `json:"name"`
	Recovery Recovery `json:"recovery"`
	Started  Locator  `json:"started"`
	Finished *Locator `json:"finished,omitempty"`
}

type Operation struct {
	ID             string               `json:"id"`
	CommandID      string               `json:"command_id"`
	InputCommandID string               `json:"input_command_id,omitempty"`
	GuidanceCount  int                  `json:"guidance_count,omitempty"`
	Fingerprint    string               `json:"fingerprint"`
	ConfigRevision uint64               `json:"config_revision"`
	Status         Status               `json:"status"`
	Accepted       Locator              `json:"accepted"`
	Closed         *Locator             `json:"closed,omitempty"`
	Tools          map[string]ToolState `json:"tools,omitempty"`
}

type Projection struct {
	Operations map[string]*Operation `json:"operations,omitempty"`
	Checkpoint *Locator              `json:"checkpoint,omitempty"`
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	return v, json.Unmarshal(raw, &v)
}

func validLocator(loc Locator) bool { return loc.Cursor > 0 && loc.Index >= 0 }

func NewRecord(kind Kind, operationID string, revision uint64, data any) (Record, error) {
	body, err := json.Marshal(data)
	if err != nil {
		return Record{}, err
	}
	rec := Record{Type: RecordType, Version: Version, Kind: kind, OperationID: operationID, ConfigRevision: revision, CreatedAt: time.Now().UTC(), Data: body}
	return rec, rec.Validate()
}

func (r Record) Validate() error {
	if r.Type != RecordType || r.Version != Version || (r.OperationID == "" && r.Kind != ContextCheckpoint) || r.ConfigRevision == 0 || !json.Valid(r.Data) {
		return errors.New("invalid external runtime record envelope")
	}
	switch r.Kind {
	case OperationAccepted:
		d, err := decode[Accepted](r.Data)
		if err != nil {
			return err
		}
		if d.CommandID == "" || d.Fingerprint == "" || d.InputMessageID == "" || !d.Runtime.Kind.IsExternal() {
			return errors.New("external acceptance requires command, fingerprint, input and external runtime")
		}
		return d.Runtime.Validate(config.AgentKindGeneral)
	case GuidanceDelivered:
		if d, err := decode[DeliveredGuidance](r.Data); err != nil {
			return err
		} else if d.CommandID == "" || d.MessageID == "" || d.Count < 1 {
			return errors.New("external guidance requires command, message and accepted prefix")
		}
	case ToolStarted:
		d, err := decode[StartedTool](r.Data)
		if err != nil {
			return err
		}
		if d.ExecutionID == "" || d.Tool == "" || !json.Valid(d.Arguments) {
			return errors.New("invalid external tool start")
		}
		if d.Tool == "ask" {
			if _, err := QuestionRequest(d.ExecutionID, d.Arguments); err != nil {
				return err
			}
		}
		if !slices.Contains(validRecoveries, d.Recovery) {
			return fmt.Errorf("invalid external tool recovery class %q", d.Recovery)
		}
	case ToolFinished:
		if d, err := decode[FinishedTool](r.Data); err != nil {
			return err
		} else if d.ExecutionID == "" {
			return errors.New("external tool result requires execution ID")
		}
	case OperationClosed:
		if d, err := decode[Closed](r.Data); err != nil {
			return err
		} else if d.Status == Completed && d.MessageID == "" {
			return errors.New("external completion requires a canonical message")
		} else if !slices.Contains(validTerminals, d.Status) {
			return fmt.Errorf("invalid external terminal status %q", d.Status)
		}
	case ContextCheckpoint:
		if d, err := decode[Checkpoint](r.Data); err != nil {
			return err
		} else if d.Summary == "" || d.SourceStart == 0 || d.SourceEnd < d.SourceStart || d.SourceHash == "" || d.Runtime == "" || d.EngineVersion == "" {
			return errors.New("invalid external context checkpoint")
		}
	default:
		return fmt.Errorf("unknown external runtime record kind %q", r.Kind)
	}
	return nil
}

func QuestionRequest(executionID string, arguments json.RawMessage) (agentinteraction.InteractionRequest, error) {
	if len(arguments) > 128<<10 {
		return agentinteraction.InteractionRequest{}, errors.New("question input exceeds 128 KiB")
	}
	input, err := decode[struct {
		Questions []agentinteraction.InteractionQuestion `json:"questions"`
	}](arguments)
	if err != nil {
		return agentinteraction.InteractionRequest{}, err
	}
	for i := range input.Questions {
		input.Questions[i].AllowFreeText = len(input.Questions[i].Options) == 0
	}
	req := agentinteraction.InteractionRequest{ID: "ask-" + executionID, Kind: agentinteraction.InteractionAsk, Questions: input.Questions, AllowOther: true}
	return req, agentinteraction.StandardInteraction().ValidateRequest(context.Background(), req)
}

func (p *Projection) RequireIdle() error {
	for _, op := range p.Operations {
		if op.Status == Running {
			return ErrBusy
		}
		for _, tool := range op.Tools {
			if tool.Finished == nil {
				return ErrBusy
			}
		}
	}
	return nil
}

func (p *Projection) Reset() { *p = Projection{} }

func (p Projection) Clone() Projection {
	out := Projection{}
	if p.Checkpoint != nil {
		cp := *p.Checkpoint
		out.Checkpoint = &cp
	}
	if len(p.Operations) > 0 {
		out.Operations = make(map[string]*Operation, len(p.Operations))
		for id, op := range p.Operations {
			if op == nil {
				continue
			}
			cp := *op
			if op.Closed != nil {
				closed := *op.Closed
				cp.Closed = &closed
			}
			if len(op.Tools) > 0 {
				cp.Tools = make(map[string]ToolState, len(op.Tools))
				for execID, tool := range op.Tools {
					t := tool
					if tool.Finished != nil {
						fin := *tool.Finished
						t.Finished = &fin
					}
					cp.Tools[execID] = t
				}
			}
			out.Operations[id] = &cp
		}
	}
	return out
}

func (p *Projection) ApplyRecord(rec Record, loc Locator) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	if p.Operations == nil {
		p.Operations = map[string]*Operation{}
	}
	return p.applyRecord(rec, p.Operations[rec.OperationID], loc)
}

func (p *Projection) Apply(source conversationjournal.Record) (bool, error) {
	rec, err := decode[Record](source.Payload)
	if err != nil {
		if typed, err2 := decode[struct{ Type string }](source.Payload); err2 != nil {
			return false, err2
		} else if typed.Type != RecordType {
			return false, nil
		}
		return false, err
	}
	if rec.Type != RecordType {
		return false, nil
	}
	loc := Locator{Cursor: source.Location.Cursor, Index: source.Location.RecordIndex}
	return true, p.ApplyRecord(rec, loc)
}

func (p *Projection) applyRecord(rec Record, op *Operation, loc Locator) error {
	switch rec.Kind {
	case OperationAccepted:
		if op != nil {
			return errors.New("duplicate external operation acceptance")
		}
		acc, _ := decode[Accepted](rec.Data)
		if err := p.RequireIdle(); err != nil {
			return err
		}
		if acc.ContinuesOperationID != "" {
			if prev := p.Operations[acc.ContinuesOperationID]; prev == nil || prev.Status != Interrupted {
				return errors.New("external continuation requires an interrupted operation")
			}
		}
		for _, existing := range p.Operations {
			if existing.CommandID == acc.CommandID {
				return errors.New("duplicate external command acceptance")
			}
			if existing.Status == Running {
				return errors.New("an external operation is already running")
			}
		}
		p.Operations[rec.OperationID] = &Operation{
			ID: rec.OperationID, CommandID: acc.CommandID, InputCommandID: acc.InputCommandID,
			GuidanceCount: acc.GuidanceCount, Fingerprint: acc.Fingerprint,
			ConfigRevision: rec.ConfigRevision, Status: Running, Accepted: loc, Tools: map[string]ToolState{},
		}
		return nil
	case ContextCheckpoint:
		if rec.OperationID == "" {
			if err := p.RequireIdle(); err != nil {
				return err
			}
		} else if op == nil || op.ConfigRevision != rec.ConfigRevision {
			return errors.New("external record does not match an accepted operation revision")
		} else if op.Status != Running {
			return errors.New("checkpoint requires an active maintenance operation")
		}
		p.Checkpoint = &loc
		return nil
	}
	if op == nil || op.ConfigRevision != rec.ConfigRevision {
		return errors.New("external record does not match an accepted operation revision")
	}
	switch rec.Kind {
	case GuidanceDelivered:
		if d, _ := decode[DeliveredGuidance](rec.Data); op.Status != Running || d.Count != op.GuidanceCount+1 {
			return errors.New("external guidance does not extend the active accepted prefix")
		} else {
			op.GuidanceCount = d.Count
		}
	case ToolStarted:
		if op.Status != Running {
			return errors.New("cannot start a tool for a closed external operation")
		}
		st, _ := decode[StartedTool](rec.Data)
		for _, other := range p.Operations {
			if _, exists := other.Tools[st.ExecutionID]; exists {
				if other.ID == op.ID {
					return errors.New("duplicate external execution ID")
				}
				return errors.New("external execution ID belongs to another operation")
			}
		}
		if op.Tools == nil {
			op.Tools = map[string]ToolState{}
		}
		op.Tools[st.ExecutionID] = ToolState{Name: st.Tool, Recovery: st.Recovery, Started: loc}
	case ToolFinished:
		if op.Status != Running && op.Status != Interrupted {
			return errors.New("external operation no longer accepts tool results")
		}
		fin, _ := decode[FinishedTool](rec.Data)
		tool, exists := op.Tools[fin.ExecutionID]
		if !exists || tool.Finished != nil {
			return errors.New("external tool result has no pending execution")
		}
		if tool.Name == "ask" {
			if len(fin.Result) > 256<<10 {
				return errors.New("question result exceeds 256 KiB")
			}
			if res, err := decode[struct{ Schema, ID, Status string }](json.RawMessage(fin.Result)); err != nil || res.Schema != "ask.result.v1" || res.ID != "ask-"+fin.ExecutionID || (res.Status != "answered" && res.Status != "cancelled") {
				return errors.New("invalid canonical external question result")
			}
		}
		tool.Finished = &loc
		op.Tools[fin.ExecutionID] = tool
	case OperationClosed:
		if op.Status != Running {
			return errors.New("external operation is already closed")
		}
		closed, _ := decode[Closed](rec.Data)
		if closed.Status != Interrupted {
			for _, tool := range op.Tools {
				if tool.Finished == nil {
					return errors.New("external operation has unsettled tools")
				}
			}
		}
		op.Status, op.Closed = closed.Status, &loc
	default:
		return fmt.Errorf("unhandled external runtime kind %q", rec.Kind)
	}
	return nil
}

func (p *Projection) Validate() error {
	commands, executions, running := map[string]bool{}, map[string]bool{}, 0
	for id, op := range p.Operations {
		if op == nil || id == "" || op.ID != id || op.CommandID == "" || commands[op.CommandID] || op.Fingerprint == "" || op.ConfigRevision == 0 || !validLocator(op.Accepted) {
			return errors.New("invalid external operation index")
		}
		commands[op.CommandID] = true
		if op.Status == Running {
			if running++; op.Closed != nil {
				return errors.New("running external operation has a close locator")
			}
		} else if slices.Contains(validTerminals, op.Status) {
			if op.Closed == nil || !validLocator(*op.Closed) {
				return errors.New("closed external operation has no canonical locator")
			}
		} else {
			return errors.New("unknown external operation status")
		}
		for execID, tool := range op.Tools {
			if execID == "" || executions[execID] || tool.Name == "" || !validLocator(tool.Started) || !slices.Contains(validRecoveries, tool.Recovery) ||
				(tool.Finished != nil && !validLocator(*tool.Finished)) || (tool.Finished == nil && op.Status != Running && op.Status != Interrupted) {
				return errors.New("invalid external tool index")
			}
			executions[execID] = true
		}
	}
	if running > 1 {
		return errors.New("multiple external operations are active")
	}
	if p.Checkpoint != nil && !validLocator(*p.Checkpoint) {
		return errors.New("invalid external checkpoint locator")
	}
	return nil
}
