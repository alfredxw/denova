package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
	agenttoolresult "github.com/alfredxw/denova/agent/tool/result"
)

type TurnReason string

const (
	TurnReasonStart        TurnReason = "start"
	TurnReasonSteer        TurnReason = "steer"
	TurnReasonFollowUp     TurnReason = "follow_up"
	TurnReasonNextTurn     TurnReason = "next_turn"
	TurnReasonInteraction  TurnReason = "interaction"
	TurnReasonGoalMutation TurnReason = "goal_mutation"
	TurnReasonStructural   TurnReason = "structural"
)

type PrepareRequest struct {
	Session       agentschema.SessionView
	Run           agentschema.RunView
	Input         agentschema.Input
	Reason        TurnReason
	DefinitionKey string
	BehaviorKey   string
	HostData      *agentschema.HostData
	Compaction    *agenthistory.CompactionState
}

type Source interface {
	Prepare(context.Context, PrepareRequest) (Definition, error)
	CanonicalInput(context.Context, PrepareRequest) (agentcanonical.CanonicalAdapter, error)
}

type SourceFunc func(context.Context, PrepareRequest) (Definition, error)

func (prepare SourceFunc) Prepare(ctx context.Context, req PrepareRequest) (Definition, error) {
	if prepare == nil {
		return Definition{}, errors.New("agent Definition Source is nil")
	}
	return prepare(ctx, req)
}

func (SourceFunc) CanonicalInput(context.Context, PrepareRequest) (agentcanonical.CanonicalAdapter, error) {
	return nil, nil
}

type DefinitionInitializer interface {
	InitializeDefinition(context.Context) error
}

type Definition struct {
	Key             string
	Name            string
	Description     string
	Model           agentmodel.BaseChatModel
	ModelIdentity   agentschema.CapabilityIdentity
	Instructions    string
	AttachmentRoot  string
	Tools           agenttool.Toolset
	ResultProcessor agenttoolresult.ToolResultProcessor
	Artifacts       agenttool.ToolArtifactStorage
	Context         agentcontext.ContextSource
	Goal            agentgoal.GoalManager
	Compaction      agentcompaction.CompactionManager
	Elision         *agenthistory.ElisionPolicy
	Permission      agentpermission.PermissionPolicy
	Interaction     agentinteraction.InteractionPolicy
	Canonical       agentcanonical.CanonicalAdapter
	Effects         agentcanonical.EffectApplier
	Middlewares     []agentmiddleware.Middleware
	Execution       agentexecution.ExecutionPolicy
}

func (d Definition) Prepare(context.Context, PrepareRequest) (Definition, error) { return d, nil }
func (d Definition) CanonicalInput(context.Context, PrepareRequest) (agentcanonical.CanonicalAdapter, error) {
	return d.Canonical, nil
}

func InitializeDefinition(ctx context.Context, def Definition) (Definition, error) {
	var err error
	if def.Elision, err = agenthistory.NormalizeElisionPolicy(def.Elision); err != nil {
		return Definition{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	type named struct {
		name string
		val  any
	}
	items := []named{
		{"Model", def.Model}, {"Tools", def.Tools}, {"ToolResultProcessor", def.ResultProcessor},
		{"ToolArtifactStorage", def.Artifacts}, {"Context", def.Context}, {"Goal", def.Goal},
		{"Compaction", def.Compaction}, {"Permission", def.Permission}, {"Interaction", def.Interaction},
		{"Canonical", def.Canonical}, {"Effects", def.Effects},
	}
	for i, mw := range def.Middlewares {
		items = append(items, named{fmt.Sprintf("Middleware[%d]", i), mw})
	}
	var initErrs []error
	for _, it := range items {
		if init, ok := it.val.(DefinitionInitializer); ok {
			if err := init.InitializeDefinition(ctx); err != nil {
				initErrs = append(initErrs, fmt.Errorf("%s: %w", it.name, err))
			}
		}
	}
	if err := errors.Join(initErrs...); err != nil {
		return Definition{}, fmt.Errorf("initialize agent Definition: %w", err)
	}
	if model, ok := def.Model.(agentmodel.DefinitionModel); ok {
		id := model.ModelIdentity()
		if err := id.Validate("Model"); err != nil {
			return Definition{}, err
		}
		if def.ModelIdentity == (agentschema.CapabilityIdentity{}) {
			def.ModelIdentity = id
		} else if def.ModelIdentity != id {
			return Definition{}, errors.New("agent Definition ModelIdentity does not match declarative Model")
		}
	}
	if err := validateDefinition(def); err != nil {
		return Definition{}, err
	}
	return def, nil
}

func validateDefinition(def Definition) error {
	if def.Model == nil {
		return errors.New("agent Definition Model is required")
	}
	if def.Execution.MaxIterations < 0 || def.Execution.ModelMaxAttempts < 0 || def.Execution.IdleTimeout < 0 || def.Execution.MaxAutomaticCompactionFailures < 0 {
		return errors.New("agent Definition execution limits cannot be negative")
	}
	if strings.TrimSpace(def.Key) != def.Key {
		return errors.New("agent Definition Key cannot contain surrounding whitespace")
	}
	if def.Compaction != nil && def.Compaction.SummaryLimitBytes() <= 0 {
		return errors.New("agent Definition Compaction summary limit must be positive")
	}
	for _, item := range []struct {
		name string
		cap  identifiedCapability
	}{
		{"ToolResultProcessor", def.ResultProcessor},
		{"ToolArtifactStorage", def.Artifacts},
		{"Effects", def.Effects},
	} {
		if item.cap != nil {
			if err := item.cap.Identity().Validate(item.name); err != nil {
				return err
			}
		}
	}
	return nil
}

type preparedDefinition struct {
	historyHead             agentcanonical.CanonicalHistoryHead
	archive                 *agenthistory.HistoryArchive
	activeModelUser         *agentschema.Message
	activeUserIndex         int
	lastResponseOrdinal     int
	definition              Definition
	tools                   []agenttool.ToolDefinition
	toolSnapshots           []agenttool.ToolDefinitionSnapshot
	fragments               []agentschema.ContextFragment
	goalFragments           []agentschema.ContextFragment
	goalReservedTokens      int
	definitionKey           string
	behaviorKey             string
	prefixFingerprint       string
	materializedFingerprint string
	definitionOperationID   string
	definitionCommandID     string
	definitionCycle         int
	preparationStage        enginePreparationStage
	hostData                *agentschema.HostData
	clearRevision           uint64
	contextState            agenthistory.ContextStateSnapshot
	contextSequence         int
	elision                 agenthistory.ElisionRecord
}

func prepareDefinition(ctx context.Context, source Source, req PrepareRequest) (preparedDefinition, error) {
	prep, err := prepareDefinitionBase(ctx, source, req)
	if err != nil {
		return preparedDefinition{}, err
	}
	if err := materializeDefinitionCapabilities(ctx, req, &prep); err != nil {
		return preparedDefinition{}, err
	}
	return prep, nil
}

func prepareDefinitionBase(ctx context.Context, source Source, req PrepareRequest) (preparedDefinition, error) {
	def, err := source.Prepare(ctx, req)
	if err != nil {
		return preparedDefinition{}, fmt.Errorf("prepare agent Definition: %w", err)
	}
	if def, err = InitializeDefinition(ctx, def); err != nil {
		return preparedDefinition{}, err
	}
	behaviorKey, err := definitionBehaviorIdentity(def)
	if err != nil {
		return preparedDefinition{}, err
	}
	defKey := strings.TrimSpace(def.Key)
	if defKey == "" {
		defKey = behaviorKey
	}
	return preparedDefinition{definition: def, definitionKey: defKey, behaviorKey: behaviorKey}, nil
}

func DefinitionBehaviorIdentity(def Definition) (string, error) {
	init, err := InitializeDefinition(context.Background(), def)
	if err != nil {
		return "", err
	}
	return definitionBehaviorIdentity(init)
}

func definitionBehaviorIdentity(def Definition) (string, error) {
	return agentschema.HashCanonical(definitionIdentity{
		DefinitionKey: def.Key, Name: def.Name, Model: def.ModelIdentity, Instructions: def.Instructions,
		Execution: identityOfExecution(def.Execution), Toolset: identityOrDefault(def.Tools, "tools.none"),
		ResultProcessor: agenttoolresult.IdentityOfToolResultProcessor(def.ResultProcessor),
		Artifacts:       agenttool.IdentityOfToolArtifactStorage(def.Artifacts),
		Context:         identityOrDefault(def.Context, "context.none"), Goal: identityOrDefault(def.Goal, "goal.none"),
		Compaction:  identityOrDefault(def.Compaction, "compaction.none"), Elision: def.Elision,
		Permission:  identityOrDefault(def.Permission, "permission.safe_default"),
		Interaction: agentinteraction.EffectiveInteractionPolicy(def.Interaction).Identity(),
		Canonical:   identityOrDefault(def.Canonical, "canonical.none"),
		Effects:     identityOrDefault(def.Effects, "effects.none"), Middlewares: middlewareIdentities(def.Middlewares),
	})
}

func materializeDefinitionTools(ctx context.Context, req PrepareRequest, prep *preparedDefinition) error {
	var tools []agenttool.ToolDefinition
	var err error
	if prep.definition.Tools != nil {
		if tools, err = prep.definition.Tools.PrepareTools(ctx, agenttool.ToolRequest{Session: req.Session, Run: req.Run, Input: req.Input}); err != nil {
			return fmt.Errorf("prepare agent Toolset: %w", err)
		}
	}
	reg, err := agenttool.NewRegistry(ctx, tools...)
	if err != nil {
		return fmt.Errorf("prepare agent Toolset: %w", err)
	}
	prep.tools, prep.toolSnapshots = reg.Definitions(), reg.Snapshots()
	return nil
}

func materializeContext(ctx context.Context, req PrepareRequest, prep *preparedDefinition, keepGoal bool) error {
	var frags []agentschema.ContextFragment
	var err error
	if prep.definition.Context != nil {
		frags, err = prep.definition.Context.Materialize(ctx, agentcontext.ContextRequest{
			Session: req.Session, Run: req.Run, Input: req.Input, Compaction: agenthistory.CloneCompactionState(req.Compaction),
		})
		if err != nil {
			return fmt.Errorf("materialize agent Context: %w", err)
		}
	}
	frags = append(frags, req.Input.Context...)
	if keepGoal {
		frags = append(frags, prep.goalFragments...)
	} else {
		prep.goalFragments, prep.goalReservedTokens = nil, 0
	}
	if err := validateContextFragments(frags); err != nil {
		return err
	}
	prep.fragments = frags
	return updatePreparedPrefixFingerprint(prep)
}

func materializeDefinitionCapabilities(ctx context.Context, req PrepareRequest, prep *preparedDefinition) error {
	if prep == nil {
		return errors.New("materialize agent Definition capabilities: prepared Definition is nil")
	}
	if err := materializeDefinitionTools(ctx, req, prep); err != nil {
		return err
	}
	return materializeContext(ctx, req, prep, false)
}

func rematerializeDefinitionContext(ctx context.Context, req PrepareRequest, prep *preparedDefinition) error {
	if prep == nil {
		return errors.New("rematerialize agent Context: prepared Definition is nil")
	}
	if err := materializeContext(ctx, req, prep, true); err != nil {
		return err
	}
	if prep.preparationStage == enginePreparationMaterialized {
		var err error
		prep.materializedFingerprint, err = materializedDefinitionFingerprint(*prep)
		return err
	}
	return nil
}

func updatePreparedPrefixFingerprint(prep *preparedDefinition) error {
	if prep == nil {
		return errors.New("fingerprint prepared Definition: prepared Definition is nil")
	}
	var stable []agentschema.ContextFragment
	for _, f := range prep.fragments {
		if f.Placement == agentschema.ContextLeadingMessage {
			stable = append(stable, f)
		}
	}
	var err error
	prep.prefixFingerprint, err = agentschema.HashCanonical(struct {
		Model        agentschema.CapabilityIdentity
		Instructions string
		Tools        []agenttool.ToolDefinitionSnapshot
		Context      []agenthistory.ContextFragmentIdentity
		Middlewares  []agentschema.CapabilityIdentity
	}{prep.definition.ModelIdentity, prep.definition.Instructions, prep.toolSnapshots, contextFragmentIdentities(stable), middlewareIdentities(prep.definition.Middlewares)})
	return err
}

type definitionIdentity struct {
	DefinitionKey   string
	Name            string
	Model           agentschema.CapabilityIdentity
	Instructions    string
	Execution       executionPolicyIdentity
	Toolset         agentschema.CapabilityIdentity
	ResultProcessor agentschema.CapabilityIdentity
	Artifacts       agentschema.CapabilityIdentity
	Context         agentschema.CapabilityIdentity
	Goal            agentschema.CapabilityIdentity
	Compaction      agentschema.CapabilityIdentity
	Elision         *agenthistory.ElisionPolicy `json:",omitempty"`
	Permission      agentschema.CapabilityIdentity
	Interaction     agentschema.CapabilityIdentity
	Canonical       agentschema.CapabilityIdentity
	Effects         agentschema.CapabilityIdentity
	Middlewares     []agentschema.CapabilityIdentity
}

type executionPolicyIdentity struct {
	Retry                          agentschema.CapabilityIdentity
	ModelMaxAttempts               int
	ToolParallelism                int
	MaxIterations                  int
	IdleTimeout                    time.Duration
	MaxAutomaticCompactionFailures int
}

func identityOfExecution(p agentexecution.ExecutionPolicy) executionPolicyIdentity {
	retry := p.RetryIdentity
	if p.Retry == nil {
		retry = agentschema.CapabilityIdentity{Kind: "retry.none", Version: 1}
	}
	return executionPolicyIdentity{
		ModelMaxAttempts: max(1, p.ModelMaxAttempts), Retry: retry, ToolParallelism: p.ToolParallelism,
		MaxIterations: p.MaxIterations, IdleTimeout: p.IdleTimeout,
		MaxAutomaticCompactionFailures: normalizedAutomaticCompactionFailureLimit(p),
	}
}

func middlewareIdentities(mws []agentmiddleware.Middleware) []agentschema.CapabilityIdentity {
	ids := make([]agentschema.CapabilityIdentity, len(mws))
	for i, mw := range mws {
		if id, ok := mw.(agentmiddleware.IdentifiedMiddleware); ok {
			ids[i] = id.Identity()
		}
	}
	return ids
}

func contextFragmentIdentities(frags []agentschema.ContextFragment) []agenthistory.ContextFragmentIdentity {
	ids := make([]agenthistory.ContextFragmentIdentity, len(frags))
	for i, f := range frags {
		h := sha256.Sum256([]byte(f.Content))
		ids[i] = agenthistory.ContextFragmentIdentity{
			Source: f.Source, Purpose: f.Purpose, Resource: f.Resource, StateID: f.StateID, Stability: f.Stability,
			Revision: f.Revision, Placement: f.Placement, Rendering: agenthistory.EffectiveContextRendering(f.Rendering),
			Role: effectiveContextRole(f), ContentHash: hex.EncodeToString(h[:]), Bytes: len(f.Content),
		}
	}
	return ids
}

type identifiedCapability interface {
	Identity() agentschema.CapabilityIdentity
}

func identityOrDefault(c identifiedCapability, fallback string) agentschema.CapabilityIdentity {
	if c == nil {
		return agentschema.CapabilityIdentity{Kind: fallback, Version: 1}
	}
	return c.Identity()
}

func validateContextFragments(fragments []agentschema.ContextFragment) error {
	finalUsers := 0
	stateIDs := make(map[string]int)
	for i, f := range fragments {
		if strings.TrimSpace(f.Source) == "" || strings.TrimSpace(f.Purpose) == "" || strings.TrimSpace(f.Resource) == "" || f.HardLimit <= 0 {
			return fmt.Errorf("agent Context fragment %d requires source, purpose, resource, and HardLimit", i)
		}
		if len(f.Content) > f.HardLimit {
			return fmt.Errorf("agent Context fragment %d exceeds its %d-byte hard limit", i, f.HardLimit)
		}
		switch f.Placement {
		case agentschema.ContextLeadingMessage, agentschema.ContextStateMessage, agentschema.ContextFinalUserPrefix, agentschema.ContextCompactionCheckpoint, agentschema.ContextAuditOnly:
		case agentschema.ContextFinalUserMessage:
			finalUsers++
		default:
			return fmt.Errorf("agent Context fragment %d has invalid placement %q", i, f.Placement)
		}
		switch f.Stability {
		case agentschema.ContextStablePrefix:
			if f.Placement != agentschema.ContextLeadingMessage {
				return fmt.Errorf("agent Context fragment %d stable_prefix requires leading_message placement", i)
			}
		case agentschema.ContextSessionState:
			if f.Placement != agentschema.ContextStateMessage || strings.TrimSpace(f.StateID) == "" {
				return fmt.Errorf("agent Context fragment %d session_state requires state_message placement and StateID", i)
			}
		case agentschema.ContextTurn:
			if f.Placement != agentschema.ContextFinalUserPrefix && f.Placement != agentschema.ContextFinalUserMessage {
				return fmt.Errorf("agent Context fragment %d turn stability requires final user placement", i)
			}
		case agentschema.ContextCheckpoint:
			if f.Placement != agentschema.ContextCompactionCheckpoint {
				return fmt.Errorf("agent Context fragment %d checkpoint stability requires compaction_checkpoint placement", i)
			}
		case agentschema.ContextAudit:
			if f.Placement != agentschema.ContextAuditOnly {
				return fmt.Errorf("agent Context fragment %d audit stability requires audit_only placement", i)
			}
		default:
			return fmt.Errorf("agent Context fragment %d requires an explicit stability", i)
		}
		switch agenthistory.EffectiveContextRendering(f.Rendering) {
		case agentschema.ContextRenderAttributed, agentschema.ContextRenderVerbatim:
		default:
			return fmt.Errorf("agent Context fragment %d has invalid rendering %q", i, f.Rendering)
		}
		role := effectiveContextRole(f)
		if f.Placement == agentschema.ContextLeadingMessage {
			if role != agentschema.System && role != agentschema.User {
				return fmt.Errorf("agent Context fragment %d has invalid leading message role %q", i, f.Role)
			}
		} else if f.Role != "" {
			return fmt.Errorf("agent Context fragment %d sets a role outside leading_message placement", i)
		}
		if f.Placement == agentschema.ContextStateMessage {
			if prev, dup := stateIDs[f.StateID]; dup {
				return fmt.Errorf("agent Context fragments %d and %d reuse StateID %q", prev, i, f.StateID)
			}
			stateIDs[f.StateID] = i
		}
	}
	if finalUsers > 1 {
		return errors.New("agent Context permits at most one final user message")
	}
	return nil
}

func effectiveContextRole(f agentschema.ContextFragment) agentschema.RoleType {
	if f.Role == "" {
		return agentschema.System
	}
	return f.Role
}

// --- Prepared context checkpoint & read-only session inspection ---

type preparedContext struct {
	Version            uint16                        `json:"version"`
	Fragments          []agentschema.ContextFragment `json:"fragments,omitempty"`
	GoalFragments      []agentschema.ContextFragment `json:"goal_fragments,omitempty"`
	GoalReservedTokens int                           `json:"goal_reserved_tokens,omitempty"`
}

func snapshotPreparedContext(prep preparedDefinition) *preparedContext {
	if prep.preparationStage != enginePreparationMaterialized {
		return nil
	}
	return &preparedContext{
		Version:            1,
		Fragments:          append([]agentschema.ContextFragment(nil), prep.fragments[:len(prep.fragments)-len(prep.goalFragments)]...),
		GoalFragments:      append([]agentschema.ContextFragment(nil), prep.goalFragments...),
		GoalReservedTokens: prep.goalReservedTokens,
	}
}

func (s *preparedContext) validate() error {
	if s.Version != 1 || s.GoalReservedTokens < 0 {
		return errors.New("invalid prepared Agent context checkpoint")
	}
	return validateContextFragments(append(append([]agentschema.ContextFragment(nil), s.Fragments...), s.GoalFragments...))
}

func (engine *Engine) materializeCycleCapabilities(ctx context.Context, req PrepareRequest, snap TurnSnapshot, saved *preparedContext, prep *preparedDefinition) error {
	if saved == nil {
		if err := materializeDefinitionCapabilities(ctx, req, prep); err != nil {
			return err
		}
		return engine.applyGoalPreparation(ctx, Request{Snapshot: snap}, prep)
	}
	if err := saved.validate(); err != nil {
		return fmt.Errorf("restore prepared Agent context: %w", err)
	}
	if err := materializeDefinitionTools(ctx, req, prep); err != nil {
		return err
	}
	if err := engine.applyGoalPreparation(ctx, Request{Snapshot: snap}, prep); err != nil {
		return err
	}
	prep.fragments = append(append([]agentschema.ContextFragment(nil), saved.Fragments...), saved.GoalFragments...)
	prep.goalFragments = append([]agentschema.ContextFragment(nil), saved.GoalFragments...)
	prep.goalReservedTokens = saved.GoalReservedTokens
	return updatePreparedPrefixFingerprint(prep)
}

type Inspection struct {
	Session                 agentschema.SessionView
	Run                     agentschema.RunView
	DefinitionKey           string
	BehaviorKey             string
	MaterializedFingerprint string
	PrefixFingerprint       string
	ModelIdentity           agentschema.CapabilityIdentity
	Compaction              *agenthistory.CompactionState
	CompactionMetrics       agenthistory.CompactionMetrics
	ElisionMetrics          agenthistory.ElisionMetrics
	ContextFragments        []agentschema.ContextFragment
	ModelRequest            agentmodel.ModelRequestInspection
}

type InspectionRequest struct {
	Session      agentschema.SessionView
	Run          agentschema.RunView
	Input        agentschema.Input
	State        json.RawMessage
	Capabilities map[string]json.RawMessage
}

func Inspect(ctx context.Context, source Source, cacheKeys agentschema.CacheKeyGenerator, req InspectionRequest) (Inspection, error) {
	hist, err := decodeHistoryState(req.State, req.Capabilities, true)
	if err != nil {
		return Inspection{}, err
	}
	transcript, comp, compPresent := hist.transcript, hist.comp, hist.compPresent
	prep, err := prepareDefinition(ctx, source, PrepareRequest{
		Session: req.Session, Run: req.Run, Input: req.Input, Reason: TurnReasonStart,
		HostData: agentschema.CloneHostData(req.Input.HostData), Compaction: agenthistory.CompactionStatePointer(comp, compPresent),
	})
	if err != nil {
		return Inspection{}, err
	}
	var goal agentgoal.GoalState
	goalPresent := false
	if raw, ok := req.Capabilities[agentgoal.GoalCapability]; ok {
		if goal, err = agentgoal.DecodeGoalState(raw); err != nil {
			return Inspection{}, err
		}
		goalPresent = true
	}
	if err := applyPreparedGoal(ctx, &prep, req.Session, req.Run, goal, goalPresent); err != nil {
		return Inspection{}, err
	}
	if prep.materializedFingerprint, err = materializedDefinitionFingerprint(prep); err != nil {
		return Inspection{}, err
	}
	prep.contextState = agenthistory.CloneContextStateSnapshot(transcript.ContextState)
	prep.archive = transcript.Archive
	if prep.elision, err = agenthistory.ElisionStateFrom(req.Capabilities); err != nil {
		return Inspection{}, err
	}
	stateMsgs, nextCS, err := prep.archive.AdvanceContextState(transcript.Messages, prep.fragments, prep.contextState, comp, compPresent)
	if err != nil {
		return Inspection{}, err
	}
	prep.contextState = nextCS
	inspTranscript := append(agentschema.CloneMessages(transcript.Messages), agentschema.CloneMessages(stateMsgs)...)
	summaryLimit := 0
	if prep.definition.Compaction != nil {
		summaryLimit = prep.definition.Compaction.SummaryLimitBytes()
	} else if compPresent && !comp.Removed {
		return Inspection{}, fmt.Errorf("%w: active Compaction has no Manager in the selected Definition", agentschema.ErrDefinitionMismatch)
	}
	effective, err := prep.archive.EffectiveHistoryMessages(inspTranscript, prep.elision, comp, compPresent, summaryLimit)
	if err != nil {
		return Inspection{}, err
	}
	messages, _, err := assembleCycleMessages(effective, req.Input.Text, req.Input.Attachments, prep.fragments, prep.definition.AttachmentRoot)
	if err != nil {
		return Inspection{}, err
	}
	if ctx, err = contextWithProviderCacheKey(ctx, req.Session.Key, cacheKeys); err != nil {
		return Inspection{}, err
	}
	modelReq, err := prepareDefinitionModelRequest(ctx, prep, req.Session, req.Run, messages, stableContextPrefixMessages(prep.fragments, comp, compPresent))
	if err != nil {
		return Inspection{}, err
	}
	return Inspection{
		Session: req.Session, Run: req.Run, DefinitionKey: prep.definitionKey, BehaviorKey: prep.behaviorKey,
		MaterializedFingerprint: prep.materializedFingerprint, PrefixFingerprint: prep.prefixFingerprint,
		ModelIdentity: prep.definition.ModelIdentity, Compaction: agenthistory.CompactionStatePointer(comp, compPresent),
		CompactionMetrics: comp.Metrics, ElisionMetrics: agenthistory.ElisionForHistory(prep.elision, comp, compPresent).Metrics,
		ContextFragments: append([]agentschema.ContextFragment(nil), prep.fragments...),
		ModelRequest:     agentmodel.InspectModelRequest(modelReq),
	}, nil
}
