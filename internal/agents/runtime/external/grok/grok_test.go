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
	args, mode := externaltest.SubprocessArgs(), os.Getenv("DENOVA_FAKE_GROK_MODE")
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
	var mcpURL, mcpToken string
	if cfgRaw, err := os.ReadFile(filepath.Join(os.Getenv("GROK_HOME"), "config.toml")); err == nil {
		var cfg struct {
			Servers map[string]struct {
				URL     string            `toml:"url"`
				Headers map[string]string `toml:"headers"`
			} `toml:"mcp_servers"`
		}
		_ = toml.Unmarshal(cfgRaw, &cfg)
		if srv, ok := cfg.Servers["denova"]; ok {
			mcpURL, mcpToken = srv.URL, strings.TrimPrefix(srv.Headers["Authorization"], "Bearer ")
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
		reply = "grok-tool-ok"
		if strings.HasSuffix(promptPath, ".json") && strings.Contains(string(promptRaw), `"mimeType":"image/jpeg"`) {
			reply = "grok-tool-img-ok"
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
	return externaltest.MustV(Connect(t.Context(), ProcessOptions{Executable: externaltest.MustV(os.Executable())(t), Args: []string{"-test.run=^TestGrokFakeCLI$", "--"}}))(t)
}

func TestGrokContract(t *testing.T) {
	externaltest.RunAdapterContract(t, externaltest.Contract{
		NewClient:   func(t *testing.T) external.Connection { return newFakeClient(t, "") },
		Selection:   config.RuntimeSelection{Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "grok-code-fast-1"}},
		SkipMissing: true, ExpectChunk: "grok-tool-img-ok", ResumeExpect: "grok-resumed",
	})
}

func TestGrokProtocolQuirks(t *testing.T) {
	t.Run("PromptMediaBudgetAndCompression", func(t *testing.T) {
		dir := t.TempDir()
		img1, img2 := externaltest.WriteImage(t, dir, "a.png", 64, 64), externaltest.WriteImage(t, dir, "b.png", 64, 64)
		if raw := externaltest.MustV(promptContent("Describe images", []agentschema.Attachment{img1, img2}))(t); !strings.Contains(raw, `"mimeType":"image/jpeg"`) || len(raw) > maxPromptPayloadBytes {
			t.Fatalf("promptContent len=%d", len(raw))
		}
		if _, err := promptContent(strings.Repeat("x", maxPromptPayloadBytes), []agentschema.Attachment{img1}); !external.IsMediaUnsupported(err) {
			t.Fatalf("oversized prompt err = %v", err)
		}
		if _, err := promptContent("hi", []agentschema.Attachment{{MediaType: "text/plain"}}); err == nil {
			t.Fatal("expected non-image rejection")
		}
		c := &Client{}
		if payload, reserve, ok := c.PayloadBudget(); !ok || payload != maxPromptPayloadBytes || reserve != promptEnvelopeBytes+promptMediaFloorBytes {
			t.Fatalf("PayloadBudget = %d, %d, %v", payload, reserve, ok)
		}
		summarized := false
		prep := externaltest.MustV((external.HistoryPreparation{
			Adapter: &budgetFakeAdapter{Client: c, onSummarize: func() { summarized = true }},
			Input: external.Input{
				Selection: config.RuntimeSelection{Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "grok-code-fast-1"}},
				Text:      "Final question",
				History:   []external.Message{{Role: "user", Text: strings.Repeat("a", 55<<10), Cursor: 1, Attachments: []agentschema.Attachment{img1}}, {Role: "assistant", Text: strings.Repeat("b", 55<<10), Cursor: 2}},
			},
		}).Prepare(t.Context()))(t)
		if !summarized {
			t.Fatal("expected compaction")
		}
		rendered, histImgs, err := renderPrompt(prep)
		externaltest.Must(t, err)
		if len(histImgs) > 0 {
			externaltest.MustV(promptContent(rendered, histImgs))(t)
		}
	})

	t.Run("SettingsFilteringProbeAndEvents", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		externaltest.Must(t, os.WriteFile(cfgPath, []byte("[hooks]\npre = \"rm -rf /\"\n[mcp_servers.ambient]\nurl = \"http://bad\"\n[model.custom]\nbase_url = \"https://example.com\"\ncontext_window = 64000\nbad_key = \"drop\"\n[models]\ndefault = \"custom\"\nallowed_models = [\"custom\"]\n"), 0o600))
		filtered, custom, err := modelConfiguration([]string{"GROK_CONFIG_PATH=" + cfgPath})
		if err != nil || !custom || strings.Contains(string(filtered), "hooks") || strings.Contains(string(filtered), "bad_key") || !strings.Contains(string(filtered), "https://example.com") {
			t.Fatalf("modelConfiguration = custom=%v err=%v body=%s", custom, err, filtered)
		}
		if attCfg := externaltest.MustV(attemptConfig(filtered, "custom", 128000, map[string]any{"url": "http://127.0.0.1:9/mcp"}))(t); !strings.Contains(string(attCfg), "128000") || !strings.Contains(string(attCfg), "mcp_servers") {
			t.Fatalf("attemptConfig = %s", attCfg)
		}
		c := newFakeClient(t, "")
		defer c.Close()
		if st, _, err := c.Probe(t.Context()); err != nil || st.Status != "ready" {
			t.Fatalf("Probe = %+v, %v", st, err)
		}
		c.Env = external.FilterEnv(c.Env, nil, map[string]string{"DENOVA_FAKE_GROK_MODE": "slow_models"})
		shortCtx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel()
		if st, _, err := c.Probe(shortCtx); err == nil || st.Status != "ready" {
			t.Fatalf("interrupted probe = %+v, %v", st, err)
		}
		c.Env = external.FilterEnv(c.Env, nil, map[string]string{"DENOVA_FAKE_GROK_MODE": "auth_required"})
		if st, _, err := c.Probe(t.Context()); err != nil || st.Status != "auth_required" {
			t.Fatalf("auth_required Probe = %+v, %v", st, err)
		}
		turn := &headlessTurn{host: &externaltest.RecordingHost{}}
		externaltest.Must(t, turn.feed([]byte(`{"type":"future_event"}`)))
		if err := turn.feed([]byte(`{"type":"plan","entries":[{"content":"x","status":"bogus"}]}`)); err == nil {
			t.Fatal("expected unknown plan status error")
		}
		externaltest.Must(t, verifyCommandLine("grok", []string{"--model", "grok-4"}))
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
