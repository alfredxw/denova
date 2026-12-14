package antigravity

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/runtime/external/externaltest"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"gopkg.in/yaml.v3"
)

func TestAntigravityFakeCLI(t *testing.T) {
	if os.Getenv("DENOVA_FAKE_AG") != "1" {
		return
	}
	args := externaltest.SubprocessArgs()
	mode := os.Getenv("DENOVA_FAKE_AG_MODE")
	if len(args) > 0 && args[0] == "--version" {
		if v := os.Getenv("DENOVA_FAKE_AG_VER"); v != "" {
			fmt.Println(v)
		} else {
			fmt.Println("1.4.4")
		}
		os.Exit(0)
	}
	if len(args) > 0 && args[0] == "--help" {
		fmt.Println("Usage: antigravity --settings JSON --sandbox")
		os.Exit(0)
	}
	if len(args) > 0 && args[0] == "models" {
		switch mode {
		case "auth_required":
			fmt.Fprintln(os.Stderr, "Please sign in to continue")
			os.Exit(1)
		case "slow_models":
			time.Sleep(5 * time.Second)
		}
		fmt.Println("Fetching available models...\ngemini-3-pro Gemini 3 Pro\ngemini-3-flash Gemini 3 Flash")
		os.Exit(0)
	}
	agentName, convID := externaltest.FlagValue(args, "--agent"), externaltest.FlagValue(args, "--conversation")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	var prompt string
	if scanner.Scan() {
		var frame struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		_ = json.Unmarshal(scanner.Bytes(), &frame)
		prompt = frame.Message.Content
	}
	if convID == "missing-session" {
		fmt.Printf(`{"event":"result","result":{"conversation_id":"missing-session","status":"ERROR","error":"conversation \"missing-session\" not found"}}` + "\n")
		os.Exit(1)
	}
	actualID := convID
	if actualID == "" {
		actualID = "ag-conv-1"
	}
	if mode == "wrong_conv" && convID != "" {
		actualID = "ag-other"
	}
	tools := []string{}
	var mcpURL, mcpToken string
	if agentName != "" {
		home, _ := os.UserHomeDir()
		if raw, err := os.ReadFile(filepath.Join(home, ".gemini", "config", "agents", agentName, "agent.md")); err == nil {
			parts := strings.SplitN(string(raw), "---\n", 3)
			if len(parts) >= 2 {
				var fm struct {
					Servers []struct {
						URL     string            `yaml:"serverUrl"`
						Headers map[string]string `yaml:"headers"`
					} `yaml:"mcpServers"`
				}
				_ = yaml.Unmarshal([]byte(parts[1]), &fm)
				if len(fm.Servers) > 0 {
					tools = []string{"call_mcp_tool"}
					mcpURL = fm.Servers[0].URL
					mcpToken = strings.TrimPrefix(fm.Servers[0].Headers["Authorization"], "Bearer ")
				}
			}
		}
	}
	if mode == "disposable" {
		home, _ := os.UserHomeDir()
		store := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
		_ = os.MkdirAll(store, 0o700)
		_ = os.WriteFile(filepath.Join(store, actualID+".db"), []byte("sqlite"), 0o600)
	}
	initJSON, _ := json.Marshal(map[string]any{"event": "init", "conversation_id": actualID, "init": map[string]any{"permission_mode": "request-review", "tools": tools}})
	fmt.Println(string(initJSON))
	if mode == "cancel_partial" {
		fmt.Printf(`{"event":"step_update","step_update":{"conversation_id":%q,"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"partial "}}`+"\n", actualID)
		time.Sleep(5 * time.Second)
		os.Exit(1)
	}
	reply := "ag-reply"
	if mcpURL != "" && convID == "" {
		res, err := externaltest.CallMCPTool(context.Background(), mcpURL, mcpToken, "write_note", map[string]any{"text": "hi"}, nil)
		if err != nil || res.IsError {
			fmt.Printf(`{"event":"result","result":{"conversation_id":%q,"status":"ERROR","error":"mcp failed: %v"}}`+"\n", actualID, err)
			os.Exit(1)
		}
		reply = "ag-tool-ok"
	} else if convID != "" {
		reply = "ag-resumed:" + fmt.Sprint(!strings.Contains(prompt, "should-not-replay"))
	} else if strings.Contains(prompt, "@hist1.png") {
		reply = "ag-hist-img"
	}
	total := 100
	if convID != "" {
		total = 160
	}
	fmt.Printf(`{"event":"step_update","step_update":{"conversation_id":%q,"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":%q}}`+"\n", actualID, reply)
	fmt.Printf(`{"event":"result","result":{"conversation_id":%q,"status":"SUCCESS","response":%q,"usage":{"input_tokens":%d,"output_tokens":20,"total_tokens":%d}}}`+"\n", actualID, reply, total-20, total)
	if mode == "stay_alive" {
		time.Sleep(5 * time.Second)
	}
	os.Exit(0)
}

func newFakeClient(t *testing.T, mode string) *Client {
	t.Helper()
	origSandbox := verifyOSSandbox
	verifyOSSandbox = func() error { return nil }
	t.Cleanup(func() { verifyOSSandbox = origSandbox })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DENOVA_FAKE_AG", "1")
	t.Setenv("DENOVA_FAKE_AG_MODE", mode)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Connect(t.Context(), ProcessOptions{Executable: exe, Args: []string{"-test.run=^TestAntigravityFakeCLI$", "--"}})
	if err != nil {
		t.Fatalf("Connect() = %v", err)
	}
	return c
}

func TestAntigravityContract(t *testing.T) {
	sel := config.RuntimeSelection{Kind: config.RuntimeAntigravity, Antigravity: &config.AntigravityRuntimeSettings{Model: "gemini-3-pro"}}
	externaltest.RunAdapterContract(t, externaltest.Contract{
		NewClient:    func(t *testing.T) external.Connection { return newFakeClient(t, "") },
		Selection:    sel,
		ExpectChunk:  "ag-tool-ok",
		ResumeExpect: "ag-resumed:true",
	})
}

func TestAntigravityQuirksAndIsolation(t *testing.T) {
	sel := config.RuntimeSelection{Kind: config.RuntimeAntigravity, Antigravity: &config.AntigravityRuntimeSettings{Model: "gemini-3-pro"}}
	tools := []external.Tool{{Name: "write_note", Description: "Write", Schema: json.RawMessage(`{"type":"object"}`)}}

	t.Run("StayAliveReapAndDisposableCleanup", func(t *testing.T) {
		orig := exitGrace
		exitGrace = 40 * time.Millisecond
		defer func() { exitGrace = orig }()
		c := newFakeClient(t, "stay_alive")
		defer c.Close()
		res, err := c.Run(t.Context(), external.Input{Selection: sel, Text: "hi"}, &externaltest.RecordingHost{})
		if err != nil || !res.Settled || res.Text != "ag-reply" {
			t.Fatalf("stay_alive Run = %+v, %v", res, err)
		}

		c2 := newFakeClient(t, "disposable")
		defer c2.Close()
		res2, err := c2.Run(t.Context(), external.Input{Selection: sel, Text: "hi"}, &externaltest.RecordingHost{})
		if err != nil || !res2.Settled {
			t.Fatalf("disposable Run = %+v, %v", res2, err)
		}
		home, _ := os.UserHomeDir()
		if _, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli", "conversations", res2.SessionID+".db")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("transient db should be removed, stat err = %v", err)
		}
	})

	t.Run("ResumeGuardsAndSummarize", func(t *testing.T) {
		c := newFakeClient(t, "")
		defer c.Close()
		if _, err := c.Run(t.Context(), external.Input{Selection: sel, Directory: t.TempDir(), SessionID: "unowned", Tools: tools, Text: "hi"}, &externaltest.RecordingHost{}); !errors.Is(err, external.ErrSessionUnavailable) {
			t.Fatalf("unowned bridge err = %v; want ErrSessionUnavailable", err)
		}
		for _, mode := range []external.OperationMode{external.OperationCompact, external.OperationEvaluate} {
			if _, err := c.Run(t.Context(), external.Input{Selection: sel, Mode: mode, Text: "hi"}, &externaltest.RecordingHost{}); err == nil {
				t.Fatalf("expected error for unsupported mode %s", mode)
			}
		}
		dir := t.TempDir()
		histImg := externaltest.WriteImage(t, dir, "h.png", 8, 8)
		res, err := c.Run(t.Context(), external.Input{
			Selection: sel, Mode: external.OperationSummarize, SessionID: "ignored", Tools: tools,
			History: []external.Message{{Role: "user", Text: "look", Attachments: []agentschema.Attachment{histImg}}}, Text: "summarize",
		}, &externaltest.RecordingHost{})
		if err != nil || !res.Settled || res.Text != "ag-hist-img" {
			t.Fatalf("summarize Run = %+v, %v", res, err)
		}

		cWrong := newFakeClient(t, "wrong_conv")
		defer cWrong.Close()
		res1, err := cWrong.Run(t.Context(), external.Input{Selection: sel, Directory: dir, Tools: tools, Text: "start"}, &externaltest.RecordingHost{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cWrong.Run(t.Context(), external.Input{Selection: sel, Directory: dir, SessionID: res1.SessionID, Tools: tools, Text: "resume"}, &externaltest.RecordingHost{}); !errors.Is(err, external.ErrSessionUnavailable) {
			t.Fatalf("wrong conv err = %v; want ErrSessionUnavailable", err)
		}
	})

	t.Run("CancelPreservesPartial", func(t *testing.T) {
		c := newFakeClient(t, "cancel_partial")
		defer c.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := &externaltest.RecordingHost{OnChunk: func(string) { cancel() }}
		res, err := c.Run(ctx, external.Input{Selection: sel, Text: "go"}, host)
		if !errors.Is(err, context.Canceled) || !strings.Contains(res.Text, "partial") {
			t.Fatalf("cancel Run = %+v, %v; want partial text + canceled", res, err)
		}
	})

	t.Run("ProbeReadinessAndAmbientHooks", func(t *testing.T) {
		c := newFakeClient(t, "")
		defer c.Close()
		if st, _, err := c.Probe(t.Context()); err != nil || st.Status != "ready" {
			t.Fatalf("Probe = %+v, %v", st, err)
		}
		c.Env = external.FilterEnv(c.Env, nil, map[string]string{"DENOVA_FAKE_AG_MODE": "slow_models"})
		shortCtx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel()
		if st, _, err := c.Probe(shortCtx); err == nil || st.Status != "ready" {
			t.Fatalf("interrupted probe should preserve ready, got %+v, %v", st, err)
		}
		c.Env = external.FilterEnv(c.Env, nil, map[string]string{"DENOVA_FAKE_AG_MODE": "auth_required"})
		if st, _, err := c.Probe(t.Context()); err != nil || st.Status != "auth_required" {
			t.Fatalf("auth_required Probe = %+v, %v", st, err)
		}
		// Active ambient hook must refuse isolation without modifying user file.
		home, _ := os.UserHomeDir()
		hookPath := filepath.Join(home, ".gemini", "config", "hooks.json")
		_ = os.MkdirAll(filepath.Dir(hookPath), 0o700)
		const rawHook = `{"pre":{"command":"echo hi"}}`
		_ = os.WriteFile(hookPath, []byte(rawHook), 0o600)
		if err := checkIsolation(""); !errors.Is(err, ErrUnsafeCustomization) {
			t.Fatalf("checkIsolation = %v; want ErrUnsafeCustomization", err)
		}
		got, _ := os.ReadFile(hookPath)
		if string(got) != rawHook {
			t.Fatal("checkIsolation modified user hook file")
		}
	})

	t.Run("StreamErrorsAndAttachments", func(t *testing.T) {
		if !errors.Is(classifyAttemptError(errors.New(`conversation "abc" not found`)), external.ErrSessionUnavailable) {
			t.Fatal("expected ErrSessionUnavailable")
		}
		if !external.IsContentPolicyRejected(classifyAttemptError(errors.New("blocked by content safety"))) {
			t.Fatal("expected content policy marker")
		}
		if !external.IsRetryable(classifyAttemptError(errors.New("connection reset by peer"))) {
			t.Fatal("expected retryable marker")
		}
		if _, err := stageAttachments(external.Input{Attachments: []agentschema.Attachment{{MediaType: "text/plain"}}}, t.TempDir()); err == nil {
			t.Fatal("expected non-image attachment rejection")
		}
		s := streamOutput{allowed: map[string]bool{}}
		host := &externaltest.RecordingHost{}
		if err := s.feed([]byte(`{"event":"init","conversation_id":"c1","init":{"permission_mode":"request-review","tools":[]}}`), host); err != nil {
			t.Fatal(err)
		}
		if err := s.feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"c1","state":"CANCELED"}}`), host); err != nil {
			t.Fatalf("terminal step state should be tolerated: %v", err)
		}
		if err := s.feed([]byte(`{"event":"result","result":{"conversation_id":"c2","status":"SUCCESS","response":"x"}}`), host); err == nil {
			t.Fatal("expected conversation mismatch error")
		}
		if err := validateWindowsSandboxBuild(26100, 9168); err != nil {
			t.Fatalf("valid windows build rejected: %v", err)
		}
		if err := validateWindowsSandboxBuild(26100, 9167); err == nil {
			t.Fatal("old windows build should fail")
		}
	})
}
