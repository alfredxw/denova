package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/runtime/external/externaltest"
	"denova/internal/hostruntime"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestClaudeFakeCLI(t *testing.T) {
	if os.Getenv("DENOVA_FAKE_CLAUDE") != "1" {
		return
	}
	args, mode := externaltest.SubprocessArgs(), os.Getenv("DENOVA_FAKE_CLAUDE_MODE")
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("2.1.320 (Claude Code)")
		os.Exit(0)
	}
	if len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
		fmt.Printf(`{"loggedIn":%t}`+"\n", mode != "auth_required")
		os.Exit(0)
	}
	mcpPath, resumeID, toolsFlag := externaltest.FlagValue(args, "--mcp-config"), externaltest.FlagValue(args, "--resume"), externaltest.FlagValue(args, "--tools")
	if resumeID == "missing-session" {
		fmt.Fprintf(os.Stderr, "No conversation found with session ID: %s\n", resumeID)
		os.Exit(1)
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	var first map[string]any
	if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &first) != nil {
		os.Exit(1)
	}
	if first["type"] == "control_request" {
		reqID, _ := first["request_id"].(string)
		if reqID == "models" {
			fmt.Println(`{"type":"control_response","response":{"request_id":"models","subtype":"success","response":{"models":[{"value":"claude-sonnet-4-6","displayName":"Claude Sonnet 4.6","supportedEffortLevels":["low","medium","high"],"defaultEffort":"medium"}]}}}`)
			os.Exit(0)
		}
		fmt.Printf(`{"type":"control_response","response":{"request_id":%q,"subtype":"success","response":{}}}`+"\n", reqID)
		if !scanner.Scan() {
			os.Exit(1)
		}
	}
	var mcpURL, mcpToken string
	if mcpPath != "" && !strings.HasPrefix(mcpPath, "{") {
		if raw, err := os.ReadFile(mcpPath); err == nil {
			cfg, _ := external.DecodeJSON[struct {
				Servers map[string]struct {
					URL     string
					Headers map[string]string
				} `json:"mcpServers"`
			}](raw)
			if srv, ok := cfg.Servers["denova"]; ok {
				mcpURL, mcpToken = srv.URL, strings.TrimPrefix(srv.Headers["Authorization"], "Bearer ")
			}
		}
	}
	exposed := []string{}
	if toolsFlag != "" {
		exposed = append(exposed, strings.Split(toolsFlag, ",")...)
	}
	if mcpURL != "" && mode != "compact" {
		exposed = append(exposed, "mcp__denova__write_note")
	}
	sid := resumeID
	if sid == "" {
		sid = "claude-sess-1"
	}
	initJSON, _ := json.Marshal(map[string]any{"type": "system", "subtype": "init", "session_id": sid, "tools": exposed})
	fmt.Println(string(initJSON))

	switch mode {
	case "steer":
		fmt.Println(`{"type":"stream_event","session_id":"claude-sess-1","event":{"type":"message_start","message":{"id":"m1"}}}`)
		fmt.Println(`{"type":"stream_event","session_id":"claude-sess-1","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"first "}}}`)
		if scanner.Scan() {
			steered, _ := external.DecodeJSON[struct{ UUID string }](scanner.Bytes())
			fmt.Println(`{"type":"result","subtype":"success","session_id":"claude-sess-1","result":"first ","usage":{"input_tokens":10,"output_tokens":5}}`)
			fmt.Printf(`{"type":"user","session_id":"claude-sess-1","uuid":%q,"isReplay":true,"message":{"content":"steered"}}`+"\n", steered.UUID)
			fmt.Println(`{"type":"stream_event","session_id":"claude-sess-1","event":{"type":"message_start","message":{"id":"m2"}}}`)
			fmt.Println(`{"type":"stream_event","session_id":"claude-sess-1","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"redirected"}}}`)
			fmt.Println(`{"type":"result","subtype":"success","session_id":"claude-sess-1","result":"redirected","usage":{"input_tokens":12,"output_tokens":6}}`)
		}
		os.Exit(0)
	case "compact":
		fmt.Printf(`{"type":"system","subtype":"compact_boundary","session_id":%q,"uuid":"cb-1"}`+"\n", sid)
		fmt.Printf(`{"type":"result","subtype":"success","session_id":%q,"result":"compacted","usage":{"input_tokens":5,"output_tokens":2}}`+"\n", sid)
		os.Exit(0)
	case "native_control":
		fmt.Println(`{"type":"control_request","request_id":"req-elicit","request":{"subtype":"elicitation","mode":"form","message":"Provide tag","requested_schema":{"type":"object","properties":{"tag":{"type":"string"}},"required":["tag"]}}}`)
		if scanner.Scan() {
			cr, _ := external.DecodeJSON[struct {
				Response struct{ Response struct{ Action string } }
			}](scanner.Bytes())
			fmt.Printf(`{"type":"result","subtype":"success","session_id":%q,"result":"elicit:%s","usage":{"input_tokens":5,"output_tokens":2}}`+"\n", sid, cr.Response.Response.Action)
		}
		os.Exit(0)
	}
	reply := "claude-resumed"
	if mcpURL != "" && resumeID == "" {
		res, err := externaltest.CallMCPTool(context.Background(), mcpURL, mcpToken, "write_note", map[string]any{"text": "hi"}, mcp.Meta{"claudecode/toolUseId": "tu-1"})
		if err != nil || res.IsError {
			fmt.Printf(`{"type":"result","subtype":"error","is_error":true,"session_id":%q,"result":"mcp failed"}`+"\n", sid)
			os.Exit(1)
		}
		reply = "claude-tool-ok"
	}
	fmt.Printf(`{"type":"stream_event","session_id":%q,"event":{"type":"message_start","message":{"id":"msg-1"}}}`+"\n", sid)
	fmt.Printf(`{"type":"stream_event","session_id":%q,"event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}}`+"\n", sid, reply)
	fmt.Printf(`{"type":"assistant","session_id":%q,"uuid":"w-1","message":{"id":"msg-1","content":[{"type":"text","text":%q}]}}`+"\n", sid, reply)
	fmt.Printf(`{"type":"result","subtype":"success","session_id":%q,"result":%q,"usage":{"input_tokens":20,"cache_read_input_tokens":5,"output_tokens":10}}`+"\n", sid, reply)
	os.Exit(0)
}

func newFakeClient(t *testing.T, mode string) *Client {
	t.Helper()
	t.Setenv("DENOVA_FAKE_CLAUDE", "1")
	t.Setenv("DENOVA_FAKE_CLAUDE_MODE", mode)
	return externaltest.MustV(Connect(t.Context(), ProcessOptions{Launch: hostruntime.ClaudeLaunch{Executable: externaltest.MustV(os.Executable())(t), Args: []string{"-test.run=^TestClaudeFakeCLI$", "--"}}}))(t)
}

func TestClaudeContract(t *testing.T) {
	externaltest.RunAdapterContract(t, externaltest.Contract{
		NewClient:   func(t *testing.T) external.Connection { return newFakeClient(t, "") },
		Selection:   config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "claude-sonnet-4-6", Effort: "medium"}},
		ExpectChunk: "claude-tool-ok", ResumeExpect: "claude-resumed",
	})
}

func TestClaudeProtocolQuirks(t *testing.T) {
	sel, tools := config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "claude-sonnet-4-6"}}, externaltest.StdTools()
	t.Run("LiveSteeringCommitsBeforeNewReply", func(t *testing.T) {
		c := newFakeClient(t, "steer")
		defer c.Close()
		committed := false
		ctx, delivered := externaltest.OneShotSteer(t.Context(), "redirect", func() { t.Error("unexpected interrupt during live steer") })
		host := &externaltest.RecordingHost{
			OnSteer: func(_ context.Context, g external.Guidance) (external.PreparedSteer, error) {
				if !g.StartsNewReply {
					t.Error("Claude steering should start a new reply")
				}
				return external.PreparedSteer{Input: external.Input{Text: g.Request.Message}, Commit: func(context.Context) error { committed = true; return nil }}, nil
			},
		}
		res := externaltest.MustV(c.Run(ctx, external.Input{Selection: sel, Directory: t.TempDir(), Tools: tools, Text: "go"}, host))(t)
		if !res.Settled || !committed || !*delivered || !strings.Contains(res.Text, "redirected") || res.Usage == nil || res.Usage.TotalTokens != 33 {
			t.Fatalf("steer Run = %+v committed=%v delivered=%v", res, committed, *delivered)
		}
	})

	t.Run("CompactionAndNativeElicitation", func(t *testing.T) {
		c := newFakeClient(t, "compact")
		defer c.Close()
		host := &externaltest.RecordingHost{}
		if res := externaltest.MustV(c.Run(t.Context(), external.Input{Selection: sel, Mode: external.OperationCompact, SessionID: "s1", Directory: t.TempDir()}, host))(t); !res.Settled {
			t.Fatalf("compact Run = %+v", res)
		}
		if !func() bool {
			for _, e := range host.Events {
				if e.Type == "context_compaction" && e.DataString("status") == "completed" {
					return true
				}
			}
			return false
		}() {
			t.Fatalf("expected context_compaction event, got %+v", host.Events)
		}
		cElicit := newFakeClient(t, "native_control")
		defer cElicit.Close()
		askHost := &externaltest.RecordingHost{OnCall: func(context.Context, external.ToolCall) (external.ToolResult, error) {
			return external.ToolResult{Success: true, Text: externaltest.AskAnswerJSON("v1")}, nil
		}}
		if res := externaltest.MustV(cElicit.Run(t.Context(), external.Input{Selection: sel, Directory: t.TempDir(), Tools: tools, Text: "go"}, askHost))(t); res.Text != "elicit:accept" {
			t.Fatalf("elicitation Run = %+v", res)
		}
	})

	t.Run("PlanTrackingStreamBlocksAndEnv", func(t *testing.T) {
		host := &externaltest.RecordingHost{}
		out := streamOutput{tools: map[string]bool{"TaskCreate": true, "TaskUpdate": true}, native: &external.NativeObserver{Host: host}}
		for _, line := range []string{
			`{"type":"system","subtype":"init","session_id":"s1","tools":["TaskCreate","TaskUpdate"]}`,
			`{"type":"assistant","uuid":"u1","message":{"id":"m1","content":[{"type":"tool_use","id":"c1","name":"TaskCreate","input":{"subject":"Draft"}}]}}`,
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c1","content":"ok"}]},"tool_use_result":{"task":{"id":"1","subject":"Draft"}}}`,
			`{"type":"assistant","uuid":"u2","message":{"id":"m2","content":[{"type":"tool_use","id":"c2","name":"TaskUpdate","input":{"taskId":"1","status":"completed"}}]}}`,
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c2","content":"ok"}]},"tool_use_result":{"success":true,"updatedFields":["status"]}}`,
		} {
			externaltest.Must(t, out.feed([]byte(line), host))
		}
		if res := out.result(); res.Plan == nil || len(res.Plan.Items) != 1 || res.Plan.Items[0].Status != agentevent.TodoCompleted {
			t.Fatalf("plan = %+v", res.Plan)
		}
		env := apiEnvironment([]string{"PATH=/bin", "ANTHROPIC_API_KEY=old", "CLAUDE_CODE_USE_BEDROCK=1"}, config.ResolvedModelSettings{
			BaseURL: "https://api.example.com/v1", Model: "custom-model", APIKey: "new-key", Headers: map[string]string{"X-Test": "1"},
		})
		if external.EnvValue(env, "ANTHROPIC_BASE_URL") != "https://api.example.com" || external.EnvValue(env, "ANTHROPIC_API_KEY") != "new-key" || external.EnvValue(env, "CLAUDE_CODE_USE_BEDROCK") != "" || external.EnvValue(env, "ANTHROPIC_CUSTOM_HEADERS") != "X-Test: 1" {
			t.Fatalf("unexpected apiEnvironment: %v", env)
		}
		gameArgs, gameTools := nativeArguments(external.Input{Mode: external.OperationTurn, AgentKind: config.AgentKindInteractiveStory})
		if !slices.Contains(gameArgs, "--strict-mcp-config") || slices.Contains(gameTools, "AskUserQuestion") || slices.Contains(gameTools, "Bash") {
			t.Fatalf("game nativeArguments leaked tools: args=%v tools=%v", gameArgs, gameTools)
		}
		img := externaltest.WriteImage(t, t.TempDir(), "e.png", 32, 32)
		if sz := externaltest.MustV((&Client{apiModel: "claude-sonnet-4-6"}).InputEstimator(external.Input{Selection: sel}).Estimate([]*agentschema.Message{agentschema.UserMessageWithAttachments("hi", []agentschema.Attachment{img})}, nil))(t); sz.Tokens <= 0 {
			t.Fatalf("InputEstimator = %+v", sz)
		}
		cAuth := newFakeClient(t, "auth_required")
		defer cAuth.Close()
		if st := externaltest.MustV(cAuth.Check(t.Context()))(t); st.Status != "auth_required" {
			t.Fatalf("Check(auth_required) = %+v", st)
		}
	})
}
