package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	workspacefs "denova/internal/workspace/fs"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
)

const ignoredDeleteEditsWarning = `Deletion succeeded. Ignored "edits" because operation="delete" takes precedence. Do not retry.`

type workspaceMutationService interface {
	Workspace() string
	ApplyEdits(context.Context, workspacefs.ApplyEditsRequest) (workspacefs.MutationResult, error)
	ReplaceFile(context.Context, workspacefs.ReplaceFileRequest) (workspacefs.MutationResult, error)
	DeleteFile(context.Context, workspacefs.DeleteFileRequest) (workspacefs.MutationResult, error)
}

type WorkspaceMetadataProvider func(context.Context) workspacefs.Metadata

type workspaceChangeScopeKey struct{}

// WorkspaceChangeScope binds one product Run to tool mutation metadata.
type WorkspaceChangeScope struct {
	RunID, SessionID, ReviewThreadID string
}

func ContextWithWorkspaceChangeScope(ctx context.Context, scope WorkspaceChangeScope) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	scope.RunID, scope.SessionID, scope.ReviewThreadID = strings.TrimSpace(scope.RunID), strings.TrimSpace(scope.SessionID), strings.TrimSpace(scope.ReviewThreadID)
	return context.WithValue(ctx, workspaceChangeScopeKey{}, scope)
}

func WorkspaceChangeScopeFromContext(ctx context.Context) WorkspaceChangeScope {
	if ctx == nil {
		return WorkspaceChangeScope{}
	}
	scope, _ := ctx.Value(workspaceChangeScopeKey{}).(WorkspaceChangeScope)
	return scope
}

type workspaceMutationAdapter struct {
	fs        workspaceMutationService
	workspace string
	metadata  WorkspaceMetadataProvider
}

func (a *workspaceMutationAdapter) Identity() agentschema.CapabilityIdentity {
	if a == nil {
		return agentschema.CapabilityIdentity{}
	}
	d := sha256.Sum256([]byte(a.workspace))
	return agentschema.CapabilityIdentity{Kind: "denova.workspace.mutation", Version: 1, ConfigHash: hex.EncodeToString(d[:])}
}

func newWorkspaceMutationAdapter(svc workspaceMutationService, providers ...WorkspaceMetadataProvider) (agenttools.MutationAdapter, error) {
	if svc == nil {
		return nil, errors.New("workspace fs service is nil")
	}
	ws := strings.TrimSpace(svc.Workspace())
	if ws == "" || !filepath.IsAbs(ws) {
		return nil, fmt.Errorf("workspace fs service path must be absolute: %q", ws)
	}
	var provider WorkspaceMetadataProvider
	if len(providers) > 0 {
		provider = providers[0]
	}
	return &workspaceMutationAdapter{svc, filepath.Clean(ws), provider}, nil
}

func (a *workspaceMutationAdapter) Edit(ctx context.Context, req agenttools.EditRequest) (agentschema.ToolResult, error) {
	if a == nil || a.fs == nil {
		return agentschema.ToolResult{}, errors.New("workspace mutation adapter is not configured")
	}
	switch req.Operation {
	case "", agenttools.EditOperationReplace:
		if len(req.Edits) == 0 {
			return agentschema.ToolResult{}, errors.New("edit replace requires at least one edits item")
		}
		edits := make([]workspacefs.TextEdit, len(req.Edits))
		for i, e := range req.Edits {
			edits[i] = workspacefs.TextEdit{OldString: e.OldString, NewString: e.NewString, ReplaceAll: e.ReplaceAll}
		}
		res, err := a.fs.ApplyEdits(ctx, workspacefs.ApplyEditsRequest{Path: req.Path, Edits: edits, Metadata: workspaceChangeMetadata(ctx, a.metadata)})
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		return workspaceMutationToolResult(res)
	case agenttools.EditOperationDelete:
		if len(req.Edits) != 0 {
			return agentschema.ToolResult{}, errors.New("normalized edit delete must not include edits")
		}
		res, err := a.fs.DeleteFile(ctx, workspacefs.DeleteFileRequest{Path: req.Path, Metadata: workspaceChangeMetadata(ctx, a.metadata)})
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		if req.IgnoredEditCount > 0 {
			return workspaceMutationToolResult(res, ignoredDeleteEditsWarning)
		}
		return workspaceMutationToolResult(res)
	default:
		return agentschema.ToolResult{}, fmt.Errorf("unsupported edit operation %q", req.Operation)
	}
}

func (a *workspaceMutationAdapter) Write(ctx context.Context, req agenttools.WriteRequest) (agentschema.ToolResult, error) {
	if a == nil || a.fs == nil {
		return agentschema.ToolResult{}, errors.New("workspace mutation adapter is not configured")
	}
	res, err := a.fs.ReplaceFile(ctx, workspacefs.ReplaceFileRequest{Path: req.Path, Content: req.Content, Metadata: workspaceChangeMetadata(ctx, a.metadata)})
	if err != nil {
		var fsErr *workspacefs.Error
		if errors.As(err, &fsErr) && fsErr != nil && fsErr.Code == workspacefs.ErrorCodeNoChange {
			path, _ := fsErr.Details["path"].(string)
			if data, mErr := json.Marshal(map[string]any{
				"schema": "workspace_change.tool_noop.v1", "status": "unchanged", "path": path,
				"message": "The file already matches the requested content. No write is needed; continue without retrying.", "workspace_mutated": false,
			}); mErr == nil {
				out := agentschema.TextToolResult(string(data))
				out.Details = data
				return out, nil
			}
		}
		return agentschema.ToolResult{}, err
	}
	return workspaceMutationToolResult(res)
}

func workspaceChangeMetadata(ctx context.Context, provider WorkspaceMetadataProvider) workspacefs.Metadata {
	if provider != nil {
		return provider(ctx)
	}
	scope := WorkspaceChangeScopeFromContext(ctx)
	return workspacefs.Metadata{
		RunID: scope.RunID, SessionID: scope.SessionID,
		ToolCallID: agentexecution.ToolExecutionID(ctx, strings.TrimSpace(agentexecution.ToolCallID(ctx))),
	}
}

func workspaceMutationToolResult(res workspacefs.MutationResult, warnings ...string) (agentschema.ToolResult, error) {
	content, err := workspacefs.MarshalToolReceipt(res, warnings...)
	if err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("serialize workspace mutation receipt: %w", err)
	}
	out := agentschema.TextToolResult(content)
	out.Details = json.RawMessage(content)
	return out, nil
}

// FormatWorkspaceChangeError converts structured workspacefs failures into the stable tool error protocol.
func FormatWorkspaceChangeError(toolName string, err error) (string, bool) {
	var fsErr *workspacefs.Error
	if !errors.As(err, &fsErr) || fsErr == nil {
		return "", false
	}
	msg := fsErr.Message
	if fsErr.Code == workspacefs.ErrorCodeRevisionConflict {
		msg = "Workspace file changed during the tool call; retry the operation."
	}
	var details map[string]any
	for k, v := range fsErr.Details {
		if !strings.Contains(strings.ToLower(k), "revision") {
			if details == nil {
				details = make(map[string]any, len(fsErr.Details))
			}
			details[k] = v
		}
	}
	mutated, _ := fsErr.Details["workspace_mutated"].(bool)
	retryable := fsErr.Code == workspacefs.ErrorCodeInvalidEdit || fsErr.Code == workspacefs.ErrorCodeRevisionConflict ||
		fsErr.Code == workspacefs.ErrorCodeNotFound || fsErr.Code == workspacefs.ErrorCodeConflict
	payload := map[string]any{
		"schema": "workspace_change.tool_error.v1", "status": "rejected", "tool": normalizeToolName(toolName),
		"code": fsErr.Code, "message": msg, "retryable": retryable, "workspace_mutated": mutated,
	}
	if details != nil {
		payload["details"] = details
	}
	data, mErr := json.Marshal(payload)
	if mErr != nil {
		return "", false
	}
	return "[tool error]\n" + string(data), true
}
