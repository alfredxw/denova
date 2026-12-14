package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cloudwego/hertz/pkg/common/ut"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentreview "denova/internal/agents/review"
	runtimeapp "denova/internal/app"
	"denova/internal/book"
	booklore "denova/internal/book/lore"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"
)

func createBookFiles(t *testing.T, application *runtimeapp.App, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		mustNoErr(t, application.BookService().Create(rel, "file", content))
	}
}

func recordTurnCheckpoint(t *testing.T, application *runtimeapp.App, runID string, mutate func(*workspacefs.Service) []string) {
	t.Helper()
	ctx := context.Background()
	fsSvc := must(application.WorkspaceFSService())(t)
	vSvc := book.NewVersionService(application.Workspace(), filepath.Join(fsSvc.StateRoot(), "versions", "repository"))
	handle := must(vSvc.BeginTurnCheckpoint(ctx, runID, "default"))(t)
	if entry, err := vSvc.FinishTurnCheckpoint(ctx, handle, mutate(fsSvc)); err != nil || entry == nil {
		t.Fatalf("finish turn checkpoint: entry=%#v err=%v", entry, err)
	}
}

func TestBookChaptersHTTPWorkflow(t *testing.T) {
	application := newTestApplication(t)
	server, projectID := NewServer(application, "0"), application.ProjectID()
	createBookFiles(t, application, map[string]string{
		"chapters/ch00001-第1章-启程.md": "# 第1章 启程\n\n甲。\n",
		"chapters/ch00002-第2章-相遇.md": "# 第2章 相遇\n\n乙。\n",
	})
	inserted := mustDecode[struct {
		ProjectID   string `json:"project_id"`
		CreatedPath string `json:"created_path"`
		Renames     []struct {
			From           string `json:"from"`
			To             string `json:"to"`
			HeadingUpdated bool   `json:"heading_updated"`
		} `json:"renames"`
		BackupID string `json:"backup_id"`
	}](t, performProjectRequest(t, server, "POST", projectID, "/book/chapters/insert", map[string]any{
		"kind": "chapter", "title": "过渡", "anchor_path": "chapters/ch00002-第2章-相遇.md", "position": "before",
	}), 200)
	if inserted.ProjectID != projectID || inserted.CreatedPath != "chapters/ch00002-第2章-过渡.md" || len(inserted.Renames) != 1 || !inserted.Renames[0].HeadingUpdated || inserted.BackupID == "" {
		t.Fatalf("unexpected insert: %+v", inserted)
	}
	mustStatus(t, performProjectRequest(t, server, "POST", projectID, "/book/chapters/insert", map[string]any{"kind": "chapter", "title": "   ", "position": "append"}), 400)
	mustStatus(t, performProjectRequest(t, server, "POST", projectID, "/book/chapters/delete", map[string]any{"path": "chapters/ch00002-第2章-过渡.md", "renumber": false}), 200)
	mustStatus(t, performProjectRequest(t, server, "PUT", projectID, "/book/chapters/renumber", map[string]any{"mode": "auto"}), 409)
	preview := mustDecode[struct {
		Revision string                      `json:"revision"`
		Mode     string                      `json:"mode"`
		Renames  []struct{ From, To string } `json:"renames"`
	}](t, performProjectRequest(t, server, "POST", projectID, "/book/chapters/renumber/preview", map[string]any{"mode": "auto"}), 200)
	if preview.Revision == "" || len(preview.Renames) != 1 || preview.Renames[0].To != "chapters/ch00002-第2章-相遇.md" {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	mustStatus(t, performProjectRequest(t, server, "PUT", projectID, "/book/chapters/renumber", map[string]any{"mode": preview.Mode, "revision": preview.Revision}), 200)
}

func TestBookExportHTTPScopedAndProjectRoutes(t *testing.T) {
	application := newTestApplication(t)
	server, projectID, workspace := NewServer(application, "0"), application.ProjectID(), application.Workspace()
	must(application.BookAssets().UpdateInfo(workspace, "星河边境", "Denova", ""))(t)
	createBookFiles(t, application, map[string]string{
		"chapters/v00001-第一卷-风起/ch00001-第一章-开局.md":               "# 第一章 开局\n\n卷一甲。",
		"chapters/v00001-第一卷-风起/ch00002-第二章-追光.md":               "# 第二章 追光\n\n卷一乙。",
		"chapters/v00001-第一卷-风起/ch00003-第三章-破晓.md":               "# 第三章 破晓\n\n卷一丙。",
		"chapters/v00002-第二卷-云涌/g01-上篇/ch00001-第一章-远行.md":        "# 第一章 远行\n\n上篇甲。",
		"chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00001-第一节-清晨.md": "# 第一节 清晨\n\n清晨正文。",
		"chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00002-第二节-夜色.md": "# 第二节 夜色\n\n夜色正文。",
		"chapters/v00003-第三卷-空卷/ch00001-第一章-空章.md":               "",
	})
	proj := "/api/projects/" + projectID + "/book/export?"
	for _, tc := range []struct {
		name, base string
		query      url.Values
		status     int
		disp, has  []string
		notHas     []string
	}{
		{"full", "/api/books/export?", url.Values{"path": {workspace}, "format": {"txt"}}, 200,
			[]string{`filename="book.txt"`, "filename*=UTF-8''" + url.PathEscape("星河边境.txt")},
			[]string{"卷一甲。", "卷一丙。", "上篇甲。", "清晨正文。", "夜色正文。"}, nil},
		{"group", proj, url.Values{"format": {"txt"}, "target": {"chapters/v00002-第二卷-云涌/g01-上篇"}}, 200,
			[]string{"filename*=UTF-8''" + url.PathEscape("星河边境-g01 上篇.txt")}, []string{"上篇甲。"}, []string{"清晨正文。"}},
		{"chapter dir", proj, url.Values{"format": {"txt"}, "target": {"chapters/v00002-第二卷-云涌/ch00002-第二章-启航"}}, 200,
			nil, []string{"清晨正文。", "夜色正文。"}, []string{"上篇甲。"}},
		{"section", proj, url.Values{"format": {"txt"}, "target": {"chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00002-第二节-夜色.md"}}, 200,
			nil, []string{"夜色正文。"}, []string{"清晨正文。"}},
		{"range", "/api/books/export?", url.Values{"path": {workspace}, "format": {"txt"}, "from": {"chapters/v00001-第一卷-风起/ch00002-第二章-追光.md"}, "to": {"chapters/v00001-第一卷-风起/ch00003-第三章-破晓.md"}}, 200,
			[]string{`filename="book.txt"`, "filename*=UTF-8''" + url.PathEscape("星河边境-第二章 追光-第三章 破晓.txt")},
			[]string{"卷一乙。", "卷一丙。"}, []string{"卷一甲。", "上篇甲。"}},
		{"invalid range", proj, url.Values{"format": {"txt"}, "from": {"chapters/v00001-第一卷-风起/ch00003-第三章-破晓.md"}, "to": {"chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"}}, 400, nil, nil, nil},
		{"missing target", proj, url.Values{"format": {"txt"}, "target": {"chapters/v99999-missing"}}, 404, nil, nil, nil},
		{"empty scope", proj, url.Values{"format": {"txt"}, "target": {"chapters/v00003-第三卷-空卷"}}, 400, nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := mustStatus(t, performJSONRequest(t, server, "GET", tc.base+tc.query.Encode(), nil), tc.status)
			for _, d := range tc.disp {
				if !strings.Contains(res.Header().Get("Content-Disposition"), d) {
					t.Fatalf("Content-Disposition=%q missing %q", res.Header().Get("Content-Disposition"), d)
				}
			}
			for _, s := range tc.has {
				if !strings.Contains(res.Body.String(), s) {
					t.Fatalf("body missing %q", s)
				}
			}
			for _, s := range tc.notHas {
				if strings.Contains(res.Body.String(), s) {
					t.Fatalf("body unexpectedly contains %q", s)
				}
			}
		})
	}
}

func TestInlineEditStreamRoundtripAndValidation(t *testing.T) {
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for _, delta := range []string{"夜风掠过栈桥，", "温照野低声道：“潮汐将至。”"} {
			p, _ := json.Marshal(map[string]any{"id": "chatcmpl-api-inline", "object": "chat.completion.chunk", "model": "mock-inline", "choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": delta}}}})
			fmt.Fprintf(w, "data: %s\n\n", p)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer modelSrv.Close()

	application := newTestAppWithConfig(t, func(cfg *config.Config) {
		cfg.OpenAIModel, cfg.OpenAIBaseURL, cfg.OpenAIAPIKey = "mock-inline", modelSrv.URL+"/v1", "test-key"
	})
	enabled := true
	must(booklore.NewStore(application.Workspace()).Create(booklore.ItemInput{
		ID: "wen-zhaoye", Name: "温照野", Type: "character", Enabled: &enabled, BriefDescription: "港城巡夜司执事。",
	}))(t)
	server := NewServer(application, "0")
	messagesPath := agentChatBasePath(application) + "/session/messages?session_id=" + activeWritingSessionID(t, application)
	before := mustStatus(t, performJSONRequest(t, server, "GET", messagesPath, nil), 200)
	rec := mustStatus(t, performJSONRequest(t, server, "POST", "/api/projects/"+application.ProjectID()+"/inline-edit/stream", map[string]any{
		"mode": "writing", "instruction": "增强氛围", "selection": "温照野说：“潮汐快涨了。”", "before": "港城夜雾弥漫。", "lore_ids": []string{"wen-zhaoye"},
	}, ut.Header{Key: "Accept-Encoding", Value: "gzip"}), 200)
	if enc := string(rec.Header().Peek("Content-Encoding")); enc != "" {
		t.Fatalf("SSE bypassed gzip failed: %q", enc)
	}
	for _, needle := range []string{"event: meta\n", `"lore_count":1`, "event: delta\n", "event: done\n", "夜风掠过栈桥，温照野低声道：“潮汐将至。”"} {
		if !strings.Contains(rec.Body.String(), needle) {
			t.Fatalf("SSE missing %q:\n%s", needle, rec.Body.String())
		}
	}
	if after := mustStatus(t, performJSONRequest(t, server, "GET", messagesPath, nil), 200); after.Body.String() != before.Body.String() {
		t.Fatal("inline edit mutated session history")
	}
	unconfigured := newTestAppWithConfig(t, func(cfg *config.Config) {
		cfg.OpenAIModel, cfg.OpenAIBaseURL, cfg.OpenAIAPIKey = "gpt-5", "https://api.openai.com/v1", ""
	})
	payload := mustDecode[map[string]any](t, performJSONRequest(t, NewServer(unconfigured, "0"), "POST", "/api/projects/"+unconfigured.ProjectID()+"/inline-edit/stream", map[string]any{
		"mode": "writing", "instruction": "润色", "selection": "这是一段测试正文。",
	}), 422)
	if payload["code"] != "api.inlineEdit.modelRequired" {
		t.Fatalf("error code = %v", payload["code"])
	}
}

func TestUnifiedSnapshotsCommentsAndWorkspaceFS(t *testing.T) {
	ctx, application := context.Background(), newTestApplication(t)
	server, projectID, workspace := NewServer(application, "0"), application.ProjectID(), application.Workspace()
	createBookFiles(t, application, map[string]string{"chapters/ch01.md": "第一段\n第二段"})
	var editRev string
	recordTurnCheckpoint(t, application, "run-1", func(fsSvc *workspacefs.Service) []string {
		_, baseRev, err := fsSvc.ReadFile("chapters/ch01.md")
		mustNoErr(t, err)
		res := must(fsSvc.ApplyEdits(ctx, workspacefs.ApplyEditsRequest{
			Path: "chapters/ch01.md", BaseRevision: baseRev,
			Edits:    []workspacefs.TextEdit{{ID: "edit-1", OldString: "第二段", NewString: "Agent 第二段"}},
			Metadata: workspacefs.Metadata{RunID: "run-1", SessionID: "default"},
		}))(t)
		editRev = res.Revision
		return []string{"chapters/ch01.md"}
	})
	list := mustDecode[struct {
		ProjectID string              `json:"project_id"`
		Snapshots []book.VersionEntry `json:"snapshots"`
	}](t, performProjectRequest(t, server, "GET", projectID, "/snapshots?source=turn", nil), 200)
	if list.ProjectID != projectID || len(list.Snapshots) != 1 || list.Snapshots[0].RunID != "run-1" || len(list.Snapshots[0].Files) != 1 {
		t.Fatalf("unexpected snapshots: %#v", list)
	}
	diff := mustDecode[book.VersionDiff](t, performProjectRequest(t, server, "GET", projectID, "/snapshots/run-1/diff?comparison=parent", nil), 200)
	if len(diff.Files) != 1 || diff.Files[0].Original != "第一段\n第二段" || diff.Files[0].Modified != "第一段\nAgent 第二段" || diff.Files[0].AfterSHA256 != editRev {
		t.Fatalf("unexpected diff: %#v", diff.Files)
	}
	cmt := mustDecode[struct {
		Workspace string           `json:"workspace"`
		Comment   comments.Comment `json:"comment"`
	}](t, performProjectRequest(t, server, "POST", projectID, "/comments", map[string]any{
		"target":     map[string]any{"kind": "diff", "path": "chapters/ch01.md", "snapshot_id": "run-1", "side": "after"},
		"session_id": "default", "body": "这里的人称需要确认",
		"anchor": map[string]any{"encoding": "utf8-bytes-v1", "content_sha256": editRev, "start": 0, "end": len("第一段"), "quote": "第一段"},
	}), 201)
	if cmt.Workspace != workspace || cmt.Comment.Body != "这里的人称需要确认" {
		t.Fatalf("unexpected comment: %#v", cmt)
	}
	if cl := mustDecode[struct {
		Comments []comments.Comment `json:"comments"`
	}](t, performProjectRequest(t, server, "GET", projectID, "/comments?snapshot_id=run-1", nil), 200); len(cl.Comments) != 1 || cl.Comments[0].ID != cmt.Comment.ID {
		t.Fatalf("unexpected comments list: %#v", cl)
	}
	analysis := mustDecode[agentchat.ContextAnalysis](t, performProjectRequest(t, server, "POST", projectID, "/agent-chat/chat/context-analysis", map[string]any{
		"session_id": "default", "message": "请处理审阅意见", "comment_ids": []string{cmt.Comment.ID},
	}), 200)
	var trusted agentreview.Context
	for _, part := range analysis.ContextParts {
		if part.Source == "workspace.review.feedback" {
			const fence = "```json\n"
			if s, e := strings.Index(part.Content, fence), strings.LastIndex(part.Content, "\n```"); s >= 0 && e > s+len(fence) {
				decodeResponse(t, []byte(part.Content[s+len(fence):e]), &trusted)
			}
		}
	}
	if len(trusted) != 1 || trusted[0].Target.Kind != comments.TargetKindDiff || trusted[0].Body != "这里的人称需要确认" {
		t.Fatalf("review feedback not resolved: %#v", trusted)
	}
	if r := mustStatus(t, performProjectRequest(t, server, "POST", projectID, "/agent-chat/chat/context-analysis", map[string]any{"session_id": "default", "message": "请处理审阅意见", "comment_ids": []string{"forged-comment"}}), 404); !strings.Contains(r.Body.String(), `"code":"not_found"`) {
		t.Fatalf("forged feedback: %s", r.Body.String())
	}
	mustStatus(t, performProjectRequest(t, server, "PATCH", projectID, "/comments/"+cmt.Comment.ID, map[string]any{"body": "这里的人称已经确认"}), 200)
	mustStatus(t, performProjectRequest(t, server, "DELETE", projectID, "/comments/"+cmt.Comment.ID, nil), 200)
	mustStatus(t, performProjectRequest(t, server, "POST", projectID, "/snapshots/run-1/dismiss", nil), 200)
	mustStatus(t, performProjectRequest(t, server, "POST", projectID, "/snapshots/run-1/restore", map[string]any{"mode": "undo_turn"}), 200)
	if content := must(application.BookService().ReadFile("chapters/ch01.md"))(t); content != "第一段\n第二段" {
		t.Fatalf("undo content=%q", content)
	}
	conflict := mustDecode[struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	}](t, performProjectRequest(t, server, "PUT", projectID, "/files/file", map[string]any{
		"path": "chapters/ch01.md", "content": "stale write", "base_revision": "sha256:stale",
	}), 409)
	if conflict.Code != workspacefs.ErrorCodeRevisionConflict || conflict.Details["actual_revision"] == "" {
		t.Fatalf("structured conflict missing: %#v", conflict)
	}
}

func TestSnapshotSelectiveUndoBackgroundScopingAndSymlinkSwitch(t *testing.T) {
	ctx := context.Background()
	t.Run("single path undo", func(t *testing.T) {
		application := newTestApplication(t)
		server := NewServer(application, "0")
		createBookFiles(t, application, map[string]string{"chapters/ch01.md": "chapter draft", "setting/world.md": "world draft"})
		recordTurnCheckpoint(t, application, "selective-run", func(fsSvc *workspacefs.Service) []string {
			for p, c := range map[string]string{"chapters/ch01.md": "chapter agent", "setting/world.md": "world agent"} {
				must(fsSvc.ReplaceFile(ctx, workspacefs.ReplaceFileRequest{Path: p, Content: c}))(t)
			}
			return []string{"chapters/ch01.md", "setting/world.md"}
		})
		mustStatus(t, performProjectRequest(t, server, "POST", application.ProjectID(), "/snapshots/selective-run/restore", map[string]any{"mode": "undo_turn", "paths": []string{"chapters/ch01.md"}}), 200)
		if c := must(application.BookService().ReadFile("chapters/ch01.md"))(t); c != "chapter draft" {
			t.Fatalf("restored chapter=%q", c)
		}
		if c := must(application.BookService().ReadFile("setting/world.md"))(t); c != "world agent" {
			t.Fatalf("unselected file=%q", c)
		}
	})
	t.Run("background project scoped", func(t *testing.T) {
		t.Setenv("DENOVA_DIR", "")
		application := newTestApplication(t)
		server, projectID, workspace := NewServer(application, "0"), application.ProjectID(), application.Workspace()
		createBookFiles(t, application, map[string]string{"chapters/ch01.md": "base"})
		recordTurnCheckpoint(t, application, "background-run", func(fsSvc *workspacefs.Service) []string {
			must(fsSvc.ReplaceFile(ctx, workspacefs.ReplaceFileRequest{Path: "chapters/ch01.md", Content: "background"}))(t)
			return []string{"chapters/ch01.md"}
		})
		mustStatus(t, performJSONRequest(t, server, "POST", "/api/books/create", map[string]string{"title": "Foreground Book"}), 200)
		if application.ProjectID() == projectID {
			t.Fatal("foreground project did not switch")
		}
		body := mustDecode[struct {
			ProjectID string              `json:"project_id"`
			Snapshots []book.VersionEntry `json:"snapshots"`
		}](t, performProjectRequest(t, server, "GET", projectID, "/snapshots?source=turn", nil), 200)
		if body.ProjectID != projectID || len(body.Snapshots) != 1 || body.Snapshots[0].RunID != "background-run" {
			t.Fatalf("background snapshots: %#v", body)
		}
		if _, err := application.BookService().ReadFile("chapters/ch01.md"); !os.IsNotExist(err) {
			t.Fatalf("foreground Book not isolated, err=%v", err)
		}
		if data := must(os.ReadFile(filepath.Join(workspace, "chapters", "ch01.md")))(t); string(data) != "background" {
			t.Fatalf("background content=%q", data)
		}
	})
	t.Run("symlink canonicalization", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("requires optional Windows symlink privileges")
		}
		application := newTestApplication(t)
		ws, link := application.Workspace(), filepath.Join(t.TempDir(), "workspace-link")
		mustNoErr(t, os.Symlink(ws, link))
		if got := must(application.SwitchWorkspace(ctx, link))(t); got != ws || application.Workspace() != ws {
			t.Fatalf("symlink not canonicalized: got=%q current=%q want=%q", got, application.Workspace(), ws)
		}
		if fsSvc := must(application.WorkspaceFSService())(t); fsSvc.Workspace() != ws {
			t.Fatalf("fs service identity=%q want=%q", fsSvc.Workspace(), ws)
		}
	})
}
