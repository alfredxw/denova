package grok

import (
	"context"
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
	"github.com/pelletier/go-toml/v2"
)

func TestGrokFakeCLI(t *testing.T) {
	if os.Getenv("DENOVA_FAKE_GROK") != "1" {
		return
	}
	args := externaltest.SubprocessArgs()
	mode := os.Getenv("DENOVA_FAKE_GROK_MODE")
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("grok 1.0.70")
		os.Exit(0)
	}
	if len(args) > 0 && args[0] == "models" {
		switch mode {
		case "auth_required":
			fmt.Fprintln(os.Stderr, "not authenticated: Please sign in")
			os.Exit(1)
		case "slow_models":
			time.Sleep(5 * time.Second)
		}
		fmt.Println("Available models:\n* grok-code-fast-1\n- grok-4\nDefault model: grok-code-fast-1")
		os.Exit(0)
	}
	promptPath, resumeID := externaltest.FlagValue(args, "--prompt-file"), externaltest.FlagValue(args, "-r")
	promptRaw, _ := os.ReadFile(promptPath)
	home := os.Getenv("GROK_HOME")
	var mcpURL, mcpToken string
	if cfgRaw, err := os.ReadFile(filepath.Join(home, "config.toml")); err == nil {
		var cfg struct {
			Servers map[string]struct {
				URL     string            `toml:"url"`
				Headers map[string]string `toml:"headers"`
			} `toml:"mcp_servers"`
		}
		_ = toml.Unmarshal(cfgRaw, &cfg)
		if srv, ok := cfg.Servers["denova"]; ok {
			mcpURL = srv.URL
			mcpToken = strings.TrimPrefix(srv.Headers["Authorization"], "Bearer ")
		}
	}
	sid := resumeID
	if sid == "" {
		sid = "grok-sess-1"
	}
	reply := "grok-resumed"
	if mcpURL != "" && resumeID == "" {
		res, err := externaltest.CallMCPTool(context.Background(), mcpURL, mcpToken, "write_note", map[string]any{"text": "hi"}, nil)
		if err != nil || res.IsError {
			fmt.Printf(`{"type":"error","message":"mcp failed: %v"}`+"\n", err)
			os.Exit(1)
		}
		if strings.HasSuffix(promptPath, ".json") && strings.Contains(string(promptRaw), `"mimeType":"image/jpeg"`) {
			reply = "grok-tool-img-ok"
		} else {
			reply = "grok-tool-ok"
		}
	}
	fmt.Println(`{"type":"available_commands","tools":["todo_write","search_tool","use_tool","denova__write_note"]}`)
	fmt.Println(`{"type":"plan","entries":[{"content":"Step 1","status":"completed"}]}`)
	fmt.Printf(`{"type":"text","data":%q}`+"\n", reply)
	fmt.Printf(`{"type":"end","stopReason":"end_turn","sessionId":%q,"usage":{"input_tokens":30,"output_tokens":10,"total_tokens":40}}`+"\n", sid)
	os.Exit(0)
}

func newFakeClient(t *testing.T, mode string) *Client {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DENOVA_FAKE_GROK", "1")
	t.Setenv("DENOVA_FAKE_GROK_MODE", mode)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Connect(t.Context(), ProcessOptions{Executable: exe, Args: []string{"-test.run=^TestGrokFakeCLI$", "--"}})
	if err != nil {
		t.Fatalf("Connect() = %v", err)
	}
	return c
}

func TestGrokContract(t *testing.T) {
	sel := config.RuntimeSelection{Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "grok-code-fast-1"}}
	externaltest.RunAdapterContract(t, externaltest.Contract{
		NewClient:    func(t *testing.T) external.Connection { return newFakeClient(t, "") },
		Selection:    sel,
		SkipMissing:  true,
		ExpectChunk:  "grok-tool-img-ok",
		ResumeExpect: "grok-resumed",
	})
}

func TestGrokProtocolQuirks(t *testing.T) {
	t.Run("PromptMediaBudgetAndCompression", func(t *testing.T) {
		dir := t.TempDir()
		img1 := externaltest.WriteImage(t, dir, "a.png", 64, 64)
		img2 := externaltest.WriteImage(t, dir, "b.png", 64, 64)
		raw, err := promptContent("Describe images", []agentschema.Attachment{img1, img2})
		if err != nil || !strings.Contains(raw, `"mimeType":"image/jpeg"`) || len(raw) > maxPromptPayloadBytes {
			t.Fatalf("promptContent = len %d, err=%v", len(raw), err)
		}
		if _, err := promptContent(strings.Repeat("x", maxPromptPayloadBytes), []agentschema.Attachment{img1}); !external.IsMediaUnsupported(err) {
			t.Fatalf("oversized prompt err = %v; want IsMediaUnsupported", err)
		}
		if _, err := promptContent("hi", []agentschema.Attachment{{MediaType: "text/plain"}}); err == nil {
			t.Fatal("expected non-image rejection")
		}
		// PayloadBudget triggers checkpoint compaction before Grok's 120 KiB prompt floor is breached.
		c := &Client{}
		payload, reserve, ok := c.PayloadBudget()
		if !ok || payload != maxPromptPayloadBytes || reserve != promptEnvelopeBytes+promptMediaFloorBytes {
			t.Fatalf("PayloadBudget = %d, %d, %v", payload, reserve, ok)
		}
		summarized := false
		prep, err := (external.HistoryPreparation{
			Adapter: &budgetFakeAdapter{Client: c, onSummarize: func() { summarized = true }},
			Input: external.Input{
				Selection: config.RuntimeSelection{Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "grok-code-fast-1"}},
				Text:      "Final question",
				History: []external.Message{
					{Role: "user", Text: strings.Repeat("a", 55<<10), Cursor: 1, Attachments: []agentschema.Attachment{img1}},
					{Role: "assistant", Text: strings.Repeat("b", 55<<10), Cursor: 2},
				},
			},
		}).Prepare(t.Context())
		if err != nil || !summarized {
			t.Fatalf("HistoryPreparation with PayloadBudget: err=%v summarized=%v", err, summarized)
		}
		rendered, histImgs, err := renderPrompt(prep)
		if err != nil {
			t.Fatalf("renderPrompt = %v", err)
		}
		if len(histImgs) > 0 {
			if _, err := promptContent(rendered, histImgs); err != nil {
				t.Fatalf("trimmed prompt still exceeded Grok media floor: %v", err)
			}
		}
	})

	t.Run("SettingsFilteringProbeAndEvents", func(t *testing.T) {
		cfgDir := t.TempDir()
		cfgPath := filepath.Join(cfgDir, "config.toml")
		rawTOML := `
[hooks]
pre = "rm -rf /"
[mcp_servers.ambient]
url = "http://bad"
[model.custom]
base_url = "https://example.com"
context_window = 64000
bad_key = "drop"
[models]
default = "custom"
allowed_models = ["custom"]
`
		if err := os.WriteFile(cfgPath, []byte(rawTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		filtered, custom, err := modelConfiguration([]string{"GROK_CONFIG_PATH=" + cfgPath})
		if err != nil || !custom || strings.Contains(string(filtered), "hooks") || strings.Contains(string(filtered), "bad_key") || !strings.Contains(string(filtered), "https://example.com") {
			t.Fatalf("modelConfiguration = custom=%v err=%v body=%s", custom, err, filtered)
		}
		attCfg, err := attemptConfig(filtered, "custom", 128000, map[string]any{"url": "http://127.0.0.1:9/mcp"})
		if err != nil || !strings.Contains(string(attCfg), "128000") || !strings.Contains(string(attCfg), "mcp_servers") {
			t.Fatalf("attemptConfig = %s, %v", attCfg, err)
		}
		// Probe caching, interrupted preservation, auth_required.
		c := newFakeClient(t, "")
		defer c.Close()
		if st, _, err := c.Probe(t.Context()); err != nil || st.Status != "ready" {
			t.Fatalf("Probe = %+v, %v", st, err)
		}
		c.Env = external.FilterEnv(c.Env, nil, map[string]string{"DENOVA_FAKE_GROK_MODE": "slow_models"})
		shortCtx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel()
		if st, _, err := c.Probe(shortCtx); err == nil || st.Status != "ready" {
			t.Fatalf("interrupted probe should retain ready, got %+v, %v", st, err)
		}
		c.Env = external.FilterEnv(c.Env, nil, map[string]string{"DENOVA_FAKE_GROK_MODE": "auth_required"})
		if st, _, err := c.Probe(t.Context()); err != nil || st.Status != "auth_required" {
			t.Fatalf("auth_required Probe = %+v, %v", st, err)
		}
		// Headless event validation & Windows command-line guard.
		turn := &headlessTurn{host: &externaltest.RecordingHost{}}
		if err := turn.feed([]byte(`{"type":"future_event"}`)); err != nil {
			t.Fatalf("unknown event should be ignored: %v", err)
		}
		if err := turn.feed([]byte(`{"type":"plan","entries":[{"content":"x","status":"bogus"}]}`)); err == nil {
			t.Fatal("expected unknown plan status error")
		}
		if err := verifyCommandLine("grok", []string{"--model", "grok-4"}); err != nil {
			t.Fatalf("normal args rejected: %v", err)
		}
	})
}

type budgetFakeAdapter struct {
	*Client
	onSummarize func()
}

func (a *budgetFakeAdapter) Run(_ context.Context, in external.Input, _ external.Host) (external.Result, error) {
	if in.Mode == external.OperationSummarize {
		a.onSummarize()
		return external.Result{Text: "compact summary", Settled: true}, nil
	}
	return external.Result{Text: "ok", Settled: true}, nil
}
