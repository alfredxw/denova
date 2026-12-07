package external

import (
	"context"
	"encoding/json"
	"strings"

	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
)

// hostToolResultUnknown records uncertainty for interrupted host mutations
// whose completion was not persisted in the canonical session journal before
// crash or cancellation, consistent with nativeResultUnknown.
const hostToolResultUnknown = "Tool execution was interrupted before its outcome could be confirmed. Its effects are unknown; inspect the current state before retrying."

// Reconcile resolves abandoned tool calls without replaying any tool so
// interrupted sessions never lock up. Call after Recover, under product
// admission, before preparing new history.
func Reconcile(ctx context.Context, sess *session.Session, workspace, stateRoot string) error {
	_, _ = workspace, stateRoot
	type pending struct {
		operation string
		revision  uint64
		started   externaljournal.StartedTool
	}
	var calls []pending
	var revision uint64
	var incarnation string
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		revision, incarnation = state.Config.Revision, state.Incarnation
		for _, operation := range state.Projection.Operations {
			if operation.Status != externaljournal.Interrupted {
				continue
			}
			for _, tool := range operation.Tools {
				if tool.Finished != nil || tool.Name == "ask" {
					continue
				}
				record, err := state.Read(tool.Started)
				if err != nil {
					return err
				}
				var started externaljournal.StartedTool
				if err := json.Unmarshal(record.Data, &started); err != nil {
					return err
				}
				calls = append(calls, pending{operation.ID, operation.ConfigRevision, started})
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, call := range calls {
		finished := externaljournal.FinishedTool{ExecutionID: call.started.ExecutionID}
		switch call.started.Recovery {
		case externaljournal.ReadOnly:
			finished.Result = "The previous read was interrupted before its result was saved. Request a fresh read if this information is still needed."
		case externaljournal.ReceiptVerifiable:
			finished.Result = hostToolResultUnknown
		case externaljournal.NonReplayable:
			if strings.HasPrefix(call.started.Tool, "native/") {
				finished.Result = nativeResultUnknown
			} else {
				finished.Result = hostToolResultUnknown
			}
		}
		record, err := externaljournal.NewRecord(externaljournal.ToolFinished, call.operation, call.revision, finished)
		if err != nil {
			return err
		}
		if err := sess.UpdateExternal(ctx, revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
			if state.Incarnation != incarnation {
				return session.ExternalTransaction{}, session.ErrContextRevisionConflict
			}
			operation := state.Projection.Operations[call.operation]
			if operation == nil || operation.Status != externaljournal.Interrupted {
				return session.ExternalTransaction{}, session.ErrContextRevisionConflict
			}
			tool, found := operation.Tools[call.started.ExecutionID]
			if !found {
				return session.ExternalTransaction{}, session.ErrContextRevisionConflict
			}
			if tool.Finished != nil {
				return session.ExternalTransaction{}, nil
			}
			return session.ExternalTransaction{Records: []externaljournal.Record{record}}, nil
		}); err != nil {
			return err
		}
	}
	return nil
}
