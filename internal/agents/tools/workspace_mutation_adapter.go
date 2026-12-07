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

// WorkspaceChangeScope binds one product Run to tool mutation metadata so
// turn checkpoints and receipts share run/session identity.
type WorkspaceChangeScope struct {
	RunID          string
	SessionID      string
	ReviewThreadID string
}

func ContextWithWorkspaceChangeScope(ctx context.Context, scope WorkspaceChangeScope) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	scope.RunID = strings.TrimSpace(scope.RunID)
	scope.SessionID = strings.TrimSpace(scope.SessionID)
	scope.ReviewThreadID = strings.TrimSpace(scope.ReviewThreadID)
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

func (adapter *workspaceMutationAdapter) Identity() agentschema.CapabilityIdentity {
	if adapter == nil {
		return agentschema.CapabilityIdentity{}
	}
	digest := sha256.Sum256([]byte(adapter.workspace))
	return agentschema.CapabilityIdentity{
		Kind: "denova.workspace.mutation", Version: 1, ConfigHash: hex.EncodeToString(digest[:]),
	}
}

func newWorkspaceMutationAdapter(svc workspaceMutationService, metadataProviders ...WorkspaceMetadataProvider) (agenttools.MutationAdapter, error) {
	if svc == nil {
		return nil, fmt.Errorf("workspace fs service is nil")
	}
	workspace := strings.TrimSpace(svc.Workspace())
	if workspace == "" {
		return nil, fmt.Errorf("workspace fs service has no workspace identity")
	}
	if !filepath.IsAbs(workspace) {
		return nil, fmt.Errorf("workspace fs service path is not absolute: %s", workspace)
	}
	var provider WorkspaceMetadataProvider
	if len(metadataProviders) > 0 {
		provider = metadataProviders[0]
	}
	return &workspaceMutationAdapter{
		fs:        svc,
		workspace: filepath.Clean(workspace),
		metadata:  provider,
	}, nil
}

func (adapter *workspaceMutationAdapter) Edit(ctx context.Context, request agenttools.EditRequest) (agentschema.ToolResult, error) {
	if adapter == nil || adapter.fs == nil {
		return agentschema.ToolResult{}, fmt.Errorf("workspace mutation adapter is not configured")
	}
	switch request.Operation {
	case "", agenttools.EditOperationReplace:
		if len(request.Edits) == 0 {
			return agentschema.ToolResult{}, fmt.Errorf("edit replace requires at least one edits item")
		}
	case agenttools.EditOperationDelete:
		if len(request.Edits) != 0 {
			return agentschema.ToolResult{}, fmt.Errorf("normalized edit delete must not include edits")
		}
	default:
		return agentschema.ToolResult{}, fmt.Errorf("unsupported edit operation %q", request.Operation)
	}
	if request.Operation == agenttools.EditOperationDelete {
		res, deleteErr := adapter.fs.DeleteFile(ctx, workspacefs.DeleteFileRequest{
			Path:     request.Path,
			Metadata: workspaceChangeMetadata(ctx, adapter.metadata),
		})
		if deleteErr != nil {
			return agentschema.ToolResult{}, deleteErr
		}
		if request.IgnoredEditCount > 0 {
			return workspaceMutationToolResult(res, ignoredDeleteEditsWarning)
		}
		return workspaceMutationToolResult(res)
	}
	edits := make([]workspacefs.TextEdit, len(request.Edits))
	for i, edit := range request.Edits {
		edits[i] = workspacefs.TextEdit{
			OldString:  edit.OldString,
			NewString:  edit.NewString,
			ReplaceAll: edit.ReplaceAll,
		}
	}
	res, err := adapter.fs.ApplyEdits(ctx, workspacefs.ApplyEditsRequest{
		Path:     request.Path,
		Edits:    edits,
		Metadata: workspaceChangeMetadata(ctx, adapter.metadata),
	})
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	return workspaceMutationToolResult(res)
}

func (adapter *workspaceMutationAdapter) Write(ctx context.Context, request agenttools.WriteRequest) (agentschema.ToolResult, error) {
	if adapter == nil || adapter.fs == nil {
		return agentschema.ToolResult{}, fmt.Errorf("workspace mutation adapter is not configured")
	}
	res, err := adapter.fs.ReplaceFile(ctx, workspacefs.ReplaceFileRequest{
		Path:     request.Path,
		Content:  request.Content,
		Metadata: workspaceChangeMetadata(ctx, adapter.metadata),
	})
	if err != nil {
		if result, ok := workspaceWriteNoChangeToolResult(err); ok {
			return result, nil
		}
		return agentschema.ToolResult{}, err
	}
	return workspaceMutationToolResult(res)
}

type workspaceWriteNoChangeReceipt struct {
	Schema           string `json:"schema"`
	Status           string `json:"status"`
	Path             string `json:"path"`
	Message          string `json:"message"`
	WorkspaceMutated bool   `json:"workspace_mutated"`
}

func workspaceWriteNoChangeToolResult(err error) (agentschema.ToolResult, bool) {
	var fsErr *workspacefs.Error
	if !errors.As(err, &fsErr) || fsErr == nil || fsErr.Code != workspacefs.ErrorCodeNoChange {
		return agentschema.ToolResult{}, false
	}
	path, _ := fsErr.Details["path"].(string)
	receipt := workspaceWriteNoChangeReceipt{
		Schema:           "workspace_change.tool_noop.v1",
		Status:           "unchanged",
		Path:             path,
		Message:          "The file already matches the requested content. No write is needed; continue without retrying.",
		WorkspaceMutated: false,
	}
	data, marshalErr := json.Marshal(receipt)
	if marshalErr != nil {
		return agentschema.ToolResult{}, false
	}
	result := agentschema.TextToolResult(string(data))
	result.Details = json.RawMessage(data)
	return result, true
}

func workspaceChangeMetadata(ctx context.Context, provider WorkspaceMetadataProvider) workspacefs.Metadata {
	if provider != nil {
		return provider(ctx)
	}
	callID := agentexecution.ToolExecutionID(ctx, strings.TrimSpace(agentexecution.ToolCallID(ctx)))
	scope := WorkspaceChangeScopeFromContext(ctx)
	return workspacefs.Metadata{
		RunID:      scope.RunID,
		SessionID:  scope.SessionID,
		ToolCallID: callID,
	}
}

func workspaceMutationToolResult(res workspacefs.MutationResult, warnings ...string) (agentschema.ToolResult, error) {
	content, err := workspacefs.MarshalToolReceipt(res, warnings...)
	if err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("serialize workspace mutation receipt: %w", err)
	}
	result := agentschema.TextToolResult(content)
	result.Details = json.RawMessage(content)
	return result, nil
}

type workspaceChangeToolErrorReceipt struct {
	Schema           string         `json:"schema"`
	Status           string         `json:"status"`
	Tool             string         `json:"tool"`
	Code             string         `json:"code"`
	Message          string         `json:"message"`
	Details          map[string]any `json:"details,omitempty"`
	Retryable        bool           `json:"retryable"`
	WorkspaceMutated bool           `json:"workspace_mutated"`
}

// FormatWorkspaceChangeError converts structured workspacefs failures into the
// stable tool error protocol used by Agent middleware.
func FormatWorkspaceChangeError(toolName string, err error) (string, bool) {
	var fsErr *workspacefs.Error
	if !errors.As(err, &fsErr) || fsErr == nil {
		return "", false
	}
	msg := fsErr.Message
	if fsErr.Code == workspacefs.ErrorCodeRevisionConflict {
		msg = "Workspace file changed during the tool call; retry the operation."
	}
	var publicDetails map[string]any
	if len(fsErr.Details) > 0 {
		publicDetails = make(map[string]any, len(fsErr.Details))
		for k, v := range fsErr.Details {
			if strings.Contains(strings.ToLower(k), "revision") {
				continue
			}
			publicDetails[k] = v
		}
		if len(publicDetails) == 0 {
			publicDetails = nil
		}
	}
	mutated, _ := fsErr.Details["workspace_mutated"].(bool)
	retryable := fsErr.Code == workspacefs.ErrorCodeInvalidEdit ||
		fsErr.Code == workspacefs.ErrorCodeRevisionConflict ||
		fsErr.Code == workspacefs.ErrorCodeNotFound ||
		fsErr.Code == workspacefs.ErrorCodeConflict
	data, marshalErr := json.Marshal(workspaceChangeToolErrorReceipt{
		Schema:           "workspace_change.tool_error.v1",
		Status:           "rejected",
		Tool:             normalizeToolName(toolName),
		Code:             fsErr.Code,
		Message:          msg,
		Details:          publicDetails,
		Retryable:        retryable,
		WorkspaceMutated: mutated,
	})
	if marshalErr != nil {
		return "", false
	}
	return "[tool error]\n" + string(data), true
}
