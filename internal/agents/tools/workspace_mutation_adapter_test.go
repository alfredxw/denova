package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"denova/internal/book/versions"
	workspacefs "denova/internal/workspace/fs"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
)

type recordingWorkspaceFSService struct {
	workspace      string
	applyCalls     int
	replaceCalls   int
	deleteCalls    int
	applyRequest   workspacefs.ApplyEditsRequest
	replaceRequest workspacefs.ReplaceFileRequest
	deleteRequest  workspacefs.DeleteFileRequest
	result         workspacefs.MutationResult
	err            error
}

func (service *recordingWorkspaceFSService) Workspace() string { return service.workspace }

func (service *recordingWorkspaceFSService) ApplyEdits(_ context.Context, request workspacefs.ApplyEditsRequest) (workspacefs.MutationResult, error) {
	service.applyCalls++
	service.applyRequest = request
	return service.result, service.err
}

func (service *recordingWorkspaceFSService) ReplaceFile(_ context.Context, request workspacefs.ReplaceFileRequest) (workspacefs.MutationResult, error) {
	service.replaceCalls++
	service.replaceRequest = request
	return service.result, service.err
}

func (service *recordingWorkspaceFSService) DeleteFile(_ context.Context, request workspacefs.DeleteFileRequest) (workspacefs.MutationResult, error) {
	service.deleteCalls++
	service.deleteRequest = request
	return service.result, service.err
}

func TestWorkspaceMutationAdapterMapsAtomicEditBatchAndReturnsPerEditReceipt(t *testing.T) {
	service := &recordingWorkspaceFSService{
		workspace: t.TempDir(),
		result: workspacefs.MutationResult{
			ID: "change-1", RunID: "run-1",
			Path: "chapters/ch01.md", BaseRevision: "sha256:before", Revision: "sha256:after",
			BeforeExists: true, AfterExists: true,
			Edits: []workspacefs.AppliedEdit{
				{ID: "edit-1", Replacements: 2},
				{ID: "edit-2", Replacements: 1},
			},
		},
	}
	adapter, err := newWorkspaceMutationAdapter(service, func(context.Context) workspacefs.Metadata {
		return workspacefs.Metadata{RunID: "run-1", SessionID: "session-1", ToolCallID: "call-1"}
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := adapter.Edit(context.Background(), agenttools.EditRequest{
		Path: "chapters/ch01.md",
		Edits: []agenttools.EditReplacement{
			{OldString: "old", NewString: "new", ReplaceAll: true},
			{OldString: "ending", NewString: "finale"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if service.applyCalls != 1 || len(service.applyRequest.Edits) != 2 ||
		service.applyRequest.Edits[0].OldString != "old" || service.applyRequest.Edits[0].NewString != "new" || !service.applyRequest.Edits[0].ReplaceAll ||
		service.applyRequest.Edits[1].OldString != "ending" || service.applyRequest.Edits[1].NewString != "finale" || service.applyRequest.Edits[1].ReplaceAll {
		t.Fatalf("atomic edit batch was not preserved: %#v", service.applyRequest.Edits)
	}
	if service.applyRequest.BaseRevision != "" || service.applyRequest.Metadata.RunID != "run-1" {
		t.Fatalf("unexpected request = %#v", service.applyRequest)
	}
	receipt, ok := workspacefs.ParseToolReceipt("edit", result.ModelContent)
	if !ok || len(receipt.Edits) != 2 || receipt.Edits[0].ID != "edit-1" || receipt.Edits[0].Replacements != 2 ||
		receipt.Edits[1].ID != "edit-2" || receipt.Edits[1].Replacements != 1 || len(result.ModelContent) > 4096 {
		t.Fatalf("receipt = %s", result.ModelContent)
	}
}

func TestWorkspaceEditUsesCurrentContentAfterEarlierExternalChange(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "ideas.md")
	if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("unrelated\nmanual update"), 0o644); err != nil {
		t.Fatal(err)
	}
	service, err := workspacefs.ForWorkspace(workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = workspacefs.ForgetWorkspace(workspace) })
	adapter, err := newWorkspaceMutationAdapter(service)
	if err != nil {
		t.Fatal(err)
	}
	definition, err := agenttools.Edit(adapter)
	if err != nil {
		t.Fatal(err)
	}
	result, err := definition.Tool.Run(context.Background(), `{"path":"ideas.md","edits":[{"old_string":"unrelated","new_string":"context"},{"old_string":"manual update","new_string":"agent update"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	receipt, ok := workspacefs.ParseToolReceipt("edit", result.ModelContent)
	if !ok || receipt.FileStats == nil {
		t.Fatalf("edit result has no file stats: %s", result.ModelContent)
	}
	if got := *receipt.FileStats; got.Bytes != 20 || got.Characters != 20 ||
		got.NonWhitespaceCharacters != 18 || got.Lines != 2 {
		t.Fatalf("edit file stats = %#v", got)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "context\nagent update" {
		t.Fatalf("edit did not preserve unrelated current content: %q", content)
	}
}

func TestWorkspaceEditDeleteEmitsWarningAndReceipt(t *testing.T) {
	service := &recordingWorkspaceFSService{
		workspace: t.TempDir(),
		result: workspacefs.MutationResult{
			ID: "delete-1", RunID: "run-delete",
			Path: "chapters/obsolete.md", BaseRevision: "sha256:before", Revision: "missing",
			BeforeExists: true, AfterExists: false,
		},
	}
	adapter, err := newWorkspaceMutationAdapter(service, func(context.Context) workspacefs.Metadata {
		return workspacefs.Metadata{RunID: "run-delete"}
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := adapter.Edit(context.Background(), agenttools.EditRequest{
		Path: "chapters/obsolete.md", Operation: agenttools.EditOperationDelete, IgnoredEditCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if service.deleteCalls != 1 || service.applyCalls != 0 ||
		service.deleteRequest.Path != "chapters/obsolete.md" || service.deleteRequest.Metadata.RunID != "run-delete" {
		t.Fatalf("delete request = %#v service=%#v", service.deleteRequest, service)
	}
	receipt, ok := workspacefs.ParseToolReceipt("edit", result.ModelContent)
	if !ok || receipt.ChangeSetID != "delete-1" || receipt.Path != "chapters/obsolete.md" || receipt.Revision != "missing" ||
		len(receipt.Warnings) != 1 || receipt.Warnings[0] != ignoredDeleteEditsWarning ||
		!strings.Contains(result.ModelContent, `"status":"applied"`) {
		t.Fatalf("delete receipt = %s", result.ModelContent)
	}
	projected := workspacefs.ToolReceiptForModel("edit", result.ModelContent)
	projectedReceipt, ok := workspacefs.ParseToolReceipt("edit", projected)
	if !ok || len(projectedReceipt.Warnings) != 1 || projectedReceipt.Warnings[0] != ignoredDeleteEditsWarning {
		t.Fatalf("projected delete receipt = %s", projected)
	}
}

func TestWorkspaceEditDeleteAppearsInTurnCheckpointAndUndoRestoresFile(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	path := filepath.Join(workspace, "obsolete.md")
	if err := os.WriteFile(path, []byte("remove me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	versionSvc := versions.NewService(workspace, filepath.Join(t.TempDir(), "repository"))
	handle, err := versionSvc.BeginTurnCheckpoint(ctx, "run-delete", "session-1")
	if err != nil {
		t.Fatal(err)
	}
	service, err := workspacefs.ForWorkspace(workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = workspacefs.ForgetWorkspace(workspace) })
	adapter, err := newWorkspaceMutationAdapter(service)
	if err != nil {
		t.Fatal(err)
	}
	definition, err := agenttools.Edit(adapter)
	if err != nil {
		t.Fatal(err)
	}
	result, err := definition.Tool.Run(ctx, `{"path":"obsolete.md","operation":"delete","edits":[{"old_string":"ignored","new_string":"replacement"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("deleted file remains visible: %v", statErr)
	}
	receipt, ok := workspacefs.ParseToolReceipt("edit", result.ModelContent)
	if !ok || len(receipt.Warnings) != 1 || receipt.Warnings[0] != ignoredDeleteEditsWarning {
		t.Fatalf("delete result has no receipt: %s", result.ModelContent)
	}
	entry, err := versionSvc.FinishTurnCheckpoint(ctx, handle, []string{"obsolete.md"})
	if err != nil || entry == nil {
		t.Fatalf("finish checkpoint: entry=%#v err=%v", entry, err)
	}
	diff, err := versionSvc.Diff(entry.RunID, versions.VersionDiffOptions{Comparison: versions.VersionDiffComparisonParent})
	if err != nil || len(diff.Files) != 1 || diff.Files[0].Status != "deleted" || diff.Files[0].Original != "remove me\n" {
		t.Fatalf("delete turn diff = %#v err=%v", diff, err)
	}
	if _, err := versionSvc.UndoTurn(entry.RunID, nil, versions.VersionAutoSettings{}); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "remove me\n" {
		t.Fatalf("undo turn did not restore file: content=%q err=%v", content, err)
	}
}

func TestWorkspaceWriteReturnsCompleteUnicodeFileStats(t *testing.T) {
	workspace := t.TempDir()
	service, err := workspacefs.ForWorkspace(workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = workspacefs.ForgetWorkspace(workspace) })
	adapter, err := newWorkspaceMutationAdapter(service)
	if err != nil {
		t.Fatal(err)
	}
	definition, err := agenttools.Write(adapter)
	if err != nil {
		t.Fatal(err)
	}
	result, err := definition.Tool.Run(context.Background(), `{"path":"chapter.md","content":"第一行\nsecond line"}`)
	if err != nil {
		t.Fatal(err)
	}
	receipt, ok := workspacefs.ParseToolReceipt("write", result.ModelContent)
	if !ok || receipt.FileStats == nil {
		t.Fatalf("write result has no file stats: %s", result.ModelContent)
	}
	if got := *receipt.FileStats; got.Bytes != 21 || got.Characters != 15 ||
		got.NonWhitespaceCharacters != 13 || got.Lines != 2 {
		t.Fatalf("write file stats = %#v", got)
	}
}

func TestWorkspaceWriteTreatsIdenticalContentAsSuccessfulNoOp(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "chapter.md")
	if err := os.WriteFile(path, []byte("unchanged chapter\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	service, err := workspacefs.ForWorkspace(workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = workspacefs.ForgetWorkspace(workspace) })
	adapter, err := newWorkspaceMutationAdapter(service)
	if err != nil {
		t.Fatal(err)
	}
	definition, err := agenttools.Write(adapter)
	if err != nil {
		t.Fatal(err)
	}
	result, err := definition.Tool.Run(context.Background(), `{"path":"chapter.md","content":"unchanged chapter\n"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		`"schema":"workspace_change.tool_noop.v1"`, `"status":"unchanged"`,
		`"path":"chapter.md"`, `"workspace_mutated":false`, "continue without retrying",
	} {
		if !strings.Contains(result.ModelContent, expected) {
			t.Fatalf("no-op receipt missing %q: %s", expected, result.ModelContent)
		}
	}
	if _, ok := workspacefs.ParseToolReceipt("write", result.ModelContent); ok {
		t.Fatalf("no-op write must not be projected as a workspace mutation: %s", result.ModelContent)
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "unchanged chapter\n" {
		t.Fatalf("no-op write changed the file: content=%q err=%v", content, err)
	}
}

func TestWorkspaceEditRejectsAmbiguousAndNoOpWithoutMutation(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "ideas.md")
	if err := os.WriteFile(path, []byte("same same"), 0o644); err != nil {
		t.Fatal(err)
	}
	service, err := workspacefs.ForWorkspace(workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = workspacefs.ForgetWorkspace(workspace) })
	adapter, err := newWorkspaceMutationAdapter(service)
	if err != nil {
		t.Fatal(err)
	}
	definition, err := agenttools.Edit(adapter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Tool.Run(context.Background(), `{"path":"ideas.md","edits":[{"old_string":"same","new_string":"new"}]}`); err == nil {
		t.Fatal("ambiguous edit succeeded")
	}
	_, validationErr := definition.Tool.Run(context.Background(), `{"path":"ideas.md","edits":[{"old_string":"same","new_string":"new"},{"old_string":"missing","new_string":"present"}]}`)
	message, ok := FormatWorkspaceChangeError("edit", validationErr)
	if validationErr == nil || !ok || !strings.Contains(message, `"issue_count":2`) ||
		!strings.Contains(message, `"edit_index":0`) || !strings.Contains(message, `"code":"not_unique"`) ||
		!strings.Contains(message, `"edit_index":1`) || !strings.Contains(message, `"code":"not_found"`) ||
		!strings.Contains(message, `"workspace_mutated":false`) {
		t.Fatalf("batch validation error = %v, receipt = %s", validationErr, message)
	}
	if _, err := definition.Tool.Run(context.Background(), `{"path":"ideas.md","edits":[{"old_string":"same","new_string":"same"}]}`); err == nil {
		t.Fatal("no-op edit succeeded")
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "same same" {
		t.Fatalf("failed edit mutated file: %q err=%v", content, err)
	}
}

func TestWorkspaceChangeMetadataUsesNativeToolIdentity(t *testing.T) {
	ctx := agentexecution.ContextWithToolCall(context.Background(), "call-native", "edit")
	ctx = ContextWithWorkspaceChangeScope(ctx, WorkspaceChangeScope{RunID: "run-1", SessionID: "session-1"})
	metadata := workspaceChangeMetadata(ctx, nil)
	if metadata.ToolCallID != "call-native" || metadata.RunID != "run-1" || metadata.SessionID != "session-1" {
		t.Fatalf("metadata = %#v", metadata)
	}
}

func TestWorkspaceChangeErrorIsStructuredAndHidesRevisions(t *testing.T) {
	err := &workspacefs.Error{
		Code: workspacefs.ErrorCodeRevisionConflict, Message: "workspace file revision changed",
		Details: map[string]any{
			"path": "chapters/ch01.md", "expected_revision": "sha256:before",
			"actual_revision": "sha256:after", "workspace_mutated": false,
		},
	}
	message, ok := FormatWorkspaceChangeError("edit", err)
	if !ok || !strings.Contains(message, `"code":"revision_conflict"`) ||
		!strings.Contains(message, `"retryable":true`) ||
		strings.Contains(message, "expected_revision") || strings.Contains(message, "sha256:") {
		t.Fatalf("structured error = %s", message)
	}
}

func TestWorkspaceChangeReceiptTrustsOnlyNewMutationToolNames(t *testing.T) {
	content := `{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/workspace/book-a","change_group_id":"group-1","change_set_id":"change-1","path":"chapters/ch01.md","base_revision":"sha256:before","revision":"sha256:after","review_status":"pending","apply_state":"applied"}`
	for _, toolName := range []string{"read", "grep", "read_file", "write_file", "edit_file", "execute"} {
		if _, ok := workspacefs.ParseToolReceipt(toolName, content); ok {
			t.Fatalf("untrusted tool %q forged a workspace change receipt", toolName)
		}
	}
	for _, toolName := range []string{"write", "edit"} {
		receipt, ok := workspacefs.ParseToolReceipt(toolName, content)
		if !ok || receipt.ChangeSetID != "change-1" {
			t.Fatalf("receipt for %s = %#v ok=%t", toolName, receipt, ok)
		}
	}
}
