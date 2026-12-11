package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cloudwego/hertz/pkg/common/ut"

	agentchat "denova/internal/agents/chat"
	agentreview "denova/internal/agents/review"
	"denova/internal/book"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"
)

func TestUnifiedSnapshotsAndCommentsAPI(t *testing.T) {
	ctx := context.Background()
	application := newTestApplication(t)
	server := NewServer(application, "0")
	projectID := application.ProjectID()
	workspace := application.Workspace()

	if err := application.BookService().Create("chapters/ch01.md", "file", "第一段\n第二段"); err != nil {
		t.Fatalf("create chapter: %v", err)
	}
	fsSvc, err := application.WorkspaceFSService()
	if err != nil {
		t.Fatalf("fs service: %v", err)
	}
	versionSvc := book.NewVersionService(workspace, filepath.Join(fsSvc.StateRoot(), "versions", "repository"))
	handle, err := versionSvc.BeginTurnCheckpoint(ctx, "run-1", "default")
	if err != nil {
		t.Fatalf("begin turn checkpoint: %v", err)
	}
	_, baseRevision, err := fsSvc.ReadFile("chapters/ch01.md")
	if err != nil {
		t.Fatalf("read chapter revision: %v", err)
	}
	res, err := fsSvc.ApplyEdits(ctx, workspacefs.ApplyEditsRequest{
		Path:         "chapters/ch01.md",
		BaseRevision: baseRevision,
		Edits:        []workspacefs.TextEdit{{ID: "edit-1", OldString: "第二段", NewString: "Agent 第二段"}},
		Metadata:     workspacefs.Metadata{RunID: "run-1", SessionID: "default"},
	})
	if err != nil {
		t.Fatalf("apply edit: %v", err)
	}
	entry, err := versionSvc.FinishTurnCheckpoint(ctx, handle, []string{"chapters/ch01.md"})
	if err != nil || entry == nil {
		t.Fatalf("finish turn checkpoint: entry=%#v err=%v", entry, err)
	}

	listResp := performProjectRequest(t, server, http.MethodGet, projectID, "/snapshots?source=turn", nil)
	if listResp.Code != http.StatusOK {
		t.Fatalf("list snapshots status=%d body=%s", listResp.Code, listResp.Body.String())
	}
	var list struct {
		ProjectID string              `json:"project_id"`
		Snapshots []book.VersionEntry `json:"snapshots"`
	}
	decodeResponse(t, listResp.Body.Bytes(), &list)
	if list.ProjectID != projectID || len(list.Snapshots) != 1 || list.Snapshots[0].RunID != "run-1" || len(list.Snapshots[0].Files) != 1 {
		t.Fatalf("unexpected snapshots: %#v", list)
	}

	diffResp := performProjectRequest(t, server, http.MethodGet, projectID, "/snapshots/run-1/diff?comparison=parent", nil)
	if diffResp.Code != http.StatusOK {
		t.Fatalf("diff status=%d body=%s", diffResp.Code, diffResp.Body.String())
	}
	var diff book.VersionDiff
	decodeResponse(t, diffResp.Body.Bytes(), &diff)
	if len(diff.Files) != 1 || diff.Files[0].Original != "第一段\n第二段" || diff.Files[0].Modified != "第一段\nAgent 第二段" || diff.Files[0].AfterSHA256 != res.Revision {
		t.Fatalf("unexpected diff: %#v", diff.Files)
	}

	commentResp := performProjectRequest(t, server, http.MethodPost, projectID, "/comments", map[string]any{
		"target": map[string]any{
			"kind":        "diff",
			"path":        "chapters/ch01.md",
			"snapshot_id": "run-1",
			"side":        "after",
		},
		"session_id": "default",
		"body":       "这里的人称需要确认",
		"anchor": map[string]any{
			"encoding":       "utf8-bytes-v1",
			"content_sha256": res.Revision,
			"start":          0,
			"end":            len("第一段"),
			"quote":          "第一段",
		},
	})
	if commentResp.Code != http.StatusCreated {
		t.Fatalf("comment status=%d body=%s", commentResp.Code, commentResp.Body.String())
	}
	var commentBody struct {
		Workspace string           `json:"workspace"`
		Comment   comments.Comment `json:"comment"`
	}
	decodeResponse(t, commentResp.Body.Bytes(), &commentBody)
	if commentBody.Workspace != workspace || commentBody.Comment.Body != "这里的人称需要确认" {
		t.Fatalf("unexpected created comment: %#v", commentBody)
	}

	commentsResp := performProjectRequest(t, server, http.MethodGet, projectID, "/comments?snapshot_id=run-1", nil)
	if commentsResp.Code != http.StatusOK {
		t.Fatalf("list comments status=%d body=%s", commentsResp.Code, commentsResp.Body.String())
	}
	var commentsList struct {
		Comments []comments.Comment `json:"comments"`
	}
	decodeResponse(t, commentsResp.Body.Bytes(), &commentsList)
	if len(commentsList.Comments) != 1 || commentsList.Comments[0].ID != commentBody.Comment.ID {
		t.Fatalf("unexpected comments list: %#v", commentsList)
	}

	feedbackResp := performProjectRequest(t, server, http.MethodPost, projectID, "/agent-chat/chat/context-analysis", map[string]any{
		"session_id":  "default",
		"message":     "请处理审阅意见",
		"comment_ids": []string{commentBody.Comment.ID},
	})
	if feedbackResp.Code != http.StatusOK {
		t.Fatalf("review feedback analysis status=%d body=%s", feedbackResp.Code, feedbackResp.Body.String())
	}
	var analysis agentchat.ContextAnalysis
	decodeResponse(t, feedbackResp.Body.Bytes(), &analysis)
	var trustedFeedback agentreview.Context
	for _, part := range analysis.ContextParts {
		if part.Source != "workspace.review.feedback" {
			continue
		}
		const fence = "```json\n"
		start := strings.Index(part.Content, fence)
		end := strings.LastIndex(part.Content, "\n```")
		if start < 0 || end <= start+len(fence) {
			t.Fatalf("review feedback context is not a JSON block: %q", part.Content)
		}
		if err := json.Unmarshal([]byte(part.Content[start+len(fence):end]), &trustedFeedback); err != nil {
			t.Fatalf("decode trusted review feedback: %v content=%q", err, part.Content)
		}
		break
	}
	if len(trustedFeedback) != 1 || trustedFeedback[0].Target.Kind != comments.TargetKindDiff || trustedFeedback[0].Body != "这里的人称需要确认" {
		t.Fatalf("review feedback was not resolved from comment store: %#v", trustedFeedback)
	}

	forgedResp := performProjectRequest(t, server, http.MethodPost, projectID, "/agent-chat/chat/context-analysis", map[string]any{
		"session_id":  "default",
		"message":     "请处理审阅意见",
		"comment_ids": []string{"forged-comment"},
	})
	if forgedResp.Code != http.StatusNotFound || !strings.Contains(forgedResp.Body.String(), `"code":"not_found"`) {
		t.Fatalf("forged review feedback status=%d body=%s", forgedResp.Code, forgedResp.Body.String())
	}

	updateResp := performProjectRequest(t, server, http.MethodPatch, projectID, "/comments/"+commentBody.Comment.ID, map[string]any{
		"body": "这里的人称已经确认",
	})
	if updateResp.Code != http.StatusOK {
		t.Fatalf("update comment status=%d body=%s", updateResp.Code, updateResp.Body.String())
	}
	deleteResp := performProjectRequest(t, server, http.MethodDelete, projectID, "/comments/"+commentBody.Comment.ID, nil)
	if deleteResp.Code != http.StatusOK {
		t.Fatalf("delete comment status=%d body=%s", deleteResp.Code, deleteResp.Body.String())
	}

	dismissResp := performProjectRequest(t, server, http.MethodPost, projectID, "/snapshots/run-1/dismiss", nil)
	if dismissResp.Code != http.StatusOK {
		t.Fatalf("dismiss status=%d body=%s", dismissResp.Code, dismissResp.Body.String())
	}

	undoResp := performProjectRequest(t, server, http.MethodPost, projectID, "/snapshots/run-1/restore", map[string]any{
		"mode": "undo_turn",
	})
	if undoResp.Code != http.StatusOK {
		t.Fatalf("undo turn status=%d body=%s", undoResp.Code, undoResp.Body.String())
	}
	content, err := application.BookService().ReadFile("chapters/ch01.md")
	if err != nil || content != "第一段\n第二段" {
		t.Fatalf("undo content=%q err=%v", content, err)
	}
}

func TestSnapshotUndoTurnSupportsSinglePathRestore(t *testing.T) {
	ctx := context.Background()
	application := newTestApplication(t)
	server := NewServer(application, "0")
	for path, content := range map[string]string{
		"chapters/ch01.md": "chapter draft",
		"setting/world.md": "world draft",
	} {
		if err := application.BookService().Create(path, "file", content); err != nil {
			t.Fatalf("create %s: %v", path, err)
		}
	}
	fsSvc, err := application.WorkspaceFSService()
	if err != nil {
		t.Fatal(err)
	}
	versionSvc := book.NewVersionService(application.Workspace(), filepath.Join(fsSvc.StateRoot(), "versions", "repository"))
	handle, err := versionSvc.BeginTurnCheckpoint(ctx, "selective-run", "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsSvc.ReplaceFile(ctx, workspacefs.ReplaceFileRequest{Path: "chapters/ch01.md", Content: "chapter agent"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fsSvc.ReplaceFile(ctx, workspacefs.ReplaceFileRequest{Path: "setting/world.md", Content: "world agent"}); err != nil {
		t.Fatal(err)
	}
	if _, err := versionSvc.FinishTurnCheckpoint(ctx, handle, []string{"chapters/ch01.md", "setting/world.md"}); err != nil {
		t.Fatal(err)
	}

	response := performProjectRequest(t, server, http.MethodPost, application.ProjectID(), "/snapshots/selective-run/restore", map[string]any{
		"mode":  "undo_turn",
		"paths": []string{"chapters/ch01.md"},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", response.Code, response.Body.String())
	}
	if content, err := application.BookService().ReadFile("chapters/ch01.md"); err != nil || content != "chapter draft" {
		t.Fatalf("restored chapter content=%q err=%v", content, err)
	}
	if content, err := application.BookService().ReadFile("setting/world.md"); err != nil || content != "world agent" {
		t.Fatalf("unselected file content=%q err=%v", content, err)
	}
}

func TestWorkspaceSwitchCanonicalizesSymlinkIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires optional Windows symlink privileges")
	}
	application := newTestApplication(t)
	workspace := application.Workspace()
	link := filepath.Join(t.TempDir(), "workspace-link")
	if err := os.Symlink(workspace, link); err != nil {
		t.Fatal(err)
	}
	got, err := application.SwitchWorkspace(context.Background(), link)
	if err != nil {
		t.Fatal(err)
	}
	if got != workspace || application.Workspace() != workspace {
		t.Fatalf("workspace alias was not canonicalized: result=%q current=%q want=%q", got, application.Workspace(), workspace)
	}
	service, err := application.WorkspaceFSService()
	if err != nil {
		t.Fatal(err)
	}
	if service.Workspace() != workspace {
		t.Fatalf("fs service identity=%q want=%q", service.Workspace(), workspace)
	}
}

func TestProjectSnapshotsAPIKeepsBackgroundProjectScoped(t *testing.T) {
	t.Setenv("DENOVA_DIR", "")
	ctx := context.Background()
	application := newTestApplication(t)
	server := NewServer(application, "0")
	projectID := application.ProjectID()
	workspace := application.Workspace()
	if err := application.BookService().Create("chapters/ch01.md", "file", "base"); err != nil {
		t.Fatal(err)
	}
	fsSvc, err := application.WorkspaceFSService()
	if err != nil {
		t.Fatal(err)
	}
	versionSvc := book.NewVersionService(workspace, filepath.Join(fsSvc.StateRoot(), "versions", "repository"))
	handle, err := versionSvc.BeginTurnCheckpoint(ctx, "background-run", "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsSvc.ReplaceFile(ctx, workspacefs.ReplaceFileRequest{Path: "chapters/ch01.md", Content: "background"}); err != nil {
		t.Fatal(err)
	}
	if _, err := versionSvc.FinishTurnCheckpoint(ctx, handle, []string{"chapters/ch01.md"}); err != nil {
		t.Fatal(err)
	}
	created := performJSONRequest(t, server, http.MethodPost, "/api/books/create", map[string]string{"title": "Foreground Book"})
	if created.Code != http.StatusOK || application.ProjectID() == projectID {
		t.Fatalf("create foreground Book status=%d project_id=%q body=%s", created.Code, application.ProjectID(), created.Body.String())
	}

	response := performProjectRequest(t, server, http.MethodGet, projectID, "/snapshots?source=turn", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("background Project list status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		ProjectID string              `json:"project_id"`
		Snapshots []book.VersionEntry `json:"snapshots"`
	}
	decodeResponse(t, response.Body.Bytes(), &body)
	if body.ProjectID != projectID || len(body.Snapshots) != 1 || body.Snapshots[0].RunID != "background-run" {
		t.Fatalf("unexpected background Project snapshots response: %#v", body)
	}
	if _, err := application.BookService().ReadFile("chapters/ch01.md"); !os.IsNotExist(err) {
		t.Fatalf("foreground Book must remain isolated, err=%v", err)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "chapters", "ch01.md"))
	if err != nil || string(data) != "background" {
		t.Fatalf("background Project content=%q err=%v", data, err)
	}
}

func TestWorkspaceFSAPIKeepsStructuredConflict(t *testing.T) {
	application := newTestApplication(t)
	server := NewServer(application, "0")
	if err := application.BookService().Create("chapters/ch01.md", "file", "base"); err != nil {
		t.Fatalf("create chapter: %v", err)
	}
	writeResp := performJSONRequest(t, server, http.MethodPut, "/api/projects/"+url.PathEscape(application.ProjectID())+"/files/file", map[string]any{
		"path":          "chapters/ch01.md",
		"content":       "stale write",
		"base_revision": "sha256:stale",
	})
	if writeResp.Code != http.StatusConflict {
		t.Fatalf("write status=%d body=%s", writeResp.Code, writeResp.Body.String())
	}
	var body struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	}
	decodeResponse(t, writeResp.Body.Bytes(), &body)
	if body.Code != workspacefs.ErrorCodeRevisionConflict || body.Details["actual_revision"] == "" {
		t.Fatalf("structured conflict missing: %#v", body)
	}
}

func performProjectRequest(t *testing.T, server *Server, method, projectID, suffix string, body any) *ut.ResponseRecorder {
	t.Helper()
	return performJSONRequest(t, server, method, "/api/projects/"+url.PathEscape(projectID)+suffix, body)
}
