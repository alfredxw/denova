package api

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/cloudwego/hertz/pkg/common/ut"

	"denova/config"
	runtimeapp "denova/internal/app"
)

func newTestApplication(t *testing.T) *runtimeapp.App {
	t.Helper()
	root := t.TempDir()
	application, err := runtimeapp.New(context.Background(), &config.Config{
		OpenAIModel: "test-model", NovaDir: root, Workspace: root, ResumeLastWorkspace: false,
		OpenAIBaseURL: "http://127.0.0.1:1/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(application.Close)
	return application
}

func activeWritingSessionID(t *testing.T, application *runtimeapp.App) string {
	t.Helper()
	projectID := application.ProjectID()
	projects := application.AgentChat().Projects(projectID)
	if len(projects) > 0 && len(projects[0].Sessions) > 0 {
		return projects[0].Sessions[0].ID
	}
	created, err := application.AgentChat().CreateSession(projectID, "test-session", nil)
	if err != nil {
		t.Fatal(err)
	}
	return created.ID
}

func agentChatBasePath(application *runtimeapp.App) string {
	return "/api/projects/" + application.ProjectID() + "/agent-chat"
}

func performJSONRequest(t *testing.T, server *Server, method, path string, body any) *ut.ResponseRecorder {
	t.Helper()
	var requestBody *ut.Body
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		requestBody = &ut.Body{Body: bytes.NewReader(data), Len: len(data)}
	}
	return ut.PerformRequest(server.engine.Engine, method, path, requestBody, ut.Header{Key: "Content-Type", Value: "application/json"})
}

func decodeResponse(t *testing.T, data []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatalf("decode response: %v body=%s", err, string(data))
	}
}
