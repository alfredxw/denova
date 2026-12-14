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
	agentchat "denova/internal/agents/chat"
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
	args := externaltest.SubprocessArgs()
	mode := os.Getenv("DENOVA_FAKE_CLAUDE_MODE")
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
	// Handle initialize control_request first (used by Models and OperationTurn).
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
			var cfg struct {
				Servers map[string]struct {
					URL     string            `json:"url"`
					Headers map[string]string `json:"headers"`
				} `json:"mcpServers"`
			}
			_ = json.Unmarshal(raw, &cfg)
			if srv, ok := cfg.Servers["denova"]; ok {
				mcpURL = srv.URL
				mcpToken = strings.TrimPrefix(srv.Headers["Authorization"], "Bearer ")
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

	if mode == "steer" {
		fmt.Println(`{"type":"stream_event","session_id":"claude-sess-1","event":{"type":"message_start","message":{"id":"m1"}}}`)
		fmt.Println(`{"type":"stream_event","session_id":"claude-sess-1","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"first "}}}`)
		// Wait for steered user frame: turn 1 result closes turn 1 while pending steer is queued, then replay starts turn 2.
		if scanner.Scan() {
			var steered struct {
				UUID     string `json:"uuid"`
				Priority string `json:"priority"`
			}
			_ = json.Unmarshal(scanner.Bytes(), &steered)
			fmt.Println(`{"type":"result","subtype":"success","session_id":"claude-sess-1","result":"first ","usage":{"input_tokens":10,"output_tokens":5}}`)
			fmt.Printf(`{"type":"user","session_id":"claude-sess-1","uuid":%q,"isReplay":true,"message":{"content":"steered"}}`+"\n", steered.UUID)
			fmt.Println(`{"type":"stream_event","session_id":"claude-sess-1","event":{"type":"message_start","message":{"id":"m2"}}}`)
			fmt.Println(`{"type":"stream_event","session_id":"claude-sess-1","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"redirected"}}}`)
			fmt.Println(`{"type":"result","subtype":"success","session_id":"claude-sess-1","result":"redirected","usage":{"input_tokens":12,"output_tokens":6}}`)
		}
		os.Exit(0)
	}
	if mode == "compact" {
		fmt.Printf(`{"type":"system","subtype":"compact_boundary","session_id":%q,"uuid":"cb-1"}`+"\n", sid)
		fmt.Printf(`{"type":"result","subtype":"success","session_id":%q,"result":"compacted","usage":{"input_tokens":5,"output_tokens":2}}`+"\n", sid)
		os.Exit(0)
	}
	if mode == "native_control" {
		fmt.Println(`{"type":"control_request","request_id":"req-elicit","request":{"subtype":"elicitation","mode":"form","message":"Provide tag","requested_schema":{"type":"object","properties":{"tag":{"type":"string"}},"required":["tag"]}}}`)
		if scanner.Scan() {
			var cr struct {
				Response struct {
					Response struct {
						Action string `json:"action"`
					} `json:"response"`
				} `json:"response"`
			}
			_ = json.Unmarshal(scanner.Bytes(), &cr)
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
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Connect(t.Context(), ProcessOptions{Launch: hostruntime.ClaudeLaunch{Executable: exe, Args: []string{"-test.run=^TestClaudeFakeCLI$", "--"}}})
	if err != nil {
		t.Fatalf("Connect() = %v", err)
	}
	return c
}

func TestClaudeContract(t *testing.T) {
	sel := config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "claude-sonnet-4-6", Effort: "medium"}}
	externaltest.RunAdapterContract(t, externaltest.Contract{
		NewClient:    func(t *testing.T) external.Connection { return newFakeClient(t, "") },
		Selection:    sel,
		ExpectChunk:  "claude-tool-ok",
		ResumeExpect: "claude-resumed",
	})
}

func TestClaudeProtocolQuirks(t *testing.T) {
	sel := config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "claude-sonnet-4-6"}}
	tools := []external.Tool{
		{Name: "ask", Description: "Ask", Schema: json.RawMessage(`{"type":"object"}`)},
		{Name: "write_note", Description: "Write", Schema: json.RawMessage(`{"type":"object"}`)},
	}

	t.Run("LiveSteeringCommitsBeforeNewReply", func(t *testing.T) {
		c := newFakeClient(t, "steer")
		defer c.Close()
		changed := make(chan struct{}, 1)
		changed <- struct{}{}
		sent, committed, delivered := false, false, false
		ctx := external.WithSteering(t.Context(), &external.Steering{
			Changed: changed,
			Next: func(context.Context) (external.Guidance, bool, error) {
				if sent {
					return external.Guidance{}, false, nil
				}
				sent = true
				return external.Guidance{Request: agentchat.ChatRequest{CommandID: "g1", Message: "redirect"}, Count: 1}, true, nil
			},
			Delivered: func(external.Guidance) { delivered = true },
			Interrupt: func() { t.Error("unexpected interrupt during live steer") },
		})
		host := &externaltest.RecordingHost{
			OnSteer: func(_ context.Context, g external.Guidance) (external.PreparedSteer, error) {
				if !g.StartsNewReply {
					t.Error("Claude steering should start a new reply")
				}
				return external.PreparedSteer{
					Input:  external.Input{Text: g.Request.Message},
					Commit: func(context.Context) error { committed = true; return nil },
				}, nil
			},
		}
		res, err := c.Run(ctx, external.Input{Selection: sel, Directory: t.TempDir(), Tools: tools, Text: "go"}, host)
		if err != nil || !res.Settled || !committed || !delivered || !strings.Contains(res.Text, "redirected") {
			t.Fatalf("steer Run = %+v, err=%v committed=%v delivered=%v", res, err, committed, delivered)
		}
		if res.Usage == nil || res.Usage.TotalTokens != 33 {
			t.Fatalf("usage should aggregate both steered turns: %+v", res.Usage)
		}
	})

	t.Run("CompactionAndNativeElicitation", func(t *testing.T) {
		c := newFakeClient(t, "compact")
		defer c.Close()
		host := &externaltest.RecordingHost{}
		res, err := c.Run(t.Context(), external.Input{Selection: sel, Mode: external.OperationCompact, SessionID: "s1", Directory: t.TempDir()}, host)
		if err != nil || !res.Settled {
			t.Fatalf("compact Run = %+v, %v", res, err)
		}
		foundCompact := false
		for _, e := range host.Events {
			if e.Type == "context_compaction" && e.DataString("status") == "completed" {
				foundCompact = true
			}
		}
		if !foundCompact {
			t.Fatalf("expected context_compaction event, got %+v", host.Events)
		}

		cElicit := newFakeClient(t, "native_control")
		defer cElicit.Close()
		askHost := &externaltest.RecordingHost{
			OnCall: func(_ context.Context, call external.ToolCall) (external.ToolResult, error) {
				return external.ToolResult{Success: true, Text: `{"schema":"ask.result.v1","id":"ask-1","status":"answered","answers":[{"question_id":"question_0","custom_input":"v1"}]}`}, nil
			},
		}
		res2, err := cElicit.Run(t.Context(), external.Input{Selection: sel, Directory: t.TempDir(), Tools: tools, Text: "go"}, askHost)
		if err != nil || res2.Text != "elicit:accept" {
			t.Fatalf("elicitation Run = %+v, %v; want elicit:accept", res2, err)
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
			if err := out.feed([]byte(line), host); err != nil {
				t.Fatalf("feed(%s) = %v", line, err)
			}
		}
		res := out.result()
		if res.Plan == nil || len(res.Plan.Items) != 1 || res.Plan.Items[0].Status != agentevent.TodoCompleted {
			t.Fatalf("plan = %+v; want 1 completed item", res.Plan)
		}

		// API environment strips ambient ANTHROPIC_* / CLAUDE_CODE_USE_* and injects model overrides.
		env := apiEnvironment([]string{"PATH=/bin", "ANTHROPIC_API_KEY=old", "CLAUDE_CODE_USE_BEDROCK=1"}, config.ResolvedModelSettings{
			BaseURL: "https://api.example.com/v1", Model: "custom-model", APIKey: "new-key", Headers: map[string]string{"X-Test": "1"},
		})
		if external.EnvValue(env, "ANTHROPIC_BASE_URL") != "https://api.example.com" ||
			external.EnvValue(env, "ANTHROPIC_API_KEY") != "new-key" ||
			external.EnvValue(env, "CLAUDE_CODE_USE_BEDROCK") != "" ||
			external.EnvValue(env, "ANTHROPIC_CUSTOM_HEADERS") != "X-Test: 1" {
			t.Fatalf("unexpected apiEnvironment: %v", env)
		}

		// Game turns strictly restrict MCP config and omit AskUserQuestion/Bash.
		gameArgs, gameTools := nativeArguments(external.Input{Mode: external.OperationTurn, AgentKind: config.AgentKindInteractiveStory})
		if !slices.Contains(gameArgs, "--strict-mcp-config") || slices.Contains(gameTools, "AskUserQuestion") || slices.Contains(gameTools, "Bash") {
			t.Fatalf("game nativeArguments leaked tools: args=%v tools=%v", gameArgs, gameTools)
		}
		img := externaltest.WriteImage(t, t.TempDir(), "e.png", 32, 32)
		if sz, err := (&Client{apiModel: "claude-sonnet-4-6"}).InputEstimator(external.Input{Selection: sel}).Estimate([]*agentschema.Message{agentschema.UserMessageWithAttachments("hi", []agentschema.Attachment{img})}, nil); err != nil || sz.Tokens <= 0 {
			t.Fatalf("InputEstimator = %+v, %v", sz, err)
		}
		// Auth required status check.
		cAuth := newFakeClient(t, "auth_required")
		defer cAuth.Close()
		if st, err := cAuth.Check(t.Context()); err != nil || st.Status != "auth_required" {
			t.Fatalf("Check(auth_required) = %+v, %v", st, err)
		}
	})
}
