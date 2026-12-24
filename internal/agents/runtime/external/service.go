package external

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/conversation"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolruntime"
	"denova/internal/book"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
)

const hostToolResultUnknown = "Tool execution was interrupted before its outcome could be confirmed. Its effects are unknown; inspect the current state before retrying."

var (
	ErrAskNotFound = errors.New("external runtime question was not found")
	ErrAskConflict = errors.New("external runtime question has already been resolved differently")
)

// Service owns live external operations and question wakeups. Acceptance,
// idempotency, outcomes, and recovery live in the canonical Product Session.
type Service struct {
	Interactions Interactions
	mu           sync.Mutex
	active       map[string]*Operation
}

// StartRequest carries an admitted external operation bound to a Session cursor.
type StartRequest struct {
	ProjectID, AttachmentRoot string
	Session                   *session.Session
	CommandID, InputCommandID string
	GuidanceCount             int
	Fingerprint               string
	Revision                  uint64
	PreparedCursor            conversationjournal.Cursor
	SourceBoundary            string
	AfterCommit               func(context.Context, *RuntimeSession) error
	PrepareGuidance           func(context.Context, agentchat.ChatRequest) (StartRequest, error)
	ObservePlan               func(context.Context, agentrun.Event) error
	ContinuesOperationID      string
	Adapter                   Adapter
	Runtime                   *Runtime
	Input                     Input
	LoadHistory               func(context.Context) ([]Message, error)
	Message                   agentschema.Message
	Metadata                  session.MessageMetadata
	Definitions               []sdktool.ToolDefinition
	ToolPolicy                toolruntime.OrchestratorConfig
	ReviewThreadID            string
	Emit                      func(agentrun.Event)
	InputCommitEffect         agentrun.InputCommitEffect
	BookService               *book.Service
	OnMutationsVerified       func(context.Context, []agenttool.Mutation, agenttool.Verification)
	Checkpoint                *externaljournal.Checkpoint
	ProviderInputMaxBytes     int
	Locale                    string
	PriorMutations            []agenttool.Mutation
}

func (service *Service) Start(ctx context.Context, request StartRequest) (*Operation, error) {
	if request.Session == nil || (request.Adapter == nil && request.Runtime == nil) || strings.TrimSpace(request.ProjectID) == "" || request.Revision == 0 || request.Fingerprint == "" {
		return nil, errors.New("external operation requires a prepared Project Session and adapter")
	}
	if err := agentrun.ValidateCommandID(request.CommandID); err != nil {
		return nil, err
	}
	if request.Message.Role != agentschema.User || request.Metadata.MessageID == "" {
		return nil, errors.New("external operation requires its canonical user message")
	}
	definitions, wire, err := prepareTools(ctx, request.Definitions)
	if err != nil {
		return nil, err
	}
	request.Input.Tools = wire
	op := &Operation{
		service: service, request: request, definitions: definitions,
		id: "external-" + rand.Text(), mutations: append([]agenttool.Mutation(nil), request.PriorMutations...),
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if err = request.Session.UpdateExternal(ctx, request.Revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
		op.incarnation = state.Incarnation
		for _, existing := range state.Projection.Operations {
			if existing.CommandID != request.CommandID {
				continue
			}
			if existing.Fingerprint != request.Fingerprint {
				return session.ExternalTransaction{}, agentrun.ErrInvalidCommand
			}
			op.id, op.replayed, op.request.GuidanceCount = existing.ID, true, existing.GuidanceCount
			return session.ExternalTransaction{}, nil
		}
		if request.PreparedCursor != state.Cursor {
			return session.ExternalTransaction{}, session.ErrContextRevisionConflict
		}
		if !reflect.DeepEqual(state.Config.Engine(), request.Input.Selection) {
			return session.ExternalTransaction{}, conversationconfig.ErrRevisionConflict
		}
		rec, err := externaljournal.NewRecord(externaljournal.OperationAccepted, op.id, request.Revision, externaljournal.Accepted{
			CommandID: request.CommandID, Fingerprint: request.Fingerprint, Runtime: request.Input.Selection,
			InputCommandID: request.InputCommandID, GuidanceCount: request.GuidanceCount,
			InputMessageID: request.Metadata.MessageID, ContinuesOperationID: request.ContinuesOperationID,
		})
		return session.ExternalTransaction{Records: []externaljournal.Record{rec}, Message: &request.Message, Metadata: request.Metadata}, err
	}); err != nil {
		return nil, fmt.Errorf("accept external operation: %w", err)
	}
	key := op.key()
	if active := service.active[key]; active != nil {
		return active, nil
	}
	if err := request.Session.ReadExternal(ctx, func(state session.ExternalState) error {
		accepted := state.Projection.Operations[op.id]
		if accepted == nil {
			return errors.New("external acceptance disappeared")
		}
		op.receipt = agentrun.CommandReceipt{CommandID: agentrun.CommandID(request.CommandID), OperationID: agentrun.OperationID(op.id), Cursor: agentrun.Cursor(accepted.Accepted.Cursor)}
		return nil
	}); err != nil {
		return nil, err
	}
	if !op.replayed {
		if service.active == nil {
			service.active = map[string]*Operation{}
		}
		service.active[key] = op
	}
	return op, nil
}

// Recover closes abandoned attempts without replaying tools; live handles stay active.
func (service *Service) Recover(ctx context.Context, projectID string, sess *session.Session) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	var revision uint64
	var needsRecovery bool
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		revision = state.Config.Revision
		for _, op := range state.Projection.Operations {
			if op.Status == externaljournal.Running && service.active[projectID+"\x00"+state.Incarnation+"\x00"+op.ID] == nil {
				needsRecovery = true
			}
		}
		return nil
	}); err != nil || !needsRecovery {
		return err
	}
	return sess.UpdateExternal(ctx, revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
		var records []externaljournal.Record
		for _, op := range state.Projection.Operations {
			if op.Status != externaljournal.Running || service.active[projectID+"\x00"+state.Incarnation+"\x00"+op.ID] != nil {
				continue
			}
			rec, err := externaljournal.NewRecord(externaljournal.OperationClosed, op.ID, op.ConfigRevision, externaljournal.Closed{Status: externaljournal.Interrupted, ErrorCode: "agentRuntime.interrupted"})
			if err != nil {
				return session.ExternalTransaction{}, err
			}
			records = append(records, rec)
		}
		return session.ExternalTransaction{Records: records}, nil
	})
}

// OpenInteractions recovers abandoned attempts and returns unfinished tool calls and pending asks.
func (service *Service) OpenInteractions(ctx context.Context, projectID string, sess *session.Session) ([]agentinteraction.InteractionRequest, []agentrun.OpenToolCall, error) {
	if sess == nil {
		return nil, nil, nil
	}
	isExternal := false
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		isExternal = state.Config.Engine().Kind != config.RuntimeNative
		return nil
	}); err != nil || !isExternal {
		return nil, nil, err
	}
	if err := service.Recover(ctx, projectID, sess); err != nil {
		return nil, nil, err
	}
	var pending []agentinteraction.InteractionRequest
	var open []agentrun.OpenToolCall
	err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		for _, op := range state.Projection.Operations {
			for execID, tool := range op.Tools {
				if tool.Finished != nil {
					continue
				}
				open = append(open, agentrun.OpenToolCall{CallID: execID, Name: tool.Name, OperationID: agentrun.OperationID(op.ID)})
				if tool.Name != "ask" {
					continue
				}
				started, err := readRecord[externaljournal.StartedTool](state, tool.Started)
				if err != nil {
					return err
				}
				q, err := externaljournal.QuestionRequest(execID, started.Arguments)
				if err != nil {
					return err
				}
				pending = append(pending, q)
			}
		}
		return nil
	})
	return pending, open, err
}

// ResolveAsk routes a user question response to its owning journal lane.
func (service *Service) ResolveAsk(ctx context.Context, projectID string, sess *session.Session, askID, status string, answers []conversation.HostAskAnswer, reason string) (conversation.HostAskResolution, bool, error) {
	var cancel *string
	switch status {
	case session.AskAnswered:
	case session.AskCancelled:
		cancel = &reason
	default:
		return conversation.HostAskResolution{}, true, errors.New("invalid question resolution status")
	}
	res, err := service.Interactions.Resolve(ctx, projectID, sess, askID, answers, cancel)
	if errors.Is(err, ErrAskNotFound) {
		return conversation.HostAskResolution{}, false, nil
	}
	return res, true, err
}

// SettleAborted closes abandoned runs, cancels pending questions, and reconciles open tools.
func (service *Service) SettleAborted(ctx context.Context, projectID string, sess *session.Session, workspace, stateRoot string) error {
	if err := service.Recover(ctx, projectID, sess); err != nil {
		return err
	}
	questions, err := sess.PendingExternalAsks(ctx)
	if err != nil {
		return err
	}
	for _, q := range questions {
		if _, _, err := service.ResolveAsk(ctx, projectID, sess, q.ID, session.AskCancelled, nil, agentrun.AbortReasonUserRequested); err != nil {
			return err
		}
	}
	return Reconcile(ctx, sess, workspace, stateRoot)
}

// Reconcile resolves abandoned non-ask tool calls without replaying side effects.
func Reconcile(ctx context.Context, sess *session.Session, workspace, stateRoot string) error {
	_, _ = workspace, stateRoot
	type item struct {
		execID string
		rec    externaljournal.Record
	}
	var revision uint64
	var incarnation string
	var items []item
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		revision, incarnation = state.Config.Revision, state.Incarnation
		for _, op := range state.Projection.Operations {
			if op.Status != externaljournal.Interrupted {
				continue
			}
			for _, tool := range op.Tools {
				if tool.Finished != nil || tool.Name == "ask" {
					continue
				}
				started, err := readRecord[externaljournal.StartedTool](state, tool.Started)
				if err != nil {
					return err
				}
				result := hostToolResultUnknown
				if started.Recovery == externaljournal.ReadOnly {
					result = "The previous read was interrupted before its result was saved. Request a fresh read if this information is still needed."
				} else if started.Recovery == externaljournal.NonReplayable && strings.HasPrefix(started.Tool, "native/") {
					result = nativeResultUnknown
				}
				rec, err := externaljournal.NewRecord(externaljournal.ToolFinished, op.ID, op.ConfigRevision, externaljournal.FinishedTool{ExecutionID: started.ExecutionID, Result: result})
				if err != nil {
					return err
				}
				items = append(items, item{started.ExecutionID, rec})
			}
		}
		return nil
	}); err != nil || len(items) == 0 {
		return err
	}
	return sess.UpdateExternal(ctx, revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
		var pending []externaljournal.Record
		for _, it := range items {
			op := state.Projection.Operations[it.rec.OperationID]
			if state.Incarnation != incarnation || op == nil || op.Status != externaljournal.Interrupted {
				return session.ExternalTransaction{}, session.ErrContextRevisionConflict
			}
			if tool, found := op.Tools[it.execID]; !found {
				return session.ExternalTransaction{}, session.ErrContextRevisionConflict
			} else if tool.Finished == nil {
				pending = append(pending, it.rec)
			}
		}
		return session.ExternalTransaction{Records: pending}, nil
	})
}

// Interactions holds live wakeups only; pending questions and saved answers
// are derived exclusively from the canonical Product Session journal.
type Interactions struct {
	mu      sync.Mutex
	waiters map[string]map[chan struct{}]struct{}
}

func (interactions *Interactions) Wait(ctx context.Context, projectID string, sess *session.Session, operationID, executionID string) (conversation.HostAskResolution, error) {
	if strings.TrimSpace(projectID) == "" || sess == nil {
		return conversation.HostAskResolution{}, errors.New("question requires a Project Session")
	}
	var incarnation string
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error { incarnation = state.Incarnation; return nil }); err != nil {
		return conversation.HostAskResolution{}, err
	}
	wake, release := interactions.subscribe(askWaitKey(projectID, incarnation, operationID, executionID))
	defer release()
	for {
		var result conversation.HostAskResolution
		resolved := false
		err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
			op := state.Projection.Operations[operationID]
			if state.Incarnation != incarnation || op == nil {
				return ErrAskNotFound
			}
			tool, exists := op.Tools[executionID]
			if !exists || tool.Name != "ask" {
				return ErrAskNotFound
			}
			if tool.Finished == nil {
				return nil
			}
			var err error
			result, err = readAskResult(state, *tool.Finished)
			resolved = err == nil
			return err
		})
		if err != nil || resolved {
			return result, err
		}
		select {
		case <-ctx.Done():
			return conversation.HostAskResolution{}, ctx.Err()
		case <-wake:
		}
	}
}

func (interactions *Interactions) Resolve(ctx context.Context, projectID string, sess *session.Session, askID string, answers []conversation.HostAskAnswer, cancelReason *string) (conversation.HostAskResolution, error) {
	execID, ok := strings.CutPrefix(askID, "ask-")
	if projectID == "" || sess == nil || !ok || execID == "" {
		return conversation.HostAskResolution{}, ErrAskNotFound
	}
	var revision uint64
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		op, _, err := findQuestion(state, execID)
		if err == nil {
			revision = op.ConfigRevision
		}
		return err
	}); err != nil {
		return conversation.HostAskResolution{}, err
	}
	var result conversation.HostAskResolution
	var wakeKey string
	err := sess.UpdateExternal(ctx, revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
		op, tool, err := findQuestion(state, execID)
		if err != nil {
			return session.ExternalTransaction{}, err
		}
		candidate, body, err := buildAskResolution(ctx, state, execID, tool.Started, answers, cancelReason)
		if err != nil {
			return session.ExternalTransaction{}, err
		}
		wakeKey = askWaitKey(projectID, state.Incarnation, op.ID, execID)
		if tool.Finished != nil {
			if saved, err := readAskResult(state, *tool.Finished); err != nil {
				return session.ExternalTransaction{}, err
			} else if !reflect.DeepEqual(saved, candidate) {
				return session.ExternalTransaction{}, ErrAskConflict
			} else {
				result = saved
				return session.ExternalTransaction{}, nil
			}
		}
		if op.Status != externaljournal.Running && op.Status != externaljournal.Interrupted {
			return session.ExternalTransaction{}, ErrAskConflict
		}
		if len(body) > 256<<10 {
			return session.ExternalTransaction{}, errors.New("question result exceeds 256 KiB")
		}
		rec, err := externaljournal.NewRecord(externaljournal.ToolFinished, op.ID, revision, externaljournal.FinishedTool{ExecutionID: execID, Success: true, Result: string(body)})
		result = candidate
		return session.ExternalTransaction{Records: []externaljournal.Record{rec}}, err
	})
	if err == nil && wakeKey != "" {
		interactions.notify(wakeKey)
	}
	return result, err
}

func buildAskResolution(ctx context.Context, state session.ExternalState, execID string, startedLoc externaljournal.Locator, answers []conversation.HostAskAnswer, cancelReason *string) (conversation.HostAskResolution, []byte, error) {
	start, err := readRecord[externaljournal.StartedTool](state, startedLoc)
	if err != nil {
		return conversation.HostAskResolution{}, nil, err
	}
	req, err := externaljournal.QuestionRequest(execID, start.Arguments)
	if err != nil {
		return conversation.HostAskResolution{}, nil, err
	}
	res, err := agentinteraction.StandardInteraction().Resolve(ctx, req, agentinteraction.InteractionResponse{
		Cancelled: cancelReason != nil, Answers: conversation.InteractionAnswers(answers),
	})
	if err != nil {
		return conversation.HostAskResolution{}, nil, err
	}
	reason := ""
	if cancelReason != nil {
		reason = *cancelReason
	}
	projected := conversation.ProjectAskResolution(req, res, reason)
	body, err := json.Marshal(projected)
	return projected, body, err
}

func findQuestion(state session.ExternalState, execID string) (*externaljournal.Operation, externaljournal.ToolState, error) {
	for _, op := range state.Projection.Operations {
		if tool, exists := op.Tools[execID]; exists && tool.Name == "ask" {
			return op, tool, nil
		}
	}
	return nil, externaljournal.ToolState{}, ErrAskNotFound
}

func readAskResult(state session.ExternalState, loc externaljournal.Locator) (conversation.HostAskResolution, error) {
	finished, err := readRecord[externaljournal.FinishedTool](state, loc)
	if err != nil {
		return conversation.HostAskResolution{}, err
	}
	result, err := DecodeJSON[conversation.HostAskResolution]([]byte(finished.Result))
	if err != nil {
		return conversation.HostAskResolution{}, err
	}
	if result.Schema != "ask.result.v1" || (result.Status != session.AskAnswered && result.Status != session.AskCancelled) {
		return conversation.HostAskResolution{}, errors.New("invalid saved question result")
	}
	return result, nil
}

func askWaitKey(projectID, incarnation, operationID, executionID string) string {
	return projectID + "\x00" + incarnation + "\x00" + operationID + "\x00" + executionID
}

func (interactions *Interactions) subscribe(key string) (<-chan struct{}, func()) {
	interactions.mu.Lock()
	defer interactions.mu.Unlock()
	if interactions.waiters == nil {
		interactions.waiters = map[string]map[chan struct{}]struct{}{}
	}
	if interactions.waiters[key] == nil {
		interactions.waiters[key] = map[chan struct{}]struct{}{}
	}
	wake := make(chan struct{})
	interactions.waiters[key][wake] = struct{}{}
	return wake, func() {
		interactions.mu.Lock()
		defer interactions.mu.Unlock()
		delete(interactions.waiters[key], wake)
		if len(interactions.waiters[key]) == 0 {
			delete(interactions.waiters, key)
		}
	}
}

func (interactions *Interactions) notify(key string) {
	interactions.mu.Lock()
	defer interactions.mu.Unlock()
	for wake := range interactions.waiters[key] {
		close(wake)
	}
	delete(interactions.waiters, key)
}
