package interactive

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"

	producttools "denova/internal/agents/tools"
	story "denova/internal/interactive"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	TurnSubmissionToolName           = producttools.SubmitInteractiveTurnToolName
	legacyActorStatePatchesToolName  = "submit_actor_state_patches"
	legacyInteractiveChoicesToolName = "submit_choices"
	interactiveRetryFeedbackMaxBytes = 1024
	interactiveRetryFeedbackPrefix   = "[Interactive turn protocol feedback; source=backend completion guard]"
)

type InteractiveStoryToolContext struct {
	PresentationSelectedByHost bool
	Store                      *story.Store
	StoryID, BranchID          string
	SubmitStateSchemaBatch     func(context.Context, story.ActorStateSchemaBatch) (story.ActorStateSchemaBatchResult, error)
	PrepareTurn                func(context.Context, story.TurnCheckRequest) (story.RuleResolution, error)
	SelectProtagonist          func(context.Context, string) (story.StoryProtagonist, error)
	SubmitTurnResult           func(context.Context, story.TurnSubmissionInput) (story.TurnSubmissionReceipt, error)
	TurnResultReady            func() bool
	LoadNarrativeCandidate     func(context.Context) (NarrativeCandidate, error)
}

type NarrativeCandidate struct {
	Content         string
	HistoryAccepted bool
}

type turnProtocolStateKey struct{}

type turnProtocolRunState struct {
	narrativeCandidateReady atomic.Bool
	legacyNarrative         string
}

func turnProtocolState(ctx context.Context) *turnProtocolRunState {
	state, _ := ctx.Value(turnProtocolStateKey{}).(*turnProtocolRunState)
	return state
}

func RequestTurnCompletion(ctx context.Context) bool {
	if s := turnProtocolState(ctx); s != nil && s.narrativeCandidateReady.Load() {
		return agentexecution.RequestCompletionAfterTools(ctx)
	}
	return false
}

// TurnProtocolMiddleware enforces prose-first submission completion for interactive turns.
type TurnProtocolMiddleware struct {
	*agentmiddleware.BaseMiddleware
	ready         func() bool
	loadNarrative func(context.Context) (NarrativeCandidate, error)
}

func NewTurnProtocolMiddleware(cfg InteractiveStoryToolContext) *TurnProtocolMiddleware {
	return &TurnProtocolMiddleware{&agentmiddleware.BaseMiddleware{}, cfg.TurnResultReady, cfg.LoadNarrativeCandidate}
}

func (m *TurnProtocolMiddleware) BeforeAgent(ctx context.Context, runCtx *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
	state := &turnProtocolRunState{}
	if m.loadNarrative != nil {
		narrative, err := m.loadNarrative(ctx)
		if err != nil {
			return ctx, runCtx, err
		}
		state.narrativeCandidateReady.Store(narrative.Content != "")
		if !narrative.HistoryAccepted {
			state.legacyNarrative = narrative.Content
		}
	}
	return context.WithValue(ctx, turnProtocolStateKey{}, state), runCtx, nil
}

func (m *TurnProtocolMiddleware) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, _ *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	progress := turnProtocolState(ctx)
	if progress == nil || progress.legacyNarrative == "" || (m.ready != nil && m.ready()) {
		return ctx, call, nil
	}
	for _, msg := range call.Messages {
		if msg.Role == agentschema.Assistant && msg.Content == progress.legacyNarrative {
			return ctx, call, nil
		}
	}
	feedback, err := agentmodel.ModelFeedbackMessages(interactiveProtocolFeedback())
	if err != nil {
		return ctx, call, err
	}
	next := *call
	next.Messages = append(append(agentschema.CloneMessages(call.Messages), agentschema.AssistantMessage(progress.legacyNarrative, nil)), feedback...)
	return ctx, &next, nil
}

func (m *TurnProtocolMiddleware) BeforeAgentCompletion(ctx context.Context, _ *agentmiddleware.RunState) (context.Context, []agentschema.ContextFragment, error) {
	if m.ready == nil || m.ready() {
		return ctx, nil, nil
	}
	return ctx, interactiveProtocolFeedback(), nil
}

func (m *TurnProtocolMiddleware) WrapModel(_ context.Context, wrapped agentmodel.BaseChatModel, _ *agentmiddleware.ModelContext) (agentmodel.BaseChatModel, error) {
	if m == nil || m.ready == nil || !m.ready() {
		return wrapped, nil
	}
	return &narrativeOnlyModel{wrapped}, nil
}

func (m *TurnProtocolMiddleware) AfterModelRewriteState(ctx context.Context, state *agentmiddleware.RunState, _ *agentmiddleware.ModelContext) (context.Context, *agentmiddleware.RunState, error) {
	last := state.Messages[len(state.Messages)-1]
	if OutputContainsNarrativeCandidate(last) {
		if progress := turnProtocolState(ctx); progress != nil {
			progress.narrativeCandidateReady.Store(true)
		}
	}
	if m.ready != nil && m.ready() && last != nil && len(last.ToolCalls) > 0 {
		return ctx, state, errors.New("tools are forbidden after TurnResult acceptance")
	}
	return ctx, state, nil
}

type narrativeOnlyModel struct{ agentmodel.BaseChatModel }

func (m *narrativeOnlyModel) Generate(ctx context.Context, msgs []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return m.BaseChatModel.Generate(ctx, msgs, append(append([]agentmodel.ModelOption(nil), opts...), agentmodel.WithToolChoice(agentmodel.ToolChoiceForbidden))...)
}

func (m *narrativeOnlyModel) Stream(ctx context.Context, msgs []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	return m.BaseChatModel.Stream(ctx, msgs, append(append([]agentmodel.ModelOption(nil), opts...), agentmodel.WithToolChoice(agentmodel.ToolChoiceForbidden))...)
}

func interactiveProtocolFeedback() []agentschema.ContextFragment {
	return []agentschema.ContextFragment{{
		Source: "interactive_turn_protocol", Purpose: "missing_modules", Role: agentschema.User, HardLimit: interactiveRetryFeedbackMaxBytes,
		Content: strings.Join([]string{
			interactiveRetryFeedbackPrefix,
			"You attempted to finish the turn before both state_changes and choices were accepted.",
			"The first prose candidate is locked and already displayed. Call only submit_interactive_turn now, providing only fields named by retry_modules. Do not resubmit accepted modules, and do not repeat or rewrite prose after ready=true.",
			"Do not finish this turn before both submission modules are accepted.",
		}, "\n"),
	}}
}

func OutputContainsNarrativeCandidate(msg *agentschema.Message) bool {
	if msg == nil || strings.TrimSpace(msg.Content) == "" {
		return false
	}
	for _, c := range msg.ToolCalls {
		if !IsInteractiveTurnSubmissionTool(c.Function.Name) {
			return false
		}
	}
	return true
}

func IsInteractiveTurnSubmissionTool(name string) bool {
	switch strings.TrimSpace(name) {
	case TurnSubmissionToolName, legacyActorStatePatchesToolName, legacyInteractiveChoicesToolName:
		return true
	}
	return false
}
