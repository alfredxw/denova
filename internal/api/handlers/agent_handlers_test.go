package handlers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/runtime/external/claude"
	"denova/internal/agents/runtime/external/codex"
	appsvc "denova/internal/app"
	"denova/internal/project"
)

type historyErrorModel struct{}

func (historyErrorModel) Generate(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return nil, fmt.Errorf("history validation must not call the model")
}
func (historyErrorModel) Stream(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	return nil, fmt.Errorf("history validation must not call the model")
}

func TestAgentAskChatPreparationAndCommandErrors(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
		code   string
	}{
		{fmt.Errorf("approval validation: %w", agentschema.ErrDefinitionMismatch), 409, "agent_runtime.definition_mismatch"},
		{fmt.Errorf("unknown approval choice: %w", agentschema.ErrInvalidInteractionResponse), 400, "agent_runtime.invalid_ask_answer"},
		{errors.New("persist approval: disk full"), 500, "agent_runtime.ask_failed"},
	} {
		c := newLocaleCtx("zh-CN")
		writeAskResolutionError(context.Background(), c, tt.err)
		if b := decodeCtxJSON[agentRuntimeErrorResponse](t, c); c.Response.StatusCode() != tt.status || b.Code != tt.code || b.Details["detail"] == "" {
			t.Fatalf("ask error: status=%d body=%+v", c.Response.StatusCode(), b)
		}
	}

	for locale, want := range map[string]string{
		"": "上一轮已暂停，请继续生成或放弃该轮后再发送", "zh-CN": "上一轮已暂停，请继续生成或放弃该轮后再发送",
		"en-US": "The previous turn is paused; resume or discard it before sending",
	} {
		c := newLocaleCtx(locale)
		(&Handlers{}).writeChatPreparationError(c, fmt.Errorf("suspend: %w", appsvc.ErrAgentOperationPaused))
		if b := decodeCtxJSON[agentRuntimeErrorResponse](t, c); c.Response.StatusCode() != 409 || b.Code != "agent_runtime.operation_paused" || b.Error != want {
			t.Fatalf("paused %q: status=%d body=%+v", locale, c.Response.StatusCode(), b)
		}
	}

	owner, err := agent.New(context.Background(), agent.Definition{Name: "history-test", Model: historyErrorModel{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	sess, err := owner.Session(context.Background(), agentsession.Named("broken"))
	if err != nil {
		t.Fatal(err)
	}
	histErr := sess.LoadCanonicalMessages(context.Background(), []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "missing", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}}),
		agentschema.UserMessage("continue"),
	})
	if histErr == nil {
		t.Fatal("incomplete historical tool batch was accepted")
	}
	for locale, want := range map[string]string{
		"zh-CN": "当前会话或故事分支的历史记录异常，暂时无法继续。原始记录已保留，你仍可使用其他会话或分支。",
		"en-US": "This conversation or story branch cannot continue because its history is invalid. The original records are preserved. Other conversations and branches remain available.",
	} {
		c := newLocaleCtx(locale)
		(&Handlers{}).writeChatPreparationError(c, fmt.Errorf("prepare conversation: %w", histErr))
		if b := decodeCtxJSON[agentRuntimeErrorResponse](t, c); c.Response.StatusCode() != 409 || b.Code != "agent_runtime.invalid_history" || b.Error != want {
			t.Fatalf("history rejection: status=%d body=%+v", c.Response.StatusCode(), b)
		}
	}

	for locale, want := range map[string]string{"zh-CN": "当前引擎不支持此操作或参数。", "en-US": "This runtime does not support the requested operation or parameters."} {
		c := newLocaleCtx(locale)
		(&Handlers{}).writeAgentCommandError(context.Background(), c, fmt.Errorf("suspend: %w", conversationconfig.ErrRuntimeCapabilityUnsupported), "external-test")
		if b := decodeCtxJSON[agentRuntimeErrorResponse](t, c); c.Response.StatusCode() != 400 || b.Code != "agent_runtime.capability_unsupported" || b.Error != want || b.Details["target_operation_id"] != "external-test" {
			t.Fatalf("unsupported capability: %d %s", c.Response.StatusCode(), c.Response.Body())
		}
	}
	for input, want := range map[string]appsvc.CommandKind{
		"steer": appsvc.CommandSteer, "follow_up": appsvc.CommandFollowUp, "next_turn": appsvc.CommandNextTurn,
		"abort": appsvc.CommandAbort, "steer_queued": appsvc.CommandSteerQueued, "cancel_queued": appsvc.CommandCancelQueued,
	} {
		if got, err := writingAgentCommandKind(input); err != nil || got != want {
			t.Fatalf("writingAgentCommandKind(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if got, err := writingAgentCommandKind("queue"); err == nil {
		t.Fatalf("writingAgentCommandKind(queue) = %q, want error", got)
	}
}

func TestAgentChatOnlySessionDeletionAndRuntimeVersionErrors(t *testing.T) {
	root := t.TempDir()
	application, err := appsvc.New(context.Background(), &config.Config{
		OpenAIModel: "test-model", NovaDir: root, Workspace: root, OpenAIBaseURL: "http://127.0.0.1:1/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(application.Close)
	h := &Handlers{app: application}
	for locale, want := range map[string]string{
		"zh-CN": "不能删除当前项目的唯一会话。", "en-US": "The only conversation in this project cannot be deleted.",
	} {
		c := newLocaleCtx(locale)
		c.Request.Header.Set("Content-Type", "application/json")
		c.Request.SetBodyString(fmt.Sprintf(`{"session_id":%q}`, application.Session().ID))
		c.Set(projectScopeContextKey, project.Layout{ProjectID: application.ProjectID()})
		h.HandleAgentChatSessionDelete(context.Background(), c)
		if b := decodeCtxJSON[agentRuntimeErrorResponse](t, c); c.Response.StatusCode() != 409 || b.Code != "api.session.onlySession" || b.Error != want {
			t.Fatalf("delete rejection: status=%d body=%+v", c.Response.StatusCode(), b)
		}
	}

	for _, p := range []struct {
		name, min, cmd string
		err            error
	}{
		{"Codex CLI", codex.MinimumVersion, "codex update", codex.ErrVersionUnsupported},
		{"Claude Code", claude.MinimumVersion, "claude update", claude.ErrVersionUnsupported},
	} {
		for _, locale := range []string{"zh-CN", "en-US"} {
			for _, ep := range []string{"engine", "conversation"} {
				c := newLocaleCtx(locale)
				err := fmt.Errorf("connect runtime: %w", p.err)
				if ep == "engine" {
					writeEngineError(context.Background(), c, err)
				} else {
					writeConversationConfigError(c, err)
				}
				body := decodeCtxJSON[struct{ Error string }](t, c)
				if c.Response.StatusCode() != 503 {
					t.Fatalf("status = %d", c.Response.StatusCode())
				}
				for _, want := range []string{p.name, p.min, p.cmd} {
					if !strings.Contains(body.Error, want) {
						t.Fatalf("error %q missing %q", body.Error, want)
					}
				}
			}
		}
	}
}
