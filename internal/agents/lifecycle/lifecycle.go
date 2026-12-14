// Package lifecycle adapts Denova's application boundary to the public
// Agent -> Session -> Run lifecycle.
package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/modelio"
	agentrun "denova/internal/agents/run"

	"github.com/alfredxw/denova/agent"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	publicgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

type (
	Agent                 = agent.Agent
	Session               = agent.Session
	Run                   = agent.Run
	Input                 = agent.Input
	Event                 = agentevent.Event
	Result                = agent.Result
	Snapshot              = agentevent.SessionSnapshot
	Observation           = agentevent.Observation
	InteractionResponse   = agentinteraction.InteractionResponse
	SessionKey            = agentsession.Key
	SessionSelector       = agentsession.Selector
	CanonicalAdapter      = agentcanonical.CanonicalAdapter
	CanonicalAdapterFuncs = agentcanonical.CanonicalAdapterFuncs
	InputCommitRequest    = agentcanonical.InputCommitRequest
	OutputCommitRequest   = agentcanonical.OutputCommitRequest
	CommitReceipt         = agentcanonical.CommitReceipt
	OutputCommitReceipt   = agentcanonical.OutputCommitReceipt
	OutputProjection      = agentcanonical.OutputProjection
	ContextCommitRequest  = agentcanonical.ContextCommitRequest
	EffectRequest         = agentcanonical.EffectRequest
	EffectResult          = agentcanonical.EffectResult
)

// Config declares Denova-owned Session storage and optional integrations.
type Config struct {
	Store             agentsession.Store
	RunIDGenerator    agent.RunIDGenerator
	CacheKeyGenerator agentschema.CacheKeyGenerator
}

// DefaultRunIDGenerator is Denova's application-owned execution identity policy.
func DefaultRunIDGenerator(agent.RunIDRequest) (string, error) { return agentrun.NewID("run"), nil }

func New(ctx context.Context, source agent.Source, config Config) (*Agent, error) {
	if config.Store == nil {
		return nil, errors.New("Denova Agent lifecycle Store is required")
	}
	if source == nil {
		return nil, errors.New("Denova Agent lifecycle Source is required")
	}
	runIDs := config.RunIDGenerator
	if runIDs == nil {
		runIDs = DefaultRunIDGenerator
	}
	opts := []agent.Option{agent.WithSessionStore(config.Store), agent.WithRunIDGenerator(runIDs)}
	if config.CacheKeyGenerator != nil {
		opts = append(opts, agent.WithCacheKeyGenerator(config.CacheKeyGenerator))
	}
	return agent.New(ctx, source, opts...)
}

const turnHostDataType = "denova.turn"

// TurnKind is Denova's product delivery semantic persisted in HostData.
type TurnKind string

const (
	TurnStart    TurnKind = "start"
	TurnSteer    TurnKind = "steer"
	TurnFollowUp TurnKind = "follow_up"
	TurnNext     TurnKind = "next_turn"
)

func validTurnKind(kind TurnKind) bool {
	return kind == TurnStart || kind == TurnSteer || kind == TurnFollowUp || kind == TurnNext
}

// TurnHostData is the bounded, versioned product input needed to rebuild one cycle after admission.
type TurnHostData struct {
	Kind            TurnKind                 `json:"kind"`
	Caller          agentchat.CallerInput    `json:"caller"`
	InputVisibility agentrun.InputVisibility `json:"input_visibility,omitempty"`
	AutomationID    string                   `json:"automation_id,omitempty"`
	ReviewThreadID  string                   `json:"review_thread_id,omitempty"`
	TurnID          string                   `json:"turn_id,omitempty"`
	MaintenanceTask string                   `json:"maintenance_task,omitempty"`
	Mode            string                   `json:"mode,omitempty"`
	WriteMode       string                   `json:"write_mode,omitempty"`
	WriteScope      string                   `json:"write_scope,omitempty"`
	RestoreData     *agentrun.RestoreData    `json:"restore_data,omitempty"`
}

// TurnInput converts Denova transport semantics into the public Agent Input.
func TurnInput(kind TurnKind, request agentchat.ChatRequest, options agentrun.Options) (agent.Input, error) {
	if !validTurnKind(kind) {
		return agent.Input{}, fmt.Errorf("Denova Agent turn kind %q is invalid", kind)
	}
	request = agentchat.CaptureChatRequestCallerInput(request)
	caller := agentchat.CallerView(request)
	if strings.TrimSpace(caller.Message) == "" && len(request.AttachedFiles) == 0 {
		return agent.Input{}, errors.New("Denova Agent turn requires a message or attachments")
	}
	if options.RestoreData != nil && (strings.TrimSpace(options.RestoreData.Type) == "" || options.RestoreData.Version == 0 || !json.Valid(options.RestoreData.Data)) {
		return agent.Input{}, errors.New("Denova Agent turn product restore data is invalid")
	}
	encoded, err := json.Marshal(TurnHostData{
		Kind: kind, Caller: caller, InputVisibility: request.InputVisibility,
		AutomationID: strings.TrimSpace(options.AutomationTaskID), ReviewThreadID: strings.TrimSpace(options.ReviewThreadID),
		TurnID: strings.TrimSpace(options.TurnID), MaintenanceTask: strings.TrimSpace(options.MaintenanceTask),
		Mode: strings.TrimSpace(options.Mode), WriteMode: strings.TrimSpace(options.WriteMode),
		WriteScope: strings.TrimSpace(options.WriteScope), RestoreData: options.RestoreData,
	})
	if err != nil {
		return agent.Input{}, fmt.Errorf("encode Denova Agent turn HostData: %w", err)
	}
	return agent.Input{
		Text: caller.Message, Attachments: append([]agentschema.Attachment(nil), request.AttachedFiles...),
		IdempotencyKey: strings.TrimSpace(caller.CommandID),
		HostData:       &agent.HostData{Type: turnHostDataType, Version: 2, Data: encoded},
	}, nil
}

func DecodeTurnHostData(input agent.Input) (TurnHostData, error) {
	return decodeTurnHostData(input.HostData, input.Text)
}

func DecodeTurnHostDataFromPrepare(request agent.PrepareRequest) (TurnHostData, error) {
	hd := request.Input.HostData
	if hd == nil {
		hd = request.HostData
	}
	return decodeTurnHostData(hd, request.Input.Text)
}

func decodeTurnHostData(hostData *agent.HostData, inputText string) (TurnHostData, error) {
	if hostData == nil || hostData.Type != turnHostDataType || hostData.Version != 2 {
		return TurnHostData{}, errors.New("Denova Agent turn HostData is unavailable")
	}
	var data TurnHostData
	if err := json.Unmarshal(hostData.Data, &data); err != nil {
		return TurnHostData{}, fmt.Errorf("decode Denova Agent turn HostData: %w", err)
	}
	if !validTurnKind(data.Kind) {
		return TurnHostData{}, errors.New("Denova Agent turn HostData has an invalid turn kind")
	}
	if (strings.TrimSpace(data.Caller.Message) == "" && len(data.Caller.AttachmentIDs) == 0) ||
		(inputText != "" && data.Caller.Message != inputText) {
		return TurnHostData{}, errors.New("Denova Agent turn HostData does not match public Input")
	}
	if data.RestoreData != nil {
		if strings.TrimSpace(data.RestoreData.Type) == "" || data.RestoreData.Version == 0 || !json.Valid(data.RestoreData.Data) {
			return TurnHostData{}, errors.New("Denova Agent turn HostData has invalid product restore data")
		}
		cloned := *data.RestoreData
		cloned.Type = strings.TrimSpace(cloned.Type)
		cloned.Data = append(json.RawMessage(nil), cloned.Data...)
		data.RestoreData = &cloned
	}
	return data, nil
}

func (data TurnHostData) ChatRequest() agentchat.ChatRequest {
	req := data.Caller.Request()
	req.InputVisibility = data.InputVisibility
	return req
}

type DefinitionRequest struct {
	Binding agentrun.RuntimeBinding
	Agent   agent.PrepareRequest
}

type DefinitionResolver interface {
	ResolveDefinition(context.Context, DefinitionRequest) (agent.Definition, error)
}

type CanonicalInputResolver interface {
	ResolveCanonicalInput(context.Context, DefinitionRequest) (agentcanonical.CanonicalAdapter, error)
}

type DefinitionResolverFunc func(context.Context, DefinitionRequest) (agent.Definition, error)

func (resolve DefinitionResolverFunc) ResolveDefinition(ctx context.Context, req DefinitionRequest) (agent.Definition, error) {
	if resolve == nil {
		return agent.Definition{}, errors.New("Denova Agent Definition resolver is nil")
	}
	return resolve(ctx, req)
}

type denovaSource struct{ resolver DefinitionResolver }

func NewSource(resolver DefinitionResolver) (agent.Source, error) {
	if resolver == nil {
		return nil, errors.New("Denova Agent Definition resolver is required")
	}
	return denovaSource{resolver: resolver}, nil
}

func (s denovaSource) Prepare(ctx context.Context, req agent.PrepareRequest) (agent.Definition, error) {
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(req.Session.Key)
	if err != nil {
		if !strings.HasPrefix(req.Session.Key.Namespace, "task.") {
			return agent.Definition{}, fmt.Errorf("resolve Denova Agent Session binding: %w", err)
		}
		return s.resolver.ResolveDefinition(ctx, DefinitionRequest{Agent: req})
	}
	return s.resolver.ResolveDefinition(ctx, DefinitionRequest{Binding: binding, Agent: req})
}

func (s denovaSource) CanonicalInput(ctx context.Context, req agent.PrepareRequest) (agentcanonical.CanonicalAdapter, error) {
	if strings.HasPrefix(req.Session.Key.Namespace, "task.") || req.Reason == agent.TurnReasonGoalMutation {
		return nil, nil
	}
	resolver, ok := s.resolver.(CanonicalInputResolver)
	if !ok {
		return nil, errors.New("Denova Agent Definition resolver has no provider-free canonical input boundary")
	}
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(req.Session.Key)
	if err != nil {
		return nil, fmt.Errorf("resolve Denova Agent Session binding: %w", err)
	}
	return resolver.ResolveCanonicalInput(ctx, DefinitionRequest{Binding: binding, Agent: req})
}

// NewGoalManager adapts the public revisioned Goal capability to prepare Denova continuation HostData.
func NewGoalManager() publicgoal.GoalManager { return denovaGoalManager{delegate: publicgoal.Standard()} }

type denovaGoalManager struct{ delegate publicgoal.GoalManager }

func (denovaGoalManager) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "denova.goal.standard", Version: 3}
}
func (m denovaGoalManager) Apply(ctx context.Context, req publicgoal.GoalApplyRequest) (publicgoal.GoalState, error) {
	return m.delegate.Apply(ctx, req)
}
func (m denovaGoalManager) Prepare(ctx context.Context, req publicgoal.GoalPrepareRequest) (publicgoal.GoalPreparation, error) {
	return m.delegate.Prepare(ctx, req)
}

func (m denovaGoalManager) AfterRun(ctx context.Context, req publicgoal.GoalAfterRunRequest) (publicgoal.GoalAfterRunDecision, error) {
	decision, err := m.delegate.AfterRun(modelio.WithTraceSource(ctx, "goal_evaluation"), req)
	if err != nil || decision.Verdict != publicgoal.GoalVerdictContinue {
		return decision, err
	}
	data, err := DecodeTurnHostData(req.Input)
	if err != nil {
		return decision, fmt.Errorf("prepare Denova Goal continuation: %w", err)
	}
	msg := strings.TrimSpace(decision.Input.Text)
	if msg == "" {
		return decision, fmt.Errorf("prepare Denova Goal continuation: message is empty")
	}
	next, err := TurnInput(TurnNext, agentchat.ChatRequest{
		Message: msg, Locale: data.Caller.Locale, InputVisibility: agentrun.InputModelOnly,
	}, agentrun.Options{
		AutomationTaskID: data.AutomationID, TurnID: data.TurnID, MaintenanceTask: data.MaintenanceTask,
		Mode: data.Mode, WriteMode: data.WriteMode, WriteScope: data.WriteScope, RestoreData: data.RestoreData,
	})
	if err != nil {
		return decision, fmt.Errorf("prepare Denova Goal continuation input: %w", err)
	}
	next.IdempotencyKey = ""
	decision.Input = next
	return decision, nil
}

// AgentCompactionBinder projects the current Agent-owned checkpoint onto host context assembly.
type AgentCompactionBinder interface {
	BindAgentCompaction(*agentcompaction.CompactionState) error
}

func bindAgentCompaction(conversation any, state *agentcompaction.CompactionState) error {
	if binder, ok := conversation.(AgentCompactionBinder); ok && binder != nil {
		return binder.BindAgentCompaction(state)
	}
	return nil
}

var _ publicgoal.GoalManager = denovaGoalManager{}
