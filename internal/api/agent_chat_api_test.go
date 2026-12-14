package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/cloudwego/hertz/pkg/common/ut"

	"denova/internal/agents/session"
	"denova/internal/api/timeline"
	runtimeapp "denova/internal/app"
	agentchatapp "denova/internal/app/agentchat"
)

type seededMsg struct {
	msg  *agentschema.Message
	meta session.MessageMetadata
}

func setupAgentChatSession(t *testing.T, application *runtimeapp.App, dirName, title string, msgs []seededMsg) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), dirName)
	mustNoErr(t, os.MkdirAll(dir, 0o755))
	proj := must(application.AgentChat().AddProject(dir))(t)
	created := must(application.AgentChat().CreateSession(proj.ID, title, nil))(t)
	sess := must(must(application.AgentChat().ProjectRuntime(context.Background(), proj.ID))(t).SessionStore.Get(created.ID))(t)
	for _, m := range msgs {
		mustNoErr(t, sess.AppendWithMetadata(m.msg, m.meta))
	}
	return proj.ID, created.ID
}

func TestAgentChatSessionBranchAndExportHTTPFlow(t *testing.T) {
	application := newTestApplication(t)
	server := NewServer(application, ":0")
	projID, sessID := setupAgentChatSession(t, application, "branch-project", "Worldbuilding", []seededMsg{
		{agentschema.UserMessage("Define the magic system."), session.MessageMetadata{MessageID: "u-1", RunID: "run-1"}},
		{agentschema.AssistantMessage("Magic draws from starlight.", nil), session.MessageMetadata{MessageID: "a-1", RunID: "run-1", DisplayPhase: session.DisplayPhaseFinal}},
		{agentschema.UserMessage("Take the dark fantasy path."), session.MessageMetadata{MessageID: "u-2", RunID: "run-2"}},
		{agentschema.AssistantMessage("Dark fantasy outline.", nil), session.MessageMetadata{MessageID: "a-2", RunID: "run-2", DisplayPhase: session.DisplayPhaseFinal}},
	})
	type msgPage struct{ Messages []timeline.Item }
	if src := mustDecode[msgPage](t, performProjectRequest(t, server, "GET", projID, "/agent-chat/session/messages?session_id="+sessID, nil), 200); len(src.Messages) != 4 || src.Messages[1].Metadata.CanonicalMessageID != "a-1" {
		t.Fatalf("unexpected source messages: %+v", src.Messages)
	}
	branchPath := fmt.Sprintf("/api/projects/%s/agent-chat/sessions/branch", projID)
	branched := mustDecode[agentchatapp.Session](t, performJSONRequest(t, server, "POST", branchPath, map[string]any{"session_id": sessID, "message_id": "a-1"}, ut.Header{Key: "X-Denova-Locale", Value: "en-US"}), 200)
	if branched.ID == "" || branched.ID == sessID || branched.Title != "Worldbuilding (Branch)" || branched.MessageCount != 2 {
		t.Fatalf("unexpected branched session: %+v", branched)
	}
	if br := mustDecode[msgPage](t, performProjectRequest(t, server, "GET", projID, "/agent-chat/session/messages?session_id="+branched.ID, nil), 200); len(br.Messages) != 2 || br.Messages[1].Metadata.CanonicalMessageID != "a-1" {
		t.Fatalf("unexpected branched messages: %+v", br.Messages)
	}
	for _, tc := range []struct {
		body any
		want int
	}{
		{map[string]any{"session_id": sessID}, 400},
		{map[string]any{"session_id": sessID, "message_id": "nonexistent"}, 404},
		{map[string]any{"session_id": "missing-session", "message_id": "a-1"}, 404},
	} {
		mustStatus(t, performJSONRequest(t, server, "POST", branchPath, tc.body), tc.want)
	}

	expProjID, expSessID := setupAgentChatSession(t, application, "export-project", "Export Test", []seededMsg{
		{agentschema.UserMessage("Hello world"), session.MessageMetadata{MessageID: "u-1"}},
		{agentschema.AssistantMessage("Hi there!", nil), session.MessageMetadata{MessageID: "a-1", DisplayPhase: session.DisplayPhaseFinal}},
	})
	expBase := "/agent-chat/session/export?session_id=" + expSessID
	md := mustStatus(t, performProjectRequest(t, server, "GET", expProjID, expBase, nil), 200)
	if string(md.Header().ContentType()) != "text/markdown; charset=utf-8" {
		t.Fatalf("markdown ct=%q", md.Header().ContentType())
	}
	assertContains(t, md.Body.String(), "Hello world", "Hi there!")
	jsonl := mustStatus(t, performProjectRequest(t, server, "GET", expProjID, expBase+"&format=jsonl", nil), 200)
	lines := bytes.Split(bytes.TrimSpace(jsonl.Body.Bytes()), []byte("\n"))
	var hdr map[string]any
	if string(jsonl.Header().ContentType()) != "application/x-ndjson; charset=utf-8" || len(lines) != 3 || json.Unmarshal(lines[0], &hdr) != nil || hdr["type"] != "session" || hdr["id"] != expSessID {
		t.Fatalf("jsonl export mismatch: lines=%d body=%s", len(lines), jsonl.Body.String())
	}
	mustStatus(t, performProjectRequest(t, server, "GET", expProjID, expBase+"&format=xml", nil), 400)
}

func TestAgentRecoveryIdempotencyLegacyRemovalAndCommands(t *testing.T) {
	application := newTestApplication(t)
	server, base, sid := NewServer(application, "0"), agentChatBasePath(application), activeWritingSessionID(t, application)
	for _, path := range []string{
		base + "/chat/stream?task_id=task-from-old-process&session_id=" + sid,
		"/api/interactive/chat/stream?story_id=story-from-old-process&branch=main&task_id=task-from-old-process",
	} {
		body := mustDecode[struct {
			Code    string
			Details map[string]any
		}](t, performJSONRequest(t, server, "GET", path, nil), 409)
		if body.Code != "agent_runtime.rehydrate_required" || body.Details["task_id"] != "task-from-old-process" || body.Details["replacement_task_id"] != nil {
			t.Fatalf("stale stream %s: %#v", path, body)
		}
	}
	untrusted := mustStatus(t, performJSONRequest(t, server, "POST", base+"/chat/recovery", map[string]any{
		"session_id": sid, "payload": "DO_NOT_ECHO",
		"action": map[string]any{"kind": "start_turn", "command_id": "not-durable", "operation_id": "not-durable",
			"descriptor": map[string]any{"secret": "DO_NOT_ECHO"}, "input": map[string]any{"message": "DO_NOT_ECHO"}},
	}), 409)
	assertNotContains(t, untrusted.Body.String(), "DO_NOT_ECHO", "descriptor", "payload")
	assertAgentRuntimeErrorCode(t, untrusted.Body.Bytes(), "agent_runtime.recovery_changed")
	oversized := strings.Repeat("x", 4<<10+1)
	over := mustStatus(t, performJSONRequest(t, server, "POST", base+"/chat/recovery", map[string]any{
		"session_id": sid, "action": map[string]any{"kind": "start_turn", "command_id": oversized, "operation_id": "operation-1"},
	}), 400)
	assertNotContains(t, over.Body.String(), oversized)
	assertAgentRuntimeErrorCode(t, over.Body.Bytes(), "agent_runtime.invalid_recovery")

	for _, legacy := range [][2]string{
		{"POST", "/api/chat"}, {"GET", "/api/chat/stream"}, {"GET", "/api/chat/active"}, {"POST", "/api/chat/commands"},
		{"POST", "/api/chat/recovery"}, {"POST", "/api/chat/context-analysis"}, {"POST", "/api/chat/context-compaction"},
		{"DELETE", "/api/chat/context-compaction/active"}, {"GET", "/api/sessions"}, {"GET", "/api/session/messages"}, {"POST", "/api/command"},
	} {
		mustStatus(t, performJSONRequest(t, server, legacy[0], legacy[1], nil), 404)
	}
	assertContains(t, mustStatus(t, performJSONRequest(t, server, "POST", base+"/chat", map[string]any{"session_id": sid, "message": "write"}), 400).Body.String(), "command_id", "无法安全重试", "safe request retries")
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", base + "/chat/context-compaction", map[string]any{"session_id": sid}},
		{"DELETE", base + "/chat/context-compaction/active?session_id=" + sid, nil},
		{"POST", "/api/interactive/stories/story-1/context-compaction", map[string]any{"branch_id": "main"}},
		{"DELETE", "/api/interactive/stories/story-1/context-compaction/active?branch=main", nil},
	} {
		r := mustStatus(t, performJSONRequest(t, server, tc.method, tc.path, tc.body), 400)
		assertAgentRuntimeErrorCode(t, r.Body.Bytes(), "agent_runtime.invalid_command")
		assertContains(t, r.Body.String(), "无法安全重试", "safe retries")
	}
	if rm := mustDecode[struct{ Removed bool }](t, performJSONRequest(t, server, "DELETE", base+"/chat/context-compaction/active?session_id="+sid+"&command_id=remove-empty-checkpoint", nil), 200); rm.Removed {
		t.Fatal("expected removed=false on fresh session")
	}
	for _, body := range []map[string]any{
		{"type": "steer", "command_id": "steer-1", "target_operation_id": "operation-1", "story_id": "story-1", "branch_id": "main", "input": map[string]any{"message": "继续"}},
		{"type": "follow_up", "command_id": "follow-up-1", "target_operation_id": "operation-1", "story_id": "story-1", "branch_id": "main"},
		{"type": "steer_queued", "command_id": "steer-queued-1", "target_operation_id": "operation-1", "story_id": "story-1", "branch_id": "main"},
	} {
		assertAgentRuntimeErrorCode(t, mustStatus(t, performJSONRequest(t, server, "POST", "/api/interactive/chat/commands", body), 400).Body.Bytes(), "agent_runtime.invalid_command")
	}
	story := mustDecode[struct{ ID string }](t, performJSONRequest(t, server, "POST", "/api/interactive/stories", map[string]string{"title": "命令测试", "origin": "验证游戏 typed command。", "story_teller_id": "classic"}), 200)
	noActive := mustStatus(t, performJSONRequest(t, server, "POST", "/api/interactive/chat/commands", map[string]any{
		"type": "abort", "command_id": "abort-1", "target_operation_id": "operation-1", "story_id": story.ID, "branch_id": "main", "reason": "test",
	}), http.StatusConflict)
	assertAgentRuntimeErrorCode(t, noActive.Body.Bytes(), "agent_runtime.invalid_phase")
	for _, tc := range []struct {
		body    map[string]any
		needles []string
	}{
		{map[string]any{"turn_id": "turn-1", "source": "manual", "force": true}, []string{"command_id", "无法安全重试", "safe request retries"}},
		{map[string]any{"command_id": strings.Repeat("x", 4097), "turn_id": "turn-1", "source": "manual", "force": true}, []string{"command_id", "请求标识无效", "invalid request identifier"}},
	} {
		assertContains(t, mustStatus(t, performJSONRequest(t, server, "POST", "/api/interactive/stories/missing/images/generate", tc.body), 400).Body.String(), tc.needles...)
	}
}
