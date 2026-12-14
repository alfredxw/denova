// Package goal provides the standard revisioned Goal capability and evaluator.
package goal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"
	"time"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	GoalCapability    = "agent.goal"
	MaxObjectiveBytes = 64 * 1024

	maxGoalEvaluationBytes        = 256 << 10
	maxGoalEvaluationFieldBytes   = 64 << 10
	maxGoalEvaluationOutputTokens = 512
)

type (
	GoalStatus  string
	GoalVerdict string
)

const (
	GoalActive    GoalStatus = "active"
	GoalPaused    GoalStatus = "paused"
	GoalCompleted GoalStatus = "completed"
	GoalBlocked   GoalStatus = "blocked"
	GoalCleared   GoalStatus = "cleared"

	GoalVerdictContinue GoalVerdict = "continue"
	GoalVerdictComplete GoalVerdict = "complete"
	GoalVerdictBlocked  GoalVerdict = "blocked"
)

var (
	ErrNotFound         = errors.New("Goal does not exist")
	ErrRevisionConflict = errors.New("Goal revision conflict")
	ErrNotActive        = errors.New("Goal is not active")
)

type GoalState struct {
	ID                   string          `json:"id"`
	Objective            string          `json:"objective,omitempty"`
	Status               GoalStatus      `json:"status"`
	Revision             uint64          `json:"revision"`
	Report               string          `json:"report,omitempty"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
	ActiveSince          *time.Time      `json:"active_since,omitempty"`
	ActiveDurationMillis int64           `json:"active_duration_millis,omitempty"`
	LastMutationID       string          `json:"last_mutation_id,omitempty"`
	Data                 json.RawMessage `json:"data,omitempty"`
}

func (state GoalState) Visible() bool { return state.Status != "" && state.Status != GoalCleared }
func (state GoalState) Active() bool  { return state.Status == GoalActive }

type GoalApplyRequest struct {
	Session  agentschema.SessionView
	Run      agentschema.RunView
	Current  GoalState
	Present  bool
	Mutation agentschema.GoalMutation
}

type GoalPrepareRequest struct {
	Session agentschema.SessionView
	Run     agentschema.RunView
	State   GoalState
	Present bool
}

type GoalPreparation struct {
	Context        []agentschema.ContextFragment
	Tools          []agenttool.ToolDefinition
	ReservedTokens int
}

type GoalAfterRunRequest struct {
	Session      agentschema.SessionView
	Run          agentschema.RunView
	Input        agentschema.Input
	State        GoalState
	Present      bool
	Result       agentschema.Result
	ModelRequest *agentmodel.ModelRequestSnapshot
	Final        *agentschema.Message
}

type GoalAfterRunDecision struct {
	Verdict      GoalVerdict
	Reason       string
	Input        agentschema.Input
	Usage        *agentschema.TokenUsage
	FinishReason string
}

// GoalManager owns goal transitions, opaque Data, and post-run evaluation.
type GoalManager interface {
	Identity() agentschema.CapabilityIdentity
	Apply(context.Context, GoalApplyRequest) (GoalState, error)
	Prepare(context.Context, GoalPrepareRequest) (GoalPreparation, error)
	AfterRun(context.Context, GoalAfterRunRequest) (GoalAfterRunDecision, error)
}

func DecodeGoalState(encoded json.RawMessage) (GoalState, error) {
	var state GoalState
	if err := json.Unmarshal(encoded, &state); err != nil {
		return GoalState{}, fmt.Errorf("decode Goal state: %w", err)
	}
	if state.Revision == 0 || state.Status == "" {
		return GoalState{}, errors.New("Agent Goal state is invalid")
	}
	return state, nil
}

func ApplyGoalMutation(ctx context.Context, manager GoalManager, request GoalApplyRequest) (GoalState, error) {
	if manager == nil {
		return GoalState{}, agentschema.ErrCapabilityUnsupported
	}
	mutationID := strings.TrimSpace(request.Mutation.MutationID)
	if mutationID == "" {
		return GoalState{}, errors.New("Goal mutation requires a stable mutation identity")
	}
	if len(request.Mutation.Data) != 0 && !json.Valid(request.Mutation.Data) {
		return GoalState{}, errors.New("Goal mutation Data must be valid JSON")
	}
	if request.Present && request.Current.LastMutationID == mutationID {
		return request.Current, nil
	}
	next, err := manager.Apply(ctx, request)
	if err != nil {
		return GoalState{}, err
	}
	wantRevision := uint64(1)
	if request.Present {
		wantRevision = request.Current.Revision + 1
	}
	if strings.TrimSpace(next.ID) == "" || strings.TrimSpace(string(next.Status)) == "" || next.Revision != wantRevision {
		return GoalState{}, fmt.Errorf("Goal Manager returned an invalid lifecycle envelope: id=%q status=%q revision=%d want_revision=%d",
			next.ID, next.Status, next.Revision, wantRevision)
	}
	if len(next.Data) != 0 && !json.Valid(next.Data) {
		return GoalState{}, errors.New("Goal Manager returned invalid JSON Data")
	}
	next.LastMutationID = mutationID
	next.Data = append(json.RawMessage(nil), next.Data...)
	return next, nil
}

type Clock func() time.Time
type Option func(*standardManager)

func WithClock(clock Clock) Option {
	return func(m *standardManager) {
		if clock != nil {
			m.clock = clock
		}
	}
}

// Standard returns the built-in objective state machine and completion evaluator.
func Standard(options ...Option) GoalManager {
	m := &standardManager{clock: func() time.Time { return time.Now().UTC() }}
	for _, opt := range options {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

type standardManager struct{ clock Clock }

func (*standardManager) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "goal.standard", Version: 3}
}

func (m *standardManager) Apply(_ context.Context, request GoalApplyRequest) (GoalState, error) {
	current, mut := request.Current, request.Mutation
	if len(mut.Data) != 0 {
		return GoalState{}, errors.New("standard Goal does not accept custom mutation data")
	}
	if mut.MutationID != "" && current.LastMutationID == mut.MutationID {
		return current, nil
	}
	now := m.clock().UTC()
	advance := func(to GoalStatus, objective, report string) GoalState {
		next := current
		if current.Status == GoalActive && current.ActiveSince != nil {
			next.ActiveDurationMillis += max(0, now.Sub(current.ActiveSince.UTC()).Milliseconds())
		}
		next.Status, next.Objective, next.Report = to, objective, report
		next.Revision++
		next.UpdatedAt, next.ActiveSince, next.LastMutationID = now, nil, mut.MutationID
		if to == GoalActive {
			next.ActiveSince = &now
		}
		return next
	}
	switch mut.Kind {
	case agentschema.GoalSet:
		obj := strings.TrimSpace(mut.Objective)
		if obj == "" || len(obj) > MaxObjectiveBytes {
			return GoalState{}, fmt.Errorf("Goal objective must contain 1..%d bytes", MaxObjectiveBytes)
		}
		if !request.Present || !current.Visible() {
			if mut.ExpectedRevision != 0 {
				return GoalState{}, fmt.Errorf("%w: have=%d want=%d", ErrRevisionConflict, current.Revision, mut.ExpectedRevision)
			}
			var raw [16]byte
			id := fmt.Sprintf("goal-fallback-%x", now.UnixNano())
			if _, err := rand.Read(raw[:]); err == nil {
				id = "goal-" + hex.EncodeToString(raw[:])
			}
			return GoalState{
				ID: id, Objective: obj, Status: GoalActive, Revision: max(uint64(1), current.Revision+1),
				CreatedAt: now, UpdatedAt: now, ActiveSince: &now, LastMutationID: mut.MutationID,
			}, nil
		}
		if err := validateGoalRevision(current, mut); err != nil {
			return GoalState{}, err
		}
		return advance(GoalActive, obj, ""), nil
	case agentschema.GoalPause, agentschema.GoalResume, agentschema.GoalComplete, agentschema.GoalBlock, agentschema.GoalClear:
		if mut.Kind == agentschema.GoalResume && current.Status != GoalPaused && current.Status != GoalBlocked {
			return GoalState{}, fmt.Errorf("Goal cannot resume from status %q", current.Status)
		}
		if (mut.Kind == agentschema.GoalComplete || mut.Kind == agentschema.GoalBlock) && current.Status != GoalActive {
			return GoalState{}, ErrNotActive
		}
		if err := validateGoalRevision(current, mut); err != nil {
			return GoalState{}, err
		}
		switch mut.Kind {
		case agentschema.GoalPause:
			if current.Status != GoalActive {
				return GoalState{}, fmt.Errorf("Goal cannot transition from %q to %q", current.Status, GoalPaused)
			}
			return advance(GoalPaused, current.Objective, current.Report), nil
		case agentschema.GoalResume:
			return advance(GoalActive, current.Objective, ""), nil
		case agentschema.GoalComplete:
			return advance(GoalCompleted, current.Objective, strings.TrimSpace(mut.Report)), nil
		case agentschema.GoalBlock:
			return advance(GoalBlocked, current.Objective, strings.TrimSpace(mut.Report)), nil
		default:
			return advance(GoalCleared, "", ""), nil
		}
	default:
		return GoalState{}, fmt.Errorf("unsupported Goal mutation %q", mut.Kind)
	}
}

func validateGoalRevision(current GoalState, mutation agentschema.GoalMutation) error {
	if !current.Visible() {
		return ErrNotFound
	}
	if mutation.ExpectedID != "" && mutation.ExpectedID != current.ID {
		return fmt.Errorf("%w: Goal identity changed", ErrRevisionConflict)
	}
	if mutation.ExpectedRevision == 0 || mutation.ExpectedRevision != current.Revision {
		return fmt.Errorf("%w: have=%d want=%d", ErrRevisionConflict, current.Revision, mutation.ExpectedRevision)
	}
	return nil
}

func (*standardManager) Prepare(_ context.Context, request GoalPrepareRequest) (GoalPreparation, error) {
	if !request.Present || !request.State.Active() {
		return GoalPreparation{}, nil
	}
	content := fmt.Sprintf(
		"<active_goal id=\"%s\" revision=\"%d\">\n<objective>%s</objective>\n</active_goal>\n\n"+
			"Goal execution protocol:\n"+
			"- Keep working toward the entire objective; an intermediate milestone is never completion.\n"+
			"- Verify the result when the objective defines or implies verification.\n"+
			"- If meaningful progress genuinely requires user input or an external state change, explain the exact blocker in the final response.\n"+
			"- Goal status is evaluated by the runtime after each completed turn.",
		html.EscapeString(request.State.ID), request.State.Revision, html.EscapeString(request.State.Objective),
	)
	return GoalPreparation{Context: []agentschema.ContextFragment{{
		Source: "goal.standard", Purpose: "active objective", Resource: "session-goal",
		Revision: fmt.Sprintf("%d", request.State.Revision), Stability: agentschema.ContextTurn, Placement: agentschema.ContextFinalUserPrefix,
		Content: content, HardLimit: 128 << 10,
	}}, ReservedTokens: maxGoalEvaluationOutputTokens + agentmodel.EstimateTextTokens(goalEvaluationPrompt)}, nil
}

// goalEvaluationPrompt is static so the forked primary request preserves provider prefix-cache reuse.
const goalEvaluationPrompt = `[Goal evaluation request]
This is a one-turn, read-only evaluation side fork. Do not call tools. Evaluate the active goal from the preceding context against all work and evidence available in the conversation.

Return only one JSON object with this exact shape:
{"verdict":"continue|complete|blocked","reason":"concise explanation","next_instruction":"concise instruction"}

Evaluation rules:
- Use "complete" only when the entire active objective is achieved, including required or implied verification. A milestone, partial implementation, unverified claim, or plan is not completion.
- Use "blocked" only when no meaningful in-scope progress remains possible without user input or an external state change. Difficulty, uncertainty, or remaining work is not a blocker.
- Use "continue" in every other case. Set next_instruction to the most useful concrete action for the next autonomous turn.
- For complete or blocked, next_instruction must be an empty string.
- Write reason and next_instruction in the same language as the active objective. Do not include Markdown fences, commentary, or any text outside the JSON object.`

func (*standardManager) AfterRun(ctx context.Context, request GoalAfterRunRequest) (GoalAfterRunDecision, error) {
	if !request.Present || !request.State.Active() || request.Result.Status != agentschema.ResultCompleted {
		return GoalAfterRunDecision{}, nil
	}
	if request.ModelRequest == nil || request.Final == nil || request.Final.Role != agentschema.Assistant || len(request.Final.ToolCalls) != 0 {
		return GoalAfterRunDecision{}, errors.New("Goal evaluation requires the exact final model request and canonical assistant result")
	}
	fork := request.ModelRequest.Append(request.Final.Clone(), agentschema.UserMessage(goalEvaluationPrompt)).WithOptions(
		agentmodel.WithMaxTokens(maxGoalEvaluationOutputTokens),
	)
	if fork == nil {
		return GoalAfterRunDecision{}, errors.New("Goal evaluation model request is unavailable")
	}
	response, err := fork.Generate(ctx)
	var decision GoalAfterRunDecision
	if response != nil && response.ResponseMeta != nil {
		decision.FinishReason = response.ResponseMeta.FinishReason
		if response.ResponseMeta.Usage != nil {
			u := *response.ResponseMeta.Usage
			decision.Usage = &u
		}
	}
	if err != nil {
		return decision, err
	}
	if response == nil {
		return decision, errors.New("Goal evaluation returned no response")
	}
	if len(response.ToolCalls) != 0 {
		return decision, fmt.Errorf("Goal evaluation denied %d requested tool call(s)", len(response.ToolCalls))
	}
	verdict, reason, nextInstruction, err := decodeEvaluationPayload(response.Content)
	if err != nil {
		return decision, err
	}
	decision.Verdict, decision.Reason = verdict, reason
	if verdict == GoalVerdictContinue {
		decision.Input = agentschema.Input{Text: nextInstruction}
	}
	return decision, nil
}

func decodeEvaluationPayload(content string) (GoalVerdict, string, string, error) {
	content = strings.TrimSpace(strings.ToValidUTF8(content, "\uFFFD"))
	if content == "" || len(content) > maxGoalEvaluationBytes {
		return "", "", "", fmt.Errorf("Goal evaluation response must contain 1..%d bytes", maxGoalEvaluationBytes)
	}
	start := strings.IndexByte(content, '{')
	if start < 0 {
		return "", "", "", errors.New("Goal evaluation response contains no JSON object")
	}
	var payload struct {
		Verdict         string `json:"verdict"`
		Reason          string `json:"reason"`
		NextInstruction string `json:"next_instruction"`
	}
	if err := json.NewDecoder(strings.NewReader(content[start:])).Decode(&payload); err != nil {
		return "", "", "", fmt.Errorf("decode Goal evaluation response: %w", err)
	}
	var verdict GoalVerdict
	switch strings.ToLower(strings.TrimSpace(payload.Verdict)) {
	case "continue", "incomplete", "not_complete":
		verdict = GoalVerdictContinue
	case "complete", "completed":
		verdict = GoalVerdictComplete
	case "block", "blocked":
		verdict = GoalVerdictBlocked
	default:
		return "", "", "", errors.New("Goal evaluation response has an invalid verdict")
	}
	reason, nextInstruction := strings.TrimSpace(payload.Reason), strings.TrimSpace(payload.NextInstruction)
	if reason == "" || len(reason) > maxGoalEvaluationFieldBytes {
		return "", "", "", fmt.Errorf("Goal evaluation reason must contain 1..%d bytes", maxGoalEvaluationFieldBytes)
	}
	if verdict == GoalVerdictContinue {
		if nextInstruction == "" || len(nextInstruction) > maxGoalEvaluationFieldBytes {
			return "", "", "", fmt.Errorf("Goal continuation instruction must contain 1..%d bytes", maxGoalEvaluationFieldBytes)
		}
	} else {
		nextInstruction = ""
	}
	return verdict, reason, nextInstruction, nil
}
