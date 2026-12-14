package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudwego/hertz/pkg/common/ut"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	"denova/internal/agents/session"
	"denova/internal/api/timeline"
	agentchatapp "denova/internal/app/agentchat"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestAgentChatSessionBranchHTTPFlow(t *testing.T) {
	ctx := context.Background()
	application := newTestApplication(t)
	server := NewServer(application, ":0")

	projectDir := filepath.Join(t.TempDir(), "branch-project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	project, err := application.AgentChat().AddProject(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	created, err := application.AgentChat().CreateSession(project.ID, "Worldbuilding", nil)
	if err != nil {
		t.Fatal(err)
	}

	runtime, err := application.AgentChat().ProjectRuntime(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	sourceSession, err := runtime.SessionStore.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceSession.AppendWithMetadata(agentschema.UserMessage("Define the magic system."), session.MessageMetadata{MessageID: "u-1", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	if err := sourceSession.AppendWithMetadata(agentschema.AssistantMessage("Magic draws from starlight.", nil), session.MessageMetadata{
		MessageID: "a-1", RunID: "run-1", DisplayPhase: session.DisplayPhaseFinal,
	}); err != nil {
		t.Fatal(err)
	}
	if err := sourceSession.AppendWithMetadata(agentschema.UserMessage("Take the dark fantasy path."), session.MessageMetadata{MessageID: "u-2", RunID: "run-2"}); err != nil {
		t.Fatal(err)
	}
	if err := sourceSession.AppendWithMetadata(agentschema.AssistantMessage("Dark fantasy outline.", nil), session.MessageMetadata{
		MessageID: "a-2", RunID: "run-2", DisplayPhase: session.DisplayPhaseFinal,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Fetch source messages and verify canonical_message_id metadata is exposed.
	messagesResp := ut.PerformRequest(
		server.engine.Engine,
		consts.MethodGet,
		fmt.Sprintf("/api/projects/%s/agent-chat/session/messages?session_id=%s", project.ID, created.ID),
		nil,
	)
	if messagesResp.Code != consts.StatusOK {
		t.Fatalf("messages status = %d body=%s", messagesResp.Code, messagesResp.Body.String())
	}
	var sourcePage struct {
		Messages []timeline.Item `json:"messages"`
	}
	decodeResponse(t, messagesResp.Body.Bytes(), &sourcePage)
	if len(sourcePage.Messages) != 4 {
		t.Fatalf("source messages = %d, want 4", len(sourcePage.Messages))
	}
	targetCanonicalID := ""
	if sourcePage.Messages[1].Metadata != nil {
		targetCanonicalID = sourcePage.Messages[1].Metadata.CanonicalMessageID
	}
	if targetCanonicalID != "a-1" {
		t.Fatalf("first assistant canonical_message_id = %q, want a-1", targetCanonicalID)
	}

	// 2. Branch from turn 1 via HTTP with en-US locale.
	branchBody, _ := json.Marshal(map[string]any{
		"session_id": created.ID,
		"message_id": targetCanonicalID,
	})
	branchResp := ut.PerformRequest(
		server.engine.Engine,
		consts.MethodPost,
		fmt.Sprintf("/api/projects/%s/agent-chat/sessions/branch", project.ID),
		&ut.Body{Body: bytes.NewReader(branchBody), Len: len(branchBody)},
		ut.Header{Key: "Content-Type", Value: "application/json"},
		ut.Header{Key: "X-Denova-Locale", Value: "en-US"},
	)
	if branchResp.Code != consts.StatusOK {
		t.Fatalf("branch status = %d body=%s", branchResp.Code, branchResp.Body.String())
	}
	var branched agentchatapp.Session
	decodeResponse(t, branchResp.Body.Bytes(), &branched)
	if branched.ID == "" || branched.ID == created.ID || branched.Title != "Worldbuilding (Branch)" || branched.MessageCount != 2 {
		t.Fatalf("unexpected branched session: %+v", branched)
	}

	// 3. Branched messages endpoint contains only turn 1 and retains canonical_message_id.
	branchedMessagesResp := ut.PerformRequest(
		server.engine.Engine,
		consts.MethodGet,
		fmt.Sprintf("/api/projects/%s/agent-chat/session/messages?session_id=%s", project.ID, branched.ID),
		nil,
	)
	if branchedMessagesResp.Code != consts.StatusOK {
		t.Fatalf("branched messages status = %d body=%s", branchedMessagesResp.Code, branchedMessagesResp.Body.String())
	}
	var branchedPage struct {
		Messages []timeline.Item `json:"messages"`
	}
	decodeResponse(t, branchedMessagesResp.Body.Bytes(), &branchedPage)
	if len(branchedPage.Messages) != 2 {
		t.Fatalf("branched messages = %d, want 2", len(branchedPage.Messages))
	}
	if branchedPage.Messages[1].Metadata == nil || branchedPage.Messages[1].Metadata.CanonicalMessageID != "a-1" {
		t.Fatalf("branched reply canonical_message_id = %+v, want a-1", branchedPage.Messages[1].Metadata)
	}

	// 4. Error responses: 400 invalid body, 404 missing message, 404 missing session.
	badBodyResp := performJSONRequest(t, server, consts.MethodPost, fmt.Sprintf("/api/projects/%s/agent-chat/sessions/branch", project.ID), map[string]any{"session_id": created.ID})
	if badBodyResp.Code != consts.StatusBadRequest {
		t.Fatalf("missing message_id status = %d, want 400", badBodyResp.Code)
	}
	missingMsgResp := performJSONRequest(t, server, consts.MethodPost, fmt.Sprintf("/api/projects/%s/agent-chat/sessions/branch", project.ID), map[string]any{"session_id": created.ID, "message_id": "nonexistent"})
	if missingMsgResp.Code != consts.StatusNotFound {
		t.Fatalf("missing message status = %d, want 404", missingMsgResp.Code)
	}
	missingSessResp := performJSONRequest(t, server, consts.MethodPost, fmt.Sprintf("/api/projects/%s/agent-chat/sessions/branch", project.ID), map[string]any{"session_id": "missing-session", "message_id": "a-1"})
	if missingSessResp.Code != consts.StatusNotFound {
		t.Fatalf("missing session status = %d, want 404", missingSessResp.Code)
	}
}

func TestAgentChatSessionExportMarkdownAndJSONL(t *testing.T) {
	ctx := context.Background()
	application := newTestApplication(t)
	server := NewServer(application, ":0")

	projectDir := filepath.Join(t.TempDir(), "export-project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	project, err := application.AgentChat().AddProject(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	created, err := application.AgentChat().CreateSession(project.ID, "Export Test", nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := application.AgentChat().ProjectRuntime(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := runtime.SessionStore.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.AppendWithMetadata(agentschema.UserMessage("Hello world"), session.MessageMetadata{MessageID: "u-1"}); err != nil {
		t.Fatal(err)
	}
	if err := sess.AppendWithMetadata(agentschema.AssistantMessage("Hi there!", nil), session.MessageMetadata{MessageID: "a-1", DisplayPhase: session.DisplayPhaseFinal}); err != nil {
		t.Fatal(err)
	}

	// Default format is Markdown.
	mdResp := ut.PerformRequest(server.engine.Engine, consts.MethodGet,
		fmt.Sprintf("/api/projects/%s/agent-chat/session/export?session_id=%s", project.ID, created.ID), nil)
	if mdResp.Code != consts.StatusOK {
		t.Fatalf("markdown export status = %d body=%s", mdResp.Code, mdResp.Body.String())
	}
	if ct := string(mdResp.Header().ContentType()); ct != "text/markdown; charset=utf-8" {
		t.Fatalf("markdown content-type = %q", ct)
	}
	if !bytes.Contains(mdResp.Body.Bytes(), []byte("Hello world")) || !bytes.Contains(mdResp.Body.Bytes(), []byte("Hi there!")) {
		t.Fatalf("markdown export missing messages: %s", mdResp.Body.String())
	}

	// format=jsonl returns NDJSON starting with session header and all entries.
	jsonlResp := ut.PerformRequest(server.engine.Engine, consts.MethodGet,
		fmt.Sprintf("/api/projects/%s/agent-chat/session/export?session_id=%s&format=jsonl", project.ID, created.ID), nil)
	if jsonlResp.Code != consts.StatusOK {
		t.Fatalf("jsonl export status = %d body=%s", jsonlResp.Code, jsonlResp.Body.String())
	}
	if ct := string(jsonlResp.Header().ContentType()); ct != "application/x-ndjson; charset=utf-8" {
		t.Fatalf("jsonl content-type = %q", ct)
	}
	rawLines := bytes.Split(bytes.TrimSpace(jsonlResp.Body.Bytes()), []byte("\n"))
	if len(rawLines) != 3 {
		t.Fatalf("jsonl export lines = %d, want 3:\n%s", len(rawLines), jsonlResp.Body.String())
	}
	var hdr map[string]any
	if err := json.Unmarshal(rawLines[0], &hdr); err != nil || hdr["type"] != "session" || hdr["id"] != created.ID {
		t.Fatalf("jsonl export header = %s err=%v", rawLines[0], err)
	}

	// Invalid format returns 400.
	badResp := ut.PerformRequest(server.engine.Engine, consts.MethodGet,
		fmt.Sprintf("/api/projects/%s/agent-chat/session/export?session_id=%s&format=xml", project.ID, created.ID), nil)
	if badResp.Code != consts.StatusBadRequest {
		t.Fatalf("invalid format status = %d, want 400", badResp.Code)
	}
}
