package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"denova/internal/agents/conversation"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
)

var (
	ErrAskNotFound = errors.New("external runtime question was not found")
	ErrAskConflict = errors.New("external runtime question has already been resolved differently")
)

// Interactions holds live wakeups only; pending questions and saved answers
// are derived exclusively from the canonical Product Session journal.
type Interactions struct {
	mu      sync.Mutex
	waiters map[string]map[chan struct{}]struct{}
}

func QuestionRequest(executionID string, arguments json.RawMessage) (agentinteraction.InteractionRequest, error) {
	return externaljournal.QuestionRequest(executionID, arguments)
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
			saved, err := readAskResult(state, *tool.Finished)
			if err != nil {
				return session.ExternalTransaction{}, err
			}
			if !reflect.DeepEqual(saved, candidate) {
				return session.ExternalTransaction{}, ErrAskConflict
			}
			result = saved
			return session.ExternalTransaction{}, nil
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
	var start externaljournal.StartedTool
	if err := readRecordData(state, startedLoc, &start); err != nil {
		return conversation.HostAskResolution{}, nil, err
	}
	req, err := QuestionRequest(execID, start.Arguments)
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
	var finished externaljournal.FinishedTool
	if err := readRecordData(state, loc, &finished); err != nil {
		return conversation.HostAskResolution{}, err
	}
	var result conversation.HostAskResolution
	if err := json.Unmarshal([]byte(finished.Result), &result); err != nil {
		return conversation.HostAskResolution{}, err
	}
	if result.Schema != "ask.result.v1" || (result.Status != session.AskAnswered && result.Status != session.AskCancelled) {
		return conversation.HostAskResolution{}, errors.New("invalid saved question result")
	}
	return result, nil
}

func askWaitKey(projectID, incarnation, operationID, executionID string) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s", projectID, incarnation, operationID, executionID)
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
