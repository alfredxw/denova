package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"denova/config"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolruntime"
	producttools "denova/internal/agents/tools"
	workspacechange "denova/internal/workspace/change"

	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
)

// hostToolResultUnknown records uncertainty for interrupted host mutations
// that lack a verifiable receipt, consistent with nativeResultUnknown.
const hostToolResultUnknown = "Tool execution was interrupted before its outcome could be confirmed. Its effects are unknown; inspect the current state before retrying."

// Reconcile resolves abandoned tool calls without replaying any tool. Verified
// write/edit domain receipts are preserved; unconfirmed host mutations are
// recorded with hostToolResultUnknown so interrupted sessions never lock up.
// Call after Recover, under product admission, before preparing new history.
func Reconcile(ctx context.Context, sess *session.Session, workspace, stateRoot string) error {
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
			if call.started.Tool == "write" || call.started.Tool == "edit" {
				if strings.TrimSpace(workspace) == "" {
					continue
				}
				recovered, ok, err := reconcileWorkspaceWrite(ctx, workspace, stateRoot, sess.ID, call.operation, call.started)
				if err != nil {
					return err
				}
				if ok {
					finished = recovered
					break
				}
			}
			finished.Result = hostToolResultUnknown
		case externaljournal.NonReplayable:
			if strings.HasPrefix(call.started.Tool, "native/") {
				// The engine owns these external actions. Recovery records uncertainty
				// for the next model turn; it never replays or fabricates a domain receipt.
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

func reconcileWorkspaceWrite(ctx context.Context, workspace, stateRoot, sessionID, operationID string, started externaljournal.StartedTool) (externaljournal.FinishedTool, bool, error) {
	changes, err := workspacechange.ForWorkspaceAt(workspace, stateRoot)
	if err != nil {
		return externaljournal.FinishedTool{}, false, err
	}
	group, err := changes.GetGroup(ctx, operationID)
	if err != nil {
		var domainErr *workspacechange.Error
		if errors.As(err, &domainErr) && domainErr.Code == workspacechange.ErrorCodeNotFound {
			return externaljournal.FinishedTool{}, false, nil
		}
		return externaljournal.FinishedTool{}, false, err
	}
	var matches []workspacechange.ChangeSet
	for _, change := range group.ChangeSets {
		if change.ToolCallID == started.ExecutionID && change.RunID == operationID && change.SessionID == sessionID {
			matches = append(matches, change)
		}
	}
	// write/edit commit one change set per invocation. An ambiguous or
	// partial multi-action receipt cannot establish a completed tool.
	if len(matches) != 1 || matches[0].ApplyState != workspacechange.ApplyStateApplied {
		return externaljournal.FinishedTool{}, false, nil
	}
	finished, err := recoveredWrite(started, matches[0])
	if err != nil {
		return externaljournal.FinishedTool{}, false, err
	}
	return finished, true, nil
}

func recoveredWrite(started externaljournal.StartedTool, change workspacechange.ChangeSet) (externaljournal.FinishedTool, error) {
	body, err := workspacechange.MarshalToolReceipt(change)
	if err != nil {
		return externaljournal.FinishedTool{}, err
	}
	effect, present, err := toolruntime.AgentToolMutationEffect(agenttool.ExecutionRecord{
		ToolName: started.Tool, ExecutionID: started.ExecutionID, Status: "success", Target: change.Path,
		ChangeGroupID: change.GroupID, ReviewThreadID: change.ReviewThreadID, ChangeSetID: change.ID,
		BaseRevision: change.BaseRevision, Revision: change.Revision, ReviewStatus: change.ReviewStatus, ApplyState: change.ApplyState,
		MutationReceiptSchema: workspacechange.ToolResultSchema,
		Descriptor:            producttools.WorkspaceWriteDescriptor(sdktool.ToolSourceWrite, config.AgentToolWorkspaceWrite, sdktool.ToolRecoveryReconcilable),
	})
	if err != nil {
		return externaljournal.FinishedTool{}, err
	}
	if !present {
		return externaljournal.FinishedTool{}, fmt.Errorf("recovered %s receipt has no committed mutation", started.Tool)
	}
	receipt := &externaljournal.ToolReceipt{Details: json.RawMessage(body), Effects: []agentschema.Effect{effect}}
	return externaljournal.FinishedTool{ExecutionID: started.ExecutionID, Success: true, Result: workspacechange.ToolReceiptForModel(started.Tool, body), Receipt: receipt}, nil
}
